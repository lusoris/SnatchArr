# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Unit tests for tools/ci/exe_lookup.py.

Run isolated: python3 -I tools/ci/exe_lookup_test.py
"""

from __future__ import annotations

import importlib.util
import os
import pathlib
import tempfile
import unittest
from unittest import mock

_MODULE_PATH = pathlib.Path(__file__).resolve().with_name("exe_lookup.py")
_TOOL = "tool.cmd" if os.name == "nt" else "tool"


def _load_exe_lookup():
    """Load exe_lookup.py by path; -I leaves the script dir off sys.path."""
    spec = importlib.util.spec_from_file_location("exe_lookup", _MODULE_PATH)
    if spec is None or spec.loader is None:
        raise ImportError(f"cannot load {_MODULE_PATH}")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def _write_executable(path: pathlib.Path) -> None:
    """Create an executable stub file at path, creating parent directories."""
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
    path.chmod(0o755)


exe_lookup = _load_exe_lookup()


class WhichAbsoluteTest(unittest.TestCase):
    """Verify PATH lookups anchor relative results without normalising symlinks."""

    def setUp(self) -> None:
        """Enter a temporary directory with bin/tool and save cwd and PATH."""
        self._saved_cwd = os.getcwd()
        self._saved_path = os.environ.get("PATH")
        self._tmp_dir = tempfile.TemporaryDirectory()
        os.chdir(self._tmp_dir.name)
        self.cwd = pathlib.Path(os.getcwd())
        _write_executable(self.cwd / "bin" / _TOOL)

    def tearDown(self) -> None:
        """Restore cwd and PATH before cleaning up the temporary directory."""
        os.chdir(self._saved_cwd)
        if self._saved_path is None:
            os.environ.pop("PATH", None)
        else:
            os.environ["PATH"] = self._saved_path
        self._tmp_dir.cleanup()

    def test_relative_path_entry_anchored_to_cwd(self) -> None:
        """PATH 'bin' gives <tmp>/bin/tool while shutil.which alone gives bin/tool."""
        os.environ["PATH"] = "bin"
        self.assertEqual(exe_lookup.shutil.which(_TOOL), os.path.join("bin", _TOOL))
        self.assertEqual(
            exe_lookup.which_absolute(_TOOL), str(self.cwd / "bin" / _TOOL)
        )

    def test_colon_empty_path_entry_anchored_to_cwd(self) -> None:
        """PATH ':' with tool in cwd gives <tmp>/tool."""
        _write_executable(self.cwd / _TOOL)
        os.environ["PATH"] = os.pathsep
        self.assertEqual(exe_lookup.which_absolute(_TOOL), str(self.cwd / _TOOL))

    @unittest.skipIf(
        os.name == "nt",
        "Windows collapses 'link\\..' lexically before following the symlink; this test pins POSIX resolution",
    )
    def test_symlink_dotdot_path_entry_keeps_segments(self) -> None:
        """PATH 'link/..' through a directory symlink keeps 'link/..' uncollapsed."""
        nested = self.cwd / "real" / "nested"
        nested.mkdir(parents=True)
        _write_executable(self.cwd / "real" / _TOOL)
        try:
            (self.cwd / "link").symlink_to(nested, target_is_directory=True)
        except (OSError, NotImplementedError) as err:
            self.skipTest(f"directory symlinks unavailable: {err}")
        link_parent = os.path.join("link", "..")
        os.environ["PATH"] = link_parent
        result = exe_lookup.which_absolute(_TOOL)
        self.assertIsNotNone(result)
        self.assertEqual(result, os.path.join(str(self.cwd), "link", "..", _TOOL))
        self.assertIn(link_parent, result)
        self.assertTrue(os.access(result, os.X_OK))

    def test_absolute_path_entry_returned_unchanged(self) -> None:
        """An absolute PATH entry returns that path unchanged."""
        abs_exe = self.cwd / "absbin" / _TOOL
        _write_executable(abs_exe)
        os.environ["PATH"] = str(abs_exe.parent)
        self.assertEqual(exe_lookup.which_absolute(_TOOL), str(abs_exe))

    def test_not_found_returns_none(self) -> None:
        """A command absent from PATH returns None."""
        os.environ["PATH"] = "bin"
        self.assertIsNone(exe_lookup.which_absolute("missing-tool"))

    def test_empty_path_returns_none(self) -> None:
        """An empty PATH string returns None even when tool exists in cwd."""
        _write_executable(self.cwd / _TOOL)
        os.environ["PATH"] = ""
        self.assertIsNone(exe_lookup.which_absolute(_TOOL))

    def test_unreadable_cwd_raises_oserror(self) -> None:
        """An unreadable current directory raises OSError when anchoring."""
        os.environ["PATH"] = "bin"
        with (
            mock.patch.object(os, "getcwd", side_effect=OSError("unreadable cwd")),
            self.assertRaises(OSError),
        ):
            exe_lookup.which_absolute(_TOOL)


if __name__ == "__main__":
    unittest.main()
