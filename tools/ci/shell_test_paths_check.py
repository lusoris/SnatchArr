#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Refuse `command -v` output used in tracked shell test scripts.

Scope: tracked *_test.sh files, skipping tools/**/testdata/**.
Exit 0 = clean, 1 = findings, 2 = the check could not run.
The parser does not read the `<>` operator, so a script using it cannot be checked (exit 2).
Check function bodies where defined; caller redirects do not clear inner findings.
Unsupported wrapper options stop stripping without findings.
Not read, so no finding: `coproc`, a command word or shell name held in a variable, a wrapper that is
not in WRAPPER_NAMES (`xargs`, `nice`, `sudo`, `python3 -I run_bounded.py`), a script given to a shell
on stdin or by heredoc, `trap` strings, and options between `-c` and its script (`sh -c -e SCRIPT`).
A `time` option other than `-p` or `--` fails closed (exit 2).
`env -S` supports safe literal strings; unsupported or dynamic strings fail closed (exit 2).
"""

from __future__ import annotations

import argparse
import shlex
import sys
from dataclasses import dataclass, field
from pathlib import Path
from types import ModuleType

try:
    import tree_sitter_bash
    from tree_sitter import Language, Node, Parser
except ImportError as _import_exc:
    TREE_SITTER_IMPORT_ERROR = str(_import_exc)
else:
    TREE_SITTER_IMPORT_ERROR = None

FINDING = (
    "command -v output used: the path can be relative (bash prints a relative PATH entry as given,"
    " zsh a bare name for an empty entry) and breaks after cd; call abs_command from tools/ci/test_lib.sh"
)
UNVERIFIABLE_SUFFIX = " (cannot verify inside a non-literal eval or sh -c argument)"
MAX_NESTED_DEPTH = 4
MAX_WRAPPER_DEPTH = 8
MAX_AST_NODES = 500_000
MAX_SCAN_STEPS = 2_000_000
WRAPPER_NAMES = (
    "builtin",
    "command",
    "exec",
    "time",
    "nohup",
    "env",
    "timeout",
    "run_bounded",
)
SHELL_NAMES = ("sh", "bash", "dash", "zsh", "ksh", "mksh", "ash", "yash", "posh")
SHELL_SET = frozenset(SHELL_NAMES)
COMMAND_FLAGS = frozenset({"p", "v", "V"})
COMMAND_NON_WRAPPER_FLAGS = frozenset({"v", "V"})
ENV_LONG_FLAGS = frozenset({"--ignore-environment", "--null"})
TIMEOUT_LONG_FLAGS = frozenset({"--foreground", "--preserve-status", "--verbose"})
TIMEOUT_LONG_VALUES = ("--kill-after", "--signal")
ENV_SPLIT_CLUSTER_FLAGS = frozenset("0iv")
BOUNDARY_TYPES = frozenset(
    {"command_substitution", "process_substitution", "function_definition"}
)
SH_LONG_ARG_OPTIONS = frozenset({"--rcfile", "--init-file"})
DOUBLE_QUOTE_ESCAPABLE = frozenset(b'"\\$`')
OCTAL_DIGITS = frozenset(b"01234567")
HEX_DIGITS = frozenset(b"0123456789abcdefABCDEF")
ANSI_SIMPLE_ESCAPES: dict[int, bytes] = {
    ord("a"): b"\x07",
    ord("b"): b"\x08",
    ord("e"): b"\x1b",
    ord("E"): b"\x1b",
    ord("f"): b"\x0c",
    ord("n"): b"\n",
    ord("r"): b"\r",
    ord("t"): b"\t",
    ord("v"): b"\x0b",
    ord("\\"): b"\\",
    ord("'"): b"'",
    ord('"'): b'"',
    ord("?"): b"?",
}


@dataclass
class ScanStats:
    """Counters recorded while scanning scripts for measurement and tests."""

    wrappers_stripped: dict[str, int] = field(
        default_factory=lambda: dict.fromkeys(WRAPPER_NAMES, 0)
    )
    wrapper_stops: int = 0
    shell_c_reparses: dict[str, int] = field(
        default_factory=lambda: dict.fromkeys(SHELL_NAMES, 0)
    )
    shell_c_non_literal: dict[str, int] = field(
        default_factory=lambda: dict.fromkeys(SHELL_NAMES, 0)
    )
    eval_literal: int = 0
    eval_non_literal: int = 0
    command_v_sites: list[tuple[str, int, str]] = field(default_factory=list)


@dataclass(frozen=True)
class TreeContext:
    """Parse context for a top-level file or a nested eval/sh -c snippet."""

    root: Node
    depth: int
    outer_line: int | None
    fds: dict[int, str]
    stats: ScanStats


def shell_reader() -> ModuleType:
    """Return download_retry_check from this file's directory, which python3 -I leaves off sys.path."""
    here = str(Path(__file__).resolve().parent)
    if here not in sys.path:
        sys.path.insert(0, here)
    import download_retry_check

    return download_retry_check


def unescape_word(raw: bytes) -> str:
    """Decode backslash escapes in an unquoted shell word."""
    out = bytearray()
    idx = 0
    limit = len(raw)
    while idx < limit:
        byte = raw[idx]
        if byte == ord("\\") and idx + 1 < limit:
            nxt = raw[idx + 1]
            idx += 2
            if nxt != ord("\n"):
                out.append(nxt)
            continue
        out.append(byte)
        idx += 1
    return out.decode("utf-8", errors="surrogateescape")


def unescape_double_quoted(raw: bytes) -> str:
    """Decode double-quote backslash escapes inside a literal string_content span."""
    out = bytearray()
    idx = 0
    limit = len(raw)
    while idx < limit:
        byte = raw[idx]
        if byte == ord("\\") and idx + 1 < limit:
            nxt = raw[idx + 1]
            if nxt == ord("\n"):
                idx += 2
                continue
            if nxt in DOUBLE_QUOTE_ESCAPABLE:
                out.append(nxt)
                idx += 2
                continue
        out.append(byte)
        idx += 1
    return out.decode("utf-8", errors="surrogateescape")


def take_digits(body: bytes, start: int, max_len: int, allowed: frozenset[int]) -> int:
    """Return the end index of up to max_len allowed digit bytes from start."""
    end = start
    limit = min(len(body), start + max_len)
    while end < limit and body[end] in allowed:
        end += 1
    return end


def decode_unicode_escape(digits: bytes) -> bytes:
    """Encode a hexadecimal Unicode scalar value to UTF-8 bytes."""
    codepoint = int(digits, 16)
    if codepoint > 0x10FFFF:
        return b""
    if 0xD800 <= codepoint <= 0xDFFF:
        return chr(codepoint).encode("utf-8", errors="surrogatepass")
    return chr(codepoint).encode("utf-8")


def consume_ansi_escape(body: bytes, idx: int) -> tuple[bytes, int]:
    """Decode one ANSI-C escape sequence starting at the byte after a backslash."""
    esc = body[idx]
    if esc in ANSI_SIMPLE_ESCAPES:
        return ANSI_SIMPLE_ESCAPES[esc], idx + 1
    if esc in OCTAL_DIGITS:
        end = take_digits(body, idx, 3, OCTAL_DIGITS)
        return bytes([int(body[idx:end], 8) & 0xFF]), end
    if esc == ord("x"):
        end = take_digits(body, idx + 1, 2, HEX_DIGITS)
        if end > idx + 1:
            return bytes([int(body[idx + 1 : end], 16)]), end
    if esc in (ord("u"), ord("U")):
        width = 4 if esc == ord("u") else 8
        end = take_digits(body, idx + 1, width, HEX_DIGITS)
        if end > idx + 1:
            return decode_unicode_escape(body[idx + 1 : end]), end
    if esc == ord("c") and idx + 1 < len(body):
        ctrl = body[idx + 1]
        if ctrl == ord("\\") and idx + 2 < len(body) and body[idx + 2] == ord("\\"):
            return bytes([ctrl & 0x1F]), idx + 3
        return bytes([ctrl & 0x1F]), idx + 2
    return bytes([ord("\\"), esc]), idx + 1


def decode_ansi_c(raw: bytes) -> str:
    """Decode a bash $'...' ANSI-C quoted literal."""
    body = raw[2:-1]
    out = bytearray()
    idx = 0
    limit = len(body)
    while idx < limit:
        if body[idx] == ord("\\") and idx + 1 < limit:
            chunk, idx = consume_ansi_escape(body, idx + 1)
            out.extend(chunk)
            continue
        out.append(body[idx])
        idx += 1
    return out.decode("utf-8", errors="surrogateescape")


def decode_atom(node: Node) -> str | None:
    """Return the decoded string of a single literal AST node, or None if dynamic."""
    ntype = node.type
    raw = node.text or b""
    if ntype == "word":
        return unescape_word(raw)
    if ntype == "number":
        return raw.decode("utf-8", errors="surrogateescape")
    if ntype == "raw_string":
        return raw[1:-1].decode("utf-8", errors="surrogateescape")
    if ntype == "ansi_c_string":
        return decode_ansi_c(raw)
    if ntype == "string":
        parts: list[str] = []
        for child in node.children:
            if child.type == '"':
                continue
            if child.type != "string_content":
                return None
            parts.append(unescape_double_quoted(child.text or b""))
        return "".join(parts)
    return None


def literal_text(node: Node) -> str | None:
    """Decode a literal shell argument or command name node, returning None if non-literal."""
    if node.type != "concatenation":
        return decode_atom(node)
    parts: list[str] = []
    for child in node.children:
        piece = decode_atom(child)
        if piece is None:
            return None
        parts.append(piece)
    return "".join(parts)


def first_syntax_error(root: Node) -> int | None:
    """Find the 1-based line number of the earliest ERROR or MISSING node iteratively."""
    stack: list[Node] = [root]
    visited = 0
    while stack:
        visited += 1
        if visited > MAX_AST_NODES:
            raise RuntimeError(f"AST exceeded {MAX_AST_NODES} nodes")
        node = stack.pop()
        if node.type == "ERROR" or node.is_missing:
            return node.start_point[0] + 1
        stack.extend(reversed(node.children))
    return None


def command_parts(cmd: Node) -> tuple[str | None, list[Node], bool]:
    """Extract the unquoted command name, argument nodes and whether a name node exists."""
    name_wrap = cmd.child_by_field_name("name")
    if name_wrap is None or not name_wrap.children:
        return None, [], False
    name = literal_text(name_wrap.children[0])
    args = list(cmd.children_by_field_name("argument"))
    parent = cmd.parent
    if (
        parent is not None
        and parent.type == "redirected_statement"
        and parent.child_by_field_name("body") == cmd
    ):
        for red in parent.children_by_field_name("redirect"):
            if red.type == "file_redirect":
                dests = red.children_by_field_name("destination")
                args.extend(dest for dest in dests[1:] if dest.type != "number")
    return name, args, True


def cmd_basename(name: str) -> str:
    """Return the basename of an unquoted command name."""
    return name.rsplit("/", 1)[-1]


def shell_basename(name: str) -> str:
    """Return the shell name used for `-c` re-parse matching."""
    return cmd_basename(name)


def string_literal_prefix(node: Node) -> str:
    """Return the decoded literal prefix of a double-quoted string node before any expansion."""
    parts: list[str] = []
    for child in node.children:
        if child.type == '"':
            continue
        if child.type != "string_content":
            break
        parts.append(unescape_double_quoted(child.text or b""))
    return "".join(parts)


def leading_literal_prefix(node: Node) -> str:
    """Return the decoded literal prefix of an argument node before any dynamic expansion."""
    lit = literal_text(node)
    if lit is not None:
        return lit
    if node.type == "string":
        return string_literal_prefix(node)
    if node.type == "concatenation":
        parts: list[str] = []
        for child in node.children:
            piece = decode_atom(child)
            if piece is not None:
                parts.append(piece)
                continue
            if child.type == "string":
                parts.append(string_literal_prefix(child))
            break
        return "".join(parts)
    return ""


def is_dynamic_option(node: Node) -> bool:
    """Report whether a non-literal argument node begins with a leading dash."""
    return leading_literal_prefix(node).startswith("-") or (
        node.text or b""
    ).startswith(b"-")


def is_env_assignment(node: Node) -> bool:
    """Report whether an argument node begins with a literal `NAME=` assignment prefix."""
    prefix = leading_literal_prefix(node)
    eq = prefix.find("=")
    if eq <= 0:
        return False
    var_name = prefix[:eq]
    return var_name.isascii() and var_name.isidentifier()


def step_no_option_wrapper(arg_nodes: list[Node]) -> tuple[str, int]:
    """Parse a wrapper taking no options except `--` (`builtin`, `nohup`)."""
    if not arg_nodes:
        return "strip", 0
    val = literal_text(arg_nodes[0])
    if val is None:
        return ("stop", 0) if is_dynamic_option(arg_nodes[0]) else ("strip", 0)
    if val == "--":
        return "strip", 1
    if val != "-" and val.startswith("-"):
        return "stop", 0
    return "strip", 0


def step_command_wrapper(arg_nodes: list[Node]) -> tuple[str, int]:
    """Parse `command`, stripping when no option or only `-p` is given."""
    idx = 0
    limit = len(arg_nodes)
    saw_non_wrapper = False
    while idx < limit:
        val = literal_text(arg_nodes[idx])
        if val is None:
            if is_dynamic_option(arg_nodes[idx]):
                return "stop", 0
            break
        if val == "--":
            idx += 1
            break
        if val == "-" or not val.startswith("-"):
            break
        if val.startswith("--") or any(ch not in COMMAND_FLAGS for ch in val[1:]):
            return "stop", 0
        if any(ch in COMMAND_NON_WRAPPER_FLAGS for ch in val[1:]):
            saw_non_wrapper = True
        idx += 1
    return ("not_wrapper", 0) if saw_non_wrapper else ("strip", idx)


def step_time_wrapper(arg_nodes: list[Node]) -> tuple[str, int]:
    """Parse `time` with optional `-p`; any other option word asks the caller to refuse."""
    idx = 0
    limit = len(arg_nodes)
    while idx < limit:
        val = literal_text(arg_nodes[idx])
        if val is None:
            if is_dynamic_option(arg_nodes[idx]):
                return "refuse", 0
            break
        if val == "--":
            idx += 1
            break
        if val == "-" or not val.startswith("-"):
            break
        if val.startswith("--") or any(ch != "p" for ch in val[1:]):
            return "refuse", 0
        idx += 1
    return "strip", idx


def step_exec_cluster(flags: str, idx: int, limit: int) -> tuple[str, int]:
    """Scan one short option cluster of `exec` (`-c`, `-l`, `-a NAME`)."""
    pos = 0
    while pos < len(flags):
        ch = flags[pos]
        if ch in ("c", "l"):
            pos += 1
            continue
        if ch == "a":
            if pos + 1 < len(flags):
                return "next", idx + 1
            return ("next", idx + 2) if idx + 1 < limit else ("stop", 0)
        return "stop", 0
    return "next", idx + 1


def step_exec_wrapper(arg_nodes: list[Node]) -> tuple[str, int]:
    """Parse `exec` with options `-c`, `-l`, `-a NAME`."""
    idx = 0
    limit = len(arg_nodes)
    while idx < limit:
        val = literal_text(arg_nodes[idx])
        if val is None:
            if is_dynamic_option(arg_nodes[idx]):
                return "stop", 0
            break
        if val == "--":
            idx += 1
            break
        if val == "-" or not val.startswith("-"):
            break
        if val.startswith("--"):
            return "stop", 0
        action, idx = step_exec_cluster(val[1:], idx, limit)
        if action == "stop":
            return "stop", 0
    return "strip", idx


def step_env_cluster(flags: str, idx: int, limit: int) -> tuple[str, int]:
    """Scan one short option cluster of `env` (`-i`, `-0`, `-u NAME`)."""
    pos = 0
    while pos < len(flags):
        ch = flags[pos]
        if ch in ("i", "0"):
            pos += 1
            continue
        if ch == "u":
            if pos + 1 < len(flags):
                return "next", idx + 1
            return ("next", idx + 2) if idx + 1 < limit else ("stop", 0)
        return "stop", 0
    return "next", idx + 1


def step_env_option(arg_nodes: list[Node], idx: int) -> tuple[str, int]:
    """Inspect one argument in the option phase of `env`."""
    node = arg_nodes[idx]
    val = literal_text(node)
    if val is None:
        if leading_literal_prefix(node).startswith("--unset="):
            return "next", idx + 1
        return ("stop", 0) if is_dynamic_option(node) else ("end_opts", idx)
    if val in ("--", "-") or not val.startswith("-"):
        return "end_opts", (idx + 1 if val in ("--", "-") else idx)
    if val in ("-C", "--chdir"):
        return ("next", idx + 2) if idx + 1 < len(arg_nodes) else ("stop", 0)
    if val.startswith("--chdir=") and len(val) > len("--chdir="):
        return "next", idx + 1
    if val in ENV_LONG_FLAGS or (
        val.startswith("--unset=") and len(val) > len("--unset=")
    ):
        return "next", idx + 1
    return (
        ("stop", 0)
        if val.startswith("--")
        else step_env_cluster(val[1:], idx, len(arg_nodes))
    )


def step_env_wrapper(arg_nodes: list[Node]) -> tuple[str, int]:
    """Parse `env` options and `NAME=value` words."""
    idx = 0
    limit = len(arg_nodes)
    while idx < limit:
        if is_env_split_option(arg_nodes[idx]):
            return "not_wrapper", 0
        action, nxt = step_env_option(arg_nodes, idx)
        if action == "stop":
            return "stop", 0
        idx = nxt
        if action == "end_opts":
            break
    while idx < limit and is_env_assignment(arg_nodes[idx]):
        idx += 1
    return "strip", idx


def is_env_split_option(node: Node) -> bool:
    """Recognize literal and dynamic split options, alone or ending a short cluster, before stripping env."""
    value = literal_text(node)
    prefix = leading_literal_prefix(node) if value is None else value
    if prefix.startswith("--"):
        return prefix.startswith("--split-string=") or prefix == "--split-string"
    return env_split_index(prefix) is not None


def env_split_index(word: str) -> int | None:
    """Return the position of `S` in a short env cluster whose earlier letters are `0`, `i` or `v`."""
    if not word.startswith("-") or word.startswith("--"):
        return None
    pos = word.find("S")
    if pos < 1 or any(ch not in ENV_SPLIT_CLUSTER_FLAGS for ch in word[1:pos]):
        return None
    return pos


def env_split_parts(
    value: str, idx: int, arg_nodes: list[Node]
) -> tuple[str | None, list[Node]] | None:
    """Return the split-string operand and remaining arguments for one env option or cluster."""
    pos = env_split_index(value)
    if value == "--split-string" or (pos is not None and pos == len(value) - 1):
        if idx + 1 >= len(arg_nodes):
            return None, []
        return literal_text(arg_nodes[idx + 1]), arg_nodes[idx + 2 :]
    if pos is not None:
        return value[pos + 1 :], arg_nodes[idx + 1 :]
    if value.startswith("--split-string="):
        return value.removeprefix("--split-string="), arg_nodes[idx + 1 :]
    return None


def split_env_words(text: str | None, rel_path: str, line: int) -> list[str]:
    """Split the supported env operand grammar, refusing expansion and escapes."""
    error = f"{rel_path}:{line}: env -S string was not inspected"
    if text is None or any(char in text for char in "\\$#\n\r\v\f"):
        raise RuntimeError(error)
    try:
        words = shlex.split(text, posix=True)
    except ValueError as exc:
        raise RuntimeError(error) from exc
    if not words:
        raise RuntimeError(error)
    return words


def env_split_source(
    name: str | None, arg_nodes: list[Node], rel_path: str, line: int
) -> bytes | None:
    """Rebuild `env`, the split words and the remaining arguments in their original quoting.

    GNU env restarts option parsing on the split words, so the rebuilt command keeps the `env` word.
    """
    if name is None or cmd_basename(name) != "env":
        return None
    idx = 0
    while idx < len(arg_nodes):
        node = arg_nodes[idx]
        if is_env_split_option(node):
            value = literal_text(node)
            parts = (
                env_split_parts(value, idx, arg_nodes) if value is not None else None
            )
            split_text, rest = parts if parts is not None else (None, [])
            words = split_env_words(split_text, rel_path, line)
            prefix = shlex.join(words).encode("utf-8", errors="surrogateescape")
            return b" ".join([b"env", prefix, *(arg.text or b"" for arg in rest)])
        action, idx = step_env_option(arg_nodes, idx)
        if action != "next":
            break
    return None


def step_timeout_cluster(flags: str, idx: int) -> tuple[str, int]:
    """Scan one short option cluster of `timeout` (`-f`, `-p`, `-v`, `-k DURATION`, `-s SIGNAL`)."""
    for pos, ch in enumerate(flags):
        if ch in ("k", "s"):
            return "next", idx + (1 if pos + 1 < len(flags) else 2)
        if ch not in ("f", "p", "v"):
            return "stop", 0
    return "next", idx + 1


def step_timeout_option(val: str, idx: int) -> tuple[str, int]:
    """Inspect one literal option word of `timeout`."""
    if not val.startswith("--"):
        return step_timeout_cluster(val[1:], idx)
    if val in TIMEOUT_LONG_VALUES:
        return "next", idx + 2
    if val in TIMEOUT_LONG_FLAGS or val.partition("=")[0] in TIMEOUT_LONG_VALUES:
        return "next", idx + 1
    return "stop", 0


def step_timeout_wrapper(arg_nodes: list[Node]) -> tuple[str, int]:
    """Parse `timeout` options and its duration word."""
    idx = 0
    limit = len(arg_nodes)
    while idx < limit:
        val = literal_text(arg_nodes[idx])
        if val is None:
            prefix = leading_literal_prefix(arg_nodes[idx])
            if prefix.partition("=")[0] in TIMEOUT_LONG_VALUES and "=" in prefix:
                idx += 1
                continue
            if is_dynamic_option(arg_nodes[idx]):
                return "stop", 0
            break
        if val == "--":
            idx += 1
            break
        if val == "-" or not val.startswith("-"):
            break
        action, idx = step_timeout_option(val, idx)
        if action == "stop":
            return "stop", 0
    return "strip", idx + 1


def wrapper_step(base: str, arg_nodes: list[Node]) -> tuple[str, int] | None:
    """Dispatch one wrapper word by basename, returning None for non-wrappers."""
    if base == "timeout":
        return step_timeout_wrapper(arg_nodes)
    if base == "run_bounded":
        return "strip", 1  # run_bounded SECONDS CMD...: no options
    if base in ("builtin", "nohup"):
        return step_no_option_wrapper(arg_nodes)
    if base == "command":
        return step_command_wrapper(arg_nodes)
    if base == "exec":
        return step_exec_wrapper(arg_nodes)
    if base == "time":
        return step_time_wrapper(arg_nodes)
    if base == "env":
        return step_env_wrapper(arg_nodes)
    return None


def strip_wrappers(
    name: str | None, arg_nodes: list[Node], rel_path: str, line: int, stats: ScanStats
) -> tuple[str | None, list[Node]]:
    """Strip up to MAX_WRAPPER_DEPTH leading wrapper words from a simple command."""
    cur_name = name
    cur_args = arg_nodes
    depth = 0
    while cur_name is not None:
        base = cmd_basename(cur_name)
        step = wrapper_step(base, cur_args)
        if step is None:
            break
        action, idx = step
        if action == "not_wrapper":
            break
        if action == "refuse":
            raise RuntimeError(f"{rel_path}:{line}: {base} option was not inspected")
        if action == "stop":
            stats.wrapper_stops += 1
            return None, []
        if idx >= len(cur_args):
            return None, []
        depth += 1
        if depth > MAX_WRAPPER_DEPTH:
            raise RuntimeError(
                f"{rel_path}:{line}: wrapper depth exceeds {MAX_WRAPPER_DEPTH}"
            )
        stats.wrappers_stripped[base] += 1
        cur_name = literal_text(cur_args[idx])
        cur_args = cur_args[idx + 1 :]
    return cur_name, cur_args


def is_command_v(name: str | None, arg_nodes: list[Node]) -> bool:
    """Report whether the unwrapped command invokes `command` with `-v`."""
    if name is None or cmd_basename(name) != "command":
        return False
    for arg_node in arg_nodes:
        arg = literal_text(arg_node)
        if (
            arg is None
            or not arg.startswith("-")
            or arg in ("-", "--")
            or arg.startswith("--")
        ):
            break
        if any(ch not in COMMAND_FLAGS for ch in arg[1:]):
            return False
        if "v" in arg[1:]:
            return True
    return False


def redirect_operator(red: Node) -> str:
    """Return the operator token type of a file_redirect node."""
    for child in red.children:
        if not child.is_named:
            return child.type
    return ""


def apply_dup_or_amp_redirect(
    fds: dict[int, str],
    desc: int,
    has_desc: bool,
    dest_node: Node | None,
    dest_lit: str | None,
    dest_target: str,
) -> None:
    """Apply a `>&` file_redirect (close, fd duplication, or stdout+stderr file redirect)."""
    if dest_lit == "-":
        fds[desc] = "closed"
    elif (
        dest_node is not None
        and dest_node.type == "number"
        and (dest_node.text or b"").isdigit()
    ):
        fds[desc] = fds.get(int(dest_node.text or b"0"), "inherited")
    elif not has_desc:
        fds[1] = dest_target
        fds[2] = dest_target
    else:
        fds[desc] = "dynamic"


def apply_file_redirect(red: Node, fds: dict[int, str]) -> None:
    """Update the descriptor target map in source order for one file_redirect node."""
    desc_node = red.child_by_field_name("descriptor")
    has_desc = desc_node is not None
    if has_desc and not (desc_node.text or b"").isdigit():
        return
    desc = int(desc_node.text or b"1") if has_desc else 1
    op = redirect_operator(red)
    dest_node = red.child_by_field_name("destination")
    dest_lit = literal_text(dest_node) if dest_node is not None else None
    dest_target = f"path:{dest_lit}" if dest_lit is not None else "dynamic"
    if op in (">", ">>", ">|"):
        fds[desc] = dest_target
    elif op in ("&>", "&>>"):
        fds[1] = dest_target
        fds[2] = dest_target
    elif op == ">&-":
        fds[desc] = "closed"
    elif op == ">&":
        apply_dup_or_amp_redirect(fds, desc, has_desc, dest_node, dest_lit, dest_target)


def pipeline_stage_pipes(pipeline: Node, stage: Node) -> tuple[bool, bool]:
    """Report whether stage is non-last in pipeline and whether `|&` pipes stderr too."""
    named = pipeline.named_children
    if not named or stage == named[-1]:
        return False, False
    children = pipeline.children
    for idx, child in enumerate(children):
        if child == stage:
            both = idx + 1 < len(children) and children[idx + 1].type == "|&"
            return True, both
    return True, False


def ancestor_chain(cmd: Node, root: Node) -> tuple[list[tuple[Node, Node]], bool]:
    """Collect (ancestor, child) pairs from cmd up to root or a capture boundary."""
    chain: list[tuple[Node, Node]] = []
    cur = cmd
    steps = 0
    while (
        cur != root and cur.parent is not None and cur.parent.type not in BOUNDARY_TYPES
    ):
        steps += 1
        if steps > MAX_AST_NODES:
            raise RuntimeError(f"ancestor chain exceeded {MAX_AST_NODES} nodes")
        chain.append((cur.parent, cur))
        cur = cur.parent
    return chain, cur == root


def command_redirects(cmd: Node) -> list[Node]:
    """Return simple-command redirects (prefix and suffix) sorted in source order."""
    reds = list(cmd.children_by_field_name("redirect"))
    parent = cmd.parent
    if (
        parent is not None
        and parent.type == "redirected_statement"
        and parent.child_by_field_name("body") == cmd
    ):
        reds.extend(parent.children_by_field_name("redirect"))
    reds.sort(key=lambda node: node.start_byte)
    return reds


def resolve_fds(cmd: Node, ctx: TreeContext) -> dict[int, str]:
    """Compute final descriptor targets for cmd from outer context and redirects."""
    chain, reached_root = ancestor_chain(cmd, ctx.root)
    fds = dict(ctx.fds)
    if not reached_root:
        fds[1] = "inherited"
        fds[2] = "inherited"
        boundary = (chain[-1][0] if chain else cmd).parent
        if boundary is not None and boundary.type == "function_definition":
            # A function body runs with its caller's descriptors, which the definition cannot see.
            fds = dict.fromkeys(fds, "inherited")
            apply_node_redirects(boundary, fds)
    pipe_err = apply_ancestor_context(cmd, chain, fds)
    for red in command_redirects(cmd):
        if red.type == "file_redirect":
            apply_file_redirect(red, fds)
    if pipe_err:
        fds[2] = fds[1]
    return fds


def apply_node_redirects(node: Node, fds: dict[int, str]) -> None:
    """Apply the redirects owned by one compound statement in source order."""
    for red in node.children_by_field_name("redirect"):
        if red.type == "file_redirect":
            apply_file_redirect(red, fds)


def is_command_stage(stage: Node, cmd: Node) -> bool:
    """Identify a simple pipeline stage whose prefix and suffix redirects apply together."""
    return stage == cmd or (
        stage.type == "redirected_statement"
        and stage.child_by_field_name("body") == cmd
    )


def apply_ancestor_context(
    cmd: Node, chain: list[tuple[Node, Node]], fds: dict[int, str]
) -> bool:
    """Apply pipeline and compound redirects outside the command node."""
    pipe_err = False
    redirected_stage = None
    for ancestor, child in reversed(chain):
        if ancestor.type == "pipeline":
            pipe_out, stage_pipe_err = pipeline_stage_pipes(ancestor, child)
            if pipe_out:
                fds[1] = "pipe"
            if stage_pipe_err:
                if is_command_stage(child, cmd):
                    pipe_err = True
                else:
                    apply_node_redirects(child, fds)
                    fds[2] = fds[1]
                    redirected_stage = child
        elif (
            ancestor.type == "redirected_statement"
            and child != cmd
            and ancestor != redirected_stage
            and ancestor.child_by_field_name("body") == child
        ):
            apply_node_redirects(ancestor, fds)
    return pipe_err


def sh_cluster_args(flags: str) -> int:
    """Count the argument words a short shell option cluster takes: one per `o` or `O`."""
    return flags.count("o") + flags.count("O")


def sh_c_script_arg(arg_nodes: list[Node]) -> Node | None:
    """Return the script operand after `-c` for a supported shell, or None when absent."""
    idx = 0
    limit = len(arg_nodes)
    while idx < limit:
        val = literal_text(arg_nodes[idx])
        if val is None or val in ("-", "--"):
            return None
        if val.startswith("--"):
            idx += 2 if val in SH_LONG_ARG_OPTIONS else 1
            continue
        if val[:1] in ("-", "+") and len(val) >= 2:
            next_idx = idx + 1 + sh_cluster_args(val[1:])
            if val[0] == "-" and "c" in val[1:]:
                script_idx = next_idx
                if script_idx < limit and literal_text(arg_nodes[script_idx]) == "--":
                    script_idx += 1
                return arg_nodes[script_idx] if script_idx < limit else None
            idx = next_idx
            continue
        return None
    return None


def extract_eval_shell(
    arg_nodes: list[Node], stats: ScanStats
) -> tuple[str, bytes | None] | None:
    """Extract literal shell source or an unverifiable marker from `eval` arguments."""
    args = arg_nodes
    if args and literal_text(args[0]) == "--":
        args = args[1:]
    if not args:
        return None
    decoded = [literal_text(arg) for arg in args]
    if all(item is not None for item in decoded):
        stats.eval_literal += 1
        joined = " ".join(item for item in decoded if item is not None)
        return "literal", joined.encode("utf-8", errors="surrogateescape")
    stats.eval_non_literal += 1
    if any(b"command" in (arg.text or b"") for arg in args):
        return "unverifiable", None
    return None


def extract_nested_shell(
    name: str | None, arg_nodes: list[Node], stats: ScanStats
) -> tuple[str, bytes | None] | None:
    """Inspect an unwrapped command for `eval` or a shell `-c` nested snippet."""
    if name is None:
        return None
    if cmd_basename(name) == "eval":
        return extract_eval_shell(arg_nodes, stats)
    sbase = shell_basename(name)
    if sbase in SHELL_SET:
        script_node = sh_c_script_arg(arg_nodes)
        if script_node is None:
            return None
        lit = literal_text(script_node)
        if lit is not None:
            stats.shell_c_reparses[sbase] += 1
            return "literal", lit.encode("utf-8", errors="surrogateescape")
        stats.shell_c_non_literal[sbase] += 1
        if b"command" in (script_node.text or b""):
            return "unverifiable", None
    return None


def parse_checked(
    parser: Parser, rel_path: str, source: bytes, outer_line: int | None
) -> Node:
    """Parse shell bytes and fail closed if tree-sitter reports any ERROR or MISSING node."""
    root = parser.parse(source).root_node
    err_line = first_syntax_error(root)
    if err_line is not None:
        line = outer_line if outer_line is not None else err_line
        raise RuntimeError(f"{rel_path}:{line}: shell syntax error in AST")
    return root


def inspect_command(
    parser: Parser, rel_path: str, cmd: Node, ctx: TreeContext, findings: list[str]
) -> TreeContext | None:
    """Check one command node for `command -v` and nested `eval` or shell `-c` code."""
    raw_name, raw_args, has_name = command_parts(cmd)
    if not has_name:
        return None
    line = ctx.outer_line if ctx.outer_line is not None else cmd.start_point[0] + 1
    name, arg_nodes = strip_wrappers(raw_name, raw_args, rel_path, line, ctx.stats)
    env_source = env_split_source(name, arg_nodes, rel_path, line)
    if env_source is not None:
        if ctx.depth + 1 > MAX_NESTED_DEPTH:
            raise RuntimeError(
                f"{rel_path}:{line}: nested shell depth exceeds {MAX_NESTED_DEPTH}"
            )
        fds = resolve_fds(cmd, ctx)
        sub_root = parse_checked(parser, rel_path, env_source, line)
        return TreeContext(sub_root, ctx.depth + 1, line, fds, ctx.stats)
    if name is None:
        return None
    if is_command_v(name, arg_nodes):
        fds = resolve_fds(cmd, ctx)
        fd1 = fds.get(1, "inherited")
        ctx.stats.command_v_sites.append((rel_path, line, fd1))
        if fd1 not in ("path:/dev/null", "closed"):
            findings.append(f"{rel_path}:{line}: {FINDING}")
        return None
    nested = extract_nested_shell(name, arg_nodes, ctx.stats)
    if nested is None:
        return None
    kind, code = nested
    if kind == "unverifiable":
        findings.append(f"{rel_path}:{line}: {FINDING}{UNVERIFIABLE_SUFFIX}")
        return None
    if ctx.depth + 1 > MAX_NESTED_DEPTH:
        raise RuntimeError(
            f"{rel_path}:{line}: nested shell depth exceeds {MAX_NESTED_DEPTH}"
        )
    fds = resolve_fds(cmd, ctx)
    sub_root = parse_checked(parser, rel_path, code or b"", line)
    return TreeContext(sub_root, ctx.depth + 1, line, fds, ctx.stats)


def scan_script(
    parser: Parser, rel_path: str, source: bytes, stats: ScanStats | None = None
) -> list[str]:
    """Parse and iteratively scan one shell test script for unsafe `command -v` uses."""
    root = parse_checked(parser, rel_path, source, None)
    active_stats = stats if stats is not None else ScanStats()
    findings: list[str] = []
    stack: list[tuple[TreeContext, Node]] = [
        (
            TreeContext(root, 0, None, {1: "inherited", 2: "inherited"}, active_stats),
            root,
        )
    ]
    steps = 0
    while stack:
        steps += 1
        if steps > MAX_SCAN_STEPS:
            raise RuntimeError(f"{rel_path}: AST scan exceeded {MAX_SCAN_STEPS} steps")
        ctx, node = stack.pop()
        stack.extend((ctx, child) for child in reversed(node.children))
        if node.type == "command":
            sub_ctx = inspect_command(parser, rel_path, node, ctx, findings)
            if sub_ctx is not None:
                stack.append((sub_ctx, sub_ctx.root))
    return findings


def scan_repository(
    root: Path, stats: ScanStats | None = None
) -> tuple[int, list[str]]:
    """Scan tracked test scripts, skipping fixture directories, and collect findings.

    The tracked file list comes from download_retry_check.git_tracked_files (all tracked *.sh, fail closed).
    """
    shell = shell_reader()
    parser = Parser(Language(tree_sitter_bash.language()))
    active_stats = stats if stats is not None else ScanStats()
    scripts = 0
    findings: list[str] = []
    for rel_path in shell.git_tracked_files(root):
        if not rel_path.endswith("_test.sh"):
            continue
        path = Path(rel_path)
        if path.parts[0] == "tools" and "testdata" in path.parts[1:-1]:
            continue
        scripts += 1
        source = (root / path).read_bytes()
        findings.extend(scan_script(parser, rel_path, source, active_stats))
    return scripts, findings


def main() -> int:
    """Run the shell test path check and report findings or an operational error."""
    if TREE_SITTER_IMPORT_ERROR is not None:
        print(
            "shell_test_paths_check: cannot run: tree-sitter import failed: "
            f"{TREE_SITTER_IMPORT_ERROR}; build the venv with "
            "tools/ci/shell_parser_venv.sh",
            file=sys.stderr,
        )
        return 2
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--root", type=Path, default=Path("."), help="Repository root directory"
    )
    args = parser.parse_args()
    try:
        scripts, findings = scan_repository(args.root.resolve())
    except (RuntimeError, OSError, ValueError) as exc:
        print(f"shell_test_paths_check: cannot run: {exc}", file=sys.stderr)
        return 2
    if findings:
        for finding in findings:
            print(finding, file=sys.stderr)
        print(
            f"shell_test_paths_check: {len(findings)} command -v capture(s)",
            file=sys.stderr,
        )
        return 1
    print(f"shell_test_paths_check: ok ({scripts} test scripts)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
