#!/bin/sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Platform (HISS-21): Linux and macOS; requires POSIX sh, python3 with fcntl.flock and npm. On a
# host without fcntl (Windows) it exits 2 with the reason tools/ci/file_lock.sh prints.
#
# Installs the @codacy/analysis-cli pinned by DIR/package-lock.json into DIR/node_modules, once
# per lock file, for both Codacy mirrors (make tools-opengrep, make web-codacy-eslint).
#
#   tools/ci/codacy_cli_install.sh [DIR [LOCK]]
#
# DIR defaults to tools/ci/codacy_opengrep and LOCK to .cache/codacy-cli.lock. make verify-all
# reaches the two mirrors from two make processes (api-verify runs $(MAKE) tools-verify), and the
# lefthook pre-push jobs run them in parallel, so no make prerequisite can order their installs;
# npm ci empties node_modules before it installs. Each call therefore holds LOCK
# (tools/ci/file_lock.sh) while it checks and installs. When DIR/node_modules/.package-lock.sha256
# holds the sha256 of DIR/package-lock.json, it installs nothing. Otherwise it runs npm ci within
# CODACY_CLI_NPM_SECONDS (default 600 s; tools/ci/run_bounded.py exits 124 at the deadline) and
# writes that stamp last. A scan starts only after its own call has returned, and once one call
# wrote the stamp no later call for the same lock file touches node_modules, so no install overlaps
# a scan's reads. A failed or cut install leaves no stamp, and the next call installs again.
#
# CODACY_CLI_LOCK_SECONDS bounds the wait for another call holding LOCK (default 900).
# CODACY_CLI_NPM_SECONDS bounds npm ci in seconds (default 600).
# Exit status: 0 installed or up to date; 1 on a missing lock file or a lock wait past its bound;
# otherwise that of npm ci under run_bounded.py.
set -eu

HERE="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$HERE/../.." && pwd)"
dir="${1:-$REPO_ROOT/tools/ci/codacy_opengrep}"
lock="${2:-$REPO_ROOT/.cache/codacy-cli.lock}"
lockfile="$dir/package-lock.json"
stamp="$dir/node_modules/.package-lock.sha256"

if [ ! -f "$lockfile" ]; then
  echo "error: $lockfile: lock file missing" >&2
  exit 1
fi
mkdir -p "$(dirname "$lock")"
# shellcheck source=tools/ci/file_lock.sh
. "$HERE/file_lock.sh"
# Keep file_lock's status: 1 when the wait bound passes, 2 when the lock cannot be taken at all.
file_lock "$lock" "${CODACY_CLI_LOCK_SECONDS:-900}" || exit $?

want="$(python3 -I -c 'import hashlib, sys
with open(sys.argv[1], "rb") as handle:
    print(hashlib.sha256(handle.read()).hexdigest())' "$lockfile")"
have=""
if [ -f "$stamp" ]; then
  read -r have <"$stamp" || have=""
fi
if [ "$have" = "$want" ]; then
  echo "codacy-cli: $dir/node_modules matches package-lock.json (sha256 $want); nothing to install"
  exit 0
fi
python3 -I "$HERE/run_bounded.py" "${CODACY_CLI_NPM_SECONDS:-600}" npm ci --ignore-scripts --no-audit --prefix "$dir"
printf '%s\n' "$want" >"$stamp"
echo "codacy-cli: installed into $dir/node_modules (package-lock.json sha256 $want)"
