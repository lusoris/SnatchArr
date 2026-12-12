# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Unit test for the program and environment allow-lists of run() in the hook library.

.config/lefthook/scripts/common.py run() starts Git alone and hands it only the allow-listed
caller environment (issue 1102). Each refusal must happen before a process starts, so the
refusal cases replace subprocess.Popen with a recorder that fails the test when reached. One
positive case starts the real git binary to show the literal program still resolves on PATH.

Run isolated: python3 -I tools/ci/lefthook_run_allowlist_test.py
"""

import importlib.util
import os
import pathlib
import unittest
from typing import ClassVar
from unittest import mock

_MODULE_PATH = (
    pathlib.Path(__file__).resolve().parents[2] / ".config" / "lefthook" / "scripts" / "common.py"
)


def _load_common():
    """Load common.py by path; -I leaves the script directory off sys.path."""
    spec = importlib.util.spec_from_file_location("lefthook_common", _MODULE_PATH)
    if spec is None or spec.loader is None:
        raise ImportError(f"cannot load {_MODULE_PATH}")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


common = _load_common()


class _Recorder:
    """Stand-in for subprocess.Popen that records argv, environment and executable."""

    calls: ClassVar[list[tuple[list[str], dict[str, str], str]]] = []

    def __init__(self, args, **kwargs):
        """Record the launch arguments the caller would hand to Popen."""
        _Recorder.calls.append((list(args), dict(kwargs["env"]), kwargs["executable"]))
        self.returncode = 0
        self.pid = 0

    def __enter__(self):
        """Act as the context manager Popen is."""
        return self

    def __exit__(self, *exc):
        """Leave exceptions to the caller."""
        return False

    def communicate(self, input=None, timeout=None):
        """Return empty output, as a child that wrote nothing."""
        return b"", b""


class RunAllowlistTest(unittest.TestCase):
    """run() program and environment allow-lists, with Popen replaced."""

    def setUp(self):
        """Replace Popen with the recorder for each case."""
        _Recorder.calls.clear()
        patcher = mock.patch.object(common.subprocess, "Popen", _Recorder)
        patcher.start()
        self.addCleanup(patcher.stop)

    def test_git_argv_passes_unchanged(self):
        """Positive: a git argv reaches Popen unchanged."""
        common.run(["git", "status", "--short"], env={"PATH": "/bin"})
        argv, _, executable = _Recorder.calls[0]
        self.assertEqual(argv, ["git", "status", "--short"])
        self.assertEqual(executable, common.exe_lookup.require_absolute("git"))

    def test_git_helper_uses_run(self):
        """Positive: git() builds the argv run() accepts."""
        common.git("rev-parse", "HEAD", env={"PATH": "/bin"})
        argv, _, executable = _Recorder.calls[0]
        self.assertEqual(argv, ["git", "rev-parse", "HEAD"])
        self.assertEqual(executable, common.exe_lookup.require_absolute("git"))

    def test_other_program_refused_before_spawn(self):
        """Negative: another program, a path to git, or a near name is refused before Popen.

        A name with trailing whitespace is a near name too: "git " is refused, not stripped.
        """
        for argv in (
            ["sh", "-c", "true"],
            ["/usr/bin/git", "status"],
            ["git2"],
            ["Git"],
            ["git ", "status"],
        ):
            with self.subTest(argv=argv), self.assertRaisesRegex(
                common.HookError, r"run\(\) starts git alone"
            ):
                common.run(argv, env={"PATH": "/bin"})
        self.assertEqual(_Recorder.calls, [])

    def test_empty_argv_refused_before_spawn(self):
        """Boundary: an empty argv, or None in its place, is refused before Popen."""
        for argv in ([], (), None):
            with self.subTest(argv=argv), self.assertRaisesRegex(
                common.HookError, r"^'': run\(\) starts git alone$"
            ):
                common.run(argv)
        self.assertEqual(_Recorder.calls, [])

    def test_environment_keeps_allow_listed_keys_only(self):
        """Positive and negative: allow-listed keys pass, credentials and other keys stay behind."""
        env = {
            "PATH": "/bin",
            "HOME": "/home/u",
            "TMPDIR": "/tmp/u",
            "GIT_DIR": "/repo/.git",
            "GIT_INDEX_FILE": "/repo/.git/index.lock",
            "LC_ALL": "C",
            "LANG": "C.UTF-8",
            "AWS_SECRET_ACCESS_KEY": "secret",
            "GH_TOKEN": "token",
            "SSH_AUTH_SOCK": "/run/agent",
            "CI": "true",
            "PYTHONDONTWRITEBYTECODE": "0",
            "GITHUB_TOKEN": "token",
            "XGIT_DIR": "/elsewhere",
        }
        common.run(["git", "status"], env=env)
        self.assertEqual(
            _Recorder.calls[0][1],
            {
                "PATH": "/bin",
                "HOME": "/home/u",
                "TMPDIR": "/tmp/u",
                "GIT_DIR": "/repo/.git",
                "GIT_INDEX_FILE": "/repo/.git/index.lock",
                "LC_ALL": "C",
                "LANG": "C.UTF-8",
                "PYTHONDONTWRITEBYTECODE": "1",
            },
        )

    def test_default_environment_is_filtered(self):
        """Without env, run() filters os.environ the same way."""
        with mock.patch.dict(
            os.environ, {"SNATCHARR_TEST_SECRET": "secret", "GIT_TEST_KEEP": "kept"}
        ):
            common.run(["git", "status"])
        child = _Recorder.calls[0][1]
        self.assertNotIn("SNATCHARR_TEST_SECRET", child)
        self.assertEqual(child["GIT_TEST_KEEP"], "kept")

    def test_posix_names_match_case_exactly(self):
        """Negative: on POSIX a lower-case name is another variable and stays behind."""
        if os.name == "nt":
            self.skipTest("Windows environment names match without case")
        common.run(["git", "status"], env={"path": "/bin", "git_dir": "/repo/.git"})
        self.assertEqual(_Recorder.calls[0][1], {"PYTHONDONTWRITEBYTECODE": "1"})

    def test_windows_names_match_without_case(self):
        """Positive: on Windows names match without case, as its environment does."""
        with mock.patch.object(common.os, "name", "nt"):
            env = common.run_env({"Path": "C:\\bin", "SystemRoot": "C:\\Windows", "Secret": "x"})
        self.assertEqual(
            env,
            {"Path": "C:\\bin", "SystemRoot": "C:\\Windows", "PYTHONDONTWRITEBYTECODE": "1"},
        )

    def test_environment_size_boundary(self):
        """Boundary: MAX_PROCESS_ENV_ENTRIES entries pass, one more is refused before Popen."""
        limit = common.MAX_PROCESS_ENV_ENTRIES
        at_limit = {f"K{index}": "v" for index in range(limit - 1)} | {"PATH": "/bin"}
        self.assertEqual(len(at_limit), limit)
        common.run(["git", "status"], env=at_limit)
        self.assertEqual(_Recorder.calls[0][1], {"PATH": "/bin", "PYTHONDONTWRITEBYTECODE": "1"})
        over = at_limit | {"EXTRA": "v"}
        with self.assertRaisesRegex(common.HookError, f"exceeds {limit} entries"):
            common.run(["git", "status"], env=over)
        self.assertEqual(len(_Recorder.calls), 1)


class RealGitTest(unittest.TestCase):
    """run() against the real git binary."""

    def test_literal_git_resolves_on_path(self):
        """Positive: the literal program name still finds the real git on PATH."""
        out = common.run(["git", "--version"])
        self.assertTrue(out.startswith(b"git version "), out)


if __name__ == "__main__":
    unittest.main()
