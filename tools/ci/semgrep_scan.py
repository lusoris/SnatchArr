"""Run the repository's Semgrep rules in a digest-pinned image, fixtures first.

Each rule in .semgrep.yml needs a Go or Python fixture in
tools/ci/semgrep/testdata/ with at least one `ruleid:` line it must report and
one `ok:` line it must not. Every Go fixture starts with the
`//go:build semgrep_fixture` constraint and every Python fixture with
`# semgrep_fixture: parsed by Semgrep only, never imported or run`, so no Go
build, vet or gosec run loads a Go fixture and nothing imports or runs a Python
fixture. Semgrep's test mode replays every fixture; only when all pass is the
scan of the tracked Go and Python files trusted. The scan fails on any finding,
on any Semgrep error, and when the report does not list exactly the files that
were passed.

Copied from tekmora/discord-bot tools/ci/semgrep_scan.py (EUPL-1.2, same author)
at commit 70642249adc9d99375b707cebe0eb756970905cc. Changed here: this paragraph,
the --docker and --root checks, Python fixtures and targets, and exe_lookup.

`--docker` must be the name docker, found on PATH, or an absolute path to an executable file
named docker; `--root` must resolve to an existing directory. Anything else is refused before
any process starts, and every child runs with a literal argv[0] (docker or git). A PATH match
is made absolute against the caller's directory without collapsing `..`, so the file found is
the file that runs, even though docker runs with --root as its working directory.

Usage: python3 -I tools/ci/semgrep_scan.py --image NAME:TAG@sha256:DIGEST
"""

import argparse
import json
import os
import pathlib
import re
import subprocess
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

from exe_lookup import which_absolute

RULES = ".semgrep.yml"
FIXTURES = "tools/ci/semgrep/testdata"
FIXTURE_HEADERS = {
    ".go": "//go:build semgrep_fixture\n",
    ".py": "# semgrep_fixture: parsed by Semgrep only, never imported or run\n",
}
MAX_FIXTURES = 64
MAX_TARGETS = 4096
TIMEOUT_SECONDS = 600
IMAGE_RE = re.compile(r"^[a-z0-9./-]+:[A-Za-z0-9._-]+@sha256:[0-9a-f]{64}$")
RULE_ID_RE = re.compile(r"^  - id: ([a-z0-9-]+)$", re.MULTILINE)
ANNOTATION_RES = {
    ".go": re.compile(r"//\s*(ruleid|ok):\s*([a-z0-9-]+)\s*$", re.MULTILINE),
    ".py": re.compile(r"#\s*(ruleid|ok):\s*([a-z0-9-]+)\s*$", re.MULTILINE),
}
SEMGREP_FLAGS = ["--metrics=off", "--disable-version-check", "--oss-only", "--jobs", "1"]
ALLOWED_DOCKER = ("docker",)


class ScanError(Exception):
    """A scan that cannot be trusted or that found a violation."""


def resolve_docker(value):
    """Return the executable for --docker: docker on PATH, or an absolute executable docker file."""
    if value in ALLOWED_DOCKER:
        try:
            found = which_absolute(value)
        except OSError as err:
            raise ScanError(f"--docker '{value}' lookup failed: {err}") from err
        if not found:
            raise ScanError(f"--docker '{value}' not found on PATH")
        return found
    path = pathlib.Path(value)
    try:
        usable = (path.is_absolute() and path.name in ALLOWED_DOCKER
                  and path.is_file() and os.access(path, os.X_OK))
    except OSError as err:
        raise ScanError(f"--docker '{value}' cannot be checked: {err}") from err
    if not usable:
        raise ScanError(f"--docker '{value}' must be the name docker or an absolute path to "
                        "an executable file named docker")
    return value


def resolve_git():
    """Return the absolute path of git on PATH, looked up from the caller's directory."""
    try:
        found = which_absolute("git")
    except OSError as err:
        raise ScanError(f"git lookup failed: {err}") from err
    if not found:
        raise ScanError("git not found on PATH")
    return found


def checked_root(value):
    """Return --root resolved, refusing anything that is not an existing directory."""
    try:
        root = pathlib.Path(value).resolve()
        is_dir = root.is_dir()
    except OSError as err:
        raise ScanError(f"--root '{value}' is not a directory: {err}") from err
    if not is_dir:
        raise ScanError(f"--root '{value}' is not a directory")
    return root


def run_docker(docker, args, root):
    """Run docker ARGS in ROOT; DOCKER is the checked executable, argv[0] stays docker."""
    try:
        return subprocess.run(["docker", *args], executable=docker, cwd=root, capture_output=True,  # nosec B603  # fixed docker argv list, no shell; executable is the checked absolute path
                              text=True, timeout=TIMEOUT_SECONDS, check=False)
    except (OSError, subprocess.TimeoutExpired) as err:
        raise ScanError(f"docker did not complete: {err}") from err


def run_git(git, args, root):
    """Run git ARGS in ROOT; GIT is the resolved executable, argv[0] stays git."""
    try:
        return subprocess.run(["git", *args], executable=git, cwd=root, capture_output=True,  # nosec B603  # fixed git argv list, no shell; executable is the checked absolute path
                              text=True, timeout=TIMEOUT_SECONDS, check=False)
    except (OSError, subprocess.TimeoutExpired) as err:
        raise ScanError(f"git did not complete: {err}") from err


def semgrep(docker, image, root, args):
    """Run semgrep ARGS in IMAGE without network, ROOT mounted read-only at /src."""
    docker_args = ["run", "--rm", "--network", "none",
                   "--volume", f"{root}:/src:ro", "--workdir", "/src",
                   "--entrypoint", "semgrep", image, *args]
    return run_docker(docker, docker_args, root)


def rule_ids(root):
    ids = RULE_ID_RE.findall((root / RULES).read_text(encoding="utf-8"))
    if not ids:
        raise ScanError(f"{RULES} declares no rule")
    if len(ids) != len(set(ids)):
        raise ScanError(f"{RULES} declares a rule id twice")
    return set(ids)


def fixtures(root, ids):
    """Verify Go and Python rule fixtures under ROOT and return their repo-relative paths."""
    fixture_dir = root / FIXTURES
    files = sorted([*fixture_dir.glob("*.go"), *fixture_dir.glob("*.py")])
    if not files or len(files) > MAX_FIXTURES:
        raise ScanError(f"{FIXTURES}: {len(files)} fixtures, expected 1 to {MAX_FIXTURES}")
    seen = {"ruleid": set(), "ok": set()}
    for path in files:
        text = path.read_text(encoding="utf-8")
        header = FIXTURE_HEADERS[path.suffix]
        if not text.startswith(header):
            raise ScanError(f"{path.name}: does not start with {header.strip()!r}")
        for kind, rule in ANNOTATION_RES[path.suffix].findall(text):
            if rule not in ids:
                raise ScanError(f"{path.name}: annotation names unknown rule '{rule}'")
            seen[kind].add(rule)
    for kind, covered in sorted(seen.items()):
        missing = sorted(ids - covered)
        if missing:
            raise ScanError(f"no `{kind}:` fixture line for rule(s): {', '.join(missing)}")
    return [path.relative_to(root).as_posix() for path in files]


def self_test(docker, image, root, ids):
    names = fixtures(root, ids)
    for name in names:
        result = semgrep(docker, image, root, ["scan", "--test", "--config", RULES, name, *SEMGREP_FLAGS])
        if result.returncode != 0 or "All tests passed" not in result.stdout:
            sys.stderr.write(result.stdout[-4000:] + result.stderr[-4000:])
            raise ScanError(f"fixture {name} did not pass (exit {result.returncode})")
    print(f"Semgrep self-test: {len(names)} fixtures passed, {len(ids)} rules covered both ways")


def targets(git, root):
    """Return tracked Go and Python files under ROOT, fixtures excluded, refusing none or too many."""
    listed = run_git(git, ["ls-files", "-z", "--", "*.go", "*.py"], root)
    if listed.returncode != 0:
        raise ScanError(f"git ls-files failed: {listed.stderr.strip()}")
    names = [n for n in listed.stdout.split("\0") if n and not n.startswith(FIXTURES + "/")]
    if not names or len(names) > MAX_TARGETS:
        raise ScanError(f"{len(names)} files to scan, expected 1 to {MAX_TARGETS}")
    return names


def scan(docker, git, image, root):
    """Scan tracked Go and Python files under ROOT in IMAGE; raise ScanError unless clean."""
    names = targets(git, root)
    result = semgrep(docker, image, root,
                     ["scan", "--config", RULES, "--error", "--strict", "--json", *SEMGREP_FLAGS, "--", *names])
    try:
        report = json.loads(result.stdout)
    except json.JSONDecodeError as err:
        sys.stderr.write(result.stderr[-4000:])
        raise ScanError(f"no JSON report (exit {result.returncode}): {err}") from err
    for finding in report.get("results", []):
        print(f"{finding['path']}:{finding['start']['line']}: {finding['check_id']}: "
              f"{finding['extra']['message']}", file=sys.stderr)
    for error in report.get("errors", []):
        print(f"semgrep error: {error.get('type')}: {error.get('message')}", file=sys.stderr)
    scanned = set(report.get("paths", {}).get("scanned", []))
    if report.get("results") or report.get("errors"):
        raise ScanError(f"{len(report.get('results', []))} finding(s), {len(report.get('errors', []))} error(s)")
    if scanned != set(names):
        skipped = sorted(set(names) - scanned)[:10]
        raise ScanError(f"report scanned {len(scanned)} of {len(names)} files; not scanned: {skipped}")
    if result.returncode != 0:
        raise ScanError(f"semgrep exited {result.returncode} with a clean report")
    print(f"Semgrep: {len(names)} files scanned, 0 findings")


def main():
    """Check the arguments, replay the fixtures, then scan; return the exit status."""
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--image", required=True, help="Semgrep image pinned by digest")
    parser.add_argument("--docker", default="docker")
    parser.add_argument("--root", default=".")
    args = parser.parse_args()
    try:
        if not IMAGE_RE.match(args.image):
            raise ScanError(f"image '{args.image}' is not pinned as NAME:TAG@sha256:DIGEST")
        root = checked_root(args.root)
        docker = resolve_docker(args.docker)
        git = resolve_git()
        ids = rule_ids(root)
        self_test(docker, args.image, root, ids)
        scan(docker, git, args.image, root)
    except ScanError as err:
        print(f"Semgrep scan failed: {err}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
