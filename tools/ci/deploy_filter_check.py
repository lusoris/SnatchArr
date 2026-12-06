# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Require Go manifests and deploy-job scripts in the CI deploy path filter.

Checks .github/workflows/ci.yml (--workflow) and Makefile (--makefile):
- go.mod and go.sum must match a deploy filter pattern.
- Every tools/ path ending in .sh, .py or .sql named in a recipe line of the
  Makefile targets deploy-verify and e2e-chart-install, plus every file those
  shell scripts source with `. "$(dirname "$0")/<file>"` or
  `source "$(dirname "$0")/<file>"` transitively (bounded to at most 64 files),
  must match a deploy filter pattern via fnmatch.fnmatchcase.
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


def recipe_tool_paths(lines: list[str], label: str) -> list[str]:
    """Collect unique tools/ .sh, .py and .sql paths named in recipe lines."""
    found: list[str] = []
    seen: set[str] = set()
    for line in lines[:MAX_LINES]:
        clean = strip_shell_comment(line).strip()
        if not clean:
            continue
        for match in itertools.islice(RAW_TOOL_RE.finditer(clean), MAX_LINE_MATCHES):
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
        for match in itertools.islice(SOURCE_RE.finditer(clean), MAX_LINE_MATCHES):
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
        for sourced in sourced_paths(current, text)[:MAX_FILES]:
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


def check_unlisted_recipe_plant(patterns: list[str]) -> bool:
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
            required_paths(planted_mk, tmp, "planted-Makefile"), patterns
        )
    if missing != [PLANTED_RECIPE_SCRIPT]:
        print(
            f"deploy filter self-test: plant 4 yielded {missing!r}",
            file=sys.stderr,
        )
        return False
    print(f"deploy filter self-test: plant 4 rejected: {', '.join(missing)}")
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
    plant1 = [pat for pat in patterns[:MAX_PATTERNS] if pat not in MANIFESTS]
    miss1 = unmatched_paths(required, plant1)
    if miss1 != list(MANIFESTS):
        print(f"deploy filter self-test: plant 1 yielded {miss1!r}", file=sys.stderr)
        return False
    print(f"deploy filter self-test: plant 1 rejected: {', '.join(miss1)}")
    plant2 = [pat for pat in patterns[:MAX_PATTERNS] if pat != DRAIN_SCRIPT]
    miss2 = unmatched_paths(required, plant2)
    if miss2 != [DRAIN_SCRIPT]:
        print(f"deploy filter self-test: plant 2 yielded {miss2!r}", file=sys.stderr)
        return False
    print(f"deploy filter self-test: plant 2 rejected: {', '.join(miss2)}")
    plant3 = [
        pat
        for pat in patterns[:MAX_PATTERNS]
        if pat != "tools/e2e" and not pat.startswith("tools/e2e/")
    ] + ["tools/e2e/**"]
    miss3 = unmatched_paths(required, plant3)
    if miss3 or not check_transitive_bound():
        print(f"deploy filter self-test: plant 3 yielded {miss3!r}", file=sys.stderr)
        return False
    print("deploy filter self-test: plant 3 (tools/e2e/** boundary) accepted")
    return check_unlisted_recipe_plant(patterns)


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
