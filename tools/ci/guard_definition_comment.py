# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Refuse a pull request that changes the workflow-refs guard without a write-access comment.

Usage: python3 -I guard_definition_comment.py --git-dir DIR --base REV --merge REV --pr N --head SHA --repository OWNER/NAME

Reads GITHUB_API_URL (https:// only) and GITHUB_TOKEN from the environment (sent only in the
Authorization header, never printed). Verifies that --merge is a two-parent commit whose second
parent equals --head (40 lower-case hex digits), strips GUARD_DEFINITION_ACK from the environment,
and delegates the comparison between the commit of --base and --merge to
guard_definition_check.main(). Exit 0 and 2 return without calling the forge. On exit 1, pages
GET /repos/OWNER/NAME/issues/N/comments?per_page=100&page=P (P = 1..10, without following Link
headers; a full tenth page fails) for an unedited comment (created_at == updated_at) holding
only `GUARD_DEFINITION_ACK <N> <40-hex head>: <reason>` after trailing CR, LF, space and tab
are removed. No remaining line break is allowed; the reason is 20 to 200 printable ASCII
characters without < or >. The author must have `admin` or `write` permission from
GET /repos/OWNER/NAME/collaborators/LOGIN/permission (cached per login, at most 20 calls;
author_association is ignored). A permission HTTP 404 refuses that account and continues;
other HTTP failures stop the search. Malformed JSON, including oversized integers, fails closed.
With a valid comment, sets GUARD_DEFINITION_ACK='<N>: <reason>' and re-runs the same comparison,
so a git read error stays 1. The workflow runs this script and isolated venv setup from an
archived base tree, outside the PR checkout. It fetches and uses the default branch for both the
archive and --base for every PR base; base edits also trigger the workflow. If the guard changed
on the default branch after the tested merge commit was made, the workflow is red until the pull
request branch is updated or the change is acknowledged.

Exit status: 0 = guard unchanged, first introduction or acknowledged by a valid comment;
1 = unacknowledged change, merge parent mismatch, git read failure, forge failure or bound
reached; 2 = usage error, invalid GITHUB_API_URL or GITHUB_TOKEN, or PyYAML missing.
"""

from __future__ import annotations

import argparse
import contextlib
import dataclasses
import http.client
import io
import json
import os
import re
import sys
import urllib.error
import urllib.parse
import urllib.request
from collections.abc import Callable
from pathlib import Path
from types import ModuleType

MAX_PAGES = 10
PAGE_SIZE = 100
MAX_PERMISSION_CALLS = 20
MAX_BODY_BYTES = 4 * 1024 * 1024
READ_CHUNK_BYTES = 64 * 1024
MAX_READ_CALLS = MAX_BODY_BYTES + 2
MAX_DIAGNOSTIC_LINES = 4096
MAX_TOKEN_CHARS = 1024
REASON_MIN = 20
REASON_MAX = 200
REQUEST_TIMEOUT_SECONDS = 10.0
MARKER = "GUARD_DEFINITION_ACK"
COMMENT_FORM = (
    "The whole comment must be one line: GUARD_DEFINITION_ACK <N> <40-hex head>: <reason>; "
    "20 to 200 printable ASCII reason characters without < or >; trailing CR, LF, space and tab allowed."
)
ALLOWED_PERMISSIONS = frozenset({"admin", "write"})
PERMISSION_DENIED_CODES = frozenset({401, 403})
PR_RE = re.compile(r"[1-9][0-9]{0,6}")
HEAD_RE = re.compile(r"[0-9a-f]{40}")
HEX40_ANY_CASE_RE = re.compile(r"[0-9a-fA-F]{40}")
REPO_RE = re.compile(r"([A-Za-z0-9][A-Za-z0-9-]{0,38})/([A-Za-z0-9_.-]{1,100})")
LOGIN_RE = re.compile(r"[A-Za-z0-9-]{1,64}(?:\[bot\])?")
SAFE_WORD_RE = re.compile(r"[A-Za-z0-9_-]{1,32}")

Opener = Callable[[urllib.request.Request, float], object]


class ForgeError(Exception):
    """A forge request or bound failed; only the MissingAccount subtype permits search to continue."""


class MissingAccount(ForgeError):
    """A collaborator permission lookup returned HTTP 404; refuse this account and continue."""


class RefuseRedirect(urllib.request.HTTPRedirectHandler):
    """HTTPRedirectHandler that refuses every redirect instead of copying request headers."""

    def redirect_request(
        self,
        req: urllib.request.Request,
        fp: object,
        code: int,
        msg: str,
        headers: object,
        newurl: str,
    ) -> urllib.request.Request | None:
        """Raise HTTPError instead of building a redirected Request."""
        del msg, headers, newurl
        raise urllib.error.HTTPError(
            req.full_url,
            code,
            f"HTTP redirect ({code}) refused",
            None,  # type: ignore[arg-type]
            fp,  # type: ignore[arg-type]
        )


@dataclasses.dataclass(frozen=True)
class ForgeContext:
    """Immutable parameters for authenticated GitHub REST calls on one repository."""

    repo_api: str
    token: str
    opener: Opener


def default_open(req: urllib.request.Request, timeout: float) -> object:
    """Open req with RefuseRedirect and return the response object."""
    return urllib.request.build_opener(RefuseRedirect).open(req, timeout=timeout)


def load_checker() -> ModuleType:
    """Import and return guard_definition_check from this script's own directory."""
    here = str(Path(__file__).resolve().parent)
    if here not in sys.path:
        sys.path.insert(0, here)
    import guard_definition_check

    return guard_definition_check


def parse_args(argv: list[str]) -> argparse.Namespace:
    """Parse and validate command-line arguments; return the parsed Namespace (exits 2 on error)."""
    parser = argparse.ArgumentParser(
        description="Require a write-access pull-request comment acknowledging a workflow-refs guard change. "
        + COMMENT_FORM
    )
    parser.add_argument("--git-dir", required=True)
    parser.add_argument("--base", required=True, help="comparison commit, selected from the default branch by the workflow")
    parser.add_argument("--merge", required=True)
    parser.add_argument("--pr", required=True)
    parser.add_argument("--head", required=True)
    parser.add_argument("--repository", required=True)
    args = parser.parse_args(argv)
    if not args.git_dir:
        parser.error("--git-dir must be non-empty")
    if not args.base or args.base.startswith("-"):
        parser.error("--base must be non-empty and not start with '-'")
    if not args.merge or args.merge.startswith("-"):
        parser.error(
            f"--merge must be non-empty and not start with '-', got {args.merge!r}"
        )
    if PR_RE.fullmatch(args.pr) is None:
        parser.error(f"--pr must be a whole number from 1 to 9999999, got {args.pr!r}")
    if HEAD_RE.fullmatch(args.head) is None:
        parser.error(f"--head must be 40 lower-case hex digits, got {args.head!r}")
    repo_match = REPO_RE.fullmatch(args.repository)
    if repo_match is None or repo_match.group(2) in {".", ".."}:
        parser.error(f"--repository must be OWNER/NAME, got {args.repository!r}")
    return args


def clean_https_parts(parsed: urllib.parse.SplitResult) -> bool:
    """Return True when parsed is an https URL with hostname and no credentials, query or fragment."""
    if parsed.scheme != "https" or not parsed.hostname:
        return False
    return (parsed.username, parsed.password, parsed.query, parsed.fragment) == (
        None,
        None,
        "",
        "",
    )


def valid_https_base(raw_url: str) -> str | None:
    """Return raw_url without trailing slashes when it is a clean https:// base URL, else None."""
    if not raw_url or not all("!" <= ch <= "~" for ch in raw_url):
        return None
    if not clean_https_parts(urllib.parse.urlsplit(raw_url)):
        return None
    return raw_url.rstrip("/")


def read_api_config() -> tuple[str, str] | None:
    """Return (api_base, token) from the environment, or None after printing an error to stderr."""
    api_base = valid_https_base(os.environ.get("GITHUB_API_URL", ""))
    if api_base is None:
        print(
            "guard-definition: GITHUB_API_URL must be an https:// base URL without credentials, query or fragment",
            file=sys.stderr,
        )
        return None
    token = os.environ.get("GITHUB_TOKEN", "")
    if (
        not token
        or len(token) > MAX_TOKEN_CHARS
        or not all("!" <= ch <= "~" for ch in token)
    ):
        print(
            "guard-definition: GITHUB_TOKEN is required and must be printable non-whitespace ASCII",
            file=sys.stderr,
        )
        return None
    return api_base, token


def redact(text: str, token: str) -> str:
    """Return text with any occurrence of token replaced by '[REDACTED]'."""
    return text.replace(token, "[REDACTED]") if token else text


def merge_base(checker: ModuleType, git_dir: str, merge_rev: str, head: str) -> str:
    """Verify merge_rev has two parents with second parent head; return the first parent SHA."""
    merge_id = checker.commit(git_dir, merge_rev)
    out = checker.git(git_dir, "rev-list", "--parents", "-n", "1", merge_id)
    fields = out.decode("ascii", "replace").strip().split()
    parents = fields[1:]
    if len(parents) != 2:
        raise checker.GuardError(
            f"merge {merge_id} has {len(parents)} parent(s), want 2 with second parent {head}"
        )
    if parents[1] != head:
        raise checker.GuardError(
            f"merge {merge_id} second parent is {parents[1]}, expected head {head}"
        )
    return parents[0]


def run_comparison(checker: ModuleType, check_argv: list[str]) -> tuple[int, list[str]]:
    """Run guard_definition_check.main(check_argv) and return (exit status, captured stdout lines)."""
    captured = io.StringIO()
    with contextlib.redirect_stdout(captured):
        rc = checker.main(check_argv)
    return rc, captured.getvalue().splitlines()


def http_status_error(code: int, where: str, login: str | None) -> ForgeError:
    """Return the ForgeError for a non-200 HTTP status code."""
    if 300 <= code < 400:
        return ForgeError(f"{where}: HTTP redirect ({code}) refused")
    if login is not None and code == 404:
        return MissingAccount(f"{login}: no such account")
    if login is not None and code in PERMISSION_DENIED_CODES:
        return ForgeError(f"cannot read the permission of {login} (HTTP {code})")
    return ForgeError(f"{where}: forge returned HTTP {code}")


def response_status(resp: object) -> int | None:
    """Return the integer HTTP status of resp when exposed via .status or .getcode(), else None."""
    status = getattr(resp, "status", None)
    if isinstance(status, int):
        return status
    getcode = getattr(resp, "getcode", None)
    code = getcode() if callable(getcode) else None
    return code if isinstance(code, int) else None


def read_bounded_body(resp: object, where: str) -> bytes:
    """Read at most MAX_BODY_BYTES from resp and return the body bytes; raise ForgeError past 4 MiB."""
    read = getattr(resp, "read", None)
    if not callable(read):
        raise ForgeError(f"{where}: response object has no readable body")
    chunks: list[bytes] = []
    total = 0
    for _ in range(MAX_READ_CALLS):
        want = min(READ_CHUNK_BYTES, MAX_BODY_BYTES + 1 - total)
        chunk = read(want)
        if not chunk:
            return b"".join(chunks)
        if not isinstance(chunk, (bytes, bytearray)):
            raise ForgeError(f"{where}: response read returned non-bytes")
        total += len(chunk)
        if total > MAX_BODY_BYTES:
            raise ForgeError(
                f"{where}: response body exceeds {MAX_BODY_BYTES} bytes (4 MiB)"
            )
        chunks.append(bytes(chunk))
    raise ForgeError(f"{where}: response body exceeds {MAX_BODY_BYTES} bytes (4 MiB)")


def translate_url_error(err: urllib.error.URLError, where: str) -> ForgeError:
    """Convert a urllib.error.URLError into a token-free ForgeError and return it."""
    reason = err.reason
    if isinstance(reason, TimeoutError):
        return ForgeError(
            f"{where}: request timed out after {int(REQUEST_TIMEOUT_SECONDS)} s"
        )
    kind = type(reason).__name__ if isinstance(reason, BaseException) else "URLError"
    return ForgeError(f"{where}: network error ({kind})")


def close_quietly(obj: object) -> None:
    """Call obj.close() when present and callable, and return None."""
    close = getattr(obj, "close", None)
    if callable(close):
        close()


def open_stream(
    opener: Opener, req: urllib.request.Request, where: str, login: str | None
) -> object:
    """Open req under a 10 s timeout and return the response stream; raise ForgeError."""
    try:
        return opener(req, REQUEST_TIMEOUT_SECONDS)
    except urllib.error.HTTPError as err:
        close_quietly(err)
        raise http_status_error(err.code, where, login) from None
    except TimeoutError:
        raise ForgeError(
            f"{where}: request timed out after {int(REQUEST_TIMEOUT_SECONDS)} s"
        ) from None
    except urllib.error.URLError as err:
        raise translate_url_error(err, where) from None
    except (OSError, http.client.HTTPException) as err:
        raise ForgeError(f"{where}: network error ({type(err).__name__})") from None


def open_response(
    opener: Opener, req: urllib.request.Request, where: str, login: str | None
) -> bytes:
    """Execute req and return the bounded response bytes, closing the stream; raise ForgeError."""
    resp = open_stream(opener, req, where, login)
    try:
        status = response_status(resp)
        if status is not None and status != 200:
            raise http_status_error(status, where, login)
        return read_bounded_body(resp, where)
    except TimeoutError:
        raise ForgeError(
            f"{where}: request timed out after {int(REQUEST_TIMEOUT_SECONDS)} s"
        ) from None
    except (OSError, http.client.HTTPException) as err:
        raise ForgeError(f"{where}: network error ({type(err).__name__})") from None
    finally:
        close_quietly(resp)


def get_json(
    ctx: ForgeContext, url: str, where: str, login: str | None = None
) -> object:
    """Send an authenticated GET to url and return the decoded JSON value; raise ForgeError."""
    req = urllib.request.Request(
        url,
        headers={
            "Authorization": f"Bearer {ctx.token}",
            "Accept": "application/vnd.github+json",
            "X-GitHub-Api-Version": "2022-11-28",
            "User-Agent": "snatcharr-guard-definition-comment",
        },
        method="GET",
    )
    raw = open_response(ctx.opener, req, where, login)
    try:
        text = raw.decode("utf-8")
    except UnicodeDecodeError:
        raise ForgeError(f"{where}: malformed JSON (invalid UTF-8)") from None
    try:
        return json.loads(text)
    except json.JSONDecodeError as err:
        raise ForgeError(
            f"{where}: malformed JSON at line {err.lineno} column {err.colno}"
        ) from None
    except RecursionError:
        raise ForgeError(f"{where}: malformed JSON (nested too deeply)") from None
    except ValueError:
        raise ForgeError(f"{where}: malformed JSON (number out of range)") from None


def record_refusal(notes: list[str], why: str) -> None:
    """Append a token-free, comment-text-free candidate refusal line to notes and return None."""
    if len(notes) < MAX_DIAGNOSTIC_LINES:
        notes.append(f"guard-definition: comment candidate refused: {why}")


def check_reason(sep: str, reason: str, notes: list[str]) -> str | None:
    """Return reason for ': ' and 20..200 printable ASCII chars without < or >, else None."""
    if sep != ": " or not all(" " <= ch <= "~" for ch in reason):
        record_refusal(notes, "reason must be printable ASCII after ': '")
        return None
    if "<" in reason or ">" in reason:
        record_refusal(notes, "reason must not hold < or >")
        return None
    if len(reason) < REASON_MIN:
        record_refusal(
            notes,
            f"short reason ({len(reason)} characters, need {REASON_MIN} to {REASON_MAX})",
        )
        return None
    if len(reason) > REASON_MAX:
        record_refusal(
            notes,
            f"reason exceeds {REASON_MAX} characters ({len(reason)} characters)",
        )
        return None
    return reason


def check_fields(
    rest: str, pr: str, head: str, notes: list[str]
) -> str | None:
    """Validate '<pr> <head>: <reason>' in rest; return reason on match, else record why and None."""
    head_part, sep, reason = rest.partition(": ")
    pr_part, space, sha_part = head_part.partition(" ")
    if not space or PR_RE.fullmatch(pr_part) is None:
        record_refusal(notes, "malformed pull request number")
        return None
    if pr_part != pr:
        record_refusal(notes, f"other pull request number (expected {pr})")
        return None
    if HEAD_RE.fullmatch(sha_part) is None:
        why = (
            "head SHA must be 40 lower-case hex digits"
            if HEX40_ANY_CASE_RE.fullmatch(sha_part) is not None
            else "malformed head SHA"
        )
        record_refusal(notes, why)
        return None
    if sha_part != head:
        record_refusal(notes, f"other head commit (expected {head})")
        return None
    return check_reason(sep, reason, notes)


def match_line(line: str, pr: str, head: str, notes: list[str]) -> str | None:
    """Check one comment line; return the accepted reason on a full match, else None."""
    if MARKER not in line:
        return None
    prefix = f"{MARKER} "
    if not line.startswith(prefix):
        record_refusal(notes, "marker must stand at the start of its line")
        return None
    return check_fields(line[len(prefix) :], pr, head, notes)


def extract_author(item: dict[str, object], notes: list[str]) -> str | None:
    """Verify item is unedited and return its allow-listed author login, or None when refused."""
    created_at, updated_at = item.get("created_at"), item.get("updated_at")
    if not (
        isinstance(created_at, str)
        and created_at
        and isinstance(updated_at, str)
        and updated_at
    ):
        raise ForgeError(
            "pull-request comments: unexpected JSON shape (missing string created_at or updated_at)"
        )
    if created_at != updated_at:
        record_refusal(notes, "edited comment (created_at != updated_at)")
        return None
    user = item.get("user")
    if user is None:
        record_refusal(notes, "comment has no author account")
        return None
    if not isinstance(user, dict) or not isinstance(user.get("login"), str):
        raise ForgeError(
            "pull-request comments: unexpected JSON shape (comment user must have string login)"
        )
    login = user["login"]
    if LOGIN_RE.fullmatch(login) is None:
        record_refusal(notes, "author login is outside the allow-list")
        return None
    return login


def comment_candidate(
    item: object, pr: str, head: str, notes: list[str]
) -> tuple[str, str] | None:
    """Return (login, reason) for an unedited single-line acknowledgement, else None."""
    if not isinstance(item, dict) or not isinstance(item.get("body"), str):
        raise ForgeError(
            "pull-request comments: unexpected JSON shape (comment must be an object with string body)"
        )
    body = item["body"].rstrip("\r\n \t")
    if MARKER not in body:
        return None
    if body.splitlines() != [body]:
        record_refusal(notes, "the comment must hold only the acknowledgement line")
        return None
    reason = match_line(body, pr, head, notes)
    if reason is None:
        return None
    login = extract_author(item, notes)
    return (login, reason) if login is not None else None


def has_write_permission(
    ctx: ForgeContext, login: str, cache: dict[str, str | None], notes: list[str]
) -> bool:
    """Return True for admin/write; cache permissions and 404 refusals, raising other failures."""
    if login not in cache:
        if len(cache) >= MAX_PERMISSION_CALLS:
            raise ForgeError(
                f"reached collaborator permission lookup bound ({MAX_PERMISSION_CALLS} logins)"
            )
        quoted_login = urllib.parse.quote(login, safe="")
        url = f"{ctx.repo_api}/collaborators/{quoted_login}/permission"
        try:
            doc = get_json(ctx, url, f"collaborator permission for {login}", login=login)
        except MissingAccount:
            cache[login] = None
            record_refusal(notes, f"{login}: no such account")
            return False
        if not isinstance(doc, dict) or not isinstance(doc.get("permission"), str):
            raise ForgeError(
                f"collaborator permission for {login}: unexpected JSON shape (expected string permission)"
            )
        cache[login] = doc["permission"]
    perm = cache[login]
    if perm is None:
        record_refusal(notes, f"{login}: no such account")
        return False
    if perm in ALLOWED_PERMISSIONS:
        return True
    detail = f" (permission '{perm}')" if SAFE_WORD_RE.fullmatch(perm) else ""
    record_refusal(notes, f"{login} has no write access{detail}")
    return False


def find_acknowledgement(
    ctx: ForgeContext, pr: str, head: str, notes: list[str]
) -> str | None:
    """Page up to MAX_PAGES comment pages and return the first winning reason, or None."""
    cache: dict[str, str | None] = {}
    for page in range(1, MAX_PAGES + 1):
        url = f"{ctx.repo_api}/issues/{pr}/comments?per_page={PAGE_SIZE}&page={page}"
        items = get_json(ctx, url, f"pull-request comments page {page}")
        if not isinstance(items, list) or len(items) > PAGE_SIZE:
            raise ForgeError(
                f"pull-request comments page {page}: unexpected JSON shape "
                f"(expected list of at most {PAGE_SIZE} comments)"
            )
        for item in items:
            candidate = comment_candidate(item, pr, head, notes)
            if candidate is not None and has_write_permission(
                ctx, candidate[0], cache, notes
            ):
                return candidate[1]
        if len(items) < PAGE_SIZE:
            return None
    raise ForgeError(
        f"reached pull-request comment pagination bound ({MAX_PAGES} pages of {PAGE_SIZE} comments)"
    )


def print_lines(lines: list[str], token: str) -> None:
    """Print at most MAX_DIAGNOSTIC_LINES lines with token redacted and return None."""
    for line in lines[:MAX_DIAGNOSTIC_LINES]:
        print(redact(line, token))


def print_no_comment(pr: str, head: str) -> None:
    """Print the refusal naming the exact comment line to post, rerun guidance and both limits."""
    print(
        f"refusing: pull request {pr} changes the workflow-refs guard and no unedited comment "
        f"from a collaborator with write or admin access acknowledges head {head}"
    )
    print(
        "post a new pull-request comment holding only this one line, then run this job again:"
    )
    print(
        f"{MARKER} {pr} {head}: <reason, {REASON_MIN} to {REASON_MAX} printable ASCII characters>"
    )
    print("replace the placeholder with a reason without < or >; trailing CR, LF, space and tab are allowed")
    print(
        "limits: a pull request runs its own copy of this workflow and could delete this step "
        "(second barrier: label manual-land); a comment from a shared account proves the act, "
        "not a second person"
    )


def build_context(
    api_base: str, repository: str, token: str, opener: Opener | None
) -> ForgeContext:
    """Build and return the ForgeContext for OWNER/NAME against api_base."""
    owner, repo = repository.split("/", 1)
    owner_q = urllib.parse.quote(owner, safe="")
    repo_q = urllib.parse.quote(repo, safe="")
    return ForgeContext(
        repo_api=f"{api_base}/repos/{owner_q}/{repo_q}",
        token=token,
        opener=default_open if opener is None else opener,
    )


def verify_with_comments(
    checker: ModuleType,
    check_argv: list[str],
    first_lines: list[str],
    ctx: ForgeContext,
    pr: str,
    head: str,
) -> int:
    """Resolve rc == 1 against pull-request comments and return the final exit status."""
    notes: list[str] = []
    changed_lines = [
        line for line in first_lines[:MAX_DIAGNOSTIC_LINES] if not line.startswith("refusing: ")
    ]
    try:
        reason = find_acknowledgement(ctx, pr, head, notes)
    except ForgeError as exc:
        print_lines(changed_lines, ctx.token)
        print_lines(notes, ctx.token)
        print(f"guard-definition: {redact(str(exc), ctx.token)}")
        return 1
    if reason is None:
        print_lines(changed_lines, ctx.token)
        print_lines(notes, ctx.token)
        print_no_comment(pr, head)
        return 1
    print_lines(notes, ctx.token)
    os.environ["GUARD_DEFINITION_ACK"] = f"{pr}: {reason}"
    return checker.main(check_argv)


def main(argv: list[str] | None = None, opener: Opener | None = None) -> int:
    """Run the hosted pull-request guard acknowledgement check and return its exit status."""
    args = parse_args(sys.argv[1:] if argv is None else argv)
    api_cfg = read_api_config()
    if api_cfg is None:
        return 2
    checker = load_checker()
    if checker.load_yaml() is None:
        return 2
    api_base, token = api_cfg
    saved_ack = os.environ.pop("GUARD_DEFINITION_ACK", None)
    try:
        try:
            merge_base(checker, args.git_dir, args.merge, args.head)
            base = checker.commit(args.git_dir, args.base)
        except checker.GuardError as exc:
            print(f"guard-definition: {redact(str(exc), token)}")
            return 1
        check_argv = [
            "--git-dir",
            args.git_dir,
            "--base",
            base,
            "--merge",
            args.merge,
            "--pr",
            args.pr,
        ]
        rc, first_lines = run_comparison(checker, check_argv)
        if rc != 1:
            print_lines(first_lines, token)
            return rc
        print(
            f"guard-definition: compared with {args.base}; if the pull request did not touch these files, "
            "update its branch"
        )
        ctx = build_context(api_base, args.repository, token, opener)
        return verify_with_comments(
            checker, check_argv, first_lines, ctx, args.pr, args.head
        )
    finally:
        if saved_ack is None:
            os.environ.pop("GUARD_DEFINITION_ACK", None)
        else:
            os.environ["GUARD_DEFINITION_ACK"] = saved_ack


if __name__ == "__main__":
    sys.exit(main())
