#!/bin/sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Shared test helpers for tools/ci test scripts. Sourced by test scripts,
# never executed directly:
#
#   . "$HERE/test_lib.sh"
#
# Provides check_case for exit code and needle assertions, run_bounded for a
# deadline on one command, abs_command for a command path that stays valid
# after cd, file_sha256 for a file digest with sha256sum or shasum (also used
# by tools/ci/shell_parser_venv.sh), new_repo for initializing throwaway test git repositories, track
# and run_repo_case for staged-fixture checker cases, assert_wired for holding
# CI and the Makefile to both readers of a checker, and ensure_pyyaml_python
# for the PyYAML-capable interpreter the workflow checks need.
#
# Callers run under set -eu already; the lib states it for its own lines.
set -eu

# check_case NAME WANT_RC GOT_RC NEEDLE OUT [MISSING]: checks that GOT_RC
# matches WANT_RC and OUT contains NEEDLE. On failure, prints the FAIL
# diagnostic to stderr and exits 1; MISSING words the missing-needle line
# (default "output did not contain"). On success, returns 0.
check_case() {
  missing="${6:-output did not contain}"
  if [ "$3" -ne "$2" ]; then
    printf 'FAIL %s: exit %s, want %s\n%s\n' "$1" "$3" "$2" "$5" >&2
    exit 1
  fi

  case "$5" in
    *"$4"*) ;;
    *)
      printf 'FAIL %s: %s "%s"\n%s\n' "$1" "$missing" "$4" "$5" >&2
      exit 1
      ;;
  esac
}

# run_bounded SECONDS CMD...: runs CMD through tools/ci/run_bounded.py, so
# callers need no GNU timeout (absent on stock macOS). Returns the exit
# status of CMD, 124 when SECONDS pass first (as GNU timeout does), 128+N
# when signal N ends CMD, 125 on a usage error, 126 when CMD cannot be run
# and 127 when it is not found. At the deadline the whole process group of
# CMD is killed, so no descendant keeps a captured stdout open; the script's
# docstring states the limits. Reads HERE (tools/ci), which every caller sets
# before sourcing this lib; set -u fails a caller that does not.
run_bounded() {
  python3 -I "$HERE/run_bounded.py" "$@"
}

# abs_command NAME: prints the absolute path of the file `command -v NAME`
# finds, so a caller that later runs cd still reaches it. Rejects any NAME
# containing `/` with 1 (resolves command names, never paths), returns 127 when
# NAME is not found, and rejects builtins, functions and aliases with 1 by
# re-probing `command -v` under `PATH=/dev/null` before path normalization.
# `hash -r` comes first: bash 3.2 (/bin/bash on macOS) keeps its table of used
# commands for that lookup, so a file that had run before was still found and
# rejected as a builtin.
# `command -v` prints a PATH entry as given: bash prints ./tool for an empty
# entry and b/tool for the entry b, zsh prints a bare tool for an empty entry;
# each resolves against PWD here, and returns 0 only for an executable file.
abs_command() {
  case "$1" in
    */*) return 1 ;;
  esac
  abs_command_found="$(command -v "$1")" || return 127
  if (hash -r; PATH=/dev/null command -v "$1") >/dev/null 2>&1; then return 1; fi
  case "$abs_command_found" in
    /*) ;;
    ./*) abs_command_found="$PWD/${abs_command_found#./}" ;;
    *) abs_command_found="$PWD/$abs_command_found" ;;
  esac
  if [ -f "$abs_command_found" ] && [ -x "$abs_command_found" ]; then
    printf '%s\n' "$abs_command_found"
    return 0
  fi
  return 1
}

# file_sha256 FILE [SECONDS]: prints the lowercase hex SHA-256 of FILE with
# sha256sum when abs_command finds it (Linux, Git Bash), else shasum -a 256
# (macOS). The tool reads FILE on stdin, so no file name (and no escaping of
# one) reaches its output, and runs under run_bounded with a deadline of
# SECONDS (default 30). Prints an error to stderr and returns 1 when neither
# tool exists, the deadline passes, the tool fails, or its first word is not 64
# lowercase hex digits, so no caller compares an empty digest.
file_sha256() {
  file_sha256_secs="${2:-30}"
  if file_sha256_tool="$(abs_command sha256sum)"; then
    file_sha256_name=sha256sum
  elif file_sha256_tool="$(abs_command shasum)"; then
    file_sha256_name=shasum
  else
    echo 'error: file_sha256 needs sha256sum or shasum' >&2
    return 1
  fi
  file_sha256_rc=0
  if [ "$file_sha256_name" = shasum ]; then
    file_sha256_out="$(run_bounded "$file_sha256_secs" "$file_sha256_tool" -a 256 < "$1")" || file_sha256_rc=$?
  else
    file_sha256_out="$(run_bounded "$file_sha256_secs" "$file_sha256_tool" < "$1")" || file_sha256_rc=$?
  fi
  if [ "$file_sha256_rc" -eq 124 ]; then
    echo "error: file_sha256: $file_sha256_name passed its $file_sha256_secs s deadline on $1" >&2
    return 1
  fi
  if [ "$file_sha256_rc" -ne 0 ]; then
    echo "error: file_sha256: $file_sha256_name failed on $1" >&2
    return 1
  fi
  file_sha256_out="${file_sha256_out%% *}"
  case "$file_sha256_out" in
    '' | *[!0-9a-f]*) file_sha256_out='' ;;
  esac
  if [ "${#file_sha256_out}" -ne 64 ]; then
    echo "error: file_sha256: unexpected digest for $1" >&2
    return 1
  fi
  printf '%s\n' "$file_sha256_out"
}

# ensure_pyyaml_python: export PYTHON_BIN as a PyYAML-capable python. An
# explicit PYTHON_BIN is kept as given; with none, host python3 serves when it
# imports yaml, else the venv under .cache/pyyaml-venv of the repository above
# HERE, built by tools/ci/pyyaml_venv.sh when absent or broken. Exits 1 when
# that build fails.
ensure_pyyaml_python() {
  if [ -n "${PYTHON_BIN:-}" ]; then
    export PYTHON_BIN
    return 0
  fi
  if python3 -I -c 'import yaml' > /dev/null 2>&1; then
    PYTHON_BIN=python3
    export PYTHON_BIN
    return 0
  fi
  pyyaml_venv="$(cd "$HERE/../.." && pwd)/.cache/pyyaml-venv"
  if [ ! -x "$pyyaml_venv/bin/python" ] || ! "$pyyaml_venv/bin/python" -I -c 'import yaml' > /dev/null 2>&1; then
    if ! bash "$HERE/pyyaml_venv.sh" "$pyyaml_venv"; then
      echo "error: failed to install PyYAML via tools/ci/pyyaml_venv.sh" >&2
      exit 1
    fi
  fi
  PYTHON_BIN="$pyyaml_venv/bin/python"
  export PYTHON_BIN
}

# ensure_shell_parser_python [SECONDS]: export SHELL_PARSER_PYTHON_BIN as the pinned
# tree-sitter-bash python. An explicit SHELL_PARSER_PYTHON_BIN is kept as
# given; with none, the venv under .cache/shell-parser-venv of the repository
# above HERE is used (no host python3 fallback, since parse behaviour is pinned
# by version). Rebuild via tools/ci/shell_parser_venv.sh when absent, broken,
# when the requirements fingerprint or installed versions differ from the pins, or
# when the version check of that venv passes its deadline of SECONDS (default 60).
# Exits 1 when that build fails or file_sha256 cannot fingerprint the requirements.
ensure_shell_parser_python() {
  if [ -n "${SHELL_PARSER_PYTHON_BIN:-}" ]; then
    export SHELL_PARSER_PYTHON_BIN
    return 0
  fi
  shell_parser_venv="$(cd "$HERE/../.." && pwd)/.cache/shell-parser-venv"
  shell_parser_req="$(cd "$HERE/../.." && pwd)/tools/ci/shell-parser-requirements.txt"
  if ! shell_parser_fingerprint="$(file_sha256 "$shell_parser_req")"; then
    exit 1
  fi
  if [ ! -x "$shell_parser_venv/bin/python" ] || \
    [ ! -f "$shell_parser_venv/.requirements.sha256" ] || \
    [ "$(cat "$shell_parser_venv/.requirements.sha256")" != "$shell_parser_fingerprint" ] || \
    ! run_bounded "${1:-60}" "$shell_parser_venv/bin/python" -I -c '
import importlib.metadata as m
import re
import sys
from pathlib import Path
import tree_sitter, tree_sitter_bash
req = Path(sys.argv[1]).read_text()
pins = dict(re.findall(r"^(tree-sitter(?:-bash)?)==(\S+)", req, re.M))
assert pins == {"tree-sitter": m.version("tree-sitter"), "tree-sitter-bash": m.version("tree-sitter-bash")}
' "$shell_parser_req" > /dev/null 2>&1; then
    if ! bash "$HERE/shell_parser_venv.sh" "$shell_parser_venv"; then
      echo "error: failed to install tree-sitter via tools/ci/shell_parser_venv.sh" >&2
      exit 1
    fi
  fi
  SHELL_PARSER_PYTHON_BIN="$shell_parser_venv/bin/python"
  export SHELL_PARSER_PYTHON_BIN
}

# assert_wired CHECK FILE...: checks that each FILE, relative to the repository
# root above HERE, runs `python3 -I tools/ci/CHECK` twice on uncommented lines:
# over the working tree and with --index, each run ending its line or followed
# by `&&`. On a missing run, prints the FAIL wiring diagnostic to stderr and
# exits 1.
assert_wired() {
  wired_check=$1
  shift
  wired_root=$(cd "$HERE/../.." && pwd)
  wired_pattern=$(printf '%s' "$wired_check" | sed 's/[.]/\\./g')
  for wired_file in "$@"; do
    for wired_reader in '' ' --index'; do
      if ! grep -q -E "^[^#]*python3 -I tools/ci/${wired_pattern}${wired_reader}( &&|\$)" "$wired_root/$wired_file"; then
        printf "FAIL wiring: %s runs no 'python3 -I tools/ci/%s%s'\n" "$wired_file" "$wired_check" "$wired_reader" >&2
        exit 1
      fi
    done
  done
}

# track PATH LINE...: writes LINE... to PATH, one per line, and stages PATH in
# the git repository of the current directory.
track() {
  track_file=$1
  shift
  mkdir -p "$(dirname "$track_file")"
  printf '%s\n' "$@" > "$track_file"
  git add "$track_file"
}

# run_repo_case NAME WANT_RC SETUP NEEDLE...: builds a fresh repository at
# $work/NAME, runs SETUP inside it, runs `python3 -I $check --root` on it, and
# holds the exit code to WANT_RC and the output to each NEEDLE (check_case).
# The caller sets work (scratch directory) and check (the checker script).
run_repo_case() {
  repo_case_name=$1
  repo_case_want=$2
  repo_case_setup=$3
  shift 3
  repo_case_dir="${work:?run_repo_case needs work set}/$repo_case_name"
  repo_case_status=0
  new_repo "$repo_case_dir"
  (cd "$repo_case_dir" && "$repo_case_setup")
  repo_case_out=$(python3 -I "${check:?run_repo_case needs check set}" --root "$repo_case_dir" 2>&1) || repo_case_status=$?
  for repo_case_needle in "$@"; do
    check_case "$repo_case_name" "$repo_case_want" "$repo_case_status" "$repo_case_needle" "$repo_case_out"
  done
  echo "ok   $repo_case_name"
}

# new_repo DIR: initialize a throwaway git repository at DIR.
new_repo() {
  mkdir -p "$1"
  git -C "$1" init -q -b main
  git -C "$1" config user.email t@example.invalid
  git -C "$1" config user.name t
  git -C "$1" config commit.gpgsign false
}
