# shellcheck shell=sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# A lock one process at a time holds, shared by tools/ci/docs_check.sh (one docs check per
# environment) and tools/e2e/forceimport_live.sh (one force-import run per host). Source it,
# then:
#
#   mkdir_lock LOCK SECONDS   take LOCK, waiting at most SECONDS for its holder; 1 after the bound
#   mkdir_unlock LOCK         release LOCK if this process holds it
#
# mkdir is atomic on every platform, unlike flock, which macOS lacks. The lock records its
# owner's process id, so a lock left by a killed holder (SIGKILL, reboot) is taken over
# instead of waited on. POSIX sh: the variables carry a _ml_ prefix instead of local.

# mkdir_lock LOCK SECONDS: create the directory LOCK and write this process's id into LOCK/pid.
mkdir_lock() {
  _ml_waited=0
  until mkdir "$1" 2>/dev/null; do
    _ml_owner=""
    if [ -f "$1/pid" ]; then
      read -r _ml_owner < "$1/pid" || _ml_owner=""
    fi
    # A lock without a pid file is still being written by its owner: wait for it.
    if [ -n "$_ml_owner" ] && ! kill -0 "$_ml_owner" 2>/dev/null; then
      # mv is atomic: of several waiters, one moves the stale lock aside, the rest retry.
      _ml_stale="$1.stale.$$"
      if mv "$1" "$_ml_stale" 2>/dev/null; then
        rm -rf "$_ml_stale"
        echo "note: took over $1 left by process $_ml_owner" >&2
      fi
      continue
    fi
    if [ "$_ml_waited" -ge "$2" ]; then
      echo "error: $1 held for ${2}s by process ${_ml_owner:-unknown}" >&2
      return 1
    fi
    sleep 1
    _ml_waited=$((_ml_waited + 1))
  done
  printf '%s\n' "$$" > "$1/pid"
}

# mkdir_unlock LOCK: remove LOCK when its pid file names this process; another holder's lock stays.
mkdir_unlock() {
  _ml_owner=""
  if [ -f "$1/pid" ]; then
    read -r _ml_owner < "$1/pid" || _ml_owner=""
  fi
  if [ "$_ml_owner" = "$$" ]; then
    rm -f "$1/pid"
    rmdir "$1"
  fi
}
