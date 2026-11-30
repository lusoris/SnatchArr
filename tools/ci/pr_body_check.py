#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Refuse a pull request description that leaves out a section or checklist item of the template.

The local form of CodeRabbit's pre-merge Description check (PRs 1331, 1356): the template is read
at run time, so it stays the single source of the headings and checklist items. Text from the
first bot section on (a line starting `## Summary by ` or `<!-- This is an auto-generated
comment`) is ignored, and so are HTML comments, so the template's own hints never fill a
section. Fenced code blocks are ignored too, so an example never fills a section; a bot marker,
a comment opener or a heading inside a code block is literal text and cuts nothing, as on GitHub.
Lines end only at a newline: GitHub does not break a line at U+2028 or other separators. Each
checklist item counts only under the heading it stands under in the template. An
unchecked item passes only with a reason written after it. CI passes the template of the pull
request's base commit, so a pull request cannot weaken the check it is judged by. Exit 0 = no
finding, 1 = findings, 2 = the check could not run.
"""

from __future__ import annotations

import argparse
import re
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from func_headers_check import CheckError

TEMPLATE = ".github/pull_request_template.md"
BOT_MARKERS = ("## Summary by ", "<!-- This is an auto-generated comment")
# GitHub refuses a description over 65536 characters; the workflow adds one newline.
MAX_LINES = 65537
FENCE = re.compile(r" {0,3}(`{3,}|~{3,})")
COMMENT = re.compile(r"<!--.*?-->")
CHECKED = ("- [x] ", "- [X] ")
UNCHECKED = "- [ ] "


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


def template_parts(lines: list[str]) -> list[tuple[str, list[str]]]:
    """Return each `## ` heading of the template with the `- [ ] ` items under it, in order."""
    parts: list[tuple[str, list[str]]] = []
    for line in lines:
        if line.startswith("## "):
            parts.append((line[3:].strip(), []))
        elif line.startswith(UNCHECKED):
            if not parts:
                raise CheckError(
                    "template has a checklist item before its first ## heading"
                )
            parts[-1][1].append(line[len(UNCHECKED) :].strip())
    if not parts:
        raise CheckError("template has no ## heading")
    return parts


def uncomment(line: str) -> tuple[str, bool]:
    """Return LINE without its <!-- ... --> spans, and whether a <!-- left open runs past it."""
    line = COMMENT.sub("", line)
    start = line.find("<!--")
    return (line, False) if start < 0 else (line[:start], True)


def opens(line: str) -> str:
    """Return the fence LINE opens (three or more ` or ~, indented up to three spaces), or ""
    when it opens none: after a backtick fence, GitHub reads a backtick as inline code."""
    match = FENCE.match(line)
    if not match or (match.group(1)[0] == "`" and "`" in line[match.end() :]):
        return ""
    return match.group(1)


def closes(line: str, fence: str) -> bool:
    """Report whether LINE closes the code block opened by FENCE: the same character, at least
    as many of it, indented up to three spaces, and only spaces or tabs after it."""
    match = FENCE.match(line)
    if not match or line[match.end() :].strip(" \t"):
        return False
    return match.group(1)[0] == fence[0] and len(match.group(1)) >= len(fence)


def visible(lines: list[str]) -> list[str]:
    """Return LINES up to the first bot section without HTML comments and fenced code blocks.

    One pass in reading order: inside a code block a bot marker or <!-- is literal text, inside
    a comment a fence is; a comment or code block left open runs to the end, as GitHub renders it.
    """
    out: list[str] = []
    fence = ""
    commented = False
    for line in lines:
        if commented:
            end = line.find("-->")
            if end < 0:
                continue
            line, commented = line[end + 3 :], False
        elif fence:
            fence = "" if closes(line, fence) else fence
            continue
        elif line.startswith(BOT_MARKERS):
            return out
        elif fence := opens(line):
            continue
        line, commented = uncomment(line)
        out.append(line)
    return out


def section(lines: list[str], heading: str) -> list[str]:
    """Return the non-blank lines under the line `## HEADING`, up to the next `## ` line."""
    stripped = [line.rstrip() for line in lines]
    target = f"## {heading}"
    if target not in stripped:
        return []
    start = stripped.index(target) + 1
    end = next(
        (i for i in range(start, len(stripped)) if stripped[i].startswith("## ")),
        len(stripped),
    )
    return [line for line in stripped[start:end] if line.strip()]


def item_finding(lines: list[str], item: str) -> str | None:
    """Return why ITEM is not satisfied in LINES, or None when it is checked or unchecked with a reason."""
    for line in lines:
        if line.startswith(tuple(mark + item for mark in CHECKED)):
            return None
        if line.startswith(UNCHECKED + item):
            reason = line[len(UNCHECKED + item) :].strip(" \t-:—")
            return None if reason else f"unchecked without a reason: {item}"
    return f"missing checklist item: {item}"


def findings(body_lines: list[str], template_lines: list[str]) -> list[str]:
    """Return every finding of the description BODY_LINES against the template TEMPLATE_LINES."""
    parts = template_parts(visible(template_lines))
    body = visible(body_lines)
    present = {line.rstrip() for line in body}
    out = []
    for heading, items in parts:
        if f"## {heading}" not in present:
            out.append(f"missing section: ## {heading}")
            continue
        lines = section(body, heading)
        if not items and not lines:
            out.append(f"empty section: ## {heading}")
        out.extend(f for f in (item_finding(lines, item) for item in items) if f)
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
