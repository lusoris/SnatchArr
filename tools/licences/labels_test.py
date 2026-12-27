# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Positive, negative and boundary cases for the go-licenses label corrections."""

import io
import json
import sys
import tempfile
import types
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))

import generate

EUPL_12 = "EUROPEAN UNION PUBLIC LICENCE v. 1.2\nEUPL (c) the European Union 2007, 2016\n"
BSD_1 = (
    "Copyright (c) 2025 Someone All rights reserved.\n\n"
    "1. Redistributions of source code must retain the above copyright\n"
    "   notice, this list of conditions and the following disclaimer.\n\n"
    "THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS \"AS IS\"\n"
)
BSD_2 = BSD_1.replace(
    "disclaimer.\n",
    "disclaimer.\n2. Redistributions in binary form must reproduce the above notice.\n",
)


class CorrectGoLicence(unittest.TestCase):
    def test_eupl_version_from_header(self):
        self.assertEqual(generate.correct_go_licence("EUPL-1.0", EUPL_12), "EUPL-1.2")

    def test_eupl_without_header_kept(self):
        self.assertEqual(generate.correct_go_licence("EUPL-1.1", "no header"), "EUPL-1.1")

    def test_uthash_label_on_bsd_1_clause(self):
        self.assertEqual(generate.correct_go_licence("LicenseRef-uthash", BSD_1), "BSD-1-Clause")

    def test_uthash_label_on_two_clauses_refused(self):
        self.assertIsNone(generate.correct_go_licence("LicenseRef-uthash", BSD_2))

    def test_unknown_licenseref_refused(self):
        self.assertIsNone(generate.correct_go_licence("LicenseRef-other", BSD_1))

    def test_spdx_label_kept(self):
        self.assertEqual(generate.correct_go_licence("MIT", ""), "MIT")


class NormalizeExpression(unittest.TestCase):
    def test_collapses_whitespace(self):
        self.assertEqual(generate.normalize_expression("Apache-2.0  OR \tMIT"), "Apache-2.0 OR MIT")

    def test_empty_stays_empty(self):
        self.assertEqual(generate.normalize_expression("   "), "")


class NormalizeGoUrl(unittest.TestCase):
    def test_positive_gobreaker_collapses(self):
        url = "https://github.com/sony/gobreaker/blob/v2.4.0/v2/LICENSE"
        expected = "https://github.com/sony/gobreaker/blob/v2.4.0/LICENSE"
        self.assertEqual(generate.normalize_go_url("github.com/sony/gobreaker/v2", url), expected)
        res = generate.normalize_go_entry(
            "github.com/sony/gobreaker/v2", "v2.4.0", "MIT", url, "/dummy/path", "/cache"
        )
        self.assertEqual(res[3], expected)

    def test_negative_nonsuffixed_module_untouched(self):
        url = "https://github.com/x/y/blob/v1.0.0/v2/LICENSE"
        self.assertEqual(generate.normalize_go_url("github.com/x/y", url), url)
        res = generate.normalize_go_entry("github.com/x/y", "v1.0.0", "MIT", url, "/dummy/path", "/cache")
        self.assertEqual(res[3], url)

    def test_boundary_v1_suffix_untouched(self):
        url = "https://github.com/x/y/blob/v1.0.0/v1/LICENSE"
        self.assertEqual(generate.normalize_go_url("github.com/x/y/v1", url), url)
        res = generate.normalize_go_entry("github.com/x/y/v1", "v1.0.0", "MIT", url, "/dummy/path", "/cache")
        self.assertEqual(res[3], url)

    def test_boundary_goenvoy_untouched(self):
        url = "https://github.com/golusoris/goenvoy/blob/arr/v2.6.1/arr/LICENSE"
        self.assertEqual(generate.normalize_go_url("github.com/golusoris/goenvoy/arr/v2", url), url)
        res = generate.normalize_go_entry(
            "github.com/golusoris/goenvoy/arr/v2", "v2.6.1", "MIT", url, "/dummy/path", "/cache"
        )
        self.assertEqual(res[3], url)


class ReconcileGoUrl(unittest.TestCase):
    def test_positive_unknown_with_committed_url_kept(self):
        pkg = {"name": "filippo.io/csrf", "version": "v0.2.1", "url": "Unknown"}
        committed = {
            "name": "filippo.io/csrf",
            "version": "v0.2.1",
            "url": "https://github.com/FiloSottile/csrf/blob/v0.2.1/LICENSE",
        }
        self.assertEqual(
            generate.reconcile_go_url(pkg, committed),
            "https://github.com/FiloSottile/csrf/blob/v0.2.1/LICENSE",
        )
        with patch("sys.stderr", io.StringIO()):
            res = generate.reconcile_go_package(pkg, committed, check=True)
        self.assertEqual(res["url"], "https://github.com/FiloSottile/csrf/blob/v0.2.1/LICENSE")

    def test_negative_unknown_with_no_committed_empty(self):
        pkg = {"name": "filippo.io/csrf", "version": "v0.2.1", "url": "Unknown"}
        self.assertEqual(generate.reconcile_go_url(pkg, None), "")
        self.assertEqual(generate.reconcile_go_url(pkg, {}), "")
        res = generate.reconcile_go_package(pkg, None, check=True)
        self.assertEqual(res["url"], "")

    def test_negative_unknown_with_other_version_empty(self):
        pkg = {"name": "filippo.io/csrf", "version": "v0.2.1", "url": "Unknown"}
        with tempfile.TemporaryDirectory() as tmpdir:
            path = Path(tmpdir) / "licences.json"
            path.write_text(
                json.dumps({
                    "packages": [{
                        "ecosystem": "go",
                        "name": "filippo.io/csrf",
                        "version": "v0.3.0",
                        "url": "https://github.com/FiloSottile/csrf/blob/v0.3.0/LICENSE",
                    }]
                }),
                encoding="utf-8",
            )
            committed_pkgs = generate.load_committed_go_packages(path)
        committed = committed_pkgs.get((pkg["name"], pkg["version"]))
        self.assertIsNone(committed)
        self.assertEqual(generate.reconcile_go_url(pkg, committed), "")
        res = generate.reconcile_go_package(pkg, committed, check=True)
        self.assertEqual(res["url"], "")

    def test_two_versions_one_module_keeps_first_version_url(self):
        pkg1 = {"name": "filippo.io/csrf", "version": "v0.2.1", "url": "Unknown"}
        with tempfile.TemporaryDirectory() as tmpdir:
            path = Path(tmpdir) / "licences.json"
            path.write_text(
                json.dumps({
                    "packages": [
                        {
                            "ecosystem": "go",
                            "name": "filippo.io/csrf",
                            "version": "v0.2.1",
                            "url": "https://github.com/FiloSottile/csrf/blob/v0.2.1/LICENSE",
                        },
                        {
                            "ecosystem": "go",
                            "name": "filippo.io/csrf",
                            "version": "v0.3.0",
                            "url": "https://github.com/FiloSottile/csrf/blob/v0.3.0/LICENSE",
                        },
                    ]
                }),
                encoding="utf-8",
            )
            committed_pkgs = generate.load_committed_go_packages(path)
        committed1 = committed_pkgs.get((pkg1["name"], pkg1["version"]))
        self.assertEqual(
            generate.reconcile_go_url(pkg1, committed1),
            "https://github.com/FiloSottile/csrf/blob/v0.2.1/LICENSE",
        )
        with patch("sys.stderr", io.StringIO()):
            res = generate.reconcile_go_package(pkg1, committed1, check=True)
        self.assertEqual(res["url"], "https://github.com/FiloSottile/csrf/blob/v0.2.1/LICENSE")

    def test_boundary_resolved_differing_from_committed_resolved_wins(self):
        pkg = {
            "name": "filippo.io/csrf",
            "version": "v0.2.1",
            "url": "https://github.com/FiloSottile/csrf/blob/v0.2.1/LICENSE",
        }
        committed = {
            "name": "filippo.io/csrf",
            "version": "v0.2.1",
            "url": "https://example.com/other/LICENSE",
        }
        self.assertEqual(
            generate.reconcile_go_url(pkg, committed),
            "https://github.com/FiloSottile/csrf/blob/v0.2.1/LICENSE",
        )
        res = generate.reconcile_go_package(pkg, committed, check=True)
        self.assertEqual(res["url"], "https://github.com/FiloSottile/csrf/blob/v0.2.1/LICENSE")

    def test_positive_generate_mode_failed_lookup_raises(self):
        pkg = {"name": "filippo.io/csrf", "version": "v0.2.1", "url": "Unknown"}
        committed = {
            "name": "filippo.io/csrf",
            "version": "v0.2.1",
            "url": "https://github.com/FiloSottile/csrf/blob/v0.2.1/LICENSE",
        }
        with self.assertRaises(generate.LicenceError) as ctx:
            generate.reconcile_go_package(pkg, committed, check=False)
        self.assertEqual(ctx.exception.status, 2)
        self.assertIn("filippo.io/csrf@v0.2.1", str(ctx.exception))

    def test_negative_generate_mode_missing_committed_passes(self):
        pkg = {"name": "filippo.io/csrf", "version": "v0.2.1", "url": "Unknown"}
        res = generate.reconcile_go_package(pkg, None, check=False)
        self.assertEqual(res["url"], "")

    def test_positive_check_mode_stderr(self):
        pkg = {"name": "filippo.io/csrf", "version": "v0.2.1", "url": "Unknown"}
        committed = {
            "name": "filippo.io/csrf",
            "version": "v0.2.1",
            "url": "https://github.com/FiloSottile/csrf/blob/v0.2.1/LICENSE",
        }
        stderr_buf = io.StringIO()
        with patch("sys.stderr", stderr_buf):
            res = generate.reconcile_go_package(pkg, committed, check=True)
        self.assertEqual(res["url"], "https://github.com/FiloSottile/csrf/blob/v0.2.1/LICENSE")
        err = stderr_buf.getvalue()
        self.assertIn("filippo.io/csrf", err)
        self.assertIn("v0.2.1", err)
        self.assertIn("Kept committed licence URL", err)


class CollectGoLookupFailure(unittest.TestCase):
    URL = "https://github.com/FiloSottile/csrf/blob/v0.2.1/LICENSE"
    REPORT = "filippo.io/csrf\tv0.2.1\tBSD-3-Clause\tUnknown\tUnknown\n"

    def collect(self, committed_packages, check):
        with tempfile.TemporaryDirectory() as tmp:
            committed = Path(tmp) / "licences.json"
            committed.write_text(json.dumps({"packages": committed_packages}), encoding="utf-8")
            with (
                patch.object(generate, "run_cmd", return_value=tmp),
                patch.object(generate, "run_go_licenses", return_value=self.REPORT),
                patch("sys.stderr", io.StringIO()),
            ):
                return generate.collect_go(Path(tmp), committed_path=committed, check=check)

    def committed(self, version):
        return [{"ecosystem": "go", "name": "filippo.io/csrf", "version": version, "url": self.URL}]

    def test_positive_check_keeps_committed_url(self):
        self.assertEqual(self.collect(self.committed("v0.2.1"), check=True)[0]["url"], self.URL)

    def test_positive_generate_refuses_failed_lookup(self):
        with self.assertRaises(generate.LicenceError) as ctx:
            self.collect(self.committed("v0.2.1"), check=False)
        self.assertEqual(ctx.exception.status, 2)

    def test_negative_other_version_stays_empty(self):
        self.assertEqual(self.collect(self.committed("v0.2.0"), check=False)[0]["url"], "")

    def test_boundary_no_committed_packages(self):
        self.assertEqual(self.collect([], check=True)[0]["url"], "")


MIT_TEXT = (
    "Copyright 2019 gRPC authors.\n\n"
    "Permission is hereby granted, free of charge, to any person obtaining a copy\n"
    "of this software, to use, copy, modify, merge, publish, distribute.\n"
)
USED_BY = [{"crate": {"name": "tonic-prost", "version": "0.14.9"}}]


class RustSourceInLicenceText(unittest.TestCase):
    def test_positive_plain_mit_text_passes(self):
        self.assertEqual(generate.build_rust_license_map([{"text": MIT_TEXT, "used_by": USED_BY}]),
                         {("tonic-prost", "0.14.9"): [MIT_TEXT]})

    def test_negative_source_after_header_refused(self):
        for tail in ("#![doc(html_root_url = \"x\")]\n", "mod codec;\n", "pub use codec::ProstCodec;\n",
                     "pub(crate) fn decode(buf: &[u8]) {}\n"):
            with self.subTest(tail=tail), self.assertRaises(generate.LicenceError) as ctx:
                generate.build_rust_license_map([{"text": MIT_TEXT + "*/\n\n" + tail, "used_by": USED_BY}])
            self.assertIn("tonic-prost@0.14.9", str(ctx.exception))

    def test_boundary_prose_use_and_indented_words_pass(self):
        prose = MIT_TEXT + "use of this software is at your own risk;\n   fn is not a keyword here\n"
        generate.check_rust_text(prose, USED_BY)


class RunCmd(unittest.TestCase):
    """run_cmd: every tool run has a deadline and fails as LicenceError status 2."""

    def test_positive_stdout_returned(self):
        """A command that exits 0 returns its standard output."""
        out = generate.run_cmd([sys.executable, "-c", "print('ok')"], timeout=30)
        self.assertEqual(out, "ok\n")

    def test_negative_exit_status_refused(self):
        """A non-zero exit becomes LicenceError status 2 naming the exit code."""
        with self.assertRaises(generate.LicenceError) as ctx:
            generate.run_cmd([sys.executable, "-c", "import sys; sys.exit(3)"], timeout=30)
        self.assertEqual(ctx.exception.status, 2)
        self.assertIn("exit 3", str(ctx.exception))

    def test_negative_missing_tool_refused(self):
        """A command that cannot start becomes LicenceError status 2."""
        with tempfile.TemporaryDirectory() as tmpdir:
            missing = str(Path(tmpdir) / "no-such-tool")
            with self.assertRaises(generate.LicenceError) as ctx:
                generate.run_cmd([missing], timeout=30)
        self.assertEqual(ctx.exception.status, 2)

    def test_boundary_deadline_passed_refused(self):
        """A command still running at its deadline is stopped and refused."""
        with self.assertRaises(generate.LicenceError) as ctx:
            generate.run_cmd([sys.executable, "-c", "import time; time.sleep(5)"], timeout=0.2)
        self.assertEqual(ctx.exception.status, 2)
        self.assertIn("timed out", str(ctx.exception))

    def test_boundary_default_deadline_bounded(self):
        """The default deadline is a positive bound, so no call waits forever."""
        self.assertGreater(generate.CMD_TIMEOUT_SECONDS, 0)
        self.assertEqual(generate.run_cmd.__defaults__[-1], generate.CMD_TIMEOUT_SECONDS)


def finished(stdout, stderr="", returncode=0):
    """Return a namespace standing in for the result of a finished command."""
    return types.SimpleNamespace(stdout=stdout, stderr=stderr, returncode=returncode)


class CargoAboutClarification(unittest.TestCase):
    """cargo-about clarification fetch failures retry before licence validation."""

    WARNING = (
        "2026-12-27 11:43:20 \x1b[33m[WARN]\x1b[0m failed to validate all files specified in clarification "
        "for crate tonic-prost 0.14.11: unable to retrieve 'LICENSE' for crate 'tonic-prost 0.14.11' "
        "from remote git host: failed to fetch contents of 'LICENSE' from repo 'https://github.com/grpc/grpc-rust'"
    )
    USED_BY_01411 = ({"crate": {"name": "tonic-prost", "version": "0.14.11"}},)

    def cargo_json(self, text):
        """Return cargo-about JSON containing one tonic-prost licence text."""
        return json.dumps({
            "licenses": [{"text": text, "used_by": self.USED_BY_01411}],
            "crates": [{"package": {"name": "tonic-prost", "version": "0.14.11"}}],
        })

    def collect(self, processes):
        """Return collect_rust output while replacing subprocess and sleep calls."""
        with (
            patch.object(generate, "run_cmd", return_value="cargo-about 0.9.2"),
            patch("generate.subprocess.run", side_effect=processes) as run,
            patch("generate.time.sleep") as sleep,
        ):
            result = generate.collect_rust(Path("/repo"))
        return result, run, sleep

    def test_warning_once_then_clean_uses_second_run(self):
        """A first warning retries once and returns the second run output."""
        processes = [
            finished(self.cargo_json("harmless"), self.WARNING),
            finished(self.cargo_json(MIT_TEXT), ""),
        ]
        result, run, sleep = self.collect(processes)
        self.assertEqual(result[0]["text"], MIT_TEXT)
        self.assertEqual(run.call_count, 2)
        sleep.assert_called_once_with(5)

    def test_warning_twice_then_clean_uses_third_run(self):
        """Two warnings use the two bounded retry pauses before success."""
        processes = [
            finished(self.cargo_json("harmless"), self.WARNING),
            finished(self.cargo_json("still harmless"), self.WARNING),
            finished(self.cargo_json(MIT_TEXT), ""),
        ]
        result, run, sleep = self.collect(processes)
        self.assertEqual(result[0]["text"], MIT_TEXT)
        self.assertEqual(run.call_count, 3)
        self.assertEqual(sleep.call_args_list, [unittest.mock.call(5), unittest.mock.call(15)])

    def test_warning_every_run_raises_status_two_without_terminal_codes(self):
        """Three warnings raise status 2 with the cleaned clarification message."""
        processes = [
            finished("harmless", self.WARNING),
            finished("harmless", self.WARNING),
            finished("harmless", self.WARNING),
        ]
        with (
            patch.object(generate, "run_cmd", return_value="cargo-about 0.9.2"),
            patch("generate.subprocess.run", side_effect=processes) as run,
            patch("generate.time.sleep") as sleep,
            self.assertRaises(generate.LicenceError) as ctx,
        ):
            generate.collect_rust(Path("/repo"))
        self.assertEqual(ctx.exception.status, 2)
        self.assertIn("tonic-prost 0.14.11", str(ctx.exception))
        self.assertIn("after 3 runs", str(ctx.exception))
        self.assertNotIn("\x1b[", str(ctx.exception))
        self.assertEqual(run.call_count, 3)
        self.assertEqual(sleep.call_args_list, [unittest.mock.call(5), unittest.mock.call(15)])

    def test_warning_with_harmless_text_still_repeats(self):
        """A warning forces retries even when its stdout contains no Rust source."""
        processes = [
            finished(self.cargo_json("harmless"), self.WARNING),
            finished(self.cargo_json(MIT_TEXT), ""),
        ]
        result, run, sleep = self.collect(processes)
        self.assertEqual(result[0]["text"], MIT_TEXT)
        self.assertEqual(run.call_count, 2)
        sleep.assert_called_once_with(5)

    def test_rust_source_without_warning_keeps_status_one_error(self):
        """Rust source without the warning keeps the existing status 1 failure."""
        source = MIT_TEXT + "*/\n\nmod codec;\n"
        processes = [finished(self.cargo_json(source), "")]
        with (
            patch.object(generate, "run_cmd", return_value="cargo-about 0.9.2"),
            patch("generate.subprocess.run", side_effect=processes) as run,
            patch("generate.time.sleep") as sleep,
            self.assertRaises(generate.LicenceError) as ctx,
        ):
            generate.collect_rust(Path("/repo"))
        self.assertEqual(ctx.exception.status, 1)
        self.assertIn("contains Rust source", str(ctx.exception))
        self.assertEqual(run.call_count, 1)
        sleep.assert_not_called()

    def test_unrelated_warning_does_not_repeat(self):
        """An unrelated warning does not trigger clarification retries."""
        processes = [finished(
            self.cargo_json(MIT_TEXT), "2026-12-27 11:43:20 [WARN] unused clarification"
        )]
        result, run, sleep = self.collect(processes)
        self.assertEqual(result[0]["text"], MIT_TEXT)
        self.assertEqual(run.call_count, 1)
        sleep.assert_not_called()

    def test_nonzero_exit_is_not_repeated(self):
        """A non-zero cargo-about exit keeps status 2 without retrying."""
        processes = [finished("", "failed", returncode=7)]
        with (
            patch.object(generate, "run_cmd", return_value="cargo-about 0.9.2"),
            patch("generate.subprocess.run", side_effect=processes) as run,
            patch("generate.time.sleep") as sleep,
            self.assertRaises(generate.LicenceError) as ctx,
        ):
            generate.collect_rust(Path("/repo"))
        self.assertEqual(ctx.exception.status, 2)
        self.assertEqual(run.call_count, 1)
        sleep.assert_not_called()


if __name__ == "__main__":
    unittest.main()
