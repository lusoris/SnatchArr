#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Refuse a pull request that changes a file its description does not name.

The local form of CodeRabbit's pre-merge Out of Scope Changes check (PRs 1267, 1293): the files
a description leaves out are where changes the linked issue did not ask for hide. A changed
path counts as named when the visible text of the description (before the first bot section and
without HTML comments and image alt text, parsed as pr_body_check.py parses it) holds its full
path, its file name alone, the end of its path from a directory name on (snatch/runs.go), or one
of its parent directories written from the repository root with a trailing slash. Text inside a
longer path names nothing: web/src/lib/api/ is not api/. A test file is also covered by a
file in the same directory that is itself changed, not exempt, no test file and named; naming an
unchanged or exempt file there covers nothing. Paths the Codacy configuration excludes from
analysis are exempt: that list holds the generated outputs, and codacy_config.py keeps it
complete. Only exact paths and "dir/**" entries are understood; any other pattern stops the check.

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

import yaml

sys.path.insert(0, str(Path(__file__).resolve().parent))
from codacy_config import covered, load_unique
from func_headers_check import CheckError
from pr_body_check import (
    _bot_stop,
    _html_block_text,
    load_parser,
    read_lines,
    visible_text,
)

MAX_PATHS = 2000
TEST_SUFFIXES = ("_test.go", "_test.py", "_test.sh", ".test.ts", ".spec.ts")
TEST_DIRS = frozenset({"testdata", "tests"})
GLOB_CHARS = frozenset("*?[]{}!\\")


def human_text(lines: list[str]) -> str:
    """Return the visible text of the description LINES before its first bot section."""
    tokens = load_parser().parse("\n".join(lines) + "\n")
    parts: list[str] = []
    for idx, tok in enumerate(tokens):
        if _bot_stop(tokens, idx):
            break
        if tok.type == "html_block":
            parts.append(_html_block_text(tok.content))
        elif tok.type in ("fence", "code_block"):
            parts.append(tok.content)
        elif tok.type == "inline":
            words = [child for child in tok.children or () if child.type != "image"]
            parts.append(visible_text(tok.copy(children=words)))
    return "\n".join(parts)


def read_paths(path: Path) -> list[str]:
    """Return the NUL-terminated paths of PATH (git diff -z --name-only), each name unchanged.

    A missing file, a last entry without its NUL or more than MAX_PATHS paths is a CheckError.
    """
    try:
        raw = path.read_bytes()
    except OSError as exc:
        raise CheckError(f"cannot read {path}: {exc}") from exc
    *entries, rest = raw.split(b"\0")
    if rest:
        raise CheckError(f"{path} does not end with NUL; write it with git diff -z")
    if len(entries) > MAX_PATHS:
        raise CheckError(f"{path} lists {len(entries)} paths, more than {MAX_PATHS}")
    return [entry.decode("utf-8", "surrogateescape") for entry in entries]


def shown(path: str) -> str:
    """Return PATH for a one-line message, escaped when it holds a character that does not print."""
    return path if path.isprintable() else ascii(path)


def supported(pattern: str) -> bool:
    """Report whether PATTERN is an exact path or "dir/**", the two forms covered() understands."""
    base = pattern.removesuffix("/**")
    return bool(base) and GLOB_CHARS.isdisjoint(base)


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


def mentions(text: str, token: str) -> bool:
    """Report whether TOKEN occurs in TEXT as a whole name, not inside a longer name or path.

    A leading ./ is allowed. A dot after TOKEN ends a sentence unless a name character follows it
    (server.go.bak).
    """
    pattern = r"(?<![\w./-])(?:\./)?" + re.escape(token) + r"(?![\w-]|\.[\w-])"
    return re.search(pattern, text) is not None


def named(path: str, text: str) -> bool:
    """Report whether TEXT names PATH: its path, an end of it, or a parent directory with a slash."""
    pure = PurePosixPath(path)
    parts = pure.parts
    if any(mentions(text, "/".join(parts[i:])) for i in range(len(parts))):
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
        text = human_text(read_lines(Path(args.body_file)))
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
