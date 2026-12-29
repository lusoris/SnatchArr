#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Refuse a pull request description that leaves out a section or checklist item of the template.

The description and the template are parsed with markdown-it-py (CommonMark, the version
tools/ci/markdown-requirements.txt pins, installed by tools/ci/markdown_venv.sh), the base of the
GitHub Flavored Markdown that GitHub renders, so headings, lists, code spans, code blocks and
HTML comments follow the CommonMark rules instead of a hand scanner. The local form of
CodeRabbit's pre-merge Description check (PRs 1331, 1356): the template is read at run time, so
it stays the single source of the headings and checklist items. Text from the first bot section
on (an h2 starting `Summary by ` or an HTML block starting `<!-- This is an auto-generated
comment`) is ignored, and HTML comments and code blocks never fill a section, so the template's
own hints and examples count for nothing. Lines end only at a newline: GitHub does not break a
line at U+2028 or other separators. Each checklist item counts only under the heading it stands
under in the template. An unchecked item passes only with a reason that holds a letter or digit,
read twice from the item's first source line (parsed on its own, and from the whole item), each
time only up to the first line break or inline HTML and without image alt text, so a comment or
code span that crosses the line break, text that inline HTML may hide and alt text never count.
tools/ci/pr_body_check_oracle_test.py renders generated items, including constructs that cross the
first line break, and checks that every reason the check accepts is visible. The task marker is
read from the start of the item's unmodified source (never inside a code span or after a backslash,
and a comment inside the brackets is no marker). Text inside an HTML block is read with the
standard library HTML tokenizer, which tells comments from quoted attribute values, so HTML tags
without text and comments, an unterminated one included, do not fill a section. An HTML block
that the tokenizer refuses (older interpreters raise on an unknown marked section) makes the check
fail with status 2 instead of passing or reporting a finding. A section of the template that the
description leaves out is reported once as a missing section, without its checklist items. CI
passes the template of the pull request's base commit, so editing the template does not change the
verdict on the same pull request. This checker, markdown_venv.sh and the workflow come from the pull
request's own merge commit: a change to them is not guarded here and needs review. Exit 0 = no finding, 1 = findings, 2 = the check could not run.
"""

from __future__ import annotations

import argparse
import importlib.metadata
import re
import sys
from html.parser import HTMLParser
from pathlib import Path
from typing import TYPE_CHECKING

sys.path.insert(0, str(Path(__file__).resolve().parent))
from func_headers_check import CheckError

if TYPE_CHECKING:
    from markdown_it import MarkdownIt
    from markdown_it.token import Token

TEMPLATE = ".github/pull_request_template.md"
# GitHub refuses a description over 65536 characters; the workflow adds one newline.
MAX_LINES = 65537
REQUIREMENTS = Path(__file__).resolve().parent / "markdown-requirements.txt"
BOT_HEADING = "Summary by "
BOT_COMMENT = "<!-- This is an auto-generated comment"
BULLETS = ("-", "*", "+")


class _HTMLText(HTMLParser):
    """Collect character data outside tags from an HTML fragment."""

    def __init__(self) -> None:
        """Initialise the HTML tokenizer and an empty text buffer."""
        super().__init__()
        self.parts: list[str] = []
        self.closing = False

    def close(self) -> None:
        """Mark finalization before the tokenizer flushes buffered text."""
        self.closing = True
        super().close()

    def handle_data(self, data: str) -> None:
        """Record text, dropping an unterminated comment handed over by older tokenizers at close."""
        if not (self.closing and data.startswith("<!--")):
            self.parts.append(data)


def read_lines(path: Path) -> list[str]:
    """Return the UTF-8 lines of PATH; a missing file or more than MAX_LINES lines is a CheckError."""
    try:
        # read_text turns CR and CRLF into a newline; GitHub ends a line at nothing else.
        lines = path.read_text(encoding="utf-8").split("\n")
    except (OSError, UnicodeDecodeError) as exc:
        raise CheckError(f"cannot read {path}: {exc}") from exc
    if lines[-1] == "":
        lines.pop()
    if len(lines) > MAX_LINES:
        raise CheckError(f"{path} has {len(lines)} lines, more than {MAX_LINES}")
    return lines


def load_parser() -> MarkdownIt:
    """Load the CommonMark parser after checking that markdown-it-py matches REQUIREMENTS."""
    try:
        from markdown_it import MarkdownIt

        got = importlib.metadata.version("markdown-it-py")
    except ImportError as exc:
        raise CheckError(
            "markdown-it-py is not installed; build its venv with "
            "tools/ci/markdown_venv.sh DIR and run this script with DIR/bin/python"
        ) from exc
    try:
        req_text = REQUIREMENTS.read_text(encoding="utf-8")
    except (OSError, UnicodeDecodeError) as exc:
        raise CheckError(f"cannot read {REQUIREMENTS}: {exc}") from exc
    match = re.search(r"^markdown-it-py==(\S+)", req_text, re.MULTILINE)
    if not match:
        raise CheckError(f"{REQUIREMENTS} pins no markdown-it-py version")
    want = match.group(1)
    if got != want:
        raise CheckError(
            f"markdown-it-py {got} is installed, {REQUIREMENTS.name} pins {want}"
        )
    return MarkdownIt("commonmark")


def visible_text(inline: Token) -> str:
    """Return the stripped visible text of INLINE, without inline HTML."""
    parts: list[str] = []
    for child in inline.children or ():
        if child.type == "html_inline":
            continue
        parts.append(
            "\n" if child.type in ("softbreak", "hardbreak") else child.content
        )
    return "".join(parts).strip()


def _line_text(children: list[Token]) -> str:
    """Return stripped inline text up to the first break or inline HTML, skipping image alt text."""
    parts: list[str] = []
    for child in children:
        if child.type in ("softbreak", "hardbreak", "html_inline"):
            break
        if child.type != "image":
            parts.append(child.content)
    return "".join(parts).strip()


def _bot_stop(tokens: list[Token], idx: int) -> bool:
    """Report whether TOKENS[IDX] opens a trailing bot section or bot HTML comment."""
    tok = tokens[idx]
    if (tok.level, tok.type, tok.tag) == (0, "heading_open", "h2"):
        return visible_text(tokens[idx + 1]).startswith(BOT_HEADING)
    if (tok.level, tok.type) == (0, "html_block"):
        return tok.content.lstrip(" ").startswith(BOT_COMMENT)
    return False


def _is_bullet_item(tokens: list[Token], idx: int) -> bool:
    """Report whether TOKENS[IDX] is the first paragraph inline of a top-level bullet item."""
    if idx < 2 or (tokens[idx].type, tokens[idx].level) != ("inline", 3):
        return False
    prev = tokens[idx - 2]
    return (prev.type, prev.level) == ("list_item_open", 1) and prev.markup in BULLETS


def _html_block_text(raw: str, reader: _HTMLText | None = None) -> str:
    """Return HTML block text as READER collects it; a tokenizer AssertionError is a CheckError."""
    reader = reader or _HTMLText()
    try:
        reader.feed(raw)
        reader.close()
    except AssertionError as exc:
        raise CheckError(f"cannot read an HTML block: {exc}") from exc
    return "".join(reader.parts).strip()


def _token_text(tok: Token) -> str:
    """Return the visible text of a top-level HTML block or an inline token."""
    if (tok.level, tok.type) == (0, "html_block"):
        return _html_block_text(tok.content)
    if tok.type == "inline":
        return visible_text(tok)
    return ""


def sections(
    parser: MarkdownIt, lines: list[str]
) -> list[tuple[str | None, list[tuple[str, str, tuple[str, str]]], bool]]:
    """Parse LINES into (heading, items, has_content) entries up to the first bot section."""
    tokens = parser.parse("\n".join(lines) + "\n")
    out: list[tuple[str | None, list[tuple[str, str, tuple[str, str]]], bool]] = [
        (None, [], False)
    ]
    idx = 0
    for _ in range(len(tokens)):
        if idx >= len(tokens) or _bot_stop(tokens, idx):
            break
        tok = tokens[idx]
        if (tok.level, tok.type, tok.tag) == (0, "heading_open", "h2"):
            out.append((visible_text(tokens[idx + 1]), [], False))
            idx += 3
            continue
        text = _token_text(tok)
        if text:
            out[-1] = (out[-1][0], out[-1][1], True)
        if _is_bullet_item(tokens, idx):
            first_line = tok.content.partition("\n")[0]
            alone = _line_text(parser.parseInline(first_line)[0].children or [])
            whole = _line_text(tok.children or [])
            out[-1][1].append((text, tok.content.strip(), (alone, whole)))
        idx += 1
    return out


def template_parts(
    parser: MarkdownIt, lines: list[str]
) -> list[tuple[str, list[tuple[str, str]]]]:
    """Return each `## ` heading of the template with its `[ ] ` items as (text, raw), in order."""
    parsed = sections(parser, lines)
    if any(raw.startswith("[ ] ") for _, raw, _ in parsed[0][1]):
        raise CheckError("template has a checklist item before its first ## heading")
    parts: list[tuple[str, list[tuple[str, str]]]] = [
        (
            heading,
            [
                (text[4:].strip(), raw[4:].strip())
                for text, raw, _ in items
                if raw.startswith("[ ] ")
            ],
        )
        for heading, items, _ in parsed[1:]
        if heading is not None
    ]
    if not parts:
        raise CheckError("template has no ## heading")
    return parts


def _has_reason(first_line_text: str, prefix: str) -> bool:
    """Report whether FIRST_LINE_TEXT carries an alphanumeric reason after PREFIX."""
    if not first_line_text.startswith(prefix):
        return False
    reason = first_line_text[len(prefix) :].strip(" \t-:—")
    return any(ch.isalnum() for ch in reason)


def _one_space(text: str) -> str:
    """Return TEXT with one space after its task marker; GFM accepts any run of spaces or tabs."""
    if text[:3] in ("[x]", "[X]", "[ ]") and text[3:4] in (" ", "\t"):
        return text[:3] + " " + text[3:].lstrip(" \t")
    return text


def item_finding(
    items: list[tuple[str, str, tuple[str, str]]], item: tuple[str, str]
) -> str | None:
    """Return why ITEM is not satisfied in ITEMS, or None when it is checked or has a reason."""
    text, raw = item
    checked = (f"[x] {text}", f"[X] {text}")
    unchecked = f"[ ] {text}"
    for entry_text, entry_raw, lines in items:
        body_text, body_raw = _one_space(entry_text), _one_space(entry_raw)
        alone, whole = _one_space(lines[0]), _one_space(lines[1])
        if body_raw.startswith(("[x] ", "[X] ")) and body_text.startswith(checked):
            return None
        if body_raw.startswith("[ ] ") and body_text.startswith(unchecked):
            if _has_reason(alone, unchecked) and _has_reason(whole, unchecked):
                return None
            return f"unchecked without a reason: {raw}"
    return f"missing checklist item: {raw}"


def findings(body_lines: list[str], template_lines: list[str]) -> list[str]:
    """Return every finding of the description BODY_LINES against the template TEMPLATE_LINES."""
    parser = load_parser()
    parts = template_parts(parser, template_lines)
    body: dict[str, tuple[list[tuple[str, str, tuple[str, str]]], bool]] = {}
    for heading, items, has_content in sections(parser, body_lines):
        if heading is not None:
            body.setdefault(heading, (items, has_content))
    out: list[str] = []
    for heading, tmpl_items in parts:
        entry = body.get(heading)
        if entry is None:
            out.append(f"missing section: ## {heading}")
            continue
        body_items, has_content = entry
        if not tmpl_items and not has_content:
            out.append(f"empty section: ## {heading}")
        out.extend(f for item in tmpl_items if (f := item_finding(body_items, item)))
    return out


def main() -> int:
    """Parse arguments, run the check and print findings."""
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument(
        "--body-file", required=True, help="file holding the pull request description"
    )
    parser.add_argument(
        "--template", default=TEMPLATE, help="pull request template to check against"
    )
    args = parser.parse_args()
    try:
        found = findings(
            read_lines(Path(args.body_file)), read_lines(Path(args.template))
        )
    except CheckError as exc:
        print(f"pr_body_check: cannot run: {exc}", file=sys.stderr)
        return 2
    for finding in found:
        print(f"pr_body_check: {finding}")
    if found:
        print(
            f"pr_body_check: {len(found)} finding(s) against {args.template}",
            file=sys.stderr,
        )
        return 1
    print(f"pr_body_check: ok (description follows {args.template})")
    return 0


if __name__ == "__main__":
    sys.exit(main())
