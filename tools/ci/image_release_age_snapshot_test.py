# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Plant deterministic changed-snapshot cases for both release-age read modes."""

from __future__ import annotations

import argparse
import contextlib
import io
import sys
import time
from collections.abc import Iterable, Iterator
from dataclasses import dataclass, field
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))

import image_release_age_check as check_module
from renovate_rules import JudgeResult

CONFIG_TEXT = '{"customManagers": [{"managerFilePatterns": ["managed.env"]}]}'
CONFIG = CONFIG_TEXT.encode("ascii")
EMPTY_CONFIG_TEXT = '{"packageRules": []}'
EMPTY_CONFIG = EMPTY_CONFIG_TEXT.encode("ascii")
DIGEST = "a" * 64
PIN_NAME = "ghcr.io/planted/undated"
PIN_LINE = f"image: {PIN_NAME}:1@sha256:{DIGEST}\n".encode("ascii")
PIN_COMMENT = PIN_LINE + b"# comment\n"
# Short comment lines keep the scan fast; 4 MiB is a whole number of 64-byte lines.
MAX_TEXT = (b"#" * 63 + b"\n") * (check_module.image_pin_check.MAX_BYTES // 64)
OVERSIZED_TEXT = MAX_TEXT + b"\n"
OVERSIZED_BINARY = b"\0" + MAX_TEXT
STABLE_REQUEST = check_module.JudgeRequest(
    config=CONFIG_TEXT,
    names=[],
    records=[],
    record_names=[],
    searched=["managed.env"],
    files={"managed.env": b"stable"},
)
OK_STDOUT = "image_release_age_check: ok (1 images checked, 0 undated covered)"
ADVICE_TEXT = (
    "add a renovate.json packageRule (minimumReleaseAge null for media apps, "
    "overridePackageName to a Docker Hub twin, or timestamp-optional with the "
    "measurement) for each image above"
)
TreeSnapshot = tuple[tuple[str, bytes], ...]


def default_result() -> JudgeResult:
    """Return the default covered `JudgeResult` returned by the stub judge."""
    return JudgeResult((), ("postgres",), None, {})


@dataclass(frozen=True, kw_only=True)
class CaseSpec:
    """Stubbed two-pass snapshots and expected observations for one planted case."""

    read1: TreeSnapshot
    read2: TreeSnapshot
    status: int
    request: check_module.JudgeRequest | None
    result: JudgeResult = field(default_factory=default_result)
    stdout: tuple[str, ...]
    pin_scans: int | None = None


@dataclass(frozen=True)
class RunObservation:
    """Recorded side effects and outputs from one `execute_case` run."""

    status: int
    reads: list[bool]
    sleeps: list[float]
    judged: list[check_module.JudgeRequest]
    pin_scans: int
    stdout: str
    stderr: str


def tree(
    *,
    config: bytes = CONFIG,
    managed: bytes = b"stable",
    unrelated: bytes = b"stable",
    pin: bytes | None = None,
) -> TreeSnapshot:
    """Build one tracked-file snapshot tuple for the stub reader."""
    base: list[tuple[str, bytes]] = [
        ("renovate.json", config),
        ("managed.env", managed),
        ("unrelated.txt", unrelated),
    ]
    if pin is not None:
        base.append(("a.yml", pin))
    return tuple(base)


CASES: dict[str, CaseSpec] = {
    "P1": CaseSpec(
        read1=tree(managed=b"first"),
        read2=tree(managed=b"first", unrelated=b"partial"),
        status=0,
        request=check_module.JudgeRequest(
            config=CONFIG_TEXT,
            names=[],
            records=[],
            record_names=[],
            searched=["managed.env"],
            files={"managed.env": b"first"},
        ),
        stdout=(OK_STDOUT,),
        pin_scans=2,
    ),
    "P2": CaseSpec(
        read1=tree(unrelated=b"churn-1", pin=PIN_LINE),
        read2=tree(unrelated=b"churn-2", pin=PIN_LINE),
        status=3,
        request=check_module.JudgeRequest(
            config=CONFIG_TEXT,
            names=[PIN_NAME],
            records=[],
            record_names=[],
            searched=["managed.env"],
            files={"managed.env": b"stable"},
        ),
        result=JudgeResult((PIN_NAME,), (PIN_NAME,), None, {}),
        stdout=(
            f"image_release_age_check: {PIN_NAME} (a.yml:1)",
            ADVICE_TEXT,
        ),
    ),
    "P3": CaseSpec(
        read1=tree(),
        read2=tree(),
        status=0,
        request=check_module.JudgeRequest(
            config=CONFIG_TEXT,
            names=[],
            records=[],
            record_names=[],
            searched=["managed.env"],
            files={"managed.env": b"stable"},
        ),
        stdout=(OK_STDOUT,),
        pin_scans=1,
    ),
    "P4": CaseSpec(
        read1=tree(managed=b"first"),
        read2=tree(managed=b"second"),
        status=3,
        request=None,
        stdout=("image_release_age_check: tree changed during check: managed.env",),
    ),
    "P5": CaseSpec(
        read1=tree(config=CONFIG),
        read2=tree(config=CONFIG + b"\n"),
        status=3,
        request=None,
        stdout=("image_release_age_check: tree changed during check: renovate.json",),
    ),
    "P6": CaseSpec(
        read1=tree(pin=PIN_LINE),
        read2=tree(pin=PIN_COMMENT),
        status=3,
        request=None,
        stdout=("image_release_age_check: tree changed during check: a.yml",),
    ),
    "P7": CaseSpec(
        read1=tree(unrelated=b"stable\n"),
        read2=tree(unrelated=PIN_LINE),
        status=3,
        request=None,
        stdout=("image_release_age_check: tree changed during check: unrelated.txt",),
        pin_scans=2,
    ),
    "P8": CaseSpec(
        read1=tree(config=EMPTY_CONFIG, pin=PIN_LINE),
        read2=tree(config=EMPTY_CONFIG, pin=PIN_COMMENT),
        status=3,
        request=None,
        stdout=("image_release_age_check: tree changed during check: a.yml",),
    ),
    "P9": CaseSpec(
        read1=tree(config=EMPTY_CONFIG),
        read2=tree(config=EMPTY_CONFIG, unrelated=b"partial"),
        status=0,
        request=check_module.JudgeRequest(
            config=EMPTY_CONFIG_TEXT,
            names=[],
            records=[],
            record_names=[],
            searched=[],
            files={},
        ),
        stdout=(OK_STDOUT,),
    ),
    "P10": CaseSpec(
        read1=tree(pin=PIN_LINE),
        read2=tree(pin=b"# pin removed\n"),
        status=3,
        request=None,
        stdout=("image_release_age_check: tree changed during check: a.yml",),
    ),
    "P11": CaseSpec(
        read1=tree(pin=PIN_LINE),
        read2=tree(),
        status=3,
        request=None,
        stdout=("image_release_age_check: tree changed during check: a.yml",),
    ),
    # Issue 1324 review: unrelated text past MAX_BYTES cannot be classified and refuses.
    "P12": CaseSpec(
        read1=tree(),
        read2=tree(unrelated=OVERSIZED_TEXT),
        status=3,
        request=None,
        stdout=("image_release_age_check: tree changed during check: unrelated.txt (",),
        pin_scans=2,
    ),
    "P13": CaseSpec(
        read1=tree(),
        read2=tree(unrelated=MAX_TEXT),
        status=0,
        request=STABLE_REQUEST,
        stdout=(OK_STDOUT,),
        pin_scans=2,
    ),
    "P14": CaseSpec(
        read1=tree(),
        read2=tree(unrelated=OVERSIZED_BINARY),
        status=0,
        request=STABLE_REQUEST,
        stdout=(OK_STDOUT,),
        pin_scans=2,
    ),
}


def expect(condition: bool, detail: object) -> None:
    """Fail a planted case with DETAIL when CONDITION is false."""
    if not condition:
        raise AssertionError(detail)


def execute_case(spec: CaseSpec, index: bool) -> RunObservation:
    """Run `check_module.main` against SPEC's two snapshots with stubbed collaborators."""
    reads: list[bool] = []
    sleeps: list[float] = []
    judged: list[check_module.JudgeRequest] = []
    pin_scans = 0
    stdout = io.StringIO()
    stderr = io.StringIO()
    original_iter_pins = check_module.image_pin_check.iter_pins

    def reader(
        _root: Path, *, index: bool = False
    ) -> Iterator[check_module.image_pin_check.Content]:
        """Yield the case's stubbed tracked files for pass 1 or pass 2."""
        reads.append(index)
        yield from (spec.read1 if len(reads) == 1 else spec.read2)

    def sleep(seconds: float) -> None:
        """Record any unexpected `time.sleep` call."""
        sleeps.append(seconds)

    def judge(request: check_module.JudgeRequest) -> JudgeResult:
        """Record the request sent to the judge and return the case's stub verdict."""
        judged.append(request)
        return spec.result

    def iter_pins_spy(
        contents: Iterable[check_module.image_pin_check.Content],
    ) -> Iterator[check_module.image_pin_check.Pin]:
        """Count `iter_pins` invocations and delegate to the production scanner."""
        nonlocal pin_scans
        pin_scans += 1
        return original_iter_pins(contents)

    with (
        mock.patch.object(check_module.image_pin_check, "read_contents", reader),
        mock.patch.object(check_module.image_pin_check, "iter_pins", iter_pins_spy),
        mock.patch.object(check_module, "judge_in_child", judge),
        mock.patch.object(time, "sleep", sleep),
        contextlib.redirect_stdout(stdout),
        contextlib.redirect_stderr(stderr),
    ):
        argv = ["--root", "."] + (["--index"] if index else [])
        status = check_module.main(argv)

    return RunObservation(
        status=status,
        reads=reads,
        sleeps=sleeps,
        judged=judged,
        pin_scans=pin_scans,
        stdout=stdout.getvalue(),
        stderr=stderr.getvalue(),
    )


def check_outcome(case: str, index: bool, obs: RunObservation) -> None:
    """Verify exit status, two reads, zero sleeps, judge request, stdout and pin scans."""
    spec = CASES[case]
    expect(obs.status == spec.status, (case, obs.status, obs.stdout))
    expect(obs.reads == [index, index], (case, index, obs.reads))
    expect(not obs.sleeps, (case, obs.sleeps))
    expected_judged = 0 if spec.request is None else 1
    expect(len(obs.judged) == expected_judged, (case, len(obs.judged)))
    if spec.request is not None:
        expect(obs.judged[0] == spec.request, (case, obs.judged[0], spec.request))
    for expected_line in spec.stdout:
        expect(expected_line in obs.stdout, (case, expected_line, obs.stdout))
    if spec.pin_scans is not None:
        expect(
            obs.pin_scans == spec.pin_scans,
            (case, obs.pin_scans, spec.pin_scans),
        )
    expect(not obs.stderr, (case, obs.stderr))


def run_case(case: str, index: bool) -> None:
    """Exercise one stable or changed two-pass snapshot in working-tree or index mode."""
    obs = execute_case(CASES[case], index)
    check_outcome(case, index, obs)
    print(f"ok   snapshot-{case}-{('index' if index else 'worktree')}")


def main() -> None:
    """Run all planted cases, or one selected case for the planted red check."""
    choices = tuple(CASES)
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--case", choices=choices)
    args = parser.parse_args()
    cases = (args.case,) if args.case else choices
    for case in cases:
        for index in (False, True):
            run_case(case, index)


if __name__ == "__main__":
    main()
