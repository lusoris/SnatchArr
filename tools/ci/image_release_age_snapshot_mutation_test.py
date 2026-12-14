# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Replay planted mutants of the release-age snapshot check and its fixture against the snapshot cases."""

from __future__ import annotations

import argparse
import contextlib
import sys
from collections.abc import Callable, Sequence
from dataclasses import replace
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))

import image_release_age_snapshot_test as snapshot

MutationResult = tuple[snapshot.CaseSpec, contextlib.AbstractContextManager[None]]
Mutation = Callable[[snapshot.CaseSpec], MutationResult]


# Plants one retry after a refused changed snapshot.
def retry_on_change(spec: snapshot.CaseSpec) -> MutationResult:
    """Retry one refused changed snapshot and return the later read."""
    original = snapshot.check_module.read_snapshot

    def retry(*args: object, **kwargs: object) -> object:
        """Retry once when the first snapshot reports a changed tree."""
        try:
            return original(*args, **kwargs)
        except snapshot.check_module.RefusedError as exc:
            if not str(exc).startswith("tree changed during check"):
                raise
            return original(*args, **kwargs)

    return spec, mock.patch.object(snapshot.check_module, "read_snapshot", retry)


# Plants unconditional acceptance of changed snapshots.
def accept_change(spec: snapshot.CaseSpec) -> MutationResult:
    """Skip the judged-path snapshot comparison."""
    return spec, mock.patch.object(snapshot.check_module, "check_snapshot_change", lambda *_args, **_kwargs: None)


# Plants config-only path judging.
def config_only_judged(spec: snapshot.CaseSpec) -> MutationResult:
    """Judge only configured Renovate files for changes."""
    return spec, mock.patch.object(
        snapshot.check_module,
        "is_judged_path",
        lambda path, _wanted, _pinned: path in snapshot.check_module.CONFIG_FILES,
    )


# Plants a skipped pass-two pin check.
def no_pass2_pin(spec: snapshot.CaseSpec) -> MutationResult:
    """Skip pin classification during the second snapshot pass."""
    return spec, mock.patch.object(snapshot.check_module, "record_pass2_pin", lambda *_args, **_kwargs: None)


# Plants a reader that returns the first pass bytes again.
def same_bytes_reader(spec: snapshot.CaseSpec) -> MutationResult:
    """Serve the first snapshot bytes again on the second read."""
    return replace(spec, read2=spec.read1), contextlib.nullcontext()


MUTANTS: dict[str, Mutation] = {
    "retry-on-change": retry_on_change,
    "accept-change": accept_change,
    "config-only-judged": config_only_judged,
    "no-pass2-pin": no_pass2_pin,
    "same-bytes-reader": same_bytes_reader,
}

REQUIRED_KILLS: dict[str, tuple[str, ...]] = {
    "retry-on-change": ("P4", "P5", "P6"),
    "accept-change": ("P4", "P5", "P6", "P7", "P8", "P10", "P11"),
    "config-only-judged": ("P4", "P6", "P7"),
    "no-pass2-pin": ("P7", "P12"),
}


def failing_cases(cases: tuple[str, ...], mutant: str | None) -> list[str]:
    """Return case-mode labels whose expected observations fail under MUTANT."""
    failures: list[str] = []
    for case in cases:
        original = snapshot.CASES[case]
        spec, mutation = MUTANTS[mutant](original) if mutant is not None else (original, contextlib.nullcontext())
        for index in (False, True):
            label = f"{case}-{'index' if index else 'worktree'}"
            try:
                with mutation:
                    observation = snapshot.execute_case(spec, index)
                    snapshot.check_outcome(case, index, observation)
            except AssertionError:
                failures.append(label)
    return failures


def refusing_cases(cases: tuple[str, ...]) -> tuple[str, ...]:
    """Return the cases, in the given order, whose expected stdout names a changed tree."""
    return tuple(
        case
        for case in cases
        if any("tree changed during check" in line for line in snapshot.CASES[case].stdout)
    )


def required_cases(mutant: str) -> tuple[str, ...]:
    """Return required case killers for MUTANT."""
    if mutant == "same-bytes-reader":
        return refusing_cases(tuple(snapshot.CASES))
    return REQUIRED_KILLS[mutant]


def survivors(required: tuple[str, ...], failures: Sequence[str]) -> tuple[str, ...]:
    """Return required case names whose worktree run or index run did not fail: a kill needs both modes."""
    failed = set(failures)
    return tuple(
        case for case in required if not {f"{case}-worktree", f"{case}-index"} <= failed
    )


def mutant_verdict(mutant: str, required: tuple[str, ...], failures: Sequence[str]) -> tuple[bool, str]:
    """Return whether every required case killed MUTANT, and its report line."""
    if not required:
        return False, f"FAIL mutant {mutant} has no required killers"
    missing = survivors(required, failures)
    if missing:
        return False, f"FAIL mutant {mutant} survived {','.join(missing)}"
    return True, f"ok   mutant {mutant} killed by {','.join(required)}"


def self_test(cases: tuple[str, ...]) -> int:
    """Check null-mutant, retry-kill, empty-required-set and one-mode-kill harness behavior."""
    failed = False
    null_failures = failing_cases(cases, None)
    if all(not mutant_verdict(name, required_cases(name), null_failures)[0] for name in MUTANTS):
        print("ok   self-test null-mutant survives")
    else:
        print(f"FAIL self-test a null-mutant {','.join(null_failures)}")
        failed = True
    retry_killed, _ = mutant_verdict(
        "retry-on-change",
        required_cases("retry-on-change"),
        failing_cases(refusing_cases(cases), "retry-on-change"),
    )
    if retry_killed:
        print("ok   self-test retry-on-change killed by refusing cases alone")
    else:
        print("FAIL self-test b retry-on-change not killed by refusing cases")
        failed = True
    empty_refused, _ = mutant_verdict("planted-empty", (), ("P4-worktree",))
    if not empty_refused:
        print("ok   self-test empty required set refused")
    else:
        print("FAIL self-test c empty required set accepted")
        failed = True
    one_mode_killed, _ = mutant_verdict("planted-one-mode", ("P4",), ("P4-worktree",))
    if not one_mode_killed:
        print("ok   self-test kill in one mode only refused")
    else:
        print("FAIL self-test d kill in one mode only accepted")
        failed = True
    return int(failed)


def parse_cases(argv: Sequence[str] | None) -> tuple[argparse.Namespace, tuple[str, ...]]:
    """Parse options and return cases remaining after requested drops."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--drop-cases", default="")
    parser.add_argument("--self-test", action="store_true")
    args = parser.parse_args(argv)
    dropped = tuple(filter(None, args.drop_cases.split(",")))
    unknown = tuple(case for case in dropped if case not in snapshot.CASES)
    if unknown:
        parser.error(f"unknown case(s): {', '.join(unknown)}")
    cases = tuple(case for case in snapshot.CASES if case not in dropped)
    return args, cases


def run_baseline(cases: tuple[str, ...]) -> bool:
    """Run every selected case without a mutant and report failed labels."""
    baseline_failures = failing_cases(cases, None)
    for label in baseline_failures:
        print(f"FAIL baseline {label}")
    return bool(baseline_failures)


def run_mutants(cases: tuple[str, ...]) -> bool:
    """Run every mutant and report its observed kills or surviving requirements."""
    failed = False
    for mutant in MUTANTS:
        failures = failing_cases(cases, mutant)
        required = required_cases(mutant)
        passed, line = mutant_verdict(mutant, required, failures)
        print(line)
        failed |= not passed
    return failed


def main(argv: Sequence[str] | None = None) -> int:
    """Run baseline, planted mutants and optional harness self-tests."""
    args, cases = parse_cases(argv)
    if args.self_test:
        return self_test(cases)
    if run_baseline(cases):
        return 1
    return int(run_mutants(cases))


if __name__ == "__main__":
    raise SystemExit(main())
