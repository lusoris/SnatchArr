#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Refuse shell and Python functions touched by a change that carry no header comment.

The local form of CodeRabbit's docstring coverage check (#960): every function whose body a
change touches, measured against the merge base with the base ref, must carry a header. A shell
function needs a comment line directly above its definition (shellcheck directives do not
count); a Python function needs a docstring. The working tree is compared, so uncommitted edits
count. Exit 0 = no finding, 1 = findings, 2 = the check could not run.
"""

from __future__ import annotations

import argparse
import ast
import os
import re
import subprocess  # nosec B404  # runs only git with a fixed argument list, never a shell
import sys
from pathlib import Path

GIT_TIMEOUT_SECONDS = 30
MAX_FILE_LINES = 20000
SHELL_SUFFIXES = (".sh", ".bash")
SHELL_DEF = re.compile(
    r"^(\s*)(?:function\s+)?([A-Za-z_][A-Za-z0-9_:.-]*)\s*\(\)\s*(?:(\{.*\})(?:\s*$|\s+#.*)|\{?(?:\s*$|\s+#.*))|"
    r"^(\s*)function\s+([A-Za-z_][A-Za-z0-9_:.-]*)\s*(?:(\{.*\})(?:\s*$|\s+#.*)|\{?(?:\s*$|\s+#.*))"
)
HEREDOC_START = re.compile(r"(?<!<)<<(?!<)(-?)\s*(['\"]?)([A-Za-z_][A-Za-z0-9_]*)\2(?=$|[\s;|&)<>])")
ARITHMETIC = re.compile(
    r"\$\[(?:[^\[\]'\"`]|\[[^\[\]'\"`]*\])*\]|\(\(.*?\)\)|\blet\s+(['\"]).*?\1"
)
# A compound command that can be a function body. A keyword ends at a blank, a parenthesis or a redirection.
SHELL_BODY = re.compile(r"[{(]|(?:if|for|while|until|case|select|\[\[)(?=[\s(<>]|$)")
# The command that reads a heredoc as the program of another language: the interpreter is the command word, after shell
# keywords, assignments and known wrappers only, and takes the program from standard input. The command is matched to
# its end: after the interpreter and its flags only redirections may follow, or `-` and the arguments of the program. A
# redirection of standard input beside the heredoc leaves open which one is read, so no such command matches.
READER_TOKEN = re.compile(
    r"\"(?:[^\"\\`$]|\\.|`[^`]*`|\$(?!\())*(?:\"|$|(\$\())"
    r"|\$'(?:[^'\\]|\\.)*(?:'|$)|'[^']*(?:'|$)|\\."
    r"|([;(]|(?<!>)\||&&|(?<![<>&])&(?![>&]))"
)
REST_BREAK = re.compile(r"[;)]|(?<!>)\||&&|(?<![<>&])&(?![>&])")
SUBSTITUTION = re.compile(r"\$\([^()]*\)")
# A comment starts at a `#` that begins a word, outside quoted text and `${...}`.
# A repeat marked `*+` is possessive: it gives back nothing it has read, so a failed match is not retried inside it.
TRAILING_COMMENT = re.compile(
    r"(\"(?:[^\"\\`]|\\.|`[^`]*`)*+\"|\$'(?:[^'\\]|\\.)*'|'[^']*'|\\.|\$\{[^{}\"'`\\]*\})"
    r"|(?<=[\s;|&()])#.*"
)
NONZERO_FD = r"(?<=\s)(?:0*[1-9]\d*|\{[A-Za-z_][A-Za-z0-9_]*\})"
OTHER_INPUT = rf"{NONZERO_FD}(?:<<-?|<>|<&|<)"
REDIRECTION = (
    rf"\s*(?:&>>?|(?:{NONZERO_FD})?(?:>>|>\||>&|>)|{OTHER_INPUT})"
    r"\s*(?:\"[^\"\n\\`()]*\"|(?<!\$)'[^'\n()]*'|[\w./:$+{}~-])+"
)
PROGRAM_READER = re.compile(
    r"\s*(?:(?:[!{]|if|elif|while|until|then|do|else|time|exec|command|env|sudo|nohup)\s+"
    r"|[A-Za-z_][A-Za-z0-9_]*=(?:\"[^\"\n\\`]*\"|(?<!\$)'[^'\n]*'|[\w./:$+-]*)\s+"
    r"|(?:timeout|run_bounded)\s+[\d.]+[smhd]?\s+)*+"
    r"(?:(?:\"\$(?:python|\{python\})\"|\$(?:python|\{python\})|(?:[\w./-]*/)?python[\d.]*)"
    r"(?:\s+-[bBdEiIOPqsSuvx]+)*"
    r"|(?:\"\$(?:perl|ruby|\{(?:perl|ruby)\})\"|\$(?:perl|ruby|\{(?:perl|ruby)\})|(?:[\w./-]*/)?(?:perl|ruby))"
    r"|(?:\"\$(?:node|\{node\})\"|\$(?:node|\{node\})|(?:[\w./-]*/)?node)(?:\s+--input-type=module)*)"
    rf"(?:{REDIRECTION})*"
    rf"(?:\s+-(?:(?=\s)(?:{OTHER_INPUT}|(?!\s0+>)[^\"'`()<\\]|\"[^\"\n\\`()]*\"|(?<!\$)'[^'\n()]*')*+)?)?\s*"
)
# The end of a command before `<<` when the heredoc names standard input or another descriptor.
STDIN_DESCRIPTOR = re.compile(r"(?:^|(?<=[\s<>]))0+$")
OTHER_DESCRIPTOR = re.compile(
    r"(?:^|[\s<>])(?:0*[1-9]\d*|\{[A-Za-z_][A-Za-z0-9_]*(?:\[(?:[^\[\]'\"\\]|\\.|'[^']*'|\"[^\"\\]*\")*\])?\})$"
)
HUNK = re.compile(r"^@@ -\d+(?:,\d+)? \+(\d+)(?:,(\d+))? @@")
C_ESCAPE = re.compile(rb"\\([0-7]{1,3}|[abtnvfr\"\\])")
ESCAPE_MAP = {
    b"a": 7, b"b": 8, b"t": 9, b"n": 10, b"v": 11, b"f": 12, b"r": 13,
    b"\"": 34, b"\\": 92,
}


class CheckError(Exception):
    """Raised when git cannot answer or a file cannot be read."""


def git(root: Path, *args: str) -> str:
    """Run git in root with a deadline and return stdout, raising CheckError on failure."""
    try:
        res = subprocess.run(["git", *args], cwd=root, capture_output=True, text=True,  # nosec B603  # fixed git argv list, no shell; option-like refs are refused before the call
                             timeout=GIT_TIMEOUT_SECONDS, check=False)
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
        out.extend(raw[last:m.start()])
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


def shell_header_ok(lines: list[str], def_idx: int) -> bool:
    """Report whether a comment other than a shellcheck directive sits directly above def_idx."""
    i = def_idx - 1
    while i >= 0 and lines[i].strip().startswith("# shellcheck "):
        i -= 1
    return i >= 0 and lines[i].lstrip().startswith("#") and not lines[i].startswith("#!")


def heredoc_bodies(lines: list[str], idx: int) -> list[range]:
    """Return the line indexes of the text of each heredoc opened on line idx, empty for one that is not ended.

    Arithmetic shifts and starts in a comment line open no heredoc.
    Known limit: a start in quoted text or in a trailing comment is taken as real when a later line is only its word.
    """
    bodies: list[range] = []
    if lines[idx].lstrip().startswith("#"):
        return bodies
    end = idx
    line = ARITHMETIC.sub("", lines[idx])
    for start in HEREDOC_START.finditer(line):
        body = range(0)
        for j in range(end + 1, min(len(lines), idx + 1 + MAX_FILE_LINES)):
            if (lines[j].lstrip("\t") if start.group(1) else lines[j]) == start.group(3):
                body = range(end + 1, j)
                end = j
                break
        bodies.append(body)
    return bodies


def heredoc_end(lines: list[str], idx: int) -> int:
    """Return the index of the line that ends the last heredoc opened on line idx, or idx when none is ended."""
    return max([idx, *(body.stop for body in heredoc_bodies(lines, idx))])


def shell_function_end(lines: list[str], idx: int, indent: str) -> int:
    """Find the matching closing token for a multiline shell function, or its start if absent."""
    kind = shell_function_body_kind(lines, idx)
    closing = {"{": "}", "(": ")", "((": "))", "[[": "]]", "if": "fi",
               "for": "done", "while": "done", "until": "done", "select": "done", "case": "esac"}
    token = closing.get(kind, "}")
    body_line = shell_function_body_line(lines, idx)
    last = idx
    for j in range(idx + 1, min(len(lines), idx + 1 + MAX_FILE_LINES)):
        if j <= last:
            continue
        last = heredoc_end(lines, j)
        line = lines[j]
        at_indent = re.match(
            rf"^{re.escape(indent)}{re.escape(token)}(?=\s*(?:$|;|[<>#|&)]|(?:\d+|\{{\w+\}})\s*[<>]))", line
        )
        inline = j == body_line and shell_inline_close(line, indent, kind, token)
        if at_indent or inline:
            return j
    return idx


def shell_function_body_line(lines: list[str], idx: int) -> int:
    """Return the line that starts a function body, joining continued lines within the file bound."""
    if "{" in lines[idx].split("#", 1)[0]:
        return idx
    for j in range(idx + 1, min(len(lines), idx + 1 + MAX_FILE_LINES)):
        text = lines[j].split("#", 1)[0].lstrip()
        if text and not text.endswith("\\"):
            return j
    return idx


def shell_inline_close(line: str, indent: str, kind: str, token: str) -> bool:
    """Recognize a body opener and its matching closer on one line at the definition indent."""
    opener = re.escape(kind)
    if not re.match(rf"^{re.escape(indent)}{opener}(?=\s|$)", line):
        return False
    return bool(re.search(rf"(?<!\w){re.escape(token)}(?!\w)", line))


def shell_function_body_kind(lines: list[str], idx: int) -> str:
    """Return the leading compound body token after joining continued definition lines."""
    if "{" in lines[idx].split("#", 1)[0]:
        return "{"
    text = ""
    for line in lines[idx + 1:idx + 1 + MAX_FILE_LINES]:
        part = line.split("#", 1)[0]
        if not part.strip() and not text:
            continue
        text = (text + part).lstrip()
        if text.endswith("\\"):
            text = text[:-1]
        elif text:
            break
    match = re.match(r"(\(\(|\[\[|\{|\(|if|for|while|until|select|case)(?=[\s(<>]|$)", text)
    return match.group(1) if match else ""


def shell_function_has_body(lines: list[str], idx: int) -> bool:
    """Require an opening brace here or a compound body as the next text that is not a comment.

    A final backslash joins a line to the next one. Of an escaped backslash one is left, which starts no body.
    """
    return bool(shell_function_body_kind(lines, idx))


def joined_command(lines: list[str], idx: int) -> str:
    """Return line idx with the lines before it that continue into it by a final backslash."""
    parts = [lines[idx]]
    for line in reversed(lines[:idx]):
        if not line.endswith("\\"):
            break
        parts.insert(0, line.removesuffix("\\"))
    return " ".join(parts)


def reader_tail(prefix: str) -> str:
    """Return the command segment after the last unquoted command separator or opening parenthesis."""
    cut = 0
    for match in READER_TOKEN.finditer(prefix):
        if match.group(1) or match.group(2):
            cut = match.end()
    return prefix[cut:]


def heredoc_programs(command: str) -> list[bool]:
    """Report for each heredoc of the command line whether an interpreter that is no shell reads it as its program.

    Anything unclear is not: text that is stored, printed or sent elsewhere may be a shell script.
    Known limits: a Python file written by cat and a program behind an argument with a parenthesis count as shell
    text; a comment above the line settles a finding.
    """
    line = ARITHMETIC.sub(":", command)
    while SUBSTITUTION.search(line):
        line = SUBSTITUTION.sub(":", line)
    code = TRAILING_COMMENT.sub(lambda m: m.group(1) or "", line)
    programs = []
    for start in HEREDOC_START.finditer(line):
        if start.end() > len(code):
            programs.append(False)
            continue
        reader = STDIN_DESCRIPTOR.sub("", reader_tail(line[:start.start()]))
        uncommented = TRAILING_COMMENT.sub(lambda m: m.group(1) or "", line[start.end():])
        rest = REST_BREAK.split(uncommented)[0]
        programs.append(
            not OTHER_DESCRIPTOR.search(reader) and bool(PROGRAM_READER.fullmatch(f"{reader}\n{rest}"))
        )
    return programs


def other_program_lines(lines: list[str]) -> set[int]:
    """Return the indexes of heredoc lines that are the program of an interpreter other than a shell."""
    inside: set[int] = set()
    idx = 0
    while idx < len(lines):
        bodies = heredoc_bodies(lines, idx)
        programs = heredoc_programs(joined_command(lines, idx)) if bodies else []
        if len(programs) == len(bodies):
            inside.update(*(body for body, program in zip(bodies, programs, strict=True) if program))
        idx = heredoc_end(lines, idx) + 1
    return inside


def shell_function_is_explicit(match: re.Match[str], text: str) -> bool:
    """Report whether a candidate uses the function keyword or a same-line brace, even inside another program."""
    return match.group(4) is not None or "{" in text.split("#", 1)[0]


def shell_functions(lines: list[str]) -> list[tuple[str, int, int]]:
    """Return (name, first line, last line), 1-based, for each shell function definition."""
    funcs = []
    other_program = other_program_lines(lines)
    for idx, text in enumerate(lines):
        m = SHELL_DEF.match(text.removesuffix("\\"))
        if not m:
            continue
        # In the program of another language a bare `name()` is a call; `function` or a brace on the line is shell.
        one_line_body = bool(m.group(3) or m.group(6))
        if idx in other_program and not shell_function_is_explicit(m, text):
            continue
        if not shell_function_has_body(lines, idx):
            continue
        indent = m.group(1) if m.group(1) is not None else m.group(4)
        name = m.group(2) or m.group(5)
        end = idx if one_line_body else shell_function_end(lines, idx, indent)
        funcs.append((name, idx + 1, end + 1))
    return funcs


def shell_findings(path: str, lines: list[str], touched: set[int], gaps: set[int]) -> list[str]:
    """List touched shell functions in path that lack a header comment."""
    found = []
    for name, start, end in shell_functions(lines):
        is_touched = (
            bool(touched.intersection(range(start, end + 1)))
            or any(start <= s < end for s in gaps)
        )
        if is_touched and not shell_header_ok(lines, start - 1):
            found.append(f"{path}:{start}: shell function {name} has no header comment")
    return found


def python_findings(path: str, source: str, touched: set[int], gaps: set[int]) -> list[str]:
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
        is_touched = (
            bool(touched.intersection(range(first, last + 1)))
            or any(first <= s < last for s in gaps)
        )
        if is_touched and ast.get_docstring(node) is None:
            found.append(f"{path}:{node.lineno}: Python function {node.name} has no docstring")
    return found


def file_findings(root: Path, path: str, touched: set[int], gaps: set[int]) -> list[str]:
    """Read one changed file from the working tree and check the functions the change touched."""
    full = root / path
    if not full.is_file() or not path.endswith((*SHELL_SUFFIXES, ".py")):
        return []
    try:
        source = full.read_text(encoding="utf-8")
    except (OSError, UnicodeDecodeError) as exc:
        raise CheckError(f"{path}: {exc}") from exc
    lines = source.splitlines()[:MAX_FILE_LINES]
    if path.endswith(".py"):
        return python_findings(path, source, touched, gaps)
    return shell_findings(path, lines, touched, gaps)


def run(root: Path, base: str) -> list[str]:
    """Return every finding for the change between the merge base with base and the work tree."""
    if base.startswith("-"):
        raise CheckError(f"base ref {base} starts with '-'")
    merge_base = git(root, "merge-base", base, "HEAD").strip()
    diff = git(root, "diff", "-U0", "--no-color", "--no-ext-diff", merge_base, "--",
               "*.sh", "*.bash", "*.py")
    touched_by_file, gaps_by_file = changed_lines(diff)
    untracked = git(root, "ls-files", "-z", "--others", "--exclude-standard", "--",
                    "*.sh", "*.bash", "*.py")
    for path in untracked.split("\0"):
        if not path:
            continue
        full = root / path
        if not full.is_file():
            continue
        try:
            line_count = len(full.read_text(encoding="utf-8").splitlines()[:MAX_FILE_LINES])
        except (OSError, UnicodeDecodeError) as exc:
            raise CheckError(f"{path}: {exc}") from exc
        touched_by_file.setdefault(path, set()).update(range(1, line_count + 1))
        gaps_by_file.setdefault(path, set())
    findings = []
    for path in sorted(touched_by_file.keys() | gaps_by_file.keys()):
        findings.extend(file_findings(root, path, touched_by_file.get(path, set()),
                                      gaps_by_file.get(path, set())))
    return findings


def main() -> int:
    """Parse arguments, run the check and print findings."""
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--base", default=os.environ.get("FUNC_HEADERS_BASE", "origin/main"),
                        help="ref whose merge base with HEAD the change is measured from")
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
        print(f"func_headers_check: {len(findings)} touched function(s) without a header", file=sys.stderr)
        return 1
    print(f"func_headers_check: ok (touched shell and Python functions since {args.base} carry a header)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
