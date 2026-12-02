# semgrep_fixture: parsed by Semgrep only, never imported or run
"""Fixture for no-bare-shutil-which."""

import shutil
import shutil as sh
from shutil import which
from shutil import which as which_alias

import exe_lookup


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


def bad_module_alias() -> str | None:
    """Call shutil.which through a module alias."""
    # ruleid: no-bare-shutil-which
    return sh.which("git")


def bad_import_alias() -> str | None:
    """Call shutil.which through an imported alias."""
    # ruleid: no-bare-shutil-which
    return which_alias("git")


def bad_stored_reference() -> str | None:
    """Store shutil.which before calling the reference."""
    # ruleid: no-bare-shutil-which
    lookup = shutil.which
    return lookup("git")


def bad_namespace() -> str | None:
    """Call shutil.which through another module's namespace."""
    # ruleid: no-bare-shutil-which
    return exe_lookup.shutil.which("git")
