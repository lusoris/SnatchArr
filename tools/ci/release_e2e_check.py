# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Gate release pull requests on Playwright feature e2e coverage for feat/fix commits.

Every non-merge `feat` or `fix` commit between the previous `v*` tag and HEAD must
either add or modify a `web/e2e/features/*.test.ts` file in its own diff, or be
named by a `covers: ... #N` line in a `web/e2e/features/*.test.ts` file at HEAD
in which at least one line starts with a `test(` call (see has_test_call). A `fix(deps)` commit or a fix touching only
tools/release/, tools/ci/, docs/ or an allowed lockfile counts as covered by the
suite only when the Playwright JSON report of the full web e2e suite shows every
configured project passed on the release head commit.
Exceptions in tools/ci/release_e2e_exceptions.json match the full commit id and
the PR number of the commit subject; `"pr": null` declares a subject without one.
They count through their expiry date; stale exceptions fail the gate.
A no-PR commit may be covered by a `covers:` line containing its full 40-hex commit id,
in either letter case, as a standalone hexadecimal token.
"""

import argparse
import datetime
import json
import os
import re
import subprocess
import sys
import tempfile
import time
from collections.abc import Callable
from pathlib import Path

GIT_TIMEOUT_SECONDS = 60
COUNTED_RE = re.compile(r"^(feat|fix)(\([^)]*\))?!?: ")
PR_NUMBER_RE = re.compile(r"\(#([0-9]+)\)")
ESCAPE_RE = re.compile(r"\\.", re.DOTALL)
COMMENT_LINES_RE = re.compile(r"(?<!\\\n)^(?:[ \t]*//[^\n'\"`]*\\\n)+", re.MULTILINE)
TEST_CALL_RE = re.compile(r"^[ \t]*test\(", re.MULTILINE)
FEATURE_TEST_RE = re.compile(r"^web/e2e/features/[^/]+\.test\.ts$")
DEPS_RE = re.compile(r"^fix\(deps\)!?: ")
NO_SUITE_REPORT = "no full e2e suite report"
MAX_REPORT_SUITES = 100_000
PASSED_TEST_STATUSES = ("expected", "flaky")
NON_SERVED_PREFIXES = ("tools/release/", "tools/ci/", "docs/")
LOCKFILE_BASENAMES = (
    "pnpm-lock.yaml", "package-lock.json", "yarn.lock", "go.sum", "Cargo.lock"
)
DEFAULT_EXCEPTIONS = Path("tools/ci/release_e2e_exceptions.json")
MAX_EXCEPTION_BYTES = 1_048_576
MAX_EXCEPTIONS = 1_000
EXCEPTION_KEYS = frozenset(("commit", "pr", "reason", "category", "expires"))


class CheckError(Exception):
    """Git failure or invalid input passed to the release e2e check."""


class SelfTestError(Exception):
    """A planted self-test case did not behave as required."""


def unique_json_object(pairs: list[tuple[str, object]]) -> dict:
    """Refuse duplicate object keys at every level of the exception file."""
    if len(pairs) > len(EXCEPTION_KEYS):
        raise CheckError("exception object has too many keys")
    result: dict = {}
    for key, value in pairs:
        if key in result:
            raise CheckError(f"duplicate exception key: {key}")
        result[key] = value
    return result


def exception_date(value: str) -> datetime.date:
    """Require a calendar date written exactly as YYYY-MM-DD."""
    if not re.fullmatch(r"[0-9]{4}-[0-9]{2}-[0-9]{2}", value):
        raise CheckError("exception expires must be YYYY-MM-DD")
    try:
        return datetime.date.fromisoformat(value)
    except ValueError as error:
        raise CheckError(f"invalid exception expiry: {value}") from error


def validate_exception_identity(entry: dict) -> None:
    """Require a full hexadecimal commit and a PR number: positive integer or null."""
    if not re.fullmatch(r"[0-9a-fA-F]{40}", entry["commit"]):
        raise CheckError("exception commit must be a full 40-hex SHA")
    number = entry["pr"]
    if number is None:
        return
    if isinstance(number, bool) or not isinstance(number, int) or number <= 0:
        raise CheckError("exception pr must be a positive integer or null")


def validate_exception(entry: object) -> dict:
    """Validate the complete declared exception schema without ignoring fields."""
    if not isinstance(entry, dict) or set(entry) != EXCEPTION_KEYS:
        raise CheckError("exception requires exactly commit, pr, reason, category, expires")
    for key in ("commit", "reason", "category", "expires"):
        if not isinstance(entry[key], str) or not entry[key].strip():
            raise CheckError(f"exception {key} must be a nonempty string")
    validate_exception_identity(entry)
    if entry["category"] not in ("A", "B", "C", "D"):
        raise CheckError("exception category must be A, B, C or D")
    exception_date(entry["expires"])
    return {**entry, "commit": entry["commit"].lower()}


def load_exceptions(path: Path) -> dict[str, dict]:
    """Read one bounded, duplicate-key-refusing exception declaration file."""
    try:
        with path.open("rb") as source:
            text = source.read(MAX_EXCEPTION_BYTES + 1)
        if len(text) > MAX_EXCEPTION_BYTES:
            raise CheckError("exception file is too large")
        document = json.loads(text, object_pairs_hook=unique_json_object)
    except (OSError, ValueError, RecursionError) as error:
        raise CheckError(f"cannot read exception file {path}: {error}") from error
    if not isinstance(document, dict) or set(document) != {"exceptions"}:
        raise CheckError("exception file requires exactly the exceptions key")
    entries = document["exceptions"]
    if not isinstance(entries, list) or len(entries) > MAX_EXCEPTIONS:
        raise CheckError(f"exceptions must be an array of at most {MAX_EXCEPTIONS} entries")
    result: dict[str, dict] = {}
    for raw in entries:
        entry = validate_exception(raw)
        if entry["commit"] in result:
            raise CheckError(f"duplicate exception commit: {entry['commit']}")
        result[entry["commit"]] = entry
    return result


def exception_verdict(
    sha: str, subject: str, exceptions: dict[str, dict], today: datetime.date,
) -> tuple[bool, str] | None:
    """Apply an exact matching exception through its expiry date, inclusive."""
    prs = PR_NUMBER_RE.findall(subject)
    entry = exceptions.get(sha)
    if entry is None or entry["pr"] != (int(prs[-1]) if prs else None):
        return None
    expires = exception_date(entry["expires"])
    if today <= expires:
        pr_label = f"#{entry['pr']} " if prs else ""
        return True, (
            f"covered-by-exception {sha[:12]} {pr_label}"
            f"{entry['category']} expires {entry['expires']}"
        )
    return False, f"UNCOVERED {sha[:12]} {subject} (exception expired {entry['expires']})"


def stale_exceptions(repository: Path, revision_range: str, exceptions: dict) -> list[str]:
    """Reject exceptions outside the real base..head range, including uncounted commits."""
    commits = set(run_git(repository, "rev-list", revision_range).splitlines())
    return [f"stale exception {sha[:12]}" for sha in exceptions if sha not in commits]


def run_git(repository: Path, *arguments: str) -> str:
    """Run git in repository with a timeout and return stdout."""
    if not repository.is_dir():
        raise CheckError(f"repository directory does not exist: {repository}")
    try:
        result = subprocess.run(
            ["git", *arguments],
            cwd=repository,
            capture_output=True,
            text=True,
            timeout=GIT_TIMEOUT_SECONDS,
            check=False,
        )
    except (OSError, subprocess.TimeoutExpired) as error:
        raise CheckError(f"git {' '.join(arguments)} did not complete: {error}") from error
    if result.returncode != 0:
        detail = result.stderr.strip() or f"exit {result.returncode}"
        raise CheckError(f"git {' '.join(arguments)} failed: {detail}")
    return result.stdout


def resolve_ref(repository: Path, ref: str) -> str:
    """Validate a git ref and verify that it resolves to a commit."""
    if not ref or ref.startswith("-"):
        raise CheckError(f"invalid git ref: {ref!r}")
    run_git(repository, "rev-parse", "--verify", "--quiet", f"{ref}^{{commit}}")
    return ref


def default_base_tag(repository: Path) -> str:
    """Return the latest v* tag reachable from HEAD."""
    tag = run_git(
        repository, "describe", "--tags", "--abbrev=0", "--match", "v*", "HEAD"
    ).strip()
    if not tag:
        raise CheckError("git describe returned an empty tag")
    return tag


def has_test_call(content: str) -> bool:
    """Report whether a line starts with a `test(` call outside comments and templates.

    Formatted test files start each call on its own line, so this reads no other form and
    never has to tell a regex from a division. It refuses in doubt: `/*` counts as an open
    comment and a backtick as a template delimiter even inside a string, a regex or a line
    comment. An open `/*` refuses the calls after it. An odd number of backticks in the file
    leaves every template border unknown, so none counts. A backslash at the end of a line
    continues a string, except on a line that starts with `//` and holds no quote or backtick:
    such a line cannot open a string. On every other line a comment and a string look alike, so
    the next line does not count.
    Known limits: an even number of backticks before template text that looks like a call
    (two stray ones, or a nested template), and a method named `test`.
    """
    kept_lines = COMMENT_LINES_RE.sub(lambda lines: lines[0].replace("\\\n", " \n"), content)
    text = ESCAPE_RE.sub("  ", kept_lines)
    if text.count("`") % 2:
        return False
    seen, backticks, opened, closed = 0, 0, -1, -1
    for call in TEST_CALL_RE.finditer(text):
        start = call.start()
        backticks += text.count("`", seen, start)
        opened = max(opened, text.rfind("/*", seen, start))
        closed = max(closed, text.rfind("*/", seen, start))
        seen = start
        if backticks % 2 == 0 and (opened < 0 or closed >= opened + 2):
            return True
    return False


def load_head_feature_tests(repository: Path, head: str) -> list[tuple[str, list[str]]]:
    """Return (path, covers_Fragments) for head feature tests with a test( line."""
    listing = run_git(repository, "ls-tree", "--name-only", head, "--", "web/e2e/features/")
    paths = sorted(
        line.strip()
        for line in listing.splitlines()
        if FEATURE_TEST_RE.fullmatch(line.strip())
    )
    loaded: list[tuple[str, list[str]]] = []
    for path in paths:
        content = run_git(repository, "show", f"{head}:{path}")
        if not has_test_call(content):
            continue
        covers = [
            line.split("covers:", 1)[1]
            for line in content.splitlines()
            if "covers:" in line
        ]
        loaded.append((path, covers))
    return loaded


def own_diff_feature_test(repository: Path, commit: str) -> str | None:
    """Return the first web/e2e/features/*.test.ts added or modified in commit."""
    changed = run_git(
        repository,
        "diff-tree",
        "--root",
        "--no-commit-id",
        "--name-only",
        "-r",
        "--diff-filter=AMR",
        commit,
    )
    for raw in changed.splitlines():
        path = raw.strip()
        if FEATURE_TEST_RE.fullmatch(path):
            return path
    return None


def find_covering_file(
    pr_number: str, feature_tests: list[tuple[str, list[str]]]
) -> str | None:
    """Return the first feature test file whose covers: line names #pr_number."""
    token_re = re.compile(rf"#{re.escape(pr_number)}\b")
    for path, covers_lines in feature_tests:
        if any(token_re.search(line) for line in covers_lines):
            return path
    return None


def find_covering_commit_file(
    sha: str, feature_tests: list[tuple[str, list[str]]]
) -> str | None:
    """Return the first feature test file naming the full SHA as a hex token."""
    marker_re = re.compile(rf"(?<![0-9a-f]){re.escape(sha)}(?![0-9a-f])", re.IGNORECASE)
    for path, covers_lines in feature_tests:
        if any(marker_re.search(line) for line in covers_lines):
            return path
    return None


def non_served_diff(repository: Path, commit: str) -> bool:
    """Require a nonempty diff entirely within the non-served allow-list."""
    changed = run_git(
        repository,
        "diff-tree",
        "--root",
        "--no-commit-id",
        "--name-only",
        "-r",
        "--no-renames",
        "-z",
        commit,
    )
    # Disable rename detection so both the deleted source and added destination count.
    paths = changed.split("\0")[:-1]
    return bool(paths) and all(
        path.startswith(NON_SERVED_PREFIXES)
        or path.rsplit("/", 1)[-1] in LOCKFILE_BASENAMES
        for path in paths
    )


def suite_coverage_label(repository: Path, sha: str, subject: str) -> str | None:
    """Return the suite coverage label for eligible fixes, else None."""
    if DEPS_RE.match(subject):
        return ""
    if subject.startswith("fix") and non_served_diff(repository, sha):
        return "non-served paths only, "
    return None


def report_tests(report: dict) -> list[dict]:
    """Return every test entry of a Playwright JSON report, walking suites without recursion."""
    pending = list(report.get("suites") or [])
    tests: list[dict] = []
    for _ in range(MAX_REPORT_SUITES):
        if not pending:
            return tests
        suite = pending.pop()
        for spec in suite.get("specs") or []:
            tests.extend(spec.get("tests") or [])
        pending.extend(suite.get("suites") or [])
    raise CheckError("e2e suite report nests more suites than the check reads")


def suite_verdict(report_path: Path | None, head_commit: str | None) -> str | None:
    """Return None when the full e2e suite passed on head_commit, else why it does not count."""
    if report_path is None or not head_commit:
        return NO_SUITE_REPORT
    try:
        report = json.loads(report_path.read_text(encoding="utf-8"))
    except (OSError, ValueError) as error:
        return f"e2e suite report unreadable: {error}"
    if not isinstance(report, dict):
        return "e2e suite report is not a JSON object"
    config = report.get("config") or {}
    commit = (config.get("metadata") or {}).get("commit") or ""
    if commit != head_commit:
        return f"e2e suite ran on {commit[:12] or 'no commit'}, not on {head_commit[:12]}"
    if report.get("errors") or (report.get("stats") or {}).get("unexpected", 1) != 0:
        return "e2e suite has failed tests or errors"
    passed = {
        test.get("projectName")
        for test in report_tests(report)
        if test.get("status") in PASSED_TEST_STATUSES
    }
    projects = [project.get("name") for project in config.get("projects") or []]
    skipped = [name for name in projects if name not in passed]
    if not projects or skipped:
        return f"e2e suite skipped project(s): {', '.join(skipped) or 'none configured'}"
    return None


def classify_commit(
    repository: Path,
    sha: str,
    subject: str,
    feature_tests: list[tuple[str, list[str]]],
    suite_reason: str | None,
    exceptions: dict[str, dict],
    today: datetime.date,
) -> tuple[bool, str]:
    """Return (covered, output line) for one counted feat/fix commit."""
    sha12 = sha[:12]
    prs = PR_NUMBER_RE.findall(subject)
    pr_label = f"#{prs[-1]}" if prs else "#-"
    exception_result = exception_verdict(sha, subject, exceptions, today)
    if exception_result is not None:
        return exception_result
    diff_test = own_diff_feature_test(repository, sha)
    if diff_test is not None:
        return True, f"covered {sha12} {pr_label} {diff_test}"
    marker_test = (
        find_covering_file(prs[-1], feature_tests)
        if prs else find_covering_commit_file(sha, feature_tests)
    )
    if marker_test is not None:
        return True, f"covered {sha12} {pr_label} {marker_test}"
    suite_label = suite_coverage_label(repository, sha, subject)
    if suite_label is not None:
        if suite_reason is None:
            return True, (
                f"covered-by-suite {sha12} {pr_label} {suite_label}full e2e suite passed on head"
            )
        return False, f"UNCOVERED {sha12} {subject} ({suite_reason})"
    if not prs:
        return False, f"UNCOVERED {sha12} {subject} (no PR number)"
    return False, f"UNCOVERED {sha12} {subject}"


def check_range(
    repository: Path,
    base: str | None = None,
    head: str = "HEAD",
    suite_reason: str | None = NO_SUITE_REPORT,
    *,
    exceptions_path: Path = DEFAULT_EXCEPTIONS,
    today: datetime.date,
) -> tuple[int, list[str]]:
    """Check commits in base..head and return (uncovered_count, output_lines)."""
    exceptions = load_exceptions(repository / exceptions_path)
    resolved_head = resolve_ref(repository, head)
    resolved_base = resolve_ref(
        repository, base if base is not None else default_base_tag(repository)
    )
    log_out = run_git(
        repository,
        "log",
        "--no-merges",
        "--format=%H%x1f%s",
        f"{resolved_base}..{resolved_head}",
    )
    feature_tests = load_head_feature_tests(repository, resolved_head)
    lines = stale_exceptions(repository, f"{resolved_base}..{resolved_head}", exceptions)
    stale_count = len(lines)
    covered = 0
    uncovered = 0
    for entry in log_out.splitlines():
        if not entry:
            continue
        if "\x1f" not in entry:
            raise CheckError(f"unexpected git log line: {entry!r}")
        sha, subject = entry.split("\x1f", 1)
        if not COUNTED_RE.match(subject):
            continue
        is_covered, line = classify_commit(
            repository, sha, subject, feature_tests, suite_reason, exceptions, today
        )
        lines.append(line)
        if is_covered:
            covered += 1
        else:
            uncovered += 1
    total = covered + uncovered
    lines.append(
        f"release e2e check: {total} feat/fix commit(s) in {resolved_base}..{resolved_head}, "
        f"{covered} covered, {uncovered} uncovered"
    )
    return uncovered + stale_count, lines


def git_fixture(repository: Path, *arguments: str) -> None:
    """Run git in a temporary self-test fixture repository."""
    identity = [
        "-c",
        "user.name=fixture",
        "-c",
        "user.email=fixture@invalid",
        "-c",
        "commit.gpgsign=false",
        "-c",
        "tag.gpgsign=false",
    ]
    run_git(repository, *identity, *arguments)


def create_fixture_repo(root: Path, name: str) -> Path:
    """Create a temporary git repo initialized with tag v0.0.1."""
    repo = root / name
    repo.mkdir()
    git_fixture(repo, "init", "--quiet", "--initial-branch", "main")
    (repo / "README.md").write_text("fixture\n", encoding="utf-8")
    git_fixture(repo, "add", "README.md")
    git_fixture(repo, "commit", "--quiet", "--message", "chore: initial")
    git_fixture(repo, "tag", "v0.0.1")
    write_exception_file(repo, [])
    return repo


def write_commit(repo: Path, rel_path: str, content: str, message: str) -> None:
    """Write rel_path and commit it in a fixture repository."""
    write_files_commit(repo, (rel_path,), content, message)


def write_files_commit(
    repo: Path, paths: tuple[str, ...], content: str, message: str
) -> None:
    """Write all paths with content in one fixture commit."""
    for rel_path in paths:
        target = repo / rel_path
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(content, encoding="utf-8")
    git_fixture(repo, "add", "--", *paths)
    git_fixture(repo, "commit", "--quiet", "--message", message)


def write_suite_report(repo: Path, suite: str) -> str | None:
    """Write a planted Playwright JSON report for repo and return the suite verdict."""
    head = run_git(repo, "rev-parse", "HEAD").strip()
    commit = "0" * 40 if suite == "older" else head
    tests = [{"projectName": "public", "status": "expected"}]
    if suite != "skipped":
        tests.append({"projectName": "features", "status": "expected"})
    report = {
        "config": {
            "metadata": {"commit": commit},
            "projects": [{"name": "public"}, {"name": "features"}],
        },
        "suites": [{"specs": [], "suites": [{"specs": [{"tests": tests}]}]}],
        "errors": [],
        "stats": {"expected": len(tests), "unexpected": 0, "flaky": 0, "skipped": 0},
    }
    path = repo.parent / f"{repo.name}-report.json"
    path.write_text(json.dumps(report), encoding="utf-8")
    return suite_verdict(path, head)


def expect_case(repo: Path, want_exit: int, needle: str, suite: str | None) -> None:
    """Run check_range on repo and verify exit code and output substring."""
    suite_reason = write_suite_report(repo, suite) if suite else NO_SUITE_REPORT
    uncovered, lines = check_range(
        repo, suite_reason=suite_reason, today=datetime.date(2026, 11, 3)
    )
    got_exit = 1 if uncovered else 0
    output = "\n".join(lines)
    if got_exit != want_exit:
        raise SelfTestError(f"expected exit {want_exit}, got {got_exit}:\n{output}")
    if needle not in output:
        raise SelfTestError(f"expected {needle!r} in output:\n{output}")


def check_case(
    root: Path,
    name: str,
    commits: list[tuple[str | tuple[str, ...], str, str]],
    want_exit: int,
    needle: str,
    suite: str | None = None,
) -> None:
    """Create a fixture repo, apply commits, and assert check_range verdict."""
    repo = create_fixture_repo(root, name)
    for rel_path, content, message in commits:
        if isinstance(rel_path, tuple):
            write_files_commit(repo, rel_path, content, message)
        else:
            write_commit(repo, rel_path, content, message)
    expect_case(repo, want_exit, needle, suite)


def commit_id_marker_case(
    root: Path, name: str, subject: str, marker_form: str, want_exit: int
) -> None:
    """Check full-SHA marker boundaries and PR-only matching."""
    repo = create_fixture_repo(root, name)
    write_commit(repo, "api/a.go", "package a\n", subject)
    sha = run_git(repo, "rev-parse", "HEAD").strip()
    marker = {
        "full": sha,
        "prefix": sha[:12],
        "upper": sha.upper(),
        "embedded": f"0{sha}0",
        "hex_before": f"A{sha.upper()}",
        "hex_after": f"{sha.upper()}A",
    }[marker_form]
    path = "web/e2e/features/commit-marker.test.ts"
    write_commit(
        repo, path, f"// covers: {marker}\ntest('marker', async () => {{}});\n",
        "test(web): add commit marker",
    )
    needle = f"covered {sha[:12]} #- {path}" if want_exit == 0 else "UNCOVERED "
    expect_case(repo, want_exit, needle, None)


FEAT_COMMIT = ("api/a.go", "package a\n", "feat(api): add endpoint (#1)")
DEPS_COMMIT = ("go.sum", "example v2\n", "fix(deps): update module example to v2 (#7)")
NON_SERVED_COMMIT = (
    ("tools/release/x.py", "docs/a.md"),
    "fixture\n",
    "fix(release): repair gate (#8)",
)
SELF_TEST_CASES = (
    ("feat without test", "feat_untested", [FEAT_COMMIT], 1, "UNCOVERED "),
    (
        "feat with covers marker file",
        "feat_covered",
        [
            FEAT_COMMIT,
            (
                "web/e2e/features/1-endpoint.test.ts",
                "// covers: #1\ntest('endpoint', async () => {});\n",
                "test(web): cover endpoint (#2)",
            ),
        ],
        0,
        "covered ",
    ),
    (
        "fix touching features test in own diff",
        "fix_own_diff",
        [
            (
                "web/e2e/features/3-repair.test.ts",
                "test('repair', async () => {});\n",
                "fix(web): repair flow (#3)",
            )
        ],
        0,
        "covered ",
    ),
    (
        "covers #12 must NOT cover #1",
        "token_boundary",
        [
            FEAT_COMMIT,
            (
                "web/e2e/features/12-other.test.ts",
                "// covers: #12\ntest('other', async () => {});\n",
                "test(web): cover 12 (#13)",
            ),
        ],
        1,
        "UNCOVERED ",
    ),
    (
        "chore/docs ignored",
        "chore_docs",
        [
            ("README.md", "docs\n", "docs: clarify readme (#4)"),
            ("Makefile", "all:\n", "chore(ci): tidy (#5)"),
        ],
        0,
        "0 feat/fix commit(s)",
    ),
    (
        "marker file without test(",
        "marker_no_test",
        [
            FEAT_COMMIT,
            (
                "web/e2e/features/1-empty.test.ts",
                "// covers: #1\n",
                "test(web): add empty marker (#2)",
            ),
        ],
        1,
        "UNCOVERED ",
    ),
    (
        "fix(deps) with full suite green",
        "deps_suite_green",
        [DEPS_COMMIT],
        0,
        "covered-by-suite ",
        "green",
    ),
    (
        "fix(deps) with one suite project skipped",
        "deps_suite_skipped",
        [DEPS_COMMIT],
        1,
        "skipped project(s): features",
        "skipped",
    ),
    (
        "fix(deps) with suite on an older commit",
        "deps_suite_older",
        [DEPS_COMMIT],
        1,
        "e2e suite ran on 000000000000",
        "older",
    ),
    ("fix(deps) without suite report", "deps_no_report", [DEPS_COMMIT], 1, NO_SUITE_REPORT),
    ("feat not covered by green suite", "feat_suite_green", [FEAT_COMMIT], 1, "UNCOVERED ", "green"),
    (
        "fix with only non-served paths and full suite green",
        "non_served_suite_green",
        [NON_SERVED_COMMIT],
        0,
        "covered-by-suite ",
        "green",
    ),
    (
        "fix with subdirectory lockfile and full suite green",
        "lockfile_suite_green",
        [("web/pnpm-lock.yaml", "lockfile\n", "fix(web): update lockfile (#9)")],
        0,
        "covered-by-suite ",
        "green",
    ),
    (
        "fix with only non-served paths without suite report",
        "non_served_no_report",
        [NON_SERVED_COMMIT],
        1,
        NO_SUITE_REPORT,
    ),
    (
        "PLANTED fix with mixed non-served and served paths",
        "mixed_served_suite_green",
        [(("tools/release/x.py", "web/src/a.ts"), "fixture\n", "fix: repair flow (#10)")],
        1,
        "UNCOVERED ",
        "green",
    ),
    (
        "feat with only non-served paths stays uncovered",
        "non_served_feat_suite_green",
        [("tools/ci/x.sh", "fixture\n", "feat(ci): add check (#11)")],
        1,
        "UNCOVERED ",
        "green",
    ),
    (
        "fix with every allowed lockfile basename",
        "all_lockfiles_suite_green",
        [(
            ("pnpm-lock.yaml", "api/package-lock.json", "worker/yarn.lock", "go.sum", "worker/Cargo.lock"),
            "fixture\n",
            "fix: refresh lockfiles (#12)",
        )],
        0,
        "non-served paths only, full e2e suite passed on head",
        "green",
    ),
    (
        "fix with only non-served paths and stale suite report",
        "non_served_suite_older",
        [NON_SERVED_COMMIT],
        1,
        "e2e suite ran on 000000000000",
        "older",
    ),
    (
        "fix with only non-served paths and skipped suite project",
        "non_served_suite_skipped",
        [NON_SERVED_COMMIT],
        1,
        "skipped project(s): features",
        "skipped",
    ),
    *(
        (f"fix outside allow-list: {path}", f"outside_{index}",
         [(path, "changed\n", "fix: repair (#13)")], 1, "UNCOVERED ", "green")
        for index, path in enumerate((
            "web/src/a.ts", "api/a.go", "worker/a.rs", "cmd/a.go", "Dockerfile",
            "deploy/a.yaml", "tools/other/a.py", "tools/release-extra/a.py",
            "tools/ci-extra/a.sh", "docs-extra/a.md", "README.md", "web/other.lock",
        ))
    ),
)


# A scan that reads the text again for each line needs seconds here, one pass about 0.03 s.
CALL_SCAN_LINES = 60_000
CALL_SCAN_LIMIT_SECONDS = 1.0
CALL_SCAN_CASES = (
    ("only a line-commented call", "// test('x', run);\n", 1),
    ("only a block-commented call", "/*\n test('x', run);\n*/\n", 1),
    ("block comment opened as /*/", "/*/\ntest('x', run);\n/* end */\n", 1),
    ("call in the second block comment", "/* a */\n/*\ntest('x', run);\n*/\n", 1),
    ("block comment opened after code", "run(); /*\ntest('x', run);\n*/\n", 1),
    ("call text only in strings", "const a = 'test(', b = \"test(\", c = `\ntest(`;\n", 1),
    ("call text only in a continued string", "const a = 'x\\\ntest(';\n", 1),
    ("call text in a template after a backtick regex", "const tick = /`/; const a = `\ntest(`;\n", 1),
    ("call text in a template after an escaped backtick", "const a = `\\`\ntest(`;\n", 1),
    ("call text only in a regex", "const pattern = /test\\(/;\n", 1),
    ("another function with the same ending", "latest('x', run);\n", 1),
    ("only a modified call", "test.skip('x', run);\n", 1),
    ("call that does not start its line", "const x = 1; test('x', run);\n", 1),
    ("call at the start of the file's code", "test('x', run);\n", 0),
    ("indented call in a describe block", "test.describe('d', () => {\n\ttest('x', run);\n});\n", 0),
    ("call after a closed comment and template", "/* a */\nconst a = `b`;\ntest('x', run);\n", 0),
    ("call between two comments", "/* a */\ntest('x', run);\n/* b */\n", 0),
    ("call after a commented call", "/*\ntest('a', run);\n*/\ntest('x', run);\n", 0),
    ("call after a URL string", "const u = 'http://127.0.0.1';\ntest('x', run);\n", 0),
    ("call after a quote regex", "const quotes = /['\"]/;\ntest('x', run);\n", 0),
    ("call after an escaped backtick regex", "const tick = /\\`/;\ntest('x', run);\n", 0),
    ("call after a division split over lines", "const r = total\n / 2;\ntest('x', run);\nconst o = 4 / 2;\n", 0),
    ("call after a division with a comment", "const r = total /* a\n */ / 2;\ntest('x', run);\nconst o = 4 / 2;\n", 0),
    ("call after a comment line ending in a backslash", "// folder C:\\tmp\\\ntest('x', run);\n", 0),
    ("call after two comment lines ending in a backslash", "// a\\\n// b\\\ntest('x', run);\n", 0),
    ("call after an indented comment line ending in a backslash", "\t // a\\\n\ttest('x', run);\n", 0),
    ("call after an empty comment", "/**/\ntest('x', run);\n", 0),
    ("call text in a string opened after a closed comment", "/*\n// */ const a = 'x\\\ntest(';\n", 1),
    ("call text in a double-quoted string after a closed comment", "/*\n// */ const a = \"x\\\ntest(\";\n", 1),
    ("call text in a string opened after a closed template", "const a = `\n//b` + \"x\\\ntest(\";\n", 1),
    ("call text in a string opened after a line separator", "// n\u2028const a = 'x\\\ntest(';\n", 1),
    ("call text in a template opened after a closed comment",
     "// `\n/*\n// */ const a = `x\\\ntest(`;\n// `\n", 1),
    ("second call text in one comment", "/*\ntest(\ntest(\n*/\n", 1),
    ("call after a comment and call text in a template",
     "/* a */\nconst a = `\ntest(\n`;\ntest('x', run);\n", 0),
    ("call text in a string continued after a URL", "const a = 'http://a\\\ntest(';\n", 1),
    ("call text in a string with a continued comment look-alike", "const a = 'x\\\n// b\\\ntest(';\n", 1),
    ("call text in a template after a comment look-alike", "const a = `\n// b\\\ntest(`;\n", 1),
    ("call after a property named return", "const r = counts.return / 2;\ntest('x', run);\nconst o = 4 / 2;\n", 0),
)
SELF_TEST_CASES += tuple(
    (label, f"call_scan_{index}", [
        FEAT_COMMIT,
        ("web/e2e/features/1-scan.test.ts", f"// covers: #1\n{body}", "test(web): scan (#2)"),
    ], want_exit, "covered " if want_exit == 0 else "UNCOVERED ")
    for index, (label, body, want_exit) in enumerate(CALL_SCAN_CASES)
)


def check_call_scan_time() -> None:
    """Verify that the scan of a long text stays linear in the number of call-like lines."""
    content = "`\n" + "test('x', run);\n" * CALL_SCAN_LINES + "`\n"
    begin = time.process_time()
    found = has_test_call(content)
    spent = time.process_time() - begin
    if found or spent > CALL_SCAN_LIMIT_SECONDS:
        raise SelfTestError(f"call scan of {CALL_SCAN_LINES} lines: found={found}, {spent:.2f} s CPU")


COMMIT_ID_MARKER_CASES = (
    ("full commit id marker", "feat(api): add endpoint", "full", 0),
    ("12-hex prefix marker", "feat(api): add endpoint", "prefix", 1),
    ("uppercase commit id marker", "feat(api): add endpoint", "upper", 0),
    ("embedded commit id marker", "feat(api): add endpoint", "embedded", 1),
    ("commit id marker after a hex digit", "feat(api): add endpoint", "hex_before", 1),
    ("commit id marker before a hex digit", "feat(api): add endpoint", "hex_after", 1),
    ("PR commit id marker", "feat(api): add endpoint (#15)", "full", 1),
    ("uppercase PR commit id marker", "feat(api): add endpoint (#15)", "upper", 1),
)


PATH_CHANGE_CASES = (
    ("delete_non_served", "docs/a.md", None, 0),
    ("delete_served", "web/src/a.ts", None, 1),
    ("rename_served_to_docs", "web/src/a.ts", "docs/a.md", 1),
    ("rename_docs_to_served", "docs/a.md", "web/src/a.ts", 1),
    ("rename_non_served", "docs/a.md", "tools/ci/a.sh", 0),
    ("empty_diff", None, None, 1),
)


def check_path_change_case(
    root: Path, name: str, source: str | None, destination: str | None, want_exit: int
) -> None:
    """Verify deletions, both rename sides, and empty diffs with rename detection enabled."""
    repo = create_fixture_repo(root, name)
    git_fixture(repo, "config", "diff.renames", "true")
    if source is not None:
        write_commit(repo, source, "fixture\n", "chore: seed file")
        if destination is not None:
            (repo / destination).parent.mkdir(parents=True, exist_ok=True)
            git_fixture(repo, "mv", "--", source, destination)
        else:
            git_fixture(repo, "rm", "--", source)
    git_fixture(repo, "commit", "--quiet", "--allow-empty", "--message", "fix: repair (#14)")
    needle = "covered-by-suite " if want_exit == 0 else "UNCOVERED "
    expect_case(repo, want_exit, needle, "green")


def write_exception_file(repo: Path, entries: list[dict]) -> Path:
    """Write the fixture's own declared exception file."""
    path = repo / DEFAULT_EXCEPTIONS
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps({"exceptions": entries}), encoding="utf-8")
    return path


def exception_case(
    root: Path, name: str, changes: dict, want_exit: int, needles: tuple[str, ...],
    stale: bool = False, subject: str = "fix(web): repair (#950) (#951)",
    sha_form: Callable[[str], str] = str,
) -> None:
    """Check exact identity, expiry, and stale entries in a real git range."""
    repo = create_fixture_repo(root, name)
    write_commit(repo, "web/src/a.ts", "fixture\n", subject)
    sha = run_git(repo, "rev-parse", "HEAD").strip()
    entry = {
        "commit": sha_form(sha), "pr": 951, "reason": "fixture", "category": "B",
        "expires": "2026-11-03", **changes,
    }
    entries = [entry]
    if stale:
        entries.append({**entry, "commit": "f" * 40})
    path = write_exception_file(repo, entries)
    failures, lines = check_range(
        repo, exceptions_path=path, today=datetime.date(2026, 11, 3)
    )
    output = "\n".join(lines)
    if bool(failures) != bool(want_exit) or any(needle not in output for needle in needles):
        raise SelfTestError(f"{name}: expected exit {want_exit}, {needles}:\n{output}")
    if "(#" not in subject and "#" in output:
        raise SelfTestError(f"{name}: verdict names a PR for a commit without one:\n{output}")
    print(f"exception self-test: {name}: exit {int(bool(failures))}, {needles}")


NO_PR_SUBJECT = "fix(web): repair without PR"


EXCEPTION_CASES = (
    ("exception valid through expiry day", {}, 0, ("covered-by-exception ", "#951 B expires 2026-11-03")),
    ("PLANTED exception expired", {"expires": "2026-11-02"}, 1, ("UNCOVERED ", "exception expired 2026-11-02")),
    ("PLANTED exception wrong sha", {"commit": "f" * 40}, 1, ("UNCOVERED ", "stale exception ffffffffffff")),
    ("PLANTED exception wrong pr", {"pr": 950}, 1, ("UNCOVERED ",)),
    ("PLANTED null pr for a subject with a PR number", {"pr": None}, 1, ("UNCOVERED ",)),
    ("PLANTED stale alongside covered", {}, 1, ("covered-by-exception ", "stale exception ffffffffffff"), True),
    ("upper-case sha matches and is not stale", {}, 0, ("covered-by-exception ",), False,
     "fix(web): repair (#951)", str.upper),
    ("null pr for a no-PR commit", {"pr": None}, 0, ("covered-by-exception ", " B expires 2026-11-03"),
     False, NO_PR_SUBJECT),
    ("PLANTED number for a no-PR commit", {}, 1, ("UNCOVERED ", "(no PR number)"), False, NO_PR_SUBJECT),
    ("PLANTED no-PR exception expired", {"pr": None, "expires": "2026-11-02"}, 1,
     ("exception expired 2026-11-02",), False, NO_PR_SUBJECT),
)


def invalid_exception_cases(root: Path) -> int:
    """Require CheckError and CLI exit 2 for malformed exception declarations."""
    repo = create_fixture_repo(root, "invalid_exceptions")
    entry = {
        "commit": "a" * 40, "pr": 951, "reason": "fixture", "category": "B",
        "expires": "2026-11-03",
    }
    raw = json.dumps(entry)
    invalid = [
        '{"exceptions": [], "exceptions": []}',
        '{"exceptions": [' + raw.replace('"pr": 951', '"pr": 951, "pr": 951') + ']}',
        '{}', '{"exceptions": [], "extra": 1}', '{"exceptions": {}}',
        '{"exceptions": [null]}',
    ]
    twice = [entry, {**entry, "commit": "A" * 40}]
    invalid.append(json.dumps({"exceptions": twice}))
    invalid.extend(json.dumps({"exceptions": [value]}) for value in (
        {**entry, "extra": True}, {key: value for key, value in entry.items() if key != "reason"},
        {key: value for key, value in entry.items() if key != "pr"},
        {**entry, "commit": "a" * 12}, {**entry, "commit": "g" * 40},
        {**entry, "expires": "2026-02-30"}, {**entry, "expires": "20261103"},
        {**entry, "category": "E"}, {**entry, "pr": True}, {**entry, "reason": ""},
    ))
    path = repo / "declared-exceptions.json"
    for index, text in enumerate(invalid):
        path.write_text(text, encoding="utf-8")
        try:
            load_exceptions(path)
        except CheckError:
            pass
        else:
            raise SelfTestError(f"malformed exception case {index} accepted")
        result = subprocess.run(
            [sys.executable, "-I", str(Path(__file__).resolve()), "--repo", str(repo),
             "--exceptions", path.name],
            capture_output=True, text=True, timeout=GIT_TIMEOUT_SECONDS, check=False,
        )
        if result.returncode != 2:
            raise SelfTestError(f"malformed exception case {index}: CLI did not exit 2")
    print(f"exception self-test: {len(invalid)} malformed declarations rejected")
    return len(invalid)


def self_test() -> None:
    """Verify the release e2e check against planted positive and negative cases."""
    with tempfile.TemporaryDirectory() as scratch:
        root = Path(scratch)
        for case in EXCEPTION_CASES:
            exception_case(root, *case)
        exception_count = len(EXCEPTION_CASES) + invalid_exception_cases(root)
        for name, subject, marker_form, want_exit in COMMIT_ID_MARKER_CASES:
            try:
                commit_id_marker_case(root, name.replace(" ", "_"), subject, marker_form, want_exit)
            except (CheckError, SelfTestError) as error:
                raise SelfTestError(f"self-test '{name}': {error}") from error
        for label, name, commits, want_exit, needle, *suite in SELF_TEST_CASES:
            try:
                check_case(root, name, commits, want_exit, needle, *suite)
            except (CheckError, SelfTestError) as error:
                raise SelfTestError(f"self-test '{label}': {error}") from error
        for name, source, destination, want_exit in PATH_CHANGE_CASES:
            try:
                check_path_change_case(root, name, source, destination, want_exit)
            except (CheckError, SelfTestError) as error:
                raise SelfTestError(f"self-test '{name}': {error}") from error
    check_call_scan_time()
    count = (
        1
        + len(SELF_TEST_CASES)
        + len(COMMIT_ID_MARKER_CASES)
        + len(PATH_CHANGE_CASES)
        + exception_count
    )
    print(f"release e2e self-test: {count} cases behaved as required")


def main(arguments: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", type=Path, default=Path("."))
    parser.add_argument("--base", default=None)
    parser.add_argument("--head", default="HEAD")
    parser.add_argument("--self-test", action="store_true")
    parser.add_argument("--exceptions", type=Path, default=DEFAULT_EXCEPTIONS)
    report = os.environ.get("RELEASE_E2E_SUITE_REPORT")
    parser.add_argument("--suite-report", type=Path, default=Path(report) if report else None)
    parser.add_argument("--suite-commit", default=os.environ.get("RELEASE_E2E_SUITE_COMMIT"))
    options = parser.parse_args(arguments)
    try:
        if options.self_test:
            self_test()
            return 0
        suite_reason = suite_verdict(options.suite_report, options.suite_commit)
        uncovered, lines = check_range(
            options.repo.resolve(), options.base, options.head, suite_reason,
            exceptions_path=options.exceptions, today=datetime.datetime.now(datetime.UTC).date(),
        )
    except SelfTestError as error:
        print(f"release e2e self-test failed: {error}", file=sys.stderr)
        return 1
    except (CheckError, OSError, subprocess.SubprocessError) as error:
        print(f"release e2e check failed: {error}", file=sys.stderr)
        return 2
    for line in lines:
        print(line)
    return 1 if uncovered else 0


if __name__ == "__main__":
    sys.exit(main())
