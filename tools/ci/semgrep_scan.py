"""Run Semgrep fixtures, then scan a snapshot of tracked and untracked Go/Python files.

Each Go or Python rule in .semgrep.yml needs a matching fixture annotation for
both `ruleid:` and `ok:`. Go fixtures use a build constraint; Python fixtures
are parsed by Semgrep only. Fixture enumeration refuses symlinks and outside-root
paths and caps directory entries at MAX_FIXTURE_DIR_ENTRIES (256). The scanner
snapshots rules, fixtures and targets, replays every fixture, scans targets in at
most MAX_SCAN_BATCHES (16) batches within ARGV_BUDGET_BYTES (30000 on Windows,
262144 elsewhere) under one TIMEOUT_SECONDS deadline, splitting a batch the host
still refuses with E2BIG, and re-checks live inputs.

`--image` runs the pinned container; `--semgrep PATH` runs a local binary with
inherited `SEMGREP_*` variables stripped and state stored in a temporary directory.
Both modes use bounded reads, a bounded Git listing, and checked executable paths.
Git-local environment variables are removed from Git children, and Git discovery
stops when `run_bounded.GROUP` is false (on Windows, without process groups for the
listing deadline). Snapshot reads walk below the root without following a symlink, which
needs os.open with dir_fd, O_DIRECTORY and O_NOFOLLOW; a host without them is refused
before the first read.

Copied from tekmora/discord-bot tools/ci/semgrep_scan.py (EUPL-1.2, same author)
at commit 70642249adc9d99375b707cebe0eb756970905cc. Changed here: this paragraph,
`--docker` and `--root` checks, Python fixtures and targets, `exe_lookup`, native
`SEMGREP_*` isolation, fixture directory/symlink bounds, `run_bounded.GROUP`, and
bounded scan batches.

Usage: python3 -I tools/ci/semgrep_scan.py --image NAME:TAG@sha256:DIGEST
       python3 -I tools/ci/semgrep_scan.py --semgrep semgrep
"""

import argparse
import errno
import hashlib
import json
import os
import pathlib
import re
import signal
import stat
import subprocess
import sys
import tempfile
import threading
import time
from functools import partial

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))

import run_bounded
from exe_lookup import which_absolute

RULES = ".semgrep.yml"
FIXTURES = "tools/ci/semgrep/testdata"
FIXTURE_HEADERS = {
    ".go": "//go:build semgrep_fixture\n",
    ".py": "# semgrep_fixture: parsed by Semgrep only, never imported or run\n",
}
MAX_FIXTURES = 64
MAX_FIXTURE_DIR_ENTRIES = 4 * MAX_FIXTURES
MAX_TARGETS = 4096
ARGV_BUDGET_BYTES = 30000 if os.name == "nt" else 262144
MAX_SCAN_BATCHES = 16
TIMEOUT_SECONDS = 600
MAX_CONFIG_BYTES = 64 * 1024
MAX_TARGET_BYTES = 8 * 1024 * 1024
MAX_LISTED_RECORDS = 4 * (MAX_TARGETS + MAX_FIXTURES)
MAX_LISTED_BYTES = MAX_LISTED_RECORDS * 1024
MAX_GIT_STDERR_BYTES = 2 * 1024 * 1024
GIT_STDERR_EXCERPT_BYTES = 4096
READ_CHUNK_BYTES = 8 * 1024
MAX_MESSAGE_CHARS = 300
TRUNCATED_MARKER = "... [truncated]"
ALLOWED_DOCKER = ("docker",)
IMAGE_RE = re.compile(r"^[a-z0-9./-]+:[A-Za-z0-9._-]+@sha256:[0-9a-f]{64}$")
RULE_ID_RE = re.compile(r"^  - id: ([a-z0-9-]+)$", re.MULTILINE)
ANNOTATION_RES = {
    ".go": re.compile(r"//\s*(ruleid|ok):\s*([a-z0-9-]+)\s*$", re.MULTILINE),
    ".py": re.compile(r"#\s*(ruleid|ok):\s*([a-z0-9-]+)\s*$", re.MULTILINE),
}
KILL_SIGNAL = getattr(signal, "SIGKILL", signal.SIGTERM)
SEMGREP_FLAGS = [
    "--metrics=off",
    "--disable-version-check",
    "--oss-only",
    "--jobs",
    "1",
]
SCAN_PREFIX_ARGS = [
    "scan",
    "--config",
    RULES,
    "--error",
    "--strict",
    "--json",
    *SEMGREP_FLAGS,
    "--",
]


class ScanError(Exception):
    """A scan that cannot be trusted or that found a violation."""


class ArgvTooLong(ScanError):
    """The host refused a launch with E2BIG: the effective argv limit depends on the stack
    limit and the environment, so a batch within ARGV_BUDGET_BYTES can still be too long."""


def launch_error(program, err):
    """Return the error for a failed launch of program: ArgvTooLong for E2BIG, else ScanError."""
    if isinstance(err, OSError) and err.errno == errno.E2BIG:
        return ArgvTooLong(f"{program} did not start: argument list too long (E2BIG)")
    return ScanError(f"{program} did not complete: {err}")


def resolve_docker(value) -> str:
    """Resolve --docker on PATH when allowed by name, else require an executable '/.../docker' file."""
    if value in ALLOWED_DOCKER:
        try:
            found = which_absolute(value)
        except OSError as err:
            raise ScanError(f"--docker {value!r} lookup failed: {err}") from err
        if found is None:
            raise ScanError(f"--docker {value!r} not found on PATH")
        return found
    if (
        os.path.isabs(value)
        and os.path.basename(value) in ALLOWED_DOCKER
        and pathlib.Path(value).is_file()
        and os.access(value, os.X_OK)
    ):
        return value
    raise ScanError(
        f"--docker '{value}' must be the name docker or an absolute path to an executable file named docker"
    )


def resolve_git():
    """Resolve git once against the caller's PATH and working directory."""
    try:
        found = which_absolute("git")
    except OSError as err:
        raise ScanError(f"git lookup failed: {err}") from err
    if not found:
        raise ScanError("git not found on PATH")
    return found


def checked_root(value) -> pathlib.Path:
    """Resolve --root and require an existing directory."""
    try:
        resolved = pathlib.Path(value).resolve()
        is_dir = resolved.is_dir()
    except OSError as err:
        raise ScanError(f"--root '{value}' is not a directory: {err}") from err
    if not is_dir:
        raise ScanError(f"--root '{value}' is not a directory")
    return resolved


def run_docker(docker, args, root, timeout=TIMEOUT_SECONDS):
    """Run docker at its resolved path in root with a bound, raising ScanError on failure."""
    try:
        return subprocess.run(  # nosec B603  # fixed docker argv list, no shell; executable is checked
            ["docker", *args],
            executable=docker,
            cwd=root,
            capture_output=True,
            text=True,
            timeout=timeout,
            check=False,
        )
    except (OSError, subprocess.TimeoutExpired) as err:
        raise launch_error(docker, err) from err


def run_semgrep(binary, args, root, env, timeout=TIMEOUT_SECONDS):
    """Run semgrep at its resolved path in root with env, raising ScanError on failure."""
    try:
        return subprocess.run(  # nosec B603  # fixed semgrep argv list, no shell; executable is checked
            ["semgrep", *args],
            executable=binary,
            cwd=root,
            env=env,
            capture_output=True,
            text=True,
            timeout=timeout,
            check=False,
        )
    except (OSError, subprocess.TimeoutExpired) as err:
        raise launch_error(binary, err) from err


def image_runner(docker, image, root, snapshot):
    """Return a call that runs Semgrep in the pinned image, mounting snapshot read-only from root."""
    docker_prefix = [
        "run",
        "--rm",
        "--network",
        "none",
        "--volume",
        f"{snapshot}:/src:ro",
        "--workdir",
        "/src",
        "--entrypoint",
        "semgrep",
        image,
    ]

    def call(args, timeout=TIMEOUT_SECONDS):
        """Run Semgrep with args in a fresh container without network."""
        return run_docker(docker, [*docker_prefix, *args], root, timeout=timeout)

    call.prefix = ["docker", *docker_prefix]
    return call


def native_runner(binary, root, state):
    """Return a call that runs a local Semgrep binary, its state files kept under state.

    Inherited SEMGREP_* variables are dropped before adding the four state variables
    that semgrep/env.py reads (checked on 1.183.0).
    """
    state_env = {
        "XDG_CONFIG_HOME": state,
        "SEMGREP_SETTINGS_FILE": os.path.join(state, "settings.yml"),
        "SEMGREP_LOG_FILE": os.path.join(state, "semgrep.log"),
        "SEMGREP_VERSION_CACHE_PATH": os.path.join(state, "version"),
    }

    def call(args, timeout=TIMEOUT_SECONDS):
        """Run the local binary with args and a sanitized state environment."""
        env = {k: v for k, v in os.environ.items() if not k.startswith("SEMGREP_")}
        env.update(state_env)
        return run_semgrep(binary, args, root, env, timeout=timeout)

    call.prefix = ["semgrep"]
    return call


def native_version(semgrep):
    """Return the version line of the local binary, refusing a failed or empty answer."""
    result = semgrep(["--version"])
    lines = [line.strip() for line in result.stdout.splitlines() if line.strip()]
    if result.returncode != 0 or not lines:
        raise ScanError(
            f"semgrep --version exited {result.returncode} without a version"
        )
    return lines[-1]


def rule_ids(root):
    """Read RULES under root with a byte bound and return its unique rule ids."""
    try:
        text = read_bounded_text(root / RULES, MAX_CONFIG_BYTES)
    except BoundedReadError as err:
        raise ScanError(f"cannot read {RULES}: {err}") from err
    ids = RULE_ID_RE.findall(text)
    if not ids:
        raise ScanError(f"{RULES} declares no rule")
    if len(ids) != len(set(ids)):
        raise ScanError(f"{RULES} declares a rule id twice")
    return set(ids)


def resolve_fixtures_dir(resolved_root):
    """Verify FIXTURES traverses no symlink, stays inside root, and is a directory."""
    if has_symlink_component(resolved_root, FIXTURES):
        raise ScanError(f"{FIXTURES}: fixtures path must not traverse a symlink")
    fixtures_dir = resolved_root / FIXTURES
    try:
        info = os.lstat(fixtures_dir)
    except FileNotFoundError:
        return None
    except OSError as err:
        raise ScanError(f"cannot stat {FIXTURES}: {err}") from err
    if not stat.S_ISDIR(info.st_mode):
        raise ScanError(f"{FIXTURES}: not a directory")
    try:
        resolved = fixtures_dir.resolve()
    except OSError as err:
        raise ScanError(f"cannot resolve {FIXTURES}: {err}") from err
    if resolved == resolved_root or not resolved.is_relative_to(resolved_root):
        raise ScanError(f"{FIXTURES}: resolves outside repository root")
    return fixtures_dir


def is_fixture_entry(entry):
    """Return True for a regular .go/.py fixture, refusing symlinks or specials."""
    if pathlib.PurePosixPath(entry.name).suffix not in FIXTURE_HEADERS:
        return False
    try:
        info = entry.stat(follow_symlinks=False)
    except OSError as err:
        raise ScanError(f"{FIXTURES}/{entry.name}: {err}") from err
    if stat.S_ISLNK(info.st_mode):
        raise ScanError(f"{FIXTURES}/{entry.name}: fixture must not be a symlink")
    if not stat.S_ISREG(info.st_mode):
        raise ScanError(f"{FIXTURES}/{entry.name}: not a regular file")
    return True


def list_fixture_names(root):
    """List sorted Go/Python fixtures in FIXTURES under entry and type bounds."""
    resolved_root = pathlib.Path(root).resolve()
    fixtures_dir = resolve_fixtures_dir(resolved_root)
    if fixtures_dir is None:
        return []
    limit_msg = f"{FIXTURES}: exceeds {MAX_FIXTURE_DIR_ENTRIES} directory entries"
    names = []
    try:
        with os.scandir(fixtures_dir) as entries:
            for count in range(1, MAX_FIXTURE_DIR_ENTRIES + 2):
                entry = next(entries, None)
                if entry is None:
                    break
                if count > MAX_FIXTURE_DIR_ENTRIES:
                    raise ScanError(limit_msg)
                if is_fixture_entry(entry):
                    names.append(f"{FIXTURES}/{entry.name}")
    except OSError as err:
        raise ScanError(f"cannot list {FIXTURES}: {err}") from err
    return sorted(names)


def fixture_paths(root):
    """Return sorted Go and Python fixtures; require 1..MAX_FIXTURES."""
    files = list_fixture_names(root)
    if not files or len(files) > MAX_FIXTURES:
        raise ScanError(
            f"{FIXTURES}: {len(files)} fixtures, expected 1 to {MAX_FIXTURES}"
        )
    return files


def read_fixture(root, name, ids, seen):
    """Read one fixture with a byte bound and record its ruleid and ok annotations."""
    path = root / name
    try:
        text = read_bounded_text(path, MAX_CONFIG_BYTES)
    except BoundedReadError as err:
        raise ScanError(f"cannot read fixture {name}: {err}") from err
    suffix = pathlib.PurePosixPath(name).suffix
    header = FIXTURE_HEADERS[suffix]
    if not text.startswith(header):
        raise ScanError(f"{path.name}: does not start with {header.strip()!r}")
    for kind, rule in ANNOTATION_RES[suffix].findall(text):
        if rule not in ids:
            raise ScanError(f"{path.name}: annotation names unknown rule '{rule}'")
        seen[kind].add(rule)


def check_fixtures(root, names, ids):
    """Verify every fixture's leading build constraint and two-way rule coverage."""
    seen = {"ruleid": set(), "ok": set()}
    for name in names:
        read_fixture(root, name, ids, seen)
    for kind, covered in sorted(seen.items()):
        missing = sorted(ids - covered)
        if missing:
            raise ScanError(
                f"no `{kind}:` fixture line for rule(s): {', '.join(missing)}"
            )


def self_test(semgrep, names, ids):
    """Replay every rule fixture; a fixture that does not pass is a ScanError."""
    for name in names:
        result = semgrep(["scan", "--test", "--config", RULES, name, *SEMGREP_FLAGS])
        if result.returncode != 0 or "All tests passed" not in result.stdout:
            sys.stderr.write(result.stdout[-4000:] + result.stderr[-4000:])
            raise ScanError(f"fixture {name} did not pass (exit {result.returncode})")
    print(
        f"Semgrep self-test: {len(names)} fixtures passed, {len(ids)} rules covered both ways"
    )


class BoundedReadError(OSError):
    """Raised when a bounded regular-file read is refused."""


def _read_regular_fd(fd, path, limit, before):
    """Verify fd is a regular file within limit and read at most limit + 1 bytes."""
    info = os.fstat(fd)
    if not stat.S_ISREG(info.st_mode):
        raise BoundedReadError(f"{path}: not a regular file")
    if before is not None and not os.path.samestat(before, info):
        raise BoundedReadError(f"{path}: file changed before open")
    if info.st_size > limit:
        raise BoundedReadError(f"{path}: size {info.st_size} exceeds {limit} bytes")
    chunks = []
    remaining = limit + 1
    for _ in range(limit + 2):
        if remaining <= 0:
            break
        chunk = os.read(fd, min(remaining, READ_CHUNK_BYTES))
        if not chunk:
            break
        chunks.append(chunk)
        remaining -= len(chunk)
    return b"".join(chunks)


def read_bounded_bytes(path, limit):
    """Refuse symlinks and read at most limit bytes from a verified regular file.

    O_NONBLOCK, wherever it exists, keeps the open of a FIFO from blocking, also when
    O_NOFOLLOW is missing and the lstat check runs before the open.
    """
    if limit < 0:
        raise BoundedReadError(f"{path}: negative byte limit {limit}")
    flags = os.O_RDONLY | getattr(os, "O_BINARY", 0) | getattr(os, "O_NONBLOCK", 0)
    before = None
    try:
        if hasattr(os, "O_NOFOLLOW"):
            flags |= os.O_NOFOLLOW
        else:
            before = os.lstat(path)
            if not stat.S_ISREG(before.st_mode):
                raise BoundedReadError(f"{path}: not a regular file")
        fd = os.open(path, flags)
        try:
            data = _read_regular_fd(fd, path, limit, before)
        finally:
            os.close(fd)
    except BoundedReadError:
        raise
    except OSError as err:
        raise BoundedReadError(f"{path}: {err}") from err
    if len(data) > limit:
        raise BoundedReadError(f"{path}: content exceeds {limit} bytes")
    return data


def read_bounded_text(path, limit):
    """Read regular UTF-8 text file path up to limit bytes, or raise BoundedReadError."""
    try:
        return (
            read_bounded_bytes(path, limit)
            .decode("utf-8")
            .replace("\r\n", "\n")
            .replace("\r", "\n")
        )
    except UnicodeDecodeError as err:
        raise BoundedReadError(f"{path}: {err}") from err


def collect_nul_names(carry, names):
    """Extract NUL-terminated UTF-8 names from carry into names, refusing above cap."""
    pos = 0
    for _ in range(len(carry) + 1):
        nul = carry.find(b"\0", pos)
        if nul < 0:
            break
        raw = carry[pos:nul]
        pos = nul + 1
        if len(names) >= MAX_LISTED_RECORDS:
            raise ScanError(
                f"git ls-files exceeded the raw listing bound of {MAX_LISTED_RECORDS} records"
            )
        try:
            names.append(raw.decode("utf-8"))
        except UnicodeDecodeError as err:
            raise ScanError(f"git ls-files returned non-UTF-8 path: {err}") from err
    return carry[pos:]


def require_process_groups():
    """Refuse Git target discovery when run_bounded.GROUP is false."""
    if not run_bounded.GROUP:
        raise ScanError(
            "the git listing deadline needs process groups "
            "(for example on Windows, where run_bounded.GROUP is false)"
        )


def git_environment(git, root):
    """Return the inherited environment without Git's repository-local variables."""
    require_process_groups()
    try:
        result = subprocess.run(  # nosec B603  # fixed git rev-parse argv, no shell; executable is checked
            ["git", "rev-parse", "--local-env-vars"],
            executable=git,
            cwd=root,
            env=os.environ.copy(),
            capture_output=True,
            text=True,
            timeout=TIMEOUT_SECONDS,
            check=False,
        )
    except (OSError, subprocess.TimeoutExpired) as err:
        raise ScanError(f"git environment listing did not complete: {err}") from err
    names = result.stdout.splitlines()
    if result.returncode != 0 or not names or any(not name for name in names):
        raise ScanError(
            "git rev-parse --local-env-vars failed or returned no variables"
        )
    return {name: value for name, value in os.environ.items() if name not in set(names)}


def start_git_ls_files(git, git_env, root):
    """Start bounded git ls-files for tracked and untracked Go/Python files."""
    try:
        return subprocess.Popen(  # nosec B603  # fixed git ls-files argv, no shell; executable is checked
            [
                "git",
                "ls-files",
                "-z",
                "--cached",
                "--others",
                "--exclude-standard",
                "--",
                "*.go",
                "*.py",
            ],
            executable=git,
            cwd=root,
            env=git_env,
            stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            start_new_session=run_bounded.GROUP,
        )
    except OSError as err:
        raise ScanError(f"git did not complete: {err}") from err


def read_git_stdout(stream):
    """Read Git's NUL-terminated paths with raw byte and record bounds."""
    names = []
    carry = b""
    total_bytes = 0
    for _ in range(MAX_LISTED_BYTES + 2):
        chunk = stream.read(READ_CHUNK_BYTES)
        if not chunk:
            break
        total_bytes += len(chunk)
        if total_bytes > MAX_LISTED_BYTES:
            raise ScanError(
                f"git ls-files exceeded the raw listing bound of {MAX_LISTED_BYTES} bytes"
            )
        carry = collect_nul_names(carry + chunk, names)
    if carry:
        raise ScanError("git ls-files output was not NUL-terminated")
    return names


def drain_git_stderr(proc, excerpt, failures):
    """Drain stderr in one reader, retaining only an excerpt and killing Git past the cap."""
    total_bytes = 0
    try:
        with proc.stderr as stream:
            for _ in range(MAX_GIT_STDERR_BYTES + 2):
                chunk = stream.read(READ_CHUNK_BYTES)
                if not chunk:
                    return
                total_bytes += len(chunk)
                if total_bytes > MAX_GIT_STDERR_BYTES:
                    raise ScanError(f"stderr exceeds {MAX_GIT_STDERR_BYTES} bytes")
                excerpt.extend(chunk[: GIT_STDERR_EXCERPT_BYTES - len(excerpt)])
    except (OSError, ScanError) as err:
        failures.append(err)
        run_bounded.stop(proc, KILL_SIGNAL)


def finish_git_listing(proc, reader, deadline):
    """Stop Git and join its stderr reader within the original deadline.

    A descendant that keeps stderr open past the deadline keeps the reader alive after
    Git itself has exited, so the process group is stopped again before the timeout is
    raised, whatever Git's exit status.
    """
    if proc.returncode is None:
        run_bounded.stop(proc, KILL_SIGNAL)
    proc.stdout.close()
    reader.join(max(0.0, deadline - time.monotonic()))
    proc.wait(timeout=max(0.0, deadline - time.monotonic()))
    if reader.is_alive():
        run_bounded.stop(proc, KILL_SIGNAL)
        raise ScanError(f"git ls-files timed out after {TIMEOUT_SECONDS}s")


def list_git_targets(root, git=None, git_env=None):
    """Read both Git pipes under one deadline, refusing incomplete discovery."""
    require_process_groups()
    if git is None:
        git = resolve_git()
    if git_env is None:
        git_env = git_environment(git, root)
    deadline = time.monotonic() + TIMEOUT_SECONDS
    timed_out = threading.Event()
    proc = start_git_ls_files(git, git_env, root)

    def on_timeout():
        """Mark timeout and kill Git to unblock the pipe readers."""
        timed_out.set()
        run_bounded.stop(proc, KILL_SIGNAL)

    timer = threading.Timer(max(0.0, deadline - time.monotonic()), on_timeout)
    excerpt = bytearray()
    failures = []
    reader = threading.Thread(
        target=drain_git_stderr, args=(proc, excerpt, failures), daemon=True
    )
    timer.start()
    reader.start()
    try:
        try:
            names = read_git_stdout(proc.stdout)
            proc.wait(timeout=max(0.0, deadline - time.monotonic()))
        finally:
            finish_git_listing(proc, reader, deadline)
    except subprocess.TimeoutExpired as err:
        raise ScanError(f"git ls-files timed out after {TIMEOUT_SECONDS}s") from err
    except OSError as err:
        raise ScanError(f"git ls-files failed: {err}") from err
    finally:
        timer.cancel()
    if timed_out.is_set():
        raise ScanError(f"git ls-files timed out after {TIMEOUT_SECONDS}s")
    if failures:
        raise ScanError(f"git ls-files failed: {failures[0]}") from failures[0]
    if proc.returncode != 0 or excerpt:
        message = format_message(excerpt.decode("utf-8", errors="replace"))
        raise ScanError(f"git ls-files failed (exit {proc.returncode}): {message}")
    return names


def has_symlink_component(resolved_root, name):
    """Report whether name is non-relative or traverses a symlink under resolved_root."""
    if name.startswith("/"):
        return True
    current = resolved_root
    for part in pathlib.PurePosixPath(name).parts:
        if part in ("", ".", ".."):
            return True
        current = current / part
        try:
            if stat.S_ISLNK(os.lstat(current).st_mode):
                return True
        except FileNotFoundError, NotADirectoryError:
            return False
        except OSError as err:
            raise ScanError(f"cannot stat target {name}: {err}") from err
    return False


def inspect_target(resolved_root, name):
    """Classify repo-relative name under resolved_root as 'bad', 'keep', or 'skip'."""
    candidate = resolved_root / name
    try:
        info = os.lstat(candidate)
    except FileNotFoundError, NotADirectoryError:
        info = None
    except OSError as err:
        raise ScanError(f"cannot stat target {name}: {err}") from err
    try:
        resolved = candidate.resolve()
    except OSError as err:
        raise ScanError(f"cannot resolve target {name}: {err}") from err
    if (
        has_symlink_component(resolved_root, name)
        or (info is not None and stat.S_ISLNK(info.st_mode))
        or resolved == resolved_root
        or not resolved.is_relative_to(resolved_root)
    ):
        return "bad"
    if info is not None and stat.S_ISREG(info.st_mode):
        return "keep"
    return "skip"


def targets(root, allow_empty=False, git=None, git_env=None):
    """Tracked and untracked Go/Python files still on disk, with fixtures left out."""
    resolved_root = pathlib.Path(root).resolve()
    listed = sorted(set(list_git_targets(resolved_root, git, git_env)))
    bad = []
    names = []
    for name in listed:
        if not name or name.startswith(FIXTURES + "/"):
            continue
        kind = inspect_target(resolved_root, name)
        if kind == "bad":
            bad.append(name)
        elif kind == "keep":
            names.append(name)
    if bad:
        raise ScanError(
            f"refused {len(bad)} symlink or outside-root target(s): {bad[:10]}"
        )
    if (not names and not allow_empty) or len(names) > MAX_TARGETS:
        raise ScanError(f"{len(names)} files to scan, expected 1 to {MAX_TARGETS}")
    return names


def is_config_input(name):
    """Report whether name is the rules file or a rule fixture."""
    return name == RULES or name.startswith(FIXTURES + "/")


def beneath_supported():
    """Report whether os.open takes dir_fd and O_DIRECTORY and O_NOFOLLOW exist (not on Windows)."""
    return (
        os.open in os.supports_dir_fd
        and hasattr(os, "O_DIRECTORY")
        and hasattr(os, "O_NOFOLLOW")
    )


def plain_parts(name):
    """Split a repository-relative name, refusing an absolute name and empty, . or .. parts."""
    parts = name.split("/")
    if name.startswith("/") or any(part in ("", ".", "..") for part in parts):
        raise BoundedReadError(f"{name}: not a plain relative path")
    return parts


def read_beneath(root, name, limit):
    """Read name below root one component at a time without following any symlink.

    root opens as a directory, each parent with O_DIRECTORY | O_NOFOLLOW relative to the
    one before, and the file with O_NOFOLLOW | O_NONBLOCK, so a parent directory replaced
    by a symlink after discovery is refused instead of read outside root.
    """
    parts = plain_parts(name)
    path = root / name
    flags = os.O_RDONLY | os.O_DIRECTORY
    dir_fds = []
    try:
        dir_fds.append(os.open(root, flags))
        for part in parts[:-1]:
            dir_fds.append(os.open(part, flags | os.O_NOFOLLOW, dir_fd=dir_fds[-1]))
        fd = os.open(
            parts[-1], os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW, dir_fd=dir_fds[-1]
        )
        try:
            data = _read_regular_fd(fd, path, limit, None)
        finally:
            os.close(fd)
    except BoundedReadError:
        raise
    except OSError as err:
        raise BoundedReadError(f"{path}: {err}") from err
    finally:
        for dir_fd in dir_fds:
            os.close(dir_fd)
    if len(data) > limit:
        raise BoundedReadError(f"{path}: content exceeds {limit} bytes")
    return data


def require_beneath():
    """Refuse a host whose os.open cannot read below the root without following symlinks."""
    if not beneath_supported():
        raise ScanError(
            "snapshot reads need os.open with dir_fd, O_DIRECTORY and O_NOFOLLOW, "
            "so that no parent symlink is followed; this host lacks them"
        )


def read_scan_input(root, name):
    """Read a rule configuration, fixture, or Go target using its byte limit.

    The read walks name below root and follows no symlink in any component. A host
    without that support is refused (require_beneath runs before the first snapshot
    read), so no read falls back to a path that follows a parent symlink.
    """
    limit = MAX_CONFIG_BYTES if is_config_input(name) else MAX_TARGET_BYTES
    if not beneath_supported():
        raise BoundedReadError(f"{name}: os.open takes no dir_fd here")
    return read_beneath(root, name, limit)


def write_snapshot(root, snapshot, names):
    """Copy scan inputs and return the SHA-256 digest of each copy."""
    digests = {}
    for name in (RULES, *names):
        try:
            raw = read_scan_input(root, name)
        except BoundedReadError as err:
            raise ScanError(f"cannot read target {name}: {err}") from err
        path = snapshot / name
        try:
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(raw)
        except OSError as err:
            raise ScanError(f"cannot snapshot {name}: {err}") from err
        digests[name] = hashlib.sha256(raw).digest()
    return digests


def changed_targets(root, before):
    """Return sorted snapshot input paths whose live bytes changed or vanished."""
    changed = []
    for name, digest in before.items():
        try:
            raw = read_scan_input(root, name)
        except BoundedReadError:
            changed.append(name)
            continue
        if hashlib.sha256(raw).digest() != digest:
            changed.append(name)
    return sorted(changed)


def snapshot_fingerprint(digests):
    """Hash sorted UTF-8 paths, each followed by NUL and its fixed-width digest."""
    fingerprint = hashlib.sha256()
    for name, digest in sorted(digests.items()):
        fingerprint.update(name.encode("utf-8") + b"\0" + digest)
    return fingerprint.hexdigest()[:12]


def format_message(message):
    """Escape control characters in a finding message and cut past MAX_MESSAGE_CHARS."""
    escaped = (
        str(message)[: MAX_MESSAGE_CHARS + 1].encode("unicode_escape").decode("ascii")
    )
    if len(escaped) > MAX_MESSAGE_CHARS:
        keep = MAX_MESSAGE_CHARS - len(TRUNCATED_MARKER)
        return f"{escaped[:keep]}{TRUNCATED_MARKER}"
    return escaped


def report_findings(report):
    """Print findings and errors from Semgrep's JSON report, raising ScanError if any exist."""
    results = report.get("results", [])
    errors = report.get("errors", [])
    for finding in results:
        message = format_message(finding.get("extra", {}).get("message", ""))
        print(
            f"{finding['path']}:{finding['start']['line']}: {finding['check_id']}: "
            f"{message}",
            file=sys.stderr,
        )
    for error in errors:
        print(
            f"semgrep error: {error.get('type')}: {format_message(error.get('message', ''))}",
            file=sys.stderr,
        )
    if results or errors:
        raise ScanError(f"{len(results)} finding(s), {len(errors)} error(s)")


def argv_bytes(args):
    """Return the UTF-8 byte count plus terminator byte for each argument."""
    return sum(len(arg.encode("utf-8")) + 1 for arg in args)


def batch_cap_error():
    """Return the ScanError for more than MAX_SCAN_BATCHES batches, naming both bounds."""
    return ScanError(
        f"targets exceed {MAX_SCAN_BATCHES} scan batches "
        f"at {ARGV_BUDGET_BYTES} argv bytes per batch"
    )


def plan_scan_batches(target_names, runner_prefix=()):
    """Split target_names into <= MAX_SCAN_BATCHES batches within ARGV_BUDGET_BYTES."""
    base_bytes = argv_bytes([*runner_prefix, *SCAN_PREFIX_ARGS])
    batches = []
    current = []
    current_bytes = base_bytes
    for name in target_names:
        item_bytes = len(name.encode("utf-8")) + 1
        if base_bytes + item_bytes > ARGV_BUDGET_BYTES:
            raise ScanError(
                f"target exceeds {ARGV_BUDGET_BYTES} argv bytes "
                f"(max {MAX_SCAN_BATCHES} batches): {name[:80]}"
            )
        if current and current_bytes + item_bytes > ARGV_BUDGET_BYTES:
            if len(batches) + 1 >= MAX_SCAN_BATCHES:
                raise batch_cap_error()
            batches.append(current)
            current = [name]
            current_bytes = base_bytes + item_bytes
        else:
            current.append(name)
            current_bytes += item_bytes
    if current:
        batches.append(current)
    return batches


def parse_batch_report(result):
    """Decode one batch's JSON stdout, raising ScanError if missing or malformed."""
    try:
        report = json.loads(result.stdout)
    except json.JSONDecodeError as err:
        sys.stderr.write(result.stderr[-4000:])
        raise ScanError(f"no JSON report (exit {result.returncode}): {err}") from err
    if not isinstance(report, dict):
        raise ScanError(f"no JSON report (exit {result.returncode}): expected object")
    return report


def report_list(report, field):
    """Return a batch report's list field (absent: empty); any other JSON value is a ScanError.

    A report with "results": false and exit 0 would otherwise merge as zero findings.
    """
    value = report.get(field, [])
    if not isinstance(value, list):
        raise ScanError(
            f"batch report field {field} is {type(value).__name__}, expected a list"
        )
    return value


def merge_batch_reports(batch_runs):
    """Merge (report, returncode) pairs into one report and first failing status."""
    merged = {"results": [], "errors": [], "paths": {"scanned": []}}
    nonzero_rc = 0
    for report, returncode in batch_runs:
        merged["results"].extend(report_list(report, "results"))
        merged["errors"].extend(report_list(report, "errors"))
        paths = report.get("paths") or {}
        merged["paths"]["scanned"].extend(paths.get("scanned") or [])
        if nonzero_rc == 0 and returncode != 0:
            nonzero_rc = returncode
    return merged, nonzero_rc


def split_refused_batch(pending, batch, done, err):
    """Put both halves of a batch refused with E2BIG at the front of pending, order kept.

    done batches ran already; the halves must keep done + pending within MAX_SCAN_BATCHES.
    A single target that the host still refuses cannot be split.
    """
    if len(batch) < 2:
        raise ScanError(
            f"target refused with E2BIG even alone: {batch[0][:80]}"
        ) from err
    if done + len(pending) + 2 > MAX_SCAN_BATCHES:
        raise batch_cap_error() from err
    half = len(batch) // 2
    pending[:0] = [batch[:half], batch[half:]]


def run_scan_batches(semgrep, target_names):
    """Scan target batches under one TIMEOUT_SECONDS deadline and merge reports.

    A batch the host refuses with E2BIG (ArgvTooLong) is split in two and retried, with
    at most MAX_SCAN_BATCHES batches in all; every launch gets the time left of the
    shared deadline.
    """
    prefix = getattr(semgrep, "prefix", ["semgrep"])
    pending = plan_scan_batches(target_names, prefix)
    deadline = time.monotonic() + TIMEOUT_SECONDS
    batch_runs = []
    for _ in range(2 * MAX_SCAN_BATCHES):
        if not pending:
            break
        batch = pending.pop(0)
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise ScanError(f"semgrep scan timed out after {TIMEOUT_SECONDS}s")
        try:
            result = semgrep([*SCAN_PREFIX_ARGS, *batch], timeout=remaining)
        except ArgvTooLong as err:
            split_refused_batch(pending, batch, len(batch_runs), err)
            continue
        batch_runs.append((parse_batch_report(result), result.returncode))
    if pending:
        raise batch_cap_error()
    return merge_batch_reports(batch_runs)


def check_scan_report(report, names, returncode=0):
    """Require a clean JSON report covering every snapshot target."""
    report_findings(report)
    scanned = set(report.get("paths", {}).get("scanned", []))
    if scanned != set(names):
        skipped = sorted(set(names) - scanned)[:10]
        raise ScanError(
            f"report scanned {len(scanned)} of {len(names)} files; not scanned: {skipped}"
        )
    if returncode != 0:
        raise ScanError(f"semgrep exited {returncode} with a clean report")


def check_target_set(root, names, git, git_env):
    """Require the live target set to match the set selected for the snapshot."""
    current = set(targets(root, allow_empty=True, git=git, git_env=git_env))
    expected = set(names)
    added = sorted(current - expected)
    removed = sorted(expected - current)
    if added or removed:
        paths = (added + removed)[:10]
        raise ScanError(
            f"target set changed during the scan: {len(added)} added, "
            f"{len(removed)} removed: {paths}"
        )


def check_fixture_set(root, names):
    """Require the live Go/Python fixture names to match the snapshot fixture names."""
    current_names = list_fixture_names(root)
    added = sorted(set(current_names) - set(names))
    removed = sorted(set(names) - set(current_names))
    if added or removed:
        raise ScanError(
            f"fixture set changed during the scan: {len(added)} added, "
            f"{len(removed)} removed: {(added + removed)[:10]}"
        )


def prepare_snapshot(root, snapshot, git, git_env):
    """Copy rules, fixtures and targets into snapshot and validate rule coverage."""
    require_beneath()
    fixture_names = fixture_paths(root)
    target_names = targets(root, git=git, git_env=git_env)
    before = write_snapshot(root, snapshot, [*fixture_names, *target_names])
    ids = rule_ids(snapshot)
    check_fixtures(snapshot, fixture_names, ids)
    return ids, fixture_names, target_names, before


def scan(runner_factory, root, git, git_env, on_ready=None):
    """Replay fixtures and scan Go/Python targets in one snapshot, then re-check inputs."""
    with tempfile.TemporaryDirectory(prefix="semgrep-snapshot-") as directory:
        snapshot = pathlib.Path(directory)
        ids, fixture_names, target_names, before = prepare_snapshot(
            root, snapshot, git, git_env
        )
        semgrep = runner_factory(snapshot)
        if on_ready is not None:
            on_ready(semgrep)
        self_test(semgrep, fixture_names, ids)
        merged_report, returncode = run_scan_batches(semgrep, target_names)
        check_scan_report(merged_report, target_names, returncode)
    fingerprint = snapshot_fingerprint(before)
    changed = changed_targets(root, before)
    if changed:
        raise ScanError(
            f"target contents changed during the scan ({len(changed)}): {changed[:10]}"
        )
    check_target_set(root, target_names, git, git_env)
    check_fixture_set(root, fixture_names)
    print(
        f"Semgrep: {len(target_names)} files scanned (snapshot sha256:{fingerprint}), 0 findings"
    )


def image_scan(docker, image, root, git, git_env):
    """Check the image pin and docker binary, then replay the fixtures and scan inside the pinned image."""
    if not IMAGE_RE.match(image):
        raise ScanError(f"image '{image}' is not pinned as NAME:TAG@sha256:DIGEST")
    resolved_docker = resolve_docker(docker)
    git = resolve_git()
    git_env = git_environment(git, root)

    def runner_factory(snapshot):
        """Create the pinned image runner mounting snapshot while running docker in root."""
        return image_runner(resolved_docker, image, root, snapshot)

    scan(runner_factory, root, git, git_env)


def report_native_version(binary, semgrep, root):
    """Print the local Semgrep version and warn when it differs from the CI pin."""
    version = native_version(semgrep)
    print(f"Semgrep native: {binary} version {version}; CI runs the pinned image")
    pin = ci_pin(root)
    if pin is None:
        print("CI pin unknown", file=sys.stderr)
    elif version != pin:
        print(
            f"Semgrep native version {version} differs from the CI pin {pin}; "
            "the CI scan decides",
            file=sys.stderr,
        )


def native_scan(name, root, git, git_env):
    """Resolve the local binary, then replay the fixtures and scan with state in a temporary directory."""
    try:
        binary = which_absolute(name)
    except OSError as err:
        raise ScanError(f"--semgrep '{name}' lookup failed: {err}") from err
    if binary is None:
        raise ScanError(f"--semgrep '{name}' is not an executable file")
    git = resolve_git()
    git_env = git_environment(git, root)
    with tempfile.TemporaryDirectory(prefix="semgrep-state-") as state:
        runner_factory = partial(native_runner, binary, state=state)
        on_ready = partial(report_native_version, binary, root=root)
        scan(runner_factory, root, git, git_env, on_ready=on_ready)


def ci_pin(root):
    """Read the Semgrep image tag as data, never as shell input."""
    try:
        lines = read_bounded_text(
            root / "tools/ci/tool-versions.env", MAX_CONFIG_BYTES
        ).splitlines()[:256]
    except OSError, UnicodeError:
        return None
    for line in lines:
        if line.startswith("SEMGREP_IMAGE="):
            match = re.fullmatch(
                r"SEMGREP_IMAGE=[^\s:]+:([A-Za-z0-9._-]+)@sha256:[0-9a-f]{64}", line
            )
            return match.group(1) if match else None
    return None


def main():
    """Parse the mode flags, run the scan and return the exit status."""
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument(
        "--image", help="Semgrep image pinned by digest (CI, hosts with docker)"
    )
    mode.add_argument(
        "--semgrep",
        help="Semgrep binary run directly (hosts without docker, lane sandboxes)",
    )
    parser.add_argument("--docker", default="docker")
    parser.add_argument("--root", default=".")
    args = parser.parse_args()
    try:
        root = checked_root(args.root)
        if args.image is not None:
            image_scan(args.docker, args.image, root, None, None)
        else:
            native_scan(args.semgrep, root, None, None)
    except ScanError as err:
        print(f"Semgrep scan failed: {err}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
