# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Refuse a later Renovate packageRule that silently replaces an earlier rule's groupName.

Renovate applies packageRules in declaration order, and a later matching rule overwrites
groupName. For every pair of groupName-setting rules i < j with different groupName values,
this check refuses when rule j covers rule i on every modeled matcher, including custom.regex
dependencies mapped from customManagers datasourceTemplate and depNameTemplate values.

List coverage follows Renovate's regex-or-glob list match and decides only equal patterns (compared
without case unless a regex), `*` and `!` patterns, so a glob or regex of the later list that
matches a different literal or glob of the earlier list is not decided and goes unreported.
The check reads the local file only: preset (`extends`) group rules are out of scope, because
local rules replace them by design.

Exit 0 = ok, 1 = input error, 3 = refused.
"""

from __future__ import annotations

import argparse
import json
import os
import re
import stat
import sys
import threading
from dataclasses import dataclass
from pathlib import Path

MAX_BYTES = 1 << 20
MAX_TOP_KEYS = 128
MAX_CUSTOM_MANAGERS = 256
MAX_RULES = 512
MAX_RULE_KEYS = 64
MAX_MATCHER_ITEMS = 256
READ_DEADLINE_SECONDS = 10.0

REGEX_PATTERN = re.compile(r"!?/.*/i?", re.DOTALL)
OPEN_FLAGS = (
    os.O_RDONLY
    | getattr(os, "O_NONBLOCK", 0)
    | getattr(os, "O_CLOEXEC", 0)
    | getattr(os, "O_BINARY", 0)
)
PLAIN_SEGMENT = re.compile(r"[A-Za-z0-9_.@+-]+")
GLOB_CHARS = frozenset("*?[]{}()\\")
ASCII_LOWER = str.maketrans("ABCDEFGHIJKLMNOPQRSTUVWXYZ", "abcdefghijklmnopqrstuvwxyz")
LIST_MATCHERS = (
    "matchDepNames",
    "matchDatasources",
    "matchFileNames",
    "matchPackageNames",
    "matchUpdateTypes",
)
SUPPORTED_MATCHERS = frozenset(("matchManagers", *LIST_MATCHERS))


class InputError(ValueError):
    """Raised when renovate.json cannot be read, parsed or validated within modeled bounds."""


@dataclass(frozen=True)
class CustomManager:
    """Modeled template fields of one regex customManagers entry."""

    datasource_template: str | None
    dep_name_template: str | None
    package_name_template: str | None


@dataclass(frozen=True)
class GroupRule:
    """One groupName-setting packageRule with its 0-based index and validated matchers."""

    index: int
    group_name: str | None
    matchers: dict[str, tuple[str, ...]]


def no_duplicate_keys(pairs: list[tuple[str, object]]) -> dict[str, object]:
    """Build a JSON object from PAIRS while refusing duplicate keys or oversized mappings."""
    if len(pairs) > MAX_TOP_KEYS:
        raise InputError(f"JSON object has {len(pairs)} keys, exceeding {MAX_TOP_KEYS}")
    result: dict[str, object] = {}
    for key, value in pairs:
        if key in result:
            raise InputError(f"duplicate JSON key {key!r}")
        result[key] = value
    return result


def close_descriptor(path: Path, descriptor: int) -> None:
    """Close DESCRIPTOR of PATH, wrapping a failure as an input error."""
    try:
        os.close(descriptor)
    except OSError as error:
        raise InputError(f"cannot close {path}: {error}") from error


def read_open_file(path: Path) -> bytes:
    """Return at most MAX_BYTES + 1 bytes of regular file PATH without blocking on a FIFO."""
    try:
        descriptor = os.open(path, OPEN_FLAGS)
    except OSError as error:
        raise InputError(f"cannot read {path}: {error}") from error
    try:
        if not stat.S_ISREG(os.fstat(descriptor).st_mode):
            raise InputError(f"{path}: expected a regular file")
        with os.fdopen(descriptor, "rb", closefd=False) as handle:
            data = handle.read(MAX_BYTES + 1)
    except OSError as error:
        read_error = InputError(f"cannot read {path}: {error}")
        try:
            close_descriptor(path, descriptor)
        except InputError as close_error:
            raise close_error from read_error
        raise read_error from error
    except InputError:
        close_descriptor(path, descriptor)
        raise
    close_descriptor(path, descriptor)
    return data


def read_regular_file(path: Path) -> bytes:
    """Run read_open_file for PATH in a daemon thread bounded by READ_DEADLINE_SECONDS."""
    outcome: list[bytes | InputError] = []

    def work() -> None:
        """Store the bytes of PATH, or the input error reading it raised, in OUTCOME."""
        try:
            outcome.append(read_open_file(path))
        except InputError as error:
            outcome.append(error)

    worker = threading.Thread(target=work, daemon=True)
    worker.start()
    worker.join(READ_DEADLINE_SECONDS)
    if worker.is_alive() or not outcome:
        raise InputError(
            f"{path}: read did not finish within {READ_DEADLINE_SECONDS} s"
        )
    result = outcome[0]
    if isinstance(result, InputError):
        raise result
    return result


def read_config(path: Path) -> dict[str, object]:
    """Read bounded regular JSON file PATH with duplicate-key refusal."""
    raw = read_regular_file(path)
    if len(raw) > MAX_BYTES:
        raise InputError(f"{path} exceeds the {MAX_BYTES}-byte limit")
    if b"\0" in raw:
        raise InputError(f"{path}: binary NUL byte is not allowed")
    try:
        text = raw.decode("utf-8")
    except UnicodeDecodeError as error:
        raise InputError(f"cannot decode {path} as UTF-8: {error}") from error
    try:
        parsed = json.loads(text, object_pairs_hook=no_duplicate_keys)
    except ValueError as error:
        raise InputError(f"cannot parse {path}: {error}") from error
    if not isinstance(parsed, dict):
        raise InputError(f"{path}: top-level JSON value must be an object")
    return parsed


def optional_nonempty_str(
    mapping: dict[str, object], key: str, where: str
) -> str | None:
    """Return optional non-empty string KEY from MAPPING, or None when absent."""
    if key not in mapping:
        return None
    value = mapping[key]
    if not isinstance(value, str) or not value:
        raise InputError(f"{where}.{key} must be a non-empty string")
    return value


def parse_custom_managers(config: dict[str, object]) -> tuple[CustomManager, ...]:
    """Extract regex customManagers entries from top-level CONFIG."""
    if "customManagers" not in config:
        return ()
    raw_list = config["customManagers"]
    if not isinstance(raw_list, list):
        raise InputError("customManagers must be a list")
    if len(raw_list) > MAX_CUSTOM_MANAGERS:
        raise InputError(
            f"customManagers has {len(raw_list)} entries, exceeding {MAX_CUSTOM_MANAGERS}"
        )
    managers: list[CustomManager] = []
    for index, entry in enumerate(raw_list):
        where = f"customManagers[{index}]"
        if not isinstance(entry, dict):
            raise InputError(f"{where} must be an object")
        if len(entry) > MAX_RULE_KEYS:
            raise InputError(f"{where} exceeds {MAX_RULE_KEYS} keys")
        custom_type = optional_nonempty_str(entry, "customType", where) or "regex"
        datasource = optional_nonempty_str(entry, "datasourceTemplate", where)
        dep_name = optional_nonempty_str(entry, "depNameTemplate", where)
        package_name = optional_nonempty_str(entry, "packageNameTemplate", where)
        if custom_type == "regex":
            managers.append(
                CustomManager(
                    datasource_template=datasource,
                    dep_name_template=dep_name,
                    package_name_template=package_name_of(
                        entry, package_name, dep_name
                    ),
                )
            )
    return tuple(managers)


def package_name_of(
    entry: dict[str, object], template: str | None, dep_name: str | None
) -> str | None:
    """Return the packageName Renovate gives ENTRY's dependencies; None when a capture decides it."""
    if template is not None:
        return template
    strings = entry.get("matchStrings")
    if isinstance(strings, list) and any(
        not isinstance(item, str) or "<packageName>" in item for item in strings
    ):
        return None
    return dep_name


def parse_matcher_list(raw: object, where: str) -> tuple[str, ...]:
    """Validate one non-empty string list matcher value at WHERE."""
    if not isinstance(raw, list) or not raw:
        raise InputError(f"{where} must be a non-empty list of strings")
    if len(raw) > MAX_MATCHER_ITEMS:
        raise InputError(f"{where} has {len(raw)} items, exceeding {MAX_MATCHER_ITEMS}")
    for item in raw:
        if not isinstance(item, str) or not item:
            raise InputError(f"{where} must contain only non-empty strings")
    return tuple(raw)


def parse_group_rule(index: int, entry: object) -> GroupRule | None:
    """Validate packageRules[INDEX] and return a GroupRule when it sets groupName."""
    where = f"packageRules[{index}]"
    if not isinstance(entry, dict):
        raise InputError(f"{where} must be an object")
    if len(entry) > MAX_RULE_KEYS:
        raise InputError(f"{where} exceeds {MAX_RULE_KEYS} keys")
    if "groupName" not in entry:
        return None
    group_name = entry["groupName"]
    if group_name is not None and (not isinstance(group_name, str) or not group_name):
        raise InputError(f"{where}.groupName must be a non-empty string or null")
    matchers: dict[str, tuple[str, ...]] = {}
    for key, value in entry.items():
        if key.startswith(("match", "exclude")):
            if key not in SUPPORTED_MATCHERS:
                raise InputError(f"{where}: unsupported matcher key {key!r}")
            matchers[key] = parse_matcher_list(value, f"{where}.{key}")
    return GroupRule(index=index, group_name=group_name, matchers=matchers)


def parse_group_rules(config: dict[str, object]) -> tuple[GroupRule, ...]:
    """Extract all groupName-setting rules from top-level CONFIG."""
    if "packageRules" not in config:
        return ()
    raw_rules = config["packageRules"]
    if not isinstance(raw_rules, list):
        raise InputError("packageRules must be a list")
    if len(raw_rules) > MAX_RULES:
        raise InputError(
            f"packageRules has {len(raw_rules)} entries, exceeding {MAX_RULES}"
        )
    rules: list[GroupRule] = []
    for index, entry in enumerate(raw_rules):
        parsed = parse_group_rule(index, entry)
        if parsed is not None:
            rules.append(parsed)
    return tuple(rules)


def is_literal(pattern: str) -> bool:
    """Report whether Renovate treats PATTERN as a positive exact literal."""
    return (
        bool(pattern)
        and not pattern.startswith(("!", "/", "#"))
        and not GLOB_CHARS.intersection(pattern)
    )


def pattern_key(pattern: str) -> str:
    """Return PATTERN as Renovate compares it: as written for a regex, else without case."""
    if REGEX_PATTERN.fullmatch(pattern):
        return pattern
    return ascii_fold(pattern)


def split_patterns(
    items: tuple[str, ...] | None,
) -> tuple[frozenset[str], frozenset[str]]:
    """Return the positive and the `!` pattern keys of ITEMS; an absent list has none."""
    if items is None:
        return frozenset(), frozenset()
    positive = frozenset(
        pattern_key(item) for item in items if not item.startswith("!")
    )
    negative = frozenset(pattern_key(item) for item in items if item.startswith("!"))
    return positive, negative


def covers_list(
    items_i: tuple[str, ...] | None, items_j: tuple[str, ...] | None
) -> bool:
    """Report whether list ITEMS_J matches everything list ITEMS_I matches, as far as decided."""
    positive_i, negative_i = split_patterns(items_i)
    positive_j, negative_j = split_patterns(items_j)
    if not exclusions_spare(negative_j - negative_i, positive_i):
        return False
    if not positive_j or "*" in positive_j:
        return True
    return bool(positive_i) and positive_i <= positive_j


def exclusions_spare(extra: frozenset[str], positive_i: frozenset[str]) -> bool:
    """Report whether `!` keys EXTRA decidedly leave every value of literal keys POSITIVE_I."""
    if not extra:
        return True
    if not positive_i or not all(plain_literal(key) for key in positive_i):
        return False
    literals = [key[1:] for key in extra]
    return all(
        plain_literal(literal) and literal not in positive_i for literal in literals
    )


def plain_literal(key: str) -> bool:
    """Report whether KEY is a literal minimatch compares as written: allow-listed segments only.

    Every `/` segment must be non-empty, neither `.` nor `..`, and drawn from PLAIN_SEGMENT;
    anything else (repeated or edge slashes, parent references, other characters) is undecided.
    """
    if not is_literal(key):
        return False
    return all(
        PLAIN_SEGMENT.fullmatch(segment) and segment not in (".", "..")
        for segment in key.split("/")
    )


def ascii_fold(text: str) -> str:
    """Lower-case the ASCII letters of TEXT only; minimatch folds nothing else the way casefold() does."""
    return text.translate(ASCII_LOWER)


def restricts(items: tuple[str, ...] | None) -> bool:
    """Report whether ITEMS positively restricts a value (a present list without `*`)."""
    if items is None:
        return False
    positive = [item for item in items if not item.startswith("!")]
    return bool(positive) and "*" not in positive


def excluded_or_unknown(items: tuple[str, ...], value: str | None) -> bool:
    """Report whether a `!` item of ITEMS excludes VALUE or cannot be decided for it."""
    for item in items:
        if not item.startswith("!"):
            continue
        literal = item[1:]
        if value is None or not plain_literal(literal):
            return True
        if ascii_fold(literal) == ascii_fold(value):
            return True
    return False


def names_value(items: tuple[str, ...] | None, value: str | None) -> bool:
    """Report whether the matcher ITEMS decidedly admits template VALUE; undecided is False."""
    if items is None:
        return True
    if value is not None and not value.isascii():
        return False
    if excluded_or_unknown(items, value):
        return False
    if not restricts(items):
        return True
    if value is None:
        return False
    literals = {
        ascii_fold(item) for item in items if item.isascii() and is_literal(item)
    }
    return ascii_fold(value) in literals


def names_custom_manager(
    rule_i: GroupRule, custom_managers: tuple[CustomManager, ...]
) -> bool:
    """Report whether RULE_I's datasource/depName matchers name a regex customManager."""
    datasources = rule_i.matchers.get("matchDatasources")
    dep_names = rule_i.matchers.get("matchDepNames")
    package_names = rule_i.matchers.get("matchPackageNames")
    if not any(restricts(items) for items in (datasources, dep_names, package_names)):
        return False
    return any(
        names_value(datasources, manager.datasource_template)
        and names_value(dep_names, manager.dep_name_template)
        and names_value(package_names, manager.package_name_template)
        for manager in custom_managers
    )


def covers_managers(
    rule_i: GroupRule,
    rule_j: GroupRule,
    custom_managers: tuple[CustomManager, ...],
) -> bool:
    """Report whether RULE_J covers RULE_I on matchManagers (including custom.regex mapping)."""
    managers_i = rule_i.matchers.get("matchManagers")
    managers_j = rule_j.matchers.get("matchManagers")
    if covers_list(managers_i, managers_j):
        return True
    if managers_i is not None or managers_j is None:
        return False
    positive_j, negative_j = split_patterns(managers_j)
    return (
        not negative_j
        and "custom.regex" in positive_j
        and names_custom_manager(rule_i, custom_managers)
    )


def rule_covers(
    rule_i: GroupRule,
    rule_j: GroupRule,
    custom_managers: tuple[CustomManager, ...],
) -> bool:
    """Report whether later RULE_J covers earlier RULE_I across every modeled matcher."""
    if not covers_managers(rule_i, rule_j, custom_managers):
        return False
    return all(
        covers_list(rule_i.matchers.get(key), rule_j.matchers.get(key))
        for key in LIST_MATCHERS
    )


def check_config(path: Path) -> int:
    """Check renovate.json at PATH for shadowed groupName rules and return exit code."""
    config = read_config(path)
    custom_managers = parse_custom_managers(config)
    rules = parse_group_rules(config)
    refusals: list[str] = []
    for pos, rule_i in enumerate(rules):
        for rule_j in rules[pos + 1 :]:
            if rule_i.group_name == rule_j.group_name:
                continue
            if rule_covers(rule_i, rule_j, custom_managers):
                refusals.append(
                    f"refused: packageRules[{rule_j.index}] "
                    f"(groupName {json.dumps(rule_j.group_name)}) covers "
                    f"packageRules[{rule_i.index}] "
                    f"(groupName {json.dumps(rule_i.group_name)}) and replaces its groupName"
                )
    for line in refusals:
        print(line)
    if refusals:
        return 3
    print(f"ok: {path} ({len(rules)} group rules checked)")
    return 0


def resolve_target(path: Path | None, config_opt: Path | None, root: Path) -> Path:
    """Resolve the single renovate.json target path from CLI arguments."""
    if path is not None and config_opt is not None:
        raise InputError("pass either positional path or --config, not both")
    if config_opt is not None:
        return config_opt
    if path is not None:
        return path
    return root / "renovate.json"


def main() -> int:
    """Parse CLI arguments and run the Renovate group order check."""
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument(
        "path",
        nargs="?",
        type=Path,
        help="path to renovate.json (default: <root>/renovate.json)",
    )
    parser.add_argument(
        "--config",
        dest="config_opt",
        type=Path,
        help="explicit path to renovate.json",
    )
    parser.add_argument(
        "--root",
        type=Path,
        default=Path("."),
        help="repository root when no file path is given (default: .)",
    )
    args = parser.parse_args()
    try:
        target = resolve_target(args.path, args.config_opt, args.root)
        return check_config(target)
    except InputError as error:
        print(f"error: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
