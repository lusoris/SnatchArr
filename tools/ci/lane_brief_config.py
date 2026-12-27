#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Validate lane-brief refusal patterns and replay their planted cases.

Every target of the Makefile must be refused as well, so a new target cannot slip past the patterns. Every
search with a configured or synthetic pattern (replay of the planted cases, replay mutations, timing
cases and the witnesses) runs in a child process through run_child, which joins the child at a
deadline and kills it when it outlives the deadline, so a catastrophic pattern fails the check instead
of stalling it. A child that dies without a result counts as a failure. The self-test also proves
the deadline for both the replay and the timing phase, and that the timing bound or the deadline
catches every OLD_*_PATTERN and SLOW_SPAN_PATTERN below, which were once too slow.
"""
# Platform (HISS-21): Linux, macOS and Windows; requires python3 with PyYAML. The CI job runs it on Linux
# only, where the host lane runner that applies these patterns runs (.github/workflows/ci.yml).

from __future__ import annotations

import argparse
import contextlib
import io
import multiprocessing
import os
import re
import runpy
import signal
import sys
import tempfile
from collections.abc import Callable
from multiprocessing.sharedctypes import Synchronized
from pathlib import Path
from time import process_time, sleep
from unittest.mock import patch

import yaml

sys.path.insert(0, str(Path(__file__).resolve().parent))

from codacy_config import load_unique

ROOT = Path(__file__).resolve().parents[2]
DEFAULT_CONFIG = ROOT / ".config" / "lane-brief.yaml"
ALLOWED_TOP_LEVEL = {
    "required",
    "required_by_stage",
    "forbidden_by_stage",
    "credential_stub_tests",
    "hot_paths",
    "judge_checks",
    "session_judge_file",
    "hook_deadline_s",
}
STAGES = ("audit", "fix", "impl", "research", "review")
REQUIRED_STAGES = STAGES
MAX_TOP_LEVEL_KEYS = 8
MAX_STAGES = 8
MAX_PATTERNS = 16
CASE_MAX_STAGES = 9
CASE_MAX_PATTERNS = 17
MAX_CASES = 360
# Targets read from the Makefile for the target cases.
MAX_MAKE_TARGETS = 200
MAX_PATTERN_LENGTH = 200
MAX_TIMING_CASES = 38
MAX_TIMING_LENGTHS = 2
# Times are processor time of this process, so waiting for a busy machine does not count. Each size is measured
# TIMING_REPEATS times and the fastest run counts: a disturbance only adds time.
TIMING_REPEATS = 5
# A breach of the timing bound counts only when it is still there after this many separate measurements, each
# size judged by its fastest time so far: a disturbed measurement is replaced, a slow pattern stays slow.
TIMING_ATTEMPTS = 5
# Every printable character of the patterns also becomes a single-character run input, at most this many.
MAX_RUN_CHARACTERS = 96
# Each child process is killed at its deadline, so a backtracking pattern fails the check instead of
# stalling it; the witnesses prove the kill with a short deadline.
TIMING_DEADLINE_S = 300
REPLAY_DEADLINE_S = 60
WITNESS_DEADLINE_S = 10
RUN_DEADLINE_S = 120
# Child status codes: the task passed, failed, found an invalid configuration, was killed at the deadline,
# or measured a violation of the timing bound (a result, unlike CHILD_FAILED, where the child gave none).
CHILD_OK = 0
CHILD_FAILED = 1
CHILD_CONFIG = 2
CHILD_KILLED = 3
CHILD_VIOLATION = 4
CATASTROPHIC_PATTERN = r"(?:a+)+b"
REPLAY_CATASTROPHIC_PATTERN = r"(?:.*)+NEVER_MATCH_THIS"
# The make-line pattern before its prefix words got one path each: exponential on repeated env words.
OLD_ENV_PATTERN = r"(?m)^[ \t]*(?:\$ )?(?:\w+=\S+[ \t]+)*(?:timeout[ \t]+\d+[smhd]?[ \t]+|env(?:[ \t]+\S+)*[ \t]+)*g?make(?=[ \t]|$)"
SLOW_SPAN_PATTERN = r"(?m)^(?:[^`\n]*+`[^`\n]*+`)*[^`\n]*`(?:g?make(?=[ \t`])|[^`\n]*[ \t(;|&/]g?make(?=[ \t`]))[^`\n]*`"
F6_TIMING_UNIT = " /gmake"
# The make-target pattern before its options had a count bound: every "make" restarted a scan of the rest.
OLD_TARGET_PATTERN = r"\bmake(?:[ \t]+-[^\s`]+)*[ \t]+\b(?:verify-all|[\w-]+-verify)\b"
# The separator make-line pattern before its assignment values and options had a length bound:
# every ";" restarted a scan of the rest of the brief.
OLD_SEPARATOR_PATTERN = r"(?m)(?:&&|\|\|?|;|\()[ \t]*+(?:(?:\w++=\S*+|env|sudo|exec|time|timeout|nice|-\S++|\d++\w?+)[ \t]++){0,9}+(?:[\w./-]*/)?g?make(?![ \t]+(?:sure|the|an?|it|each|every|this|that|all)\b)(?=[ \t)]|$)"

# The value of an assignment, from its "=": the one form every pattern with an assignment shares.
ASSIGNMENT_VALUE = r'''=(?:[^\s&|;()"'=]|"[^"\n]*"|'[^'\n]*'|\((?:[^()\n]|\([^()\n]*\))*+\))*+'''
# The same value while an unpaired ")" was a plain character: every "=" restarted a scan of the rest.
OLD_VALUE_PATTERN = (
    r"\S" + ASSIGNMENT_VALUE.replace("|;()", "|;(") + r"\s++(?:[\w./-]*/)?g?make"
)


class ConfigError(ValueError):
    """Report a lane-brief configuration rule violation."""


REFUSE_CASES = (
    (
        "fixture engine line",
        "- audit.txt: `timeout 900 sh .config/lefthook/engine.sh audit --offline` (record rc; want rc 0 and no line naming codacy_opengrep_lock.py). If it cannot run in the sandbox, record its rc and its first five lines; never substitute another command.",
        0,
    ),
    (
        "fixture make span",
        "- C3 `make -n check-release-version` and `make -n workflows-verify` (want rc 0 each; the second prints the `$(MAKE) check-release-version` line and the image-tags lines from main)",
        None,
    ),
    ("fixture make target", "- C4 `make check-release-version` (want rc 0)", None),
    (
        "fixture make prose",
        "- Do not run main's new image-tags check, the Semgrep scan, `make tools-opengrep`, tools/ci/codacy_opengrep_scan.py, the full workflows-verify target or the engine audit: Opengrep is downloaded at run time and the sandbox has no network. The host judge runs them.",
        None,
    ),
    (
        "fixture engine prose",
        "- Never run a formatter in any mode. Do not run the engine audit (`.config/lefthook/engine.sh`), make targets or any repository gate: the host judge runs them.",
        None,
    ),
    ("bare make span", "`make`", 1),
    ("bare make line", "Then run\nmake\nand stop.", 4),
    ("make directory flag and lint target", "`cd api && make -C api lint`", None),
    ("make after assignment", "`FOO=1 make test`", None),
    ("make after timeout", "`timeout 60 make test`", None),
    ("gmake span", "`gmake`", 1),
    ("absolute make path", "`/usr/bin/make check`", None),
    ("engine script in prose", "The path .config/lefthook/engine.sh is forbidden.", 0),
    ("make verify prose", "The brief names make -n workflows-verify.", None),
    ("make verify-all in a sentence", "Run make verify-all at the end.", 2),
    ("make verify-all with eight options", "Run make" + " -k" * 8 + " verify-all.", None),
    ("praetor audit", "praetorctl audit", 3),
    ("praetor gate", "praetorctl gate run", 3),
    ("lefthook run", "lefthook run pre-push", 3),
    ("pre-commit run", "pre-commit run --all-files", 3),
    ("shell fenced make line", "```sh\nmake lint\n```", 7),
    ("assignment then fenced make line", "```\nFOO=1\nmake -C api lint\n```", None),
    ("indented make line", "    make lint", 7),
    ("console prompted py-lint line", "```console\n$ make py-lint\n```", 7),
    (
        "launcher return file condition in list",
        (
            "- `git status --porcelain=v1 --untracked-files=all` lists the two edited paths only (.lane-"
            "evidence/ is ignored; .tmp/lane-return.md if the launcher wrote it)"
        ),
        5,
    ),
    (
        "launcher return file condition afterwards",
        (
            "Afterwards it lists exactly those 4 paths, .lane-"
            "evidence/ entries and .tmp/lane-return.md if present."
        ),
        5,
    ),
    (
        "launcher return file condition lead",
        "If present, .tmp/lane-return.md counts as well.",
        5,
    ),
    (
        "launcher return file condition clause",
        "list .tmp/lane-return.md too when the launcher has written it",
        5,
    ),
    (
        "formatter check command",
        "- `ruff check tools/ci/shell_test_paths_check.py` and `ruff format --check tools/ci/shell_test_paths_check.py` only if a ruff binary is on PATH (say if not); never ruff format without --check.",
        6,
    ),
    ("formatter cargo command", "- `cargo fmt --check` rc 0", 6),
    ("formatter go command", "```sh\ngofmt -l api/\n```", 6),
    ("formatter prettier command", "- `npx prettier --check web/src` rc 0", 8),
    ("formatter imports command", "- `goimports -l .` prints nothing", 6),
    (
        "formatter shfmt command",
        "- `go tool -modfile=tools/go/go.mod shfmt -d tools/ci` prints nothing",
        6,
    ),
    ("python module ruff format", "`python -m ruff format tools`", 6),
    ("make after cd and", "cd api && make lint", 7),
    ("make after sudo", "sudo make check", 7),
    ("fenced make after cd", "```sh\ncd api && make lint\n```", 7),
    ("subshell make", "(cd api; make test)", 7),
    (
        "launcher return file whether",
        ".tmp/lane-return.md, whether it exists or not",
        5,
    ),
    (
        "launcher return file far condition",
        ".tmp/lane-return.md and the notes file, which the launcher writes at the end, only if it ran",
        5,
    ),
    ("prettier file then write span", "`prettier web/src --write`", None),
    ("prettier file then write line", "prettier web/src --write", None),
    ("python module black", "python3 -m black .", None),
    ("black span", "`black .`", 8),
    ("yapf span", "`yapf -i x.py`", 8),
    ("isort span", "`isort .`", 8),
    ("pnpm format alias", "`pnpm --dir web run format`", 9),
    ("npm format alias", "npm run format", 9),
    ("make build after cd and", "cd api && make build", 7),
    ("make after echo semicolon", "echo x; make lint", 7),
    ("make after go build and", "go build ./... && make lint", 7),
    ("make after or", "false || make lint", 7),
    ("env make line", "env make", 4),
    ("env assignment make line", "env VAR=value make lint", 7),
    ("timeout env make line", "timeout 5s env make", 4),
    ("env timeout make after and", "a && env X=1 timeout 60 make lint", 7),
    ("sudo flag make after pipe", "a | sudo -E make lint", 7),
    (
        "return file condition on next line",
        "Write .tmp/lane-return.md with the verdict\nwhen you are done.",
        11,
    ),
    ("env unset make line", "env -u HOME make", 4),
    ("env unset make after and", "cd api && env -u HOME make", 4),
    ("env directory make line", "env -C api make", 4),
    ("env directory make after semicolon", "cd x; env -C api make", 4),
    ("sudo user make line", "sudo -u root make", 4),
    ("sudo user make after or", "a || sudo -u root make", 4),
    ("nohup make line", "nohup make", 4),
    ("nohup make after and", "a && nohup make", 4),
    ("command make line", "command make", 4),
    ("command make after pipe", "a | command make lint", 7),
    ("command substitution value make after and", "cd x && OUT=$(pwd) make", 13),
    ("separator in value make after and", "cd x && A=\"b;c\" make", 13),
    ("nohup env unset make after subshell", "(nohup env -u HOME -C api make)", 4),
    ("nice flag make line", "nice -n 5 make", 4),
    ("absolute make line", "/usr/bin/make lint", 7),
    ("sudo flag absolute make line", "sudo -E /usr/bin/make", 4),
    (
        "return file then condition on next line",
        "Write .tmp/lane-return.md\nonly if you changed any code in this round.",
        11,
    ),
    (
        "condition then return file on next line",
        "If you changed code,\nwrite .tmp/lane-return.md",
        12,
    ),
    ("python module black tools", "python3 -m black tools", 10),
    ("prettier source file", "prettier src/app.js", 10),
    ("prettier directory span", "`prettier web/src`", 10),
    ("prettier dot", "prettier .", 10),
    ("prettier bare directory", "prettier src", 10),
    ("prettier bare directory after and", "cd x && prettier src", 10),
    ("prettier two bare directories", "prettier lib tests", 10),
    ("prettier bare directory in a span", "- `prettier src` rc 0", 10),
    ("prettier bare directory behind npx", "then npx prettier src", 10),
    ("prettier bare directory behind exec", "pnpm exec prettier src > out.txt", 10),
    ("prettier on a vue file", "prettier a.vue", 10),
    ("assignment make with output to a file", "X=1 make > build.log", 13),
    ("assignment make with both streams joined", "X=1 make 2>&1", 13),
    ("assignment make into a pipe", "X=1 make | tee log", 13),
    ("list item make into a pipe", "- make | tee log", 14),
    ("list item make with a next command", "- make && echo done", 14),
    ("run make with output to a file", "Run make > build.log", 14),
    ("run make with both streams joined", "Run make 2>&1", 14),
    ("list item make with errors to a file", "- make 2> errors.log", 14),
    ("pnpm silent format", "pnpm --silent format", 9),
    ("pnpm silent run format", "pnpm --silent run format", 9),
    ("pnpm format script", "pnpm format", 9),
    ("pnpm run silent format", "pnpm run --silent format", 9),
    ("pnpm dir run format line", "pnpm --dir web run format", 9),
    ("nohup env assignment make line", "nohup env X=1 make", 13),
    ("nohup env assignment make after and", "cd x && nohup env X=1 make", 13),
    ("env unset assignment make line", "env -u HOME X=1 make", 13),
    ("env unset assignment make after and", "cd x && env -u HOME X=1 make", 13),
    ("sudo user assignment make after pipe", "a | sudo -u root X=1 make", 13),
    ("assignment make after and", "cd x && X=1 make", 13),
    ("long value 99 make line", "X=" + "a" * 99 + " make", 13),
    ("long value 99 make after and", "cd x && X=" + "a" * 99 + " make", 13),
    ("long value 100 make line", "X=" + "a" * 100 + " make", 13),
    ("long value 100 make after and", "cd x && X=" + "a" * 100 + " make", 13),
    ("long value 5000 make after and", "cd x && X=" + "a" * 5000 + " make", 13),
    ("long quoted value make line", 'X="' + "b;" * 150 + '" make', 13),
    ("long quoted value make after and", 'cd x && X="' + "b;" * 150 + '" make', 13),
    ("long substitution value make line", "X=$(" + "b" * 150 + ") make", 13),
    (
        "long substitution value make after and",
        "cd x && X=$(" + "b" * 150 + ") make",
        13,
    ),
    (
        "long value env unset make after and",
        "cd x && env -u HOME X=" + "a" * 150 + " make",
        13,
    ),
    ("long value nohup env make line", "nohup env X=" + "a" * 150 + " make", 13),
    ("wrapped substitution value", "cd x && env X=$(pwd) make", 13),
    ("sudo user substitution value", "cd x && sudo -u u X=$(pwd) make", 13),
    ("env unset substitution value", "cd x && env -u HOME X=$(pwd) make", 13),
    (
        "nohup double-quoted parenthesis value",
        'cd x && nohup X="a(b)" make',
        13,
    ),
    (
        "command single-quoted parenthesis value",
        "cd x && command X='a(b)' make",
        13,
    ),
    ("double-quoted parenthesis value", 'cd x && X="a(b)" make', 13),
    ("single-quoted parenthesis value", "cd x && X='a(b)' make", 13),
    ("nested substitution value", "cd x && X=$(dirname $(pwd)) make", 13),
    ("quoted value with a space on a line", 'X="a b" make', 13),
    ("substitution value with a space on a line", "X=$(git log -1) make", 13),
    ("quote inside the other quotes", "cd x && X='a \"b' make", 13),
    ("quotes in the middle of a value", 'cd x && X=a"b c"d make', 13),
    ("empty value", "X= make", 13),
    ("assignment before timeout", "X=1 timeout 60 make", 13),
    ("assignment before nice and time", "cd x && X=1 nice -n 5 time make", 13),
    ("equals sign in a value", "GOFLAGS=-mod=mod make", 13),
    ("assignment without a separator", "then run X=1 make", 13),
    ("assignment before env unset", "cd x && X=1 env -u HOME make", 13),
    (
        "substitution value before wrappers",
        "X=$(pwd) nohup env -C api make",
        13,
    ),
    ("make list item", "- make lint", 7),
    ("make numbered item", "1. make lint", 7),
    ("make quoted line", "> make lint", 7),
    ("make in a sentence", "Run make lint.", 7),
    ("make as an argument", "xargs make lint", 7),
    ("make in a shell string", "bash -c 'make lint'", 7),
    ("make all after and", "cd api && make all", 7),
    ("make all in a subshell", "(make all)", 7),
    ("make two targets", "make lint py-lint", 7),
    ("make target then prose", "make lint and record its rc", 7),
    ("make short option", "make -j4", 14),
    ("make long option", "make --keep-going", 14),
    ("make variable", "make V=1", 14),
    ("bare make before a semicolon", "cd api && make; echo $?", 4),
    ("bare make then prose", "cd api && make and record its rc", 4),
    ("exec bare make", "exec make", 4),
    ("time bare make", "time make", 4),
    ("return file condition line with a colon", "If you changed code:\nwrite .tmp/lane-return.md", 12),
    ("return file unless", "Write .tmp/lane-return.md unless the apply failed.", 5),
    ("return file in case", "Write .tmp/lane-return.md in case of a finding.", 5),
    ("return file optionally", "This is optional .tmp/lane-return.md", 5),
    ("formatter go fmt ./...", "go fmt ./...", 6),
    ("formatter golangci-lint fmt", "golangci-lint fmt", 6),
    ("formatter gofumpt -l .", "gofumpt -l .", 6),
    ("formatter rustfmt src/lib.rs", "rustfmt src/lib.rs", 6),
    ("formatter autopep8 x.py", "autopep8 x.py", 8),
    ("formatter clang-format x.c", "clang-format x.c", 8),
    ("formatter stylua x.lua", "stylua x.lua", 8),
    ("formatter dprint fmt", "dprint fmt", 8),
    ("formatter deno fmt", "deno fmt", 8),
    ("formatter biome format", "biome format", 8),
    ("formatter yarn format", "yarn format", 9),
    ("formatter bun run format", "bun run format", 9),
    ("formatter black x.pyi", "black x.pyi", 8),
    ("bare make then then", "make then push", 4),
    ("make target then then", "make lint then push", 7),
    ("prettier on a css file", "prettier a.css", 10),
    ("prettier on a html file", "prettier a.html", 10),
    ("prettier on a json file", "prettier a.json", 10),
    ("prettier on a svelte file", "prettier a.svelte", 10),
    ("prettier on a ts file", "prettier a.ts", 10),
    ("return file then unless on next line", "Write .tmp/lane-return.md\nunless a gate fails.", 11),
    ("return file then whether on next line", "Write .tmp/lane-return.md\nwhether a gate fails.", 11),
    ("return file then in case on next line", "Write .tmp/lane-return.md\nin case a gate fails.", 11),
    ("Unless on the line before the return file", "Unless a gate fails\nwrite .tmp/lane-return.md", 12),
    ("When on the line before the return file", "When a gate fails\nwrite .tmp/lane-return.md", 12),
    ("Whether on the line before the return file", "Whether a gate fails\nwrite .tmp/lane-return.md", 12),
    ("In case on the line before the return file", "In case a gate fails\nwrite .tmp/lane-return.md", 12),
    ("assignment before command", "X=1 command make", 13),
    ("assignment before exec", "X=1 exec make", 13),
    ("assignment before sudo", "X=1 sudo make", 13),
    ("target before to", "Run make lint to it.", 15),
    ("target before in", "Run make lint in it.", 15),
    ("target before on", "Run make lint on it.", 15),
    ("target before or", "Run make lint or it.", 15),
    ("target before with", "Run make lint with it.", 15),
    ("target before for", "Run make lint for it.", 15),
    ("target before before", "Run make lint before it.", 15),
    ("target before after", "Run make lint after it.", 15),
    ("target before first", "Run make lint first it.", 15),
    ("target before locally", "Run make lint locally it.", 15),
    ("hyphenated target before a word", "Run make py-lint to check your work.", 15),
    ("variable with a digit", "Run make E2E=1 e2e-smoke.", 14),
    ("version variable", "make K8S_VERSION=1.35 e2e-chart-install", 14),
    ("span `make; echo $?`", "Run `make; echo $?`", 1),
    ("span `make|tee log`", "Run `make|tee log`", 1),
    ("span `make>log`", "Run `make>log`", 1),
    ("span `make<in`", "Run `make<in`", 1),
    ("span `make&`", "Run `make&`", 1),
    ("span `bash -c 'make'`", "Run `bash -c 'make'`", 1),
    ("span `sh -c \"make\"`", "Run `sh -c \"make\"`", 1),
    ("file name in backticks on the next line", "If you changed code, write\n`.tmp/lane-return.md`.", 12),
    ("digit on the next line", "Write .tmp/lane-return.md\n2 rows, only if you changed code.", 11),
    ("backtick condition on the next line", "Write `.tmp/lane-return.md`\n`only` if blocked", 11),
    ("distant condition before the file", "If you changed any code or test file during this round, write .tmp/lane-return.md.", 5),
    ("distant condition after the file", "Write .tmp/lane-return.md with the verdict, the rc of every check, the changed paths and open points, but only if you changed code.", 5),
    ("distant condition on the next line", "Write .tmp/lane-return.md\nand list each changed path there if you changed any.", 11),
    ("distant condition on the line before", "If you changed any code or test file during this round or left one of the findings open,\nwrite the rows of the self-review to .tmp/lane-return.md.", 12),
    ("bare make before a pipe", "make | tee build.log", 4),
    ("bare make before a redirect", "cd api && make > build.log", 4),
    ("bare make before 2>", "make 2>&1", 4),
    ("clang-format with a version", "clang-format-18 -i x.c", 8),
    ("target with a middle -side", "make server-side-check", 7),
    ("bare make list item", "- make", 14),
    ("bare make numbered item", "1. make", 14),
    ("bare make checkbox item", "- [ ] make", 14),
    ("bare make item then and", "- make and report its rc", 14),
    ("run make", "Run make", 14),
    ("run make with a full stop", "Please run make.", 14),
    ("run make with a comma", "Run make, then commit.", 14),
    ("run make list item", "- run make", 14),
)
ACCEPT_CASES = (
    (
        "negated prose",
        "- Do not run the engine audit, make targets or any repository gate: the host judge runs them.",
    ),
    (
        "admitted test script",
        "praetorctl admit --local --label x -- bash tools/ci/func_headers_check_test.sh",
    ),
    (
        "make prose without command",
        "Make sure the self-test fails first; make the planted case fail.",
    ),
    ("remake span", "`python3 -I tools/ci/remake_check.py --self-test`"),
    ("cmake span", "```sh\ncmake -B build\n```"),
    ("MAKE substitution", "`$(MAKE) check-release-version` and Makefile:723"),
    ("go tool span", "`go tool -modfile=tools/go/go.mod shfmt --to-json`"),
    ("git diff span", "`git diff --check`"),
    ("make between spans", "`foo` and then make sure `bar`"),
    (
        "target named in words",
        "The check-release-version target is named in words without backticks.",
    ),
    ("make sure list item", "- make sure all boundaries are covered."),
    ("capitalized make sure", "Make sure all boundaries are covered."),
    ("python remaking script", "```sh\npython3 tools/ci/remake_check.py\n```"),
    ("makefile word", "makefile documents the expected target."),
    (
        "launcher return file named without condition",
        "Also write: .tmp/lane-return.md (the self-review rows the launcher asks for).",
    ),
    (
        "status return file named without condition",
        (
            "- status.txt: `git status --porcelain=v1 --untracked-files=all` lists the 4 carried paths, .lane-"
            "evidence/ and .tmp/lane-return.md only."
        ),
    ),
    (
        "return paths named without condition",
        "lists the four step-0 paths only, not counting .tmp/lane-return.md",
    ),
    (
        "return file in return list",
        (
            "return: .lane-"
            "evidence/1447-dp-r2/notes.md (Step 0 and Step 1 output, changed paths, each check with its rc) and .tmp/lane-return.md; no commit, no push."
        ),
    ),
    (
        "apply failure prose",
        "If the apply fails, stop and return blocked with its output.",
    ),
    (
        "ruff check command",
        "- `ruff check --no-cache tools/ci/lane_brief_config.py` rc 0",
    ),
    ("formatter ban prose", "- Never run a formatter in any mode."),
    ("prettier layout prose", "a prettier layout of the table"),
    ("prettier layout prose at a line end", "this gives a prettier layout"),
    ("prettier prose at a line start", "prettier layout of the table, then stop"),
    ("prettier comparison at a line start", "prettier than before"),
    ("prettier version prose", "the lock file pins prettier 3.9.4"),
    ("assignment make before a number", "X=1 make 2 files"),
    ("list item make before a number", "- make 2 files"),
    (
        "patch apply command",
        "`git apply .cache/lane-input/1404-r3-ruff-format.patch`",
    ),
    ("clippy command", "- `cargo clippy -D warnings` rc 0"),
    ("formatted carry prose", "the formatted carry patch keeps the layout"),
    ("shfmt json command", "`go tool -modfile=tools/go/go.mod shfmt --to-json`"),
    ("prettier ignore command", "- `sh ../tools/ci/prettier_ignore_test.sh` rc 0"),
    ("black box prose", "the black box test"),
    ("make sure after semicolon", "Make sure; make sure it works"),
    (
        "return file then a conditional list item",
        "Also write .tmp/lane-return.md.\n- If the apply fails, stop and return blocked.",
    ),
    ("pnpm lint script", "`pnpm --dir web run lint`"),
    ("format word prose", "pnpm output keeps its format"),
    (
        "return file then period",
        "Write .tmp/lane-return.md with the verdict.",
    ),
    (
        "return file period then condition",
        "Write .tmp/lane-return.md.\nIf the apply fails, stop.",
    ),
    (
        "condition period then return file",
        "If the apply fails, stop.\nWrite .tmp/lane-return.md",
    ),
    (
        "condition list item then return file item",
        "- If the apply fails, stop\n- write .tmp/lane-return.md",
    ),
    (
        "make verbs in prose",
        "Make sure; make the case fail; make each case red.",
    ),
    ("prettier comparison prose", "a prettier layout, prettier than before."),
    ("env word prose", "env names the variable that make reads"),
    ("env unset without make after and", "cd api && env -u HOME echo hi"),
    ("redirect before make word", "the log of cmd 2>&1 make is empty"),
    ("nohup prose after semicolon", "run it; nohup make sure it works"),
    ("make sure on a wrapped line", "Run the planted case first and\nmake sure it fails."),
    ("make the case fail on an indented line", "  make the planted case fail first."),
    ("make no change on its own line", "make no other change."),
    ("make no change after semicolon", "fix the test; make no other change."),
    ("make no change list item", "- make no other change."),
    ("run make ban", "Do not run make. Never run make."),
    ("run make sure prose", "after the run make sure it is clean"),
    (
        "return file sentence then a condition sentence",
        "Write .tmp/lane-return.md. If the apply fails, stop.",
    ),
    (
        "return file colon list with whether",
        "Write .tmp/lane-return.md: verdict, rc of each check, and whether the tree is clean.",
    ),
    (
        "return file semicolon then a condition",
        "Also write .tmp/lane-return.md; if a check fails, record its rc there.",
    ),
    (
        "condition sentence then return file sentence",
        "Say when there are none. Return .tmp/lane-return.md with findings.",
    ),
    (
        "return file sentence then a condition on the next line",
        "Write .tmp/lane-return.md. Then stop\nif the apply fails.",
    ),
    (
        "condition on one line then a return file sentence on the next",
        "If the apply fails, stop\nand say so. Write .tmp/lane-return.md",
    ),
    ("command make sure after and", "a && command make sure of it"),
    ("pnpm silent lint script", "pnpm --silent run lint"),
    ("assignment make sure after and", "cd x && X=1 make sure it works"),
    ("long value echo after and", "cd x && X=" + "a" * 100 + " echo hi"),
    ("long value make sure after and", "cd x && X=" + "a" * 100 + " make sure it works"),
    ("env unset assignment echo after and", "cd x && env -u HOME X=1 echo hi"),
    ("nohup env assignment make sure after and", "cd x && nohup env X=1 make sure of it"),
    ("quoted value echo", 'cd x && X="a(b)" echo make'),
    ("substitution value echo", "cd x && env X=$(pwd) echo hi"),
    ("quoted value make sure", 'X="a(b)" make sure it works'),
    ("make named inside a value", 'X="run make" go test ./...'),
    ("makefile after a value", "X=$(pwd) makefile"),
    ("makeinfo after a value and wrapper", "X=1 env makeinfo doc.texi"),
    ("unset variable named make", "X=1 env -u make printenv"),
    ("prose: make all tests pass", "make all tests pass"),
    ("prose: make both tests pass", "make both tests pass"),
    ("prose: make them pass", "make them pass"),
    ("prose: make those edits", "make those edits"),
    ("prose: make changes to foo.go", "make changes to foo.go"),
    ("prose: make any change needed", "make any change needed"),
    ("prose: make only the listed edits", "make only the listed edits"),
    ("prose: make your changes in api/", "make your changes in api/"),
    ("prose: make tests deterministic", "make tests deterministic"),
    ("prose: make Foo return an error", "make Foo return an error"),
    ("prose: x=1 make no change", "x=1 make no change"),
    ("prose: N=3 make three attempts", "N=3 make three attempts"),
    ("prose: make test output shorter", "make test output shorter"),
    ("prose: make docs-only changes, no others", "make docs-only changes, no others"),
    ("prose: a | b | make", "a | b | make"),
    ("condition clause ended by a colon", "If this fails: stop\nwrite .tmp/lane-return.md"),
    ("return file then a colon clause", "Write .tmp/lane-return.md\nThen: if a check fails, stop."),
    ("return file then a semicolon clause", "Write .tmp/lane-return.md\nThen; if a check fails, stop."),
    ("prose: make docs-only.", "make docs-only."),
    ("prose: make it warning-free, then make lint-free.", "make it warning-free, then make lint-free."),
    ("prose: make client-side.", "make client-side."),
    ("accepted: Keep the files gofmt-clean.", "Keep the files gofmt-clean."),
    ("accepted: keep the layout of rustfmt.toml", "keep the layout of rustfmt.toml"),
    ("accepted: the .clang-format file stays", "the .clang-format file stays"),
    ("accepted: web: eslint, prettier - both run on the ", "web: eslint, prettier - both run on the host"),
    ("accepted: make follow-up commits small", "make follow-up commits small"),
    ("numbered item after a condition line", "If the apply fails, stop\n1. write .tmp/lane-return.md"),
    ("code fence after a condition line", "If the apply fails, stop\n```text\n.tmp/lane-return.md"),
    ("heading after a condition line", "If the apply fails, stop\n# .tmp/lane-return.md"),
    ("accepted: make read-only for now", "make read-only for now"),
    ("accepted: make lint-free first", "make lint-free first"),
    ("accepted: make client-side in web", "make client-side in web"),
    ("git option before the return file", "git --no-optional-locks status lists .tmp/lane-return.md"),
    ("adjective with two hyphens", "make docs-read-only."),
)
TIMING_UNITS = (
    "`",
    "`make ",
    "`a` ",
    "`a make",
    F6_TIMING_UNIT,
    "make --flag ",
    "-make ",
    "make ",
    "if ",
    ".tmp/lane-return.md ",
    "ruff ",
    "praetorctl ",
    "lefthook ",
    "letters",
    "`a\n",
    "`a` `make ",
    "`a``",
    "cd a && ",
    "sudo ",
    "prettier ",
    "npx prettier ",
    "pnpm --a ",
    "black ",
    "lane-return.md if ",
    "env ",
    "&& env ",
    "; make ",
    "a/",
    "if a\n",
    "lane-return.md a\n",
    ";X=",
    ";-X",
    ';X="',
    "(X=(",
    "(X=)",
    "=((a)",
    "'\"(X=",
    "X='X=-u -u ",
)
TIMING_LENGTHS = (16384, 65536)


def config_path(argument: str | None) -> Path:
    """Resolve a configuration argument relative to the repository root."""
    if argument is None:
        return DEFAULT_CONFIG
    candidate = Path(argument)
    return candidate if candidate.is_absolute() else ROOT / candidate


def yaml_config(stages: tuple[str, ...], patterns: list[str]) -> str:
    """Build a small synthetic lane-brief YAML document."""
    if len(stages) > CASE_MAX_STAGES or len(patterns) > CASE_MAX_PATTERNS:
        raise ValueError("synthetic config exceeds case bounds")
    lines = ["forbidden_by_stage:"]
    for stage in stages:
        lines.append(f"  {stage}:")
        for pattern in patterns:
            lines.append(f"    - '{pattern}'")
    return "\n".join(lines) + "\n"


def validate_top_level(raw: object, path: Path) -> dict[object, object]:
    """Check document shape and top-level keys within fixed bounds."""
    if not isinstance(raw, dict):
        raise ConfigError(f"{path}: top-level document must be a mapping")
    if len(raw) > MAX_TOP_LEVEL_KEYS:
        raise ConfigError(f"{path}: more than {MAX_TOP_LEVEL_KEYS} top-level keys")
    for key in raw:
        if key not in ALLOWED_TOP_LEVEL:
            raise ConfigError(f"{path}: unknown top-level key {key!r}")
    return raw


def validate_stage_names(
    section: dict[object, object], path: Path, require_all: bool
) -> dict[object, object]:
    """Check stage count, names and required default stages."""
    if len(section) > MAX_STAGES:
        raise ConfigError(f"{path}: more than {MAX_STAGES} stages")
    for stage in section:
        if stage not in STAGES:
            raise ConfigError(f"{path}: unknown stage {stage!r}")
    if require_all:
        for stage in REQUIRED_STAGES:
            if stage not in section:
                raise ConfigError(f"{path}: missing required stage {stage!r}")
    return section


def stage_mapping(raw: object, path: Path, require_all: bool) -> dict[object, object]:
    """Validate document and stage mappings in host refusal order."""
    if not isinstance(raw, dict):
        raise ConfigError(f"{path}: top-level document must be a mapping")
    document = raw
    section = document.get("forbidden_by_stage")
    if not isinstance(section, dict):
        raise ConfigError(f"{path}: forbidden_by_stage must be a mapping")
    section = validate_stage_names(section, path, require_all)
    validate_top_level(document, path)
    return section


def compile_stage(stage: object, patterns: object, path: Path) -> list[re.Pattern[str]]:
    """Validate and compile one stage's bounded pattern list."""
    if not isinstance(patterns, list):
        raise ConfigError(f"{path}: stage {stage!r} pattern list is not a list")
    if len(patterns) > MAX_PATTERNS:
        raise ConfigError(
            f"{path}: stage {stage!r} has more than {MAX_PATTERNS} patterns"
        )
    regexes: list[re.Pattern[str]] = []
    for pattern in patterns:
        if not isinstance(pattern, str) or not pattern:
            raise ConfigError(
                f"{path}: stage {stage!r} has an empty or non-string pattern"
            )
        if len(pattern) > MAX_PATTERN_LENGTH:
            raise ConfigError(
                f"{path}: stage {stage!r} has a pattern over {MAX_PATTERN_LENGTH} characters"
            )
        if pattern.isspace():
            raise ConfigError(f"{path}: stage {stage!r} has a whitespace-only pattern")
        try:
            regexes.append(re.compile(pattern))
        except (re.error, OverflowError) as err:
            raise ConfigError(
                f"{path}: stage {stage!r} has an invalid regex: {err}"
            ) from err
    return regexes


def validate_raw(
    raw: object, path: Path, require_all: bool
) -> dict[str, list[re.Pattern[str]]]:
    """Validate a parsed configuration and compile each declared pattern list."""
    section = stage_mapping(raw, path, require_all)
    compiled: dict[str, list[re.Pattern[str]]] = {}
    for stage in section:
        compiled[str(stage)] = compile_stage(stage, section[stage], path)
    return compiled


def load_validated(path: Path, require_all: bool) -> dict[str, list[re.Pattern[str]]]:
    """Read and validate one lane-brief configuration file."""
    try:
        raw = load_unique(path.read_text(encoding="utf-8"))
    except yaml.YAMLError as err:
        detail = "duplicate key" if "duplicate key" in str(err) else "invalid YAML"
        raise ConfigError(f"{path}: {detail}: {err}") from err
    except (OSError, UnicodeDecodeError) as err:
        raise ConfigError(f"{path}: cannot read configuration: {err}") from err
    return validate_raw(raw, path, require_all)


def match_indexes(patterns: list[re.Pattern[str]], text: str) -> list[int]:
    """Return every matching index in a bounded pattern list."""
    if len(patterns) > CASE_MAX_PATTERNS:
        raise ValueError("compiled pattern list exceeds bound")
    matches: list[int] = []
    for index, pattern in enumerate(patterns):
        if pattern.search(text):
            matches.append(index)
    return matches


def makefile_targets(text: str) -> list[str]:
    """Return the explicit target names of a Makefile, each name of a rule that lists several."""
    joined = text.replace("\\\n", " ")
    heads = re.findall(r"(?m)^([^\s#:=][^#:=\n]*)::?(?![:=])", joined)
    words = {word for head in heads for word in head.split()}
    names = sorted(word for word in words if re.fullmatch(r"[A-Za-z0-9][\w-]*", word))
    if not 0 < len(names) <= MAX_MAKE_TARGETS:
        raise ValueError(f"{len(names)} make targets, wanted 1 to {MAX_MAKE_TARGETS}")
    return names


def makefile_failures(
    compiled: dict[str, list[re.Pattern[str]]], targets: list[str]
) -> list[str]:
    """Return one failure for every target form that a stage does not refuse."""
    if len(targets) > MAX_MAKE_TARGETS or len(compiled) > MAX_STAGES:
        raise ValueError("make target cases exceed bound")
    failures: list[str] = []
    for target in targets:
        for text in (f"make {target}", f"Run make {target}.", f"x; make {target} 2>&1"):
            reason = replay_reason(compiled, text, True, None)
            if reason is not None:
                failures.append(f"FAIL Makefile target {text!r}: {reason}")
    return failures


def makefile_replay(compiled: dict[str, list[re.Pattern[str]]]) -> list[str]:
    """Replay the targets of the repository Makefile and print the outcome."""
    targets = makefile_targets((ROOT / "Makefile").read_text(encoding="utf-8"))
    failures = makefile_failures(compiled, targets)
    for failure in failures:
        print(failure)
    if not failures:
        print(f"ok   all {len(targets)} Makefile targets refused")
    return failures


def replay_reason(
    compiled: dict[str, list[re.Pattern[str]]],
    text: str,
    should_refuse: bool,
    unique: int | None,
) -> str | None:
    """Return the first mismatch against stage-wide host semantics."""
    if len(compiled) > MAX_STAGES:
        return "compiled stage mapping exceeds bound"
    for stage, stage_patterns in compiled.items():
        matches = match_indexes(stage_patterns, text)
        if should_refuse and not matches:
            return f"{stage} has no matching pattern"
        if not should_refuse and matches:
            return f"{stage} matched pattern {matches[0]}"
        if unique is not None and matches != [unique]:
            return f"{stage} matched {matches}, wanted only pattern {unique}"
    return None


def replay_case_table(
    compiled: dict[str, list[re.Pattern[str]]],
    cases: tuple[tuple[str, str, int | None], ...],
    should_refuse: bool,
    emit: bool,
) -> list[str]:
    """Run one bounded case table and return printed failure messages."""
    if len(cases) > MAX_CASES:
        raise ValueError("case table exceeds bound")
    failures: list[str] = []
    for name, text, unique in cases:
        reason = replay_reason(compiled, text, should_refuse, unique)
        if reason is None:
            if emit:
                print(f"ok   {name}")
        else:
            failure = f"FAIL {name}: {reason}"
            if emit:
                print(failure)
            failures.append(failure)
    return failures


def witness_failures(
    compiled: dict[str, list[re.Pattern[str]]],
    emit: bool,
) -> list[str]:
    """Require a single-pattern refusal witness for each stage pattern."""
    failures: list[str] = []
    if len(compiled) > MAX_STAGES:
        return ["FAIL pattern witness coverage: stage mapping exceeds bound"]
    if len(REFUSE_CASES) > MAX_CASES:
        return ["FAIL pattern witness coverage: case table exceeds bound"]
    for stage, patterns in compiled.items():
        if len(patterns) > CASE_MAX_PATTERNS:
            failures.append(
                f"FAIL pattern witness coverage {stage}: pattern list exceeds bound"
            )
            continue
        witnessed = {unique for _, _, unique in REFUSE_CASES if unique is not None}
        missing = [index for index in range(len(patterns)) if index not in witnessed]
        if missing:
            failure = f"FAIL pattern witness coverage {stage}: missing {missing}"
            if emit:
                print(failure)
            failures.append(failure)
        else:
            if emit:
                print(f"ok   pattern witness coverage {stage}")
    return failures


def replay_cases(
    compiled: dict[str, list[re.Pattern[str]]], emit: bool = True
) -> list[str]:
    """Replay refusal and acceptance cases and return all failure reasons."""
    if len(REFUSE_CASES) + len(ACCEPT_CASES) > MAX_CASES:
        raise ValueError("replay case tables exceed bound")
    failures = replay_case_table(compiled, REFUSE_CASES, True, emit)
    accept_table = tuple((name, text, None) for name, text in ACCEPT_CASES)
    failures.extend(replay_case_table(compiled, accept_table, False, emit))
    failures.extend(witness_failures(compiled, emit))
    return failures


def stage_validator_cases() -> list[tuple[str, str, bool, str | None]]:
    """Build bounded stage and document shape refusal cases."""
    valid = yaml_config(("audit",), ["a"])
    unknown_eight = yaml_config(STAGES + ("ci_debugging", "plan", "verify"), ["a"])
    nine = yaml_config(STAGES + ("one", "two", "three", "four"), ["a"])
    return [
        ("valid one-stage config", valid, True, None),
        (
            "unknown top-level key",
            "mystery: {}\n" + valid,
            False,
            "unknown top-level key",
        ),
        ("unknown stage", yaml_config(("unknown",), ["a"]), False, "unknown stage"),
        (
            "ci_debugging stage key",
            yaml_config(("ci_debugging",), ["a"]),
            False,
            "unknown stage",
        ),
        ("plan stage key", yaml_config(("plan",), ["a"]), False, "unknown stage"),
        ("verify stage key", yaml_config(("verify",), ["a"]), False, "unknown stage"),
        ("eight keys refused as unknown", unknown_eight, False, "unknown stage"),
        ("nine keys refused for count", nine, False, "more than 8 stages"),
        ("five stages accepted", yaml_config(STAGES, ["a"]), True, None),
        (
            "nine top-level keys refused for count",
            "".join(f"extra{index}: 1\n" for index in range(MAX_TOP_LEVEL_KEYS)) + valid,
            False,
            "more than 8 top-level keys",
        ),
    ]


def pattern_validator_cases() -> list[tuple[str, str, bool, str | None]]:
    """Build bounded pattern shape, count and compilation cases."""
    return [
        (
            "stage list is not a list",
            "forbidden_by_stage:\n  audit: nope\n",
            False,
            "pattern list is not a list",
        ),
        (
            "17 patterns refused",
            yaml_config(("audit",), ["a"] * 17),
            False,
            "more than 16 patterns",
        ),
        (
            "non-string pattern",
            "forbidden_by_stage:\n  audit:\n    - 1\n",
            False,
            "non-string pattern",
        ),
        (
            "empty pattern",
            "forbidden_by_stage:\n  audit:\n    - ''\n",
            False,
            "empty or non-string pattern",
        ),
        (
            "single tab is whitespace only",
            yaml_config(("audit",), ["\t"]),
            False,
            "whitespace-only pattern",
        ),
        (
            "201 characters refused",
            yaml_config(("audit",), ["a" * 201]),
            False,
            "over 200 characters",
        ),
        ("invalid regex", yaml_config(("audit",), ["["]), False, "invalid regex"),
        (
            "overflow regex",
            yaml_config(("audit",), ["a{4294967296}"]),
            False,
            "invalid regex",
        ),
        ("16 patterns accepted", yaml_config(("audit",), ["a"] * 16), True, None),
        (
            "200 characters accepted",
            yaml_config(("audit",), ["a" * 200]),
            True,
            None,
        ),
    ]


def entry_validator_cases() -> list[tuple[str, str, bool, str | None]]:
    """Build bounded duplicate-key and lexical entry cases."""
    return [
        (
            "duplicate key",
            "forbidden_by_stage: {}\nforbidden_by_stage: {}\n",
            False,
            "duplicate key",
        ),
    ]


def validator_cases() -> list[tuple[str, str, bool, str | None]]:
    """Return all bounded validator cases with exact refusal witnesses."""
    cases = stage_validator_cases()
    cases.extend(pattern_validator_cases())
    cases.extend(entry_validator_cases())
    if len(cases) > MAX_CASES:
        raise ValueError("validator case table exceeds bound")
    return cases


def run_validator_cases() -> int:
    """Write synthetic configs and assert acceptance or refusal reason."""
    cases = validator_cases()
    if len(cases) > MAX_CASES:
        raise ValueError("validator case table exceeds bound")
    failed = 0
    with tempfile.TemporaryDirectory() as directory:
        base = Path(directory)
        for index, (name, text, should_accept, expected) in enumerate(cases):
            path = base / f"case-{index}.yaml"
            path.write_text(text, encoding="utf-8")
            try:
                load_validated(path, require_all=False)
                actual = None
            except ConfigError as err:
                actual = str(err)
            valid = (
                actual is None
                if should_accept
                else actual is not None and expected in actual
            )
            if valid:
                print(f"ok   {name}")
            else:
                print(
                    f"FAIL {name}: wanted {'acceptance' if should_accept else expected}, got {actual}"
                )
                failed += 1
    return failed


def required_stage_check() -> int:
    """Prove a configuration without every required stage is refused when all stages are required."""
    with tempfile.TemporaryDirectory() as directory:
        path = Path(directory) / "lane-brief.yaml"
        path.write_text(yaml_config(STAGES[:-1], ["a"]), encoding="utf-8")
        try:
            load_validated(path, require_all=True)
            reason = "no refusal"
        except ConfigError as err:
            reason = str(err)
    passed = f"missing required stage {STAGES[-1]!r}" in reason
    print(f"{'ok   ' if passed else 'FAIL '} missing required stage refused: {reason}")
    return 0 if passed else 1


def repository_patterns() -> list[str]:
    """Read the default pattern list for synthetic replay mutations."""
    raw = load_unique(DEFAULT_CONFIG.read_text(encoding="utf-8"))
    section = raw.get("forbidden_by_stage")
    if not isinstance(section, dict) or not section:
        raise ConfigError(f"{DEFAULT_CONFIG}: no patterns for replay self-checks")
    patterns = section[STAGES[0]]
    if not isinstance(patterns, list) or len(patterns) > MAX_PATTERNS:
        raise ConfigError(
            f"{DEFAULT_CONFIG}: invalid pattern list for replay self-checks"
        )
    return patterns


def compiled_patterns(patterns: list[str]) -> dict[str, list[re.Pattern[str]]]:
    """Compile one synthetic pattern list for every required stage."""
    if len(patterns) > CASE_MAX_PATTERNS:
        raise ValueError("synthetic patterns exceed bound")
    compiled: dict[str, list[re.Pattern[str]]] = {}
    for stage in STAGES:
        compiled[stage] = [re.compile(pattern) for pattern in patterns]
    return compiled


def replay_mutation_checks(patterns: list[str]) -> int:
    """Assert pattern removal, broadening, overlap and unwitnessed mutants fail."""
    if len(patterns) > CASE_MAX_PATTERNS or not patterns:
        raise ValueError("replay mutation patterns exceed bounds")
    never = r"(?!)"
    mutations = (
        *(
            (
                f"removed pattern {index}",
                [*patterns[:index], never, *patterns[index + 1 :]],
                "no matching pattern",
            )
            for index in range(len(patterns))
        ),
        (
            "broadened make pattern",
            [*patterns[:1], r"\bmake\b", *patterns[2:]],
            f"FAIL {ACCEPT_CASES[0][0]}: {STAGES[0]} matched pattern 1",
        ),
        (
            "duplicate witnessed pattern",
            [*patterns, patterns[0]],
            "wanted only pattern",
        ),
        (
            "unwitnessed appended pattern",
            [*patterns, never],
            "pattern witness coverage",
        ),
    )
    failed = 0
    for name, altered, expected in mutations:
        compiled = compiled_patterns(altered)
        reasons = replay_cases(compiled, emit=False)
        if any(expected in reason for reason in reasons):
            print(f"ok   replay mutation {name}: {expected}")
        else:
            print(f"FAIL replay mutation {name}: missing {expected}")
            failed += 1
    return failed


def adversarial_text(unit: str, length: int) -> str:
    """Repeat unit to length; the last character is "!", so a pattern that needs a line end cannot match there."""
    if len(unit) > 32 or length > 65536:
        raise ValueError("timing input exceeds bound")
    repeats = length // len(unit) + 1
    if unit == F6_TIMING_UNIT:
        return "`" + (unit * repeats)[: length - 2] + "!"
    return (unit * repeats)[: length - 1] + "!"


def timing_exceeded(timings: list[float]) -> bool:
    """Apply the large-input latency bound: over 50 ms at the larger size and over 8x growth.

    The larger size equals the host runner's brief cap (65536 characters; it refuses longer briefs before any
    pattern runs), so the bound covers every input the runner evaluates. Growth below 50 ms at that size is
    accepted on purpose: it cannot reach a larger input.
    """
    if len(timings) != MAX_TIMING_LENGTHS:
        raise ValueError("timing result count mismatch")
    ratio = timings[1] / max(timings[0], 0.000001)
    return timings[1] > 0.05 and ratio > 8


def fastest_search(patterns: list[re.Pattern[str]], text: str) -> float:
    """Return the fastest of TIMING_REPEATS searches of text with every pattern."""
    best = float("inf")
    for _ in range(TIMING_REPEATS):
        started = process_time()
        for pattern in patterns:
            pattern.search(text)
        best = min(best, process_time() - started)
    return best


def confirmed_timings(measure: Callable[[int], float]) -> list[float]:
    """Return the fastest time per size, measured until it is within the bound, at most TIMING_ATTEMPTS times."""
    timings = [float("inf")] * len(TIMING_LENGTHS)
    for _ in range(TIMING_ATTEMPTS):
        timings = [
            min(best, measure(length))
            for best, length in zip(timings, TIMING_LENGTHS, strict=True)
        ]
        if not timing_exceeded(timings):
            break
    return timings


def search_timings(patterns: list[re.Pattern[str]], unit: str) -> list[float]:
    """Measure the patterns on an input of repeated units at every timing length."""
    return confirmed_timings(
        lambda length: fastest_search(patterns, adversarial_text(unit, length))
    )


def confirmed_timings_check() -> int:
    """Prove a slow moment is no breach and a breach in every measurement is one, on planted times."""
    within, over = [0.006, 0.024], [0.006, 0.096]
    slow_small = [0.020, 0.096]
    failed = 0
    for name, attempts, expected in (
        ("one slow measurement is no breach", [over, within], False),
        ("four slow measurements are no breach", [over] * 4 + [within], False),
        ("a breach in every measurement is refused", [over] * 5, True),
        (
            "a small size that is slow in a later measurement does not hide a breach",
            [over, slow_small, over, over, over],
            True,
        ),
    ):
        planted = iter([seconds for attempt in attempts for seconds in attempt])
        timings = confirmed_timings(lambda _length, source=planted: next(source))
        matched = timing_exceeded(timings) == expected
        print(f"{'ok   ' if matched else 'FAIL '} timing measurement: {name}")
        failed += int(not matched)
    return failed


def timing_units(patterns: list[re.Pattern[str]]) -> list[str]:
    """Return the fixed timing units plus one run unit per printable pattern character."""
    if len(TIMING_UNITS) != MAX_TIMING_CASES:
        raise ValueError("timing case table size mismatch")
    characters = sorted(
        {ch for pattern in patterns for ch in pattern.pattern if ch.isprintable()}
    )
    if len(characters) > MAX_RUN_CHARACTERS:
        raise ValueError("timing run characters exceed bound")
    return [*TIMING_UNITS, *characters]


def timing_cases(compiled: dict[str, list[re.Pattern[str]]]) -> int:
    """Measure each distinct stage pattern list over bounded adversarial input sizes."""
    failed = 0
    if len(TIMING_LENGTHS) != MAX_TIMING_LENGTHS:
        raise ValueError("timing case table size mismatch")
    if len(compiled) > MAX_STAGES:
        raise ValueError("timing stage mapping exceeds bound")
    measured: set[tuple[str, ...]] = set()
    for stage, patterns in compiled.items():
        if len(patterns) > MAX_PATTERNS:
            raise ValueError("timing pattern list exceeds bound")
        key = tuple(pattern.pattern for pattern in patterns)
        if key in measured:
            print(f"ok   timing {stage}: same pattern list as a measured stage")
            continue
        measured.add(key)
        for case_number, unit in enumerate(timing_units(patterns)):
            timings = search_timings(patterns, unit)
            ratio = timings[1] / max(timings[0], 0.000001)
            over_limit = timing_exceeded(timings)
            label = f"timing {stage} {case_number + 1} {unit!r}: {timings[0]:.6f}s -> {timings[1]:.6f}s ratio={ratio:.2f}"
            print(f"{'FAIL' if over_limit else 'ok   '} {label}")
            failed += int(over_limit)
    return failed


def replay_task(config: str) -> int:
    """Child task: replay the planted cases against the patterns of config and print every case."""
    try:
        compiled = load_validated(Path(config), require_all=True)
    except ConfigError as err:
        print(f"FAIL configuration: {err}")
        return CHILD_CONFIG
    failures = [*replay_cases(compiled), *makefile_replay(compiled)]
    return CHILD_FAILED if failures else CHILD_OK


def value_form_failure(patterns: list[str]) -> str | None:
    """Return why the patterns hold no single assignment-value form, or None when they share one."""
    if len(patterns) > CASE_MAX_PATTERNS:
        raise ValueError("pattern list exceeds bound")
    holders = [index for index, pattern in enumerate(patterns) if "=" in _bare(pattern)]
    if holders:
        return f"patterns {holders} hold an assignment value other than ASSIGNMENT_VALUE"
    if not any(ASSIGNMENT_VALUE in pattern for pattern in patterns):
        return "no pattern holds ASSIGNMENT_VALUE"
    return None


def _bare(pattern: str) -> str:
    """Return the pattern without the shared value, lookarounds and character classes."""
    rest = pattern.replace(ASSIGNMENT_VALUE, "")
    return re.sub(r"\(\?<?[=!]|\[(?:\\.|[^\]\\])*\]", "", rest)


def value_form_checks(patterns: list[str]) -> int:
    """Assert the repository patterns share one value form; a second one after "=" or a missing one is refused."""
    second = [*patterns, r"\S=\S*+\s++make"]
    without = [pattern for pattern in patterns if ASSIGNMENT_VALUE not in pattern]
    cases = (
        ("repository patterns share it", patterns, None),
        ("second form refused", second, "other than"),
        ("missing form refused", without, "no pattern holds"),
    )
    failed = 0
    for name, candidate, expected in cases:
        reason = value_form_failure(candidate)
        passed = reason is None if expected is None else expected in (reason or "")
        print(f"{'ok   ' if passed else 'FAIL '} assignment value: {name}")
        if not passed:
            print(f"     got {reason}")
            failed += 1
    return failed


def makefile_target_check(patterns: list[str]) -> int:
    """Prove a Makefile target that no pattern knows is reported, and a known one is not."""
    compiled = compiled_patterns(patterns)
    failed = 0
    for name, text in (
        ("on its own", "lint: api-lint\nfrobnicate:\nVALUE := x\nOTHER ::= y\n"),
        ("in a rule with two", "lint frobnicate: api-lint\n.PHONY: other\n"),
        ("before a double colon", "lint frobnicate :: api-lint\n"),
        ("on a continued line", "lint \\\n  frobnicate: api-lint\n\techo no: rule\n"),
    ):
        targets = makefile_targets(text)
        failures = makefile_failures(compiled, targets)
        passed = targets == ["frobnicate", "lint"] and bool(failures)
        passed = passed and all("frobnicate" in failure for failure in failures)
        print(f"{'ok   ' if passed else 'FAIL '} unknown Makefile target reported: {name}")
        failed += int(not passed)
    return failed


def repository_replay_task() -> int:
    """Child task: replay the current repository patterns against all planted cases."""
    baseline = load_validated(DEFAULT_CONFIG, require_all=True)
    baseline_failures = [
        *replay_cases(baseline, emit=False),
        *makefile_replay(baseline),
    ]
    if baseline_failures:
        print(f"FAIL repository replay: {baseline_failures[0]}")
        return CHILD_FAILED
    print("ok   repository replay")
    return CHILD_OK


def mutation_task() -> int:
    """Child task: run planted pattern mutations against the current repository config."""
    patterns = repository_patterns()
    failed = value_form_checks(patterns) + replay_mutation_checks(patterns)
    failed += makefile_target_check(patterns)
    return CHILD_FAILED if failed else CHILD_OK


def timing_task(config: str) -> int:
    """Child task: run the timing cases for the patterns of config."""
    try:
        compiled = load_validated(Path(config), require_all=True)
    except ConfigError as err:
        print(f"FAIL configuration: {err}")
        return CHILD_CONFIG
    return CHILD_FAILED if timing_cases(compiled) else CHILD_OK


def regression_task(pattern: str, unit: str) -> int:
    """Child task: time one pattern on one unit; CHILD_VIOLATION when the growth exceeds the bound."""
    compiled = re.compile(pattern)
    timings = search_timings([compiled], unit)
    print(f"     measured {unit!r}: {timings[0]:.6f}s -> {timings[1]:.6f}s")
    return CHILD_VIOLATION if timing_exceeded(timings) else CHILD_OK


# Task name -> child entry. Only names and string arguments cross the process boundary.
CHILD_TASKS: dict[str, Callable[..., int]] = {
    "replay": replay_task,
    "repository replay": repository_replay_task,
    "replay mutation": mutation_task,
    "timing": timing_task,
    "regression": regression_task,
}


def line_buffered() -> None:
    """Flush every printed line, so output printed before a kill or an outer timeout reaches the log."""
    stream = sys.stdout
    if isinstance(stream, io.TextIOWrapper):
        stream.reconfigure(line_buffering=True)


def child_main(task: str, args: tuple[str, ...], result: Synchronized) -> None:
    """Child-process entry of run_child: run the named task and store its status code in result."""
    line_buffered()
    result.value = guarded_section(task, lambda: CHILD_TASKS[task](*args))


def run_child(task: str, args: tuple[str, ...], deadline: float, label: str) -> int:
    """Run one task of CHILD_TASKS in a child process joined at deadline and return its status code.

    Every search with a configured or synthetic pattern goes through here: a catastrophic pattern holds
    the regex engine, and only killing the process stops it. The status is CHILD_OK, CHILD_FAILED,
    CHILD_CONFIG (the configuration is invalid), CHILD_VIOLATION (the child measured a timing violation)
    or CHILD_KILLED (the child outlived the deadline and was killed); a child that dies without storing
    a result counts as CHILD_FAILED.
    """
    sys.stdout.flush()
    # -1 until the child stores its status; a child that dies first leaves it there.
    result = multiprocessing.Value("i", -1)
    child = multiprocessing.Process(target=child_main, args=(task, args, result))
    child.start()
    child.join(deadline)
    if child.is_alive():
        child.kill()
        child.join()
        print(f"FAIL {label}: did not finish within the {deadline:g} s deadline")
        return CHILD_KILLED
    if child.exitcode != 0 or result.value < 0:
        print(f"FAIL {label}: child ended without a result (exit code {child.exitcode})")
        return CHILD_FAILED
    return int(result.value)


def exit_status(codes: list[int]) -> int:
    """Add up child status codes: 2 for an invalid configuration, 1 for any other failure, else 0."""
    if CHILD_CONFIG in codes:
        return 2
    return 1 if any(code != CHILD_OK for code in codes) else 0


def failure_count(code: int) -> int:
    """Count one child status code as a failed section."""
    return 0 if code == CHILD_OK else 1


def timing_regression_witness(name: str, pattern: str, unit: str) -> int:
    """Prove the timing bound or the deadline catches a pattern that was once too slow on unit."""
    label = f"timing regression witness {name}"
    status = run_child("regression", (pattern, unit), WITNESS_DEADLINE_S, label)
    outcome = {
        CHILD_VIOLATION: "growth over the bound",
        CHILD_KILLED: "stopped at the deadline (the kill line above is expected)",
    }
    caught = status in outcome
    print(f"{'ok   ' if caught else 'FAIL '} {label}: {outcome.get(status, 'not caught')}")
    return 0 if caught else 1


def unexpected_failure_check() -> int:
    """Prove a child that ends in an error is no caught regression: the witness must fail."""
    with contextlib.redirect_stdout(io.StringIO()):
        verdict = timing_regression_witness("broken child", "a", "x" * 33)
    print(
        f"{'ok   ' if verdict else 'FAIL '} unexpected child failure is not a caught regression"
    )
    return 0 if verdict else 1


def deadline_witness(task: str, pattern: str) -> int:
    """Prove the deadline stops a catastrophic pattern in the task, for a config that holds only it."""
    with tempfile.TemporaryDirectory() as directory:
        path = Path(directory) / "lane-brief.yaml"
        path.write_text(yaml_config(STAGES, [pattern]), encoding="utf-8")
        status = run_child(task, (str(path),), WITNESS_DEADLINE_S, f"{task} witness")
    caught = status == CHILD_KILLED
    print(
        f"{'ok   ' if caught else 'FAIL '} {task} deadline witness: {pattern} stopped (the kill line above is expected)"
    )
    return 0 if caught else 1


def slow_timing_check(path: Path) -> int:
    """Prove the timing task reports a breach: planted search times grow 16x between the two sizes."""
    times = {"fastest_search": lambda _patterns, text: (len(text) / 65536) ** 2}
    with patch.dict(globals(), times), contextlib.redirect_stdout(io.StringIO()):
        status = timing_task(str(path))
    passed = status == CHILD_FAILED
    print(f"{'ok   ' if passed else 'FAIL '} slow timings fail the timing task")
    return 0 if passed else 1


def whole_run(config: str) -> None:
    """Run this file as a program with --config config and end the process with its exit status.

    Standard output goes to the null device, for the child processes of the run too: the run is
    expected to fail and its FAIL lines would read as failures of the self-test.
    """
    with open(os.devnull, "w", encoding="utf-8") as sink:
        os.dup2(sink.fileno(), 1)
    with patch.object(sys, "argv", [__file__, "--config", config]):
        runpy.run_path(__file__, run_name="__main__")


def lead_group(target: Callable[[str], None], argument: str) -> None:
    """Child entry of group_status: lead a new process group where the platform has them, then run target."""
    if hasattr(os, "setpgid"):
        os.setpgid(0, 0)
    target(argument)


def kill_group(child: multiprocessing.Process) -> None:
    """Kill child and, on POSIX, every process it started: killing it alone leaves its workers running.

    A child that does not lead its group yet has started nothing, so killing it alone is enough. Windows
    has no process groups (HISS-21): there a worker ends at its own deadline.
    """
    child.kill()
    if hasattr(os, "killpg"):
        if (
            not isinstance(child.pid, int)
            or isinstance(child.pid, bool)
            or child.pid <= 1
            or child.pid == os.getpgrp()
        ):
            raise ValueError(f"no process group to kill: {child.pid}")
        with contextlib.suppress(ProcessLookupError):
            os.killpg(child.pid, signal.SIGKILL)
    child.join()


def group_status(target: Callable[[str], None], argument: str, deadline: float) -> int | None:
    """Return the exit status of target(argument) in a child process, None past the deadline."""
    sys.stdout.flush()
    child = multiprocessing.Process(target=lead_group, args=(target, argument))
    child.start()
    child.join(deadline)
    if child.is_alive():
        kill_group(child)
        return None
    return child.exitcode


def held_worker(path: str) -> None:
    """Grandchild of group_kill_check: hold a lock on path until it is killed or its time is over."""
    import fcntl

    with open(path, "w", encoding="utf-8") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        lock.write("held")
        lock.flush()
        sleep(4 * WITNESS_DEADLINE_S)


def held_run(path: str) -> None:
    """Child of group_kill_check: start one worker and wait for it, as a run waits for its child."""
    worker = multiprocessing.Process(target=held_worker, args=(path,))
    worker.start()
    worker.join()


def lock_released(path: Path) -> bool:
    """Return whether the lock on path can be taken within two seconds."""
    import fcntl

    with path.open("a", encoding="utf-8") as lock:
        for _ in range(20):
            with contextlib.suppress(BlockingIOError):
                fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
                return True
            sleep(0.1)
    return False


def group_kill_check() -> int:
    """Prove the outer deadline also stops the worker of a run: the lock the worker held is free again."""
    if not hasattr(os, "killpg"):
        print("ok   outer deadline stops the worker: skipped, no process groups here")
        return 0
    with tempfile.TemporaryDirectory() as directory:
        path = Path(directory) / "held"
        status = group_status(held_run, str(path), WITNESS_DEADLINE_S)
        started = path.exists() and path.read_text(encoding="utf-8") == "held"
        stopped = lock_released(path)
    passed = status is None and started and stopped
    print(
        f"{'ok   ' if passed else 'FAIL '} outer deadline stops the worker: started {started}, stopped {stopped}"
    )
    return 0 if passed else 1


def whole_run_status(config: str) -> int | None:
    """Return the exit status of whole_run(config) in a child process, None past RUN_DEADLINE_S."""
    return group_status(whole_run, config, RUN_DEADLINE_S)


def red_run_check() -> int:
    """Prove a whole run of this script exits 1 when planted briefs pass and 2 on an invalid file."""
    failed = 0
    with tempfile.TemporaryDirectory() as directory:
        path = Path(directory) / "lane-brief.yaml"
        for name, content, expected in (
            ("invalid pattern", yaml_config(STAGES, ["["]).encode(), 2),
            ("file is not UTF-8", b"\xff", 2),
            (
                "no pattern refuses the planted briefs",
                yaml_config(STAGES, ["never matched"]).encode(),
                1,
            ),
        ):
            path.write_bytes(content)
            status = whole_run_status(str(path))
            passed = status == expected
            verdict = "ok   " if passed else "FAIL "
            print(f"{verdict} run exits {expected}: {name} (got {status})")
            failed += int(not passed)
        failed += slow_timing_check(path)
    return failed


def repository_replay_check() -> int:
    """Replay the current repository patterns in a child process, under the replay deadline."""
    return failure_count(
        run_child("repository replay", (), REPLAY_DEADLINE_S, "repository replay")
    )


def repository_mutation_check() -> int:
    """Run the planted pattern mutations in a child process, under the replay deadline."""
    return failure_count(
        run_child("replay mutation", (), REPLAY_DEADLINE_S, "replay mutation")
    )


def configured_timing_check() -> int:
    """Measure all configured patterns against the timing cases, under the deadline."""
    return failure_count(
        run_child("timing", (str(DEFAULT_CONFIG),), TIMING_DEADLINE_S, "timing")
    )


def guarded_section(section: str, operation: Callable[[], int]) -> int:
    """Convert one bound failure into a section diagnostic and continue."""
    try:
        return operation()
    except ValueError as err:
        print(f"FAIL {section}: {err}")
        return 1


def self_test() -> int:
    """Run validator, replay, mutation and timing self-checks; every pattern search is in a child."""
    failed = guarded_section("validator", run_validator_cases)
    failed += guarded_section("required stages", required_stage_check)
    failed += repository_replay_check()
    failed += repository_mutation_check()
    failed += guarded_section("timing measurement", confirmed_timings_check)
    failed += guarded_section("red run", red_run_check)
    failed += guarded_section("outer deadline", group_kill_check)
    failed += timing_regression_witness(
        "span pattern", SLOW_SPAN_PATTERN, F6_TIMING_UNIT
    )
    failed += timing_regression_witness("make target", OLD_TARGET_PATTERN, "-make ")
    failed += timing_regression_witness("env words", OLD_ENV_PATTERN, "env ")
    for unit in (";X=", ";-X"):
        failed += timing_regression_witness(
            f"separator {unit}", OLD_SEPARATOR_PATTERN, unit
        )
    failed += timing_regression_witness("unpaired parenthesis", OLD_VALUE_PATTERN, "(X=)")
    failed += unexpected_failure_check()
    failed += deadline_witness("timing", CATASTROPHIC_PATTERN)
    failed += deadline_witness("replay", REPLAY_CATASTROPHIC_PATTERN)
    failed += configured_timing_check()
    return 1 if failed else 0


def main() -> int:
    """Run the self-test, or replay and time the configured patterns in child processes."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--config")
    parser.add_argument("--self-test", action="store_true")
    parser.add_argument("--timing-only", action="store_true")
    args = parser.parse_args()
    line_buffered()
    if args.self_test:
        return self_test()
    path = str(config_path(args.config))
    codes: list[int] = []
    if not args.timing_only:
        codes.append(run_child("replay", (path,), REPLAY_DEADLINE_S, "replay"))
    if CHILD_CONFIG not in codes:
        codes.append(run_child("timing", (path,), TIMING_DEADLINE_S, "timing"))
    return exit_status(codes)


if __name__ == "__main__":
    sys.exit(main())
