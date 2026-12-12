# semgrep_fixture: parsed by Semgrep only, never imported or run
"""Fixture for subprocess-executable-resolved."""

import subprocess

import exe_lookup


def bad_list() -> None:
    """Run a bare program in a list literal."""
    # ruleid: subprocess-executable-resolved
    subprocess.run(["git", "status"], check=True)


def bad_tuple() -> None:
    """Run a bare program in a tuple literal."""
    # ruleid: subprocess-executable-resolved
    subprocess.check_output(("git", "status"))


def bad_variable() -> None:
    """Run a bare program in a previously assigned list."""
    command = ["git", "status"]
    # ruleid: subprocess-executable-resolved
    subprocess.Popen(command)


def good_list() -> None:
    """Run a list with an explicit executable."""
    resolved = exe_lookup.require_absolute("git")
    # ok: subprocess-executable-resolved
    subprocess.run(["git", "status"], executable=resolved, check=True)


def good_tuple() -> None:
    """Run a tuple with an explicit executable."""
    resolved = exe_lookup.require_absolute("git")
    # ok: subprocess-executable-resolved
    subprocess.check_output(("git", "status"), executable=resolved)


def good_variable() -> None:
    """Run a previously assigned list with an explicit executable."""
    resolved = exe_lookup.require_absolute("git")
    command = ["git", "status"]
    # ok: subprocess-executable-resolved
    subprocess.Popen(command, executable=resolved)


def good_resolved_argv0() -> None:
    """Run a list whose first argument is already resolved."""
    resolved = exe_lookup.require_absolute("git")
    # ok: subprocess-executable-resolved
    subprocess.run([resolved, "status"], check=True)
