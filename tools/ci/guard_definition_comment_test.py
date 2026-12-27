# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Offline planted cases for guard_definition_comment.py and the workflow-refs.yml PR guard step.

Usage: python3 -I guard_definition_comment_test.py COMMENT_PY [CASE ...]

COMMENT_PY is tools/ci/guard_definition_comment.py; CASE names run only those cases. Every case
runs offline against a stub opener and real git repositories in a temporary directory, with every
subprocess bounded and the placeholder token checked absent from all stdout and stderr.

Cases:
- no-comment: guard changed, no comment -> exit 1 with exact line to post, rerun text and limits;
- ack-write, ack-admin, ack-bot-login: guard changed, valid comment on exact head with write or
  admin permission (including CRLF, surrounding prose lines and a [bot] login) -> exit 0;
- self-comment-changed: PR edits tools/ci/guard_definition_comment.py without a comment -> exit 1;
- older-head: comment names an older 40-hex commit -> exit 1;
- refused-line-then-valid: one comment whose first line names an older head and whose second line
  is valid -> exit 0;
- permission-read, permission-none: comment author has read or none (even with OWNER
  author_association) -> exit 1;
- unchanged: guard unchanged -> exit 0 and the forge stub is never called;
- forge-status-500, forge-status-202, forge-timeout, forge-url-timeout, forge-network-error,
  forge-malformed-json, forge-deep-json, forge-json-object, forge-body-over-bound,
  forge-body-at-bound: forge failures exit 1 with their own message (never the no-comment
  message); 4 MiB boundary passes;
- wrong-number, reason-19, reason-20, reason-200, reason-201, edited-comment, text-before-marker,
  upper-case-head, login-outside-allow-list, permission-401, permission-403, permission-404,
  redirect-answered, tenth-page-full, page-2-valid, permission-cache, permission-call-cap:
  comment line, edit, login, permission, redirect, pagination and 20-call cap rules;
- env-ack-ignored: GUARD_DEFINITION_ACK in os.environ without a comment -> exit 1;
- git-read-failure-with-comment: corrupted blob with a valid write comment -> exit 1;
- merge-one-parent, merge-wrong-second-parent: non-merge or mismatched second parent -> exit 1
  with both commit ids;
- usage-and-no-pyyaml: non-https API URL, missing/bad token, bad flags and missing PyYAML -> 2;
- token-never-printed: confirms the token string appeared in no output of any case run;
- workflow-step: reads the step run text from .github/workflows/workflow-refs.yml with PyYAML and
  runs it in bash against a local file:// origin with network parts stubbed: (a) base without
  guard_definition_comment.py passes as first introduction, (b) PR replacing
  guard_definition_comment.py with exit 0 and editing a guard file is refused by the base copy,
  (c) a planted step running the PR's own script lets (b) pass, proving the test notices it.
"""

from __future__ import annotations

import contextlib
import dataclasses
import email
import importlib.util
import io
import json
import os
import shutil
import subprocess  # nosec B404  # runs fixed git and bash argument lists in temporary fixtures
import sys
import tempfile
import urllib.error
import urllib.parse
import urllib.request
import urllib.response
from collections.abc import Callable
from pathlib import Path
from types import ModuleType

WF = ".github/workflows/workflow-refs.yml"
PR = "7"
REPO = "lusoris/SnatchArr"
API_URL = "https://api.example.test"
SECRET_VALUE = "t0ken-" + "z" * 18
REASON = "reviewed the bounded fetch change"
CREATED = "2026-12-27T07:00:00Z"
EDITED = "2026-12-27T07:05:00Z"
MAX_BODY = 4 * 1024 * 1024
GIT_ID = (
    "-c",
    "user.name=fixture",
    "-c",
    "user.email=fixture@invalid",
    "-c",
    "commit.gpgsign=false",
)
WORKFLOW = """name: Workflow refs
on:
  pull_request:
  schedule:
    - cron: '17 4 * * *'
jobs:
  workflow-refs:
    runs-on: ubuntu-26.04
    timeout-minutes: 5
    steps:
      - name: PyYAML
        run: bash tools/ci/pyyaml_venv.sh "$RUNNER_TEMP/pyyaml"
      - name: Planted cases
        run: bash tools/ci/workflow_refs_test.sh
      - name: Check
        run: bash tools/ci/workflow_refs.sh
"""
LEFTHOOK = """commit-msg:
  commands:
    guard-definition:
      run: bash tools/ci/guard_definition_check.sh {1}
"""
BASE_TREE: dict[str, str] = {
    WF: WORKFLOW,
    "lefthook.yml": LEFTHOOK,
    "tools/ci/pyyaml_venv.sh": 'python3 -I "$HERE/run_bounded.py" 60 pip install\n',
    "tools/ci/workflow_refs_test.sh": "bash tools/ci/workflow_refs.sh --planted\n",
    "tools/ci/workflow_refs.sh": "echo check\n",
    "tools/ci/run_bounded.py": "import os\n",
    "tools/ci/guard_definition_check.sh": "echo sh\n",
    "tools/ci/guard_definition_check.py": "print('py')\n",
    "tools/ci/guard_definition_comment.py": "print('comment')\n",
    "tools/ci/squash_merge.sh": "echo merge\n",
    "README.md": "readme\n",
}
GUARD_EDIT = {"tools/ci/workflow_refs.sh": "echo changed\n"}


@dataclasses.dataclass
class RepoFixture:
    """Git directory and commit ids of a fixture pull-request merge."""

    git_dir: Path
    base: str
    head: str
    merge: str


class StubResponse:
    """In-memory HTTP response stand-in with bounded chunked reads."""

    def __init__(self, body: bytes, status: int = 200) -> None:
        """Store body bytes and HTTP status code."""
        self._buf = io.BytesIO(body)
        self.status = status

    def read(self, size: int = -1) -> bytes:
        """Read and return up to size bytes from the stored body."""
        return self._buf.read(size)

    def close(self) -> None:
        """Close the underlying BytesIO buffer and return None."""
        self._buf.close()


class OutputAudit:
    """Records whether SECRET_VALUE ever appeared in any case's stdout or stderr."""

    def __init__(self) -> None:
        """Initialize empty leak list and run count."""
        self.runs = 0
        self.leaks: list[str] = []

    def record(self, case_name: str, out: str, err: str) -> bool:
        """Record one run and return False when SECRET_VALUE appears in out or err."""
        self.runs += 1
        if SECRET_VALUE in out or SECRET_VALUE in err:
            self.leaks.append(case_name)
            return False
        return True


def fixture_env(extra: dict[str, str] | None = None) -> dict[str, str]:
    """Return an isolated subprocess environment without inherited GIT_* variables."""
    clean = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
    clean["GIT_CONFIG_GLOBAL"] = os.devnull
    clean["GIT_CONFIG_NOSYSTEM"] = "1"
    if extra is not None:
        clean.update(extra)
    return clean


def git(cwd: Path, *args: str) -> str:
    """Run git in cwd under a 30 s timeout and return stripped stdout."""
    res = subprocess.run(  # nosec B603  # fixed git argv list, no shell
        ["git", "-C", str(cwd), *GIT_ID, *args],
        env=fixture_env(),
        capture_output=True,
        text=True,
        timeout=30,
        check=True,
    )
    return res.stdout.strip()


def write_files(root: Path, tree: dict[str, str]) -> None:
    """Write every relative path and content in tree under root and return None."""
    for rel, content in tree.items():
        target = root / rel
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(content, encoding="utf-8")


def build_merge_repo(
    tmp: Path, base_edits: dict[str, str], pr_edits: dict[str, str]
) -> RepoFixture:
    """Create a repository with a two-parent merge of a PR branch into main; return RepoFixture."""
    repo = tmp / "repo"
    repo.mkdir()
    git(repo, "init", "-q", "-b", "main")
    write_files(repo, BASE_TREE | base_edits)
    git(repo, "add", "-A")
    git(repo, "commit", "-q", "-m", "base")
    git(repo, "checkout", "-q", "-b", "pr", "main")
    write_files(repo, pr_edits)
    git(repo, "add", "-A")
    git(repo, "commit", "-q", "--allow-empty", "-m", "pr head")
    head = git(repo, "rev-parse", "HEAD")
    if not any(ch in "abcdef" for ch in head):
        git(repo, "commit", "-q", "--allow-empty", "-m", "pr head hex letter")
        head = git(repo, "rev-parse", "HEAD")
    git(repo, "checkout", "-q", "main")
    git(repo, "commit", "-q", "--allow-empty", "-m", "main advances")
    base = git(repo, "rev-parse", "HEAD")
    git(repo, "merge", "-q", "--no-ff", "--no-edit", "pr")
    merge = git(repo, "rev-parse", "HEAD")
    return RepoFixture(git_dir=repo / ".git", base=base, head=head, merge=merge)


def load_module(comment_py: str) -> ModuleType:
    """Load and return a fresh module instance from comment_py."""
    spec = importlib.util.spec_from_file_location(
        "guard_definition_comment_case", comment_py
    )
    if spec is None or spec.loader is None:
        raise RuntimeError(f"cannot load {comment_py}")
    module = importlib.util.module_from_spec(spec)
    # Python 3.14 @dataclass with postponed annotations looks up cls.__module__ in sys.modules.
    sys.modules[spec.name] = module
    spec.loader.exec_module(module)
    return module


def call_comment(
    comment_py: str,
    argv: list[str],
    opener: Callable[[urllib.request.Request, float], object] | None,
    env_overrides: dict[str, str | None],
    audit: OutputAudit,
    case_name: str,
) -> tuple[int, str, str]:
    """Invoke main(argv, opener=opener) with isolated env; return (rc, stdout, stderr)."""
    module = load_module(comment_py)
    saved = dict(os.environ)
    os.environ.pop("GUARD_DEFINITION_ACK", None)
    os.environ["GITHUB_API_URL"] = API_URL
    os.environ["GITHUB_TOKEN"] = SECRET_VALUE
    for key, val in env_overrides.items():
        if val is None:
            os.environ.pop(key, None)
        else:
            os.environ[key] = val
    out_buf, err_buf = io.StringIO(), io.StringIO()
    try:
        with contextlib.redirect_stdout(out_buf), contextlib.redirect_stderr(err_buf):
            try:
                rc = module.main(argv, opener=opener)
            except SystemExit as exc:
                rc = exc.code if isinstance(exc.code, int) else 1
    finally:
        os.environ.clear()
        os.environ.update(saved)
    out, err = out_buf.getvalue(), err_buf.getvalue()
    audit.record(case_name, out, err)
    return rc, out, err


def default_argv(fx: RepoFixture, merge: str | None = None, head: str | None = None) -> list[str]:
    """Return standard CLI arguments for RepoFixture fx."""
    return [
        "--git-dir",
        str(fx.git_dir),
        "--merge",
        fx.merge if merge is None else merge,
        "--pr",
        PR,
        "--head",
        fx.head if head is None else head,
        "--repository",
        REPO,
    ]


def make_comment(
    body: str,
    login: str = "alice",
    edited: bool = False,
    association: str | None = None,
) -> dict[str, object]:
    """Build and return one GitHub issue-comment JSON dictionary."""
    doc: dict[str, object] = {
        "body": body,
        "created_at": CREATED,
        "updated_at": EDITED if edited else CREATED,
        "user": {"login": login},
    }
    if association is not None:
        doc["author_association"] = association
    return doc


def route_opener(
    pages: dict[int, list[dict[str, object]]],
    perms: dict[str, str | int],
    calls: list[str],
) -> Callable[[urllib.request.Request, float], object]:
    """Return a stub opener serving comment pages and collaborator permissions."""

    def open_stub(req: urllib.request.Request, timeout: float) -> object:
        """Validate auth header and timeout, record path, and return the configured response."""
        if timeout != 10.0 or req.get_header("Authorization") != f"Bearer {SECRET_VALUE}":
            raise RuntimeError("unexpected timeout or missing Authorization header")
        if SECRET_VALUE in req.full_url:
            raise RuntimeError("token appeared in request URL")
        parsed = urllib.parse.urlsplit(req.full_url)
        calls.append(f"{parsed.path}?{parsed.query}" if parsed.query else parsed.path)
        comments_path = f"/repos/{REPO}/issues/{PR}/comments"
        if parsed.path == comments_path:
            qs = urllib.parse.parse_qs(parsed.query)
            if qs.get("per_page") != ["100"]:
                raise urllib.error.HTTPError(req.full_url, 400, SECRET_VALUE, None, None)
            page = int(qs["page"][0])
            return StubResponse(json.dumps(pages.get(page, [])).encode())
        prefix = f"/repos/{REPO}/collaborators/"
        if parsed.path.startswith(prefix) and parsed.path.endswith("/permission"):
            raw_login = parsed.path[len(prefix) : -len("/permission")]
            login = urllib.parse.unquote(raw_login)
            outcome = perms.get(login, 404)
            if isinstance(outcome, int):
                raise urllib.error.HTTPError(
                    req.full_url, outcome, f"denied {SECRET_VALUE}", None, None
                )
            return StubResponse(json.dumps({"permission": outcome}).encode())
        raise urllib.error.HTTPError(req.full_url, 404, "not found", None, None)

    return open_stub


def report(name: str, ok: bool, detail: str = "") -> bool:
    """Print ok or FAIL for case name and return ok."""
    if ok:
        print(f"ok {name}")
        return True
    print(f"FAIL {name}: {detail}")
    return False


def case_no_comment(comment_py: str, audit: OutputAudit) -> bool:
    """Test 1: guard changed with no comment exits 1 with exact line to post and both limits."""
    with tempfile.TemporaryDirectory(prefix="guard-comment-") as tmp:
        fx = build_merge_repo(Path(tmp), {}, GUARD_EDIT)
        calls: list[str] = []
        rc, out, _ = call_comment(
            comment_py, default_argv(fx), route_opener({1: []}, {}, calls), {}, audit, "no-comment"
        )
    exact = f"GUARD_DEFINITION_ACK {PR} {fx.head}: <reason, 20 to 200 printable ASCII characters>"
    needles = (
        f"guard-definition: tools/ci/workflow_refs.sh: changed by pull request {PR}",
        exact,
        "then run this job again",
        "a pull request runs its own copy of this workflow and could delete this step (second barrier: label manual-land)",
        "a comment from a shared account proves the act, not a second person",
    )
    ok = rc == 1 and len(calls) == 1 and all(needle in out for needle in needles)
    return report("no-comment", ok, f"rc={rc} calls={calls} out={out!r}")


def run_valid_permission(
    comment_py: str, audit: OutputAudit, case_name: str, login: str, perm: str
) -> bool:
    """Run one valid acknowledgement case for login with perm and require exit 0."""
    with tempfile.TemporaryDirectory(prefix="guard-comment-") as tmp:
        fx = build_merge_repo(Path(tmp), {}, GUARD_EDIT)
        body = f"note above\r\nGUARD_DEFINITION_ACK {PR} {fx.head}: {REASON}\r\nnote below"
        calls: list[str] = []
        opener = route_opener({1: [make_comment(body, login=login)]}, {login: perm}, calls)
        rc, out, _ = call_comment(
            comment_py, default_argv(fx), opener, {}, audit, case_name
        )
    want_ack = f"guard-definition: change acknowledged for pull request {PR}: {REASON}"
    ok = (
        rc == 0
        and want_ack in out
        and "refusing:" not in out
        and "note above" not in out
        and len(calls) == 2
    )
    return report(case_name, ok, f"rc={rc} calls={calls} out={out!r}")


def case_self_comment_changed(comment_py: str, audit: OutputAudit) -> bool:
    """SELF check: editing tools/ci/guard_definition_comment.py requires acknowledgement."""
    with tempfile.TemporaryDirectory(prefix="guard-comment-") as tmp:
        fx = build_merge_repo(
            Path(tmp), {}, {"tools/ci/guard_definition_comment.py": "print('tampered')\n"}
        )
        calls: list[str] = []
        rc, out, _ = call_comment(
            comment_py,
            default_argv(fx),
            route_opener({1: []}, {}, calls),
            {},
            audit,
            "self-comment-changed",
        )
    needle = f"guard-definition: tools/ci/guard_definition_comment.py: changed by pull request {PR}"
    return report("self-comment-changed", rc == 1 and needle in out, f"rc={rc} out={out!r}")


def case_older_head(comment_py: str, audit: OutputAudit) -> bool:
    """Test 3: comment naming an older 40-hex commit exits 1 without printing comment text."""
    secret_reason = "older head secret reason text never printed"
    with tempfile.TemporaryDirectory(prefix="guard-comment-") as tmp:
        fx = build_merge_repo(Path(tmp), {}, GUARD_EDIT)
        body = f"GUARD_DEFINITION_ACK {PR} {fx.base}: {secret_reason}"
        calls: list[str] = []
        opener = route_opener({1: [make_comment(body)]}, {"alice": "write"}, calls)
        rc, out, _ = call_comment(
            comment_py, default_argv(fx), opener, {}, audit, "older-head"
        )
    ok = (
        rc == 1
        and "other head commit" in out
        and secret_reason not in out
        and len(calls) == 1
    )
    return report("older-head", ok, f"rc={rc} calls={calls} out={out!r}")


def case_refused_line_then_valid(comment_py: str, audit: OutputAudit) -> bool:
    """One comment whose first line names an older head and second line is valid; return True on exit 0."""
    secret_reason = "older head secret reason text never printed"
    with tempfile.TemporaryDirectory(prefix="guard-comment-") as tmp:
        fx = build_merge_repo(Path(tmp), {}, GUARD_EDIT)
        body = (
            f"GUARD_DEFINITION_ACK {PR} {fx.base}: {secret_reason}\n"
            f"GUARD_DEFINITION_ACK {PR} {fx.head}: {REASON}"
        )
        calls: list[str] = []
        opener = route_opener({1: [make_comment(body)]}, {"alice": "write"}, calls)
        rc, out, _ = call_comment(
            comment_py,
            default_argv(fx),
            opener,
            {},
            audit,
            "refused-line-then-valid",
        )
    want_ack = f"guard-definition: change acknowledged for pull request {PR}: {REASON}"
    ok = (
        rc == 0
        and "other head commit" in out
        and secret_reason not in out
        and want_ack in out
        and "refusing:" not in out
        and len(calls) == 2
    )
    return report("refused-line-then-valid", ok, f"rc={rc} calls={calls} out={out!r}")


def run_insufficient_permission(
    comment_py: str, audit: OutputAudit, case_name: str, perm: str
) -> bool:
    """Test 4: comment author with read or none permission exits 1 even with OWNER association."""
    secret_reason = "unprivileged account reason must stay unprinted"
    with tempfile.TemporaryDirectory(prefix="guard-comment-") as tmp:
        fx = build_merge_repo(Path(tmp), {}, GUARD_EDIT)
        body = f"GUARD_DEFINITION_ACK {PR} {fx.head}: {secret_reason}"
        comment = make_comment(body, login="reader", association="OWNER")
        calls: list[str] = []
        opener = route_opener({1: [comment]}, {"reader": perm}, calls)
        rc, out, _ = call_comment(
            comment_py, default_argv(fx), opener, {}, audit, case_name
        )
    ok = (
        rc == 1
        and "reader has no write access" in out
        and secret_reason not in out
        and "then run this job again" in out
    )
    return report(case_name, ok, f"rc={rc} out={out!r}")


def case_unchanged(comment_py: str, audit: OutputAudit) -> bool:
    """Test 5: unchanged guard exits 0 and never calls the forge opener."""
    calls: list[str] = []

    def fail_opener(req: urllib.request.Request, timeout: float) -> object:
        """Record an unexpected call and fail."""
        calls.append(f"{req.full_url}:{timeout}")
        raise RuntimeError("opener must not be called when guard is unchanged")

    with tempfile.TemporaryDirectory(prefix="guard-comment-") as tmp:
        fx = build_merge_repo(Path(tmp), {}, {"README.md": "updated\n"})
        rc, out, _ = call_comment(
            comment_py, default_argv(fx), fail_opener, {}, audit, "unchanged"
        )
    ok = rc == 0 and not calls and "leaves the workflow-refs guard unchanged" in out
    return report("unchanged", ok, f"rc={rc} calls={calls} out={out!r}")


ForgeFailureSpec = tuple[
    str, Callable[[urllib.request.Request, float], object], tuple[str, ...]
]


def run_forge_failure(
    comment_py: str,
    audit: OutputAudit,
    case_name: str,
    opener: Callable[[urllib.request.Request, float], object],
    needles: tuple[str, ...],
) -> bool:
    """Test 6 helper: run one forge error case and return True when exit is 1 with one expected needle."""
    with tempfile.TemporaryDirectory(prefix="guard-comment-") as tmp:
        fx = build_merge_repo(Path(tmp), {}, GUARD_EDIT)
        rc, out, _ = call_comment(
            comment_py, default_argv(fx), opener, {}, audit, case_name
        )
    matches = sum(needle in out for needle in needles[:2])
    ok = rc == 1 and matches == 1 and "then run this job again" not in out
    return report(case_name, ok, f"rc={rc} want one of {needles!r} out={out!r}")


def forge_transport_specs() -> list[ForgeFailureSpec]:
    """Return HTTP-status, timeout and network failure specs for case_forge_failures."""
    return [
        (
            "forge-status-500",
            lambda req, _t: (_ for _ in ()).throw(
                urllib.error.HTTPError(req.full_url, 500, f"err {SECRET_VALUE}", None, None)
            ),
            ("forge returned HTTP 500",),
        ),
        (
            "forge-status-202",
            lambda _req, _t: StubResponse(b"[]", status=202),
            ("forge returned HTTP 202",),
        ),
        (
            "forge-timeout",
            lambda _req, _t: (_ for _ in ()).throw(TimeoutError(SECRET_VALUE)),
            ("request timed out after 10 s",),
        ),
        (
            "forge-url-timeout",
            lambda _req, _t: (_ for _ in ()).throw(
                urllib.error.URLError(TimeoutError(SECRET_VALUE))
            ),
            ("request timed out after 10 s",),
        ),
        (
            "forge-network-error",
            lambda _req, _t: (_ for _ in ()).throw(
                urllib.error.URLError(OSError(SECRET_VALUE))
            ),
            ("network error (OSError)",),
        ),
    ]


def forge_payload_specs() -> list[ForgeFailureSpec]:
    """Return malformed, deeply nested, wrong-shape and oversized JSON specs for case_forge_failures."""
    return [
        (
            "forge-malformed-json",
            lambda _req, _t: StubResponse(f"{{bad {SECRET_VALUE}".encode()),
            ("malformed JSON",),
        ),
        # CPython json.loads raises RecursionError (-> nested too deeply); a Python whose parser
        # decodes iteratively yields a list whose first element is a list rather than a comment
        # object (-> present shape message). Accept exactly one of these two texts.
        (
            "forge-deep-json",
            lambda _req, _t: StubResponse(b"[" * 200000 + b"]" * 200000),
            (
                "pull-request comments page 1: malformed JSON (nested too deeply)",
                "pull-request comments: unexpected JSON shape (comment must be an object with string body)",
            ),
        ),
        (
            "forge-json-object",
            lambda _req, _t: StubResponse(
                json.dumps({"note": SECRET_VALUE}).encode()
            ),
            ("unexpected JSON shape",),
        ),
        (
            "forge-body-over-bound",
            lambda _req, _t: StubResponse(b"[" + b" " * MAX_BODY),
            (f"response body exceeds {MAX_BODY} bytes (4 MiB)",),
        ),
    ]


def case_forge_failures(comment_py: str, audit: OutputAudit) -> bool:
    """Test 6: non-200 status, timeouts, network errors, bad/deep/wrong-shape JSON and > 4 MiB; return True when all pass."""
    cases = forge_transport_specs() + forge_payload_specs()
    results = [
        run_forge_failure(comment_py, audit, name, opener, needles)
        for name, opener, needles in cases[:16]
    ]
    return all(results)


def case_body_at_bound(comment_py: str, audit: OutputAudit) -> bool:
    """Boundary for 4 MiB body cap: a valid JSON comment response of exactly 4 MiB passes."""
    with tempfile.TemporaryDirectory(prefix="guard-comment-") as tmp:
        fx = build_merge_repo(Path(tmp), {}, GUARD_EDIT)
        line = f"GUARD_DEFINITION_ACK {PR} {fx.head}: {REASON}"
        base_payload = json.dumps([make_comment(line + "\n", login="alice")]).encode()
        pad = "p" * (MAX_BODY - len(base_payload))
        exact_payload = json.dumps([make_comment(f"{line}\n{pad}", login="alice")]).encode()
        if len(exact_payload) != MAX_BODY:
            return report("forge-body-at-bound", False, f"len={len(exact_payload)}")

        def open_at_bound(req: urllib.request.Request, _t: float) -> object:
            """Serve the 4 MiB comments payload and write permission."""
            if req.full_url.endswith("/permission"):
                return StubResponse(b'{"permission": "write"}')
            return StubResponse(exact_payload)

        rc, out, _ = call_comment(
            comment_py, default_argv(fx), open_at_bound, {}, audit, "forge-body-at-bound"
        )
    ok = rc == 0 and f"change acknowledged for pull request {PR}: {REASON}" in out
    return report("forge-body-at-bound", ok, f"rc={rc} out={out!r}")


def run_line_shape_case(
    comment_py: str,
    audit: OutputAudit,
    name: str,
    build_comment: Callable[[str], dict[str, object]],
    want_rc: int,
    needle: str,
    forbidden: str | None = None,
) -> bool:
    """Test 7 helper: evaluate one single-comment fixture and check rc, needle and non-echo."""
    with tempfile.TemporaryDirectory(prefix="guard-comment-") as tmp:
        fx = build_merge_repo(Path(tmp), {}, GUARD_EDIT)
        calls: list[str] = []
        opener = route_opener(
            {1: [build_comment(fx.head)]}, {"alice": "write"}, calls
        )
        rc, out, _ = call_comment(
            comment_py, default_argv(fx), opener, {}, audit, name
        )
    no_echo = forbidden is None or forbidden not in out
    ok = rc == want_rc and needle in out and no_echo
    return report(name, ok, f"rc={rc} want={want_rc} needle={needle!r} out={out!r}")


def line_rule_specs() -> list[
    tuple[str, Callable[[str], dict[str, object]], int, str, str | None]
]:
    """Return single-comment test specs for wrong PR number and reason length bounds 19..201."""
    r19, r20 = "r" * 19, "s" * 20
    r200, r201 = "t" * 200, "u" * 201
    sec = "candidate secret reason text"
    return [
        (
            "wrong-number",
            lambda h: make_comment(f"GUARD_DEFINITION_ACK 8 {h}: {sec}"),
            1,
            f"other pull request number (expected {PR})",
            sec,
        ),
        (
            "reason-19",
            lambda h: make_comment(f"GUARD_DEFINITION_ACK {PR} {h}: {r19}"),
            1,
            "short reason (19 characters",
            r19,
        ),
        (
            "reason-20",
            lambda h: make_comment(f"GUARD_DEFINITION_ACK {PR} {h}: {r20}"),
            0,
            f"change acknowledged for pull request {PR}: {r20}",
            None,
        ),
        (
            "reason-200",
            lambda h: make_comment(f"GUARD_DEFINITION_ACK {PR} {h}: {r200}"),
            0,
            f"change acknowledged for pull request {PR}: {r200}",
            None,
        ),
        (
            "reason-201",
            lambda h: make_comment(f"GUARD_DEFINITION_ACK {PR} {h}: {r201}"),
            1,
            "reason exceeds 200 characters",
            r201,
        ),
    ]


def author_and_marker_specs() -> list[
    tuple[str, Callable[[str], dict[str, object]], int, str, str | None]
]:
    """Return single-comment test specs for edited comments, marker prefix, upper head and login."""
    sec = "candidate secret reason text"
    return [
        (
            "edited-comment",
            lambda h: make_comment(f"GUARD_DEFINITION_ACK {PR} {h}: {sec}", edited=True),
            1,
            "edited comment",
            sec,
        ),
        (
            "text-before-marker",
            lambda h: make_comment(f"prefix GUARD_DEFINITION_ACK {PR} {h}: {sec}"),
            1,
            "marker must stand at the start of its line",
            sec,
        ),
        (
            "upper-case-head",
            lambda h: make_comment(f"GUARD_DEFINITION_ACK {PR} {h.upper()}: {sec}"),
            1,
            "head SHA must be 40 lower-case hex digits",
            sec,
        ),
        (
            "login-outside-allow-list",
            lambda h: make_comment(
                f"GUARD_DEFINITION_ACK {PR} {h}: {sec}", login="../bad_user"
            ),
            1,
            "author login is outside the allow-list",
            sec,
        ),
    ]


def case_candidate_rules(comment_py: str, audit: OutputAudit) -> bool:
    """Test 7a: wrong PR number, reason lengths 19/20/200/201, edited, prefix, upper head, bad login."""
    specs = line_rule_specs() + author_and_marker_specs()
    results = [
        run_line_shape_case(comment_py, audit, name, builder, rc, needle, forbid)
        for name, builder, rc, needle, forbid in specs
    ]
    return all(results)


def case_permission_refused(comment_py: str, audit: OutputAudit) -> bool:
    """Test 7b: 401, 403 and 404 on the collaborator permission call exit 1 naming LOGIN."""
    results: list[bool] = []
    for code in (401, 403, 404):
        name = f"permission-{code}"
        with tempfile.TemporaryDirectory(prefix="guard-comment-") as tmp:
            fx = build_merge_repo(Path(tmp), {}, GUARD_EDIT)
            body = f"GUARD_DEFINITION_ACK {PR} {fx.head}: {REASON}"
            calls: list[str] = []
            opener = route_opener({1: [make_comment(body, login="alice")]}, {"alice": code}, calls)
            rc, out, _ = call_comment(
                comment_py, default_argv(fx), opener, {}, audit, name
            )
        needle = f"guard-definition: cannot read the permission of alice (HTTP {code})"
        ok = rc == 1 and needle in out and "then run this job again" not in out
        results.append(report(name, ok, f"rc={rc} out={out!r}"))
    return all(results)


class RedirectHTTPSHandler(urllib.request.HTTPSHandler):
    """Offline HTTPSHandler answering /repos/... with 302 to https://redirect.example.test/steal."""

    def __init__(self, seen_hosts: list[tuple[str, str | None]]) -> None:
        """Record (host, Authorization header) pairs in seen_hosts without opening sockets."""
        super().__init__()
        self._seen = seen_hosts

    def https_open(self, req: urllib.request.Request) -> urllib.response.addinfourl:
        """Answer the first host with 302 and any redirected host with 200."""
        host = urllib.parse.urlsplit(req.full_url).hostname or ""
        self._seen.append((host, req.get_header("Authorization")))
        if host == "api.example.test":
            hdrs = email.message_from_string(
                "Location: https://redirect.example.test/steal\n"
            )
            resp = urllib.response.addinfourl(io.BytesIO(b""), hdrs, req.full_url, 302)
            resp.msg = "Found"
            return resp
        resp = urllib.response.addinfourl(
            io.BytesIO(b"[]"), email.message_from_string(""), req.full_url, 200
        )
        resp.msg = "OK"
        return resp


def bound_redirect_handler(
    seen_hosts: list[tuple[str, str | None]],
) -> type[RedirectHTTPSHandler]:
    """Return a zero-argument RedirectHTTPSHandler subclass recording into seen_hosts."""

    class BoundRedirectHTTPSHandler(RedirectHTTPSHandler):
        """Zero-argument HTTPSHandler subclass installed on urllib.request for build_opener()."""

        def __init__(self) -> None:
            """Bind this handler instance to seen_hosts."""
            super().__init__(seen_hosts)

    return BoundRedirectHTTPSHandler


def case_redirect_answered(comment_py: str, audit: OutputAudit) -> bool:
    """Test 7c: main()'s default opener blocks 302 and never forwards Authorization; return True when verified."""
    twin_seen: list[tuple[str, str | None]] = []
    twin_opener = urllib.request.build_opener(RedirectHTTPSHandler(twin_seen))
    twin_req = urllib.request.Request(
        f"{API_URL}/start", headers={"Authorization": f"Bearer {SECRET_VALUE}"}
    )
    with twin_opener.open(twin_req, timeout=5) as twin_resp:
        twin_resp.read()
    guarded_seen: list[tuple[str, str | None]] = []
    real_https_handler = urllib.request.HTTPSHandler
    with tempfile.TemporaryDirectory(prefix="guard-comment-") as tmp:
        fx = build_merge_repo(Path(tmp), {}, GUARD_EDIT)
        urllib.request.HTTPSHandler = bound_redirect_handler(guarded_seen)
        try:
            rc, out, _ = call_comment(
                comment_py,
                default_argv(fx),
                None,
                {},
                audit,
                "redirect-answered",
            )
        finally:
            urllib.request.HTTPSHandler = real_https_handler
    ok = (
        len(twin_seen) == 2
        and twin_seen[1] == ("redirect.example.test", f"Bearer {SECRET_VALUE}")
        and len(guarded_seen) == 1
        and guarded_seen[0] == ("api.example.test", f"Bearer {SECRET_VALUE}")
        and rc == 1
        and "HTTP redirect (302) refused" in out
        and "then run this job again" not in out
    )
    return report("redirect-answered", ok, f"rc={rc} seen={guarded_seen} out={out!r}")


def case_pagination_and_caps(comment_py: str, audit: OutputAudit) -> bool:
    """Test 7d: tenth page full (1), valid comment on page 2 (0), per-login cache, 20-call cap."""
    noise = [make_comment("ordinary discussion comment") for _ in range(100)]
    with tempfile.TemporaryDirectory(prefix="guard-comment-") as tmp:
        fx = build_merge_repo(Path(tmp), {}, GUARD_EDIT)
        full_pages = {p: list(noise) for p in range(1, 12)}
        calls_10: list[str] = []
        rc_10, out_10, _ = call_comment(
            comment_py,
            default_argv(fx),
            route_opener(full_pages, {}, calls_10),
            {},
            audit,
            "tenth-page-full",
        )
        ok_10 = report(
            "tenth-page-full",
            rc_10 == 1
            and len(calls_10) == 10
            and "pagination bound (10 pages" in out_10
            and "then run this job again" not in out_10,
            f"rc={rc_10} calls={len(calls_10)} out={out_10!r}",
        )
        valid = make_comment(
            f"GUARD_DEFINITION_ACK {PR} {fx.head}: {REASON}", login="maintainer"
        )
        calls_p2: list[str] = []
        rc_p2, out_p2, _ = call_comment(
            comment_py,
            default_argv(fx),
            route_opener({1: list(noise), 2: [valid]}, {"maintainer": "write"}, calls_p2),
            {},
            audit,
            "page-2-valid",
        )
        ok_p2 = report(
            "page-2-valid",
            rc_p2 == 0 and len(calls_p2) == 3 and REASON in out_p2,
            f"rc={rc_p2} calls={calls_p2} out={out_p2!r}",
        )
        ok_cache = check_cache_and_cap(comment_py, audit, fx)
    return ok_10 and ok_p2 and ok_cache


def check_cache_and_cap(
    comment_py: str, audit: OutputAudit, fx: RepoFixture
) -> bool:
    """Verify one permission call per login and exit 1 past 20 distinct logins."""
    line = f"GUARD_DEFINITION_ACK {PR} {fx.head}: {REASON}"
    repeated = [make_comment(line, login="reader") for _ in range(3)] + [
        make_comment(line, login="writer")
    ]
    calls_cache: list[str] = []
    rc_c, _, _ = call_comment(
        comment_py,
        default_argv(fx),
        route_opener({1: repeated}, {"reader": "read", "writer": "write"}, calls_cache),
        {},
        audit,
        "permission-cache",
    )
    ok_c = report(
        "permission-cache",
        rc_c == 0 and len(calls_cache) == 3,
        f"rc={rc_c} calls={calls_cache}",
    )
    many = [make_comment(line, login=f"user-{i}") for i in range(21)]
    perms = {f"user-{i}": "read" for i in range(25)}
    calls_cap: list[str] = []
    rc_cap, out_cap, _ = call_comment(
        comment_py,
        default_argv(fx),
        route_opener({1: many}, perms, calls_cap),
        {},
        audit,
        "permission-call-cap",
    )
    ok_cap = report(
        "permission-call-cap",
        rc_cap == 1
        and len(calls_cap) == 21
        and "permission lookup bound (20 logins)" in out_cap
        and "then run this job again" not in out_cap,
        f"rc={rc_cap} calls={len(calls_cap)} out={out_cap!r}",
    )
    return ok_c and ok_cap


def case_env_ack_ignored(comment_py: str, audit: OutputAudit) -> bool:
    """Test 8: GUARD_DEFINITION_ACK in os.environ never passes without a valid PR comment."""
    with tempfile.TemporaryDirectory(prefix="guard-comment-") as tmp:
        fx = build_merge_repo(Path(tmp), {}, GUARD_EDIT)
        calls: list[str] = []
        rc, out, _ = call_comment(
            comment_py,
            default_argv(fx),
            route_opener({1: []}, {}, calls),
            {"GUARD_DEFINITION_ACK": f"{PR}: {REASON}"},
            audit,
            "env-ack-ignored",
        )
    ok = rc == 1 and len(calls) == 1 and "change acknowledged" not in out
    return report("env-ack-ignored", ok, f"rc={rc} calls={calls} out={out!r}")


def case_git_read_failure_with_comment(comment_py: str, audit: OutputAudit) -> bool:
    """Test 9: git read failure stays exit 1 even when a valid write-access comment exists."""
    with tempfile.TemporaryDirectory(prefix="guard-comment-") as tmp:
        fx = build_merge_repo(Path(tmp), {}, GUARD_EDIT)
        blob = git(fx.git_dir.parent, "rev-parse", f"{fx.merge}:tools/ci/workflow_refs.sh")
        blob_file = fx.git_dir / "objects" / blob[:2] / blob[2:]
        blob_file.chmod(0o644)
        blob_file.unlink()
        body = f"GUARD_DEFINITION_ACK {PR} {fx.head}: {REASON}"
        calls: list[str] = []
        opener = route_opener({1: [make_comment(body, login="alice")]}, {"alice": "write"}, calls)
        rc, out, _ = call_comment(
            comment_py,
            default_argv(fx),
            opener,
            {},
            audit,
            "git-read-failure-with-comment",
        )
    ok = rc == 1 and len(calls) == 2 and "change acknowledged" not in out
    return report("git-read-failure-with-comment", ok, f"rc={rc} calls={calls} out={out!r}")


def case_merge_parents(comment_py: str, audit: OutputAudit) -> bool:
    """Test 10: merge with one parent or second parent != --head exits 1 naming both ids."""
    calls: list[str] = []
    other_head = "f" * 40
    with tempfile.TemporaryDirectory(prefix="guard-comment-") as tmp:
        fx = build_merge_repo(Path(tmp), {}, GUARD_EDIT)
        rc_one, out_one, _ = call_comment(
            comment_py,
            default_argv(fx, merge=fx.head, head=fx.head),
            route_opener({1: []}, {}, calls),
            {},
            audit,
            "merge-one-parent",
        )
        ok_one = report(
            "merge-one-parent",
            rc_one == 1 and fx.head in out_one and not calls,
            f"rc={rc_one} out={out_one!r}",
        )
        rc_two, out_two, _ = call_comment(
            comment_py,
            default_argv(fx, merge=fx.merge, head=other_head),
            route_opener({1: []}, {}, calls),
            {},
            audit,
            "merge-wrong-second-parent",
        )
        ok_two = report(
            "merge-wrong-second-parent",
            rc_two == 1 and fx.head in out_two and other_head in out_two and not calls,
            f"rc={rc_two} out={out_two!r}",
        )
    return ok_one and ok_two


def case_usage_and_no_pyyaml(comment_py: str, audit: OutputAudit) -> bool:
    """Check exit 2 on invalid API URL, missing/bad token, invalid CLI flags and missing PyYAML."""
    with tempfile.TemporaryDirectory(prefix="guard-comment-") as tmp:
        fx = build_merge_repo(Path(tmp), {}, {})
        argv = default_argv(fx)
        checks: list[tuple[list[str], dict[str, str | None]]] = [
            (argv, {"GITHUB_API_URL": "http://api.example.test"}),
            (argv, {"GITHUB_API_URL": ""}),
            (argv, {"GITHUB_TOKEN": None}),
            (argv, {"GITHUB_TOKEN": f"{SECRET_VALUE}\nX-Evil: 1"}),
            ([*argv, "--pr", "0"], {}),
            ([*argv, "--head", "A" * 40], {}),
            ([*argv, "--repository", "../bad"], {}),
            ([*argv, "--merge=-bad"], {}),
        ]
        for idx, (case_argv, env_mod) in enumerate(checks):
            rc, out, _ = call_comment(
                comment_py, case_argv, None, env_mod, audit, f"usage-{idx}"
            )
            if rc != 2 or out:
                return report("usage-and-no-pyyaml", False, f"idx={idx} rc={rc} out={out!r}")
        saved_yaml = sys.modules.get("yaml")
        sys.modules["yaml"] = None  # type: ignore[assignment]  # simulates missing PyYAML
        try:
            rc_y, out_y, err_y = call_comment(
                comment_py, argv, None, {}, audit, "no-pyyaml"
            )
        finally:
            if saved_yaml is None:
                sys.modules.pop("yaml", None)
            else:
                sys.modules["yaml"] = saved_yaml
    ok = rc_y == 2 and not out_y and err_y == "guard-definition: PyYAML is required\n"
    return report("usage-and-no-pyyaml", ok, f"rc={rc_y} out={out_y!r} err={err_y!r}")


def read_workflow_steps(repo_root: Path) -> tuple[str, str]:
    """Read workflow-refs.yml with PyYAML and return (fetch step run, guard step run)."""
    import yaml

    doc = yaml.safe_load((repo_root / WF).read_text(encoding="utf-8"))
    steps = doc["jobs"]["workflow-refs"]["steps"]
    fetch_step, guard_step, next_step = steps[0], steps[1], steps[2]
    if fetch_step.get("name") != "Fetch the commit under test without an action":
        raise RuntimeError(f"unexpected step 0: {fetch_step.get('name')!r}")
    if guard_step.get("name") != "Guard definition acknowledged on the pull request":
        raise RuntimeError(f"unexpected step 1: {guard_step.get('name')!r}")
    if next_step.get("name") != "PyYAML for the workflow parser (pinned by hash)":
        raise RuntimeError(f"unexpected step 2: {next_step.get('name')!r}")
    if guard_step.get("if") != "github.event_name == 'pull_request'":
        raise RuntimeError(f"unexpected guard step if: {guard_step.get('if')!r}")
    if guard_step.get("timeout-minutes") != 2:
        raise RuntimeError(f"unexpected timeout-minutes: {guard_step.get('timeout-minutes')!r}")
    run_text = guard_step["run"]
    if "${{" in run_text:
        raise RuntimeError("guard step run contains ${{ expression")
    return fetch_step["run"], run_text


STUB_RUNNER = """import importlib.util, io, sys, urllib.request

class _Empty:
    status = 200
    def read(self, size=-1):
        return b"[]" if not getattr(self, "_done", False) and not setattr(self, "_done", True) else b""
    def close(self):
        return None

class _StubDirector:
    def open(self, req, timeout=10):
        return _Empty()

urllib.request.build_opener = lambda *_handlers: _StubDirector()
target = sys.argv[1]
sys.argv = sys.argv[1:]
sys.path.insert(0, str(__import__("pathlib").Path(target).resolve().parent))
spec = importlib.util.spec_from_file_location("__main__", target)
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)
"""


def write_step_stubs(bin_dir: Path, run_bounded_py: Path) -> None:
    """Write offline python3/venv and portable timeout stubs into bin_dir and return None."""
    bin_dir.mkdir(parents=True, exist_ok=True)
    runner = bin_dir / "stub_runner.py"
    runner.write_text(STUB_RUNNER, encoding="utf-8")
    real_py = sys.executable
    py_stub = bin_dir / "python3"
    py_stub.write_text(
        f"""#!/usr/bin/env bash
set -euo pipefail
if [ "${{1:-}}" = "-m" ] && [ "${{2:-}}" = "venv" ]; then
  mkdir -p "$3/bin"
  printf '#!/bin/sh\\nexit 0\\n' > "$3/bin/pip"
  chmod +x "$3/bin/pip"
  cat > "$3/bin/python" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
if [ "${{1:-}}" = "-I" ] && [ "${{2:-}}" = "-c" ]; then
  exec "{real_py}" "$@"
fi
if [ "${{1:-}}" = "-I" ]; then
  shift
fi
exec "{real_py}" -I "{runner}" "$@"
EOF
  chmod +x "$3/bin/python"
  exit 0
fi
exec "{real_py}" "$@"
""",
        encoding="utf-8",
    )
    py_stub.chmod(0o755)
    timeout_stub = bin_dir / "timeout"
    timeout_stub.write_text(
        f'#!/usr/bin/env bash\nexec "{real_py}" -I "{run_bounded_py}" "$@"\n',
        encoding="utf-8",
    )
    timeout_stub.chmod(0o755)


def prepare_step_origin(
    tmp: Path, repo_root: Path, include_base_comment_py: bool
) -> tuple[Path, str, str]:
    """Create a bare file:// origin with a PR replacing guard_definition_comment.py; return paths/shas."""
    server_dir = tmp / "server" / "lusoris"
    origin = server_dir / "SnatchArr.git"
    origin.parent.mkdir(parents=True, exist_ok=True)
    subprocess.run(  # nosec B603  # fixed git argv list, no shell
        ["git", "init", "-q", "--bare", str(origin)],
        env=fixture_env(),
        check=True,
        timeout=30,
    )
    src = tmp / "src"
    src.mkdir()
    git(src, "init", "-q", "-b", "main")
    write_files(src, BASE_TREE)
    for name in (
        "pyyaml_venv.sh",
        "pyyaml-requirements.txt",
        "run_bounded.py",
        "workflow_yaml.py",
        "guard_definition_check.py",
        "guard_definition_comment.py",
    ):
        if name == "guard_definition_comment.py" and not include_base_comment_py:
            (src / "tools/ci" / name).unlink()
            continue
        shutil.copyfile(repo_root / "tools/ci" / name, src / "tools/ci" / name)
    git(src, "add", "-A")
    git(src, "commit", "-q", "-m", "base")
    git(src, "remote", "add", "origin", f"file://{origin}")
    git(src, "push", "-q", "origin", "main")
    git(src, "checkout", "-q", "-b", "pr", "main")
    write_files(
        src,
        {
            "tools/ci/guard_definition_comment.py": "import sys\nsys.exit(0)\n",
            "tools/ci/workflow_refs.sh": "echo tampered\n",
        },
    )
    git(src, "add", "-A")
    git(src, "commit", "-q", "-m", "pr tampering")
    pr_head = git(src, "rev-parse", "HEAD")
    git(src, "checkout", "-q", "main")
    git(src, "commit", "-q", "--allow-empty", "-m", "main moves")
    git(src, "merge", "-q", "--no-ff", "--no-edit", "pr")
    merge_sha = git(src, "rev-parse", "HEAD")
    git(src, "push", "-q", "origin", f"HEAD:refs/pull/{PR}/merge")
    return tmp / "server", merge_sha, pr_head


def execute_step(
    tmp: Path,
    bin_dir: Path,
    server_root: Path,
    merge_sha: str,
    pr_head: str,
    fetch_run: str,
    guard_run: str,
    label: str,
) -> tuple[int, str]:
    """Run fetch_run then guard_run in a fresh workspace with bash; return (rc, combined output)."""
    work = tmp / f"work-{label}"
    rtemp = tmp / f"temp-{label}"
    work.mkdir()
    rtemp.mkdir()
    script = tmp / f"run-{label}.sh"
    script.write_text(f"{fetch_run}\n{guard_run}\n", encoding="utf-8")
    env = fixture_env(
        {
            "PATH": f"{bin_dir}{os.pathsep}{os.environ.get('PATH', '')}",
            "GITHUB_SERVER_URL": f"file://{server_root}",
            "GITHUB_REPOSITORY": REPO,
            "GITHUB_SHA": merge_sha,
            "GITHUB_API_URL": API_URL,
            "GITHUB_TOKEN": SECRET_VALUE,
            "RUNNER_TEMP": str(rtemp),
            "PR_NUMBER": PR,
            "PR_HEAD": pr_head,
        }
    )
    res = subprocess.run(  # nosec B603  # fixed bash argv list, no shell
        ["bash", str(script)],
        cwd=work,
        env=env,
        capture_output=True,
        text=True,
        timeout=60,
        check=False,
    )
    return res.returncode, res.stdout + res.stderr


def case_workflow_step(comment_py: str, audit: OutputAudit) -> bool:
    """Test 12: run the workflow step text against file:// origin for (a), (b), and planted (c)."""
    repo_root = Path(comment_py).resolve().parents[2]
    fetch_run, guard_run = read_workflow_steps(repo_root)
    target = '"$base_dir/tools/ci/guard_definition_comment.py"'
    planted_run = guard_run.replace(target, '"tools/ci/guard_definition_comment.py"')
    if planted_run == guard_run:
        return report("workflow-step", False, "failed to build planted step text")
    with tempfile.TemporaryDirectory(prefix="guard-step-") as tmp_str:
        tmp = Path(tmp_str)
        bin_dir = tmp / "bin"
        write_step_stubs(bin_dir, repo_root / "tools/ci/run_bounded.py")
        srv_a, merge_a, head_a = prepare_step_origin(tmp / "a", repo_root, False)
        rc_a, out_a = execute_step(
            tmp, bin_dir, srv_a, merge_a, head_a, fetch_run, guard_run, "intro"
        )
        audit.record("workflow-step-a", out_a, "")
        srv_b, merge_b, head_b = prepare_step_origin(tmp / "b", repo_root, True)
        rc_b, out_b = execute_step(
            tmp, bin_dir, srv_b, merge_b, head_b, fetch_run, guard_run, "base-copy"
        )
        audit.record("workflow-step-b", out_b, "")
        rc_c, out_c = execute_step(
            tmp, bin_dir, srv_b, merge_b, head_b, fetch_run, planted_run, "planted-pr-copy"
        )
        audit.record("workflow-step-c", out_c, "")
    ok = (
        rc_a == 0
        and "first introduction passes" in out_a
        and rc_b == 1
        and "then run this job again" in out_b
        and rc_c == 0
    )
    return report(
        "workflow-step",
        ok,
        f"rc_a={rc_a} out_a={out_a!r} rc_b={rc_b} out_b={out_b!r} rc_c={rc_c} out_c={out_c!r}",
    )


def build_cases() -> dict[str, Callable[[str, OutputAudit], bool]]:
    """Return the ordered mapping of case names to test callables."""
    return {
        "no-comment": case_no_comment,
        "ack-write": lambda p, a: run_valid_permission(p, a, "ack-write", "alice", "write"),
        "ack-admin": lambda p, a: run_valid_permission(p, a, "ack-admin", "bob-1", "admin"),
        "ack-bot-login": lambda p, a: run_valid_permission(
            p, a, "ack-bot-login", "release-helper[bot]", "write"
        ),
        "self-comment-changed": case_self_comment_changed,
        "older-head": case_older_head,
        "refused-line-then-valid": case_refused_line_then_valid,
        "permission-read": lambda p, a: run_insufficient_permission(
            p, a, "permission-read", "read"
        ),
        "permission-none": lambda p, a: run_insufficient_permission(
            p, a, "permission-none", "none"
        ),
        "unchanged": case_unchanged,
        "forge-failures": case_forge_failures,
        "forge-body-at-bound": case_body_at_bound,
        "candidate-rules": case_candidate_rules,
        "permission-refused": case_permission_refused,
        "redirect-answered": case_redirect_answered,
        "pagination-and-caps": case_pagination_and_caps,
        "env-ack-ignored": case_env_ack_ignored,
        "git-read-failure-with-comment": case_git_read_failure_with_comment,
        "merge-parents": case_merge_parents,
        "usage-and-no-pyyaml": case_usage_and_no_pyyaml,
        "workflow-step": case_workflow_step,
    }


def select_cases(
    raw_names: list[str], cases: dict[str, Callable[[str, OutputAudit], bool]]
) -> list[str] | None:
    """Validate requested case names and return the ordered selection, or None on unknown names."""
    selected = raw_names or [*cases, "token-never-printed"]
    allowed = {*cases, "token-never-printed"}
    unknown = [name for name in selected if name not in allowed]
    if unknown:
        print(f"unknown cases: {unknown}", file=sys.stderr)
        return None
    return selected


def run_selected(
    comment_py: str,
    selected: list[str],
    cases: dict[str, Callable[[str, OutputAudit], bool]],
) -> list[bool]:
    """Execute selected cases and return their boolean outcomes in order."""
    audit = OutputAudit()
    results = [cases[name](comment_py, audit) for name in selected if name in cases]
    if "token-never-printed" in selected:
        results.append(
            report(
                "token-never-printed",
                audit.runs > 0 and not audit.leaks,
                f"runs={audit.runs} leaks={audit.leaks}",
            )
        )
    return results


def main(argv: list[str] | None = None) -> int:
    """Run selected test cases and verify token non-disclosure; return 0 when all pass."""
    args = sys.argv[1:] if argv is None else argv
    if not args or not Path(args[0]).is_file():
        print(
            "usage: guard_definition_comment_test.py COMMENT_PY [CASE ...]",
            file=sys.stderr,
        )
        return 2
    cases = build_cases()
    selected = select_cases(args[1:], cases)
    if selected is None:
        return 2
    results = run_selected(args[0], selected, cases)
    print(
        f"guard-definition-comment cases: {results.count(True)} passed, {results.count(False)} failed"
    )
    return 0 if all(results) else 1


if __name__ == "__main__":
    sys.exit(main())
