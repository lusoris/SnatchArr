# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Refuse a Makefile whose .PHONY list and command targets disagree.

A command target missing from .PHONY stops running once a file of its name exists. A
.PHONY name without a rule is a leftover of a rename or removal. Both directions are
compared, over logical lines (a backslash joins the next line):
1. Every command target must be in .PHONY. A target is a command when its name holds only
   letters, digits, "_" and "-"; a name with "/", "." or "%" is a file or pattern rule.
2. Every .PHONY name must have a rule.
Included makefiles are not read, and a target built from a variable is refused: the check
cannot name it.
Exit 0 = ok, 1 = input error, 3 = refused.
"""

from __future__ import annotations

import argparse
import re
import sys
from pathlib import Path

DEFAULT_MAKEFILE = Path("Makefile")
MAX_LINES = 16384
PHONY = ".PHONY"
# "targets:" or "targets::"; ":=", "::=" and ":::=" are assignments.
RULE = re.compile(r"^(?P<targets>[^\s:=#][^:=#]*?)\s*(?:&:|::?)(?![:=])(?P<rest>.*)$")
TARGET_ASSIGNMENT = re.compile(
    r"^\s*(?:(?:export|override|private)\s+)*[\w.-]+\s*(?:[?+!]|:{1,3})?="
)
COMMAND = re.compile(r"^[A-Za-z0-9_-]+$")


class InputError(Exception):
    """The Makefile cannot be read or is out of bounds."""


def logical_lines(text: str) -> list[tuple[int, str]]:
    """Join continued lines; return (first line number, text) pairs."""
    physical = text.splitlines()
    if len(physical) > MAX_LINES:
        raise InputError(f"more than {MAX_LINES} lines")
    joined: list[tuple[int, str]] = []
    continued = False
    for number, line in enumerate(physical, start=1):
        body = line.removesuffix("\\")
        if continued:
            first, before = joined[-1]
            joined[-1] = (first, f"{before} {body.strip()}")
        else:
            joined.append((number, body))
        continued = body != line
    return joined


def rules(text: str) -> tuple[dict[str, int], dict[str, int]]:
    """Return the rule targets and the .PHONY names, each with the line of its first use."""
    targets: dict[str, int] = {}
    phony: dict[str, int] = {}
    in_define = False
    for number, line in logical_lines(text):
        word = line.split(maxsplit=1)[0] if line.strip() else ""
        if in_define or word == "define":
            in_define = word != "endef"
            continue
        match = None if line.startswith("\t") else RULE.match(line)
        if match is None:
            continue
        names = match["targets"].split()
        rest = match["rest"].split("#", 1)[0]
        if names == [PHONY]:
            for name in rest.split():
                phony.setdefault(name, number)
        elif not TARGET_ASSIGNMENT.match(rest):
            for name in names:
                targets.setdefault(name, number)
    return targets, phony


def findings(text: str) -> list[str]:
    """Return one line per disagreement between the rules and .PHONY."""
    targets, phony = rules(text)
    if not phony:
        raise InputError("no .PHONY names found")
    found = [
        f"line {line}: target {name} is built from a variable; name it literally"
        for name, line in targets.items()
        if "$" in name
    ]
    found += [
        f"line {line}: target {name} is not in .PHONY; a file named {name} would stop it from running"
        for name, line in targets.items()
        if COMMAND.match(name) and name not in phony
    ]
    found += [
        f"line {line}: .PHONY names {name}, which has no rule"
        for name, line in phony.items()
        if name not in targets
    ]
    return found


def main() -> int:
    """Check one Makefile and report every finding."""
    parser = argparse.ArgumentParser(
        description="Refuse a Makefile whose .PHONY list and command targets disagree."
    )
    parser.add_argument("makefile", nargs="?", type=Path, default=DEFAULT_MAKEFILE)
    path = parser.parse_args().makefile
    try:
        text = path.read_text(encoding="utf-8")
        found = findings(text)
    except (OSError, UnicodeDecodeError, InputError) as error:
        print(f"makefile_phony_check: {path}: {error}", file=sys.stderr)
        return 1
    for finding in found:
        print(f"makefile_phony_check: {path}: {finding}", file=sys.stderr)
    if found:
        return 3
    print(f"makefile_phony_check: ok: {path}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
