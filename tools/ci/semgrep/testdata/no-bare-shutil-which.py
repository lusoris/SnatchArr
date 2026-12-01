# semgrep_fixture: parsed by Semgrep only, never imported or run
"""Fixture for no-bare-shutil-which."""

import pathlib
import shutil
from shutil import which


def bad_qualified() -> str | None:
    """Call shutil.which through the module."""
    # ruleid: no-bare-shutil-which
    return shutil.which("git")


def bad_imported() -> str | None:
    """Call shutil.which through a from-import."""
    # ruleid: no-bare-shutil-which
    return which("git")


def good_caller() -> str | None:
    """Call the exe_lookup helper instead of shutil.which."""
    from exe_lookup import which_absolute

    # ok: no-bare-shutil-which
    return which_absolute("git")


def which_absolute(name: str) -> str | None:
    """Allow shutil.which inside which_absolute itself."""
    # ok: no-bare-shutil-which
    found = shutil.which(name)
    return None if found is None else str(pathlib.Path(found).absolute())
