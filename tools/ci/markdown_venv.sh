#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Installs markdown-it-py and mdurl (its one dependency) pinned by version and hashes into a
# virtual environment at DIR for tools/ci/pr_body_check.py, then checks that the environment's
# python imports markdown_it under -I.
# Platform (HISS-21): runs on Linux in CI and on maintainer hosts; requires bash and python3 venv.
#
#   tools/ci/markdown_venv.sh DIR
#
# MARKDOWN_VENV_DEADLINE_SECONDS (default 60, whole seconds from 1 to 9999) bounds the three setup
# steps together; pip install also gets a 15 s socket timeout and 2 retries.
# Exit status: 0 installed and verified, 1 failed to install or import markdown-it-py or the
# deadline passed, 2 usage or a deadline outside 1-9999.
# Needs python3 with venv and network.
set -euo pipefail

if [ $# -ne 1 ] || [ -z "$1" ]; then
  echo "usage: ${0##*/} DIR" >&2
  exit 2
fi

DEADLINE_SECONDS="${MARKDOWN_VENV_DEADLINE_SECONDS:-60}"
if ! [[ "$DEADLINE_SECONDS" =~ ^[1-9][0-9]{0,3}$ ]]; then
  echo "error: MARKDOWN_VENV_DEADLINE_SECONDS must be a whole number of seconds from 1 to 9999, got '$DEADLINE_SECONDS'" >&2
  exit 2
fi

DIR="$1"
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$HERE/../.." && pwd)"
MARKDOWN_REQ="$REPO_ROOT/tools/ci/markdown-requirements.txt"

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
    echo "error: markdown-it-py setup deadline of $DEADLINE_SECONDS s passed at $name" >&2
    exit 1
  fi
  if [ "$rc" -ne 0 ]; then
    echo "error: failed to install markdown-it-py from tools/ci/markdown-requirements.txt" >&2
    exit 1
  fi
}

run_step venv python3 -m venv "$DIR"
run_step "pip install" "$DIR/bin/pip" install --quiet --disable-pip-version-check \
  --timeout 15 --retries 2 --require-hashes --no-deps --only-binary :all: -r "$MARKDOWN_REQ"
run_step "import check" "$DIR/bin/python" -I -c 'import markdown_it'
