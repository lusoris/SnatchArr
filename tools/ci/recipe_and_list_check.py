# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Refuse Make recipe and-lists that can hide failures under .ONESHELL and sh -e."""

from __future__ import annotations

import argparse
import re
import sys
from collections.abc import Iterator
from pathlib import Path
from tempfile import TemporaryDirectory

FILES = (Path("Makefile"), Path(".config/praetor/engine.mk"))
MESSAGE = "a failure left of && does not stop this recipe; use two lines"
QUOTED = re.compile(r"""'[^']*'|"(?:[^"\\]|\\.)*"|\\.""")
COMMENT = re.compile(r"(?<![^\s;&|()])#")
CD = re.compile(r"cd\s+[^\s;&|<>]+")
EXIT = re.compile(r"\|\|\s*exit\s+\$\$\?\s*$")
CONDITION = re.compile(r"(?:if|elif|while|until)\s")
BODY = re.compile(r"(?:then|do)(?:\s|$)")


def recipe_lines(text: str) -> Iterator[tuple[int, str]]:
    """Join continuations before testing the first physical line for a recipe tab."""
    parts: list[str] = []
    start = 1
    for number, line in enumerate(text.splitlines(), 1):
        if parts:
            line = line.removeprefix("\t")
        else:
            start = number
        if (len(line) - len(line.rstrip("\\"))) % 2:
            parts.append(line[:-1])
            continue
        parts.append(line)
        if parts[0].startswith("\t"):
            yield start, "".join(parts)
        parts.clear()
    if parts and parts[0].startswith("\t"):
        yield start, "".join(parts)


def top_level(line: str) -> str:
    """Mask quoted words, escapes and balanced groups, preserving word boundaries."""
    line = COMMENT.split(QUOTED.sub("X", line), maxsplit=1)[0]
    parts = []
    depth = start = 0
    for match in re.finditer(r"[()]", line):
        if match[0] == "(":
            if depth == 0:
                opening = match.start()
            depth += 1
        elif depth:
            depth -= 1
            if depth == 0:
                parts.extend((line[start:opening], "X"))
                start = match.end()
    return "".join(parts) + line[start:]


def unsafe(line: str) -> bool:
    """Allow a single cd prefix, a final exit guard, or tests before then/do."""
    shell = top_level(line.strip().lstrip("@+-")).strip().removesuffix(";;")
    left, _, right = shell.partition("&&")
    if CD.fullmatch(left.strip()) and "&&" not in right:
        return False
    commands = re.split(r";|(?<![&<>])&(?!&)", shell)
    condition = False
    for index, command in enumerate(commands):
        command = command.lstrip()
        if CONDITION.match(command):
            condition = True
        elif BODY.match(command):
            condition = False
        if "&&" not in command or condition:
            continue
        if index != len(commands) - 1 or not EXIT.search(command):
            return True
    return False


def check_files(paths: tuple[Path, ...]) -> tuple[int, str]:
    """Check all inputs and give unreadable files precedence over findings."""
    count = 0
    findings = []
    for path in paths:
        try:
            text = path.read_text(encoding="utf-8")
        except (OSError, UnicodeError) as err:
            return 2, f"recipe and-lists: {path}: {err}"
        for number, line in recipe_lines(text):
            count += 1
            if "&&" in line and unsafe(line):
                findings.append(f"{path}:{number}: {MESSAGE}")
    if findings:
        return 1, "\n".join(findings)
    return 0, f"recipe and-lists: {count} recipe lines checked"


def self_test() -> int:
    """Check accepted and refused recipes, their line numbers, and missing input."""
    allowed = (
        "a --self-test",
        "a",
        "cd x && a",
        'cd "two words" && a',
        "a && b || exit $$?",
        "*) a && b || exit $$? ;;",
        "echo 'a && b'",
        'echo "c && d"',
        "(a && (b && c))",
        "if a && b; then c; fi",
        "if a; b && c; then d; fi",
        "elif a && b; then c",
        "while a && b; do c; done",
        "until a && b; do c; done",
    )
    refused = (
        "a --self-test && a",
        '"$$python" -I check.py --self-test && "$$python" -I check.py',
        "cd x && a && b",
        "cd x y && a",
        "a --self-test \\\n\t&& a",
        "a &\\\n\t& b",
        "a && b || exit 0",
        "a && b; c || exit $$?",
        "a && b # || exit $$?",
        'echo "a && b" && c',
        "(a && b) && c",
        "if a && b; then c && d; fi",
        "while a; do b && c; done",
    )
    with TemporaryDirectory() as tmp:
        path = Path(tmp) / "Makefile"
        rc, out = check_files((path,))
        if rc != 2 or str(path) not in out:
            raise ValueError(f"missing file: rc={rc}, out={out!r}")
        source = "VAR = a && b\nx:\n" + "".join(f"\t{line}\n" for line in allowed)
        path.write_text(source, encoding="utf-8")
        rc, out = check_files((path,))
        if rc != 0 or out != f"recipe and-lists: {len(allowed)} recipe lines checked":
            raise ValueError(f"allowed recipes: rc={rc}, out={out!r}")
        for line in refused:
            path.write_text(f"x:\n\t{line}\n\techo reached\n", encoding="utf-8")
            rc, out = check_files((path,))
            if rc != 1 or out != f"{path}:2: {MESSAGE}":
                raise ValueError(f"{line!r}: rc={rc}, out={out!r}")
    print(f"recipe and-lists self-test: {len(allowed) + len(refused) + 1} cases passed")
    return 0


def main(argv: list[str] | None = None) -> int:
    """Check the repository makefiles or exercise the planted cases."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--self-test", action="store_true")
    if parser.parse_args(argv).self_test:
        try:
            return self_test()
        except (OSError, ValueError) as err:
            print(f"recipe and-lists self-test: {err}", file=sys.stderr)
            return 1
    rc, out = check_files(FILES)
    print(out, file=sys.stdout if rc == 0 else sys.stderr)
    return rc


if __name__ == "__main__":
    sys.exit(main())
