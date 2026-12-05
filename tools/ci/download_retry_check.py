#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Require retries on downloads and forbid implicit Docker pulls in tracked files.

Ignore tools/**/testdata/**, /dev/null polls and curl response captures.
Exit 0 = clean, 1 = download or Docker policy findings, 2 = the check could not run.
"""

from __future__ import annotations

import argparse
import re
import shlex
import subprocess  # nosec B404  # runs only git with fixed arguments, never a shell
import sys
from collections.abc import Iterator
from pathlib import Path

GIT_TIMEOUT_SECONDS = 60
COMMAND_START = re.compile(r"\bcurl\b")
COMMAND_WRAPPERS = {"env", "sudo", "exec", "time", "nice", "command"}
COMMAND_PREFIXES = {"if", "elif", "while", "until", "then", "do", "!"}
COMMAND_SEPARATORS = {";", "&&", "||", "|", "&"}
ASSIGNMENT = re.compile(r"[A-Za-z_][A-Za-z0-9_]*=")
REDIRECT = re.compile(r"(?:[0-9]+|&)?>>?")
STDOUT_REDIRECTS = {">", ">>", "1>", "1>>", "&>", "&>>"}
SCRIPT_LIST = r"tools/[A-Za-z0-9_/-]+\.sh(?:, tools/[A-Za-z0-9_/-]+\.sh)*"
# curl 8.23.0: value-taking short options derived from `curl --help all`.
SHORT_VALUE_OPTIONS = frozenset("ACDEFHKPQTUXYbcdehmortuwxyz")


def git_tracked_files(root: Path) -> list[str]:
    """Return tracked files in scan scopes; fail closed if git cannot list them."""
    try:
        proc = subprocess.run(  # nosec B603  # fixed git argv, no shell; fixed path pattern
            [
                "git",
                "ls-files",
                "-z",
                "--",
                "*.sh",
                "Makefile",
                ".github/workflows/*.yml",
                ".github/actions/*/action.yml",
            ],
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


def strip_comment(line: str) -> str:
    """Remove only unquoted, unescaped comments at the start of shell words."""
    quote = ""
    escaped = False
    word_start = True
    for index, char in enumerate(line):
        if escaped:
            escaped = False
            continue
        if char == "\\" and quote != "'":
            escaped = True
            word_start = False
            continue
        if quote:
            if char == quote:
                quote = ""
            continue
        if char in {"'", '"'}:
            quote = char
        elif char == "#" and word_start:
            return line[:index]
        word_start = char in " \t\r\n;&|()<>"
    return line


def shell_words(line: str) -> Iterator[str]:
    """Preserve redirect operators and fragments after stripping shell comments."""
    line = strip_comment(line)
    lexer = shlex.shlex(line, posix=True, punctuation_chars=";&|()>")
    lexer.whitespace_split = True
    lexer.commenters = ""
    for word in lexer:
        # shlex reads one character ahead: only adjacent digits name a descriptor.
        position = lexer.instream.tell()
        if re.fullmatch(r"[0-9]+", word) and line[position - 1:position] == ">":
            word += next(lexer)
        yield word


def command_index(command: list[str], name: str, wrappers: set[str]) -> int | None:
    """Find a command after control words, assignments and supported wrappers."""
    wrapped = False
    for index, word in enumerate(command):
        if Path(word).name == name:
            return index
        if word in wrappers:
            wrapped = True
        elif not (wrapped or word in COMMAND_PREFIXES or ASSIGNMENT.match(word)):
            return None
    return None


def command_segments(line: str) -> Iterator[list[str]]:
    """Split one logical line into shell command segments."""
    command: list[str] = []
    for word in [*shell_words(line), ";"]:
        if word in COMMAND_SEPARATORS:
            yield command
            command = []
        else:
            command.append(word)


def curl_arguments(command: list[str]) -> list[str] | None:
    """Skip shell control words, assignments and command wrappers before curl.

    After a wrapper word, its own options and their values (`sudo -u root`,
    `nice -n 10`) come before the wrapped command, so the first `curl` word wins.
    """
    index = command_index(command, "curl", COMMAND_WRAPPERS)
    return None if index is None else command[index + 1:]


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


def nested_shell_lines(line: str) -> Iterator[str]:
    """Expose one shell -c string or command substitution level."""
    yield from command_substitutions(line)
    try:
        commands = list(command_segments(shell_command_line(line)))
    except ValueError:
        return
    for command in commands:
        shell = command_index(command, "bash", COMMAND_WRAPPERS)
        if shell is None:
            shell = command_index(command, "sh", COMMAND_WRAPPERS)
        if shell is None:
            continue
        for index in range(shell + 1, len(command) - 1):
            option = command[index]
            if option.startswith("-") and option.endswith("c") and not option.startswith("--"):
                yield command[index + 1]
                break


def command_substitutions(line: str) -> Iterator[str]:
    """Expose unescaped substitutions outside single quotes, including double quotes."""
    quote = ""
    escaped = False
    index = 0
    while index < len(line) - 1:
        char = line[index]
        if escaped:
            escaped = False
        elif char == "\\" and quote != "'":
            escaped = True
        elif char == quote and quote:
            quote = ""
        elif char in {"'", '"'} and not quote:
            quote = char
        elif char == "$" and quote != "'" and line[index + 1] == "(":
            if line[index + 2:index + 3] == "(":
                index += 2
            else:
                end = substitution_end(line, index + 2)
                if end is not None:
                    yield line[index + 2:end]
                    index = end
        index += 1


def substitution_end(line: str, start: int) -> int | None:
    """Find the matching closing parenthesis without scanning nested payloads."""
    depth = 1
    quote = ""
    escaped = False
    for index in range(start, len(line)):
        char = line[index]
        if escaped:
            escaped = False
        elif char == "\\" and quote != "'":
            escaped = True
        elif char == quote and quote:
            quote = ""
        elif char in {"'", '"'} and not quote:
            quote = char
        elif not quote and char == "(":
            depth += 1
        elif not quote and char == ")":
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
        if escaped:
            escaped = False
        elif char == "\\" and quote != "'":
            escaped = True
        elif quote and char == quote:
            quote = ""
        elif not quote and char in {"'", '"'}:
            quote = char
            opening = index
    return line[:opening] if quote else line


def docker_operation(command: list[str], index: int) -> tuple[str, bool] | None:
    """Classify one Docker word and the protection on its command."""
    arguments = command[index + 1:]
    if arguments[:1] == ["pull"] or arguments[:2] == ["image", "pull"]:
        return "pull", any(Path(part).name == "pull_retry" for part in command[:index])
    if not arguments:
        return None
    operation = arguments[1] if arguments[0] == "container" and len(arguments) > 1 else arguments[0]
    if operation not in {"run", "create"}:
        return None
    protected = "--pull=never" in arguments or any(
        part == "--pull" and arguments[pos + 1:pos + 2] == ["never"]
        for pos, part in enumerate(arguments)
    )
    return operation, protected


def docker_commands(line: str, *, nested: bool = True) -> Iterator[tuple[str, bool]]:
    """Yield Docker pull/run/create operations and their required protection."""
    pending = [(shell_command_line(line), nested)]
    for current, include_nested in pending:
        if "docker" not in current and "DOCKER" not in current:
            continue
        original = current
        current = closed_shell_prefix(current)
        for segment in command_segments(current):
            command = without_substitutions(segment)
            for index, word in enumerate(command):
                if docker_word(word):
                    operation = docker_operation(command, index)
                    if operation is not None:
                        yield operation
        if include_nested:
            pending.extend((inner, False) for inner in nested_shell_lines(original))


def has_pull_retry_command(line: str) -> bool:
    """Return whether a shell command word runs pull_retry on this line."""
    line = shell_command_line(line)
    return any(
        command_index(command, "pull_retry", COMMAND_WRAPPERS | {"timeout"}) is not None
        for command in command_segments(line)
    )


def pull_retry_deadline(line: str) -> tuple[bool, int | None]:
    """Return the deadline of one retry command, rejecting missing or duplicate deadlines."""
    found = False
    seconds = None
    for command in command_segments(shell_command_line(line)):
        index = command_index(command, "pull_retry", COMMAND_WRAPPERS | {"timeout"})
        if index is None:
            continue
        if found:
            return True, None
        found = True
        arguments = command[index + 1:]
        if len(arguments) >= 2 and arguments[0] == "timeout" and re.fullmatch(r"[1-9][0-9]*", arguments[1]):
            seconds = int(arguments[1])
    return found, seconds


def shell_command_line(line: str) -> str:
    """Remove a YAML run key before scanning its inline shell command."""
    run_value = re.match(r"^\s*run:\s*(.*)$", line)
    return run_value.group(1) if run_value else line


ACTION_STEP = re.compile(
    r"^\s*-?\s*uses:\s*(docker/setup-(?:buildx|qemu)-action)@[^\s#]+"
)


def action_step_findings(rel_path: str, content: str) -> list[str]:
    """Find unprotected setup-buildx and all setup-qemu action steps."""
    if not rel_path.startswith((".github/workflows/", ".github/actions/")):
        return []
    findings: list[str] = []
    prepull = False
    for line_no, line in logical_lines(content):
        uncommented = strip_comment(line)
        match = ACTION_STEP.match(uncommented)
        if match and match.group(1) == "docker/setup-qemu-action":
            findings.append(f"{rel_path}:{line_no}: docker/setup-qemu-action pulls its image again; run binfmt with --pull never after a pull_retry pre-pull")
        elif match and not prepull:
            findings.append(f"{rel_path}:{line_no}: {match.group(1)} step without a pull_retry pre-pull")
        prepull |= has_pull_retry_command(uncommented)
    return findings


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
    return bool(urls) and (redirected or any(
        outputs[index] if index < len(outputs) else remote_all
        for index in range(len(urls))
    ))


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


def scan_line(rel_path: str, line_no: int, line: str) -> tuple[int, int, int, list[str]]:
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
                    findings.append(f"{rel_path}:{line_no}: curl download without --retry")
    try:
        for operation, protected in docker_commands(strip_comment(line)):
            if operation == "pull":
                pulls += 1
                if not protected:
                    findings.append(f"{rel_path}:{line_no}: docker pull without pull_retry")
            else:
                runs += 1
                if not protected:
                    findings.append(f"{rel_path}:{line_no}: docker {operation} without --pull never")
    except ValueError as exc:
        raise ValueError(f"{rel_path}:{line_no}: {exc}") from exc
    return downloads, pulls, runs, findings


def pull_retry_lines(rel_path: str, content: str) -> tuple[list[int | None], list[str]]:
    """Find retry commands and require an integer timeout on each."""
    lines: list[int | None] = []
    findings: list[str] = []
    for line_no, line in logical_lines(content):
        if "pull_retry" not in line or not strip_comment(line).strip():
            continue
        found, seconds = pull_retry_deadline(line)
        if not found:
            continue
        lines.append(seconds)
        if seconds is None:
            findings.append(f"{rel_path}:{line_no}: pull_retry without timeout N")
    return lines, findings


def retry_policy(path: Path) -> tuple[int, int]:
    """Read the four bounded-retry policy expressions from the source."""
    content = path.read_text(encoding="utf-8")
    tries = re.findall(r"\btries=\$\{PULL_TRIES:-([0-9]+)\}", content)
    waits = re.findall(r"\bwait=\$\{PULL_WAIT:-([0-9]+)\}", content)
    pauses = re.findall(r"^\s*local pause=\$\(\(wait \+ RANDOM % \(wait / 2 \+ 1\)\)\)$", content, re.MULTILINE)
    doubles = re.findall(r"^\s*wait=\$\(\(wait \* 2\)\)$", content, re.MULTILINE)
    if any(len(part) != 1 for part in (tries, waits, pauses, doubles)):
        raise ValueError(f"{path}: pull_retry policy must define each bound exactly once")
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
    jobs = next((idx for idx, line in enumerate(lines) if line == "jobs:"), None)
    if jobs is None:
        return
    starts = [(idx, match.group(1)) for idx in range(jobs + 1, len(lines))
              if (match := re.fullmatch(r"  ([A-Za-z0-9_-]+):", lines[idx]))]
    for position, (start, name) in enumerate(starts):
        end = starts[position + 1][0] if position + 1 < len(starts) else len(lines)
        yield name, start + 1, lines[start:end]


def budget_scripts(comment: str) -> list[str]:
    """Read the optional comma-separated script paths in a budget comment."""
    suffix = re.search(rf"\(({SCRIPT_LIST})\)$", comment)
    return [part.strip() for part in suffix.group(1).split(",")] if suffix else []


def job_pull_lines(root: Path, rel_path: str, start: int, body: list[str], comment: str) -> tuple[list[int | None], list[str]]:
    """Count inline, local-action and named-script retry lines in a job."""
    paths = [(rel_path, "\n" * (start - 1) + "\n".join(body))]
    for line in body:
        match = re.match(r"^\s*-?\s*uses:\s*\./\.github/actions/([A-Za-z0-9_-]+)(?:\s+#.*)?\s*$", line)
        if match:
            path = f".github/actions/{match.group(1)}/action.yml"
            paths.append((path, (root / path).read_text(encoding="utf-8")))
    findings: list[str] = []
    for path in budget_scripts(comment):
        content = (root / path).read_text(encoding="utf-8")
        count, _ = pull_retry_lines(path, content)
        if not count:
            findings.append(f"{rel_path}: job pull budget script {path} has no pull_retry line")
        paths.append((path, content))
    timeouts: list[int | None] = []
    for path, content in paths:
        count, errors = pull_retry_lines(path, content)
        timeouts.extend(count)
        findings.extend(errors)
    return timeouts, findings


def check_job_budget(root: Path, rel_path: str, name: str, start: int,
                     body: list[str], policy: tuple[int, int]) -> tuple[bool, list[str]]:
    """Validate one job's declared base, pull and total minutes."""
    comments = [(idx, line) for idx, line in enumerate(body) if line.startswith("    # pull budget:")]
    comment = comments[0][1] if len(comments) == 1 else ""
    timeouts, findings = job_pull_lines(root, rel_path, start, body, comment)
    count = len(timeouts)
    if any(re.search(r"\bPULL_(?:TRIES|WAIT)(?:\s*:|=)", strip_comment(line)) for line in body):
        findings.append(f"{rel_path}:{start}: job {name} sets PULL_TRIES or PULL_WAIT")
    if not count and not comments:
        return False, findings
    if not count or len(comments) != 1:
        findings.append(f"{rel_path}:{start}: job {name} pull budget needs exactly one comment for {count} lines")
        return False, findings
    timeout = next(((idx, int(match.group(1))) for idx, line in enumerate(body)
                    if (match := re.fullmatch(r"    timeout-minutes: ([0-9]+)", line))), None)
    if timeout is None or comments[0][0] != timeout[0] - 1:
        findings.append(f"{rel_path}:{start}: job {name} pull budget must precede timeout-minutes")
        return False, findings
    pull_minutes = (sum(retry_seconds(seconds, policy) for seconds in timeouts if seconds is not None) + 59) // 60
    declared = re.fullmatch(
        rf"    # pull budget: ([0-9]+) min \+ pull_retry worst case ([0-9]+) min = ([0-9]+) min(?: \({SCRIPT_LIST}\))?",
        comment,
    )
    base = int(declared.group(1)) if declared else 0
    if not declared or int(declared.group(2)) != pull_minutes or int(declared.group(3)) != timeout[1] or base + pull_minutes != timeout[1]:
        findings.append(f"{rel_path}:{start + comments[0][0]}: job {name} pull budget expected {base} + {pull_minutes} = {base + pull_minutes} min, timeout-minutes {timeout[1]}")
    return True, findings


def workflow_budget(root: Path, rel_path: str, content: str, policy: tuple[int, int]) -> tuple[int, list[str]]:
    """Check every job budget and count jobs with retry pulls."""
    budgeted = 0
    findings: list[str] = []
    for name, start, body in job_blocks(content):
        counted, errors = check_job_budget(root, rel_path, name, start, body, policy)
        budgeted += counted
        findings.extend(errors)
    return budgeted, findings


def scan_repository(root: Path, policy_path: Path) -> tuple[int, int, int, int, list[str]]:
    """Scan tracked files and validate workflow pull budgets."""
    downloads = 0
    pulls = 0
    runs = 0
    budgeted = 0
    findings: list[str] = []
    policy = retry_policy(policy_path)
    for rel_path in git_tracked_files(root):
        path = Path(rel_path)
        if path.parts[0] == "tools" and "testdata" in path.parts[1:-1]:
            continue
        content = (root / path).read_text(encoding="utf-8")
        findings.extend(action_step_findings(rel_path, content))
        for line_no, line in logical_lines(content):
            count_downloads, count_pulls, count_runs, errors = scan_line(rel_path, line_no, line)
            downloads += count_downloads
            pulls += count_pulls
            runs += count_runs
            findings.extend(errors)
        if rel_path.startswith(".github/workflows/"):
            count, errors = workflow_budget(root, rel_path, content, policy)
            budgeted += count
            findings.extend(errors)
    return downloads, pulls, runs, budgeted, findings


def main() -> int:
    """Run the download retry check and report findings or an operational error."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", type=Path, default=Path("."), help="Repository root directory")
    parser.add_argument("--pull-retry-source", type=Path,
                        default=Path(__file__).resolve().parents[1] / "e2e/pull_retry.sh")
    args = parser.parse_args()
    try:
        downloads, pulls, runs, budgeted, findings = scan_repository(
            args.root.resolve(), args.pull_retry_source.resolve())
    except (RuntimeError, OSError, ValueError) as exc:
        print(f"download_retry_check: cannot run: {exc}", file=sys.stderr)
        return 2
    distinct_findings = list(dict.fromkeys(findings))
    if distinct_findings:
        for finding in distinct_findings:
            print(finding, file=sys.stderr)
        print(f"download_retry_check: {len(distinct_findings)} retry finding(s)", file=sys.stderr)
        return 1
    print(f"download_retry_check: ok ({downloads} downloads, {pulls} pulls, {runs} runs) ({budgeted} budgeted jobs)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
