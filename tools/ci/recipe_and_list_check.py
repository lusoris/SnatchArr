# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Refuse every shell and-list in the makefiles: under .ONESHELL and sh -e it can hide a failure.

The check reads no shell syntax. Quoted text, conditions and comments are refused too, since telling
them apart needs a shell parser.
"""

from __future__ import annotations

import argparse
import re
import sys
from pathlib import Path
from tempfile import TemporaryDirectory

FILES = (Path("Makefile"), Path(".config/praetor/engine.mk"))
MESSAGE = (
    "a failure left of && does not stop a recipe; use separate lines or a nested if"
)
# A backslash newline joins the two halves of a split operator; make drops the recipe tab after it.
AND = re.compile(r"&(?:\\\n\t?)*&")


def check_files(paths: tuple[Path, ...]) -> tuple[int, str]:
    """Check all inputs and give unreadable files precedence over findings."""
    findings = []
    for path in paths:
        try:
            text = path.read_text(encoding="utf-8")
        except (OSError, UnicodeError) as err:
            return 2, f"recipe and-lists: {path}: {err}"
        findings += [
            f"{path}:{text.count(chr(10), 0, m.start()) + 1}: {MESSAGE}"
            for m in AND.finditer(text)
        ]
    if findings:
        return 1, "\n".join(findings)
    return 0, f"recipe and-lists: {len(paths)} files have none"


def self_test() -> int:
    """Check accepted and refused recipes, their line numbers, and missing input."""
    allowed = (
        "a",
        "cd x\n\ta",
        "(cd x; a)",
        "a &",
        "a 2>&1",
        "a & \\\n\t & b",
        "if a; then b; fi",
        "a || exit $$?",
    )
    refused = (
        "a && b",
        "a&&b",
        "a --self-test \\\n\t&& a",
        "a &\\\n\t& b",
        "cd /missing && a",
        "(a && b; c)",
        "a && b || c || exit $$?",
        "if a;\\\n\tb && c; then d; fi",
        "echo 'a && b'",
        "a # b && c",
    )
    with TemporaryDirectory() as tmp:
        path = Path(tmp) / "Makefile"
        rc, out = check_files((path,))
        if rc != 2 or str(path) not in out:
            raise ValueError(f"missing file: rc={rc}, out={out!r}")
        path.write_text(
            "x:\n" + "".join(f"\t{line}\n" for line in allowed), encoding="utf-8"
        )
        rc, out = check_files((path,))
        if rc != 0:
            raise ValueError(f"allowed recipes: rc={rc}, out={out!r}")
        for line in refused:
            path.write_text(f"# note\nx:\n\t{line}\n\techo reached\n", encoding="utf-8")
            rc, out = check_files((path,))
            want = 3 + line.split("&", 1)[0].count("\n")
            if rc != 1 or out != f"{path}:{want}: {MESSAGE}":
                raise ValueError(f"{line!r}: rc={rc}, out={out!r}")
        for line in (
            "V = a && b",
            "x: ; a && b",
            "define r\na && b\nendef",
            "# a && b",
        ):
            path.write_text(line + "\n", encoding="utf-8")
            if check_files((path,))[0] != 1:
                raise ValueError(f"{line!r} was accepted")
    print(f"recipe and-lists self-test: {len(allowed) + len(refused) + 5} cases passed")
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
