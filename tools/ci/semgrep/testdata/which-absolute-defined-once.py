# semgrep_fixture: parsed by Semgrep only, never imported or run
"""Fixture for which-absolute-defined-once."""

import pathlib
import shutil


# ruleid: which-absolute-defined-once
def which_absolute(name: str) -> str | None:
    """Find and anchor an executable path in a duplicate helper."""
    found = shutil.which(name)
    return None if found is None else str(pathlib.Path(found).absolute())


# ok: which-absolute-defined-once
def which_relative(name: str) -> str | None:
    """Return the provided name without an absolute-path lookup."""
    return name
