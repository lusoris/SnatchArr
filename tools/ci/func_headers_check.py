#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Refuse touched functions without a language-appropriate header.

The local form of CodeRabbit's docstring coverage check (#960, #971): every function whose body
a change touches, measured against the merge base with the base ref, must carry a header. A
shell function needs a comment line above it (shellcheck directives do not count); Python needs
a docstring. Go headers may include comments above Go directives, including nolint directives.
Rust headers walk across blank lines, comments and attributes; only `///`, outer `/** */` and
text-valued `#[doc = ...]` count. Function spans include their header regions, so removed header
text counts as a touch. Rust `// @generated` and `//! @generated` markers in the first 20 lines
skip a file. The working tree is compared, so uncommitted edits count. Exit 0 = no finding, 1 =
findings, 2 = the check could not run.
"""

from __future__ import annotations

import argparse
import ast
import os
import re
import subprocess  # nosec B404  # runs only git with a fixed argument list, never a shell
import sys
from dataclasses import dataclass
from pathlib import Path

GIT_TIMEOUT_SECONDS = 30
MAX_FILE_LINES = 20000
SHELL_SUFFIXES = (".sh", ".bash")
SHELL_DEF = re.compile(
    r"^(\s*)(?:function\s+)?([A-Za-z_][A-Za-z0-9_:.-]*)\s*\(\)\s*(?:(\{.*\})(?:\s*$|\s+#.*)|\{?(?:\s*$|\s+#.*))|"
    r"^(\s*)function\s+([A-Za-z_][A-Za-z0-9_:.-]*)\s*(?:(\{.*\})(?:\s*$|\s+#.*)|\{?(?:\s*$|\s+#.*))"
)
HEREDOC_START = re.compile(r"(?<!<)<<(?!<)(-?)\s*['\"]?([A-Za-z_][A-Za-z0-9_]*)['\"]?")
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

# Top-level Go function or method (gofmt keeps `func` in column 0): group 1 is the name.
GO_FUNC = re.compile(
    r"^func\s+(?:\([^)]*\)\s*)?(?P<name>[^\W\d]\w*)\s*[\[(]", re.UNICODE
)
# Go generated-file marker (https://go.dev/s/generatedcode), valid before the package clause.
GO_GENERATED = re.compile(r"^// Code generated .* DO NOT EDIT\.$")
# Rust function item; rustfmt indents methods inside impl, trait and mod blocks: group 1 is the
# indent, group 2 the name.
RUST_FN = re.compile(
    r"^(?P<indent>\s*)(?:#\[[^]]+\]\s*)*(?:pub(?:\([^)]*\))?\s+)?(?:(?:const|async|safe|unsafe)\s+)*"
    r'(?:extern(?:\s+(?:"[^"]*"|r#*"[^"]*"#*))?\s+)?fn\s+'
    r"(?P<name>(?:r#)?[^\W\d]\w*)",
    re.UNICODE,
)
RUST_GENERATED_LINES = 20
CHECKED_SUFFIXES = (*SHELL_SUFFIXES, ".py", ".go", ".rs")
PATHSPECS = ("*.sh", "*.bash", "*.py", "*.go", "*.rs")


class CheckError(Exception):
    """Raised when git cannot answer or a file cannot be read."""


def git(root: Path, *args: str) -> str:
    """Run git in root with a deadline and return stdout, raising CheckError on failure."""
    try:
        res = subprocess.run(
            ["git", *args],
            cwd=root,
            capture_output=True,
            text=True,  # nosec B603  # fixed git argv list, no shell; option-like refs are refused before the call
            timeout=GIT_TIMEOUT_SECONDS,
            check=False,
        )
    except (OSError, subprocess.TimeoutExpired) as exc:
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


def changed_lines(
    diff: str,
) -> tuple[dict[str, set[int]], dict[str, set[int]], dict[str, dict[int, str]]]:
    """Map changed lines, deletion gaps and deleted-tail text by file."""
    touched: dict[str, set[int]] = {}
    gaps: dict[str, set[int]] = {}
    tails: dict[str, dict[int, str]] = {}
    current = None
    gap = None
    deleted: list[str] = []
    in_hunk = False
    for line in diff.splitlines():
        if line.startswith("diff --git "):
            if current is not None and gap is not None and deleted:
                tails[current][gap] = "\n".join(deleted)
            current, gap, deleted, in_hunk = None, None, [], False
            continue
        if not in_hunk and line.startswith("+++ "):
            current = diff_path(line)
            if current is not None:
                touched.setdefault(current, set())
                gaps.setdefault(current, set())
                tails.setdefault(current, {})
            continue
        m = HUNK.match(line)
        if m and current is not None:
            in_hunk = True
            gap, deleted = record_hunk(m, current, touched, gaps, tails, gap, deleted)
            continue
        if in_hunk:
            gap, deleted = record_deleted(line, current, gaps, gap, deleted)
    if current is not None and gap is not None and deleted:
        tails[current][gap] = "\n".join(deleted)
    return touched, gaps, tails


def diff_path(line: str) -> str | None:
    """Decode one target path line from a unified diff."""
    target = line[4:].rstrip("\t")
    if target.startswith('"b/') and target.endswith('"'):
        return unquote_git_path(target[3:-1])
    return target[2:] if target.startswith("b/") else None


def record_hunk(
    match: re.Match[str],
    current: str,
    touched: dict[str, set[int]],
    gaps: dict[str, set[int]],
    tails: dict[str, dict[int, str]],
    gap: int | None,
    deleted: list[str],
) -> tuple[int | None, list[str]]:
    """Record changed lines or deletion gap for a file and finalize the prior hunk tail."""
    start, count = int(match.group(1)), int(match.group(2) or "1")
    if gap is not None and deleted:
        tails[current][gap] = "\n".join(deleted)
    if count:
        touched[current].update(range(start, start + count))
    else:
        gaps[current].add(start)
    return start, []


def record_deleted(
    line: str,
    current: str | None,
    gaps: dict[str, set[int]],
    gap: int | None,
    deleted: list[str],
) -> tuple[int | None, list[str]]:
    """Collect deleted lines in a hunk, including replacement hunks."""
    if current is None or gap is None:
        return gap, deleted
    if line.startswith("-"):
        gaps[current].add(gap)
        deleted.append(line[1:])
    return gap, deleted


def mask_line(line: str, start: int, end: int) -> str:
    """Replace a source interval with spaces while preserving tabs and offsets."""
    return "".join("\t" if char == "\t" else " " for char in line[start:end])


@dataclass
class GoLex:
    """Keep Go lexical state across source lines."""

    mode: str = "code"
    block_start: int = -1


def go_scan(
    lines: list[str],
) -> tuple[list[str], list[str], dict[int, tuple[int, str]]]:
    """Mask Go strings and comments, recording state and block-comment endings per line."""
    states, masked, endings = [], [], {}
    state = GoLex()
    for row, line in enumerate(lines):
        states.append(state.mode)
        masked.append(go_scan_line(line, row, state, endings))
    return states, masked, endings


def go_scan_line(
    line: str, row: int, state: GoLex, endings: dict[int, tuple[int, str]]
) -> str:
    """Mask one Go source line and update its lexical state."""
    out, i = [], 0
    for _ in range(len(line)):
        if i >= len(line):
            break
        if state.mode == "block":
            fragment, i = go_block_fragment(line, i, row, state, endings)
        elif state.mode in ("raw", "string", "rune"):
            fragment, i = go_string_fragment(line, i, state)
        else:
            fragment, i = go_code_fragment(line, i, row, state)
        out.append(fragment)
    if state.mode in ("string", "rune"):
        state.mode = "code"
    return "".join(out)


def go_block_fragment(
    line: str, i: int, row: int, state: GoLex, endings: dict[int, tuple[int, str]]
) -> tuple[str, int]:
    """Mask a Go block comment character or closing delimiter."""
    if line[i : i + 2] == "*/":
        state.mode = "code"
        endings[row] = (state.block_start, "plain")
        return "  ", i + 2
    return mask_line(line, i, i + 1), i + 1


def go_string_fragment(line: str, i: int, state: GoLex) -> tuple[str, int]:
    """Mask a Go string or rune character and its escape if present."""
    close = "`" if state.mode == "raw" else ("'" if state.mode == "rune" else '"')
    if state.mode != "raw" and line[i] == "\\" and i + 1 < len(line):
        return "  ", i + 2
    if line[i] == close:
        state.mode = "code"
    return mask_line(line, i, i + 1), i + 1


def go_code_fragment(line: str, i: int, row: int, state: GoLex) -> tuple[str, int]:
    """Return source code or begin a Go comment or string."""
    pair = line[i : i + 2]
    if pair == "//":
        return mask_line(line, i, len(line)), len(line)
    if pair == "/*":
        state.mode, state.block_start = "block", row
        return "  ", i + 2
    if line[i] in ('"', "'", "`"):
        state.mode = {'"': "string", "'": "rune", "`": "raw"}[line[i]]
        return " ", i + 1
    return line[i], i + 1


def rust_raw_start(line: str, index: int) -> tuple[str, int] | None:
    """Return raw-string hash count and content start for Rust raw-string prefixes."""
    start = index
    if line[index : index + 1] in ("b", "c") and line[index + 1 : index + 2] == "r":
        start += 1
    if line[start : start + 1] != "r":
        return None
    cursor = start + 1
    for pos in range(cursor, len(line)):
        if line[pos] != "#":
            break
        cursor += 1
    return (
        (line[start + 1 : cursor], cursor + 1)
        if line[cursor : cursor + 1] == '"'
        else None
    )


@dataclass
class RustLex:
    """Keep Rust comment and literal state across source lines."""

    mode: str = "code"
    depth: int = 0
    block_start: int = -1
    block_kind: str = "plain"
    hashes: int = 0
    escaped: bool = False


def rust_scan(
    lines: list[str],
) -> tuple[list[str], list[str], dict[int, tuple[int, str]]]:
    """Mask Rust strings and nested comments, recording each block-comment ending."""
    states, masked, endings = [], [], {}
    state = RustLex()
    for row, line in enumerate(lines):
        states.append(state.mode)
        masked.append(rust_scan_line(line, row, state, endings))
    return states, masked, endings


def rust_scan_line(
    line: str, row: int, state: RustLex, endings: dict[int, tuple[int, str]]
) -> str:
    """Mask one Rust source line without discarding an open string."""
    out, i = [], 0
    for _ in range(len(line)):
        if i >= len(line):
            break
        if state.mode == "block":
            fragment, i = rust_block_fragment(line, i, row, state, endings)
        elif state.mode in ("string", "raw"):
            fragment, i = rust_string_fragment(line, i, state)
        else:
            fragment, i = rust_code_fragment(line, i, row, state)
        out.append(fragment)
    if state.mode == "string":
        state.escaped = False
    return "".join(out)


def rust_block_fragment(
    line: str, i: int, row: int, state: RustLex, endings: dict[int, tuple[int, str]]
) -> tuple[str, int]:
    """Mask a nested Rust block comment and record its outer ending."""
    pair = line[i : i + 2]
    if pair == "/*":
        state.depth += 1
        return "  ", i + 2
    if pair == "*/":
        state.depth -= 1
        if state.depth == 0:
            state.mode = "code"
            endings[row] = (state.block_start, state.block_kind)
        return "  ", i + 2
    return mask_line(line, i, i + 1), i + 1


def rust_string_fragment(line: str, i: int, state: RustLex) -> tuple[str, int]:
    """Mask Rust string content, including escapes that cross line boundaries."""
    char = line[i]
    if state.mode == "raw":
        if char == '"' and line[i + 1 : i + 1 + state.hashes] == "#" * state.hashes:
            state.mode = "code"
            return " " * (1 + state.hashes), i + 1 + state.hashes
        return mask_line(line, i, i + 1), i + 1
    if state.escaped:
        state.escaped = False
        return mask_line(line, i, i + 1), i + 1
    if char == "\\":
        state.escaped = True
        return " ", i + 1
    if char == '"':
        state.mode = "code"
    return mask_line(line, i, i + 1), i + 1


def rust_code_fragment(line: str, i: int, row: int, state: RustLex) -> tuple[str, int]:
    """Return Rust code or begin a comment, string, or character literal."""
    pair = line[i : i + 2]
    if pair == "//":
        return mask_line(line, i, len(line)), len(line)
    if pair == "/*":
        state.mode, state.depth, state.block_start = "block", 1, row
        state.block_kind = rust_block_kind(line, i)
        return "  ", i + 2
    raw = rust_raw_start(line, i)
    if raw is not None:
        state.mode, state.hashes = "raw", len(raw[0])
        return mask_line(line, i, raw[1]), raw[1]
    if line[i] in ("b", "c") and line[i + 1 : i + 2] == '"':
        state.mode, state.escaped = "string", False
        return "  ", i + 2
    if line[i] == '"':
        state.mode, state.escaped = "string", False
        return " ", i + 1
    if line[i] == "'":
        end = rust_char_literal_end(line, i)
        if end is not None:
            return mask_line(line, i, end), end
    return line[i], i + 1


def rust_block_kind(line: str, i: int) -> str:
    """Classify the outer opener of a Rust block comment."""
    if line[i : i + 3] == "/*!":
        return "inner"
    if line[i : i + 3] == "/**" and line[i + 3 : i + 4] not in ("*", "/"):
        return "outer"
    return "plain"


def rust_char_literal_end(line: str, start: int) -> int | None:
    """Find a same-line Rust character literal end, distinguishing lifetimes."""
    literal = re.match(
        r"'(?:[^\\'\n]|\\(?:[nrt0\\'\"]|x[0-7][0-9A-Fa-f]|u\{[0-9A-Fa-f_]+\}))'",
        line[start:],
    )
    return start + literal.end() if literal else None


def shell_header(lines: list[str], def_idx: int) -> tuple[bool, int]:
    """Return shell header validity and first header line for a definition."""
    i = def_idx - 1
    while i >= 0 and lines[i].strip().startswith("# shellcheck "):
        i -= 1
    has_header = (
        i >= 0 and lines[i].lstrip().startswith("#") and not lines[i].startswith("#!")
    )
    return has_header, i + 1 if has_header else i + 2


def shell_function_end(lines: list[str], idx: int, indent: str) -> int:
    """Find the closing line index (0-based) for a multiline shell function starting at idx."""
    heredoc: str | None = None
    heredoc_dash = False
    for j in range(idx + 1, min(len(lines), idx + 1 + MAX_FILE_LINES)):
        line = lines[j]
        if heredoc is not None:
            target = line.lstrip("\t") if heredoc_dash else line
            if target == heredoc:
                heredoc = None
            continue
        m_hero = HEREDOC_START.search(line)
        if m_hero:
            heredoc_dash = bool(m_hero.group(1))
            heredoc = m_hero.group(2)
            continue
        r = line.rstrip()
        if r in (f"{indent}}}", f"{indent}}};") or line.startswith(
            (f"{indent}}} ", f"{indent}}}; ")
        ):
            return j
    return idx


def shell_functions(lines: list[str]) -> list[tuple[str, int, int]]:
    """Return (name, first line, last line), 1-based, for each shell function definition."""
    funcs = []
    for idx, text in enumerate(lines):
        m = SHELL_DEF.match(text)
        if not m:
            continue
        indent = m.group(1) if m.group(1) is not None else m.group(4)
        name = m.group(2) or m.group(5)
        is_one_line = bool(m.group(3) or m.group(6))
        end = idx if is_one_line else shell_function_end(lines, idx, indent)
        funcs.append((name, idx + 1, end + 1))
    return funcs


def shell_findings(
    path: str,
    lines: list[str],
    touched: set[int],
    gaps: set[int],
    tails: dict[int, str],
) -> list[str]:
    """List touched shell functions in path that lack a header comment."""
    found = []
    for name, start, end in shell_functions(lines):
        has_header, header = shell_header(lines, start - 1)
        is_touched = function_touched(
            start, end, header, touched, gaps, tails, "shell", lines
        )
        if is_touched and not has_header:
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


def function_touched(
    first: int,
    last: int,
    header: int,
    touched: set[int],
    gaps: set[int],
    tails: dict[int, str],
    language: str,
    lines: list[str],
) -> bool:
    """Test body, added header text and deleted header-tail overlap for one function."""
    if touched.intersection(range(first, last + 1)):
        return True
    if any(first <= gap < last for gap in gaps):
        return True
    if any(
        header <= line < first and line <= len(lines) and bool(lines[line - 1].strip())
        for line in touched
    ):
        return True
    markers = {
        "shell": ("#",),
        "go": ("//", "/*", "*"),
        "rust": ("//", "/*", "*", "#["),
    }[language]
    return any(
        header - 1 <= gap <= first
        and any(
            row.lstrip().startswith(markers) for row in tails.get(gap, "").splitlines()
        )
        for gap in gaps
    )


def go_directive(text: str) -> bool:
    """Report whether a Go comment follows go/ast or golangci nolint directive syntax."""
    if not text.startswith("//"):
        return False
    body = text[2:]
    trimmed = body.lstrip("/ ")
    return (
        body.startswith(("line ", "extern ", "export "))
        or re.match(r"^[a-z0-9]+:[a-z0-9]", body) is not None
        or re.match(r"^nolint( |:|$)", trimmed) is not None
    )


def go_header(
    lines: list[str],
    states: list[str],
    masked: list[str],
    endings: dict[int, tuple[int, str]],
    def_idx: int,
) -> tuple[bool, int]:
    """Return Go header validity and first header line, skipping directive comments."""
    i = def_idx - 1
    while (
        i >= 0 and lines[i].strip().startswith("//") and go_directive(lines[i].strip())
    ):
        i -= 1
    if i < 0:
        return False, i + 2
    above = lines[i].strip()
    block_doc = not masked[i].strip() and i in endings and endings[i][0] >= 0
    if block_doc:
        opener = lines[endings[i][0]].lstrip()
        block_doc = not opener.startswith("/*line ")
    comment = (above.startswith("//") and states[i] == "code") or block_doc
    return comment, i + 1 if comment else i + 2


def go_function_end(masked: list[str], states: list[str], idx: int) -> int:
    """Find Go function end using masked signature and code-state closing braces."""
    paren = bracket = 0
    for row in range(idx, min(len(masked), idx + MAX_FILE_LINES)):
        for char in masked[row]:
            paren, bracket, brace = go_signature_step(char, paren, bracket)
            if brace:
                if masked[row].rstrip().endswith("}"):
                    return row
                if not masked[row].rstrip().endswith("{"):
                    return row
                opening = row
                break
        else:
            if paren == bracket == 0:
                return row
            continue
        break
    else:
        return min(len(masked) - 1, idx + MAX_FILE_LINES - 1)
    opening = row
    for j in range(opening + 1, min(len(masked), opening + 1 + MAX_FILE_LINES)):
        if states[j] == "code" and masked[j] == "}":
            return j
    return min(len(masked) - 1, opening + MAX_FILE_LINES)


def go_signature_step(char: str, paren: int, bracket: int) -> tuple[int, int, bool]:
    """Update Go signature delimiter depths and report a top-level body opener."""
    if char == "(":
        paren += 1
    elif char == ")":
        paren = max(0, paren - 1)
    elif char == "[":
        bracket += 1
    elif char == "]":
        bracket = max(0, bracket - 1)
    return paren, bracket, char == "{" and paren == bracket == 0


def go_generated(lines: list[str], states: list[str]) -> bool:
    """Report whether a generated-code marker precedes the package clause."""
    for row, text in enumerate(lines):
        if states[row] == "code" and GO_GENERATED.match(text):
            return True
        if text.startswith("package "):
            return False
    return False


def go_findings(
    path: str,
    lines: list[str],
    touched: set[int],
    gaps: set[int],
    tails: dict[int, str],
) -> list[str]:
    """List touched Go functions and methods in path that lack a doc comment."""
    states, masked, endings = go_scan(lines)
    if go_generated(lines, states):
        return []
    found = []
    for idx, text in enumerate(masked):
        m = GO_FUNC.match(text) if states[idx] == "code" else None
        if not m:
            continue
        first, last = idx + 1, go_function_end(masked, states, idx) + 1
        has_header, header = go_header(lines, states, masked, endings, idx)
        if (
            function_touched(first, last, header, touched, gaps, tails, "go", lines)
            and not has_header
        ):
            found.append(
                f"{path}:{first}: Go function {m.group('name')} has no doc comment"
            )
    return found


def rust_attr_start(masked: list[str], end: int) -> int:
    """Find the opening line of a trailing Rust outer attribute by bracket depth."""
    depth = 0
    for row in range(end, max(-1, end - MAX_FILE_LINES), -1):
        for char in reversed(masked[row]):
            if char == "]":
                depth += 1
            elif char == "[":
                depth -= 1
                if depth == 0 and "#" in masked[row][: masked[row].find("[")]:
                    return row
        if depth == 0 and row < end:
            return -1
    return -1


def rust_header(
    lines: list[str],
    masked: list[str],
    endings: dict[int, tuple[int, str]],
    def_idx: int,
) -> tuple[bool, int]:
    """Walk Rust comments, block docs and attributes above a function."""
    i = def_idx - 1
    for _ in range(MAX_FILE_LINES):
        if i < 0:
            return False, 0
        kind, start = rust_header_item(lines, masked, endings, i)
        if kind == "doc":
            return True, start + 1
        if kind == "skip":
            i = start - 1
            continue
        return False, start + (1 if kind == "stop_at" else 2)
    return False, 0


def rust_header_item(
    lines: list[str], masked: list[str], endings: dict[int, tuple[int, str]], i: int
) -> tuple[str, int]:
    """Classify one preceding Rust header item and its first line."""
    raw, code = lines[i].strip(), masked[i].strip()
    if not raw:
        return "skip", i
    block = rust_header_block(code, i, endings)
    if block is not None:
        valid, start = block
        return ("doc" if valid else "skip"), start
    line_doc = rust_line_doc(raw)
    if line_doc is not None:
        return ("doc" if line_doc else "skip"), i
    if raw.startswith("/*"):
        return "stop_at", i
    if code.endswith("]"):
        valid, start = rust_header_attribute(masked, i)
        return ("doc" if valid else "skip"), start
    return "stop_after", i


def rust_line_doc(raw: str) -> bool | None:
    """Classify a Rust line comment as outer documentation or another comment."""
    if raw.startswith("//"):
        return raw.startswith("///") and not raw.startswith("////")
    return None


def rust_header_attribute(masked: list[str], end: int) -> tuple[bool, int]:
    """Classify a completed outer Rust attribute in a header walk."""
    start = rust_attr_start(masked, end)
    if start < 0:
        return False, end
    attr = "".join(masked[start : end + 1]).strip()
    return re.match(r"#\s*\[\s*doc\s*=", attr) is not None, start


def rust_header_block(
    code: str, index: int, endings: dict[int, tuple[int, str]]
) -> tuple[bool, int] | None:
    """Classify a completed block comment for the Rust header walk."""
    if code or index not in endings:
        return None
    start, kind = endings[index]
    return kind == "outer", start


def rust_function_end(masked: list[str], idx: int) -> int:
    """Find Rust body or declaration end while balancing signature and body delimiters."""
    state = [0, 0, 0, False, 0, 0]
    for row in range(idx, min(len(masked), idx + MAX_FILE_LINES)):
        for char in masked[row]:
            ended = rust_function_step(char, state)
            if ended:
                return row
    return min(len(masked) - 1, idx + MAX_FILE_LINES - 1)


def rust_function_step(char: str, state: list[int | bool]) -> bool:
    """Advance Rust signature or body delimiter state and report a completed item."""
    if state[3]:
        if char == "{":
            state[2] += 1
        elif char == "}":
            state[2] -= 1
            return state[2] == 0
        return False
    if rust_generic_step(char, state):
        return False
    return rust_signature_step(char, state)


def rust_generic_step(char: str, state: list[int | bool]) -> bool:
    """Consume angle arguments and const-expression braces in a Rust signature."""
    if state[5] and char in "<>":
        return True
    if char == "<":
        state[4] += 1
    elif state[4] and char == "{":
        state[5] += 1
    elif state[5] and char == "}":
        state[5] -= 1
    elif state[4] and not state[5] and char == ">":
        state[4] -= 1
    else:
        return False
    return True


def rust_signature_step(char: str, state: list[int | bool]) -> bool:
    """Consume Rust signature parentheses, brackets, body opening, or declaration end."""
    paren, bracket = state[:2]
    if char == "(":
        state[0] += 1
    elif char == ")":
        state[0] = max(0, paren - 1)
    elif char == "[":
        state[1] += 1
    elif char == "]":
        state[1] = max(0, bracket - 1)
    elif paren == bracket == state[4] == state[5] == 0 and char == ";":
        return True
    elif paren == bracket == state[4] == state[5] == 0 and char == "{":
        state[2], state[3] = 1, True
    return False


def rust_macro_opening(
    masked: list[str], idx: int, offset: int
) -> tuple[int, int, str] | None:
    """Find a macro_rules delimiter after its name and intervening whitespace."""
    for row in range(idx, min(len(masked), idx + MAX_FILE_LINES)):
        for pos in range(offset if row == idx else 0, len(masked[row])):
            char = masked[row][pos]
            if char in "{([":
                return row, pos, char
            if not char.isspace():
                return None
    return None


def rust_macro_spans(masked: list[str]) -> list[tuple[int, int]]:
    """Find macro_rules definitions and skip their balanced delimiter bodies."""
    spans = []
    for idx, text in enumerate(masked):
        macro = re.search(r"\bmacro_rules!\s*[A-Za-z_]\w*", text)
        if macro is None:
            continue
        opening = rust_macro_opening(masked, idx, macro.end())
        if opening is None:
            continue
        first_row, opener, opening_char = opening
        close = {"{": "}", "(": ")", "[": "]"}[opening_char]
        depth = 0
        for row in range(first_row, min(len(masked), idx + MAX_FILE_LINES)):
            for char in masked[row][opener:] if row == first_row else masked[row]:
                if char == opening_char:
                    depth += 1
                elif char == close:
                    depth -= 1
                    if depth == 0:
                        spans.append((idx, row))
                        break
            if spans and spans[-1][0] == idx:
                break
    return spans


def rust_findings(
    path: str,
    lines: list[str],
    touched: set[int],
    gaps: set[int],
    tails: dict[int, str],
) -> list[str]:
    """List touched Rust functions lacking docs, honoring source context and generated markers."""
    states, masked, endings = rust_scan(lines)
    if any(
        states[row] == "code"
        and text.strip().startswith(("// @generated", "//! @generated"))
        for row, text in enumerate(lines[:RUST_GENERATED_LINES])
    ):
        return []
    macros = rust_macro_spans(masked)
    found = []
    for idx, text in enumerate(masked):
        m = (
            RUST_FN.match(text)
            if states[idx] == "code" and not any(a <= idx <= b for a, b in macros)
            else None
        )
        if not m:
            continue
        first, last = idx + 1, rust_function_end(masked, idx) + 1
        has_header, header = rust_header(lines, masked, endings, idx)
        inline = lines[idx][: m.start("name")]
        has_header = has_header or re.search(r"#\s*\[\s*doc\s*=", inline) is not None
        if (
            function_touched(first, last, header, touched, gaps, tails, "rust", lines)
            and not has_header
        ):
            found.append(
                f"{path}:{first}: Rust function {m.group('name')} has no doc comment"
            )
    return found


def file_findings(
    root: Path, path: str, touched: set[int], gaps: set[int], tails: dict[int, str]
) -> list[str]:
    """Read one changed file from the working tree and check the functions the change touched."""
    full = root / path
    if not full.is_file() or not path.endswith(CHECKED_SUFFIXES):
        return []
    try:
        source = full.read_text(encoding="utf-8")
    except (OSError, UnicodeDecodeError) as exc:
        raise CheckError(f"{path}: {exc}") from exc
    lines = source.splitlines()
    if path.endswith(".py"):
        return python_findings(path, source, touched, gaps)
    if len(lines) > MAX_FILE_LINES:
        raise CheckError(f"{path}: exceeds {MAX_FILE_LINES} lines; scan incomplete")
    if path.endswith(".go"):
        return go_findings(path, lines, touched, gaps, tails)
    if path.endswith(".rs"):
        return rust_findings(path, lines, touched, gaps, tails)
    return shell_findings(path, lines, touched, gaps, tails)


def run(root: Path, base: str) -> list[str]:
    """Return every finding for the change between the merge base with base and the work tree."""
    if base.startswith("-"):
        raise CheckError(f"base ref {base} starts with '-'")
    merge_base = git(root, "merge-base", base, "HEAD").strip()
    diff = git(
        root, "diff", "-U0", "--no-color", "--no-ext-diff", merge_base, "--", *PATHSPECS
    )
    touched_by_file, gaps_by_file, tails_by_file = changed_lines(diff)
    untracked = git(
        root, "ls-files", "-z", "--others", "--exclude-standard", "--", *PATHSPECS
    )
    for path in untracked.split("\0"):
        if not path:
            continue
        full = root / path
        if not full.is_file():
            continue
        try:
            line_count = len(
                full.read_text(encoding="utf-8").splitlines()[:MAX_FILE_LINES]
            )
        except (OSError, UnicodeDecodeError) as exc:
            raise CheckError(f"{path}: {exc}") from exc
        touched_by_file.setdefault(path, set()).update(range(1, line_count + 1))
        gaps_by_file.setdefault(path, set())
    findings = []
    for path in sorted(touched_by_file.keys() | gaps_by_file.keys()):
        findings.extend(
            file_findings(
                root,
                path,
                touched_by_file.get(path, set()),
                gaps_by_file.get(path, set()),
                tails_by_file.get(path, {}),
            )
        )
    return findings


def main() -> int:
    """Parse arguments, run the check and print findings."""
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
        f"func_headers_check: ok (touched shell, Python, Go and Rust functions since {args.base} carry a header)"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
