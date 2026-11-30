#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Refuse a pull request that changes a file its description does not name.

The local form of CodeRabbit's pre-merge Out of Scope Changes check (PRs 1267, 1293): the files
a description leaves out are where changes the linked issue did not ask for hide. A changed
path counts as named when the human part of the description (before the first bot section,
HTML comments removed, as pr_body_check.py reads it) holds its full path, its file name, or one
of its parent directories written with a trailing slash. A test file is also covered by a named
file in the same directory. Paths .codacy.yml excludes from analysis are exempt: that list holds
the generated outputs, and codacy_config.py keeps it complete. Exit 0 = no finding,
1 = findings, 2 = the check could not run.
"""

from __future__ import annotations

import argparse
import re
import sys
from pathlib import Path, PurePosixPath

import yaml

sys.path.insert(0, str(Path(__file__).resolve().parent))
from codacy_config import CONFIG, ROOT, covered, load_unique
from func_headers_check import CheckError
from pr_body_check import human_part, read_lines, strip_comments

MAX_PATHS = 2000
TEST_SUFFIXES = ("_test.go", "_test.sh", ".test.ts", ".spec.ts")
TEST_DIRS = frozenset({"testdata", "tests"})


def read_paths(path: Path) -> list[str]:
    """Return the non-blank, stripped lines of PATH; more than MAX_PATHS paths is a CheckError."""
    paths = [line.strip() for line in read_lines(path) if line.strip()]
    if len(paths) > MAX_PATHS:
        raise CheckError(f"{path} lists {len(paths)} paths, more than {MAX_PATHS}")
    return paths


def exempt_patterns(config: Path) -> list[str]:
    """Return the top-level exclude_paths entries of the Codacy configuration CONFIG."""
    try:
        data = load_unique(config.read_text(encoding="utf-8"))
    except (OSError, UnicodeDecodeError, yaml.YAMLError) as exc:
        raise CheckError(f"cannot read {config}: {exc}") from exc
    patterns = data.get("exclude_paths") if isinstance(data, dict) else None
    if not isinstance(patterns, list) or not all(isinstance(p, str) for p in patterns):
        raise CheckError(f"{config} has no exclude_paths list of strings")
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


def mentions(text: str, token: str) -> bool:
    """Report whether TOKEN occurs in TEXT as a whole name, not inside a longer name."""
    return re.search(r"(?<![\w.-])" + re.escape(token) + r"(?![\w-])", text) is not None


def named(path: str, text: str) -> bool:
    """Report whether TEXT names PATH by full path, file name or a parent directory with a trailing slash."""
    pure = PurePosixPath(path)
    if mentions(text, path) or mentions(text, pure.name):
        return True
    return any(
        mentions(text, f"{parent}/") for parent in pure.parents if str(parent) != "."
    )


def findings(paths: list[str], text: str, exempt: list[str]) -> list[str]:
    """Return one finding per changed path TEXT does not name, in input order."""
    checked = [path for path in paths if not covered(path, exempt)]
    named_dirs = {
        str(PurePosixPath(path).parent)
        for path in checked
        if not is_test(path) and named(path, text)
    }
    out = []
    for path in checked:
        if named(path, text):
            continue
        if is_test(path) and str(PurePosixPath(path).parent) in named_dirs:
            continue
        out.append(f"not named in the description: {path}")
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
        help="file listing the changed paths, one per line",
    )
    parser.add_argument(
        "--config",
        default=str(ROOT / CONFIG),
        help="Codacy configuration naming the exempt paths",
    )
    args = parser.parse_args()
    try:
        text = "\n".join(strip_comments(human_part(read_lines(Path(args.body_file)))))
        paths = read_paths(Path(args.paths_file))
        found = findings(paths, text, exempt_patterns(Path(args.config)))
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
    print(f"pr_scope_check: ok ({len(paths)} changed paths named or exempt)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
