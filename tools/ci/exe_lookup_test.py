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


def _load_module(file_name: str):
    """Load one tools/ci module by path; -I leaves the script dir off sys.path."""
    module_path = _MODULE_PATH.with_name(file_name)
    spec = importlib.util.spec_from_file_location(module_path.stem, module_path)
    if spec is None or spec.loader is None:
        raise ImportError(f"cannot load {module_path}")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def _load_exe_lookup():
    """Load exe_lookup.py by path; -I leaves the script dir off sys.path."""
    return _load_module("exe_lookup.py")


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
        """Anchor an executable found through relative PATH entry 'bin' to cwd."""
        os.environ["PATH"] = "bin"
        relative_tool = os.path.join("bin", _TOOL)
        self.assertFalse(os.path.isabs(relative_tool))
        self.assertTrue(os.access(relative_tool, os.X_OK))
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


class RequireAbsoluteTest(unittest.TestCase):
    """Verify mandatory PATH lookups return an absolute path or raise."""

    def test_existing_executable(self) -> None:
        """Return the absolute path of a stub found on PATH."""
        with tempfile.TemporaryDirectory() as temporary:
            path = pathlib.Path(temporary).resolve() / _TOOL
            _write_executable(path)
            with mock.patch.dict(os.environ, {"PATH": str(path.parent)}):
                self.assertEqual(exe_lookup.require_absolute(_TOOL), str(path))

    def test_missing_executable(self) -> None:
        """Name the missing executable in the error."""
        with (
            tempfile.TemporaryDirectory() as temporary,
            mock.patch.dict(os.environ, {"PATH": temporary}),
            self.assertRaisesRegex(
                FileNotFoundError, "^missing-tool not found on PATH$"
            ),
        ):
            exe_lookup.require_absolute("missing-tool")

    def test_empty_path(self) -> None:
        """Raise when PATH is empty."""
        with (
            mock.patch.dict(os.environ, {"PATH": ""}),
            self.assertRaises(FileNotFoundError),
        ):
            exe_lookup.require_absolute(_TOOL)


class CallerLookupErrorTest(unittest.TestCase):
    """Verify callers turn lookup failures into their own contextual errors."""

    @classmethod
    def setUpClass(cls) -> None:
        """Load each caller directly so tests work with isolated Python imports."""
        cls.codacy = _load_module("codacy_opengrep_scan.py")
        cls.nosec = _load_module("nosec_check.py")
        cls.renovate = _load_module("renovate_presets.py")
        cls.semgrep = _load_module("semgrep_scan.py")

    def test_codacy_git_translates_lookup_oserror(self) -> None:
        """git reports an unreadable cwd as a ScanError."""
        with (
            mock.patch.object(
                self.codacy, "which_absolute", side_effect=OSError("unreadable cwd")
            ),
            self.assertRaisesRegex(
                self.codacy.ScanError, "git lookup failed: unreadable cwd"
            ),
        ):
            self.codacy.git(pathlib.Path("."))

    def test_codacy_adapter_registry_translates_lookup_oserror(self) -> None:
        """adapter registry checks report an unreadable cwd as a ScanError."""
        with (
            tempfile.TemporaryDirectory() as temporary,
            mock.patch.object(
                self.codacy, "which_absolute", side_effect=OSError("unreadable cwd")
            ),
            self.assertRaisesRegex(
                self.codacy.ScanError, "node lookup failed: unreadable cwd"
            ),
        ):
            self.codacy.adapter_registry_cases(pathlib.Path(temporary))

    def test_nosec_git_tracked_files_translates_lookup_oserror(self) -> None:
        """git file discovery reports an unreadable cwd as a RuntimeError."""
        with (
            mock.patch.object(
                self.nosec, "which_absolute", side_effect=OSError("unreadable cwd")
            ),
            self.assertRaisesRegex(
                RuntimeError, "git ls-files failed: git lookup failed: unreadable cwd"
            ),
        ):
            self.nosec.git_tracked_files(pathlib.Path("."))

    def test_renovate_dump_translates_lookup_oserror(self) -> None:
        """Renovate dump lookup reports an unreadable cwd as a ConfigError."""
        with tempfile.TemporaryDirectory() as temporary:
            dump_script = pathlib.Path(temporary) / "dump.mjs"
            dump_script.touch()
            with (
                mock.patch.object(
                    self.renovate,
                    "which_absolute",
                    side_effect=OSError("unreadable cwd"),
                ),
                self.assertRaisesRegex(
                    self.renovate.ConfigError, "docker lookup failed: unreadable cwd"
                ),
            ):
                self.renovate.run_docker_dump("image", dump_script)

    def test_semgrep_docker_translates_lookup_oserror(self) -> None:
        """Semgrep docker lookup reports an unreadable cwd as a ScanError."""
        with (
            mock.patch.object(
                self.semgrep, "which_absolute", side_effect=OSError("unreadable cwd")
            ),
            self.assertRaisesRegex(
                self.semgrep.ScanError,
                "--docker 'docker' lookup failed: unreadable cwd",
            ),
        ):
            self.semgrep.resolve_docker("docker")

    def test_semgrep_git_translates_lookup_oserror(self) -> None:
        """Semgrep git lookup reports an unreadable cwd as a ScanError."""
        with (
            mock.patch.object(
                self.semgrep, "which_absolute", side_effect=OSError("unreadable cwd")
            ),
            self.assertRaisesRegex(
                self.semgrep.ScanError, "git lookup failed: unreadable cwd"
            ),
        ):
            self.semgrep.resolve_git()

    def test_codacy_git_preserves_not_found_error(self) -> None:
        """git preserves its existing not-found error when lookup returns None."""
        with (
            mock.patch.object(self.codacy, "which_absolute", return_value=None),
            self.assertRaisesRegex(self.codacy.ScanError, "git not found on PATH"),
        ):
            self.codacy.git(pathlib.Path("."))

    def test_nosec_git_tracked_files_preserves_not_found_error(self) -> None:
        """git file discovery preserves its existing not-found error."""
        with (
            mock.patch.object(self.nosec, "which_absolute", return_value=None),
            self.assertRaisesRegex(
                RuntimeError, "git ls-files failed: git executable not found"
            ),
        ):
            self.nosec.git_tracked_files(pathlib.Path("."))

    def test_renovate_dump_preserves_not_found_error(self) -> None:
        """Renovate dump preserves its existing missing executable error."""
        with tempfile.TemporaryDirectory() as temporary:
            dump_script = pathlib.Path(temporary) / "dump.mjs"
            dump_script.touch()
            with (
                mock.patch.object(self.renovate, "which_absolute", return_value=None),
                self.assertRaisesRegex(
                    self.renovate.ConfigError,
                    "missing docker executable or dump script",
                ),
            ):
                self.renovate.run_docker_dump("image", dump_script)

    def test_semgrep_git_preserves_not_found_error(self) -> None:
        """Semgrep git lookup preserves its existing not-found error."""
        with (
            mock.patch.object(self.semgrep, "which_absolute", return_value=None),
            self.assertRaisesRegex(self.semgrep.ScanError, "git not found on PATH"),
        ):
            self.semgrep.resolve_git()

    def test_semgrep_git_returns_absolute_lookup(self) -> None:
        """Semgrep git lookup returns a successful absolute path unchanged."""
        with mock.patch.object(
            self.semgrep, "which_absolute", return_value="/usr/bin/git"
        ):
            self.assertEqual(self.semgrep.resolve_git(), "/usr/bin/git")


if __name__ == "__main__":
    unittest.main()
