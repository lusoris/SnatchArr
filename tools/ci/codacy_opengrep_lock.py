#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Serialize Codacy Opengrep cache writers and readers with a bounded flock."""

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
    """Parse a lock mode, command separator, and command argument vector."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("exclusive", "shared"))
    parser.add_argument("command", nargs=argparse.REMAINDER)
    args = parser.parse_args(argv)
    if not args.command:
        parser.error(f"{args.mode}: command after -- is empty")
    return args


def main(argv: list[str]) -> int:
    """Run under the lock; command deadline defaults to 3900 s via CODACY_OPENGREP_LOCK_COMMAND_DEADLINE_S."""
    args = parse_args(argv)
    try:
        command_seconds = deadline_seconds(
            os.environ.get("CODACY_OPENGREP_LOCK_COMMAND_DEADLINE_S"),
            name="CODACY_OPENGREP_LOCK_COMMAND_DEADLINE_S",
            default=DEFAULT_COMMAND_DEADLINE_SECONDS,
        )
        with locked(Path.cwd(), args.mode == "exclusive"):
            result = subprocess.run(args.command, check=False, timeout=command_seconds)
    except LockError as err:
        print(f"codacy-opengrep lock: {err}", file=sys.stderr)
        return 1
    except subprocess.TimeoutExpired:
        print(
            f"codacy-opengrep lock: {args.command[0]!r} did not finish within {command_seconds:g} s",
            file=sys.stderr,
        )
        return 124
    except OSError as err:
        print(
            f"codacy-opengrep lock: cannot run {args.command[0]!r}: {err}",
            file=sys.stderr,
        )
        return 1
    return result.returncode


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
