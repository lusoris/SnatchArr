# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Resolve and judge Renovate presets against Docker release-age coverage rules."""

from __future__ import annotations

import re
from collections import Counter
from dataclasses import dataclass, field

from image_pin_check import canonical_name
from renovate_managers import (
    is_exact_file_pattern,
    is_non_docker_manager,
    parse_extends,
    parse_str_list,
)
from renovate_presets_net import HORISTES_REF
from renovate_regex import ConfigError, RefusedError, ascii_lower, extract_named_groups
from renovate_rules import (
    RULE_REDIRECT_KEYS,
    TOP_REDIRECT_KEYS,
    UNSUPPORTED_OVERRIDES,
    is_age_disabled,
)

MAX_PRESETS = 4096

MAX_CONFIG_NODES = 1 << 20

MAX_RULE_STEPS = MAX_PRESETS * 8

LITERAL_MATCHER_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]*$")

# Renovate resolves `.` and `..` segments of a pattern, so `x/../Dockerfile` names `Dockerfile`.
NO_DOT_SEGMENT = r"(?!(?:.*/)?\.{1,2}(?:/|\Z))"
LITERAL_PATH_RE = re.compile(NO_DOT_SEGMENT + r"[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*")

IGNORE_SEGMENTS_RE = re.compile(r"\*\*/([A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)*)/\*\*")

NON_DOCKER_DEP_TYPES = frozenset({"github-runner", "php2shell-runtime"})

ALLOWED_PRESET_TOP_KEYS = frozenset({
    "$schema",
    "automerge",
    "commitTrailers",
    "customManagers",
    "dependencyDashboard",
    "description",
    "extends",
    "gitIgnoredAuthors",
    "gomod",
    "ignorePaths",
    "internalChecksFilter",
    "minimumReleaseAge",
    "minimumReleaseAgePackageManagerSync",
    "nuget",
    "osvVulnerabilityAlerts",
    "overrideDescription",
    "packageRules",
    "platformAutomerge",
    "postUpdateOptions",
    "prHeader",
    "semanticCommits",
    "vulnerabilityAlerts",
})

ALLOWED_DASHBOARD_KEYS = frozenset({"enabled"})

ALLOWED_NUGET_KEYS = frozenset({"ignorePaths"})

# gomod is not a Docker-capable manager; horistes sets only the range strategy of Go
# vulnerability fixes there, and every other gomod key stays refused.
ALLOWED_GOMOD_KEYS = frozenset({"vulnerabilityAlerts"})

ALLOWED_GOMOD_VULN_KEYS = frozenset({"rangeStrategy"})

ALLOWED_PRESET_VULN_KEYS = frozenset({
    "addLabels",
    "enabled",
    "groupName",
    "labels",
    "minimumReleaseAge",
    "minimumReleaseAgeBehaviour",
    "rebaseWhen",
    "schedule",
})

MEASURED_RULE_KEYS = frozenset({
    "allowedVersions",
    "automerge",
    "changelogUrl",
    "commitMessageExtra",
    "commitMessageTopic",
    "description",
    "enabled",
    "extends",
    "extractVersion",
    "groupName",
    "groupSlug",
    "isVulnerabilityAlert",
    "matchCurrentValue",
    "matchCurrentVersion",
    "matchDatasources",
    "matchDepNames",
    "matchDepTypes",
    "matchFileNames",
    "matchJsonata",
    "matchManagers",
    "matchPackageNames",
    "matchSourceUrls",
    "matchUpdateTypes",
    "minimumReleaseAge",
    "minimumReleaseAgeBehaviour",
    "pinDigests",
    "prBodyColumns",
    "prBodyDefinitions",
    "prBodyNotes",
    "replacementName",
    "replacementNameTemplate",
    "replacementVersion",
    "replacementVersionTemplate",
    "schedule",
    "semanticCommitType",
    "updateNotScheduled",
    "versionCompatibility",
    "versioning",
})

FORBIDDEN_DOCKER_RULE_KEYS: tuple[str, ...] = (
    "overridePackageName",
    *sorted(UNSUPPORTED_OVERRIDES),
    *RULE_REDIRECT_KEYS,
)

KNOWN_RULE_KEYS = MEASURED_RULE_KEYS | frozenset(FORBIDDEN_DOCKER_RULE_KEYS)

# Measured rule keys that Renovate 44.234.0 types as boolean; any other value is refused.
BOOLEAN_RULE_KEYS: tuple[str, ...] = ("automerge", "enabled", "updateNotScheduled")

# Matcher keys whose values are collected across a rule's `extends` chain, so no inherited value is lost.
TRACKED_MATCHER_KEYS = ("matchDatasources", "matchManagers", "matchDepTypes", "matchUpdateTypes")

# Update types a preset rule may merge without a person; renovate.json keeps majors manual.
AUTOMERGE_UPDATE_TYPES = frozenset({"minor", "patch", "digest", "pin", "pinDigest"})

# Top-level preset keys that Renovate types as boolean, besides `enabled`.
BOOLEAN_TOP_KEYS: tuple[str, ...] = ("automerge", "platformAutomerge")

# Names the shared preset may add to a list of `ACCEPTED_DISABLES`: a package `a/b` or a subtree
# `a/b/**`, and a literal file path. A pattern, a negation, a `.` or `..` segment or a whole owner
# (`a/**`, or `host/a/**` where the first part is a registry or forge host) is refused.
ADDED_NAME_RES: dict[str, re.Pattern[str]] = {
    "matchPackageNames": re.compile(
        NO_DOT_SEGMENT + r"(?:@?[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9._-]+)*"
        r"|(?!(?i:localhost)/)@?[A-Za-z0-9][A-Za-z0-9_-]*(/[A-Za-z0-9._-]+)+/\*\*"
        r"|[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9._-]+){2,}/\*\*)"
    ),
    "matchFileNames": LITERAL_PATH_RE,
}


@dataclass(frozen=True)
class AcceptedDisable:
    """One disabling rule of the shared preset that may reach Docker images."""

    provides: str
    """Protection the rule gives; `REQUIRED_DISABLES` lists the ones the preset must hold."""
    key: str
    """Matcher whose list must hold every entry of `names` and may hold added names."""
    names: tuple[str, ...]
    scope: dict[str, list[str]] = field(default_factory=dict)
    """Every other matcher of the rule, compared as a whole."""


# The rules cover engine packages, engine-managed files and registry names reserved by RFC 2606.
# A rule passes with all listed names, the exact scope and only plain added names, and only while it
# covers no image pin of the repository: a package list is compared with the image names, since a
# private registry or a mirrored engine image may use such a name, and a file list with the files
# that hold the pins. `matchRepositories` is no known rule key: it passes only inside these scopes,
# and the pins are judged as if the rule applied here.
ACCEPTED_DISABLES: tuple[AcceptedDisable, ...] = (
    AcceptedDisable(
        provides="engine packages",
        key="matchPackageNames",
        names=(
            "github.com/cordanaLLM/praetor",
            "github.com/cordanaLLM/praetor/**",
            "github.com/cordanaLLM/praetor/cmd/standardsctl",
            "cordanaLLM/praetor",
            "cordanaLLM/praetor/**",
            "github.com/tekmora/praetor",
            "github.com/tekmora/praetor/**",
            "github.com/tekmora/praetor/cmd/standardsctl",
            "tekmora/praetor",
            "tekmora/praetor/**",
        ),
    ),
    AcceptedDisable(
        provides="engine files",
        key="matchFileNames",
        names=(".devcontainer/devcontainer.json", ".devcontainer/Dockerfile.praetor"),
    ),
    # The wider list with a repository scope replaces the two-file rule above, so either is enough.
    AcceptedDisable(
        provides="engine files",
        key="matchFileNames",
        names=(
            ".devcontainer/Dockerfile.praetor",
            ".devcontainer/devcontainer.json",
            ".github/workflows/praetor-api.yml",
            ".github/workflows/praetor-docs.yml",
            "tools/apicompat/gate/main.go",
            "tools/figures/player.lock.json",
            "tools/markdownlint/package-lock.json",
            "tools/markdownlint/package.json",
        ),
        scope={"matchRepositories": ["!tekmora/praetor"]},
    ),
    AcceptedDisable(
        provides="reuse workflow",
        key="matchFileNames",
        names=(".github/workflows/reuse.yml",),
        scope={"matchRepositories": ["!plurano/*", "!tekmora/praetor"]},
    ),
    AcceptedDisable(
        provides="reserved registries",
        key="matchPackageNames",
        names=(
            r"/^[^\/]+\.(example|invalid|test|localhost)(:[0-9]+)?\//i",
            r"/^localhost(:[0-9]+)?\//i",
            r"/^([^\/]+\.)?example\.(com|net|org)(:[0-9]+)?\//i",
        ),
        scope={"matchDatasources": ["docker"]},
    ),
)

# The reuse workflow rule is accepted but not required: the shared preset does not hold it yet.
REQUIRED_DISABLES: tuple[str, ...] = ("engine packages", "engine files", "reserved registries")

SKIP_WALK_KEYS = frozenset({"content", "onboardingConfig"})


@dataclass(frozen=True)
class DumpData:
    """Validated built-in preset groups, Docker-capable managers and emitter metadata."""

    renovate_version: str
    groups: dict[str, dict[str, dict[str, object]]]
    docker_capable_managers: frozenset[str]
    manager_renames: dict[str, dict[str, str]]


@dataclass(frozen=True)
class RepoContext:
    """Validated `renovate.json` state and tracked image-pin paths for closure judgement."""

    top_extends: tuple[str, ...]
    repo_rule_extends: tuple[tuple[int, tuple[str, ...]], ...]
    enabled_managers: frozenset[str] | None
    has_top_minimum_release_age: bool
    top_minimum_release_age: object
    repo_docker_deptypes: frozenset[str]
    repo_has_dynamic_docker_deptype: bool
    repo_docker_manager_patterns: tuple[str, ...]
    pins: tuple[tuple[str, str], ...]
    """Sorted `(path, canonical image name)` of each literal image pin outside record files."""


@dataclass(frozen=True)
class ResolvedRule:
    """Merged rule dictionary and union of exclusion-matcher values across its `extends` chain."""

    merged: dict[str, object]
    union_matchers: dict[str, tuple[str, ...]]


@dataclass
class ClosureState:
    """Mutable counters and memoization state for an iterative closure walk."""

    dump: DumpData
    horistes: dict[str, object]
    repo: RepoContext
    reached_presets: set[str] = field(default_factory=set)
    visited_top: set[str] = field(default_factory=set)
    resolved_rule_presets: dict[str, ResolvedRule] = field(default_factory=dict)
    sync_requested: bool = False
    inherited_ages: list[object] = field(default_factory=list)
    rules_judged: int = 0
    excluded_reasons: Counter[str] = field(default_factory=Counter)
    provided_disables: set[str] = field(default_factory=set)


def is_str_list(value: object) -> bool:
    """Report whether VALUE is a `list` whose elements are all `str`."""
    if not isinstance(value, list):
        return False
    for item in value:
        if not isinstance(item, str):
            return False
    return True


def inspect_dict_children(
    node: dict[str, object],
    path: str,
    label: str,
    *,
    allow_rule_extends: bool,
) -> list[tuple[object, str]]:
    """Validate the directive keys of one dict node and return its child nodes."""
    children: list[tuple[object, str]] = []
    for key, val in node.items():
        child_path = f"{path}.{key}" if path else key
        if key == "ignorePresets":
            raise RefusedError(f"{label}: key 'ignorePresets' at {child_path} is refused")
        if key == "internalChecksFilter" and val != "strict":
            raise RefusedError(f"{label}: key 'internalChecksFilter' at {child_path} must be 'strict'")
        if key == "extends":
            is_rule_ext = allow_rule_extends and child_path == "packageRules[*].extends"
            if child_path != "extends" and not is_rule_ext:
                raise RefusedError(
                    f"{label}: key 'extends' at {child_path} is outside allowed contexts"
                )
            continue
        if key not in SKIP_WALK_KEYS:
            children.append((val, child_path))
    return children


def check_nested_directives(
    root_obj: dict[str, object], label: str, *, allow_rule_extends: bool
) -> None:
    """Refuse `ignorePresets` and a non-strict `internalChecksFilter` anywhere, stray `extends` too."""
    stack: list[tuple[object, str]] = [(root_obj, "")]
    visited = 0
    while stack:
        node, path = stack.pop()
        visited += 1
        if visited > MAX_CONFIG_NODES:
            raise ConfigError(f"{label}: JSON structure exceeds {MAX_CONFIG_NODES} nodes")
        if isinstance(node, dict):
            stack.extend(
                inspect_dict_children(node, path, label, allow_rule_extends=allow_rule_extends)
            )
        elif isinstance(node, list):
            elem_path = f"{path}[*]"
            for item in node:
                stack.append((item, elem_path))


def manager_named_groups(mgr: dict[str, object], where: str) -> set[str]:
    """Extract `matchStrings` named groups on `customType == 'regex'` customManager MGR."""
    custom_type = mgr.get("customType", "regex")
    if not isinstance(custom_type, str):
        raise ConfigError(f"{where}: customType must be a string")
    match_strings = parse_str_list(mgr, "matchStrings", where) if "matchStrings" in mgr else []
    return extract_named_groups(match_strings, where) if custom_type == "regex" else set()


def lookup_internal_preset(
    raw_ref: str, groups: dict[str, dict[str, dict[str, object]]], where: str
) -> tuple[str, dict[str, object]]:
    """Resolve `group:name` or `:name` against `dump.groups`."""
    if ":" not in raw_ref:
        raise RefusedError(f"{where}: preset {raw_ref!r} must use group:name or :name")
    raw_group, _, name = raw_ref.partition(":")
    group = raw_group or "default"
    if not name or ":" in name:
        raise RefusedError(f"{where}: malformed preset reference {raw_ref!r}")
    group_map = groups.get(group)
    if group_map is None or name not in group_map:
        raise RefusedError(f"{where}: unresolved preset {raw_ref!r}")
    return f"{group}:{name}", group_map[name]


def resolve_preset_ref(
    raw_ref: str, state: ClosureState, where: str
) -> tuple[str, dict[str, object]]:
    """Validate preset reference RAW_REF and resolve its `(canonical_ref, body)`."""
    if not raw_ref or raw_ref != raw_ref.strip():
        raise RefusedError(f"{where}: invalid whitespace or empty preset {raw_ref!r}")
    if any(tok in raw_ref for tok in ("{{", "(", ")")):
        raise RefusedError(f"{where}: templated or parameterized preset {raw_ref!r} is refused")
    if raw_ref == HORISTES_REF:
        canonical, body = HORISTES_REF, state.horistes
    elif ">" in raw_ref or "://" in raw_ref:
        raise RefusedError(f"{where}: non-built-in preset {raw_ref!r} is refused")
    else:
        canonical, body = lookup_internal_preset(raw_ref, state.dump.groups, where)

    state.reached_presets.add(canonical)
    if len(state.reached_presets) > MAX_PRESETS:
        raise ConfigError(f"preset closure exceeds MAX_PRESETS ({MAX_PRESETS})")
    return canonical, body


def validate_rule_keys(where: str, obj: dict[str, object]) -> None:
    """Refuse unknown keys on a rule-context preset or `packageRules[i]` object (rule 3a)."""
    for key in obj:
        if key not in KNOWN_RULE_KEYS:
            raise RefusedError(f"{where}: unknown rule key {key!r}")
    for key in BOOLEAN_RULE_KEYS:
        if key in obj and not isinstance(obj[key], bool):
            raise ConfigError(f"{where}: key {key!r} must be a boolean")


def append_unique_strings(bucket: list[str], items: object) -> None:
    """Append unique `str` entries from list ITEMS into BUCKET."""
    if not isinstance(items, list) and not isinstance(items, tuple):
        return
    for item in items:
        if isinstance(item, str) and item not in bucket:
            bucket.append(item)


def merge_rule_parts(
    parts: list[tuple[dict[str, object], dict[str, tuple[str, ...]]]]
) -> ResolvedRule:
    """Merge ordered `(rule_dict, matchers)` parts into one `ResolvedRule`."""
    merged: dict[str, object] = {}
    unions: dict[str, list[str]] = {}
    for part_dict, part_unions in parts:
        for key, val in part_dict.items():
            if key == "extends":
                continue
            merged[key] = val
            if key in TRACKED_MATCHER_KEYS:
                append_unique_strings(unions.setdefault(key, []), val)
        for mkey, mvals in part_unions.items():
            append_unique_strings(unions.setdefault(mkey, []), mvals)
    return ResolvedRule(
        merged=merged,
        union_matchers={k: tuple(v) for k, v in unions.items()},
    )


def expand_rule_preset_children(
    canon: str,
    body: dict[str, object],
    in_progress: set[str],
    state: ClosureState,
) -> tuple[tuple[str, ...], list[tuple[str, dict[str, object]]]]:
    """Validate rule-preset BODY and resolve its non-cyclic `extends` children."""
    check_nested_directives(body, canon, allow_rule_extends=False)
    validate_rule_keys(canon, body)
    resolved_children: list[str] = []
    pending: list[tuple[str, dict[str, object]]] = []
    for ext_ref in parse_extends(body):
        c_canon, c_body = resolve_preset_ref(ext_ref, state, f"{canon} extends")
        if c_canon in in_progress:
            continue
        resolved_children.append(c_canon)
        if c_canon not in state.resolved_rule_presets:
            pending.append((c_canon, c_body))
    return tuple(resolved_children), pending


def resolve_rule_preset(raw_ref: str, state: ClosureState, where: str) -> ResolvedRule:
    """Iteratively resolve rule-context preset RAW_REF with cycle guard and memoization."""
    root_canon, root_body = resolve_preset_ref(raw_ref, state, where)
    if root_canon in state.resolved_rule_presets:
        return state.resolved_rule_presets[root_canon]

    stack: list[tuple[str, dict[str, object], bool, tuple[str, ...]]] = [
        (root_canon, root_body, False, ())
    ]
    in_progress: set[str] = set()
    steps = 0
    while stack:
        steps += 1
        if steps > MAX_RULE_STEPS:
            raise ConfigError(f"rule preset expansion exceeded {MAX_RULE_STEPS} steps")
        canon, body, expanded, child_canons = stack.pop()
        if canon in state.resolved_rule_presets:
            continue
        if not expanded:
            in_progress.add(canon)
            children, pending = expand_rule_preset_children(canon, body, in_progress, state)
            stack.append((canon, body, True, children))
            for c_canon, c_body in reversed(pending):
                stack.append((c_canon, c_body, False, ()))
        else:
            in_progress.discard(canon)
            parts = [
                (
                    state.resolved_rule_presets[c].merged,
                    state.resolved_rule_presets[c].union_matchers,
                )
                for c in child_canons
            ]
            parts.append((body, {}))
            state.resolved_rule_presets[canon] = merge_rule_parts(parts)

    return state.resolved_rule_presets[root_canon]


def literal_matcher_values(
    rule: dict[str, object], union_matchers: dict[str, tuple[str, ...]], key: str
) -> list[str] | None:
    """Return literal matcher entries for KEY on RULE, or `None` when absent/empty/non-literal."""
    raw = rule.get(key)
    if not isinstance(raw, list) or not raw:
        return None
    combined: list[str] = []
    for item in (*raw, *union_matchers.get(key, ())):
        if not isinstance(item, str) or LITERAL_MATCHER_RE.fullmatch(item) is None:
            return None
        if item not in combined:
            combined.append(item)
    return combined


def is_manager_non_docker_or_disabled(mgr: str, state: ClosureState) -> bool:
    """Report whether manager MGR is either non-Docker-capable or disabled in `renovate.json`."""
    lowered = ascii_lower(mgr)
    if lowered not in state.dump.docker_capable_managers:
        return True
    enabled = state.repo.enabled_managers
    return enabled is not None and lowered not in enabled


def is_deptype_non_docker(dep_type: str, repo: RepoContext) -> bool:
    """Report whether DEP_TYPE is a proven non-Docker depType unused by repo Docker managers."""
    if repo.repo_has_dynamic_docker_deptype or dep_type not in NON_DOCKER_DEP_TYPES:
        return False
    return ascii_lower(dep_type) not in repo.repo_docker_deptypes


def manager_matcher_values(
    rule: dict[str, object],
    union_matchers: dict[str, tuple[str, ...]],
    state: ClosureState,
) -> list[str] | None:
    """Return literal manager matchers after applying the measured migration map."""
    managers = literal_matcher_values(rule, union_matchers, "matchManagers")
    if managers is None:
        return None
    renames = state.dump.manager_renames["matchManagers"]
    return [renames.get(manager, manager) for manager in managers]


def rule_exclusion_reason(
    rule: dict[str, object],
    union_matchers: dict[str, tuple[str, ...]],
    state: ClosureState,
) -> str | None:
    """Return the Docker-exclusion reason (`datasource`, `manager`, `depType`) or `None` (3d)."""
    datasources = literal_matcher_values(rule, union_matchers, "matchDatasources")
    if datasources is not None and all(ascii_lower(ds) != "docker" for ds in datasources):
        return "datasource"

    managers = manager_matcher_values(rule, union_matchers, state)
    if managers is not None and all(
        is_manager_non_docker_or_disabled(m, state) for m in managers
    ):
        return "manager"

    dep_types = literal_matcher_values(rule, union_matchers, "matchDepTypes")
    if dep_types is not None and all(is_deptype_non_docker(dt, state.repo) for dt in dep_types):
        return "depType"

    return None


def accepted_disable(rule: dict[str, object]) -> AcceptedDisable | None:
    """Return the entry of `ACCEPTED_DISABLES` that RULE holds in full, or `None`."""
    matchers = {key: value for key, value in rule.items() if key.startswith("match")}
    if set(rule) - set(matchers) - {"description"} != {"enabled"} or rule["enabled"] is not False:
        return None
    for accepted in ACCEPTED_DISABLES:
        names = matchers.get(accepted.key)
        scope = {key: value for key, value in matchers.items() if key != accepted.key}
        if scope != accepted.scope or not is_str_list(names):
            continue
        added = set(names).difference(accepted.names)
        if set(names).issuperset(accepted.names) and all(
            ADDED_NAME_RES[accepted.key].fullmatch(name) for name in added
        ):
            return accepted
    return None


def check_required_disables(state: ClosureState) -> None:
    """Refuse a closure whose judged rules lack one of `REQUIRED_DISABLES`."""
    for required in REQUIRED_DISABLES:
        if required not in state.provided_disables:
            raise RefusedError(f"{HORISTES_REF}: required disabling rule for {required} is missing")


def package_entry_re(entry: str) -> re.Pattern[str]:
    """Translate one accepted `matchPackageNames` entry (`/re/i`, `x/**`, `x`).

    The pins hold canonical names, so a plain entry loses its Docker Hub host the same way.
    """
    if entry.startswith("/"):
        return re.compile(entry.removeprefix("/").removesuffix("/i"), re.IGNORECASE)
    name = ascii_lower(entry)
    if name.endswith("/**"):
        subtree = canonical_name(name.removesuffix("**") + "x").removesuffix("x")
        return re.compile(rf"\A{re.escape(subtree)}", re.IGNORECASE)
    return re.compile(rf"\A{re.escape(canonical_name(name))}\Z", re.IGNORECASE)


def disabled_pin_entry(rule: dict[str, object], path: str, name: str) -> str | None:
    """Return the entry by which accepted RULE disables image NAME in PATH, or `None`.

    Renovate combines matchers with AND and compares file names without case. The file names of the
    accepted rules are literal paths: `run_self_test` checks the listed ones, `ADDED_NAME_RES` the
    added ones.
    """
    entry: str | None = None
    files = rule.get("matchFileNames")
    if isinstance(files, list):
        entry = next((item for item in files if ascii_lower(item) == ascii_lower(path)), None)
        if entry is None:
            return None
    packages = rule.get("matchPackageNames")
    if isinstance(packages, list):
        # A pin keeps a mixed-case Docker Hub host such as `Docker.io`, which Renovate matches too.
        pinned = canonical_name(ascii_lower(name))
        entry = next((item for item in packages if package_entry_re(item).search(pinned)), None)
    return entry


def refuse_disabled_pins(where: str, rule: dict[str, object], repo: RepoContext) -> None:
    """Refuse an accepted disabling RULE that covers an image pin of the repository."""
    if "matchPackageNames" not in rule and "matchFileNames" not in rule:
        raise ConfigError(f"{where}: accepted rule names neither packages nor files")
    for path, name in repo.pins:
        entry = disabled_pin_entry(rule, path, name)
        if entry is not None:
            raise RefusedError(
                f"{where}: key 'enabled' is false for image pin {name!r} in {path!r} ({entry!r})"
            )


def refuse_major_automerge(
    where: str, rule: dict[str, object], union_matchers: dict[str, tuple[str, ...]]
) -> None:
    """Refuse `automerge: true` unless every update type of RULE is one of the non-major types."""
    if rule.get("automerge") is not True:
        return
    types = literal_matcher_values(rule, union_matchers, "matchUpdateTypes")
    if types is None or not AUTOMERGE_UPDATE_TYPES.issuperset(types):
        raise RefusedError(f"{where}: key 'automerge' is true beyond the non-major update types")


def judge_preset_rule(
    preset_ref: str, rule_index: int, raw_rule: object, state: ClosureState
) -> None:
    """Resolve nested `extends` on `packageRules[rule_index]` and enforce rules 3a, 3c and 3d."""
    where = f"{preset_ref} packageRules[{rule_index}]"
    if not isinstance(raw_rule, dict):
        raise ConfigError(f"{where}: rule must be an object")
    accepted = accepted_disable(raw_rule)
    if accepted is not None:
        refuse_disabled_pins(where, raw_rule, state.repo)
        state.provided_disables.add(accepted.provides)
        state.rules_judged += 1
        state.excluded_reasons["accepted"] += 1
        return
    validate_rule_keys(where, raw_rule)
    parts: list[tuple[dict[str, object], dict[str, tuple[str, ...]]]] = []
    for ext_ref in parse_extends(raw_rule):
        resolved = resolve_rule_preset(ext_ref, state, f"{where} extends")
        parts.append((resolved.merged, resolved.union_matchers))
    parts.append((raw_rule, {}))
    final_rule = merge_rule_parts(parts)
    merged = final_rule.merged
    state.rules_judged += 1
    refuse_major_automerge(where, merged, final_rule.union_matchers)

    has_disable = merged.get("enabled") is False
    bad_keys = [k for k in FORBIDDEN_DOCKER_RULE_KEYS if k in merged]
    if not has_disable and not bad_keys:
        return

    reason = rule_exclusion_reason(merged, final_rule.union_matchers, state)
    if reason is not None:
        state.excluded_reasons[reason] += 1
        return
    if has_disable:
        raise RefusedError(f"{where}: key 'enabled' is false on a Docker-reachable rule")
    raise RefusedError(f"{where}: key {bad_keys[0]!r} is not allowed on a Docker-reachable rule")


def judge_preset_custom_managers(preset_ref: str, raw_managers: object) -> None:
    """Refuse any preset `customManager` unless `is_non_docker_manager` holds (rule 3e)."""
    if not isinstance(raw_managers, list):
        raise ConfigError(f"{preset_ref}: customManagers must be a list")
    for idx, mgr in enumerate(raw_managers):
        where = f"{preset_ref} customManagers[{idx}]"
        if not isinstance(mgr, dict):
            raise ConfigError(f"{where}: entry must be an object")
        groups = manager_named_groups(mgr, where)
        if not is_non_docker_manager(mgr, groups):
            ds = mgr.get("datasourceTemplate")
            raise RefusedError(
                f"{where}: key 'datasourceTemplate' ({ds!r}) may create Docker dependencies"
            )


def path_has_segments(rel_path: str, segs_lower: list[str]) -> bool:
    """Report whether REL_PATH holds the ASCII-lowercased SEGS_LOWER as consecutive segments."""
    parts = [ascii_lower(part) for part in rel_path.split("/")]
    size = len(segs_lower)
    return any(parts[at : at + size] == segs_lower for at in range(len(parts) - size + 1))


def judge_one_ignore_pattern(where: str, pat: str, repo: RepoContext) -> None:
    """Validate one `ignorePaths` entry against `**/<segment>[/<segment>...]/**` and repo paths."""
    match = IGNORE_SEGMENTS_RE.fullmatch(pat)
    segs = ascii_lower(match.group(1)).split("/") if match is not None else []
    if not segs or "." in segs or ".." in segs:
        raise RefusedError(
            f"{where}: key 'ignorePaths' entry {pat!r} is not '**/<segment>[/<segment>...]/**'"
        )
    for pin_path, _name in repo.pins:
        if path_has_segments(pin_path, segs):
            raise RefusedError(
                f"{where}: key 'ignorePaths' entry {pat!r} matches image pin path {pin_path!r}"
            )
    for mfp in repo.repo_docker_manager_patterns:
        if not is_exact_file_pattern(mfp):
            raise RefusedError(
                f"{where}: repo Docker customManager pattern {mfp!r} is not an exact path"
            )
        if path_has_segments(mfp, segs):
            raise RefusedError(
                f"{where}: key 'ignorePaths' entry {pat!r} matches manager path {mfp!r}"
            )


def judge_ignore_paths(preset_ref: str, raw_paths: object, repo: RepoContext) -> None:
    """Enforce the literal `ignorePaths` form and check pin and manager paths (rule 3f)."""
    if not is_str_list(raw_paths):
        raise ConfigError(f"{preset_ref}: ignorePaths must be a list of strings")
    for idx, pat in enumerate(raw_paths):  # type: ignore[arg-type]
        judge_one_ignore_pattern(f"{preset_ref} ignorePaths[{idx}]", pat, repo)


def require_allowed_subdict(
    preset_ref: str, key: str, value: object, allowed: frozenset[str]
) -> dict[str, object]:
    """Require VALUE on PRESET_REF.KEY to be a dict whose keys lie in ALLOWED."""
    if not isinstance(value, dict) or not set(value.keys()).issubset(allowed):
        raise RefusedError(f"{preset_ref}: key {key!r} has unmodeled subkeys")
    return value


def judge_top_subobjects(preset_ref: str, body: dict[str, object], repo: RepoContext) -> None:
    """Validate nested dictionaries allowed at top level of a preset (`nuget`, `gomod`, etc.)."""
    if "dependencyDashboard" in body:
        require_allowed_subdict(
            preset_ref, "dependencyDashboard", body["dependencyDashboard"], ALLOWED_DASHBOARD_KEYS
        )
    if "vulnerabilityAlerts" in body:
        require_allowed_subdict(
            preset_ref, "vulnerabilityAlerts", body["vulnerabilityAlerts"], ALLOWED_PRESET_VULN_KEYS
        )
    if "nuget" in body:
        nuget = require_allowed_subdict(preset_ref, "nuget", body["nuget"], ALLOWED_NUGET_KEYS)
        if "ignorePaths" in nuget:
            judge_ignore_paths(f"{preset_ref}.nuget", nuget["ignorePaths"], repo)
    if "gomod" in body:
        gomod = require_allowed_subdict(preset_ref, "gomod", body["gomod"], ALLOWED_GOMOD_KEYS)
        if "vulnerabilityAlerts" in gomod:
            require_allowed_subdict(
                f"{preset_ref}.gomod",
                "vulnerabilityAlerts",
                gomod["vulnerabilityAlerts"],
                ALLOWED_GOMOD_VULN_KEYS,
            )


def check_top_disable_and_redirects(preset_ref: str, body: dict[str, object]) -> None:
    """Refuse top-level `enabled: false`, `TOP_REDIRECT_KEYS` and `enabledManagers` (rule 3b)."""
    if "enabled" in body:
        if not isinstance(body["enabled"], bool):
            raise ConfigError(f"{preset_ref}: key 'enabled' must be a boolean")
        if body["enabled"] is False:
            raise RefusedError(f"{preset_ref}: top-level key 'enabled' is false")
    for redirect_key in TOP_REDIRECT_KEYS:
        if redirect_key in body:
            raise RefusedError(f"{preset_ref}: top-level key {redirect_key!r} is not allowed")
    if "enabledManagers" in body:
        raise RefusedError(f"{preset_ref}: top-level key 'enabledManagers' is not allowed")


def check_top_automerge(preset_ref: str, body: dict[str, object]) -> None:
    """Refuse non-boolean merge keys and a top-level `automerge: true`, which would cover majors."""
    for key in BOOLEAN_TOP_KEYS:
        if key in body and not isinstance(body[key], bool):
            raise ConfigError(f"{preset_ref}: key {key!r} must be a boolean")
    if body.get("automerge") is True:
        raise RefusedError(f"{preset_ref}: top-level key 'automerge' is true for major updates too")


def is_forbidden_top_manager_block(key: str, state: ClosureState) -> bool:
    """Report whether top-level KEY is a forbidden Docker-capable built-in manager block."""
    lowered = ascii_lower(key)
    if lowered not in state.dump.docker_capable_managers:
        return False
    enabled = state.repo.enabled_managers
    return enabled is None or lowered in enabled or key != "nuget"


def check_top_prohibited_keys(
    preset_ref: str, body: dict[str, object], state: ClosureState
) -> None:
    """Refuse top-level disable/redirect/manager blocks and keys outside `ALLOWED_PRESET_TOP_KEYS`."""
    check_top_disable_and_redirects(preset_ref, body)
    check_top_automerge(preset_ref, body)
    for key in body:
        if is_forbidden_top_manager_block(key, state):
            raise RefusedError(
                f"{preset_ref}: top-level Docker-capable manager block {key!r} is not allowed"
            )
        if key not in ALLOWED_PRESET_TOP_KEYS:
            raise RefusedError(f"{preset_ref}: unknown top-level key {key!r}")


# Prove a positive duration only for single, whole-unit waits supported by Renovate.
POSITIVE_WAIT = re.compile(
    r"[1-9][0-9]{0,8} *(?:years?|yrs?|y|months?|weeks?|w|days?|d|hours?|hrs?|h|"
    r"minutes?|mins?|m|seconds?|secs?|s|milliseconds?|msecs?|ms)"
)


def positive_wait(age: object) -> bool:
    """Apply the ms length limit after Renovate converts whole months to days."""
    if not isinstance(age, str):
        return False
    spec = age.strip()
    if POSITIVE_WAIT.fullmatch(spec) is None:
        return False
    # The nine-digit input bound keeps the converted day count below 100 characters.
    return spec.endswith(("month", "months")) or len(spec) <= 100


def check_sync_wait(state: ClosureState) -> None:
    """Require a proven wait across the top-level closure when sync is enabled."""
    if not state.sync_requested:
        return
    repo = state.repo
    ages = [repo.top_minimum_release_age] if repo.has_top_minimum_release_age else state.inherited_ages
    if not ages or not all(positive_wait(age) for age in ages):
        raise RefusedError("package manager sync requires a positive top-level minimumReleaseAge")


def judge_top_release_age(preset_ref: str, body: dict[str, object], state: ClosureState) -> None:
    """Validate a preset release wait unless the repository overrides its value."""
    sync = "minimumReleaseAgePackageManagerSync"
    if sync in body and body[sync] is not True:
        raise RefusedError(f"{preset_ref}: top-level {sync} must be true")
    state.sync_requested |= sync in body
    if "minimumReleaseAge" not in body:
        return
    age = body["minimumReleaseAge"]
    if age is not None and not isinstance(age, str):
        raise ConfigError(f"{preset_ref}: top-level minimumReleaseAge must be string or null")
    state.inherited_ages.append(age)
    if not state.repo.has_top_minimum_release_age and is_age_disabled(age):
        raise RefusedError(
            f"{preset_ref}: top-level minimumReleaseAge {age!r} disables the release wait"
        )


def judge_top_preset(preset_ref: str, body: dict[str, object], state: ClosureState) -> tuple[str, ...]:
    """Judge one top-context preset body against rules 3a–3f and return its `extends` list."""
    check_nested_directives(body, preset_ref, allow_rule_extends=True)
    check_top_prohibited_keys(preset_ref, body, state)
    judge_top_release_age(preset_ref, body, state)
    judge_top_subobjects(preset_ref, body, state.repo)
    if "ignorePaths" in body:
        judge_ignore_paths(preset_ref, body["ignorePaths"], state.repo)
    if "customManagers" in body:
        judge_preset_custom_managers(preset_ref, body["customManagers"])
    if "packageRules" in body:
        raw_rules = body["packageRules"]
        if not isinstance(raw_rules, list):
            raise ConfigError(f"{preset_ref}: packageRules must be a list")
        for idx, raw_rule in enumerate(raw_rules):
            judge_preset_rule(preset_ref, idx, raw_rule, state)
    return parse_extends(body)


def run_self_test() -> None:
    """Verify rule merges retain ordered matcher unions and reject nonliteral exclusions."""
    empty = merge_rule_parts([])
    if empty.merged or empty.union_matchers:
        raise AssertionError("empty rule merge mismatch")
    merged = merge_rule_parts([
        ({"matchDatasources": ["docker"]}, {}),
        ({"matchDatasources": ["npm"], "enabled": False}, {}),
    ])
    values = literal_matcher_values(merged.merged, merged.union_matchers, "matchDatasources")
    if values != ["npm", "docker"] or merged.merged.get("enabled") is not False:
        raise AssertionError("rule matcher union lost an inherited Docker datasource")
    for value in ([], ["/docker/"], ["__proto__"], [3]):
        if literal_matcher_values({"matchManagers": value}, {}, "matchManagers") is not None:
            raise AssertionError("nonliteral matcher allowed an exclusion")
    for accepted in ACCEPTED_DISABLES:
        for file_name in accepted.names if accepted.key == "matchFileNames" else ():
            if LITERAL_PATH_RE.fullmatch(file_name) is None:
                raise AssertionError(f"accepted file name {file_name!r} is no literal path")
