# shellcheck shell=sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# A lock one process at a time holds, shared by tools/ci/docs_check.sh (one docs check per
# environment) and tools/e2e/forceimport_live.sh (one force-import run per host). Source it,
# then:
#
#   file_lock LOCK SECONDS   lock the file LOCK for this shell, waiting at most SECONDS for its
#                            holder; 1 after the bound, 2 when the lock cannot be taken at all
#   file_unlock              release the lock
#
# The lock is flock(2) on an open file description this shell keeps on descriptor 9, taken by
# python3 fcntl.flock (Linux, macOS; util-linux flock(1) is missing on macOS). The kernel
# releases it when the last descriptor for that description closes, so a holder killed by
# SIGKILL or a reboot leaves no lock behind, and no waiter ever removes another's lock.
# Commands the shell starts inherit descriptor 9 and hold the lock until they exit as well: a
# run ends with its last child. A python3 without fcntl (Windows) makes file_lock return 2 with
# that reason. The holder writes its process id into LOCK for the message of a refused waiter.
# Callers keep descriptor 9 free. POSIX sh: the variables carry a _fl_ prefix instead of local.

# file_lock LOCK SECONDS: open LOCK on descriptor 9, wait at most SECONDS for an exclusive flock
# on it and record this process's id in LOCK once held.
file_lock() {
  case "$2" in
    '' | *[!0-9]*)
      echo "error: file_lock: SECONDS must be a whole number, got '$2'" >&2
      return 2
      ;;
  esac
  # command keeps a failed redirection of the special built-in exec from ending the shell.
  if ! { command exec 9>>"$1"; } 2>/dev/null; then
    echo "error: cannot open the lock file $1" >&2
    return 2
  fi
  _fl_rc=0
  python3 -I -c '
import sys
import time

try:
    import fcntl
except ImportError:
    print("error: file_lock needs fcntl.flock (Linux, macOS)", file=sys.stderr)
    sys.exit(2)
tries = int(sys.argv[1]) + 1
for attempt in range(tries):
    try:
        fcntl.flock(9, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        if attempt + 1 < tries:
            time.sleep(1)
        continue
    except OSError as err:
        print(f"error: flock on descriptor 9: {err}", file=sys.stderr)
        sys.exit(2)
    sys.exit(0)
sys.exit(1)
' "$2" || _fl_rc=$?
  if [ "$_fl_rc" -eq 0 ]; then
    printf '%s\n' "$$" >"$1"
    return 0
  fi
  exec 9>&-
  if [ "$_fl_rc" -ne 1 ]; then
    return 2
  fi
  _fl_owner=""
  read -r _fl_owner <"$1" 2>/dev/null || _fl_owner=""
  echo "error: $1 held for ${2}s by process ${_fl_owner:-unknown}" >&2
  return 1
}

# file_unlock: close descriptor 9; the lock ends once no child of this shell holds it either.
file_unlock() {
  exec 9>&-
}
