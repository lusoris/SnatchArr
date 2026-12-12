#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Installs tree-sitter and tree-sitter-bash pinned by version and hashes into a virtual
# environment at DIR, then checks that the environment's python imports tree_sitter and
# tree_sitter_bash under -I.
# Platform (HISS-21): runs on Linux in CI and on maintainer hosts; requires bash, python3 venv,
# and sha256sum or shasum for the requirements fingerprint (file_sha256 in tools/ci/test_lib.sh).
#
#   tools/ci/shell_parser_venv.sh DIR
#
# SHELL_PARSER_VENV_DEADLINE_SECONDS (default 60, whole seconds from 1 to 9999) bounds the three
# setup steps and the requirements fingerprint together; pip install also gets a 15 s socket
# timeout and 2 retries.
# Exit status: 0 installed and verified, 1 failed to install or import tree-sitter or the deadline
# passed, 2 usage or a deadline outside 1-9999.
# Needs python3 with venv and network.
set -euo pipefail

if [ $# -ne 1 ] || [ -z "$1" ]; then
  echo "usage: ${0##*/} DIR" >&2
  exit 2
fi

DEADLINE_SECONDS="${SHELL_PARSER_VENV_DEADLINE_SECONDS:-60}"
if ! [[ "$DEADLINE_SECONDS" =~ ^[1-9][0-9]{0,3}$ ]]; then
  echo "error: SHELL_PARSER_VENV_DEADLINE_SECONDS must be a whole number of seconds from 1 to 9999, got '$DEADLINE_SECONDS'" >&2
  exit 2
fi

DIR="$1"
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$HERE/../.." && pwd)"
SHELL_PARSER_REQ="$REPO_ROOT/tools/ci/shell-parser-requirements.txt"
# shellcheck source=tools/ci/test_lib.sh
. "$HERE/test_lib.sh"

deadline_at=$((SECONDS + DEADLINE_SECONDS))

# run_step NAME CMD...: run CMD bounded by the seconds left before deadline_at, exiting 1 with a
# message naming NAME when the deadline passes or CMD fails.
run_step() {
  local name="$1" remaining rc=0
  shift
  remaining=$((deadline_at - SECONDS))
  if [ "$remaining" -gt 0 ]; then
    python3 -I "$HERE/run_bounded.py" "$remaining" "$@" || rc=$?
  else
    rc=124
  fi
  if [ "$rc" -eq 124 ]; then
    echo "error: tree-sitter setup deadline of $DEADLINE_SECONDS s passed at $name" >&2
    exit 1
  fi
  if [ "$rc" -ne 0 ]; then
    echo "error: failed to install tree-sitter from tools/ci/shell-parser-requirements.txt" >&2
    exit 1
  fi
}

# select_python: print the first interpreter in CPython 3.11-3.14 with venv installed.
select_python() {
  local candidate remaining ver
  for candidate in python3 python3.14 python3.13 python3.12 python3.11; do
    command -v "$candidate" > /dev/null 2>&1 || continue
    remaining=$((deadline_at - SECONDS))
    if [ "$remaining" -le 0 ]; then
      echo "error: tree-sitter setup deadline of $DEADLINE_SECONDS s passed at python probe" >&2
      exit 1
    fi
    ver="$(python3 -I "$HERE/run_bounded.py" "$remaining" "$candidate" -I -c \
      'import sys, venv; print(sys.implementation.name, f"{sys.version_info[0]}.{sys.version_info[1]}")' 2> /dev/null)" || continue
    case "$ver" in
      'cpython 3.1'[1-4])
        printf '%s\n' "$candidate"
        return 0
        ;;
    esac
  done
  echo 'error: tree-sitter setup needs CPython 3.11 to 3.14 with venv; none found on PATH' >&2
  return 1
}

# requirements_fingerprint: print the SHA-256 of the requirements file through file_sha256, bounded
# by the seconds left before deadline_at; exits 1 when the deadline has passed or file_sha256 fails.
requirements_fingerprint() {
  local remaining
  remaining=$((deadline_at - SECONDS))
  if [ "$remaining" -le 0 ]; then
    echo "error: tree-sitter setup deadline of $DEADLINE_SECONDS s passed at requirements fingerprint" >&2
    exit 1
  fi
  file_sha256 "$SHELL_PARSER_REQ" "$remaining" || exit 1
}

VENV_PYTHON="$(select_python)"
run_step venv "$VENV_PYTHON" -m venv "$DIR"
run_step "pip install" "$DIR/bin/pip" install --quiet --disable-pip-version-check \
  --timeout 15 --retries 2 --require-hashes --no-deps --only-binary :all: --force-reinstall -r "$SHELL_PARSER_REQ"
run_step "import check" "$DIR/bin/python" -I -c 'import tree_sitter, tree_sitter_bash'
fingerprint="$(requirements_fingerprint)" || exit 1
printf '%s\n' "$fingerprint" > "$DIR/.requirements.sha256"
