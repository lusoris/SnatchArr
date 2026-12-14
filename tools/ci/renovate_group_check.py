# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Refuse a later Renovate packageRule that silently replaces an earlier rule's groupName.

Renovate applies packageRules in declaration order, and a later matching rule overwrites
groupName. For every pair of groupName-setting rules i < j with different groupName values,
this check refuses when rule j covers rule i on every modeled matcher, including custom.regex
dependencies mapped from customManagers datasourceTemplate and depNameTemplate values.

Exit 0 = ok, 1 = input error, 3 = refused.
"""

from __future__ import annotations

import argparse
import json
import os
import stat
import sys
from dataclasses import dataclass
from pathlib import Path

MAX_BYTES = 1 << 20
MAX_TOP_KEYS = 128
MAX_CUSTOM_MANAGERS = 256
MAX_RULES = 512
MAX_RULE_KEYS = 64
MAX_MATCHER_ITEMS = 256

GLOB_CHARS = frozenset("*?[]{}()\\")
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


def read_config(path: Path) -> dict[str, object]:
    """Read bounded regular JSON file PATH with duplicate-key refusal."""
    try:
        with path.open("rb") as handle:
            mode = os.fstat(handle.fileno()).st_mode
            if not stat.S_ISREG(mode):
                raise InputError(f"{path}: expected a regular file")
            raw = handle.read(MAX_BYTES + 1)
    except OSError as error:
        raise InputError(f"cannot read {path}: {error}") from error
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
        if custom_type == "regex":
            managers.append(
                CustomManager(
                    datasource_template=datasource,
                    dep_name_template=dep_name,
                )
            )
    return tuple(managers)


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


def covers_list(
    items_i: tuple[str, ...] | None, items_j: tuple[str, ...] | None
) -> bool:
    """Report whether rule j's matcher list ITEMS_J covers rule i's list ITEMS_I."""
    if items_j is None:
        return True
    if items_i is None or any(item.startswith("!") for item in items_j):
        return False
    literals_j = {item for item in items_j if is_literal(item)}
    return all(is_literal(item) and item in literals_j for item in items_i)


def names_custom_manager(
    rule_i: GroupRule, custom_managers: tuple[CustomManager, ...]
) -> bool:
    """Report whether RULE_I's datasource/depName matchers name a regex customManager."""
    datasources_i = rule_i.matchers.get("matchDatasources")
    dep_names_i = rule_i.matchers.get("matchDepNames")
    if datasources_i is None and dep_names_i is None:
        return False
    ds_literals = (
        {item for item in datasources_i if is_literal(item)}
        if datasources_i is not None
        else None
    )
    dep_literals = (
        {item for item in dep_names_i if is_literal(item)}
        if dep_names_i is not None
        else None
    )
    if (ds_literals is not None and not ds_literals) or (
        dep_literals is not None and not dep_literals
    ):
        return False
    for manager in custom_managers:
        ds_ok = ds_literals is None or manager.datasource_template in ds_literals
        dep_ok = dep_literals is None or manager.dep_name_template in dep_literals
        if ds_ok and dep_ok:
            return True
    return False


def covers_managers(
    rule_i: GroupRule,
    rule_j: GroupRule,
    custom_managers: tuple[CustomManager, ...],
) -> bool:
    """Report whether RULE_J covers RULE_I on matchManagers (including custom.regex mapping)."""
    managers_j = rule_j.matchers.get("matchManagers")
    if managers_j is None:
        return True
    if any(item.startswith("!") for item in managers_j):
        return False
    literals_j = {item for item in managers_j if is_literal(item)}
    managers_i = rule_i.matchers.get("matchManagers")
    if managers_i is not None:
        return all(is_literal(item) and item in literals_j for item in managers_i)
    return "custom.regex" in literals_j and names_custom_manager(
        rule_i, custom_managers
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
