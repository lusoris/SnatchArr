#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Require retries on downloads and enforce bounded, budgeted Docker pulls.

Rules enforced across tracked *.sh, Makefile, .github/workflows/*.{yml,yaml}
and .github/actions/*/action.{yml,yaml} (excluding tools/**/testdata/**):
- curl file downloads in .sh files require a positive --retry value;
- docker pull / image pull requires pull_retry in command position followed by
  timeout [options] N and docker;
- docker run / create (and container run / create) requires --pull never before
  the image operand;
- Docker global options follow the Docker CLI allow-list and fail closed on an
  unknown leading option;
- docker and pull_retry count only in executed command positions (including one
  nested $(...) or bash/sh -c level) after YAML run scalar extraction;
- every pull_retry Docker command in any scanned file requires timeout N;
- docker/setup-qemu-action is forbidden; docker/setup-buildx-action requires an
  earlier pull_retry pre-pull in the same job (or composite action), and every
  workflow caller of ./.github/actions/setup-buildx requires step
  timeout-minutes covering the deadlines that action declares: each pull_retry
  pull at its worst case under the retry policy plus each plain timeout N;
- workflows and jobs may not set PULL_TRIES or PULL_WAIT, and a script, Makefile or local action that
  runs a pull_retry pull may set them only to a literal or file constant within the retry policy;
- every job with inline, local-action, tools/...sh or Makefile (up to
  MAX_MAKE_TARGETS) pull_retry pulls requires an exact # pull budget: comment
  directly above timeout-minutes naming discovered sources and counting every
  invocation.

Exit 0 = clean, 1 = policy findings, 2 = the check could not run.
"""

from __future__ import annotations

import argparse
import posixpath
import re
import shlex
import signal
import subprocess  # nosec B404  # runs only git with fixed arguments, never a shell
import sys
from collections.abc import Callable, Iterator
from pathlib import Path

GIT_TIMEOUT_SECONDS = 60
MAX_MAKE_TARGETS = 64
IMAGE_INSPECT_TIMEOUT_SECONDS = 30
SETUP_BUILDX_ACTION = "./.github/actions/setup-buildx"


def yaml_key(name: str) -> str:
    """Match a literal YAML key in plain or quoted form, including hexadecimal double-quote escapes."""
    escaped = "".join(
        rf"(?:{re.escape(char)}|\\x(?i:{ord(char):02x})|\\u(?i:{ord(char):04x})|\\U(?i:{ord(char):08x}))"
        for char in name
    )
    return rf"(?:{re.escape(name)}|'{re.escape(name)}'|\"{escaped}\")\s*:"


COMMAND_START = re.compile(r"\bcurl\b")
COMMAND_PREFIXES = frozenset({"if", "elif", "else", "while", "until", "then", "do", "!", "{"})
COMMAND_SEPARATORS = frozenset({";", "&&", "||", "|", "&"})
ASSIGNMENT = re.compile(r"[A-Za-z_][A-Za-z0-9_]*=")
CONST_ASSIGNMENT = re.compile(
    r"^(?:readonly\s+|declare\s+-r\s+)?([A-Za-z_][A-Za-z0-9_]*)=([1-9][0-9]*)$"
)
VAR_REF = re.compile(r"^\$\{?([A-Za-z_][A-Za-z0-9_]*)\}?$")
REDIRECT = re.compile(r"(?:[0-9]+|&)?>>?")
STDOUT_REDIRECTS = frozenset({">", ">>", "1>", "1>>", "&>", "&>>"})
YAML_MAPPING_KEY = re.compile(r"(?:[A-Za-z0-9_-]+|'[^']*'|\"(?:\\.|[^\"\\])*\")\s*:(?:\s|$)")
RUN_KEY = re.compile(r"^(\s*)(-\s+)?" + yaml_key("run") + r"(?:\s*(.*))?$")
BLOCK_SCALAR = re.compile(r"^[|>][0-9+-]*(?:\s+#.*)?$")
# The uses value may be plain, single- or double-quoted; all three select the same action.
ACTION_STEP = re.compile(
    r"^\s*-?\s*" + yaml_key("uses") + r"\s*(['\"]?)(?P<action>docker/setup-(?:buildx|qemu)-action)@[^\s#'\"]+\1"
)
LOCAL_ACTION_USES = re.compile(
    r"^\s*-?\s*" + yaml_key("uses") + r"\s*['\"]?\./\.github/actions/([A-Za-z0-9_-]+)['\"]?(?:\s+#.*)?\s*$"
)
BUILDX_STEP_USES = re.compile(
    yaml_key("uses") + r"\s*['\"]?\./\.github/actions/setup-buildx['\"]?(?:\s+#.*)?"
)
SCRIPT_PATH = re.compile(r"tools/[A-Za-z0-9_./-]+\.sh")
MAKE_TARGET_NAME = re.compile(r"[A-Za-z0-9_][A-Za-z0-9_.-]*")
SOURCE_ITEM = r"(?:tools/[A-Za-z0-9_./-]+\.sh|make [A-Za-z0-9_][A-Za-z0-9_.-]*)"
SOURCE_LIST = rf"{SOURCE_ITEM}(?:, {SOURCE_ITEM})*"
BUDGET_COMMENT = re.compile(
    rf" +# pull budget: ([0-9]+) min \+ pull_retry worst case ([0-9]+) min"
    rf" = ([0-9]+) min(?: \(({SOURCE_LIST})\))?"
)
# The key may be plain or quoted in YAML ("PULL_TRIES": 9) and is an assignment in shell (PULL_TRIES=9).
PULL_ENV_OVERRIDE = re.compile(r"\bPULL_(?:TRIES|WAIT)(?:['\"]?\s*:|=)")
# PULL_TRIES=3, PULL_WAIT="$NAME" and the YAML form PULL_TRIES: 3, with the value that follows.
PULL_ENV_ASSIGNMENT = re.compile(
    r"\bPULL_(TRIES|WAIT)(?:['\"]?\s*:\s*|=)['\"]?([0-9]+|\$\{?[A-Za-z_][A-Za-z0-9_]*\}?)"
)
JOBS_KEY = re.compile(yaml_key("jobs") + r"\s*(?:#.*)?")

# curl 8.23.0: value-taking short options derived from `curl --help all`.
SHORT_VALUE_OPTIONS = frozenset("ACDEFHKPQTUXYbcdehmortuwxyz")

# Docker CLI 29.10.1 global and run/create option sets.
DOCKER_GLOBAL_VALUE_LONG = frozenset(
    {
        "--config",
        "--context",
        "--host",
        "--log-level",
        "--tlscacert",
        "--tlscert",
        "--tlskey",
    }
)
DOCKER_GLOBAL_VALUE_SHORT = frozenset("Hcl")
DOCKER_GLOBAL_FLAG_LONG = frozenset({"--debug", "--tls", "--tlsverify"})
DOCKER_GLOBAL_FLAG_SHORT = frozenset("D")
DOCKER_GLOBAL_END = frozenset({"--version", "-v", "--help", "-h"})
DOCKER_RUN_FLAGS_LONG = frozenset(
    {
        "--detach",
        "--help",
        "--init",
        "--interactive",
        "--no-healthcheck",
        "--oom-kill-disable",
        "--privileged",
        "--publish-all",
        "--quiet",
        "--read-only",
        "--rm",
        "--sig-proxy",
        "--tty",
        "--use-api-socket",
    }
)
DOCKER_RUN_FLAGS_SHORT = frozenset("diPqt")

ENV_VALUE_OPTS = frozenset({"-u", "-C", "-S", "--unset", "--chdir", "--split-string"})
ENV_EQ_PREFIXES = (
    "--unset=",
    "--chdir=",
    "--split-string=",
    "--block-signal=",
    "--default-signal=",
    "--ignore-signal=",
)
ENV_FLAGS = frozenset(
    {
        "-i",
        "-0",
        "-v",
        "--ignore-environment",
        "--null",
        "--debug",
        "--block-signal",
        "--default-signal",
        "--ignore-signal",
    }
)
SUDO_VALUE_OPTS = frozenset(
    {
        "-u",
        "--user",
        "-g",
        "--group",
        "-C",
        "-D",
        "--chdir",
        "-R",
        "--chroot",
        "-T",
        "--command-timeout",
        "-h",
        "--host",
        "-p",
        "--prompt",
        "-r",
        "--role",
        "-t",
        "--type",
    }
)
TIMEOUT_FLAGS = frozenset({"--foreground", "--preserve-status", "--verbose"})
TIMEOUT_VALUE_OPTS = frozenset({"-k", "--kill-after", "-s", "--signal"})
MAKE_SKIP_TWO = frozenset({
    "-I", "--include-dir", "-o", "--old-file", "--assume-old", "-W",
    "--what-if", "--new-file", "--assume-new",
})
YAML_DOUBLE_ESCAPES = {
    '"': '"',
    "\\": "\\",
    "/": "/",
    "n": ";\n",
    "r": "\r",
    "t": "\t",
    "0": "\0",
    "a": "\a",
    "b": "\b",
    "e": "\x1b",
    "f": "\f",
    "v": "\v",
    " ": " ",
    "_": "\xa0",
}

MakefileData = tuple[dict[str, tuple[list[str], list[str]]], dict[str, int]]
# Key of the default goal: parse_makefile maps it to the goal a bare make runs. Target names never
# start with a dot here (parse_makefile_rule drops them), so the key cannot name a real target.
DEFAULT_GOAL = ".DEFAULT_GOAL"
DEFAULT_GOAL_ASSIGNMENT = re.compile(r"\.DEFAULT_GOAL\s*((?::{1,3}|\?|\+)?=)\s*([^\s#]*)\s*(?:#.*)?")


def git_tracked_files(root: Path) -> list[str]:
    """Return tracked files in scan scopes; fail closed if git cannot list them."""
    pathspecs = [
        "*.sh",
        "Makefile",
        ".github/workflows/*.yml",
        ".github/workflows/*.yaml",
        ".github/actions/*/action.yml",
        ".github/actions/*/action.yaml",
    ]
    try:
        proc = subprocess.run(  # nosec B603  # fixed git argv, no shell; fixed path pattern
            ["git", "ls-files", "-z", "--", *pathspecs],
            cwd=root,
            capture_output=True,
            timeout=GIT_TIMEOUT_SECONDS,
            check=False,
        )
    except (OSError, subprocess.TimeoutExpired) as exc:
        raise RuntimeError(f"git ls-files failed: {exc}") from exc
    if proc.returncode != 0:
        error = proc.stderr.decode("utf-8", errors="replace").strip()
        raise RuntimeError(f"git ls-files failed (rc {proc.returncode}): {error}")
    return [part.decode("utf-8") for part in proc.stdout.split(b"\0") if part]


def logical_lines(content: str) -> Iterator[tuple[int, str]]:
    """Join backslash continuations, retaining the first physical line number."""
    pending = ""
    start = 1
    for line_no, line in enumerate(content.splitlines(), 1):
        if not pending:
            start = line_no
        if line.endswith("\\"):
            pending += line[:-1]
            continue
        yield start, pending + line
        pending = ""
    if pending:
        yield start, pending


def step_quote_state(char: str, quote: str, escaped: bool) -> tuple[str, bool, bool]:
    """Advance shell quote/escape state; return (quote, escaped, handled)."""
    if escaped:
        return quote, False, True
    if char == "\\" and quote != "'":
        return quote, True, True
    if quote:
        return ("" if char == quote else quote), False, True
    if char in {"'", '"'}:
        return char, False, True
    return "", False, False


def strip_comment(line: str) -> str:
    """Remove only unquoted, unescaped comments at the start of shell words."""
    quote = ""
    escaped = False
    word_start = True
    for index, char in enumerate(line):
        was_escaped = escaped
        quote, escaped, handled = step_quote_state(char, quote, escaped)
        if handled:
            word_start = False if not was_escaped else (char in " \t\r\n;&|()<>")
            continue
        if char == "#" and word_start:
            return line[:index]
        word_start = char in " \t\r\n;&|()<>"
    return line


def unquote_yaml_single(raw: str) -> str | None:
    """Unquote a single-quoted YAML flow scalar with doubled-quote escapes."""
    out: list[str] = []
    idx = 1
    while idx < len(raw):
        if raw[idx] == "'":
            if raw[idx + 1 : idx + 2] == "'":
                out.append("'")
                idx += 2
                continue
            tail = raw[idx + 1 :].strip()
            return None if (tail and not tail.startswith("#")) else "".join(out)
        out.append(raw[idx])
        idx += 1
    return None


def decode_yaml_escape(raw: str, idx: int) -> tuple[str, int] | None:
    """Decode one backslash escape sequence inside a double-quoted YAML scalar."""
    if idx >= len(raw):
        return None
    esc = raw[idx]
    if esc in YAML_DOUBLE_ESCAPES:
        return YAML_DOUBLE_ESCAPES[esc], idx + 1
    widths = {"x": 2, "u": 4, "U": 8}
    if esc not in widths:
        return esc, idx + 1
    end = idx + 1 + widths[esc]
    digits = raw[idx + 1 : end]
    try:
        return (chr(int(digits, 16)), end) if len(digits) == widths[esc] else None
    except ValueError:
        return None


def unquote_yaml_double(raw: str) -> str | None:
    """Unquote a double-quoted YAML flow scalar."""
    out: list[str] = []
    idx = 1
    while idx < len(raw):
        if raw[idx] == "\\":
            decoded = decode_yaml_escape(raw, idx + 1)
            if decoded is None:
                return None
            text, idx = decoded
            out.append(text)
        elif raw[idx] == '"':
            tail = raw[idx + 1 :].strip()
            return None if (tail and not tail.startswith("#")) else "".join(out)
        else:
            out.append(raw[idx])
            idx += 1
    return None


def shell_command_line(line: str) -> str:
    """Extract and unquote a YAML run or - run scalar before shell parsing."""
    match = RUN_KEY.match(line)
    if match is None:
        return line
    raw = (match.group(3) or "").strip()
    if not raw or BLOCK_SCALAR.match(raw):
        return ""
    if raw.startswith("'"):
        unquoted = unquote_yaml_single(raw)
        return raw if unquoted is None else unquoted
    if raw.startswith('"'):
        unquoted = unquote_yaml_double(raw)
        return raw if unquoted is None else unquoted
    return raw


SHELL_PUNCTUATION = ";&|()>"
QUOTED_PUNCTUATION_BASE = 0xE000
QUOTED_MARK = "\x00"


def protect_quoted_punctuation(line: str) -> str:
    """Replace each quoted or escaped shell operator character by a private-use stand-in.

    The lexer returns the word ';' for both an operator and a quoted ';', so the operator characters
    that are only data are hidden from it here and restored (marked) by restore_quoted_punctuation.
    """
    out: list[str] = []
    quote = ""
    escaped = False
    for char in line:
        was_escaped = escaped
        before = quote
        quote, escaped, handled = step_quote_state(char, quote, escaped)
        if handled and char in SHELL_PUNCTUATION and (was_escaped or before):
            out.append(chr(QUOTED_PUNCTUATION_BASE + ord(char)))
        else:
            out.append(char)
    return "".join(out)


def restore_quoted_punctuation(word: str) -> str:
    """Undo protect_quoted_punctuation; a word of only operator characters gets QUOTED_MARK appended.

    The marked word equals no operator, so quoted data never ends a command or opens a substitution.
    """
    if not any(ord(char) >= QUOTED_PUNCTUATION_BASE for char in word):
        return word
    restored = "".join(
        chr(ord(char) - QUOTED_PUNCTUATION_BASE) if ord(char) >= QUOTED_PUNCTUATION_BASE else char
        for char in word
    )
    return restored + QUOTED_MARK if all(char in SHELL_PUNCTUATION for char in restored) else restored


def shell_words(line: str) -> Iterator[str]:
    """Preserve redirect operators and fragments after stripping shell comments."""
    line = protect_quoted_punctuation(strip_comment(line))
    lexer = shlex.shlex(line, posix=True, punctuation_chars=SHELL_PUNCTUATION)
    lexer.whitespace_split = True
    lexer.commenters = ""
    for word in lexer:
        position = lexer.instream.tell()
        if re.fullmatch(r"[0-9]+", word) and line[position - 1 : position] == ">":
            word += next(lexer)
        yield restore_quoted_punctuation(word)


def command_segments(line: str) -> Iterator[list[str]]:
    """Split one logical line into shell command segments."""
    command: list[str] = []
    for word in [*shell_words(line), ";"]:
        if word in COMMAND_SEPARATORS:
            yield command
            command = []
        else:
            command.append(word)


def skip_env_short(word: str, idx: int) -> int | None:
    """Advance past a clustered short option word of env."""
    for pos, ch in enumerate(word[1:], 1):
        if ch in "i0v":
            continue
        if ch in "uCS":
            return idx + (1 if pos + 1 < len(word) else 2)
        return None
    return idx + 1


def step_env_token(word: str, idx: int) -> tuple[int | None, bool]:
    """Classify one env argument; return (next_idx, done)."""
    if word == "--":
        return idx + 1, True
    if ASSIGNMENT.match(word) or word in ENV_FLAGS or word.startswith(ENV_EQ_PREFIXES):
        return idx + 1, False
    if word in ENV_VALUE_OPTS:
        return idx + 2, False
    if word.startswith("--"):
        return None, True
    if word.startswith("-") and len(word) > 1:
        nxt = skip_env_short(word, idx)
        return nxt, nxt is None
    return idx, True


def skip_env_args(command: list[str], idx: int) -> int | None:
    """Advance past env flags, option arguments and variable assignments."""
    while idx < len(command):
        nxt, done = step_env_token(command[idx], idx)
        if done:
            return nxt
        if nxt is None:
            return None
        idx = nxt
    return None


def skip_simple_wrapper(
    command: list[str], idx: int, value_opts: frozenset[str], allow_unknown_flags: bool
) -> int | None:
    """Advance past options of sudo, nice, exec, time or command."""
    while idx < len(command):
        word = command[idx]
        if word == "--":
            return idx + 1
        if word in value_opts:
            idx += 2
        elif word.startswith("-"):
            if not allow_unknown_flags:
                return None
            idx += 1
        else:
            return idx
    return None


def skip_nice_args(command: list[str], idx: int) -> int | None:
    """Advance past nice adjustment flags and values."""
    if idx < len(command):
        first = command[idx]
        if first.startswith("--adjustment=") or re.fullmatch(
            r"-[n]?[+-]?[0-9]+|\+[0-9]+", first
        ):
            return idx + 1
    return skip_simple_wrapper(command, idx, frozenset({"-n", "--adjustment"}), False)


def skip_exec_args(command: list[str], idx: int) -> int | None:
    """Advance past bash exec flags (-c, -l, -a name)."""
    while idx < len(command) and command[idx] in {"-c", "-l", "-cl", "-lc"}:
        idx += 1
    return skip_simple_wrapper(command, idx, frozenset({"-a"}), False)


def skip_command_builtin(command: list[str], idx: int) -> int | None:
    """Advance past command -p while rejecting non-executing -v/-V lookups."""
    while idx < len(command) and command[idx] == "-p":
        idx += 1
    return skip_simple_wrapper(command, idx, frozenset(), False)


WRAPPER_SKIPPERS: dict[str, Callable[[list[str], int], int | None]] = {
    "env": skip_env_args,
    "sudo": lambda cmd, idx: skip_simple_wrapper(cmd, idx, SUDO_VALUE_OPTS, True),
    "nice": skip_nice_args,
    "exec": skip_exec_args,
    "time": lambda cmd, idx: skip_simple_wrapper(
        cmd, idx, frozenset({"-f", "-o"}), True
    ),
    "command": skip_command_builtin,
}


def advance_command_prefix(command: list[str], start: int = 0) -> int | None:
    """Return the index of the executed command word after prefixes and wrappers."""
    idx = start
    while idx < len(command):
        word = command[idx]
        if word in COMMAND_PREFIXES or ASSIGNMENT.match(word):
            idx += 1
            continue
        skipper = WRAPPER_SKIPPERS.get(Path(word).name)
        if skipper is not None:
            nxt = skipper(command, idx + 1)
            if nxt is None or nxt >= len(command):
                return None
            idx = nxt
            continue
        return None if command[idx + 1 : idx + 3] == ["(", ")"] else idx
    return None


def file_constants(content: str) -> dict[str, int]:
    """Collect unambiguous positive integer shell constants defined in content."""
    values: dict[str, int] = {}
    ambiguous: set[str] = set()
    for _, line in logical_lines(content):
        stripped = strip_comment(line).strip()
        if not stripped:
            continue
        const_match = CONST_ASSIGNMENT.match(stripped)
        if const_match:
            name, raw_val = const_match.group(1), int(const_match.group(2))
            if name in values and values[name] != raw_val:
                ambiguous.add(name)
            values[name] = raw_val
            continue
        ambiguous.update(shell_mutations(stripped))
    return {name: val for name, val in values.items() if name not in ambiguous}


def constant_scope(content: str) -> Callable[[int], dict[str, int]]:
    """Return a lookup from a line number to the file constants assigned above that line.

    A later assignment never prices an earlier command: a name first assigned at or below the line
    is unknown there.
    """
    values = file_constants(content)
    first: dict[str, int] = {}
    for line_no, line in logical_lines(content):
        match = CONST_ASSIGNMENT.match(strip_comment(line).strip())
        if match and match.group(1) in values:
            first.setdefault(match.group(1), line_no)

    def above(line_no: int) -> dict[str, int]:
        """Return the constants whose first assignment lies above LINE_NO."""
        return {name: value for name, value in values.items() if first.get(name, line_no) < line_no}

    return above


def skip_timeout_short(word: str, idx: int) -> int | None:
    """Advance past a clustered short option word of GNU timeout."""
    for pos, ch in enumerate(word[1:], 1):
        if ch in "fpv":
            continue
        if ch in "ks":
            return idx + (1 if pos + 1 < len(word) else 2)
        return None
    return idx + 1


def step_timeout_option(word: str, idx: int) -> tuple[int | None, bool]:
    """Classify one word after timeout; return (next_idx, reached_duration)."""
    if word == "--":
        return idx + 1, True
    if word in TIMEOUT_VALUE_OPTS:
        return idx + 2, False
    if word in TIMEOUT_FLAGS or word.startswith(("--kill-after=", "--signal=")):
        return idx + 1, False
    if word.startswith("--"):
        return None, True
    if word.startswith("-") and len(word) > 1:
        nxt = skip_timeout_short(word, idx)
        return nxt, nxt is None
    if word.startswith("-"):
        return None, True
    return idx, True


def timeout_option_value(words: list[str], idx: int, short: str, long: str) -> str | None:
    """Read a timeout value option, including attached operands and short flag clusters."""
    word = words[idx]
    if word.startswith(long + "="):
        return word.removeprefix(long + "=")
    if word in ("-" + short, long):
        return words[idx + 1] if idx + 1 < len(words) else ""
    if not word.startswith("-") or word.startswith("--"):
        return None
    for pos, ch in enumerate(word[1:], 1):
        if ch == short:
            return word[pos + 1 :] or (words[idx + 1] if idx + 1 < len(words) else "")
        if ch not in "fpv":
            return None
    return None


def terminating_timeout_signal(value: str) -> bool:
    """Recognize signals with Term/Core defaults in Linux signal(7), resolving numbers on this host."""
    if realtime_timeout_signal(value):
        return True
    if value.isdigit():
        try:
            value = signal.Signals(int(value)).name
        except ValueError:
            return False
    name = value.upper().removeprefix("SIG")
    return name in {
        "HUP", "INT", "QUIT", "ILL", "TRAP", "ABRT", "IOT", "BUS", "EMT", "FPE",
        "KILL", "USR1", "SEGV", "USR2", "PIPE", "ALRM", "TERM", "STKFLT", "XCPU",
        "XFSZ", "VTALRM", "PROF", "IO", "POLL", "PWR", "LOST", "SYS", "UNUSED",
    }


def realtime_timeout_signal(value: str) -> bool:
    """Recognize the host's real-time signals, whose default action is termination."""
    lower = getattr(signal, "SIGRTMIN", 1)
    upper = getattr(signal, "SIGRTMAX", 0)
    if value.isdigit():
        return lower <= int(value) <= upper
    match = re.fullmatch(r"RT(MIN|MAX)([+-][0-9]+)?", value.upper().removeprefix("SIG"))
    if match is None:
        return False
    number = (lower if match.group(1) == "MIN" else upper) + int(match.group(2) or 0)
    return lower <= number <= upper


def timeout_deadline(seconds: int | None, kill: int | None, sig: str) -> int | None:
    """Charge the final kill window and reject attempts with no terminating signal bound."""
    if seconds is None or kill is None:
        return None
    if kill == 0 and not terminating_timeout_signal(sig):
        return None
    return seconds + kill


def timeout_seconds(value: str, constants: dict[str, int]) -> int | None:
    """Return a timeout duration in seconds: a positive integer or a known constant, else None."""
    if re.fullmatch(r"[1-9][0-9]*", value):
        return int(value)
    var_match = VAR_REF.match(value)
    return constants.get(var_match.group(1)) if var_match else None


def parse_timeout(
    words: list[str], constants: dict[str, int]
) -> tuple[int | None, int] | None:
    """Parse timeout [options] DURATION CMD..., returning (seconds, cmd_offset).

    GNU timeout sends KILL only --kill-after seconds after the first signal, so one attempt can run for
    DURATION plus that window: seconds is their sum, or None when either is not a known number.
    """
    idx = 1
    kill = 0
    sig = "TERM"
    while idx < len(words):
        if (value := timeout_option_value(words, idx, "k", "--kill-after")) is not None:
            kill = 0 if value == "0" else timeout_seconds(value, constants)
        if (value := timeout_option_value(words, idx, "s", "--signal")) is not None:
            sig = value
        nxt, done = step_timeout_option(words[idx], idx)
        if nxt is None:
            return None
        idx = nxt
        if done:
            break
    if idx + 1 >= len(words):
        return None
    seconds = timeout_seconds(words[idx], constants)
    return timeout_deadline(seconds, kill, sig), idx + 1


def curl_arguments(command: list[str]) -> list[str] | None:
    """Return arguments of an executed curl command, or None when curl is not executed."""
    idx = advance_command_prefix(command, 0)
    if idx is None or Path(command[idx]).name != "curl":
        return None
    return command[idx + 1 :]


def curl_operations(arguments: list[str]) -> Iterator[list[str]]:
    """Separate curl operations whose local options reset at --next or -:."""
    operation: list[str] = []
    for word in arguments:
        if word in {"--next", "-:"}:
            yield operation
            operation = []
        else:
            operation.append(word)
    yield operation


def curl_commands(line: str) -> Iterator[list[str]]:
    """Tokenize standalone curl calls without treating quoted fixture text as code."""
    if not COMMAND_START.search(line):
        return
    for command in command_segments(line):
        arguments = curl_arguments(command)
        if arguments is not None:
            yield from curl_operations(arguments)


def docker_word(word: str) -> bool:
    """Recognize a Docker executable path or supported shell variable."""
    return Path(word).name == "docker" or word in {"$DOCKER", "${DOCKER}"}


def without_substitutions(command: list[str]) -> list[str]:
    """Hide command substitutions while scanning the enclosing command."""
    words: list[str] = []
    depth = 0
    for index, word in enumerate(command):
        if word == "(" and index > 0 and command[index - 1].endswith("$"):
            depth += 1
            if words and words[-1].endswith("$"):
                words.pop()
        elif word == ")" and depth:
            depth -= 1
        elif not depth:
            words.append(word)
    return words


def find_dash_c_payload(command: list[str], shell_idx: int) -> str | None:
    """Extract the command string of bash/sh -c, reading launcher options up to the first operand.

    The first word that is no option is the script path; every word after it is an argument of that
    script, so `bash report.sh -c 'docker pull x'` runs no command string.
    """
    index = shell_idx + 1
    while index < len(command) - 1:
        option = command[index]
        if option in LAUNCHER_VALUE_OPTS:
            index += 2
        elif option in LAUNCHER_FLAGS or option.startswith("--"):
            index += 1
        elif option.startswith(("-", "+")) and len(option) > 1:
            if option.startswith("-") and option.endswith("c"):
                return command[index + 1]
            index += 1
        else:
            return None
    return None


def nested_shell_lines(line: str) -> Iterator[str]:
    """Expose one shell -c string or command substitution level."""
    yield from command_substitutions(line)
    try:
        commands = list(command_segments(shell_command_line(line)))
    except ValueError:
        return
    for command in commands:
        shell = advance_command_prefix(command, 0)
        if shell is None or Path(command[shell]).name not in {"bash", "sh"}:
            continue
        payload = find_dash_c_payload(command, shell)
        if payload is not None:
            yield payload


def command_substitutions(line: str) -> Iterator[str]:
    """Expose unescaped substitutions outside single quotes, including double quotes.

    Text after an unquoted shell comment never runs, so the scan stops there.
    """
    line = strip_comment(line)
    quote = ""
    escaped = False
    index = 0
    while index < len(line) - 1:
        char = line[index]
        if not escaped and quote != "'" and char == "$" and line[index + 1] == "(":
            if line[index + 2 : index + 3] == "(":
                index += 3
                continue
            end = substitution_end(line, index + 2)
            if end is not None:
                yield line[index + 2 : end]
                index = end + 1
                continue
        quote, escaped, _ = step_quote_state(char, quote, escaped)
        index += 1


def substitution_end(line: str, start: int) -> int | None:
    """Find the matching closing parenthesis without scanning nested payloads."""
    depth = 1
    quote = ""
    escaped = False
    for index in range(start, len(line)):
        char = line[index]
        quote, escaped, handled = step_quote_state(char, quote, escaped)
        if handled:
            continue
        if char == "(":
            depth += 1
        elif char == ")":
            depth -= 1
            if depth == 0:
                return index
    return None


def closed_shell_prefix(line: str) -> str:
    """Keep complete shell words before a multiline quoted string starts."""
    quote = ""
    opening = 0
    escaped = False
    for index, char in enumerate(line):
        prev_quote = quote
        quote, escaped, _ = step_quote_state(char, quote, escaped)
        if not prev_quote and quote:
            opening = index
    return line[:opening] if quote else line


def skip_docker_short_global(word: str, idx: int, total: int) -> tuple[int, bool, bool]:
    """Advance past a short Docker global option cluster; return (next_idx, ended, unknown)."""
    for pos, ch in enumerate(word[1:], 1):
        if ch in DOCKER_GLOBAL_FLAG_SHORT:
            continue
        if ch in {"v", "h"} and pos + 1 == len(word):
            return total, True, False
        if ch in DOCKER_GLOBAL_VALUE_SHORT:
            if pos + 1 < len(word):
                return idx + 1, False, False
            return (total, False, True) if idx + 1 >= total else (idx + 2, False, False)
        return total, False, True
    return idx + 1, False, False


def step_docker_long_global(word: str, idx: int, total: int) -> tuple[int, bool]:
    """Advance past one long Docker global option; return (next_idx, unknown)."""
    opt, has_eq, _ = word.partition("=")
    if opt in DOCKER_GLOBAL_FLAG_LONG and not has_eq:
        return idx + 1, False
    if opt in DOCKER_GLOBAL_VALUE_LONG:
        if has_eq:
            return idx + 1, False
        return (total, True) if idx + 1 >= total else (idx + 2, False)
    return total, True


def skip_docker_global_options(arguments: list[str]) -> tuple[list[str] | None, bool]:
    """Skip Docker global options before the subcommand; fail closed on unknown options."""
    idx = 0
    total = len(arguments)
    while idx < total:
        word = arguments[idx]
        if not word.startswith("-") or word == "-":
            return arguments[idx:], False
        if word == "--":
            return arguments[idx + 1 :], False
        if word in DOCKER_GLOBAL_END:
            return None, False
        if word.startswith("--"):
            idx, unknown = step_docker_long_global(word, idx, total)
            if unknown:
                return None, True
        else:
            idx, ended, unknown = skip_docker_short_global(word, idx, total)
            if unknown or ended:
                return None, unknown
    return [], False


def skip_run_short_cluster(word: str) -> int:
    """Return how many words a short docker run/create option cluster consumes."""
    for pos, ch in enumerate(word[1:], 1):
        if ch not in DOCKER_RUN_FLAGS_SHORT:
            return 1 if pos + 1 < len(word) else 2
    return 1


def step_run_long_option(
    word: str, run_args: list[str], idx: int, policy: str | None
) -> tuple[int, str | None]:
    """Advance past one long docker run/create option and update --pull policy."""
    opt, has_eq, val = word.partition("=")
    if opt in DOCKER_RUN_FLAGS_LONG:
        return idx + 1, policy
    if has_eq:
        return idx + 1, (val if opt == "--pull" else policy)
    next_val = run_args[idx + 1] if idx + 1 < len(run_args) else ""
    return idx + 2, (next_val if opt == "--pull" else policy)


def run_has_pull_never(run_args: list[str]) -> bool:
    """Read --pull only from docker run/create options preceding the image operand."""
    policy: str | None = None
    idx = 0
    while idx < len(run_args):
        word = run_args[idx]
        if word in {"--", "-"} or not word.startswith("-"):
            break
        if word.startswith("--"):
            idx, policy = step_run_long_option(word, run_args, idx, policy)
        else:
            idx += skip_run_short_cluster(word)
    return policy == "never"


def docker_operation(
    arguments: list[str], pull_protected: bool
) -> tuple[str, bool] | None:
    """Classify one executed Docker command and whether its policy holds."""
    sub_args, unknown = skip_docker_global_options(arguments)
    if unknown:
        return "unknown", False
    if not sub_args:
        return None
    if sub_args[:1] == ["pull"] or sub_args[:2] == ["image", "pull"]:
        return "pull", pull_protected
    if sub_args[0] in {"run", "create"}:
        return sub_args[0], run_has_pull_never(sub_args[1:])
    if sub_args[:2] in (["container", "run"], ["container", "create"]):
        return sub_args[1], run_has_pull_never(sub_args[2:])
    return None


def docker_at_offset(command: list[str], start: int) -> int | None:
    """Return index of docker when executed at start after prefixes/wrappers."""
    nxt = advance_command_prefix(command, start)
    if nxt is None or not docker_word(command[nxt]):
        return None
    return nxt


def resolve_pull_retry_docker(
    command: list[str], retry_idx: int, constants: dict[str, int]
) -> tuple[int | None, bool]:
    """Locate docker after an executed pull_retry and check timeout protection."""
    after = advance_command_prefix(command, retry_idx + 1)
    if after is None:
        return None, False
    if docker_word(command[after]):
        return after, False
    if Path(command[after]).name != "timeout":
        return None, False
    parsed = parse_timeout(command[after:], constants)
    if parsed is None:
        return None, False
    seconds, rel_cmd = parsed
    nxt = docker_at_offset(command, after + rel_cmd)
    return (None, False) if nxt is None else (nxt, seconds is not None)


def resolve_docker_target(
    command: list[str], idx: int, constants: dict[str, int]
) -> tuple[int | None, bool]:
    """Find an executed docker word in command and whether pull_retry+timeout protects it."""
    word = command[idx]
    if docker_word(word):
        return idx, False
    name = Path(word).name
    if name == "pull_retry":
        return resolve_pull_retry_docker(command, idx, constants)
    if name == "timeout":
        parsed = parse_timeout(command[idx:], constants)
        if parsed is None:
            return None, False
        return docker_at_offset(command, idx + parsed[1]), False
    if word == "start" and idx + 2 < len(command):
        return docker_at_offset(command, idx + 2), False
    return None, False


def segment_docker_operation(
    segment: list[str], constants: dict[str, int]
) -> tuple[str, bool] | None:
    """Inspect one shell command segment for an executed Docker operation."""
    command = without_substitutions(segment)
    idx = advance_command_prefix(command, 0)
    if idx is None:
        return None
    docker_idx, pull_ok = resolve_docker_target(command, idx, constants)
    if docker_idx is None:
        return None
    return docker_operation(command[docker_idx + 1 :], pull_ok)


def docker_commands(
    line: str, *, nested: bool = True, constants: dict[str, int] | None = None
) -> Iterator[tuple[str, bool]]:
    """Yield executed Docker operations and their protection status."""
    consts = constants or {}
    pending = [(shell_command_line(line), nested)]
    for current, include_nested in pending:
        if "docker" in current or "DOCKER" in current:
            for segment in command_segments(closed_shell_prefix(current)):
                operation = segment_docker_operation(segment, consts)
                if operation is not None:
                    yield operation
        if include_nested:
            pending.extend((inner, False) for inner in nested_shell_lines(current))


def segment_pull_retry(
    command: list[str], constants: dict[str, int]
) -> tuple[bool, int | None]:
    """Check one command segment for an executed pull_retry Docker command and deadline."""
    idx = advance_command_prefix(command, 0)
    if idx is None or Path(command[idx]).name != "pull_retry":
        return False, None
    if not any(docker_word(word) for word in command[idx + 1 :]):
        return False, None
    after = advance_command_prefix(command, idx + 1)
    if after is None or Path(command[after]).name != "timeout":
        return True, None
    parsed = parse_timeout(command[after:], constants)
    if parsed is None:
        return True, None
    seconds, rel_cmd = parsed
    return (
        (True, seconds)
        if docker_at_offset(command, after + rel_cmd) is not None
        else (True, None)
    )


def pull_retry_deadlines(
    line: str, constants: dict[str, int] | None = None
) -> list[int | None]:
    """Return deadlines of all executed pull_retry Docker commands on line (nested included)."""
    consts = constants or {}
    deadlines: list[int | None] = []
    pending = [(shell_command_line(line), True)]
    for current, include_nested in pending:
        if "pull_retry" in current:
            for segment in command_segments(closed_shell_prefix(current)):
                found, seconds = segment_pull_retry(
                    without_substitutions(segment), consts
                )
                if found:
                    deadlines.append(seconds)
        if include_nested:
            pending.extend((inner, False) for inner in nested_shell_lines(current))
    return deadlines


def has_protected_pull(line: str, constants: dict[str, int] | None = None) -> bool:
    """Return whether line runs docker pull or docker image pull under pull_retry with a timeout.

    Only such a pull fetches the image a later setup-buildx step needs; pull_retry around another
    Docker command (docker image inspect, for one) fetches nothing.
    """
    return any(
        operation == "pull" and protected
        for operation, protected in docker_commands(line, constants=constants)
    )


def step_runs_unconditionally(lines: list[str], key_indent: int) -> bool:
    """Count a pre-pull only when its step has no guard or a literal true guard."""
    for pos, raw in enumerate(lines):
        content = extract_step_key_line(raw, pos == 0, key_indent)
        if content is None:
            continue
        match = re.fullmatch(yaml_key("if") + r"\s*(.*?)\s*(?:#.*)?", content)
        if match:
            guard = match.group(1).strip("'\"").strip()
            return guard in {"true", "${{ true }}"}
    return True


def step_action_findings(
    rel_path: str, first: int, step: list[str], key_indent: int, prepull: bool
) -> list[str]:
    """Report setup actions lacking an earlier unconditional pre-pull."""
    findings: list[str] = []
    for offset, raw in enumerate(step):
        key = extract_step_key_line(raw, offset == 0, key_indent)
        match = ACTION_STEP.match(key or "")
        if match is None:
            continue
        action = match.group("action")
        if action == "docker/setup-qemu-action":
            findings.append(
                f"{rel_path}:{first + offset}: {action} pulls its image again;"
                " run binfmt with --pull never after a pull_retry pre-pull"
            )
        elif not prepull:
            findings.append(
                f"{rel_path}:{first + offset}: {action} step without a pull_retry pre-pull"
            )
    return findings


def scan_action_scope(
    rel_path: str,
    content: str,
    constants: dict[str, int],
    line_constants: LineConstants | None = None,
) -> list[str]:
    """Scan one composite action or one workflow job block for action-step ordering."""
    findings: list[str] = []
    prepull = False
    body = content.splitlines()
    blocks = job_step_blocks(1, body)
    for pos, (_, first, _, key_indent) in enumerate(blocks):
        end = blocks[pos + 1][1] if pos + 1 < len(blocks) else len(body) + 1
        step = body[first - 1 : end - 1]
        findings.extend(step_action_findings(rel_path, first, step, key_indent, prepull))
        if step_runs_unconditionally(step, key_indent):
            for line_no, line in job_run_lines(first, step):
                here = constants if line_constants is None else line_constants.get(line_no, {})
                prepull |= has_protected_pull(line, here)
    return findings


def action_step_findings(
    rel_path: str,
    content: str,
    constants: dict[str, int] | None = None,
    line_constants: LineConstants | None = None,
) -> list[str]:
    """Find unprotected setup-buildx and forbidden setup-qemu steps per job or action."""
    consts = constants if constants is not None else file_constants(content)
    if rel_path.startswith(".github/actions/"):
        return scan_action_scope(rel_path, content, consts, line_constants)
    if rel_path.startswith(".github/workflows/"):
        findings: list[str] = []
        for _name, start, body in job_blocks(content):
            scoped = "\n" * (start - 1) + "\n".join(body)
            findings.extend(scan_action_scope(rel_path, scoped, consts, line_constants))
        return findings
    return []


def short_options(word: str, words: Iterator[str]) -> Iterator[str]:
    """Expand output flags, ending clusters at the first value-taking option."""
    for index, option in enumerate(word[1:], 2):
        if option == "O":
            yield "--remote-name"
        elif option in SHORT_VALUE_OPTIONS:
            value = word[index:] or next(words, None)
            if value is None:
                raise ValueError("curl short option missing value")
            if option == "o":
                yield "--output"
                yield value
            return


def output_arguments(arguments: list[str]) -> Iterator[str]:
    """Normalize short output options without inspecting config file contents."""
    words = iter(arguments)
    for word in words:
        if word.startswith("-") and not word.startswith("--") and word != "-":
            yield from short_options(word, words)
        elif word == "--config":
            next(words, None)
        else:
            yield word
            if word == "--output" or REDIRECT.fullmatch(word):
                value = next(words, None)
                if value is None:
                    raise ValueError("curl output option or redirect missing filename")
                yield value


def output_file(word: str, words: Iterator[str]) -> bool | None:
    """Classify curl outputs and shell redirects, consuming their filenames."""
    if word == "--remote-name":
        return True
    if word.startswith("--output="):
        return word.partition("=")[2] not in {"/dev/null", "-"}
    if word == "--output" or REDIRECT.fullmatch(word):
        target = next(words, None)
        if target is None:
            raise ValueError("curl output option or redirect missing filename")
        if word in STDOUT_REDIRECTS:
            return target != "/dev/null"
        return word == "--output" and target not in {"/dev/null", "-"}
    return None


def is_download(arguments: list[str]) -> bool:
    """Identify file outputs with an HTTPS or variable URL, excluding stdout polls."""
    outputs: list[bool] = []
    redirected = False
    remote_all = False
    urls: list[str] = []
    words = output_arguments(arguments)
    for word in words:
        if word in {"--remote-name-all", "--no-remote-name-all"}:
            remote_all = word == "--remote-name-all"
            continue
        file_output = output_file(word, words)
        if file_output is None:
            if word.startswith(("https://", "$")):
                urls.append(word)
        elif REDIRECT.fullmatch(word):
            redirected |= file_output
        else:
            outputs.append(file_output)
    return bool(urls) and (
        redirected
        or any(
            outputs[index] if index < len(outputs) else remote_all
            for index in range(len(urls))
        )
    )


def has_positive_retry(arguments: list[str]) -> bool:
    """Require a positive decimal integer in the last retry option."""
    value = None
    words = iter(arguments)
    for word in words:
        if word == "--retry":
            value = next(words, "")
        elif word.startswith("--retry="):
            value = word.partition("=")[2]
    try:
        return (
            value is not None
            and re.fullmatch(r"\+?[0-9]+", value) is not None
            and int(value) > 0
        )
    except ValueError:
        return False


def format_docker_finding(
    rel_path: str, line_no: int, operation: str, protected: bool
) -> tuple[int, int, str | None]:
    """Convert one Docker operation outcome into (pulls_delta, runs_delta, finding)."""
    if operation == "unknown":
        return (
            0,
            0,
            f"{rel_path}:{line_no}: docker command with an unknown global option",
        )
    if operation == "pull":
        msg = (
            None
            if protected
            else f"{rel_path}:{line_no}: docker pull without pull_retry"
        )
        return 1, 0, msg
    msg = (
        None
        if protected
        else f"{rel_path}:{line_no}: docker {operation} without --pull never"
    )
    return 0, 1, msg


def scan_line(
    rel_path: str, line_no: int, line: str, constants: dict[str, int] | None = None
) -> tuple[int, int, int, list[str]]:
    """Count protected operations and report unprotected ones on one line."""
    downloads = 0
    pulls = 0
    runs = 0
    findings: list[str] = []
    if rel_path.endswith(".sh"):
        for arguments in curl_commands(line):
            if is_download(arguments):
                downloads += 1
                if not has_positive_retry(arguments):
                    findings.append(
                        f"{rel_path}:{line_no}: curl download without --retry"
                    )
    try:
        for operation, protected in docker_commands(line, constants=constants):
            dp, dr, err = format_docker_finding(rel_path, line_no, operation, protected)
            pulls += dp
            runs += dr
            if err is not None:
                findings.append(err)
    except ValueError as exc:
        raise ValueError(f"{rel_path}:{line_no}: {exc}") from exc
    return downloads, pulls, runs, findings


def pull_retry_lines(
    rel_path: str,
    content: str,
    constants: dict[str, int] | None = None,
    line_constants: LineConstants | None = None,
) -> tuple[list[int | None], list[str]]:
    """Find retry commands and require a positive integer timeout on each.

    line_constants, when given (workflow and action files), holds each run line's step-scoped
    constants and replaces the file-wide table.
    """
    scope = constant_scope(content) if constants is None else (lambda _line_no: constants)
    lines: list[int | None] = []
    findings: list[str] = []
    for line_no, line in content_lines(rel_path, content):
        if "pull_retry" not in line:
            continue
        here = scope(line_no) if line_constants is None else line_constants.get(line_no, {})
        deadlines = pull_retry_deadlines(line, here)
        if not deadlines:
            continue
        lines.extend(deadlines)
        if any(seconds is None for seconds in deadlines):
            findings.append(f"{rel_path}:{line_no}: pull_retry without timeout N")
    return lines, findings


def pull_env_override_findings(
    rel_path: str, content: str, policy: tuple[int, int]
) -> list[str]:
    """Report PULL_TRIES / PULL_WAIT overrides in a source that runs pulls, unless they only shorten the policy.

    The budget arithmetic prices every pull at the shared retry policy, so an override in the script,
    recipe or local action that runs the pull must be a literal or file constant not above the policy.
    A default expansion (${PULL_TRIES:-4}) only reads the variable and is no override.
    """
    constants = file_constants(content)
    limits = {"TRIES": policy[0], "WAIT": policy[1]}
    findings: list[str] = []
    for line_no, line in content_lines(rel_path, content):
        text = strip_comment(line)
        for match in PULL_ENV_ASSIGNMENT.finditer(text):
            if match.start() > 0 and text[match.start() - 1] == "{":
                continue
            raw = match.group(2)
            value = int(raw) if raw.isdigit() else constants.get(raw.strip("${}"))
            if value is None or value > limits[match.group(1)]:
                findings.append(
                    f"{rel_path}:{line_no}: PULL_{match.group(1)} override is not a value"
                    f" within the pull_retry policy ({limits[match.group(1)]})"
                )
    return findings


def retry_policy(path: Path) -> tuple[int, int]:
    """Read the four bounded-retry policy expressions from the source."""
    content = path.read_text(encoding="utf-8")
    tries = re.findall(r"\btries=\$\{PULL_TRIES:-([0-9]+)\}", content)
    waits = re.findall(r"\bwait=\$\{PULL_WAIT:-([0-9]+)\}", content)
    pauses = re.findall(
        r"^\s*local pause=\$\(\(wait \+ RANDOM % \(wait / 2 \+ 1\)\)\)$",
        content,
        re.MULTILINE,
    )
    doubles = re.findall(r"^\s*wait=\$\(\(wait \* 2\)\)$", content, re.MULTILINE)
    if any(len(part) != 1 for part in (tries, waits, pauses, doubles)):
        raise ValueError(
            f"{path}: pull_retry policy must define each bound exactly once"
        )
    count, wait = int(tries[0]), int(waits[0])
    if count < 1 or wait < 1:
        raise ValueError(f"{path}: pull_retry bounds must be positive")
    return count, wait


def retry_seconds(timeout: int, policy: tuple[int, int]) -> int:
    """Compute the maximum duration of a bounded pull, including jitter."""
    tries, wait = policy
    total = tries * timeout
    for _ in range(tries - 1):
        total += wait + wait // 2
        wait *= 2
    return total


def job_blocks(content: str) -> Iterator[tuple[str, int, list[str]]]:
    """Yield top-level workflow jobs and their physical lines."""
    lines = content.splitlines()
    jobs = next((idx for idx, line in enumerate(lines) if JOBS_KEY.fullmatch(line)), None)
    if jobs is None:
        return
    indent = job_key_indent(lines[jobs:])
    if indent is None or indent == 0:
        return
    job_key = re.compile(" " * indent + r"(['\"]?)([A-Za-z0-9_-]+)\1:\s*(?:#.*)?")
    end_jobs = next(
        (
            idx
            for idx in range(jobs + 1, len(lines))
            if lines[idx].strip() and not lines[idx].lstrip().startswith("#") and not lines[idx].startswith(" ")
        ),
        len(lines),
    )
    starts = [
        (idx, match.group(2))
        for idx in range(jobs + 1, end_jobs)
        if (match := job_key.fullmatch(lines[idx]))
    ]
    for position, (start, name) in enumerate(starts):
        end = starts[position + 1][0] if position + 1 < len(starts) else end_jobs
        yield name, start + 1, lines[start:end]


def collect_run_block(
    body: list[str], idx: int, parent_indent: int
) -> tuple[list[str], int]:
    """Collect physical lines belonging to a YAML block scalar under run:."""
    block: list[str] = []
    block_indent: int | None = None
    while idx < len(body):
        bline = body[idx]
        if not bline.strip():
            block.append("")
            idx += 1
            continue
        cur_indent = len(bline) - len(bline.lstrip(" "))
        if block_indent is None:
            if cur_indent <= parent_indent:
                break
            block_indent = cur_indent
        elif cur_indent < block_indent:
            break
        block.append(bline)
        idx += 1
    return block, idx


def join_continuations(numbered: list[tuple[int, str]]) -> list[tuple[int, str]]:
    """Join shell backslash continuations of (index, line) pairs, keeping the first index."""
    joined: list[tuple[int, str]] = []
    pending: tuple[int, str] | None = None
    for index, line in numbered:
        first, text = pending if pending is not None else (index, "")
        if line.endswith("\\"):
            pending = (first, text + line[:-1])
            continue
        joined.append((first, text + line))
        pending = None
    if pending is not None:
        joined.append(pending)
    return joined


def fold_block(numbered: list[tuple[int, str]]) -> list[tuple[int, str]]:
    """Fold a folded (>) block scalar's lines (YAML 1.2.2 section 8.1.3).

    Adjacent lines at the block indent join with a space; an empty line, or a more-indented line,
    keeps its line break, so those stay separate shell lines.
    """
    texts = [text for _, text in numbered if text.strip()]
    indent = min((len(t) - len(t.lstrip(" ")) for t in texts[:1]), default=0)
    folded: list[tuple[int, str]] = []
    joinable = False
    for index, text in numbered:
        if not text.strip():
            joinable = False
            continue
        content = text[indent:]
        more = content[:1] in (" ", "\t")
        if joinable and not more:
            folded[-1] = (folded[-1][0], folded[-1][1] + " " + content)
        else:
            folded.append((index, content))
        joinable = not more
    return folded


def flow_continuation(lines: list[str], idx: int, key_indent: int, plain: bool) -> tuple[list[str], int]:
    """Collect the continuation lines of a multi-line flow scalar: lines indented past key_indent.

    A plain scalar also ends at a comment line. Trailing empty lines belong to the next node.
    """
    cont: list[str] = []
    end = idx
    for pos in range(idx, len(lines)):
        line = lines[pos]
        stripped = line.strip()
        if stripped and (len(line) - len(line.lstrip(" ")) <= key_indent or (plain and stripped.startswith("#"))):
            break
        cont.append(line)
        if stripped:
            end = pos + 1
    return cont[: end - idx], end


def fold_flow(raw: str, cont: list[str]) -> str:
    """Fold a multi-line flow scalar (YAML 1.2.2 sections 6.5 and 7.3): a line break between text
    becomes a space, empty lines become line breaks, and in a double-quoted scalar an escaped line
    break joins without a space."""
    text = raw
    breaks = 0
    for part in cont:
        piece = part.strip()
        if not piece:
            breaks += 1
            continue
        trailing = len(text) - len(text.rstrip("\\"))
        if breaks:
            text += "\n" * breaks
        elif raw.startswith('"') and trailing % 2 == 1:
            text = text[:-1]
        else:
            text += " "
        text += piece
        breaks = 0
    return text


def run_value_lines(lines: list[str], idx: int) -> tuple[list[tuple[int, str]], int]:
    """Decode the run: value at lines[idx] into (line index, shell line) pairs and the index after it.

    A single-line value stays the physical line (shell_command_line unquotes it). Literal blocks (|)
    keep their line breaks; folded blocks (>) and multi-line plain or quoted scalars fold the way
    YAML decodes them, so docker on one line and pull alpine on the next become docker pull alpine.
    """
    match = RUN_KEY.match(lines[idx])
    if match is None:
        return [(idx, lines[idx])], idx + 1
    parent = len(match.group(1))
    raw = (match.group(3) or "").strip()
    if raw and BLOCK_SCALAR.match(raw):
        block, end = collect_run_block(lines, idx + 1, parent)
        numbered = list(enumerate(block, idx + 1))
        return (fold_block(numbered) if raw.startswith(">") else numbered), end
    quote = raw[:1] if raw[:1] in ("'", '"') else ""
    closed = quote and (unquote_yaml_single if quote == "'" else unquote_yaml_double)(raw) is not None
    if closed:
        decoded = (unquote_yaml_single if quote == "'" else unquote_yaml_double)(raw)
        if decoded is not None and "\n" in decoded:
            # A double-quoted "\n" decodes to a line break: each decoded line is its own shell line.
            return [(idx, line) for line in decoded.split("\n")], idx + 1
        return [(idx, lines[idx])], idx + 1
    if not quote and re.search(r"(?:^|\s)#", raw):
        return [(idx, lines[idx])], idx + 1
    key_indent = parent + len(match.group(2) or "")
    cont, end = flow_continuation(lines, idx + 1, key_indent, not quote)
    first = next((part.strip() for part in cont if part.strip()), "")
    # Nothing indented below, or a run: key holding a mapping (defaults: run: shell: bash).
    if not first or (not raw and YAML_MAPPING_KEY.match(first)):
        return [(idx, lines[idx])], idx + 1
    text = fold_flow(raw, cont)
    if quote:
        text = (unquote_yaml_single if quote == "'" else unquote_yaml_double)(text) or text
    return [(idx, line) for line in text.split("\n")], end


def job_run_lines(start: int, body: list[str]) -> list[tuple[int, str]]:
    """Extract decoded logical shell lines and 1-based line numbers from all run: steps in body."""
    results: list[tuple[int, str]] = []
    idx = 0
    while idx < len(body):
        if RUN_KEY.match(body[idx]) is None:
            idx += 1
            continue
        decoded, end = run_value_lines(body, idx)
        if decoded == [(idx, body[idx])]:
            results.append((start + idx, shell_command_line(body[idx])))
        else:
            results.extend((start + at, text) for at, text in join_continuations(decoded))
        idx = end
    return results


def yaml_logical_lines(content: str) -> list[tuple[int, str]]:
    """logical_lines for a YAML file: every run: value decoded (run_value_lines), other lines as they are."""
    lines = content.splitlines()
    numbered: list[tuple[int, str]] = []
    idx = 0
    while idx < len(lines):
        if RUN_KEY.match(lines[idx]) is None:
            numbered.append((idx, lines[idx]))
            idx += 1
            continue
        decoded, idx = run_value_lines(lines, idx)
        numbered.extend(decoded)
    return [(at + 1, text) for at, text in join_continuations(numbered)]


def content_lines(rel_path: str, content: str) -> list[tuple[int, str]]:
    """Return the logical lines a scanner reads: decoded YAML for .yml/.yaml files, else logical_lines."""
    if rel_path.endswith((".yml", ".yaml")):
        return yaml_logical_lines(content)
    return list(logical_lines(content))


# Step-scoped shell constants for workflow and composite-action files. Every run: step is its own
# shell, so a variable resolves from the step's env, then the job's, then the workflow's, and from
# constant assignments earlier in the same step; anything else leaves the deadline unknown.
ENV_HEADER = re.compile(yaml_key("env") + r"\s*(?:#.*)?")
ENV_ENTRY = re.compile(r"(['\"]?)([A-Za-z_][A-Za-z0-9_]*)\1\s*:\s*(.*?)\s*(?:#.*)?")
ENV_INT = re.compile(r"(['\"]?)([1-9][0-9]*)\1")
SHELL_ASSIGNED = re.compile(
    r"\b([A-Za-z_][A-Za-z0-9_]*)(?:\[[^]\n]*\])?\s*(?:<<|>>|[-+*/%&|^])?=(?!=)"
)
SHELL_INCREMENT = re.compile(r"(?:\+\+|--)\s*([A-Za-z_]\w*)|\b([A-Za-z_]\w*)\s*(?:\+\+|--)")
# Layer key: this env mapping may set names this check cannot read (flow mapping, expression).
ANY_NAME = "*"
EnvLayer = dict[str, int | None]
LineConstants = dict[int, dict[str, int]]


def env_layer(lines: list[str], idx: int, key_indent: int, content: str) -> EnvLayer:
    """Read the env: mapping at lines[idx]; None marks a value that is not a literal positive integer."""
    if not ENV_HEADER.fullmatch(content):
        return {ANY_NAME: None}
    layer: EnvLayer = {}
    child_indent: int | None = None
    for line in lines[idx + 1 :]:
        stripped = line.lstrip(" ")
        if not stripped or stripped.startswith("#"):
            continue
        indent = len(line) - len(stripped)
        if indent <= key_indent:
            break
        child_indent = indent if child_indent is None else child_indent
        if indent != child_indent:
            continue
        entry = ENV_ENTRY.fullmatch(stripped)
        if entry is None:
            layer[ANY_NAME] = None
            continue
        value = ENV_INT.fullmatch(entry.group(3))
        layer[entry.group(2)] = int(value.group(2)) if value else None
    return layer


def merge_env(layers: list[EnvLayer]) -> EnvLayer:
    """Merge env layers, outer first; a layer that may set any name drops what came before it."""
    merged: EnvLayer = {}
    for layer in layers:
        if ANY_NAME in layer:
            merged = {}
        merged.update((name, value) for name, value in layer.items() if name != ANY_NAME)
    return merged


def mapping_env(lines: list[str], first: int, end: int, key_indent: int) -> EnvLayer:
    """Return the env: layer among lines[first:end] at key_indent, or an empty layer."""
    for idx in range(first, end):
        content = extract_step_key_line(lines[idx], idx == first, key_indent)
        if content is not None and re.match(yaml_key("env"), content):
            return env_layer(lines, idx, key_indent, content)
    return {}


def github_env_writes(runs: list[tuple[int, str]]) -> EnvLayer:
    """Return the names run lines write to $GITHUB_ENV, which later steps read; ANY_NAME when unclear."""
    layer: EnvLayer = {}
    for _, line in runs:
        if "GITHUB_ENV" not in line:
            continue
        names = SHELL_ASSIGNED.findall(line)
        layer.update((name, None) for name in names)
        if not names:
            layer[ANY_NAME] = None
    return layer


def add_shell_writes(names: set[str], text: str) -> None:
    """Add assignment and arithmetic increment targets from shell text."""
    names.update(SHELL_ASSIGNED.findall(text))
    names.update(name for pair in SHELL_INCREMENT.findall(text) for name in pair if name)


def shell_mutations(line: str) -> set[str]:
    """Find assignment, arithmetic and builtin writes, excluding literal data passed to commands."""
    names: set[str] = set()
    for arithmetic in re.findall(r"\$?\(\((.*?)\)\)", line):
        add_shell_writes(names, arithmetic)
    for segment in command_segments(closed_shell_prefix(line)):
        if not segment:
            continue
        words = without_substitutions(segment)
        if not words:
            continue
        if words[:2] == ["printf", "-v"] and len(words) > 2:
            names.add(words[2].split("[", 1)[0])
        if words[0] in {"echo", "printf", "cat"}:
            continue
        text = " ".join(words)
        add_shell_writes(names, text)
        if words[0] in {"read", "unset", "readarray", "mapfile"}:
            names.update(word for word in words[1:] if re.fullmatch(r"[A-Za-z_]\w*", word))
    return names


def step_assignments(runs: list[tuple[int, str]]) -> dict[str, list[tuple[int, int | None]]]:
    """Collect each name's (line_no, constant or None) shell assignments in one step's run lines."""
    assigned: dict[str, list[tuple[int, int | None]]] = {}
    for line_no, line in runs:
        stripped = strip_comment(line).strip()
        const = CONST_ASSIGNMENT.match(stripped)
        if const:
            assigned.setdefault(const.group(1), []).append((line_no, int(const.group(2))))
            continue
        for name in shell_mutations(stripped):
            assigned.setdefault(name, []).append((line_no, None))
    return assigned


def assigned_value(
    entries: list[tuple[int, int | None]], line_no: int, base: int | None
) -> int | None:
    """Value of a step-assigned name at line_no: one constant, set before line_no, agreeing with env."""
    values = {value for _, value in entries}
    if len(values) != 1 or None in values:
        return None
    value = values.pop()
    if any(at >= line_no for at, _ in entries) or base not in (None, value):
        return None
    return value


def step_line_constants(runs: list[tuple[int, str]], env: EnvLayer) -> LineConstants:
    """Resolve each run line's constants from the step env and earlier assignments in the step."""
    assigned = step_assignments(runs)
    last_line = max((at for at, _ in runs), default=0) + 1
    indexed: dict[str, int | None] = {}
    result: LineConstants = {}
    for line_no, line in runs:
        consts: dict[str, int] = {}
        for name in timeout_variable_names(line):
            if name in assigned:
                entries = assigned[name]
                if name not in indexed:
                    indexed[name] = assigned_value(entries, last_line, env.get(name))
                value = indexed[name] if entries[-1][0] < line_no else None
            else:
                value = env.get(name)
            if value is not None:
                consts[name] = value
        if consts:
            result[line_no] = consts
    return result


def timeout_operand_names(words: list[str], start: int) -> set[str]:
    """Read timeout duration and kill-after variable names within the argument-count bound."""
    names: set[str] = set()
    idx = start + 1
    for _ in range(len(words) - idx):
        if idx >= len(words):
            break
        value = timeout_option_value(words, idx, "k", "--kill-after")
        nxt, done = step_timeout_option(words[idx], idx)
        if nxt is None or nxt >= len(words):
            break
        operand = words[nxt] if done else value
        if match := VAR_REF.fullmatch(operand or ""):
            names.add(match.group(1))
        if done:
            break
        idx = nxt
    return names


def timeout_variable_names(line: str) -> set[str]:
    """Collect only variable operands read by timeout, with one bounded nested-shell pass."""
    names: set[str] = set()
    if "timeout" not in line:
        return names
    for current in [line, *nested_shell_lines(line)]:
        for segment in command_segments(closed_shell_prefix(current)):
            words = without_substitutions(segment)
            indices = [idx for idx, word in enumerate(words) if Path(word).name == "timeout"]
            for start in indices:
                names.update(timeout_operand_names(words, start))
    return names


def steps_line_constants(
    start: int, body: list[str], outer: list[EnvLayer]
) -> LineConstants:
    """Resolve run-line constants for every step of one job or composite action body."""
    blocks = job_step_blocks(start, body)
    shared = merge_env(outer)
    result: LineConstants = {}
    for pos, (_, line_no, _, key_indent) in enumerate(blocks):
        end = blocks[pos + 1][1] if pos + 1 < len(blocks) else start + len(body)
        step_env = mapping_env(body, line_no - start, end - start, key_indent)
        step_runs = job_run_lines(line_no, body[line_no - start : end - start])
        result.update(step_line_constants(step_runs, merge_env([shared, step_env])))
        shared = merge_env([shared, github_env_writes(step_runs)])
    return result


def job_key_indent(body: list[str]) -> int | None:
    """Return the indent of a job's keys: the first non-blank, non-comment line after its header."""
    for line in body[1:]:
        stripped = line.lstrip(" ")
        if stripped and not stripped.startswith("#"):
            return len(line) - len(stripped)
    return None


def scoped_line_constants(rel_path: str, content: str) -> LineConstants | None:
    """Map each run line of a workflow or composite action to its constants; None for other files."""
    lines = content.splitlines()
    if rel_path.startswith(".github/actions/"):
        return steps_line_constants(1, lines, [])
    if not rel_path.startswith(".github/workflows/"):
        return None
    jobs = next((idx for idx, line in enumerate(lines) if JOBS_KEY.fullmatch(line)), len(lines))
    workflow_env = mapping_env(lines[:jobs], 0, jobs, 0) if jobs else {}
    result: LineConstants = {}
    for _, start, body in job_blocks(content):
        key_indent = job_key_indent(body)
        job_env = {} if key_indent is None else mapping_env(body, 1, len(body), key_indent)
        result.update(steps_line_constants(start, body, [workflow_env, job_env]))
    return result



def make_scope_option(arg: str) -> tuple[str, str | None] | None:
    """Split long or clustered short Make scope options into their kind and attached value."""
    for option, kind in {"--file": "file", "--makefile": "file", "--directory": "dir"}.items():
        if arg == option:
            return kind, None
        if arg.startswith(option + "="):
            return kind, arg.partition("=")[2]
    match = re.fullmatch(r"-[bBmdehiknpqrRsStvwL]*([fC])(.*)", arg)
    if match:
        return ("file" if match.group(1) == "f" else "dir"), match.group(2) or None
    return None


def check_make_scope_flag(args: list[str], idx: int) -> tuple[int, str, str] | None:
    """Read a Make scope option and operand, preserving directory changes for final resolution."""
    arg = args[idx]
    parsed = make_scope_option(arg)
    if parsed is None:
        return None
    kind, value = parsed
    if value is not None:
        return idx + 1, kind, value
    return idx + 2, kind, args[idx + 1] if idx + 1 < len(args) else ""


def step_make_other_arg(args: list[str], idx: int) -> tuple[int, str | None]:
    """Advance past one non-scope make argument; return its goal word ("" when not a literal name)."""
    arg = args[idx]
    if arg in MAKE_SKIP_TWO or REDIRECT.fullmatch(arg):
        return idx + 2, None
    if arg in {"-j", "-l"} and idx + 1 < len(args) and args[idx + 1].isdigit():
        return idx + 2, None
    if arg.startswith("-") or ASSIGNMENT.match(arg):
        return idx + 1, None
    return idx + 1, (arg if MAKE_TARGET_NAME.fullmatch(arg) else "")


def parse_make_arguments(args: list[str]) -> list[str]:
    """Extract the goals of one make command's argument list.

    A make without any goal word runs the default goal, given as DEFAULT_GOAL; a goal word that is
    not a literal name (make $(T)) names no target this check can follow.
    """
    goals: list[str] = []
    directory = "."
    files: list[str] = []
    idx = 0
    while idx < len(args):
        if args[idx] == "--":
            goals.extend(args[idx + 1 :])
            break
        scoped = check_make_scope_flag(args, idx)
        if scoped is not None:
            idx, kind, value = scoped
            if not value:
                return []
            if kind == "dir":
                directory = posixpath.normpath(posixpath.join(directory, value))
            else:
                files.append(posixpath.normpath(value))
            continue
        idx, goal = step_make_other_arg(args, idx)
        if goal is not None:
            goals.append(goal)
    if directory != "." or any(path != "Makefile" for path in files):
        return []
    if not goals:
        return [DEFAULT_GOAL]
    return [goal for goal in goals if MAKE_TARGET_NAME.fullmatch(goal)]


SCRIPT_LAUNCHERS = frozenset({"bash", "sh", "dash", "source", "."})
LAUNCHER_VALUE_OPTS = frozenset({"-o", "+o", "-O", "+O", "--rcfile", "--init-file"})
LAUNCHER_FLAGS = frozenset({
    "--norc", "--noprofile", "--posix", "--restricted", "--verbose", "--login",
    "--noediting", "--debugger",
})
MAX_SCRIPT_WRAPPERS = 4


def launcher_operand(words: list[str], idx: int) -> int | None:
    """Find the script operand, excluding command-string, stdin, no-execution and help modes."""
    while idx < len(words):
        word = words[idx]
        if word in {"--", "-"}:
            return idx + 1 if idx + 1 < len(words) else None
        if word in LAUNCHER_VALUE_OPTS:
            idx += 2
            continue
        if word in LAUNCHER_FLAGS:
            idx += 1
            continue
        if word[:1] in ("-", "+") and len(word) > 1:
            if word.startswith("--") or (word.startswith("-") and set(word[1:]) & set("csnD")):
                return None
            idx += 1
            continue
        return idx
    return None


def invoked_script_index(words: list[str]) -> int | None:
    """Return the index of the tools/...sh script one command segment runs, or None.

    The script must sit at the command position, after timeout, or as the operand of a script
    launcher (bash, sh, dash, source, .); a path passed as data, as in echo tools/ci/pull.sh, runs nothing.
    """
    idx = advance_command_prefix(words, 0)
    for _ in range(MAX_SCRIPT_WRAPPERS):
        if idx is None or idx >= len(words):
            return None
        name = Path(words[idx]).name
        if name == "timeout":
            parsed = parse_timeout(words[idx:], {})
            idx = None if parsed is None else advance_command_prefix(words, idx + parsed[1])
            continue
        if name in SCRIPT_LAUNCHERS:
            idx = launcher_operand(words, idx + 1)
            if idx is None:
                return None
        return idx if SCRIPT_PATH.fullmatch(words[idx].removeprefix("./")) else None
    return None


def executed_command_index(words: list[str]) -> int | None:
    """Return the index of the command a segment executes, looking through env, nice and timeout wrappers."""
    idx = advance_command_prefix(words, 0)
    for _ in range(MAX_SCRIPT_WRAPPERS):
        if idx is None or idx >= len(words) or Path(words[idx]).name != "timeout":
            return idx
        parsed = parse_timeout(words[idx:], {})
        idx = None if parsed is None else advance_command_prefix(words, idx + parsed[1])
    return idx


def invoked_scripts(words: list[str]) -> list[str]:
    """Follow the executed script, plus operands of the repository's explicit runner contracts."""
    idx = invoked_script_index(words)
    if idx is None:
        return []
    script = words[idx].removeprefix("./")
    paths = [script]
    # planted.sh VAR SCRIPT CASE... runs SCRIPT for each case, then once clean; no cases exits.
    args = script_arguments(words[idx + 1 :])
    if script == "tools/e2e/planted.sh" and len(args) > 2:
        operand = args[1].removeprefix("./")
        if SCRIPT_PATH.fullmatch(operand):
            paths.extend([operand] * (len(args) - 1))
    return paths


def script_arguments(words: list[str]) -> list[str]:
    """Remove output redirections and their destinations from runner positional arguments."""
    args: list[str] = []
    destination = False
    for word in words:
        if destination:
            destination = False
        elif REDIRECT.fullmatch(word):
            destination = True
        else:
            args.append(word)
    return args


def line_invocations(line: str) -> list[tuple[str, str]]:
    """Find tools/...sh script references and make target calls in one shell line."""
    normalized = line.replace("$(MAKE)", "make").replace("${MAKE}", "make")
    calls: list[tuple[str, str]] = []
    pending = [(normalized, True)]
    for current, include_nested in pending:
        for segment in command_segments(closed_shell_prefix(current)):
            words = without_substitutions(segment)
            calls.extend(("script", script) for script in invoked_scripts(words))
            cmd_idx = executed_command_index(words)
            if cmd_idx is not None and cmd_idx < len(words) and Path(words[cmd_idx]).name == "make":
                # One make process runs all its goals, so they travel together, space-separated
                # (MAKE_TARGET_NAME has no spaces).
                goals = parse_make_arguments(words[cmd_idx + 1 :])
                if goals:
                    calls.append(("make", " ".join(goals)))
        if include_nested:
            pending.extend((inner, False) for inner in nested_shell_lines(current))
    return calls


def join_makefile_entries(content: str) -> list[tuple[bool, str]]:
    """Join Makefile backslash continuations while distinguishing recipe lines."""
    entries: list[tuple[bool, str]] = []
    raw_lines = content.splitlines()
    idx = 0
    while idx < len(raw_lines):
        line = raw_lines[idx]
        is_recipe = line.startswith("\t")
        buf = line.lstrip("\t") if is_recipe else line
        while buf.endswith("\\") and idx + 1 < len(raw_lines):
            idx += 1
            nxt = raw_lines[idx]
            buf = buf[:-1] + (" " + nxt.strip() if not is_recipe else nxt.lstrip("\t"))
        entries.append((is_recipe, buf))
        idx += 1
    return entries


def parse_makefile_rule(text: str) -> tuple[list[str], list[str]] | None:
    """Parse a non-recipe Makefile line into (targets, prerequisites), or None."""
    head = text.split("#", 1)[0]
    match = re.match(r"^([A-Za-z0-9_./ -]+?):(?![=]):?(.*)$", head)
    if match is None:
        return None
    names = [n for n in match.group(1).split() if not n.startswith(".")]
    rhs = match.group(2).strip()
    if not names or "=" in rhs:
        return None
    return names, [p for p in rhs.split() if p != "|"]


def assigned_default_goal(goal: str | None, operator: str, value: str) -> str | None:
    """Apply a default-goal assignment, preserving conditional and append semantics."""
    if operator == "?=" and goal is not None:
        return goal
    if operator == "+=":
        return " ".join(part for part in (goal, value) if part) or None
    return value or None


def parse_makefile(root: Path) -> MakefileData:
    """Parse Makefile targets into (prerequisites, recipe_lines) and constants."""
    makefile = root / "Makefile"
    if not makefile.is_file():
        return {}, {}
    content = makefile.read_text(encoding="utf-8")
    targets: dict[str, tuple[list[str], list[str]]] = {}
    active: list[str] = []
    goal: str | None = None
    for is_recipe, text in join_makefile_entries(content):
        if is_recipe and active:
            recipe = text.lstrip("@-+").replace("$$", "$")
            for name in active:
                targets[name][1].append(recipe)
            continue
        stripped = text.strip()
        if not stripped or stripped.startswith("#"):
            continue
        if assigned := DEFAULT_GOAL_ASSIGNMENT.fullmatch(stripped):
            goal = assigned_default_goal(goal, *assigned.groups())
            continue
        rule = parse_makefile_rule(text)
        active = []
        if rule is not None:
            names, prereqs = rule
            for name in names:
                targets.setdefault(name, ([], []))[0].extend(prereqs)
            active = names
            goal = goal or names[0]
    if goal is not None:
        targets[DEFAULT_GOAL] = ([goal], [])
    return targets, file_constants(content)


def resolve_local_action(root: Path, action_name: str) -> tuple[str, str]:
    """Read a local composite action (.yml or .yaml) referenced by a workflow step."""
    yml = f".github/actions/{action_name}/action.yml"
    yaml_alt = f".github/actions/{action_name}/action.yaml"
    chosen = (
        yaml_alt if not (root / yml).is_file() and (root / yaml_alt).is_file() else yml
    )
    return chosen, (root / chosen).read_text(encoding="utf-8")


def script_pull_deadlines(
    root: Path, script_path: str
) -> tuple[list[int | None], list[str]]:
    """Return pull_retry deadlines and findings for a referenced tools/...sh file."""
    full = root / script_path
    if not full.is_file():
        return [], []
    return pull_retry_lines(script_path, full.read_text(encoding="utf-8"))


def scan_target_recipes(
    root: Path, target: str, recipes: list[str], make_consts: dict[str, int]
) -> tuple[list[int | None], list[str], list[str], list[str]]:
    """Inspect one Makefile target's recipes for pulls, scripts and sub-make calls."""
    timeouts: list[int | None] = []
    sources: list[str] = []
    findings: list[str] = []
    sub_targets: list[str] = []
    own_deadlines: list[int | None] = []
    for recipe in recipes:
        own_deadlines.extend(pull_retry_deadlines(recipe, make_consts))
        for kind, ref in line_invocations(recipe):
            if kind == "make":
                sub_targets.append(ref)
                continue
            s_deadlines, s_errors = script_pull_deadlines(root, ref)
            if s_deadlines:
                timeouts.extend(s_deadlines)
                sources.append(ref)
                findings.extend(s_errors)
    if own_deadlines:
        timeouts.extend(own_deadlines)
        sources.append(f"make {target}")
    return timeouts, sources, findings, sub_targets


def make_goals(goals: str, targets: dict[str, tuple[list[str], list[str]]]) -> list[str]:
    """Split one make call's space-separated goals, resolving the default goal of a bare make."""
    return [
        targets.get(DEFAULT_GOAL, ([""], []))[0][0] if goal == DEFAULT_GOAL else goal
        for goal in goals.split()
    ]


def expand_make_call(
    root: Path, root_goals: str, makefile_data: MakefileData, seen_budget: list[int]
) -> tuple[list[int | None], list[str], list[str], bool]:
    """Iteratively resolve one make call's goals, prerequisites and recipes without recursion.

    Each make process runs a target at most once, so the visited set is per process: the call
    itself is frame 0 and every sub-make a recipe runs opens a new frame that may run the same
    targets again. seen_budget counts expansions across the whole job and bounds the walk, a
    recursive sub-make included.
    """
    targets, make_consts = makefile_data
    timeouts: list[int | None] = []
    sources: list[str] = []
    findings: list[str] = []
    visited: set[tuple[int, str]] = set()
    frames = 1
    stack: list[tuple[str, bool, int]] = [
        (goal, False, 0) for goal in reversed(make_goals(root_goals, targets))
    ]
    while stack:
        target, expanded, frame = stack.pop()
        if not expanded:
            if (frame, target) in visited or target not in targets:
                continue
            visited.add((frame, target))
            seen_budget[0] += 1
            if seen_budget[0] > MAX_MAKE_TARGETS:
                return timeouts, sources, findings, True
            stack.append((target, True, frame))
            stack.extend((p, False, frame) for p in reversed(targets[target][0]))
            continue
        t_time, t_src, t_err, subs = scan_target_recipes(
            root, target, targets[target][1], make_consts
        )
        timeouts.extend(t_time)
        sources.extend(t_src)
        findings.extend(t_err)
        for sub_goals in reversed(subs):
            stack.extend(
                (goal, False, frames) for goal in reversed(make_goals(sub_goals, targets))
            )
            frames += 1
    return timeouts, sources, findings, False


def discover_run_invocations(
    root: Path,
    rel_path: str,
    name: str,
    start: int,
    run_entries: list[tuple[int, str]],
    makefile_data: MakefileData,
) -> tuple[list[int | None], list[str], list[str]]:
    """Discover script and Makefile pull_retry deadlines referenced by job run steps."""
    timeouts: list[int | None] = []
    sources: list[str] = []
    findings: list[str] = []
    seen_budget = [0]
    exceeded = False
    for _, run_line in run_entries:
        for kind, ref in line_invocations(run_line):
            if kind == "script":
                s_deadlines, s_errors = script_pull_deadlines(root, ref)
                if s_deadlines:
                    timeouts.extend(s_deadlines)
                    sources.append(ref)
                    findings.extend(s_errors)
            elif not exceeded:
                m_time, m_src, m_err, exceeded = expand_make_call(
                    root, ref, makefile_data, seen_budget
                )
                timeouts.extend(m_time)
                sources.extend(m_src)
                findings.extend(m_err)
                if exceeded:
                    findings.append(
                        f"{rel_path}:{start}: job {name} exceeds {MAX_MAKE_TARGETS} make targets"
                    )
    return timeouts, sources, findings


def job_pull_lines(
    root: Path,
    rel_path: str,
    name: str,
    start: int,
    body: list[str],
    makefile_data: MakefileData,
    line_constants: LineConstants | None = None,
) -> tuple[list[int | None], list[str], list[str]]:
    """Discover inline, local-action, script and Makefile pull_retry deadlines in a job.

    line_constants: step-scoped constants of the workflow's run lines (scoped_line_constants).
    """
    timeouts: list[int | None] = []
    findings: list[str] = []
    consts = line_constants or {}
    run_entries = job_run_lines(start, body)
    for line_no, run_line in run_entries:
        deadlines = pull_retry_deadlines(run_line, consts.get(line_no, {}))
        timeouts.extend(deadlines)
        if any(sec is None for sec in deadlines):
            findings.append(f"{rel_path}:{line_no}: pull_retry without timeout N")
    for line in body:
        match = LOCAL_ACTION_USES.match(line)
        if match:
            act_path, act_content = resolve_local_action(root, match.group(1))
            act_deadlines, act_errors = pull_retry_lines(
                act_path, act_content, line_constants=scoped_line_constants(act_path, act_content)
            )
            timeouts.extend(act_deadlines)
            findings.extend(act_errors)
    inv_time, sources, inv_err = discover_run_invocations(
        root, rel_path, name, start, run_entries, makefile_data
    )
    timeouts.extend(inv_time)
    findings.extend(inv_err)
    return timeouts, list(dict.fromkeys(sources)), findings


def is_step_dash(stripped: str) -> bool:
    """Return whether a stripped YAML line begins a sequence item."""
    return stripped == "-" or stripped.startswith("- ")


def find_steps_header(body: list[str]) -> int | None:
    """Return the line index of a job's steps: header, or None."""
    for idx, line in enumerate(body):
        if re.fullmatch(r"\s+" + yaml_key("steps") + r"\s*(?:#.*)?", line):
            return idx
    return None


def non_comment_step_lines(
    body: list[str], start_idx: int
) -> Iterator[tuple[int, int, str, str]]:
    """Yield (offset, indent, raw, stripped) for non-blank, non-comment lines."""
    for idx in range(start_idx, len(body)):
        line = body[idx]
        stripped = line.lstrip(" ")
        if stripped and not stripped.startswith("#"):
            yield idx, len(line) - len(stripped), line, stripped


def job_step_blocks(
    start: int, body: list[str]
) -> list[tuple[int, int, list[str], int]]:
    """Split a job's steps section into (step_index, line_no, lines, key_indent)."""
    steps_idx = find_steps_header(body)
    if steps_idx is None:
        return []
    blocks: list[tuple[int, int, list[str], int]] = []
    dash_indent: int | None = None
    for idx, indent, line, stripped in non_comment_step_lines(body, steps_idx + 1):
        if dash_indent is None and is_step_dash(stripped):
            dash_indent = indent
        if dash_indent is not None and indent < dash_indent:
            break
        if indent == dash_indent and is_step_dash(stripped):
            blocks.append((len(blocks) + 1, start + idx, [line], indent + 2))
        elif blocks:
            blocks[-1][2].append(line)
    return blocks


def extract_step_key_line(raw: str, is_first: bool, key_indent: int) -> str | None:
    """Return the mapping key/value text when raw sits at the step's top key indent."""
    stripped = raw.lstrip(" ")
    indent = len(raw) - len(stripped)
    if is_first and stripped.startswith("-"):
        after = stripped[1:]
        content = after.lstrip(" ")
        eff_indent = indent + 1 + len(after) - len(content)
    else:
        content = stripped
        eff_indent = indent
    return content if (eff_indent == key_indent and content) else None


def inspect_buildx_step(
    step_lines: list[str], key_indent: int
) -> tuple[bool, str | None, list[int], bool]:
    """Extract uses, name and timeout-minutes from one workflow step block."""
    uses_buildx = False
    step_name: str | None = None
    timeouts: list[int] = []
    invalid_timeout = False
    for pos, raw in enumerate(step_lines):
        content = extract_step_key_line(raw, pos == 0, key_indent)
        if content is None:
            continue
        if BUILDX_STEP_USES.fullmatch(content):
            uses_buildx = True
        elif name_m := re.fullmatch(yaml_key("name") + r"\s*(.+?)(?:\s+#.*)?", content):
            step_name = name_m.group(1).strip().strip("'\"")
        elif re.match(yaml_key("timeout-minutes"), content):
            tm_m = re.fullmatch(yaml_key("timeout-minutes") + r"\s*([0-9]+)(?:\s+#.*)?", content)
            if tm_m:
                timeouts.append(int(tm_m.group(1)))
            else:
                invalid_timeout = True
    return uses_buildx, step_name, timeouts, invalid_timeout


def plain_timeouts(line: str, constants: dict[str, int]) -> list[int | None]:
    """Return the deadlines of commands run under timeout N on line, outside pull_retry."""
    deadlines: list[int | None] = []
    pending = [(shell_command_line(line), True)]
    for current, include_nested in pending:
        for segment in command_segments(closed_shell_prefix(current)):
            words = without_substitutions(segment)
            idx = advance_command_prefix(words, 0)
            if idx is None or Path(words[idx]).name != "timeout":
                continue
            parsed = parse_timeout(words[idx:], constants)
            deadlines.append(None if parsed is None else parsed[0])
        if include_nested:
            pending.extend((inner, False) for inner in nested_shell_lines(current))
    return deadlines


def setup_buildx_floor(root: Path, policy: tuple[int, int]) -> int | None:
    """Return the minutes the setup-buildx action's own deadlines need, or None when one is unknown.

    Each pull_retry pull counts at its worst case under the retry policy and each plain timeout N
    command at N, every one rounded up to whole minutes, so a changed deadline in the action moves
    the floor its callers must meet.
    """
    name = SETUP_BUILDX_ACTION.rsplit("/", 1)[1]
    if not any((root / ".github/actions" / name / f).is_file() for f in ("action.yml", "action.yaml")):
        return None
    act_path, content = resolve_local_action(root, name)
    line_consts = scoped_line_constants(act_path, content) or {}
    minutes = 0
    for line_no, line in content_lines(act_path, content):
        here = line_consts.get(line_no, {})
        pulls = pull_retry_deadlines(line, here)
        priced = [None if d is None else retry_seconds(d, policy) for d in pulls]
        for seconds in [*priced, *plain_timeouts(line, here)]:
            if seconds is None:
                return None
            minutes += (seconds + 59) // 60
    return minutes or None


def setup_buildx_caller_findings(
    rel_path: str,
    name: str,
    start: int,
    body: list[str],
    floor_of: Callable[[], int | None],
) -> list[str]:
    """Require step timeout-minutes >= the action's floor (setup_buildx_floor) on setup-buildx callers."""
    findings: list[str] = []
    for step_idx, line_no, step_lines, key_indent in job_step_blocks(start, body):
        uses_buildx, step_name, timeouts, bad_timeout = inspect_buildx_step(
            step_lines, key_indent
        )
        if not uses_buildx:
            continue
        floor = floor_of()
        required = "a deadline its action declares readably" if floor is None else str(floor)
        label = f"step '{step_name}'" if step_name else f"job {name} step {step_idx}"
        if floor is None or bad_timeout or len(timeouts) != 1 or timeouts[0] < floor:
            findings.append(
                f"{rel_path}:{line_no}: {label} using {SETUP_BUILDX_ACTION}"
                f" needs timeout-minutes >= {required}"
            )
    return findings


def budget_arithmetic_valid(
    declared: re.Match[str] | None, pull_minutes: int, job_timeout: int
) -> bool:
    """Return whether a # pull budget: comment matches pull_minutes and job_timeout."""
    if declared is None:
        return False
    base, pull_decl, total_decl = (int(declared.group(i)) for i in (1, 2, 3))
    return (
        pull_decl == pull_minutes
        and total_decl == job_timeout
        and base + pull_minutes == job_timeout
    )


def validate_budget_declaration(
    rel_path: str,
    name: str,
    comment_line_no: int,
    comment: str,
    job_timeout: int,
    pull_minutes: int,
    expected_sources: list[str],
) -> list[str]:
    """Compare a job's # pull budget: comment arithmetic and source list with discovery."""
    declared = BUDGET_COMMENT.fullmatch(comment)
    base = int(declared.group(1)) if declared else 0
    findings: list[str] = []
    if not budget_arithmetic_valid(declared, pull_minutes, job_timeout):
        findings.append(
            f"{rel_path}:{comment_line_no}: job {name} pull budget expected"
            f" {base} + {pull_minutes} = {base + pull_minutes} min, timeout-minutes {job_timeout}"
        )
    if declared is not None:
        raw_list = declared.group(4)
        declared_sources = (
            [part.strip() for part in raw_list.split(",")] if raw_list else []
        )
        if declared_sources != expected_sources:
            want = (
                f"({', '.join(expected_sources)})"
                if expected_sources
                else "no source list"
            )
            findings.append(
                f"{rel_path}:{comment_line_no}: job {name} pull budget sources must be {want}"
            )
    return findings


def find_job_timeout(body: list[str]) -> tuple[int, int] | None:
    """Locate a job's own timeout-minutes line index and integer value (at the indent of the job's keys)."""
    indent = job_key_indent(body) or 4
    for idx, line in enumerate(body):
        match = re.fullmatch(" " * indent + yaml_key("timeout-minutes") + r" ([0-9]+)", line)
        if match:
            return idx, int(match.group(1))
    return None


def sum_pull_minutes(timeouts: list[int | None], policy: tuple[int, int]) -> int:
    """Compute ceiling minutes across all valid per-pull timeouts in a job."""
    total_sec = sum(retry_seconds(sec, policy) for sec in timeouts if sec is not None)
    return (total_sec + 59) // 60


def has_pull_env_override(body: list[str]) -> bool:
    """Return whether any line in body sets PULL_TRIES or PULL_WAIT."""
    return any(PULL_ENV_OVERRIDE.search(strip_comment(line)) for line in body)


def check_job_budget(
    root: Path,
    rel_path: str,
    name: str,
    start: int,
    body: list[str],
    policy: tuple[int, int],
    makefile_data: MakefileData,
    line_constants: LineConstants | None = None,
) -> tuple[bool, list[str]]:
    """Validate one job's declared base, pull, total minutes, sources and caller steps."""
    budget_prefix = " " * (job_key_indent(body) or 4) + "# pull budget:"
    comments = [
        (idx, line)
        for idx, line in enumerate(body)
        if line.startswith(budget_prefix)
    ]
    timeouts, expected_sources, findings = job_pull_lines(
        root, rel_path, name, start, body, makefile_data, line_constants
    )
    findings.extend(
        setup_buildx_caller_findings(
            rel_path, name, start, body, lambda: setup_buildx_floor(root, policy)
        )
    )
    if has_pull_env_override(body):
        findings.append(f"{rel_path}:{start}: job {name} sets PULL_TRIES or PULL_WAIT")
    count = len(timeouts)
    if not count and not comments:
        return False, findings
    if not count or len(comments) != 1:
        findings.append(
            f"{rel_path}:{start}: job {name} pull budget needs exactly one comment for {count} lines"
        )
        return False, findings
    timeout = find_job_timeout(body)
    if timeout is None or comments[0][0] != timeout[0] - 1:
        findings.append(
            f"{rel_path}:{start}: job {name} pull budget must precede timeout-minutes"
        )
        return False, findings
    findings.extend(
        validate_budget_declaration(
            rel_path,
            name,
            start + comments[0][0],
            comments[0][1],
            timeout[1],
            sum_pull_minutes(timeouts, policy),
            expected_sources,
        )
    )
    return True, findings


def workflow_budget(
    root: Path,
    rel_path: str,
    content: str,
    policy: tuple[int, int],
    makefile_data: MakefileData,
) -> tuple[int, list[str]]:
    """Check workflow-level env overrides and every job budget in a workflow file."""
    budgeted = 0
    findings: list[str] = []
    lines = content.splitlines()
    jobs_idx = next(
        (idx for idx, line in enumerate(lines) if JOBS_KEY.fullmatch(line)), len(lines)
    )
    line_constants = scoped_line_constants(rel_path, content)
    for idx in range(jobs_idx):
        if PULL_ENV_OVERRIDE.search(strip_comment(lines[idx])):
            findings.append(
                f"{rel_path}:{idx + 1}: workflow sets PULL_TRIES or PULL_WAIT"
            )
    for name, start, body in job_blocks(content):
        counted, errors = check_job_budget(
            root, rel_path, name, start, body, policy, makefile_data, line_constants
        )
        budgeted += counted
        findings.extend(errors)
    return budgeted, findings


def scan_repository(
    root: Path, policy_path: Path
) -> tuple[int, int, int, int, list[str]]:
    """Scan tracked files for download/Docker rules, deadlines and workflow pull budgets."""
    downloads = 0
    pulls = 0
    runs = 0
    budgeted = 0
    findings: list[str] = []
    policy = retry_policy(policy_path)
    makefile_data = parse_makefile(root)
    for rel_path in git_tracked_files(root):
        path = Path(rel_path)
        if path.parts[0] == "tools" and "testdata" in path.parts[1:-1]:
            continue
        content = (root / path).read_text(encoding="utf-8")
        consts = file_constants(content)
        scope = constant_scope(content)
        line_consts = scoped_line_constants(rel_path, content)
        findings.extend(action_step_findings(rel_path, content, consts, line_consts))
        pull_deadlines, deadline_errors = pull_retry_lines(rel_path, content, None, line_consts)
        findings.extend(deadline_errors)
        if pull_deadlines and not rel_path.startswith(".github/workflows/"):
            findings.extend(pull_env_override_findings(rel_path, content, policy))
        for line_no, line in content_lines(rel_path, content):
            here = scope(line_no) if line_consts is None else line_consts.get(line_no, {})
            count_downloads, count_pulls, count_runs, errors = scan_line(
                rel_path, line_no, line, here
            )
            downloads += count_downloads
            pulls += count_pulls
            runs += count_runs
            findings.extend(errors)
        if rel_path.startswith(".github/workflows/"):
            count, errors = workflow_budget(
                root, rel_path, content, policy, makefile_data
            )
            budgeted += count
            findings.extend(errors)
    return downloads, pulls, runs, budgeted, findings


def main() -> int:
    """Run the download retry check and report findings or an operational error."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--root", type=Path, default=Path("."), help="Repository root directory"
    )
    parser.add_argument(
        "--pull-retry-source",
        type=Path,
        default=Path(__file__).resolve().parents[1] / "e2e/pull_retry.sh",
    )
    args = parser.parse_args()
    try:
        downloads, pulls, runs, budgeted, findings = scan_repository(
            args.root.resolve(), args.pull_retry_source.resolve()
        )
    except (RuntimeError, OSError, ValueError) as exc:
        print(f"download_retry_check: cannot run: {exc}", file=sys.stderr)
        return 2
    distinct_findings = list(dict.fromkeys(findings))
    if distinct_findings:
        for finding in distinct_findings:
            print(finding, file=sys.stderr)
        print(
            f"download_retry_check: {len(distinct_findings)} retry finding(s)",
            file=sys.stderr,
        )
        return 1
    print(
        f"download_retry_check: ok ({downloads} downloads, {pulls} pulls, {runs} runs)"
        f" ({budgeted} budgeted jobs)"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
