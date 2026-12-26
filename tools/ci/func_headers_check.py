#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Refuse shell and Python functions touched by a change that carry no header comment.

The local form of CodeRabbit's docstring coverage check (#960): every function whose body a
change touches, measured against the merge base with the base ref, must carry a header. Shell
functions come from the shfmt syntax tree (mvdan/sh, pinned in tools/go/go.mod); a file shfmt
cannot parse stops the check with exit 2 naming the file and line. A shell function needs a
comment directly above its definition (shellcheck directives do not count); a Python function
needs a docstring. The working tree is compared, so uncommitted edits count. Exit 0 = no finding,
1 = findings, 2 = the check could not run.
"""

from __future__ import annotations

import argparse
import ast
import json
import os
import re
import stat
import subprocess  # nosec B404  # fixed argv lists, never a shell
import sys
import tempfile
import threading
from pathlib import Path

GIT_TIMEOUT_SECONDS = 30
SHFMT_RESOLVE_TIMEOUT_SECONDS = 300
SHELL_PARSE_TIMEOUT_SECONDS = 60
MAX_SHELL_NODES = 500000
MAX_SOURCE_BYTES = 1048576
MAX_SHFMT_JSON_BYTES = 67108864
MAX_CHANGED_PATHS = 5000
SHELL_SUFFIXES = (".sh", ".bash")
HUNK = re.compile(r"^@@ -\d+(?:,\d+)? \+(\d+)(?:,(\d+))? @@")
C_ESCAPE = re.compile(rb"\\([0-7]{1,3}|[abtnvfr\"\\])")
ESCAPE_MAP = {
    b"a": 7,
    b"b": 8,
    b"t": 9,
    b"n": 10,
    b"v": 11,
    b"f": 12,
    b"r": 13,
    b'"': 34,
    b"\\": 92,
}


class CheckError(Exception):
    """Raised when git, shfmt, or a source file cannot be read."""


def git(root: Path, *args: str) -> str:
    """Run git in root with a deadline and return stdout, raising CheckError on failure."""
    try:
        res = subprocess.run(
            ["git", *args],
            cwd=root,
            capture_output=True,
            text=True,  # nosec B603  # fixed git argv list, no shell; option-like refs are refused before the call
            encoding="utf-8",
            timeout=GIT_TIMEOUT_SECONDS,
            check=False,
        )
    except (OSError, subprocess.TimeoutExpired, UnicodeDecodeError) as exc:
        if isinstance(exc, UnicodeDecodeError):
            raise CheckError(
                f"git {' '.join(args)}: output is not UTF-8: {exc}"
            ) from exc
        raise CheckError(f"git {' '.join(args)}: {exc}") from exc
    if res.returncode != 0:
        raise CheckError(f"git {' '.join(args)}: {res.stderr.strip()}")
    return res.stdout


def unquote_git_path(text: str) -> str:
    """Decode a C-quoted git path containing octal and backslash escapes to UTF-8."""
    raw = text.encode("utf-8")
    out = bytearray()
    last = 0
    for m in C_ESCAPE.finditer(raw):
        out.extend(raw[last : m.start()])
        esc = m.group(1)
        if b"0" <= esc[0:1] <= b"7":
            out.append(int(esc, 8) & 0xFF)
        else:
            out.append(ESCAPE_MAP[esc])
        last = m.end()
    out.extend(raw[last:])
    return out.decode("utf-8", errors="surrogateescape")


def changed_lines(diff: str) -> tuple[dict[str, set[int]], dict[str, set[int]]]:
    """Map each file in a -U0 diff to added line numbers and pure-deletion gap positions."""
    touched: dict[str, set[int]] = {}
    gaps: dict[str, set[int]] = {}
    current = None
    for line in diff.splitlines():
        if line.startswith("+++ "):
            target = line[4:].rstrip("\t")
            if target.startswith('"b/') and target.endswith('"'):
                current = unquote_git_path(target[3:-1])
            elif target.startswith("b/"):
                current = target[2:]
            else:
                current = None
            if current is not None:
                touched.setdefault(current, set())
                gaps.setdefault(current, set())
            continue
        m = HUNK.match(line)
        if m and current is not None:
            start, count = int(m.group(1)), int(m.group(2) or "1")
            if count:
                touched[current].update(range(start, start + count))
            else:
                gaps[current].add(start)
    return touched, gaps


def shfmt_env() -> dict[str, str]:
    """Disable Go workspace mode so the pinned shfmt modfile works in either caller environment."""
    return {**os.environ, "GOWORK": "off"}


def build_shfmt() -> str:
    """Resolve the pinned shfmt binary from this checker's repository once per run."""
    root = Path(__file__).resolve().parents[2]
    try:
        res = subprocess.run(
            [
                "go",
                "tool",
                "-n",
                f"-modfile={root / 'tools/go/go.mod'}",
                "shfmt",
            ],
            cwd=root,
            env=shfmt_env(),
            capture_output=True,
            text=True,  # nosec B603  # pinned go tool argv, no shell
            encoding="utf-8",
            timeout=SHFMT_RESOLVE_TIMEOUT_SECONDS,
            check=False,
        )
    except (OSError, subprocess.TimeoutExpired) as exc:
        raise CheckError(f"go tool -modfile=tools/go/go.mod shfmt: {exc}") from exc
    if res.returncode != 0:
        detail = res.stderr.strip() or res.stdout.strip() or f"exit {res.returncode}"
        raise CheckError(f"go tool -modfile=tools/go/go.mod shfmt: {detail}")
    output = res.stdout.strip()
    binary = Path(output)
    if (
        len(output.splitlines()) != 1
        or not binary.is_absolute()
        or not regular_file(binary, "go tool -modfile=tools/go/go.mod shfmt")
    ):
        raise CheckError(
            "go tool -modfile=tools/go/go.mod shfmt: expected one absolute path to an existing regular file"
        )
    return output


def parse_shell(shfmt: str, path: str, source: str) -> dict:
    """Parse Bash source with the resolved shfmt binary while bounding JSON in memory."""
    root = Path(__file__).resolve().parents[2]
    with tempfile.TemporaryFile() as input_file, tempfile.TemporaryFile() as stderr:
        input_file.write(source.encode("utf-8"))
        input_file.seek(0)
        try:
            proc = subprocess.Popen(
                [
                    "shfmt",
                    "--to-json",
                    "--language-dialect",
                    "bash",
                    "--filename",
                    path,
                ],
                executable=shfmt,
                cwd=root,
                env=shfmt_env(),
                stdin=input_file,
                stdout=subprocess.PIPE,
                stderr=stderr,
                bufsize=0,
            )  # nosec B603  # pinned go tool argv, no shell
        except OSError as exc:
            raise CheckError(f"{path}: go tool shfmt: {exc}") from exc
        output = read_shfmt_output(proc, path, stderr)
        try:
            tree = json.loads(output.decode("utf-8"))
        except (UnicodeDecodeError, ValueError, RecursionError) as exc:
            raise CheckError(f"{path}: shfmt JSON: {exc}") from exc
    if not isinstance(tree, dict) or tree.get("Type") != "File":
        raise CheckError(f"{path}: shfmt JSON: expected File node")
    return tree


def kill_shfmt_for_timeout(proc: subprocess.Popen, timed_out: threading.Event) -> None:
    """Stop shfmt and mark the parse deadline when it has not exited."""
    if proc.poll() is None:
        timed_out.set()
        try:
            proc.kill()
        except OSError:
            pass


def read_bounded_shfmt_output(proc: subprocess.Popen, path: str) -> bytes:
    """Read shfmt stdout without allowing its JSON output to exceed the cap."""
    output = bytearray()
    for _ in range(MAX_SHFMT_JSON_BYTES + 2):
        remaining = MAX_SHFMT_JSON_BYTES - len(output)
        chunk = proc.stdout.read(min(65536, remaining) if remaining else 1)
        if not chunk:
            return bytes(output)
        if len(chunk) > remaining:
            proc.kill()
            proc.wait(timeout=5)
            raise CheckError(f"{path}: shfmt JSON exceeds {MAX_SHFMT_JSON_BYTES} bytes")
        output.extend(chunk)
    proc.kill()
    proc.wait(timeout=5)
    raise CheckError(f"{path}: shfmt JSON exceeds {MAX_SHFMT_JSON_BYTES} bytes")


def read_shfmt_output(proc: subprocess.Popen, path: str, stderr) -> bytes:
    """Read bounded shfmt output, enforcing its deadline and exit status."""
    timed_out = threading.Event()
    timer = threading.Timer(
        SHELL_PARSE_TIMEOUT_SECONDS, kill_shfmt_for_timeout, args=(proc, timed_out)
    )
    timer.start()
    try:
        output = read_bounded_shfmt_output(proc, path)
        try:
            returncode = proc.wait(timeout=5)
        except subprocess.TimeoutExpired as exc:
            proc.kill()
            proc.wait()
            raise CheckError(
                f"{path}: go tool shfmt: timed out after {SHELL_PARSE_TIMEOUT_SECONDS} s"
            ) from exc
        if timed_out.is_set():
            raise CheckError(
                f"{path}: go tool shfmt: timed out after {SHELL_PARSE_TIMEOUT_SECONDS} s"
            )
        if returncode != 0:
            stderr.seek(0)
            message = stderr.read().decode("utf-8", errors="replace").strip()
            raise CheckError(
                f"{path}: go tool shfmt: {message or f'exit {returncode}'}"
            )
        return bytes(output)
    except BaseException:
        if proc.poll() is None:
            proc.kill()
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
        raise
    finally:
        timer.cancel()
        proc.stdout.close()


def shell_line(node: dict, key: str, path: str) -> int:
    """Read a 1-based line number from a shfmt position field, failing closed on overflow."""
    pos = node.get(key)
    line = pos.get("Line", 0) if isinstance(pos, dict) else 0
    if line < 1:
        raise CheckError(f"{path}: shfmt position {key} missing or overflowed")
    return line


def shell_heredoc_end(stmt: dict, path: str, budget: list[int]) -> int:
    """Include heredoc delimiters while enforcing one file-wide walk budget."""
    end = shell_line(stmt, "End", path)
    stack = [stmt]
    while stack:
        budget[0] += 1
        if budget[0] > MAX_SHELL_NODES:
            raise CheckError(
                f"{path}: shfmt syntax tree walks exceed {MAX_SHELL_NODES} nodes"
            )
        node = stack.pop()
        if isinstance(node, list):
            stack.extend(node)
        elif isinstance(node, dict):
            hdoc = node.get("Hdoc")
            if isinstance(hdoc, dict):
                end = max(end, shell_line(hdoc, "End", path))
            stack.extend(node.values())
    return end


def shell_heredoc_redirect(node: dict) -> tuple[str, str] | None:
    """Return a literal delimiter from a here-document redirect, or None if quoted."""
    op = node.get("Op")
    word = node.get("Word")
    parts = word.get("Parts") if isinstance(word, dict) else None
    if op not in ("<<", "<<-") or not isinstance(parts, list) or not parts:
        return None
    if not all(
        isinstance(part, dict)
        and part.get("Type") == "Lit"
        and isinstance(part.get("Value"), str)
        and "\\" not in part["Value"]
        for part in parts
    ):
        return None
    return op, "".join(part["Value"] for part in parts)


def shell_heredocs(
    root: dict, path: str, budget: list[int]
) -> list[tuple[int, int, str, str | None]]:
    """Return heredoc spans and literal unquoted delimiters in a bounded subtree walk."""
    found = []
    stack = [root]
    while stack:
        budget[0] += 1
        if budget[0] > MAX_SHELL_NODES:
            raise CheckError(
                f"{path}: shfmt syntax tree walks exceed {MAX_SHELL_NODES} nodes"
            )
        node = stack.pop()
        if isinstance(node, list):
            stack.extend(node)
        elif isinstance(node, dict):
            hdoc = node.get("Hdoc")
            if isinstance(hdoc, dict):
                start = shell_line(hdoc, "Pos", path)
                end = shell_line(hdoc, "End", path)
                op = node.get("Op")
                redirect = shell_heredoc_redirect(node)
                delimiter = redirect[1] if redirect is not None else None
                found.append((start, end, op if isinstance(op, str) else "", delimiter))
            stack.extend(node.values())
    return found


def shell_empty_heredocs(
    root: dict, lines: list[str], path: str
) -> set[tuple[int, int]]:
    """Find empty literal heredocs by their surviving terminator for deletion ownership."""
    spans = set()
    stack = [root]
    visited = 0
    while stack:
        visited += 1
        if visited > MAX_SHELL_NODES:
            raise CheckError(
                f"{path}: shfmt syntax tree walks exceed {MAX_SHELL_NODES} nodes"
            )
        node = stack.pop()
        if isinstance(node, list):
            stack.extend(node)
        elif isinstance(node, dict):
            redirect = shell_heredoc_redirect(node)
            if redirect is not None and not isinstance(node.get("Hdoc"), dict):
                op, delimiter = redirect
                after = shell_line(node, "End", path) + 1
                for line_no in range(after, min(len(lines) + 1, MAX_SOURCE_BYTES + 1)):
                    physical = lines[line_no - 1]
                    if op == "<<-":
                        physical = physical.lstrip("\t")
                    if physical == delimiter:
                        spans.add((line_no, line_no))
                        break
            stack.extend(node.values())
    return spans


def shell_check_joined_heredocs(
    docs: list[tuple[int, int, str, str | None]], lines: list[str], path: str
) -> None:
    """Reject unquoted delimiters Bash joins before shfmt's recorded terminator."""
    for start, end, op, delimiter in docs:
        if delimiter is None:
            continue
        if start > len(lines) or end > len(lines) + 1 or end <= start:
            raise CheckError(f"{path}:{start}: here-document span exceeds source")
        joined = ""
        logical_start = start
        first_physical = True
        for line_no in range(start, min(end, len(lines) + 1)):
            physical = lines[line_no - 1]
            if first_physical and op == "<<-":
                physical = physical.lstrip("\t")
            first_physical = False
            slashes = len(physical) - len(physical.rstrip("\\"))
            if slashes % 2:
                joined += physical[:-1]
                continue
            joined += physical
            if joined == delimiter:
                raise CheckError(
                    f"{path}:{logical_start}: here-document delimiter joined "
                    "by backslash-newline ends before shfmt's terminator"
                )
            joined = ""
            logical_start = line_no + 1
            first_physical = True


def shell_func_end(cmd: dict, start: int, path: str, budget: list[int]) -> int:
    """Return the body and heredoc end before any chained BinaryCmd right operand."""
    stmt = cmd.get("Body")
    for _ in range(MAX_SHELL_NODES):
        if not isinstance(stmt, dict):
            raise CheckError(f"{path}:{start}: shfmt FuncDecl Body missing")
        inner = stmt.get("Cmd")
        if not isinstance(inner, dict) or inner.get("Type") != "BinaryCmd":
            return shell_heredoc_end(stmt, path, budget)
        stmt = inner.get("X")
    raise CheckError(f"{path}: shfmt syntax tree exceeds {MAX_SHELL_NODES} nodes")


def timed_func_decl(
    node: dict, path: str, budget: list[int], timed_stmts: set[int]
) -> tuple[dict, dict, list[dict]] | None:
    """Charge timed unwraps and memoize non-function chains while finding functions."""
    stmt = node
    seen = []
    passed = [node]
    for _ in range(MAX_SHELL_NODES + 1):
        cmd = stmt.get("Cmd")
        if not isinstance(cmd, dict) or cmd.get("Type") != "TimeClause":
            break
        budget[0] += 1
        if budget[0] > MAX_SHELL_NODES:
            raise CheckError(
                f"{path}: shfmt syntax tree walks exceed {MAX_SHELL_NODES} nodes"
            )
        inner = cmd.get("Stmt")
        if not isinstance(inner, dict) or inner.get("Comments"):
            timed_stmts.update(id(item) for item in passed)
            return None
        seen.append(inner)
        passed.append(inner)
        stmt = inner
    else:
        raise CheckError(
            f"{path}: shfmt syntax tree walks exceed {MAX_SHELL_NODES} nodes"
        )
    cmd = stmt.get("Cmd")
    if not seen or not isinstance(cmd, dict) or cmd.get("Type") != "FuncDecl":
        timed_stmts.update(id(item) for item in passed[:-1])
        return None
    seen.append(stmt)
    return node, cmd, seen


def shell_func_entry(
    node: dict, cmd: dict, path: str, budget: list[int], lines: list[str]
) -> tuple[
    str,
    int,
    int,
    int,
    list[dict],
    list[tuple[int, int, str, str | None]],
    set[tuple[int, int]],
]:
    """Read one FuncDecl and its comment statement, failing closed on bad nodes."""
    first = shell_line(node, "Pos", path)
    start = shell_line(cmd, "Pos", path)
    end = shell_func_end(cmd, start, path, budget)
    name = cmd.get("Name")
    if not isinstance(name, dict) or not name.get("Value"):
        raise CheckError(f"{path}:{start}: anonymous functions are a zsh feature")
    comments = node.get("Comments", [])
    if len(comments) > MAX_SHELL_NODES:
        raise CheckError(f"{path}:{start}: more than {MAX_SHELL_NODES} comments")
    for comment in comments:
        shell_line(comment, "Hash", path)
    return (
        name["Value"],
        first,
        start,
        end,
        comments,
        shell_heredocs(node, path, budget),
        shell_empty_heredocs(node, lines, path),
    )


def stmt_func_entry(
    node: dict, timed_stmts: set[int], path: str, budget: list[int], lines: list[str]
) -> (
    tuple[
        str,
        int,
        int,
        int,
        list[dict],
        list[tuple[int, int, str, str | None]],
        set[tuple[int, int]],
    ]
    | None
):
    """Read a FuncDecl from a statement or TimeClause, skipping seen inner ones."""
    cmd = node.get("Cmd")
    if not isinstance(cmd, dict):
        return None
    if id(node) in timed_stmts:
        return None
    timed = timed_func_decl(node, path, budget, timed_stmts)
    if timed is not None:
        outer, func, seen = timed
        timed_stmts.update(id(stmt) for stmt in seen)
        return shell_func_entry(outer, func, path, budget, lines)
    if cmd.get("Type") == "FuncDecl":
        return shell_func_entry(node, cmd, path, budget, lines)
    return None


def shell_functions(
    tree: dict, path: str, lines: list[str]
) -> list[
    tuple[
        str,
        int,
        int,
        int,
        list[dict],
        list[tuple[int, int, str, str | None]],
        set[tuple[int, int]],
    ]
]:
    """Find every shell FuncDecl, including timed and nested ones, with comments."""
    found = []
    timed_stmts: set[int] = set()
    budget = [0]
    stack = [tree]
    visited = 0
    while stack:
        visited += 1
        if visited > MAX_SHELL_NODES:
            raise CheckError(
                f"{path}: shfmt syntax tree exceeds {MAX_SHELL_NODES} nodes"
            )
        node = stack.pop()
        if isinstance(node, list):
            stack.extend(node)
        elif isinstance(node, dict):
            entry = stmt_func_entry(node, timed_stmts, path, budget, lines)
            if entry is not None:
                found.append(entry)
            stack.extend(node.values())
    return found


def shell_standalone_line(comment: dict, lines: list[str], path: str) -> int | None:
    """Return a standalone comment's line using shfmt's byte coordinates, or None."""
    line = shell_line(comment, "Hash", path)
    pos = comment.get("Hash")
    col = pos.get("Col") if isinstance(pos, dict) else None
    if not isinstance(col, int) or col < 1:
        raise CheckError(f"{path}: shfmt position Hash.Col missing or overflowed")
    if line > len(lines):
        raise CheckError(f"{path}: shfmt position Hash.Line exceeds source")
    raw = lines[line - 1].encode("utf-8")
    if col > len(raw) or raw[col - 1 : col] != b"#":
        raise CheckError(f"{path}:{line}: shfmt comment position outside source")
    if raw[: col - 1].strip(b" \t"):
        return None
    return line


def shell_header_ok(
    comments: list[dict], first: int, lines: list[str], path: str
) -> bool:
    """Accept standalone attached headers above a function, skipping shellcheck directives."""
    by_line = {}
    for comment in comments:
        line = shell_standalone_line(comment, lines, path)
        if line is not None:
            by_line[line] = comment.get("Text", "")
    line = first - 1
    for _ in range(len(comments) + 1):
        text = by_line.get(line)
        if text is None:
            return False
        if text.lstrip().startswith("shellcheck "):
            line -= 1
            continue
        return not text.startswith("!")
    return False


def shell_findings(
    shfmt: str, path: str, source: str, touched: set[int], gaps: set[int]
) -> list[str]:
    """List touched shell functions lacking an attached header comment using shfmt."""
    found = []
    lines = source.split("\n")  # shfmt increments line positions on newline bytes only.
    tree = parse_shell(shfmt, path, source)
    all_heredocs = shell_heredocs(tree, path, [0])
    shell_check_joined_heredocs(all_heredocs, lines, path)
    all_spans = {(begin, finish) for begin, finish, _, _ in all_heredocs}
    all_spans.update(shell_empty_heredocs(tree, lines, path))
    for name, first, start, end, comments, own_heredocs, own_empty in shell_functions(
        tree, path, lines
    ):
        own_spans = {(begin, finish) for begin, finish, _, _ in own_heredocs}
        own_spans.update(own_empty)
        foreign = [
            (begin, finish)
            for begin, finish in all_spans
            if (begin, finish) not in own_spans
        ]
        own_touched = {
            line
            for line in touched
            if not any(begin <= line < finish for begin, finish in foreign)
        }
        own_gaps = {
            gap
            for gap in gaps
            if not any(begin - 1 <= gap < finish for begin, finish in foreign)
        }
        is_touched = (
            bool(own_touched.intersection(range(first, end + 1)))
            or any(first <= gap < end for gap in own_gaps)
            or any(
                begin - 1 <= gap < finish for gap in gaps for begin, finish in own_empty
            )
        )
        if is_touched and not shell_header_ok(comments, first, lines, path):
            found.append(f"{path}:{start}: shell function {name} has no header comment")
    return found


def python_findings(
    path: str, source: str, touched: set[int], gaps: set[int]
) -> list[str]:
    """List touched Python functions in path that lack a docstring."""
    try:
        tree = ast.parse(source, filename=path)
    except SyntaxError as exc:
        raise CheckError(f"{path}: {exc}") from exc
    found = []
    for node in ast.walk(tree):
        if not isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef)):
            continue
        first = min([node.lineno, *(d.lineno for d in node.decorator_list)])
        last = node.end_lineno or node.lineno
        is_touched = bool(touched.intersection(range(first, last + 1))) or any(
            first <= s < last for s in gaps
        )
        if is_touched and ast.get_docstring(node) is None:
            found.append(
                f"{path}:{node.lineno}: Python function {node.name} has no docstring"
            )
    return found


def file_findings(
    root: Path, path: str, touched: set[int], gaps: set[int], shfmt: str | None
) -> list[str]:
    """Read one changed file and check touched functions using the resolved shell parser."""
    full = root / path
    if not regular_file(full, path) or not path.endswith((*SHELL_SUFFIXES, ".py")):
        return []
    source_size(full, path)
    try:
        source = full.read_text(encoding="utf-8")
    except (OSError, UnicodeDecodeError) as exc:
        raise CheckError(f"{path}: {exc}") from exc
    if path.endswith(".py"):
        return python_findings(path, source, touched, gaps)
    if shfmt is None:
        raise CheckError(f"{path}: go tool shfmt: parser binary unavailable")
    return shell_findings(shfmt, path, source, touched, gaps)


def regular_file(full: Path, path: str) -> bool:
    """Check regularity without Path.is_file hiding an unencodable path and skipping it."""
    try:
        info = full.stat()
    except (FileNotFoundError, NotADirectoryError):
        return False
    except (OSError, ValueError) as exc:
        raise CheckError(f"{path}: cannot inspect file: {exc}") from exc
    return stat.S_ISREG(info.st_mode)


def source_size(full: Path, path: str) -> int:
    """Reject oversized regular files before reading their source into memory."""
    try:
        size = full.stat().st_size
    except (OSError, ValueError) as exc:
        raise CheckError(f"{path}: cannot inspect file: {exc}") from exc
    if size > MAX_SOURCE_BYTES:
        raise CheckError(f"{path}: {size} bytes exceeds {MAX_SOURCE_BYTES}")
    return size


def add_untracked(
    root: Path, touched_by_file: dict[str, set[int]], gaps_by_file: dict[str, set[int]]
) -> None:
    """Add every line of each untracked shell or Python file to the touched maps."""
    untracked = git(
        root,
        "ls-files",
        "-z",
        "--others",
        "--exclude-standard",
        "--",
        "*.sh",
        "*.bash",
        "*.py",
    )
    paths = [path for path in untracked.split("\0") if path]
    if len(paths) > MAX_CHANGED_PATHS:
        raise CheckError(f"untracked paths exceed {MAX_CHANGED_PATHS}")
    for path in paths:
        full = root / path
        if not regular_file(full, path):
            continue
        source_size(full, path)
        try:
            line_count = len(full.read_text(encoding="utf-8").splitlines())
        except (OSError, UnicodeDecodeError) as exc:
            raise CheckError(f"{path}: {exc}") from exc
        touched_by_file.setdefault(path, set()).update(range(1, line_count + 1))
        gaps_by_file.setdefault(path, set())


def run(root: Path, base: str) -> list[str]:
    """Resolve shfmt once and return findings between base's merge base and the work tree."""
    if base.startswith("-"):
        raise CheckError(f"base ref {base} starts with '-'")
    merge_base = git(root, "merge-base", base, "HEAD").strip()
    diff = git(
        root,
        "diff",
        "-U0",
        "--no-color",
        "--no-ext-diff",
        merge_base,
        "--",
        "*.sh",
        "*.bash",
        "*.py",
    )
    touched_by_file, gaps_by_file = changed_lines(diff)
    add_untracked(root, touched_by_file, gaps_by_file)
    findings = []
    paths = sorted(touched_by_file.keys() | gaps_by_file.keys())
    if len(paths) > MAX_CHANGED_PATHS:
        raise CheckError(f"changed paths exceed {MAX_CHANGED_PATHS}")
    shell_paths = [
        path
        for path in paths
        if path.endswith(SHELL_SUFFIXES) and regular_file(root / path, path)
    ]
    shfmt = build_shfmt() if shell_paths else None
    for path in paths:
        findings.extend(
            file_findings(
                root,
                path,
                touched_by_file.get(path, set()),
                gaps_by_file.get(path, set()),
                shfmt,
            )
        )
    return findings


def main() -> int:
    """Parse arguments, run the check and print findings."""
    # Preserve the locale codec while making non-ASCII finding paths safe to print.
    sys.stdout.reconfigure(errors="backslashreplace")
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument(
        "--base",
        default=os.environ.get("FUNC_HEADERS_BASE", "origin/main"),
        help="ref whose merge base with HEAD the change is measured from",
    )
    parser.add_argument("--root", default=".", help="repository root")
    args = parser.parse_args()
    try:
        findings = run(Path(args.root), args.base)
    except CheckError as exc:
        print(f"func_headers_check: cannot run: {exc}", file=sys.stderr)
        return 2
    for f in findings:
        print(f)
    if findings:
        print(
            f"func_headers_check: {len(findings)} touched function(s) without a header",
            file=sys.stderr,
        )
        return 1
    print(
        f"func_headers_check: ok (touched shell and Python functions since {args.base} carry a header)"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
