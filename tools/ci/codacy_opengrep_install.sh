#!/bin/sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Install the pinned Codacy analysis CLI under the repository cache, outside Go's ./tools/... walk,
# bounded by a 300 s timeout (overridden by CODACY_OPENGREP_NPM_DEADLINE_S, 1..3600).
# A recorded npm exit 0 wins over a supervisor exit 124 or 137; a supervisor 137 counts as the
# deadline only once DEADLINE seconds of monotonic time (python3 time.monotonic_ns, milliseconds)
# have passed around the supervised npm ci, and earlier it reports the kill and exits 137.
set -eu

DEADLINE=${CODACY_OPENGREP_NPM_DEADLINE_S-300}
case "$DEADLINE" in
  '' | 0?* | *[!0-9]* | ?????*)
    printf 'codacy-opengrep install: CODACY_OPENGREP_NPM_DEADLINE_S must be a whole number from 1 to 3600 (got %s)\n' "$DEADLINE" >&2
    exit 2
    ;;
esac
if [ "$DEADLINE" -lt 1 ] || [ "$DEADLINE" -gt 3600 ]; then
  printf 'codacy-opengrep install: CODACY_OPENGREP_NPM_DEADLINE_S must be a whole number from 1 to 3600 (got %s)\n' "$DEADLINE" >&2
  exit 2
fi
if ! command -v timeout >/dev/null 2>&1; then
  printf 'codacy-opengrep install: timeout not found on PATH\n' >&2
  exit 2
fi
if ! command -v python3 >/dev/null 2>&1; then
  printf 'codacy-opengrep install: python3 not found on PATH\n' >&2
  exit 2
fi

HERE=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
ROOT=${1:-$(CDPATH='' cd -- "$HERE/../.." && pwd)}
SOURCE="$ROOT/tools/ci/codacy_opengrep"
CACHE="$ROOT/.cache/codacy_opengrep"

mkdir -p "$CACHE"
cp "$SOURCE/package.json" "$SOURCE/package-lock.json" "$CACHE/"

# valid_status VALUE: exit 0 when VALUE is a decimal exit status 0..255 without leading zeros.
valid_status() {
  case "$1" in
    '' | *[!0-9]* | ????* | 0?*) return 1 ;;
  esac
  [ "$1" -le 255 ]
}

# now_ms: print a monotonic clock reading in whole milliseconds, or exit 1 with a diagnostic. The
# wall clock can step, and date +%s counts whole seconds, so two readings 0.2 s apart can differ by 1.
now_ms() {
  nm_value=$(python3 -I -B -c 'import time; print(time.monotonic_ns() // 1000000)') || nm_value=''
  case "$nm_value" in
    '' | *[!0-9]*)
      printf 'codacy-opengrep install: cannot read the monotonic clock\n' >&2
      exit 1
      ;;
  esac
  printf '%s\n' "$nm_value"
}

# deadline_exit: report the npm ci deadline and exit 124.
deadline_exit() {
  printf 'codacy-opengrep install: npm ci timed out after %s s\n' "$DEADLINE" >&2
  exit 124
}

TIMEOUT_RC=0
START_MS=$(now_ms)
# Keep the wrapper alive through the KILL grace period, even if npm exits on TERM.
# Report ordinary exits separately without capturing npm output or giving it fd 3.
{
# The quoted script is expanded by the inner sh.
# shellcheck disable=SC2016
NPM_STATUS=$(
  CDPATH='' cd -- "$CACHE" &&
    timeout --kill-after=1s "$DEADLINE" sh -c '
      # Never return to the normal path after TERM. Ignore repeat deliveries
      # before starting the bounded wait, so sleep inherits the ignore action.
      trap "trap \"\" TERM; sleep 2; exit 124" TERM
      rc=0
      npm ci --ignore-scripts --no-audit 3>&- || rc=$?
      printf "%s\n" "$rc" >&3 || exit 1
      exit 0
    ' 3>&1 >&4 4>&-
) || TIMEOUT_RC=$?
} 4>&1
END_MS=$(now_ms)
ELAPSED_MS=$((END_MS - START_MS))
# npm ci completed: a late TERM or the group-wide KILL left no npm child behind.
case "$TIMEOUT_RC" in
  124 | 137)
    if valid_status "$NPM_STATUS" && [ "$NPM_STATUS" -eq 0 ]; then TIMEOUT_RC=0; fi
    ;;
esac
case "$TIMEOUT_RC" in
  0) ;;
  124) deadline_exit ;;
  137)
    # The wrapper's own deadline path ends in the KILL escalation (137), so only elapsed time
    # separates it from a KILL that arrived from elsewhere before the deadline.
    [ "$ELAPSED_MS" -lt "$((DEADLINE * 1000))" ] || deadline_exit
    printf 'codacy-opengrep install: npm ci was killed (exit 137) before the %s s deadline\n' "$DEADLINE" >&2
    exit 137
    ;;
  *)
    printf 'codacy-opengrep install: npm ci failed with exit %s\n' "$TIMEOUT_RC" >&2
    exit "$TIMEOUT_RC"
    ;;
esac
if ! valid_status "$NPM_STATUS"; then
  printf 'codacy-opengrep install: missing or invalid npm ci exit status\n' >&2
  exit 1
fi
if [ "$NPM_STATUS" -ne 0 ]; then
  printf 'codacy-opengrep install: npm ci failed with exit %s\n' "$NPM_STATUS" >&2
  exit "$NPM_STATUS"
fi
