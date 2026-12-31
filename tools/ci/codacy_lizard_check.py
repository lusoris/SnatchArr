#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Mirror Codacy's two enabled Lizard 1.24.0 patterns over tracked source files.

The baseline is a dated, shrink-only record. A missing or larger measured finding,
expired exception, or stale record fails. A tracked file absent from the worktree is
skipped and counted, so its record is stale. --base-ref compares the baseline with a
commit's baseline; --self-test replays strict threshold boundaries offline.
"""

from __future__ import annotations

import argparse
import fnmatch
import json
import os
import re
import subprocess  # nosec B404  # fixed git argv, no shell or network
import sys
import tempfile
from collections.abc import Iterable
from contextlib import redirect_stderr
from datetime import UTC, date, datetime, timedelta
from importlib.metadata import version
from io import StringIO
from pathlib import Path
from types import SimpleNamespace

import lizard
import yaml
from lizard_languages import get_reader_for

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(Path(__file__).resolve().parent))
from codacy_config import load_unique

BASELINE = "tools/ci/codacy_lizard/baseline.json"
FILE_PATTERN = "Lizard_file-nloc-medium"
PARAM_PATTERN = "Lizard_parameter-count-medium"
LIMITS = {FILE_PATTERN: 1000, PARAM_PATTERN: 12}
# Measured on Codacy cloud: these generated lockfiles use Lizard's C-like fallback reader.
CODACY_FALLBACK_NAMES = {"Cargo.lock", "package-lock.json", "pnpm-lock.yaml"}
DAYS = {"B": 3, "C": 10, "D": 120}
FIELDS = {
    "patternId",
    "filePath",
    "functionName",
    "value",
    "entered",
    "expires",
    "category",
    "issue",
    "reason",
}
RECORD_FIELDS = ("entered", "category", "issue", "reason")
RANK_RE = re.compile(r"#[0-9]+$")
REF_RE = re.compile(r"[A-Za-z0-9][A-Za-z0-9._/~^-]{0,199}")
ISSUE_RE = re.compile(r"[1-9][0-9]{0,5}")
REASON_CHARS = (20, 300)


class CheckError(Exception):
    """Refuse a scan or baseline whose result cannot be trusted."""


def git(*args: str) -> bytes:
    """Run bounded, local-only git commands at the repository root."""
    try:
        result = subprocess.run(
            ["git", *args], cwd=ROOT, capture_output=True, timeout=30, check=False
        )  # nosec B603  # fixed git subcommands; no shell
    except (OSError, subprocess.TimeoutExpired) as err:
        raise CheckError(f"git {args[0]} failed: {err}") from err
    if result.returncode:
        raise CheckError(
            f"git {args[0]} failed: {result.stderr.decode(errors='replace').strip()}"
        )
    return result.stdout


def parse_exclusions(text: str) -> list[str]:
    """Parse and validate both Codacy exclude_paths lists with duplicate-key refusal."""
    try:
        config = load_unique(text)
    except yaml.YAMLError as err:
        raise CheckError(f".codacy.yml: cannot parse exclusions: {err}") from err
    if not isinstance(config, dict) or "exclude_paths" not in config:
        raise CheckError(".codacy.yml: missing top-level exclude_paths")
    engines = config.get("engines")
    if not isinstance(engines, dict) or "lizard" not in engines:
        raise CheckError(".codacy.yml: missing engines.lizard.exclude_paths")
    lizard_config = engines["lizard"]
    if not isinstance(lizard_config, dict) or "exclude_paths" not in lizard_config:
        raise CheckError(".codacy.yml: missing engines.lizard.exclude_paths")

    patterns = []
    for label, values in (
        ("exclude_paths", config["exclude_paths"]),
        ("engines.lizard.exclude_paths", lizard_config["exclude_paths"]),
    ):
        if not isinstance(values, list):
            raise CheckError(f".codacy.yml: {label} must be a list")
        for value in values:
            if (
                not isinstance(value, str)
                or not value
                or value.startswith("/")
                or ".." in value.split("/")
            ):
                raise CheckError(f".codacy.yml: invalid exclude path {value!r}")
            patterns.append(value)
    return patterns


def exclusions() -> list[str]:
    """Read Lizard's global and engine exclusions from the checked-in config."""
    return parse_exclusions((ROOT / ".codacy.yml").read_text(encoding="utf-8"))


def select_names(names: list[str], patterns: list[str]) -> list[str]:
    """Select Lizard-readable and Codacy-fallback names outside exclusions."""
    selected = []
    for name in names:
        if name.startswith("/") or ".." in name.split("/"):
            raise CheckError(f"unsafe tracked path: {name!r}")
        supported = (
            get_reader_for(name) is not None or Path(name).name in CODACY_FALLBACK_NAMES
        )
        if not supported or any(
            fnmatch.fnmatchcase(name, pattern) for pattern in patterns
        ):
            continue
        selected.append(name)
    return sorted(selected)


def decode_names(raw: bytes) -> list[str]:
    """Decode NUL-separated git paths, refusing a name that is not UTF-8."""
    names = []
    for item in raw.split(b"\0"):
        if not item:
            continue
        try:
            names.append(item.decode("utf-8"))
        except UnicodeDecodeError as err:
            shown = item.decode("utf-8", errors="backslashreplace")
            raise CheckError(f"tracked path is not valid UTF-8: {shown}") from err
    return names


def present_files(root: Path, names: Iterable[str]) -> tuple[list[str], int]:
    """Split names into regular files and a count of names absent from root."""
    present = []
    absent = 0
    for name in names:
        path = root / name
        if not os.path.lexists(path):
            absent += 1
        elif path.is_file():
            present.append(name)
        else:
            raise CheckError(f"tracked source is not a regular file: {name}")
    return present, absent


def selected_files() -> tuple[list[str], int]:
    """Select every tracked regular file Codacy sends to Lizard, and count absent ones."""
    selected = select_names(decode_names(git("ls-files", "-z")), exclusions())
    files, absent = present_files(ROOT, selected)
    if not files:
        raise CheckError("no tracked Lizard source files selected")
    return files, absent


def source_findings(name: str, source: str) -> list[dict[str, object]]:
    """Read file NLOC and function parameter counts above Codacy's limits."""
    diagnostic = StringIO()
    with redirect_stderr(diagnostic):
        info = lizard.analyze_file.analyze_source_code(name, source)
    if message := diagnostic.getvalue():
        raise CheckError(f"cannot analyze {name}: {message.splitlines()[0]}")
    findings = []
    if info.nloc > LIMITS[FILE_PATTERN]:
        findings.append(
            {
                "patternId": FILE_PATTERN,
                "filePath": name,
                "functionName": "",
                "value": info.nloc,
            }
        )
    return findings + parameter_findings(name, info.function_list)


def parameter_findings(name: str, functions: Iterable) -> list[dict[str, object]]:
    """Report functions above the parameter limit with an identity unique per file.

    The identity is Lizard's name, which keeps the container Lizard reports (C++ and Java
    classes) and never the parameter list or a sibling's count. Functions sharing a name
    (overloads, same-named methods of several classes, scopes Lizard does not report) are
    ranked by value, largest first: the first keeps the bare name, the nth is `name#n`.
    No violation is merged or dropped. A sibling that stays within the limit, or is
    added or removed within it, changes no identity, and shrinking any function never
    raises the value recorded under any identity, so the shrink-only check holds.
    When a group loses a function, a survivor can take over another one's identity;
    compare_base then holds every survivor to the earliest expiry date of the group.
    Limit: a baseline of names and values cannot tell which function holds a rank. While
    a group keeps its entries, two functions that swap ranks are not detected, nor is a
    new function that takes the entry of a fixed one at no higher value.
    """
    over = [f for f in functions if f.parameter_count > LIMITS[PARAM_PATTERN]]
    by_name: dict[str, list] = {}
    for function in over:
        by_name.setdefault(function.name, []).append(function)
    found = []
    for label, group in by_name.items():
        group.sort(key=lambda f: (-f.parameter_count, f.long_name))
        for rank, function in enumerate(group, 1):
            found.append(
                {
                    "patternId": PARAM_PATTERN,
                    "filePath": name,
                    "functionName": label if rank == 1 else f"{label}#{rank}",
                    "value": function.parameter_count,
                }
            )
    return found


def key(item: dict[str, object]) -> tuple[str, str, str]:
    """Key a finding without its measured value or source line."""
    return str(item["patternId"]), str(item["filePath"]), str(item["functionName"])


def measure() -> tuple[dict[tuple[str, str, str], dict[str, object]], int, int]:
    """Analyze selected files; return findings, files read and absent files skipped."""
    files, absent = selected_files()
    found = {}
    for name in files:
        try:
            source = (ROOT / name).read_text(encoding="utf-8")
            items = source_findings(name, source)
        except (OSError, UnicodeError, IndexError, RecursionError) as err:
            raise CheckError(f"cannot analyze {name}: {err}") from err
        for item in items:
            identity = key(item)
            if identity in found:
                raise CheckError(f"duplicate Lizard function identity: {identity}")
            found[identity] = item
    return found, len(files), absent


def baseline_items(raw: object) -> list[object]:
    """Return the findings list after validating the baseline envelope."""
    if (
        not isinstance(raw, dict)
        or set(raw) != {"version", "findings"}
        or raw["version"] != 1
        or not isinstance(raw["findings"], list)
    ):
        raise CheckError('baseline must be {"version": 1, "findings": [...]}')
    return raw["findings"]


def validate_identity(item: dict[str, object]) -> tuple[str, str, str]:
    """Validate one baseline identity and measured value."""
    if not all(
        isinstance(item[field], str)
        for field in ("patternId", "filePath", "functionName")
    ):
        raise CheckError(f"baseline entry has invalid identity: {item!r}")
    pattern, path, function = key(item)
    value = item["value"]
    if (
        pattern not in LIMITS
        or not isinstance(value, int)
        or isinstance(value, bool)
        or value <= LIMITS[pattern]
    ):
        raise CheckError(
            f"baseline entry has invalid pattern or value: {pattern} {value!r}"
        )
    if not path or path.startswith("/") or ".." in path.split("/"):
        raise CheckError(
            f"baseline entry has invalid path or function: {path!r} {function!r}"
        )
    if (pattern == FILE_PATTERN and function) or (
        pattern == PARAM_PATTERN and not function
    ):
        raise CheckError(
            f"baseline entry has invalid function for {pattern}: {function!r}"
        )
    return pattern, path, function


def validate_metadata(item: dict[str, object], path: str, today: date | None) -> None:
    """Validate one baseline entry's MEL metadata and dates."""
    if item["category"] not in ("A", "B", "C", "D") or not all(
        isinstance(item[field], str) and item[field] for field in ("issue", "reason")
    ):
        raise CheckError(f"baseline entry lacks MEL category, issue or reason: {path}")
    if ISSUE_RE.fullmatch(item["issue"]) is None:
        raise CheckError(f"baseline entry issue is not an issue number: {path}")
    if (
        not REASON_CHARS[0] <= len(item["reason"]) <= REASON_CHARS[1]
        or "\n" in item["reason"]
    ):
        raise CheckError(
            f"baseline entry reason needs 20 to 300 characters on one line: {path}"
        )
    try:
        entered, expires = (
            date.fromisoformat(item["entered"]),
            date.fromisoformat(item["expires"]),
        )
    except (TypeError, ValueError) as err:
        raise CheckError(f"baseline entry has invalid dates: {path}") from err
    days = DAYS.get(str(item["category"]))
    if expires <= entered or (
        days is not None and expires != entered + timedelta(days=days)
    ):
        raise CheckError(
            f"baseline entry has invalid {item['category']} expiry: {path}"
        )
    if today is not None and expires < today:
        raise CheckError(f"baseline entry expired {expires}: {path} ({item['issue']})")


def parse_baseline(
    raw: object, today: date | None
) -> dict[tuple[str, str, str], dict[str, object]]:
    """Validate dated MEL entries, their keys, and their expiry."""
    entries = {}
    for candidate in baseline_items(raw):
        if not isinstance(candidate, dict) or set(candidate) != FIELDS:
            raise CheckError(f"baseline entry has invalid fields: {candidate!r}")
        item = candidate
        identity = validate_identity(item)
        validate_metadata(item, identity[1], today)
        if identity in entries:
            raise CheckError(f"duplicate baseline entry: {identity}")
        entries[identity] = item
    return entries


def load_baseline(
    path: Path, today: date | None
) -> dict[tuple[str, str, str], dict[str, object]]:
    """Load a JSON baseline with a clear path diagnostic."""
    try:
        return parse_baseline(json.loads(path.read_text(encoding="utf-8")), today)
    except (OSError, UnicodeError, json.JSONDecodeError) as err:
        raise CheckError(f"cannot read {path}: {err}") from err


def compare_scan(measured: dict, baseline: dict) -> list[str]:
    """Return new, grown, and stale findings."""
    problems = []
    for identity, item in sorted(measured.items()):
        recorded = baseline.get(identity)
        if recorded is None:
            problems.append(
                f"new {identity[0]}: {identity[1]}{':' + identity[2] if identity[2] else ''} = {item['value']}"
            )
        elif item["value"] > recorded["value"]:
            problems.append(
                f"grew {identity[0]}: {identity[1]}{':' + identity[2] if identity[2] else ''} {recorded['value']} -> {item['value']}"
            )
    for identity in sorted(baseline.keys() - measured.keys()):
        problems.append(
            f"stale {identity[0]}: {identity[1]}{':' + identity[2] if identity[2] else ''}"
        )
    return problems


def name_group(entries: dict, identity: tuple[str, str, str]) -> tuple[str, str, str]:
    """Return the identity without its ranks; a "#n" that belongs to the name stays."""
    pattern, path, function = identity
    for _ in range(function.count("#")):
        shorter = RANK_RE.sub("", function)
        if (pattern, path, shorter) not in entries:
            break
        function = shorter
    return pattern, path, function


def record_problems(
    identity: tuple[str, str, str], item: dict, sources: list[dict]
) -> list[str]:
    """Refuse a later expiry than any source, or a record other than the earliest one's."""
    problems = []
    limit = min(date.fromisoformat(source["expires"]) for source in sources)
    if date.fromisoformat(item["expires"]) > limit:
        problems.append(f"baseline expiry moved: {identity} is later than {limit}")
    records = [
        [source[field] for field in RECORD_FIELDS]
        for source in sources
        if date.fromisoformat(source["expires"]) == limit
    ]
    if [item[field] for field in RECORD_FIELDS] not in records:
        problems.append(f"baseline {', '.join(RECORD_FIELDS)} changed: {identity}")
    if problems and len(sources) > 1:
        problems.append(
            f"baseline name group lost an entry: {identity} takes entered, expires, "
            f"category, issue and reason of the group's entry that expires {limit}"
        )
    return problems


def compare_base(current: dict, previous: dict) -> list[str]:
    """Refuse baseline additions, higher values, or renewed kept entries.

    A name group that lost an entry no longer shows which function survived, so each
    survivor takes the record of the group's earliest expiry: no date moves later.
    """
    problems = []
    groups: dict[tuple[str, str, str], list[tuple[str, str, str]]] = {}
    for identity in previous:
        groups.setdefault(name_group(previous, identity), []).append(identity)
    for identity, item in sorted(current.items()):
        old = previous.get(identity)
        if old is None:
            problems.append(f"baseline grew: new {identity}")
            continue
        if item["value"] > old["value"]:
            problems.append(
                f"baseline grew: {identity} {old['value']} -> {item['value']}"
            )
        group = groups[name_group(previous, identity)]
        lost = any(member not in current for member in group)
        sources = [previous[member] for member in group] if lost else [old]
        problems += record_problems(identity, item, sources)
    return problems


def base_ref_problems(ref: str, current: dict) -> list[str]:
    """Compare with the baseline blob at a verified local commit."""
    if REF_RE.fullmatch(ref) is None or ".." in ref:
        raise CheckError(f"invalid --base-ref {ref!r}")
    git("rev-parse", "--verify", f"{ref}^{{commit}}")
    if not git("ls-tree", "-z", ref, "--", BASELINE):
        print(f"codacy-lizard: first baseline at {ref}; no prior entries")
        return []
    try:
        raw = git("show", f"{ref}:{BASELINE}")
    except CheckError as err:
        raise CheckError(f"cannot read {BASELINE} at {ref}: {err}") from err
    try:
        previous = parse_baseline(json.loads(raw), None)
    except (json.JSONDecodeError, CheckError) as err:
        raise CheckError(f"{BASELINE} at {ref}: {err}") from err
    return compare_base(current, previous)


def self_test_metadata(recorded: dict[str, object]) -> None:
    """Replay accepted and refused issue and reason metadata boundaries."""
    cases = (
        ("issue planted", "issue", "planted", False),
        ("issue zero", "issue", "0", False),
        ("issue 1179", "issue", "1179", True),
        ("19-character reason", "reason", "x" * 19, False),
        ("20-character reason", "reason", "x" * 20, True),
        ("multiline reason", "reason", "valid baseline reason\ncontinued", False),
    )
    for label, field, value, want_accepted in cases:
        try:
            parse_baseline(
                {"version": 1, "findings": [{**recorded, field: value}]},
                date(2026, 11, 15),
            )
            accepted = True
        except CheckError:
            accepted = False
        if accepted != want_accepted:
            raise CheckError(
                f"self-test {label}: accepted={accepted}, want {want_accepted}"
            )
        print(f"ok   {label}: accepted={accepted}")


def self_test_exclusions() -> None:
    """Replay accepted and refused Codacy exclusion configurations."""
    lock_name = "planted/Cargo.lock"
    lock_source = "package = planted\n" + "version = 1\n" * 1000
    commented_config = (
        'exclude_paths:\n  - "generated/**"\nengines:\n  lizard:\n'
        '    exclude_paths:\n      - "planted/first.lock"\n'
        "      # Full-line comments must not end the YAML list.\n"
        '      - "planted/Cargo.lock"\n'
    )
    lock_exclusions = parse_exclusions(commented_config)
    expected_exclusions = ["generated/**", "planted/first.lock", "planted/Cargo.lock"]
    if lock_exclusions != expected_exclusions:
        raise CheckError(
            f"self-test commented exclusions: want {expected_exclusions}, got {lock_exclusions}"
        )
    for patterns, want in (([], 1), (lock_exclusions, 0)):
        measured = {
            key(item): item
            for name in select_names([lock_name], patterns)
            for item in source_findings(name, lock_source)
        }
        if len(measured) != want:
            raise CheckError(
                f"self-test Cargo.lock exclusions {patterns}: want {want} finding, got {measured}"
            )
        print(f"ok   commented Cargo.lock exclusions {patterns}: {want} finding")
    for label, invalid in (
        (
            "duplicate exclusion key",
            "exclude_paths: []\nexclude_paths: []\nengines:\n  lizard:\n    exclude_paths: []\n",
        ),
        (
            "non-string exclusion",
            "exclude_paths: [4]\nengines:\n  lizard:\n    exclude_paths: []\n",
        ),
        ("missing Lizard exclusion", "exclude_paths: []\nengines:\n  lizard: {}\n"),
    ):
        try:
            parse_exclusions(invalid)
        except CheckError:
            print(f"ok   {label}: refused")
        else:
            raise CheckError(f"self-test {label}: invalid configuration accepted")


def self_test_skipped_source() -> None:
    """Refuse Lizard sources whose analysis emits a skip diagnostic."""
    deep_source = "package planted\n" + "{" * 2500 + "}" * 2500 + "\n"
    try:
        source_findings("planted/deep.go", deep_source)
    except CheckError as err:
        print(f"ok   Lizard skipped source: refused ({err})")
    else:
        raise CheckError("self-test Lizard skipped source: partial analysis accepted")


def self_test_thresholds() -> None:
    """Replay Lizard's strict file and parameter threshold boundaries."""
    cases = (
        ("1001 lines", "package planted\n" + "var x = 1\n" * 1000, FILE_PATTERN, 1),
        ("1000 lines", "package planted\n" + "var x = 1\n" * 999, FILE_PATTERN, 0),
        (
            "13 parameters",
            "package planted\nfunc f("
            + ", ".join(f"p{i} int" for i in range(13))
            + ") {}\n",
            PARAM_PATTERN,
            1,
        ),
        (
            "12 parameters",
            "package planted\nfunc f("
            + ", ".join(f"p{i} int" for i in range(12))
            + ") {}\n",
            PARAM_PATTERN,
            0,
        ),
    )
    for label, source, pattern, want in cases:
        measured = {key(item): item for item in source_findings("planted.go", source)}
        actual = sum(identity[0] == pattern for identity in measured)
        new = sum(problem.startswith("new ") for problem in compare_scan(measured, {}))
        if actual != want or new != want or len(measured) != want:
            raise CheckError(
                f"self-test {label}: want {want} new {pattern}, got {measured}"
            )
        print(f"ok   {label}: {want} new finding")


def cpp_source(classes: dict[str, list[tuple[int, str]]]) -> str:
    """Return C++ classes whose methods are named f, one per (parameter count, type)."""
    text = ""
    for owner, methods in classes.items():
        body = "".join(
            f" void f({', '.join(f'{kind} p{i}' for i in range(count))}) {{}}\n"
            for count, kind in methods
        )
        text += f"class {owner} {{\n{body}}};\n"
    return text


def python_source(counts: list[int]) -> str:
    """Return one Python class per count, each with a method f of that many parameters."""
    return "".join(
        f"class C{n}:\n    def f(self, {', '.join(f'p{i}' for i in range(count))}):\n"
        "        pass\n"
        for n, count in enumerate(counts)
    )


def measure_source(name: str, source: str) -> dict:
    """Return the findings of one source keyed by identity, refusing a duplicate."""
    items = source_findings(name, source)
    found = {key(item): item for item in items}
    if len(found) != len(items):
        raise CheckError(f"self-test {name}: duplicate identity")
    return found


def recorded_entries(found: dict) -> dict:
    """Return findings as baseline entries with valid metadata, as parse_baseline reads."""
    meta = {
        "entered": "2026-11-15",
        "expires": "2027-03-15",
        "category": "D",
        "issue": "1179",
        "reason": "valid self-test baseline reason",
    }
    return {identity: {**item, **meta} for identity, item in found.items()}


def shrinks_only(label: str, before: dict, after: dict) -> None:
    """Refuse a scan of a shrunk source that reports a new or grown finding."""
    grown = [p for p in compare_scan(after, before) if not p.startswith("stale ")]
    if grown:
        raise CheckError(f"self-test {label}: shrink refused as growth: {grown}")
    print(f"ok   {label}: no new or grown finding")


def self_test_overload_shrink() -> None:
    """Replay overloads that shrink or gain under-limit siblings: no identity moves."""
    both = [(13, "int"), (14, "long")]
    before = measure_source("Planted.cpp", cpp_source({"A": both}))
    for label, methods in (
        ("smaller overload reduced below the limit", [(12, "int"), (14, "long")]),
        ("larger overload reduced below the limit", [(13, "int"), (12, "long")]),
        ("larger overload reduced to the smaller one", [(13, "int"), (13, "long")]),
        ("under-limit sibling added", [*both, (2, "char")]),
    ):
        after = measure_source("Planted.cpp", cpp_source({"A": methods}))
        shrinks_only(label, before, after)
    with_sibling = measure_source(
        "Planted.cpp", cpp_source({"A": [*both, (2, "char")]})
    )
    shrinks_only("under-limit sibling removed", with_sibling, before)
    shrunk = measure_source(
        "Planted.cpp", cpp_source({"A": [(12, "int"), (14, "long")]})
    )
    if compare_base(recorded_entries(shrunk), recorded_entries(before)):
        raise CheckError("self-test shrunk baseline: refused by the base compare")
    print("ok   shrunk baseline: accepted by the base-ref shrink check")
    grown = measure_source("Planted.cpp", cpp_source({"A": [*both, (15, "char")]}))
    if not any(p.startswith("new ") for p in compare_scan(grown, before)):
        raise CheckError("self-test overload added above the limit: accepted")
    print("ok   overload added above the limit: refused as new")
    kept = {k: v for k, v in before.items() if v["value"] == 14}
    if [p for p in compare_scan(kept, before) if not p.startswith("stale ")]:
        raise CheckError("self-test removed overload: surviving identity moved")
    print("ok   one overload removed: the survivor keeps its identity")


def self_test_scopes() -> None:
    """Replay same-signature methods of several classes: each keeps its own finding."""
    for label, name, source, want in (
        ("two Python classes, one signature", "planted.py", python_source([13, 13]), 2),
        (
            "three Python classes, one signature",
            "planted.py",
            python_source([13] * 3),
            3,
        ),
        (
            "two C++ classes, one signature",
            "Planted.cpp",
            cpp_source({"A": [(13, "int")], "B": [(13, "int")]}),
            2,
        ),
    ):
        found = measure_source(name, source)
        if len(found) != want:
            raise CheckError(f"self-test {label}: want {want} findings, got {found}")
        print(f"ok   {label}: {want} findings, none merged")
    params = ", ".join(f"int p{i}" for i in range(13))
    nested = f"class A {{\n class C {{\n void f({params}) {{}}\n }};\n void f({params}) {{}}\n}};\n"
    for label, source in (
        ("C++ classes", cpp_source({"A": [(13, "int")], "B": [(13, "int")]})),
        ("nested C++ classes", nested),
    ):
        names = sorted(
            identity[2] for identity in measure_source("Planted.cpp", source)
        )
        want = ["A::f", "B::f"] if "B" in source else ["A::C::f", "A::f"]
        if names != want:
            raise CheckError(f"self-test {label}: want {want}, got {names}")
        print(f"ok   {label}: identities keep the class")
    two = measure_source("planted.py", python_source([13, 13]))
    one = measure_source("planted.py", python_source([13, 11]))
    if [(i[2], v["value"]) for i, v in one.items()] != [("f", 14)]:
        raise CheckError(f"self-test reduced Python class: want only f = 14, got {one}")
    shrinks_only("one of two Python classes reduced below the limit", two, one)


def self_test_overloads() -> None:
    """Replay identities of overloaded functions above the parameter limit."""

    def params(count: int, kind: str) -> str:
        """Return count Java parameters of type kind, comma separated."""
        return ", ".join(f"{kind} p{i}" for i in range(count))

    source = (
        f"class A {{\n void f({params(13, 'int')}) {{}}\n"
        f" void f({params(14, 'String')}) {{}}\n"
        f" void g({params(13, 'int')}) {{}}\n}}\n"
    )
    found = source_findings("Planted.java", source)
    names = sorted(str(item["functionName"]) for item in found)
    if names != ["A::f", "A::f#2", "A::g"]:
        raise CheckError(f"self-test overloads: want A::f, A::f#2, A::g, got {names}")
    print("ok   two overloads above 12 parameters: ranked, largest keeps the name")
    twin = SimpleNamespace(name="f", long_name="f(int a)", parameter_count=13)
    larger = SimpleNamespace(name="f", long_name="f(int a)", parameter_count=15)
    other = SimpleNamespace(name="f", long_name="f(long a)", parameter_count=14)
    ranked = parameter_findings("planted.cpp", [twin, larger, other])
    if [(i["functionName"], i["value"]) for i in ranked] != [
        ("f", 15),
        ("f#2", 14),
        ("f#3", 13),
    ]:
        raise CheckError(f"self-test equal long names: want 15, 14, 13, got {ranked}")
    print("ok   equal long names: every finding kept, ranked by value")
    self_test_overload_shrink()
    self_test_scopes()


def self_test_names_and_files() -> None:
    """Replay a non-UTF-8 tracked name and a tracked file absent from the worktree."""
    try:
        decode_names(b"planted.go\0bad-\xff.go\0")
    except CheckError as err:
        if "bad-\\xff.go" not in str(err):
            raise CheckError(
                f"self-test non-UTF-8 name: unescaped message: {err}"
            ) from err
        print(f"ok   non-UTF-8 tracked name: refused ({err})")
    else:
        raise CheckError("self-test non-UTF-8 name: accepted")
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        (root / "present.go").write_text("package planted\n", encoding="utf-8")
        (root / "folder.go").mkdir()
        files, absent = present_files(root, ["present.go", "absent.go"])
        if files != ["present.go"] or absent != 1:
            raise CheckError(f"self-test absent file: got {files}, {absent} absent")
        try:
            present_files(root, ["folder.go"])
        except CheckError:
            print("ok   non-regular tracked path: refused")
        else:
            raise CheckError("self-test non-regular tracked path: accepted")
    print("ok   absent tracked file: skipped and counted")


def planted_group(*members: tuple[int, dict]) -> dict:
    """Return a baseline of planted functions, each name ranked in the order given."""
    items: list[dict] = []
    ranks: dict[tuple[str, str], int] = {}
    for value, record in members:
        entry = {
            "patternId": PARAM_PATTERN,
            "filePath": "planted.cpp",
            "functionName": "f",
            "value": value,
            "category": "D",
            "reason": "valid self-test baseline reason",
            **record,
        }
        name = entry["filePath"], entry["functionName"]
        ranks[name] = ranks.get(name, 0) + 1
        entry["functionName"] += "" if ranks[name] == 1 else f"#{ranks[name]}"
        items.append(entry)
    return parse_baseline({"version": 1, "findings": items}, None)


def self_test_groups(cases: tuple[tuple[str, dict, dict, bool], ...]) -> None:
    """Compare each planted baseline with its base and require the stated verdict."""
    for label, before, after, want in cases:
        problems = compare_base(after, before)
        if (not problems) != want:
            raise CheckError(f"self-test name group, {label}: got {problems}")
        print(f"ok   name group, {label}: {'accepted' if want else 'refused'}")


def self_test_group_expiry() -> None:
    """Replay a name group that loses an entry: no survivor keeps a later date."""
    late = {"entered": "2026-11-15", "expires": "2027-03-15", "issue": "1179"}
    early = {"entered": "2026-10-15", "expires": "2027-02-12", "issue": "1180"}
    group = planted_group
    two = group((14, late), (13, early))
    three = group((15, early), (14, late), (13, late))
    elsewhere = early | {"filePath": "other.cpp"}
    hashed = {"functionName": "f#1"}
    self_test_groups(
        (
            ("larger lost, later date kept", two, group((13, late)), False),
            ("larger lost, earliest record taken", two, group((13, early)), True),
            ("smaller lost, later date kept", two, group((14, late)), False),
            ("smaller lost, earliest record taken", two, group((14, early)), True),
            (
                "one of three lost, #2 keeps",
                three,
                group((14, early), (13, late)),
                False,
            ),
            (
                "one of three lost, all take",
                three,
                group((14, early), (13, early)),
                True,
            ),
            ("group unchanged", two, two, True),
            ("records swapped", two, group((14, early), (13, early)), False),
            (
                "same name in another file lost",
                group((14, late), (13, elsewhere)),
                group((14, late)),
                True,
            ),
            (
                "a name that ends in #1 loses one",
                group((14, late | hashed), (13, early | hashed)),
                group((13, late | hashed)),
                False,
            ),
            (
                "names f#3 and f#4 are no ranks without f",
                group(
                    (14, late | {"functionName": "f#3"}),
                    (13, early | {"functionName": "f#4"}),
                ),
                group((14, late | {"functionName": "f#3"})),
                True,
            ),
            (
                "tenth entry lost",
                group(*[(14, late)] * 9, (13, early)),
                group(*[(14, late)] * 9),
                False,
            ),
        )
    )


def self_test_group_records() -> None:
    """Refuse a survivor's record that differs in one field from the earliest one."""
    early = {"entered": "2026-10-15", "expires": "2027-02-12", "category": "A"}
    early |= {"issue": "1180", "reason": "reason of the entry that expires first"}
    late = early | {"expires": "2027-03-15", "issue": "1179"}
    base = planted_group((14, late), (13, early))
    changes = {
        "entered": "2026-10-16",
        "category": "D",
        "issue": "1179",
        "reason": "another valid self-test reason",
    }
    self_test_groups(
        tuple(
            (
                f"{field} differs",
                base,
                planted_group((13, early | {field: value})),
                False,
            )
            for field, value in changes.items()
        )
        + (
            ("record of the earliest", base, planted_group((13, early)), True),
            (
                "later date",
                base,
                planted_group((13, early | {"expires": "2027-02-13"})),
                False,
            ),
            (
                "earlier date",
                base,
                planted_group((13, early | {"expires": "2027-02-11"})),
                True,
            ),
        )
    )
    refusal = compare_base(planted_group((13, late)), base)[-1]
    if "group lost an entry" not in refusal or early["expires"] not in refusal:
        raise CheckError(f"self-test name group hint is missing: {refusal}")
    print("ok   name group, refusal names the date to take")


def self_test_base_compare(recorded: dict[str, object], baseline: dict) -> None:
    """Replay baseline shrinking: lower values and removed entries are accepted."""
    identity = key(recorded)
    previous = parse_baseline(
        {"version": 1, "findings": [{**recorded, "value": 1002}]}, date(2026, 11, 15)
    )
    for label, current in (("lower value", baseline), ("removed entry", {})):
        if problems := compare_base(current, previous):
            raise CheckError(f"self-test {label}: refused {problems}")
        print(f"ok   baseline {label}: accepted")
    stale = compare_scan({}, {identity: previous[identity]})
    if not stale or not stale[0].startswith("stale "):
        raise CheckError("self-test absent file: baseline entry not stale")
    print("ok   absent file: its baseline entry is stale")


def self_test() -> None:
    """Replay strict boundaries, lockfile selection, and baseline failures."""
    self_test_thresholds()
    self_test_exclusions()
    self_test_skipped_source()
    self_test_overloads()
    self_test_names_and_files()
    planted = {
        "patternId": FILE_PATTERN,
        "filePath": "planted.go",
        "functionName": "",
        "value": 1002,
    }
    identity = key(planted)
    recorded = {
        **planted,
        "value": 1001,
        "entered": "2026-11-15",
        "expires": "2027-03-15",
        "category": "D",
        "issue": "1179",
        "reason": "valid self-test baseline reason",
    }
    baseline = parse_baseline(
        {"version": 1, "findings": [recorded]}, date(2026, 11, 15)
    )
    self_test_metadata(recorded)
    self_test_base_compare(recorded, baseline)
    self_test_group_expiry()
    self_test_group_records()
    if not compare_scan({identity: planted}, baseline)[0].startswith("grew "):
        raise CheckError("self-test: measured growth was accepted")
    if not compare_scan({}, baseline)[0].startswith("stale "):
        raise CheckError("self-test: stale baseline entry was accepted")
    if not compare_base(baseline, {}):
        raise CheckError("self-test: baseline addition was accepted")
    try:
        parse_baseline({"version": 1, "findings": [recorded]}, date(2027, 3, 16))
    except CheckError:
        pass
    else:
        raise CheckError("self-test: expired baseline entry was accepted")
    print("ok   grown, stale, added and expired baseline entries refused")


def summary(count: int, findings: int, absent: int) -> str:
    """Name the files and findings counted, and the absent files skipped when any."""
    line = f"codacy-lizard: {count} tracked source files, {findings} recorded findings, 0 new/grown/stale"
    return f"{line}, {absent} absent tracked files skipped" if absent else line


def main() -> int:
    """Check the baseline and measured worktree, or replay the planted cases."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--self-test", action="store_true")
    parser.add_argument("--base-ref")
    parser.add_argument("--baseline", type=Path, default=ROOT / BASELINE)
    args = parser.parse_args()
    try:
        if version("lizard") != "1.24.0":
            raise CheckError(f"Lizard {version('lizard')} installed; want 1.24.0")
        if args.self_test:
            self_test()
            return 0
        baseline = load_baseline(args.baseline, datetime.now(UTC).date())
        if args.base_ref:
            problems = base_ref_problems(args.base_ref, baseline)
        else:
            measured, count, absent = measure()
            problems = compare_scan(measured, baseline)
            if not problems:
                print(summary(count, len(measured), absent))
        for problem in problems:
            print(f"codacy-lizard: {problem}", file=sys.stderr)
        return 1 if problems else 0
    except CheckError as err:
        print(f"codacy-lizard: {err}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
