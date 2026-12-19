#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Serialize Codacy Opengrep cache writers and readers with a bounded flock.

Library use: ``locked(root, exclusive)`` holds the cache lock for a caller (the scanner takes
the shared mode). Command line: ``codacy_opengrep_lock.py install ROOT`` takes the exclusive
lock on the cache under the current directory and runs one fixed program, the installer next
to this script, as ``sh codacy_opengrep_install.sh ROOT``. The command line accepts no other
program or argument, so no caller-supplied argument vector is ever run.
"""

from __future__ import annotations

import argparse
import fcntl
import math
import os
import subprocess
import sys
import time
from collections.abc import Iterator
from contextlib import contextmanager
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

from exe_lookup import which_absolute

DEFAULT_DEADLINE_SECONDS = 600
# This stays above the installer's 3600 s npm deadline ceiling, so the installer's own deadline fires first.
DEFAULT_COMMAND_DEADLINE_SECONDS = 3900
POLL_SECONDS = 0.1
LOCK_RELATIVE_PATH = Path(".cache/codacy_opengrep.lock")


class LockError(Exception):
    """Signal that the cache lock could not be acquired before its deadline."""


def deadline_seconds(
    value: str | None,
    name: str = "CODACY_OPENGREP_LOCK_DEADLINE_S",
    default: float = DEFAULT_DEADLINE_SECONDS,
) -> float:
    """Return the configured positive lock wait bound, or raise LockError."""
    text = value if value is not None else str(default)
    try:
        seconds = float(text)
    except ValueError as err:
        raise LockError(f"{name} must be positive, got {text!r}") from err
    if seconds <= 0:
        raise LockError(f"{name} must be positive, got {text!r}")
    return seconds


def lock_path(root: Path) -> Path:
    """Return the one cache lock path below ROOT."""
    return root / LOCK_RELATIVE_PATH


def poll_limit(seconds: float) -> int:
    """Return the number of lock attempts that cover SECONDS of polling."""
    return math.ceil(seconds / POLL_SECONDS) + 1


@contextmanager
def locked(root: Path, exclusive: bool, seconds: float | None = None) -> Iterator[None]:
    """Yield while holding ROOT's shared or exclusive cache lock within SECONDS."""
    path = lock_path(root)
    path.parent.mkdir(parents=True, exist_ok=True)
    bound = (
        deadline_seconds(os.environ.get("CODACY_OPENGREP_LOCK_DEADLINE_S"))
        if seconds is None
        else seconds
    )
    mode = fcntl.LOCK_EX if exclusive else fcntl.LOCK_SH
    end = time.monotonic() + bound
    with path.open("a+", encoding="utf-8") as handle:
        for _ in range(poll_limit(bound)):
            try:
                fcntl.flock(handle.fileno(), mode | fcntl.LOCK_NB)
                break
            except BlockingIOError:
                if time.monotonic() >= end:
                    raise LockError(
                        f"timed out waiting for Codacy Opengrep cache lock {path}"
                    )
                time.sleep(min(POLL_SECONDS, max(0.0, end - time.monotonic())))
        else:
            raise LockError(f"timed out waiting for Codacy Opengrep cache lock {path}")
        try:
            yield
        finally:
            fcntl.flock(handle.fileno(), fcntl.LOCK_UN)


def parse_args(argv: list[str]) -> argparse.Namespace:
    """Parse the install subcommand and its one positional ROOT; any other argument exits 2."""
    parser = argparse.ArgumentParser(description=__doc__)
    modes = parser.add_subparsers(dest="mode", required=True)
    install = modes.add_parser(
        "install", help="run the sibling installer under the exclusive lock"
    )
    install.add_argument("root", help="repository root passed to the installer")
    return parser.parse_args(argv)


def run_installer(root: str, seconds: float) -> int:
    """Run the sibling installer as ``sh INSTALLER ROOT`` within SECONDS; return its exit status.

    The program is fixed: the installer beside this script, run by the absolute ``sh`` found on
    PATH. The child environment is this one plus CODACY_OPENGREP_LOCK_HELD=1, which tells the
    installer the lock is already held. Raises subprocess.TimeoutExpired or OSError, and
    LockError when ``sh`` is not on PATH.
    """
    installer = Path(__file__).absolute().with_name("codacy_opengrep_install.sh")
    shell = which_absolute("sh")
    if shell is None:
        raise LockError("sh not found on PATH")
    env = dict(os.environ)
    env["CODACY_OPENGREP_LOCK_HELD"] = "1"
    result = subprocess.run(
        ["sh", str(installer), root],
        executable=shell,
        env=env,
        check=False,
        timeout=seconds,
    )
    return result.returncode


def main(argv: list[str]) -> int:
    """Run the installer under the exclusive lock; deadline defaults to 3900 s via CODACY_OPENGREP_LOCK_COMMAND_DEADLINE_S."""
    args = parse_args(argv)
    command_seconds = 0.0
    try:
        command_seconds = deadline_seconds(
            os.environ.get("CODACY_OPENGREP_LOCK_COMMAND_DEADLINE_S"),
            name="CODACY_OPENGREP_LOCK_COMMAND_DEADLINE_S",
            default=DEFAULT_COMMAND_DEADLINE_SECONDS,
        )
        with locked(Path.cwd(), True):
            return run_installer(args.root, command_seconds)
    except LockError as err:
        print(f"codacy-opengrep lock: {err}", file=sys.stderr)
        return 1
    except subprocess.TimeoutExpired:
        print(
            f"codacy-opengrep lock: installer did not finish within {command_seconds:g} s",
            file=sys.stderr,
        )
        return 124
    except OSError as err:
        print(f"codacy-opengrep lock: cannot run installer: {err}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
