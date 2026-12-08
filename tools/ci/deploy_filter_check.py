# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Require Go manifests and deploy-job scripts in the CI deploy path filter.

Checks .github/workflows/ci.yml (--workflow) and Makefile (--makefile):
- go.mod and go.sum must match a deploy filter pattern.
- Every tools/ path ending in .sh, .py or .sql named in a recipe line of the
  Makefile targets deploy-verify and e2e-chart-install, plus every file those
  shell scripts source with `. "$(dirname "$0")/<file>"` or
  `source "$(dirname "$0")/<file>"` transitively (bounded to at most 64 files),
  must match a deploy filter pattern via fnmatch.fnmatchcase. Each recipe or
  script line may hold at most 64 matches; past that per-line bound the check
  fails.
Exit 0 = all required paths match (or --self-test passed), 1 = unmatched path,
bound exceeded, or failed self-test, 2 = an input file could not be read.
"""

from __future__ import annotations

import argparse
import fnmatch
import itertools
import posixpath
import re
import sys
import tempfile
from collections.abc import Callable
from pathlib import Path

DEFAULT_WORKFLOW = Path(".github/workflows/ci.yml")
DEFAULT_MAKEFILE = Path("Makefile")
MANIFESTS = ("go.mod", "go.sum")
DEPLOY_TARGETS = ("deploy-verify", "e2e-chart-install")
DEPLOY_TARGETS_SET = frozenset(DEPLOY_TARGETS)
DRAIN_SCRIPT = "tools/e2e/chart_drain.sh"
PLANTED_RECIPE_SCRIPT = "tools/e2e/planted_unlisted.sh"

MAX_FILES = 64
MAX_PATTERNS = 256
MAX_REQUIRED = MAX_FILES + len(MANIFESTS)
MAX_LINES = 16384
MAX_LINE_CHARS = 4096
MAX_LINE_MATCHES = 64
# sourced_paths returns at most this many entries: bounded_lines refuses more lines and
# bounded_line_matches more matches per line. Repeats count; MAX_FILES bounds unique paths.
MAX_SOURCINGS = MAX_LINES * MAX_LINE_MATCHES
# Plant 4 checks discovery against a filter of its own, so a valid wildcard in the real
# filter (tools/e2e/**) cannot cover the planted script.
PLANT4_PATTERNS = (*MANIFESTS, "tools/deploy/**")

FILTER_HEADER = re.compile(r"^(\s{12})deploy:\s*$")
PATTERN = re.compile(r"^\s+-\s+['\"]([^'\"]+)['\"]\s*$")
TARGET_HEADER = re.compile(r"^([A-Za-z0-9_./ -]+?)\s*:(?![=])")
RAW_TOOL_RE = re.compile(
    r"tools/[A-Za-z0-9_./-]*[A-Za-z0-9_-]\.(?:sh|py|sql)(?![A-Za-z0-9_./-])"
)
SOURCE_RE = re.compile(
    r"(?:^|[;&|{(]|\b(?:then|do|else)\b)\s*(?:\.|source)\s+"
    r'"\$\(dirname\s+(?:"\$0"|\$0|"\$\{BASH_SOURCE\[0\]\}"|\$\{BASH_SOURCE\[0\]\})\)/'
    r'([^"$`\s;&|)}]+)"(?=\s|$|[;&|)}])'
)

COMMENT_STARTERS = frozenset((" ", "\t", ";", "&", "|", "(", ")"))
ESCAPED_RETURN = {"escape": "none", "double_escape": "double"}
QUOTE_OPEN = {"'": "single", '"': "double", "\\": "escape"}
PATH_CHARS = frozenset(
    "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_./-"
)


class ReadError(Exception):
    """Raised when a workflow, Makefile, or sourced script cannot be read."""

    def __init__(self, path: Path, error: Exception) -> None:
        """Record the unreadable file path and underlying exception."""
        super().__init__(f"{path}: {error}")
        self.path = path
        self.error = error


class FilterCheckError(Exception):
    """Raised when an input exceeds a scalar bound or violates structure."""


def read_source(path: Path) -> str:
    """Read UTF-8 text from path or raise ReadError with path and error."""
    try:
        return path.read_text(encoding="utf-8")
    except (OSError, UnicodeError) as error:
        raise ReadError(path, error) from error


def bounded_lines(source: str, label: str) -> list[str]:
    """Split source into lines, failing if MAX_LINES is exceeded."""
    lines = source.splitlines()
    if len(lines) > MAX_LINES:
        raise FilterCheckError(f"{label}: exceeds bound of {MAX_LINES} lines")
    return lines


def deploy_patterns(source: str, label: str = str(DEFAULT_WORKFLOW)) -> list[str]:
    """Read only the deploy path list inside dorny/paths-filter's literal block."""
    patterns: list[str] = []
    inside = False
    for line in bounded_lines(source, label)[:MAX_LINES]:
        if not inside:
            inside = FILTER_HEADER.match(line) is not None
            continue
        if line.strip() and len(line) - len(line.lstrip()) <= 12:
            break
        match = PATTERN.match(line)
        if match:
            if len(patterns) >= MAX_PATTERNS:
                raise FilterCheckError(
                    f"{label}: deploy filter exceeds bound of {MAX_PATTERNS} patterns"
                )
            patterns.append(match.group(1))
    return patterns


def next_quote_state(state: str, char: str) -> str:
    """Advance the shell quote state by one character."""
    if state in ESCAPED_RETURN:
        return ESCAPED_RETURN[state]
    if state == "single":
        return "none" if char == "'" else "single"
    if state == "double":
        if char == "\\":
            return "double_escape"
        return "none" if char == '"' else "double"
    return QUOTE_OPEN.get(char, "none")


def strip_shell_comment(line: str) -> str:
    """Remove an unquoted POSIX shell comment starting at a token boundary."""
    if len(line) > MAX_LINE_CHARS:
        raise FilterCheckError(f"line exceeds bound of {MAX_LINE_CHARS} characters")
    state = "none"
    for idx, char in enumerate(line[:MAX_LINE_CHARS]):
        if (
            state == "none"
            and char == "#"
            and (idx == 0 or line[idx - 1] in COMMENT_STARTERS)
        ):
            return line[:idx]
        state = next_quote_state(state, char)
    return line


def header_targets(line: str) -> set[str]:
    """Extract target names from a column-0 Makefile rule header."""
    head = line.split("#", 1)[0]
    match = TARGET_HEADER.match(head)
    if match is None:
        return set()
    return set(match.group(1).split())


def header_continues(line: str) -> bool:
    """Report whether a non-recipe Makefile line continues with a trailing backslash."""
    head = line.split("#", 1)[0]
    if "#" in line:
        return line.rstrip("\r").endswith("\\")
    return head.rstrip("\r").endswith("\\")


def recipe_lines(makefile_source: str, label: str) -> list[str]:
    """Return recipe lines of DEPLOY_TARGETS and require every target to exist."""
    collected: list[str] = []
    seen_targets: set[str] = set()
    active = False
    skip_header = False
    for raw in bounded_lines(makefile_source, label)[:MAX_LINES]:
        if skip_header:
            skip_header = header_continues(raw)
            continue
        if raw.startswith("\t"):
            if active:
                collected.append(raw[1:])
            continue
        stripped = raw.strip()
        if not stripped or stripped.startswith("#"):
            continue
        matched = header_targets(raw) & DEPLOY_TARGETS_SET
        seen_targets |= matched
        active = bool(matched)
        skip_header = header_continues(raw)
    missing = [target for target in DEPLOY_TARGETS if target not in seen_targets]
    if missing:
        raise FilterCheckError(
            f"{label}: missing Makefile target(s): {', '.join(missing)}"
        )
    return collected


def valid_tool_prefix(line: str, start: int) -> bool:
    """Report whether a tools/ substring starts at a token boundary or after ./."""
    if start == 0 or line[start - 1] not in PATH_CHARS:
        return True
    if line[:start].endswith("./"):
        return start == 2 or line[start - 3] not in PATH_CHARS
    return False


def normalize_rel_path(raw_path: str, origin: str) -> str:
    """Normalize a POSIX relative path and refuse parent-directory escapes."""
    norm = posixpath.normpath(raw_path)
    if posixpath.isabs(raw_path) or norm == ".." or norm.startswith("../"):
        raise FilterCheckError(f"{origin}: path {raw_path!r} escapes repository root")
    return norm


def add_bounded(items: list[str], seen: set[str], path: str, label: str) -> None:
    """Add path to items and seen, failing once MAX_FILES (64) is exceeded."""
    if len(items) >= MAX_FILES:
        raise FilterCheckError(
            f"{label}: required files exceed scalar bound of {MAX_FILES} files"
        )
    seen.add(path)
    items.append(path)


def bounded_line_matches(
    pattern: re.Pattern[str], line: str, label: str
) -> list[re.Match[str]]:
    """Return regex matches in line, failing past MAX_LINE_MATCHES (64)."""
    matches = list(itertools.islice(pattern.finditer(line), MAX_LINE_MATCHES + 1))
    if len(matches) > MAX_LINE_MATCHES:
        raise FilterCheckError(
            f"{label}: line exceeds scalar bound of {MAX_LINE_MATCHES} matches"
        )
    return matches


def recipe_tool_paths(lines: list[str], label: str) -> list[str]:
    """Collect unique tools/ .sh, .py and .sql paths named in recipe lines."""
    found: list[str] = []
    seen: set[str] = set()
    for line in lines[:MAX_LINES]:
        clean = strip_shell_comment(line).strip()
        if not clean:
            continue
        for match in bounded_line_matches(RAW_TOOL_RE, clean, label)[:MAX_LINE_MATCHES]:
            if not valid_tool_prefix(clean, match.start()):
                continue
            path = normalize_rel_path(match.group(0), label)
            if path not in seen:
                add_bounded(found, seen, path, label)
    return found


def sourced_paths(script_path: str, source: str) -> list[str]:
    """Return repo-relative paths sourced via $(dirname "$0")/<file> in script_path."""
    parent = posixpath.dirname(script_path)
    out: list[str] = []
    for line in bounded_lines(source, script_path)[:MAX_LINES]:
        clean = strip_shell_comment(line).strip()
        if not clean:
            continue
        for match in bounded_line_matches(SOURCE_RE, clean, script_path)[
            :MAX_LINE_MATCHES
        ]:
            rel = match.group(1)
            if posixpath.isabs(rel):
                raise FilterCheckError(
                    f"{script_path}: sourced path {rel!r} is absolute"
                )
            joined = posixpath.join(parent, rel) if parent else rel
            out.append(normalize_rel_path(joined, script_path))
    return out


def read_contained_script(root: Path, rel_path: str) -> str:
    """Read rel_path under root, refusing paths resolving outside root."""
    root_resolved = root.resolve()
    candidate = root / rel_path
    if not candidate.resolve().is_relative_to(root_resolved):
        raise FilterCheckError(f"{rel_path}: resolves outside {root}")
    return read_source(candidate)


def required_paths(
    makefile_source: str, root: Path, label: str = str(DEFAULT_MAKEFILE)
) -> list[str]:
    """Return Go manifests plus recipe tools/ files and transitively sourced files."""
    discovered = recipe_tool_paths(recipe_lines(makefile_source, label), label)
    seen = set(discovered)
    queue = [path for path in discovered[:MAX_FILES] if path.endswith(".sh")]
    cursor = 0
    for _ in range(MAX_FILES):
        if cursor >= len(queue):
            break
        current = queue[cursor]
        cursor += 1
        text = read_contained_script(root, current)
        for sourced in sourced_paths(current, text)[:MAX_SOURCINGS]:
            if sourced not in seen:
                add_bounded(discovered, seen, sourced, label)
                queue.append(sourced)
    if cursor < len(queue):
        raise FilterCheckError(
            f"{label}: required files exceed scalar bound of {MAX_FILES} files"
        )
    return [*MANIFESTS, *sorted(discovered)]


def unmatched_paths(required: list[str], patterns: list[str]) -> list[str]:
    """Return required paths unmatched by any deploy filter pattern."""
    bounded_pats = patterns[:MAX_PATTERNS]
    return [
        path
        for path in required[:MAX_REQUIRED]
        if not any(fnmatch.fnmatchcase(path, pattern) for pattern in bounded_pats)
    ]


def check_transitive_bound() -> bool:
    """Verify transitive source chain at 64 files passes and 65 files fails naming 64."""
    with tempfile.TemporaryDirectory() as tmp_name:
        tmp = Path(tmp_name)
        deploy_dir = tmp / "tools" / "deploy"
        deploy_dir.mkdir(parents=True)
        for idx in range(1, MAX_FILES):
            cmd = "source" if idx % 2 else "."
            (deploy_dir / f"s{idx:02d}.sh").write_text(
                f'{cmd} "$(dirname "$0")/s{idx + 1:02d}.sh"\n', encoding="utf-8"
            )
        leaf = deploy_dir / f"s{MAX_FILES:02d}.sh"
        leaf.write_text("# leaf\n", encoding="utf-8")
        mk = (
            "deploy-verify:\n\tbash tools/deploy/s01.sh\n"
            "e2e-chart-install:\n\tbash tools/deploy/s01.sh\n"
        )
        if len(required_paths(mk, tmp, "planted-64")) != len(MANIFESTS) + MAX_FILES:
            print("deploy filter self-test: 64-file chain miscounted", file=sys.stderr)
            return False
        (deploy_dir / f"s{MAX_FILES + 1:02d}.sh").write_text("# x\n", encoding="utf-8")
        leaf.write_text(
            f'source "$(dirname "$0")/s{MAX_FILES + 1:02d}.sh"\n', encoding="utf-8"
        )
        try:
            required_paths(mk, tmp, "planted-65")
        except FilterCheckError as error:
            return str(MAX_FILES) in str(error)
    print("deploy filter self-test: 65-file chain was not refused", file=sys.stderr)
    return False


def check_repeated_source_plant() -> bool:
    """Verify a script sourced after 64 repeats of another on an earlier line is required."""
    want = "tools/deploy/b.sh"
    with tempfile.TemporaryDirectory() as tmp_name:
        tmp = Path(tmp_name)
        deploy_dir = tmp / "tools" / "deploy"
        deploy_dir.mkdir(parents=True)
        repeated = "; ".join(
            '. "$(dirname "$0")/a.sh"' for _ in range(MAX_LINE_MATCHES)
        )
        (deploy_dir / "main.sh").write_text(
            f'{repeated}\n. "$(dirname "$0")/b.sh"\n', encoding="utf-8"
        )
        (deploy_dir / "a.sh").write_text("# a\n", encoding="utf-8")
        (deploy_dir / "b.sh").write_text("# b\n", encoding="utf-8")
        mk = (
            "deploy-verify:\n\tbash tools/deploy/main.sh\n"
            "e2e-chart-install:\n\tbash tools/deploy/main.sh\n"
        )
        required = required_paths(mk, tmp, "planted-repeat")
    if want not in required:
        print(
            f"deploy filter self-test: repeated sourcings hid {want}: {required!r}",
            file=sys.stderr,
        )
        return False
    print(
        f"deploy filter self-test: {want} after {MAX_LINE_MATCHES} repeated sourcings required"
    )
    return True


def check_unlisted_recipe_plant() -> bool:
    """Verify plant 4: a recipe naming an unlisted tools/e2e script is reported."""
    with tempfile.TemporaryDirectory() as tmp_name:
        tmp = Path(tmp_name)
        (tmp / "tools" / "deploy").mkdir(parents=True)
        (tmp / "tools" / "e2e").mkdir(parents=True)
        (tmp / "tools" / "deploy" / "render.sh").write_text("# ok\n", encoding="utf-8")
        (tmp / PLANTED_RECIPE_SCRIPT).write_text("# planted\n", encoding="utf-8")
        planted_mk = (
            "deploy-verify:\n"
            "\t# tools/e2e/comment_only.sh\n"
            "\tsh tools/deploy/render.sh\n"
            "e2e-chart-install:\n"
            f"\tbash {PLANTED_RECIPE_SCRIPT}\n"
        )
        missing = unmatched_paths(
            required_paths(planted_mk, tmp, "planted-Makefile"), list(PLANT4_PATTERNS)
        )
    if missing != [PLANTED_RECIPE_SCRIPT]:
        print(
            f"deploy filter self-test: plant 4 yielded {missing!r}",
            file=sys.stderr,
        )
        return False
    print(f"deploy filter self-test: plant 4 rejected: {', '.join(missing)}")
    return True


def raises_match_bound(call: Callable[[], object], label: str) -> bool:
    """Report whether call() raises FilterCheckError naming label and MAX_LINE_MATCHES."""
    try:
        call()
    except FilterCheckError as error:
        msg = str(error)
        return label in msg and str(MAX_LINE_MATCHES) in msg
    return False


def check_line_match_bound() -> bool:
    """Verify per-line 64-match boundary and >64 refusal for recipes and sourcings."""
    distinct_64 = " ".join(
        f"tools/deploy/p{idx:02d}.sh" for idx in range(MAX_LINE_MATCHES)
    )
    if len(recipe_tool_paths([distinct_64], "recipe-64")) != MAX_LINE_MATCHES:
        print("deploy filter self-test: 64 recipe paths miscounted", file=sys.stderr)
        return False
    repeated_65 = " ".join(
        [*(["tools/deploy/render.sh"] * MAX_LINE_MATCHES), "tools/e2e/hidden.sh"]
    )
    distinct_65 = f"{distinct_64} tools/deploy/p{MAX_LINE_MATCHES:02d}.sh"
    source_64 = "; ".join('. "$(dirname "$0")/a.sh"' for _ in range(MAX_LINE_MATCHES))
    source_65 = f'{source_64}; . "$(dirname "$0")/hidden.sh"'
    if len(sourced_paths(DRAIN_SCRIPT, source_64)) != MAX_LINE_MATCHES:
        print("deploy filter self-test: 64 sourcings miscounted", file=sys.stderr)
        return False
    refused = (
        raises_match_bound(
            lambda: recipe_tool_paths([repeated_65], "recipe-repeat-65"),
            "recipe-repeat-65",
        )
        and raises_match_bound(
            lambda: recipe_tool_paths([distinct_65], "recipe-distinct-65"),
            "recipe-distinct-65",
        )
        and raises_match_bound(
            lambda: sourced_paths("tools/e2e/planted.sh", source_65),
            "tools/e2e/planted.sh",
        )
    )
    if not refused:
        print(
            "deploy filter self-test: >64 per-line matches was not refused",
            file=sys.stderr,
        )
        return False
    print(
        f"deploy filter self-test: per-line match bound ({MAX_LINE_MATCHES}) verified"
    )
    return True


def check_manifest_plant(required: list[str], patterns: list[str]) -> bool:
    """Verify plant 1: dropping Go manifests reports go.mod and go.sum."""
    plant1 = [pat for pat in patterns[:MAX_PATTERNS] if pat not in MANIFESTS]
    miss1 = unmatched_paths(required, plant1)
    if miss1 != list(MANIFESTS):
        print(f"deploy filter self-test: plant 1 yielded {miss1!r}", file=sys.stderr)
        return False
    print(f"deploy filter self-test: plant 1 rejected: {', '.join(miss1)}")
    return True


def check_drain_plant(
    required: list[str], patterns: list[str], label: str = "plant 2"
) -> bool:
    """Drop patterns matching DRAIN_SCRIPT and require DRAIN_SCRIPT and only covered misses."""
    dropped: list[str] = []
    kept: list[str] = []
    for pat in patterns[:MAX_PATTERNS]:
        (dropped if fnmatch.fnmatchcase(DRAIN_SCRIPT, pat) else kept).append(pat)
    miss = unmatched_paths(required, kept)
    only_dropped = all(
        any(fnmatch.fnmatchcase(path, pat) for pat in dropped[:MAX_PATTERNS])
        for path in miss[:MAX_REQUIRED]
    )
    if DRAIN_SCRIPT not in miss or not only_dropped:
        print(f"deploy filter self-test: {label} yielded {miss!r}", file=sys.stderr)
        return False
    print(f"deploy filter self-test: {label} rejected: {', '.join(miss)}")
    return True


def replace_drain_patterns(
    patterns: list[str], replacement: str, required: list[str]
) -> list[str]:
    """Replace every pattern matching DRAIN_SCRIPT with replacement.

    A replaced wildcard (tools/e2e/**) may cover other required files that replacement
    does not; those stay listed by name, so only DRAIN_SCRIPT moves to the glob.
    """
    out: list[str] = []
    for pat in patterns[:MAX_PATTERNS]:
        if not fnmatch.fnmatchcase(DRAIN_SCRIPT, pat):
            out.append(pat)
            continue
        out.append(replacement)
        out.extend(
            path
            for path in required[:MAX_REQUIRED]
            if fnmatch.fnmatchcase(path, pat)
            and not fnmatch.fnmatchcase(path, replacement)
        )
    if len(out) > MAX_PATTERNS:
        raise FilterCheckError(
            f"plant 2 patterns exceed scalar bound of {MAX_PATTERNS} patterns"
        )
    return out


def e2e_wildcard_patterns(patterns: list[str]) -> list[str]:
    """Return patterns with every tools/e2e entry replaced by one tools/e2e/** pattern."""
    return [
        pat
        for pat in patterns[:MAX_PATTERNS]
        if pat != "tools/e2e" and not pat.startswith("tools/e2e/")
    ] + ["tools/e2e/**"]


def check_e2e_glob_plant(required: list[str], patterns: list[str]) -> bool:
    """Verify plant 3: replacing tools/e2e entries with tools/e2e/** still covers all."""
    miss3 = unmatched_paths(required, e2e_wildcard_patterns(patterns))
    if miss3:
        print(f"deploy filter self-test: plant 3 yielded {miss3!r}", file=sys.stderr)
        return False
    print("deploy filter self-test: plant 3 (tools/e2e/** boundary) accepted")
    return True


def self_test(workflow_source: str, makefile_source: str, root: Path) -> bool:
    """Run planted positive, negative and boundary cases against the check."""
    patterns = deploy_patterns(workflow_source)
    required = required_paths(makefile_source, root)
    clean_missing = unmatched_paths(required, patterns)
    if clean_missing:
        print(
            f"deploy filter self-test: clean inputs miss {', '.join(clean_missing)}",
            file=sys.stderr,
        )
        return False
    glob_drain = replace_drain_patterns(patterns, "tools/e2e/chart_*.sh", required)
    return (
        check_manifest_plant(required, patterns)
        and check_drain_plant(required, patterns)
        and check_drain_plant(required, glob_drain, "plant 2 (chart_*.sh)")
        and check_drain_plant(
            required, e2e_wildcard_patterns(patterns), "plant 2 (tools/e2e/**)"
        )
        and check_e2e_glob_plant(required, patterns)
        and check_transitive_bound()
        and check_repeated_source_plant()
        and check_line_match_bound()
        and check_unlisted_recipe_plant()
    )


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    """Parse command-line options."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--self-test", action="store_true")
    parser.add_argument(
        "--workflow",
        type=Path,
        default=DEFAULT_WORKFLOW,
        metavar="PATH",
        help="workflow YAML containing dorny/paths-filter deploy list",
    )
    parser.add_argument(
        "--makefile",
        type=Path,
        default=DEFAULT_MAKEFILE,
        metavar="PATH",
        help="Makefile containing deploy-verify and e2e-chart-install",
    )
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    """Check the deploy path filter or run its planted cases."""
    args = parse_args(argv)
    try:
        workflow_source = read_source(args.workflow)
        makefile_source = read_source(args.makefile)
        if args.self_test:
            return (
                0
                if self_test(workflow_source, makefile_source, args.makefile.parent)
                else 1
            )
        patterns = deploy_patterns(workflow_source, str(args.workflow))
        required = required_paths(
            makefile_source, args.makefile.parent, str(args.makefile)
        )
    except ReadError as err:
        print(f"deploy filter: read {err.path}: {err.error}", file=sys.stderr)
        return 2
    except FilterCheckError as err:
        print(f"deploy filter: {err}", file=sys.stderr)
        return 1
    missing = unmatched_paths(required, patterns)
    if missing:
        print(
            f"deploy filter: {args.workflow}: missing path match for {', '.join(missing)}",
            file=sys.stderr,
        )
        return 1
    print(f"deploy filter: {len(required)} required paths match")
    return 0


if __name__ == "__main__":
    sys.exit(main())
