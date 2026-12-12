#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Refuse pnpm patch keys that pin one exact version.

Exit 0 = ok, 1 = input error, 3 = refused.
"""

from __future__ import annotations

import argparse
import re
import subprocess  # nosec B404  # runs only git with fixed argument lists, never a shell
import sys
from collections.abc import Mapping
from pathlib import Path

import yaml

sys.path.insert(0, str(Path(__file__).resolve().parent))

import exe_lookup
from codacy_config import load_unique

MAX_FILES = 200
MAX_BYTES = 1 << 20
GIT_TIMEOUT = 60
NUMBER = re.compile(r"[0-9]+")
IDENTIFIER = re.compile(r"[0-9A-Za-z-]+")
X_RANGE = re.compile(r"^[0-9]+(?:\.(?:[0-9]+|x|\*))?(?:\.(?:x|\*))?$")


def repository_root(root: Path | None) -> Path:
    """Return the explicit root or the repository root reported by git."""
    if root is not None:
        return root.resolve()
    result = subprocess.run(  # nosec B603  # fixed git argv list, no shell
        ["git", "rev-parse", "--show-toplevel"],
        executable=exe_lookup.require_absolute("git"),
        capture_output=True,
        check=False,
        timeout=GIT_TIMEOUT,
    )
    if result.returncode != 0:
        error = result.stderr.decode("utf-8", errors="replace").strip()
        raise ValueError(f"git rev-parse failed: {error}")
    return Path(result.stdout.decode("utf-8", errors="strict").strip()).resolve()


def workspace_files(root: Path) -> list[str]:
    """Return tracked pnpm-workspace.yaml paths, enforcing the file bound."""
    result = subprocess.run(  # nosec B603  # fixed git argv list, no shell
        ["git", "ls-files", "-z"],
        executable=exe_lookup.require_absolute("git"),
        cwd=root,
        capture_output=True,
        check=False,
        timeout=GIT_TIMEOUT,
    )
    if result.returncode != 0:
        error = result.stderr.decode("utf-8", errors="replace").strip()
        raise ValueError(f"git ls-files failed in {root}: {error}")
    paths = [path for path in result.stdout.decode("utf-8", "surrogateescape").split("\0") if path]
    matches = [path for path in paths if Path(path).name == "pnpm-workspace.yaml"]
    if len(matches) > MAX_FILES:
        raise ValueError(f"{len(matches)} workspace files exceed the bound of {MAX_FILES}")
    return matches


def load_workspace(path: Path) -> Mapping[object, object]:
    """Load one bounded workspace file with the shared duplicate-key YAML loader."""
    data = path.read_bytes()
    if len(data) > MAX_BYTES:
        raise ValueError(f"file exceeds the bound of {MAX_BYTES} bytes")
    parsed = load_unique(data.decode("utf-8"))
    if parsed is None:
        return {}
    if not isinstance(parsed, Mapping):
        raise TypeError("workspace document must be a mapping")
    patches = parsed.get("patchedDependencies")
    if patches is None:
        return {}
    if not isinstance(patches, Mapping):
        raise TypeError("patchedDependencies must be a mapping")
    return patches


def valid_version(version: str, *, exact: bool = False) -> bool:
    """Check ASCII numeric core and optional prerelease and build parts."""
    core_pre, plus, build = version.partition("+")
    core, hyphen, prerelease = core_pre.partition("-")
    parts = core.split(".")
    if not 1 <= len(parts) <= 3 or (exact and len(parts) != 3):
        return False
    if not all(NUMBER.fullmatch(part) for part in parts):
        return False
    if hyphen and not all(IDENTIFIER.fullmatch(part) for part in prerelease.split(".")):
        return False
    return not plus or all(IDENTIFIER.fullmatch(part) for part in build.split("."))


def exact_selector(selector: str) -> str | None:
    """Return the normalized exact version when SELECTOR pins one version."""
    version = selector[1:] if selector.startswith(("=", "v")) else selector
    return version if valid_version(version, exact=True) else None


def accepted_selector(selector: str) -> bool:
    """Return whether SELECTOR is one of the supported pnpm range forms."""
    groups = selector.split(" || ")
    if not groups:
        return False
    for group in groups:
        if (group.startswith(("^", "~")) and valid_version(group[1:])) or X_RANGE.fullmatch(group):
            continue
        if not all(
            (part.startswith((">=", "<=")) and valid_version(part[2:]))
            or (part.startswith((">", "<")) and valid_version(part[1:]))
            for part in group.split(" ")
        ):
            return False
    return True


def key_parts(key: str) -> tuple[str, str | None]:
    """Split a package key at its last non-leading at-sign."""
    at = key.rfind("@")
    if at <= 0:
        return key, None
    return key[:at], key[at + 1 :]


def check_key(path: str, key: object) -> int:
    """Print one finding for KEY when its package selector is refused."""
    if not isinstance(key, str):
        print(f"{path}: patchedDependencies key {key!r} is not a string")
        return 1
    name, selector = key_parts(key)
    if not name or selector is None:
        return 0
    exact = exact_selector(selector)
    if exact is not None:
        print(
            f"{path}: patchedDependencies key '{key}' pins exact version {exact}; "
            f"a lockfile refresh that moves {name} stops with ERR_PNPM_UNUSED_PATCH; "
            f"key it by a range such as ^{exact}"
        )
        return 3
    if not accepted_selector(selector):
        print(f"{path}: patchedDependencies key '{key}' has selector '{selector}' outside the accepted forms")
        return 3
    return 0


def check_file(root: Path, relative: str) -> tuple[int, int]:
    """Validate one tracked workspace file and return its key count and status."""
    path = root / relative
    try:
        patches = load_workspace(path)
    except (OSError, UnicodeDecodeError, TypeError, ValueError, yaml.YAMLError) as error:
        print(f"{relative}: {error}")
        return 0, 1
    refused = 0
    for key, value in patches.items():
        if not isinstance(value, str):
            print(f"{relative}: patchedDependencies value for key {key!r} is not a string")
            return len(patches), 1
        status = check_key(relative, key)
        if status == 1:
            refused = 1
        elif refused != 1:
            refused = max(refused, status)
    return len(patches), refused


def check(root: Path) -> int:
    """Check every tracked workspace file under ROOT and print the result."""
    files = workspace_files(root)
    total = 0
    refused = 0
    for relative in files:
        count, status = check_file(root, relative)
        total += count
        if status == 1:
            return 1
        refused = max(refused, status)
    if refused:
        return 3
    print(f"pnpm-patch-keys: ok, {total} keys in {len(files)} files")
    return 0


def main() -> int:
    """Parse arguments and run the checker."""
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--root", type=Path, help="repository root (default: git root)")
    args = parser.parse_args()
    try:
        return check(repository_root(args.root))
    except (OSError, UnicodeDecodeError, ValueError, subprocess.SubprocessError) as error:
        print(f"error: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
