#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Refuse a pull request that changes a file its description does not name.

The local form of CodeRabbit's pre-merge Out of Scope Changes check. That check reported PRs 1267
and 1293, and part of the changes it listed was in files their descriptions did not name. A changed
path counts as named when the visible text of the description (before the first bot section and
without HTML comments and image alt text, parsed as pr_body_check.py parses it) holds one of these
as a whole written name: its full path, its file name alone, the end of its path from a directory
name on (snatch/runs.go), or one of its parent directories written from the repository root with a
trailing slash (docs/ or docs/**). A name that starts with / or ./ is read from the repository root.
A written name is one code span, or outside code spans the text between two spaces, each without
the quotes, brackets and punctuation around it and without a line number; it is also read with
brackets before it and with up to eight marks after it, which can belong to the path, as in
(app)/+page.svelte and docs/(old). A Markdown image is no text and ends a name; so does an HTML tag
that GitHub shows as a break, such as a table cell. A placeholder is neither: api/<pkg>/x.go names
nothing. A written name is compared for equality, so a
longer path names nothing else: web/src/lib/api/ is not api/, and web/src/routes/+page.svelte is not
web/src/routes/. A path that holds a space needs a code span of
its own. A test file is also covered by a file in the same directory that is itself changed, not
exempt, no test file and named; naming an unchanged or exempt file there covers nothing. Every file
under a testdata or tests directory counts as a test file, so there each one needs its own name or
that of a parent directory. Paths the Codacy configuration excludes from analysis are exempt, which
covers most generated outputs, not all of them. Only exact paths and "dir/**" entries are
understood; any other pattern stops the check.

CI passes the configuration of the pull request's base commit, so a pull request cannot exempt its
own files. The checker and the workflow come from the pull request's merge commit: a change to
them is not guarded here and needs review. Run it with a python that has PyYAML and markdown-it-py
(tools/ci/pyyaml_venv.sh and tools/ci/markdown_venv.sh with the same DIR). Exit 0 = no finding,
1 = findings, 2 = the check could not run.
"""

from __future__ import annotations

import argparse
import re
import sys
from pathlib import Path, PurePosixPath
from typing import TYPE_CHECKING

sys.path.insert(0, str(Path(__file__).resolve().parent))
from func_headers_check import CheckError
from pr_body_check import (
    _bot_stop,
    _html_block_text,
    _HTMLText,
    load_parser,
    read_lines,
)

# main() reports a missing PyYAML with exit 2; a traceback would end with 1, which means findings.
missing_module: ImportError | None = None
try:
    import yaml
    from codacy_config import covered, load_unique, supported
except ImportError as exc:
    missing_module = exc

if TYPE_CHECKING:
    from markdown_it.token import Token

MAX_LISTED = 100_000
MAX_PATHS = 2000
TEST_SUFFIXES = ("_test.go", "_test.py", "_test.sh", ".test.ts", ".spec.ts")
TEST_DIRS = frozenset({"testdata", "tests"})
OPENING = "([{<\"'\u201c\u201e\u2018\u00ab"
CLOSING = ")]}>\"'\u201c\u201d\u2019\u00bb.,;:!?\u2026"
# What may follow a name: a line reference (:12, :12-20, #L12-L20) or a possessive s.
TAIL = re.compile(r"(?::\d+(?:[-:]\d+)?|#L\d+(?:-L\d+)?|['\u2019]s)$")
# How many marks after a name are taken off one by one; more come off only all at once.
MAX_MARKS = 8
# Stands where a code span or an unknown tag was, so the text on both sides never becomes a name.
GAP = "\ufffc"
# Left by a non-void opening breaking tag after /: joins a /... tail to GAP, else breaks after GAP.
SLASH_TAG = "\ufdd0"
# HTML tags that only format text, so the text on both sides reads as one.
JOINING_TAGS = frozenset({
    "a", "abbr", "b", "bdi", "bdo", "big", "cite", "code", "del", "dfn", "em", "font", "i", "ins",
    "kbd", "mark", "q", "s", "samp", "small", "span", "strike", "strong", "sub", "sup", "time",
    "tt", "u", "var", "wbr",
})
# HTML tags without content that show a break or an image.
VOID_TAGS = frozenset({"br", "hr", "img"})
# The tags GitHub shows as a break (html-pipeline sanitization list); any other tag leaves a GAP.
BREAKING_TAGS = VOID_TAGS | frozenset({
    "blockquote", "caption", "dd", "details", "div", "dl", "dt", "figcaption", "figure", "h1", "h2",
    "h3", "h4", "h5", "h6", "li", "ol", "p", "picture", "pre", "summary", "table", "tbody", "td",
    "tfoot", "th", "thead", "tr", "ul",
})
TAG = re.compile(r"</?([a-z][^\s/>]*)", re.IGNORECASE)


def tag_text(tag: str, before: list[str], *, opening: bool) -> str:
    """Return what the HTML tag named TAG leaves between the texts BEFORE it and after it.

    A word such as <table> can be a placeholder in a path: api/<table>/Makefile names neither part.
    """
    tag = tag.lower()
    if tag in JOINING_TAGS:
        return ""
    if tag not in BREAKING_TAGS:
        return GAP
    last = next((part for part in reversed(before) if part), "")
    return SLASH_TAG if opening and tag not in VOID_TAGS and last.endswith("/") else "\n"


class _NameText(_HTMLText):
    """Collect HTML text in which tag_text decides what each tag leaves."""

    def handle_data(self, data: str) -> None:
        """Record text outside tags with any literal SLASH_TAG replaced by GAP; return None."""
        super().handle_data(data.replace(SLASH_TAG, GAP))

    def handle_starttag(self, tag: str, attrs: list[tuple[str, str | None]]) -> None:
        """Record what an opening or a self-closing tag leaves."""
        self.parts.append(tag_text(tag, self.parts, opening=True))

    def handle_endtag(self, tag: str) -> None:
        """Record what a closing tag leaves."""
        self.parts.append(tag_text(tag, self.parts, opening=False))


def cuts(name: str) -> set[str]:
    """Return NAME without all marks after it, and without none to MAX_MARKS of them."""
    core = name.rstrip(CLOSING)
    shortest = max(len(core), len(name) - MAX_MARKS)
    return {core, *(name[:end] for end in range(shortest, len(name) + 1))}


def bare(name: str) -> set[str]:
    """Return the written NAME without marks after it, a line reference and a ** after a slash.

    A mark can belong to the path: docs/(old). and docs/(old):12 both hold docs/(old).
    """
    names = cuts(name)
    for tail in [cut for cut in names if TAIL.search(cut)]:
        names |= cuts(TAIL.sub("", tail))
    names = {short[:-2] if short.endswith("/**") else short for short in names}
    return {short.removeprefix(".") if short.startswith("./") else short for short in names}


def forms(word: str) -> set[str]:
    """Return WORD as written, and bare with all, one and none of the opening marks before it.

    A bracket can belong to the path: (app)/x.svelte and ((app)/x.svelte both hold (app)/x.svelte.
    """
    starts = {word, word.lstrip(OPENING), word[1:] if word[:1] in OPENING else word}
    return {word}.union(*map(bare, starts))


def written_names(text: str) -> set[str]:
    """Resolve SLASH_TAG in TEXT and return each whitespace-separated word, as written and bare."""
    text = text.replace(SLASH_TAG + "/", GAP + "/").replace(SLASH_TAG, GAP + "\n")
    return {name for word in text.split() for name in forms(word)}


def inline_names(children: list[Token]) -> set[str]:
    """Return the names in one inline token: every code span as one name, and the words around them."""
    names: set[str] = set()
    parts: list[str] = []
    for child in children:
        if child.type == "code_inline":
            names |= forms(child.content)
            parts.append(GAP)
        elif child.type in ("image", "softbreak", "hardbreak"):
            parts.append("\n")
        elif child.type == "html_inline":
            tag = TAG.match(child.content)
            opening = not child.content.startswith("</")
            parts.append(tag_text(tag[1], parts, opening=opening) if tag else "")
        else:
            parts.append(child.content.replace(SLASH_TAG, GAP))
    return names | written_names("".join(parts))


def human_names(lines: list[str]) -> set[str]:
    """Return the names in the visible text of the description LINES before its first bot section."""
    tokens = load_parser().parse("\n".join(lines) + "\n")
    names: set[str] = set()
    for idx, tok in enumerate(tokens):
        if _bot_stop(tokens, idx):
            break
        if tok.type == "html_block":
            names |= written_names(_html_block_text(tok.content, _NameText()))
        elif tok.type in ("fence", "code_block"):
            names |= written_names(tok.content.replace(SLASH_TAG, GAP))
        elif tok.type == "inline":
            names |= inline_names(tok.children or [])
    return names


def read_paths(path: Path) -> list[str]:
    """Return the NUL-terminated paths of PATH (git diff -z --name-only), each name unchanged.

    A missing file, a last entry without its NUL or more than MAX_LISTED paths is a CheckError.
    """
    try:
        raw = path.read_bytes()
    except OSError as exc:
        raise CheckError(f"cannot read {path}: {exc}") from exc
    *entries, rest = raw.split(b"\0")
    if rest:
        raise CheckError(f"{path} does not end with NUL; write it with git diff -z")
    if len(entries) > MAX_LISTED:
        raise CheckError(f"{path} lists {len(entries)} paths, more than {MAX_LISTED}")
    return [entry.decode("utf-8", "surrogateescape") for entry in entries]


def shown(path: str) -> str:
    """Return PATH for a one-line message, escaped when it holds a character that does not print."""
    return path if path.isprintable() else ascii(path)


def exempt_patterns(config: Path) -> list[str]:
    """Return the top-level exclude_paths of CONFIG; an unsupported pattern is a CheckError."""
    try:
        data = load_unique(config.read_text(encoding="utf-8"))
    except (OSError, UnicodeDecodeError, yaml.YAMLError) as exc:
        raise CheckError(f"cannot read {config}: {exc}") from exc
    patterns = data.get("exclude_paths") if isinstance(data, dict) else None
    if not isinstance(patterns, list) or not all(isinstance(p, str) for p in patterns):
        raise CheckError(f"{config} has no exclude_paths list of strings")
    for pattern in patterns:
        if not supported(pattern):
            raise CheckError(
                f"{config}: exclude_paths entry {pattern!r} is neither an exact path nor dir/**"
            )
    return patterns


def is_test(path: str) -> bool:
    """Report whether PATH is a test file or lies under a testdata or tests directory."""
    parts = PurePosixPath(path).parts
    name = parts[-1] if parts else ""
    if name.endswith(TEST_SUFFIXES):
        return True
    if name.startswith("test_") and name.endswith(".py"):
        return True
    return any(part in TEST_DIRS for part in parts[:-1])


def named(path: str, names: set[str]) -> bool:
    """Report whether NAMES holds PATH, an end of it, or a parent directory with a slash."""
    parts = PurePosixPath(path).parts
    ends = {"/".join(parts[i:]) for i in range(len(parts))}
    parents = {"/".join(parts[:i]) + "/" for i in range(1, len(parts))}
    rooted = {f"/{name}" for name in (path, *parents)}
    return not names.isdisjoint(ends | parents | rooted)


def checked_paths(paths: list[str], exempt: list[str]) -> list[str]:
    """Return the paths of PATHS that EXEMPT does not cover; more than MAX_PATHS is a CheckError."""
    checked = [path for path in paths if not covered(path, exempt)]
    if len(checked) > MAX_PATHS:
        raise CheckError(f"{len(checked)} non-exempt changed paths, more than {MAX_PATHS}")
    return checked


def findings(paths: list[str], names: set[str], exempt: list[str]) -> list[str]:
    """Return one finding per non-exempt changed path in PATHS that NAMES does not cover, in input order.

    More than MAX_PATHS non-exempt paths is a CheckError.
    """
    checked = checked_paths(paths, exempt)
    named_dirs = {
        str(PurePosixPath(path).parent)
        for path in checked
        if not is_test(path) and named(path, names)
    }
    out = []
    for path in checked:
        if named(path, names):
            continue
        if is_test(path) and str(PurePosixPath(path).parent) in named_dirs:
            continue
        out.append(f"not named in the description: {shown(path)}")
    return out


def main() -> int:
    """Parse arguments, run the check and print findings."""
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument(
        "--body-file", required=True, help="file holding the pull request description"
    )
    parser.add_argument(
        "--paths-file",
        required=True,
        help="file holding the changed paths, NUL-terminated (git diff -z --name-only)",
    )
    parser.add_argument(
        "--config",
        required=True,
        help="Codacy configuration naming the exempt paths; CI passes the base commit's",
    )
    args = parser.parse_args()
    try:
        if missing_module is not None:
            raise CheckError(f"{missing_module}; see tools/ci/pyyaml_venv.sh")
        names = human_names(read_lines(Path(args.body_file)))
        paths = read_paths(Path(args.paths_file))
        found = findings(paths, names, exempt_patterns(Path(args.config)))
    except CheckError as exc:
        print(f"pr_scope_check: cannot run: {exc}", file=sys.stderr)
        return 2
    for finding in found:
        print(f"pr_scope_check: {finding}")
    if found:
        print(
            f"pr_scope_check: {len(found)} changed path(s) the description does not name; name each "
            "with the reason the linked issue needs it, or move it to its own pull request",
            file=sys.stderr,
        )
        return 1
    print(f"pr_scope_check: ok ({len(paths)} changed paths named, exempt or a test beside a named file)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
