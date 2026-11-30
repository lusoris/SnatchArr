#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Refuse a pull request description that leaves out a section or checklist item of the template.

The local form of CodeRabbit's pre-merge Description check (PRs 1331, 1356): the template is read
at run time, so it stays the single source of the headings and checklist items. Text from the
first bot section on (a line starting `## Summary by ` or `<!-- This is an auto-generated
comment`) is ignored, and so are HTML comments, so the template's own hints never fill a
section. An unchecked item passes only with a reason written after it. Exit 0 = no finding,
1 = findings, 2 = the check could not run.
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
MAX_LINES = 5000
COMMENT = re.compile(r"<!--.*?(?:-->|\Z)", re.DOTALL)
CHECKED = ("- [x] ", "- [X] ")
UNCHECKED = "- [ ] "


def read_lines(path: Path) -> list[str]:
    """Return the UTF-8 lines of PATH; a missing file or more than MAX_LINES lines is a CheckError."""
    try:
        lines = path.read_text(encoding="utf-8").splitlines()
    except (OSError, UnicodeDecodeError) as exc:
        raise CheckError(f"cannot read {path}: {exc}") from exc
    if len(lines) > MAX_LINES:
        raise CheckError(f"{path} has {len(lines)} lines, more than {MAX_LINES}")
    return lines


def template_parts(lines: list[str]) -> tuple[list[str], list[str]]:
    """Return the template's `## ` headings and `- [ ] ` checklist items, in order."""
    headings = [line[3:].strip() for line in lines if line.startswith("## ")]
    items = [
        line[len(UNCHECKED) :].strip() for line in lines if line.startswith(UNCHECKED)
    ]
    if not headings:
        raise CheckError("template has no ## heading")
    return headings, items


def human_part(lines: list[str]) -> list[str]:
    """Return the lines before the first bot section."""
    for index, line in enumerate(lines):
        if line.startswith(BOT_MARKERS):
            return lines[:index]
    return lines


def strip_comments(lines: list[str]) -> list[str]:
    """Return LINES with every <!-- ... --> span removed, spans across lines and an unclosed one included."""
    return COMMENT.sub("", "\n".join(lines)).split("\n")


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
    template = strip_comments(template_lines)
    headings, items = template_parts(template)
    body = strip_comments(human_part(body_lines))
    present = {line.rstrip() for line in body}
    out = []
    for heading in headings:
        if f"## {heading}" not in present:
            out.append(f"missing section: ## {heading}")
            continue
        has_items = any(
            line.startswith(UNCHECKED) for line in section(template, heading)
        )
        if not has_items and not section(body, heading):
            out.append(f"empty section: ## {heading}")
    for item in items:
        finding = item_finding(body, item)
        if finding:
            out.append(finding)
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
