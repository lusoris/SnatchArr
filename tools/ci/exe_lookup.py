# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Executable PATH lookup anchored to the caller's current directory.

``shutil.which`` returns a relative path when ``PATH`` holds a relative or empty
entry, which resolves against a different directory once a caller or child
process changes working directory. ``which_absolute`` anchors any match to the
caller's current directory at lookup time without normalising ``..`` or
following symlinks.
"""

from __future__ import annotations

import pathlib
import shutil


def which_absolute(name: str) -> str | None:
    """Find name on PATH before any cwd change; raises OSError if cwd cannot be read."""
    found = shutil.which(name)
    if found is None:
        return None
    return str(pathlib.Path(found).absolute())
