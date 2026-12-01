#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Refuse `command -v` output used in tracked shell test scripts.

Scope: tracked *_test.sh files, skipping tools/**/testdata/**.
Exit 0 = clean, 1 = findings, 2 = the check could not run.
"""

from __future__ import annotations

import argparse
import re
import sys
from pathlib import Path
from types import ModuleType

COMMAND_V = re.compile(r"(?<![\w$-])command[ \t]+-v[ \t]+[^ \t;&|)`]+")
DEVNULL_STDOUT = re.compile(
    r"[ \t]*(?:(?:2>>?[ \t]*\S+|2>&1)[ \t]*)*(?:1|&)?>>?[ \t]*/dev/null(?![\w./-])"
)
FINDING = (
    "command -v output used: the path can be relative (bash prints a relative PATH entry as given,"
    " zsh a bare name for an empty entry) and breaks after cd; call abs_command from tools/ci/test_lib.sh"
)


def shell_reader() -> ModuleType:
    """Return download_retry_check from this file's directory, which python3 -I leaves off sys.path."""
    here = str(Path(__file__).resolve().parent)
    if here not in sys.path:
        sys.path.insert(0, here)
    import download_retry_check

    return download_retry_check


def drop_single_quoted(line: str) -> str:
    """Replace each single-quoted span outside double quotes with '' so its text is never scanned.

    A backslash outside single quotes escapes the next character; inside double quotes a single
    quote is literal.
    """
    kept: list[str] = []
    quote = ""
    escaped = False
    for char in line:
        if quote == "'":
            if char == "'":
                quote = ""
                kept.append(char)
            continue
        kept.append(char)
        if escaped:
            escaped = False
        elif char == "\\":
            escaped = True
        elif char == '"':
            quote = "" if quote == '"' else '"'
        elif char == "'" and not quote:
            quote = "'"
    return "".join(kept)


def line_findings(code: str) -> int:
    """Count `command -v` uses in code whose standard output does not go to /dev/null."""
    return sum(
        1
        for match in COMMAND_V.finditer(code)
        if not DEVNULL_STDOUT.match(code, match.end())
    )


def scan_repository(root: Path) -> tuple[int, list[str]]:
    """Scan tracked test scripts, skipping fixture directories, and collect findings.

    The tracked file list comes from download_retry_check.git_tracked_files (all tracked *.sh, fail closed).
    """
    shell = shell_reader()
    scripts = 0
    findings: list[str] = []
    for rel_path in shell.git_tracked_files(root):
        if not rel_path.endswith("_test.sh"):
            continue
        path = Path(rel_path)
        if path.parts[0] == "tools" and "testdata" in path.parts[1:-1]:
            continue
        scripts += 1
        content = (root / path).read_text(encoding="utf-8")
        for line_no, line in shell.logical_lines(content):
            code = drop_single_quoted(shell.strip_comment(line))
            findings.extend(
                f"{rel_path}:{line_no}: {FINDING}" for _ in range(line_findings(code))
            )
    return scripts, findings


def main() -> int:
    """Run the shell test path check and report findings or an operational error."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--root", type=Path, default=Path("."), help="Repository root directory"
    )
    args = parser.parse_args()
    try:
        scripts, findings = scan_repository(args.root.resolve())
    except (RuntimeError, OSError, ValueError) as exc:
        print(f"shell_test_paths_check: cannot run: {exc}", file=sys.stderr)
        return 2
    if findings:
        for finding in findings:
            print(finding, file=sys.stderr)
        print(
            f"shell_test_paths_check: {len(findings)} command -v capture(s)",
            file=sys.stderr,
        )
        return 1
    print(f"shell_test_paths_check: ok ({scripts} test scripts)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
