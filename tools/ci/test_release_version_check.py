# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Regression tests for the release checker's --self-test entry point."""

import json
import unittest
from contextlib import redirect_stderr, redirect_stdout
from io import StringIO
from pathlib import Path
from tempfile import TemporaryDirectory

import release_version_check as check
from release_version_check import main


def _history_cases() -> tuple[tuple[str, str, int], ...]:
    """Return changelog fixtures with their labels and expected case counts."""
    base = "https://example.com/owner/repo"
    current = f"## [1.2.3]({base}/compare/v1.2.2...v1.2.3) (2026-02-01)\n"
    linked = f"\n## [1.2.2]({base}/compare/v1.2.1...v1.2.2) (2026-01-01)\n"
    older = "\n## 1.2.1 (2025-12-01)\n"
    return (
        ("initial", "## 1.2.3 (2026-02-01)\n", 51),
        ("bare predecessor", current + "\n   ##\t1.2.2 (2026-01-01)\n", 56),
        (
            "bare predecessor with older history",
            current + "\n## 1.2.2 (2026-01-01)\n" + older,
            56,
        ),
        ("linked predecessor", current + linked + older, 56),
        (
            "fenced copy of current heading",
            "~~~markdown\n" + current + "~~~\n" + current + linked,
            56,
        ),
        ("linked predecessor without older heading", current + linked, 56),
    )


def _write_fixture(root: Path, quote: str, app_quote: str, history: str) -> None:
    """Write the release-check inputs for one quote and history combination."""
    config = {
        "packages": {
            ".": {
                "extra-files": [
                    {"type": "generic", "path": "Chart.yaml"},
                    "README.md",
                ],
            },
        },
    }
    files = {
        ".release-please-manifest.json": json.dumps({".": "1.2.3"}),
        "release-please-config.json": json.dumps(config),
        "Chart.yaml": (
            f"version: {quote}1.2.3{quote} # x-release-please-version\n"
            f"appVersion: {app_quote}1.2.3{app_quote}"
            " # x-release-please-version\n"
            "annotations:\n"
            "  # x-release-please-start-version\n"
            "  artifacthub.io/images: |\n"
            "    - name: api\n"
            f"      image: {quote}registry.example/snatcharr-api:"
            f"1.2.3@sha256:abcd{quote}\n"
            "    - name: web\n"
            f"      image: {app_quote}registry.example/web:"
            f"1.2.3@sha256:abcd{app_quote}\n"
            "  # x-release-please-end\n"
        ),
        "README.md": (
            "[![Release](https://example.com/badge?label=release"
            "&message=v1.2.3&color=blue)](https://example.com)"
            " <!-- x-release-please-version -->\n"
        ),
        "CHANGELOG.md": history,
    }
    for name, text in files.items():
        (root / name).write_text(text, encoding="utf-8")


def _check_release(root: Path, *args: str) -> tuple[int, str, str]:
    """Run the release checker against an isolated root and capture its diagnostics."""
    out, err = StringIO(), StringIO()
    with redirect_stdout(out), redirect_stderr(err):
        status = main(["--root", str(root), *args])
    return status, out.getvalue(), err.getvalue()


class ReleaseSelfTest(unittest.TestCase):
    def test_invalid_utf8_manifest(self) -> None:
        """Reject a non-UTF-8 manifest with exit 2 and name the file."""
        history = {label: text for label, text, _ in _history_cases()}[
            "linked predecessor"
        ]
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write_fixture(root, "", "", history)
            manifest = root / ".release-please-manifest.json"
            manifest.write_bytes(b"\xff\xfe{}")
            status, _, err = _check_release(root, "--tag-version", "1.2.3")
            self.assertEqual(status, 2, err)
            self.assertTrue(err.startswith(f"{manifest.name}:1:"), err)

    def test_release_version_validation(self) -> None:
        """Accept valid prerelease identifiers and reject invalid version strings."""
        valid = ["1.2.3-0", "1.2.3-alpha-1.0"]
        invalid = ["1.2.3-rc..1", "1.2.3-rc.01", "1.2.3+build.5"]
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            manifest = root / ".release-please-manifest.json"
            for version in valid:
                with self.subTest(version=version, valid=True):
                    manifest.write_text(json.dumps({".": version}), encoding="utf-8")
                    self.assertEqual(check.release_version(root), version)
            for version in invalid:
                with self.subTest(version=version, valid=False):
                    manifest.write_text(json.dumps({".": version}), encoding="utf-8")
                    with self.assertRaises(ValueError):
                        check.release_version(root)

    def test_stable_and_prerelease_transitions(self) -> None:
        """Exercise release transitions and values that collide with planted versions."""
        history = {label: text for label, text, _ in _history_cases()}[
            "linked predecessor"
        ]
        for current, previous, older in (
            ("9.9.9", "9.9.8", "9.9.7"),
            ("10.0.0", "9.9.9", "9.9.8"),
            ("1.3.0-rc.1", "1.2.3", "1.2.2"),
            ("1.3.0-rc.2", "1.3.0-rc.1", "1.2.3"),
            ("1.3.0", "1.3.0-rc.2", "1.2.3"),
            ("1.3.0-" + "abcdefghij" * 10, "1.2.3", "1.2.2"),
        ):
            with (
                self.subTest(current=current, previous=previous),
                TemporaryDirectory() as tmp,
            ):
                root = Path(tmp)
                _write_fixture(root, "", "", history)
                for path in root.iterdir():
                    text = path.read_text(encoding="utf-8")
                    for old, new in zip(
                        ("1.2.3", "1.2.2", "1.2.1"), (current, previous, older)
                    ):
                        text = text.replace(old, new)
                    path.write_text(text, encoding="utf-8")
                status, out, err = _check_release(root, "--self-test")
                self.assertEqual(status, 0, err)
                self.assertEqual(out.strip(), "self-test ok 56 cases")

                status, _, err = _check_release(root, "--tag-version", current)
                self.assertEqual(status, 0, err)

                status, _, _ = _check_release(root, "--tag-version", previous)
                self.assertEqual(status, 1, "wrong full tag was accepted")

                chart = root / "Chart.yaml"
                chart.write_text(
                    chart.read_text(encoding="utf-8").replace(
                        f"version: {current}", f"version: {previous}", 1
                    ),
                    encoding="utf-8",
                )
                status, _, _ = _check_release(root, "--tag-version", current)
                self.assertEqual(status, 1, "stale marked version was accepted")

    def test_chart_quotes_and_changelog_history(self) -> None:
        """Run the bounded self-test against plain and mixed-quote fixtures."""
        histories = _history_cases()
        for quote, app_quote in (("", ""), ("'", '"'), ('"', "'")):
            for label, history, expected_cases in histories:
                with (
                    self.subTest(
                        version_quote=quote, app_quote=app_quote, history=label
                    ),
                    TemporaryDirectory() as tmp,
                ):
                    root = Path(tmp)
                    _write_fixture(root, quote, app_quote, history)
                    stdout, stderr = StringIO(), StringIO()
                    with redirect_stdout(stdout), redirect_stderr(stderr):
                        status = main(["--root", str(root), "--self-test"])
                    self.assertEqual(status, 0, stderr.getvalue())
                    self.assertEqual(
                        stdout.getvalue().strip(),
                        f"self-test ok {expected_cases} cases",
                    )


class ReleaseConsistencyRegressions(unittest.TestCase):
    def test_indented_root_chart_fields_need_markers(self) -> None:
        """Reject unmarked root fields even when every chart key is indented."""
        for field in ("version", "appVersion"):
            for quote in ("", "'", '"'):
                for indent in (1, 2, 4):
                    with self.subTest(field=field, quote=quote, indent=indent):
                        pad = " " * indent
                        other = "appVersion" if field == "version" else "version"
                        chart = (
                            f"{pad}{field}: {quote}1.2.2{quote}\n"
                            f"{pad}name: snatcharr\n"
                            f"{pad}dependencies:\n"
                            f"{pad}  - name: other\n"
                            f'{pad}    version: "1.2.2"\n'
                            f"{pad}{other}: 1.2.3 # x-release-please-version\n"
                        )
                        findings: list[str] = []
                        check.check_marked(chart, "Chart.yaml", "1.2.3", findings)
                        self.assertEqual(
                            findings,
                            [
                                "Chart.yaml:1: release version field without a release-please marker"
                            ],
                        )

    def test_first_badge_parameter_self_test(self) -> None:
        """Run planted cases when message is the badge's first parameter."""
        history = {label: text for label, text, _ in _history_cases()}[
            "linked predecessor"
        ]
        for suffix in ("&color=blue", ""):
            with self.subTest(suffix=suffix), TemporaryDirectory() as tmp:
                root = Path(tmp)
                _write_fixture(root, "", "", history)
                badge = root / "README.md"
                badge.write_text(
                    badge.read_text(encoding="utf-8").replace(
                        "?label=release&message=v1.2.3&color=blue",
                        f"?message=v1.2.3{suffix}",
                        1,
                    ),
                    encoding="utf-8",
                )
                self.assertEqual(_check_release(root)[0], 0)
                status, out, err = _check_release(root, "--self-test")
                self.assertEqual(status, 0, err)
                self.assertIn("self-test ok 56 cases, 3 badge mutations", out)

    def test_final_badge_parameter_self_test(self) -> None:
        """Run planted cases when message is the badge's final parameter."""
        history = {label: text for label, text, _ in _history_cases()}[
            "linked predecessor"
        ]
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write_fixture(root, "", "", history)
            badge = root / "README.md"
            badge.write_text(
                badge.read_text(encoding="utf-8").replace(
                    "&message=v1.2.3&color=blue", "&message=v1.2.3", 1
                ),
                encoding="utf-8",
            )
            self.assertEqual(_check_release(root)[0], 0)
            status, out, err = _check_release(root, "--self-test")
            self.assertEqual(status, 0, err)
            self.assertIn("self-test ok 56 cases, 3 badge mutations", out)

    def test_changelog_ignores_backtick_and_tilde_fences(self) -> None:
        """Verify that fenced changelog blocks are properly excluded."""
        for fence in ("```", "~~~"):
            with self.subTest(fence=fence):
                text = (
                    f"{fence}md\n## 9.9.9 (2026-03-01)\n{fence}  \n"
                    "## 1.2.3 (2026-02-01)\n"
                )
                headings = check.changelog_headings(text, "CHANGELOG.md")
                self.assertEqual([number for number, _ in headings], [4])

    def test_changelog_unclosed_fence_spans_rest(self) -> None:
        """Check that an open fence hides the remaining headings."""
        text = "````\n## 1.2.3 (2026-02-01)\n```\n## 1.2.2 (2026-01-01)\n"
        self.assertEqual(check.changelog_headings(text, "CHANGELOG.md"), [])

    def test_wrong_heading_outside_fence_is_reported(self) -> None:
        """Check the line number of a mismatched heading after a fence."""
        text = "```\n## 1.2.3 (2026-02-01)\n```\n## 1.2.2 (2026-01-01)\n"
        self.assertEqual(
            check.check_changelog(text, "CHANGELOG.md", "1.2.3"),
            ["CHANGELOG.md:4: 1.2.2 != 1.2.3"],
        )

    def _chart(self, image_version: str = "1.2.3", comment: str = "# note") -> str:
        """Build a marked chart image list with a blank line and a comment."""
        return (
            "annotations:\n"
            "  # x-release-please-start-version\n"
            "  artifacthub.io/images: |\n"
            "\n"
            f"    {comment}\n"
            "    - name: api\n"
            f"      image: registry.example/api:{image_version}@sha256:abcd\n"
            "  # x-release-please-end\n"
        )

    def test_chart_block_allows_blank_and_yaml_comment(self) -> None:
        """Count the image version through blank and comment lines."""
        findings: list[str] = []
        count = check.check_marked(self._chart(), "Chart.yaml", "1.2.3", findings)
        self.assertEqual((findings, count), ([], 1))

    def test_chart_block_still_rejects_stale_version(self) -> None:
        """Report stale image tags and version-bearing comments."""
        findings: list[str] = []
        check.check_marked(self._chart("1.2.2"), "Chart.yaml", "1.2.3", findings)
        self.assertIn("Chart.yaml:7: 1.2.2 != 1.2.3", findings)
        findings = []
        check.check_marked(
            self._chart(comment="# image: 1.2.2"), "Chart.yaml", "1.2.3", findings
        )
        self.assertTrue(findings)

    def test_string_updater_diagnostic_is_accurate(self) -> None:
        """Check that the diagnostic names both updaters and the generic path form."""
        with self.assertRaises(ValueError) as caught:
            check.string_extra_file("values.yaml")
        message = str(caught.exception)
        self.assertIn("YAML updater", message)
        self.assertIn('{"type": "generic", "path": ...}', message)
        self.assertNotIn("drops the markers", message)


if __name__ == "__main__":
    unittest.main()
