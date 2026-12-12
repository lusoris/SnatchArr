# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Generate a GitHub Dependency Graph snapshot from web/pnpm-lock.yaml using Trivy.

pnpm 12 writes a two-document lockfile when packageManager is pinned: document 1 is
the boot document (pnpm@12.14.0 and @pnpm/exe.*), while document 2 contains the
project dependencies. GitHub's dependency graph reader parses only the first YAML
document, leaving all 442 project packages invisible to Dependabot.

Trivy fs --format github resolves the full second document when run with
--include-dev-deps and --scanners license.

A planted case runs first: a synthetic package with a lockfile holding only the
boot document must be refused by the dependency check before the real scan is
performed. If the check accepts the planted case, this script exits with status 2
("check not proven").

The check verifies that:
1. The snapshot contains a manifest for pnpm-lock.yaml.
2. Every direct dependency and devDependency from web/package.json appears in the
   resolved package_url purls (pkg:npm/<urlencoded name>@ver).

On success, the manifest key and source_location are rewritten to web/pnpm-lock.yaml
so the dependency graph shows the repository path, the snapshot is written to --out,
and package counts are printed.

The Docker binary is resolved by fixed name on PATH or as an executable /.../docker
file; alternate executable names previously passed to --docker must migrate to
'docker' on PATH or an executable /.../docker path. Validated GitHub workflow
metadata reaches the container through the Docker client's environment rather than
command-line arguments.

The --ref value must start with refs/ and be accepted by the installed
`git check-ref-format`, so git must be on PATH.

Usage:
    python3 -I tools/ci/dependency_snapshot.py --trivy IMAGE:TAG@sha256:DIGEST --out PATH
"""

import argparse
import io
import json
import os
import pathlib
import re
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
import urllib.parse
from collections.abc import Callable
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

import exe_lookup
from exe_lookup import which_absolute

ALLOWED_DOCKER = ("docker",)
IMAGE_RE = re.compile(r"^[a-z0-9./-]+:[A-Za-z0-9._-]+@sha256:[0-9a-f]{64}$")
SHA_RE = re.compile(r"^[0-9a-f]{40}$")
GIT_REF_TIMEOUT_SECONDS = 5.0
RUN_ID_RE = re.compile(r"^[0-9]{1,20}$")
JOB_RE = re.compile(r"^[A-Za-z_][A-Za-z0-9_-]{0,99}$")
# Workflow display names: 1-128 characters, each a Unicode word character, space or . ( ) / : -
# (the same class at every position). Controls, shell metacharacters and other whitespace are refused.
WORKFLOW_RE = re.compile(r"[\w .:()/-]{1,128}")
TIMEOUT_SECONDS = 900
DOCKER_LOOKUP_TIMEOUT_SECONDS = 5.0
MAX_REPORT_BYTES = 64 * 1024 * 1024
UNPACK_AND_SCAN = 'mkdir -p /scan && tar -xf - -C /scan && cd /scan && exec trivy "$@"'
BOOT_DOC_LOCKFILE = """lockfileVersion: '9.0'

importers:

  .:
    configDependencies: {}
    packageManagerDependencies:
      pnpm:
        specifier: 12.14.0
        version: 12.14.0

packages:

  '@pnpm/exe.linux-x64@12.14.0':
    resolution: {integrity: sha512-qT+0LqEr2wBVaxcG2T8cX/R8SSRz2Rvpp8nRR4fh8tnGUZRch87gFmsHUAoSQh7w6j1h0qTjrA384j4xi8frvw==}
    cpu: [x64]
    os: [linux]
"""


class ScanError(Exception):
    """A scan that cannot be trusted or that found a violation."""


class CheckNotProvenError(ScanError):
    """A planted check that was accepted instead of being refused."""


def parse_args():
    """Parse command-line flags and environment defaults."""
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument(
        "--trivy", help="Trivy image pinned by digest (NAME:TAG@sha256:DIGEST)"
    )
    parser.add_argument("--out", help="Output file path for the snapshot JSON")
    parser.add_argument(
        "--sha",
        default=os.environ.get("GITHUB_SHA"),
        help="Commit SHA (default: $GITHUB_SHA)",
    )
    parser.add_argument(
        "--ref",
        default=os.environ.get("GITHUB_REF"),
        help="Git ref (default: $GITHUB_REF)",
    )
    parser.add_argument(
        "--workflow",
        default=os.environ.get("GITHUB_WORKFLOW"),
        help="Workflow name or path (default: $GITHUB_WORKFLOW)",
    )
    parser.add_argument(
        "--job",
        default=os.environ.get("GITHUB_JOB"),
        help="Job identifier (default: $GITHUB_JOB)",
    )
    parser.add_argument(
        "--run-id",
        default=os.environ.get("GITHUB_RUN_ID"),
        help="Workflow run ID (default: $GITHUB_RUN_ID)",
    )
    parser.add_argument(
        "--docker",
        default="docker",
        help=(
            "Docker binary: 'docker' (PATH lookup) or an absolute path to an "
            "executable named docker (default: docker)"
        ),
    )
    parser.add_argument("--root", default=".", help="Repository root path (default: .)")
    parser.add_argument(
        "--check-fixture",
        nargs=2,
        metavar=("SNAPSHOT", "PACKAGE_JSON"),
        help="Test check_snapshot on fixture files without running Docker",
    )
    return parser.parse_args()


def lookup_docker(value: str) -> str | None:
    """Read-only filesystem lookup for --docker: PATH search or absolute file check."""
    if value in ALLOWED_DOCKER:
        return which_absolute(value) or None
    p = pathlib.Path(value)
    if (
        os.path.isabs(value)
        and os.path.basename(value) in ALLOWED_DOCKER
        and p.is_file()
        and os.access(p, os.X_OK)
    ):
        return value
    return None


def run_docker_lookup(
    lookup: Callable[[str], str | None],
    value: str,
    results: list[str | None],
    errors: list[OSError | ValueError],
) -> None:
    """Worker: run LOOKUP(VALUE), recording its result or exception; touches nothing else."""
    try:
        results.append(lookup(value))
    except (OSError, ValueError) as err:  # re-raised unchanged by the caller
        errors.append(err)


def resolve_docker(
    value: str,
    lookup: Callable[[str], str | None] = lookup_docker,
    timeout: float = DOCKER_LOOKUP_TIMEOUT_SECONDS,
) -> str:
    """Resolve --docker to an executable docker binary path or raise ScanError.

    The filesystem lookup runs in one daemon thread with a bounded join, so a
    stalled lookup is refused after TIMEOUT seconds, before any Docker process starts.
    """
    deadline = time.monotonic() + timeout
    results: list[str | None] = []
    errors: list[OSError | ValueError] = []
    worker = threading.Thread(
        target=run_docker_lookup,
        args=(lookup, value, results, errors),
        daemon=True,
    )
    worker.start()
    worker.join(timeout=max(0.0, deadline - time.monotonic()))
    if worker.is_alive() or time.monotonic() >= deadline:
        raise ScanError(f"--docker {value!r} lookup exceeded {timeout}s")
    if errors:
        raise errors[0]
    if not results:
        raise ScanError(
            f"internal error: --docker {value!r} lookup ended without a result"
        )
    found = results[0]
    if found:
        return found
    if value in ALLOWED_DOCKER:
        raise ScanError(f"--docker {value!r} not found on PATH")
    raise ScanError(
        f"--docker {value!r} must be 'docker' on PATH or an executable '/.../docker' file"
    )


def git_accepts_ref(ref: str) -> bool:
    """Return True if REF starts with refs/ and git check-ref-format exits 0.

    Exit 1 means a malformed name; any other failure raises ScanError.
    """
    if not ref.startswith("refs/"):
        return False
    try:
        proc = subprocess.run(
            ["git", "check-ref-format", ref],
            executable=exe_lookup.require_absolute("git"),
            stdin=subprocess.DEVNULL,
            capture_output=True,
            timeout=GIT_REF_TIMEOUT_SECONDS,
            check=False,
        )
    except FileNotFoundError as err:
        raise ScanError("git not found on PATH (required to validate --ref)") from err
    except subprocess.TimeoutExpired as err:
        raise ScanError(
            f"git check-ref-format exceeded {GIT_REF_TIMEOUT_SECONDS}s"
        ) from err
    except ValueError:
        return False
    except OSError as err:
        raise ScanError(f"git check-ref-format did not run: {err}") from err
    if proc.returncode == 0:
        return True
    if proc.returncode == 1:
        return False
    detail = proc.stderr.decode("utf-8", "replace").strip()[-200:]
    raise ScanError(f"git check-ref-format exited {proc.returncode}: {detail}")


def checked_sha_and_ref(args) -> tuple[str, str]:
    """Require and validate --sha and --ref values."""
    sha = args.sha
    if not sha:
        raise ScanError("--sha or GITHUB_SHA environment variable is required")
    if not SHA_RE.fullmatch(sha):
        raise ScanError(f"invalid --sha value {sha!r}")
    ref = args.ref
    if not ref:
        raise ScanError("--ref or GITHUB_REF environment variable is required")
    if not git_accepts_ref(ref):
        raise ScanError(f"invalid --ref value {ref!r}")
    return sha, ref


def checked_job_vars(args) -> dict[str, str]:
    """Validate optional workflow metadata flags and map set values to env names."""
    specs = (
        ("GITHUB_WORKFLOW", args.workflow, "--workflow", WORKFLOW_RE),
        ("GITHUB_JOB", args.job, "--job", JOB_RE),
        ("GITHUB_RUN_ID", args.run_id, "--run-id", RUN_ID_RE),
    )
    job_vars: dict[str, str] = {}
    for env_name, val, flag, pattern in specs:
        if not val:
            continue
        if not pattern.fullmatch(val):
            raise ScanError(f"invalid {flag} value {val!r}")
        job_vars[env_name] = val
    return job_vars



def tar_of_files(files_dict):
    """Build an uncompressed tar byte archive from an arcname-to-path mapping."""
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w") as archive:
        for arcname, file_path in files_dict.items():
            archive.add(file_path, arcname=arcname, recursive=False)
    return buffer.getvalue()


def run_trivy(docker, trivy, tar_bytes, sha, ref, job_vars):
    """Run Trivy inside Docker on tar_bytes and return the parsed JSON report."""
    env = os.environ.copy()
    for key in ("GITHUB_WORKFLOW", "GITHUB_JOB", "GITHUB_RUN_ID"):
        env.pop(key, None)
    env.update(job_vars)
    env["GITHUB_SHA"] = sha
    env["GITHUB_REF"] = ref
    try:
        # fmt: off
        proc = subprocess.run(
            [
                "docker", "run", "--rm", "-i",
                "-e", "GITHUB_SHA", "-e", "GITHUB_REF",
                "-e", "GITHUB_WORKFLOW", "-e", "GITHUB_JOB", "-e", "GITHUB_RUN_ID",
                "--entrypoint", "sh", trivy, "-ec", UNPACK_AND_SCAN, "trivy",
                "fs", "--format", "github", "--scanners", "license",
                "--skip-version-check", "--disable-telemetry", "--include-dev-deps", ".",
            ],
            executable=docker,
            env=env,
            input=tar_bytes,
            capture_output=True,
            timeout=TIMEOUT_SECONDS,
            check=False,
        )
        # fmt: on
    except (OSError, subprocess.TimeoutExpired) as err:
        raise ScanError(f"{docker} did not complete: {err}") from err

    stderr_text = proc.stderr.decode("utf-8", "replace")[-4000:]
    if proc.returncode != 0:
        sys.stderr.write(stderr_text)
        raise ScanError(f"trivy exited {proc.returncode}")

    if len(proc.stdout) > MAX_REPORT_BYTES:
        raise ScanError(
            f"report length ({len(proc.stdout)}) exceeds {MAX_REPORT_BYTES} bytes"
        )

    stdout_text = proc.stdout.decode("utf-8", "replace").strip()
    idx = stdout_text.find("{")
    if idx == -1:
        sys.stderr.write(stderr_text)
        raise ScanError("no JSON report found in trivy output")

    try:
        report = json.loads(stdout_text[idx:])
    except json.JSONDecodeError as err:
        sys.stderr.write(stderr_text)
        raise ScanError(f"invalid JSON report: {err}") from err

    return report


def check_snapshot(snapshot, package_json_data, manifest_key="pnpm-lock.yaml"):
    """Verify every direct dependency and devDependency resolves in the snapshot."""
    manifests = snapshot.get("manifests")
    if not isinstance(manifests, dict) or manifest_key not in manifests:
        raise ScanError(f"snapshot missing manifest for {manifest_key}")

    manifest = manifests[manifest_key]
    if not isinstance(manifest, dict):
        raise ScanError(f"manifest '{manifest_key}' is not an object")

    resolved = manifest.get("resolved")
    if not isinstance(resolved, dict):
        raise ScanError(f"manifest '{manifest_key}' missing resolved dictionary")

    resolved_names = set()
    for item in resolved.values():
        if not isinstance(item, dict):
            continue
        purl = item.get("package_url") or ""
        if purl.startswith("pkg:npm/"):
            name_part, _, _ = purl[len("pkg:npm/") :].rpartition("@")
            resolved_names.add(urllib.parse.unquote(name_part))

    deps = package_json_data.get("dependencies") or {}
    dev_deps = package_json_data.get("devDependencies") or {}
    direct_names = set(deps.keys()) | set(dev_deps.keys())

    missing = sorted(direct_names - resolved_names)
    if missing:
        raise ScanError(
            f"direct dependencies missing from resolved snapshot: {', '.join(missing)}"
        )

    return len(resolved), len(direct_names)


def rewrite_manifest_location(
    snapshot, old_key="pnpm-lock.yaml", new_key="web/pnpm-lock.yaml"
):
    """Rewrite the snapshot manifest key and source_location to the repo path."""
    manifests = snapshot.get("manifests", {})
    if old_key in manifests:
        manifest = manifests.pop(old_key)
        manifest.setdefault("file", {})["source_location"] = new_key
        manifests[new_key] = manifest


def self_test_planted(docker, trivy):
    """Verify check_snapshot refuses a synthetic boot-document-only lockfile."""
    with tempfile.TemporaryDirectory() as temp:
        temp_dir = pathlib.Path(temp)
        pkg_json = temp_dir / "package.json"
        lock_yaml = temp_dir / "pnpm-lock.yaml"
        pkg_json.write_text(
            json.dumps(
                {"name": "planted-boot-only", "dependencies": {"svelte": "^5.0.0"}},
                indent=2,
            )
            + "\n",
            encoding="utf-8",
        )
        lock_yaml.write_text(BOOT_DOC_LOCKFILE, encoding="utf-8")
        tar_bytes = tar_of_files(
            {"package.json": pkg_json, "pnpm-lock.yaml": lock_yaml}
        )
        snapshot = run_trivy(
            docker,
            trivy,
            tar_bytes,
            sha="0" * 40,
            ref="refs/heads/main",
            job_vars={},
        )
        pkg_data = json.loads(pkg_json.read_text(encoding="utf-8"))
        try:
            check_snapshot(snapshot, pkg_data, manifest_key="pnpm-lock.yaml")
        except ScanError:
            # Expected refusal: boot-document-only lockfile cannot satisfy direct dependencies.
            return
        raise CheckNotProvenError("planted case accepted: check not proven")


def run_fixture_check(check_fixture_args):
    """Run check_snapshot against fixture JSON files and return an exit status."""
    snap_path = pathlib.Path(check_fixture_args[0])
    pkg_path = pathlib.Path(check_fixture_args[1])
    try:
        snap_data = json.loads(snap_path.read_text(encoding="utf-8"))
        pkg_data = json.loads(pkg_path.read_text(encoding="utf-8"))
        resolved_count, direct_count = check_snapshot(snap_data, pkg_data)
        print(
            f"Fixture check ok: {resolved_count} resolved packages, {direct_count} direct dependencies checked"
        )
        return 0
    except ScanError as err:
        print(f"Fixture check refused: {err}", file=sys.stderr)
        return 1


def scan_and_write(args, docker, sha, ref, job_vars):
    """Run the planted check, scan web/ manifests, and write the snapshot JSON."""
    root = pathlib.Path(args.root).resolve()
    web_dir = root / "web"
    pkg_json_path = web_dir / "package.json"
    lock_yaml_path = web_dir / "pnpm-lock.yaml"
    if not pkg_json_path.is_file() or not lock_yaml_path.is_file():
        raise ScanError(f"missing web/package.json or web/pnpm-lock.yaml under {root}")

    self_test_planted(docker, args.trivy)

    tar_bytes = tar_of_files(
        {"package.json": pkg_json_path, "pnpm-lock.yaml": lock_yaml_path}
    )
    snapshot = run_trivy(docker, args.trivy, tar_bytes, sha, ref, job_vars)
    pkg_data = json.loads(pkg_json_path.read_text(encoding="utf-8"))

    resolved_count, direct_count = check_snapshot(
        snapshot, pkg_data, manifest_key="pnpm-lock.yaml"
    )
    rewrite_manifest_location(
        snapshot, old_key="pnpm-lock.yaml", new_key="web/pnpm-lock.yaml"
    )

    out_path = pathlib.Path(args.out).resolve()
    out_path.parent.mkdir(parents=True, exist_ok=True)
    out_path.write_text(json.dumps(snapshot, indent=2) + "\n", encoding="utf-8")

    print(
        f"Dependency snapshot: {resolved_count} resolved packages, {direct_count} direct dependencies checked"
    )
    return 0


def main():
    """Validate CLI inputs and dispatch fixture check or snapshot generation."""
    args = parse_args()
    if args.check_fixture:
        return run_fixture_check(args.check_fixture)

    if not args.trivy:
        print("error: --trivy is required", file=sys.stderr)
        return 1
    if not args.out:
        print("error: --out is required", file=sys.stderr)
        return 1

    try:
        if not IMAGE_RE.match(args.trivy):
            raise ScanError(
                f"image '{args.trivy}' is not pinned as NAME:TAG@sha256:DIGEST"
            )

        try:
            docker = resolve_docker(args.docker)
        except (OSError, ValueError) as err:
            raise ScanError(
                f"--docker {args.docker!r} could not be resolved: {err}"
            ) from err
        sha, ref = checked_sha_and_ref(args)
        job_vars = checked_job_vars(args)

        return scan_and_write(args, docker, sha, ref, job_vars)
    except CheckNotProvenError as err:
        print(f"{err}", file=sys.stderr)
        return 2
    except ScanError as err:
        print(f"Dependency snapshot failed: {err}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
