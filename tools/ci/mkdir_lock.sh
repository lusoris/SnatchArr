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
# instead of waited on. A holder killed between its mkdir and its pid write leaves a lock
# without a pid file: one that stays so, as the same directory, for MKDIR_LOCK_BARE_SECONDS
# (default 10; the write follows the mkdir at once) is taken over as well. No takeover
# removes a lock another process has taken meanwhile. POSIX sh: the variables carry a _ml_
# prefix instead of local.

# mkdir_lock LOCK SECONDS: create the directory LOCK and write this process's id into LOCK/pid.
# Each pass either takes over a dead holder's lock (at most 8 times) or waits one second
# (at most SECONDS times), so the loop is bounded.
mkdir_lock() {
  _ml_waited=0
  _ml_taken=0
  _ml_bare=""
  _ml_bare_since=0
  # noclobber: of two runs whose mkdir both passed around a takeover, only one writes its pid.
  until mkdir "$1" 2>/dev/null && (set -C && printf '%s\n' "$$" > "$1/pid") 2>/dev/null; do
    _ml_owner=""
    if [ -f "$1/pid" ]; then
      read -r _ml_owner < "$1/pid" || _ml_owner=""
    fi
    if [ "$_ml_taken" -lt 8 ] && mkdir_lock_takeover "$1" "$_ml_owner"; then
      _ml_taken=$((_ml_taken + 1))
      continue
    fi
    if [ "$_ml_waited" -ge "$2" ]; then
      echo "error: $1 held for ${2}s by process ${_ml_owner:-unknown}" >&2
      return 1
    fi
    sleep 1
    _ml_waited=$((_ml_waited + 1))
  done
}

# mkdir_lock_takeover LOCK OWNER: remove LOCK when its holder is gone; 1 while it may still be
# held, or when another process got there first.
mkdir_lock_takeover() {
  if [ -z "$2" ]; then
    mkdir_lock_bare "$1"
    return
  fi
  _ml_bare=""
  if kill -0 "$2" 2>/dev/null; then
    return 1
  fi
  # mv is atomic: of several waiters, one moves the dead holder's pid file aside. A pid file
  # that names another process belongs to a lock taken meanwhile and goes back.
  _ml_stale="$1/pid.stale.$$"
  mv "$1/pid" "$_ml_stale" 2>/dev/null || return 1
  _ml_moved=""
  read -r _ml_moved < "$_ml_stale" || _ml_moved=""
  if [ "$_ml_moved" != "$2" ]; then
    mv "$_ml_stale" "$1/pid" 2>/dev/null
    return 1
  fi
  rm -f "$_ml_stale"
  rmdir "$1" 2>/dev/null || return 1
  echo "note: took over $1 left by process $2" >&2
}

# mkdir_lock_bare LOCK: remove LOCK once it has stayed without a pid file, as the same
# directory, for MKDIR_LOCK_BARE_SECONDS of waiting; 1 before that.
mkdir_lock_bare() {
  # The inode tells the same directory from a lock taken again under the same name.
  # shellcheck disable=SC2012 # ls -di is the POSIX way to read an inode; no file names are parsed.
  _ml_id=$(ls -di "$1" 2>/dev/null) || return 1
  if [ "$_ml_id" != "$_ml_bare" ]; then
    _ml_bare=$_ml_id
    _ml_bare_since=$_ml_waited
    return 1
  fi
  if [ $((_ml_waited - _ml_bare_since)) -lt "${MKDIR_LOCK_BARE_SECONDS:-10}" ]; then
    return 1
  fi
  # rmdir removes only an empty directory: a lock whose owner has written its pid stays.
  rmdir "$1" 2>/dev/null || return 1
  _ml_bare=""
  echo "note: took over $1, left without a pid file for ${MKDIR_LOCK_BARE_SECONDS:-10}s" >&2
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
