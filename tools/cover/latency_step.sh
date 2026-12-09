#!/bin/sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Run the wall-clock latency tests alone and require that both of them passed. The tests skip
# under -race and under -cover, and a skip exits 0, so the exit status cannot tell a skip from a
# pass (issue 1297). The step checks the go test -v log for go test's own result line per test,
# "--- PASS: NAME (1.23s)" as a whole line.
#
#   tools/cover/latency_step.sh LOG -- go test -v -run '^(TestA|TestB)$' ./pkg/
#
# Exit status: the command's when it fails, 1 when a test has no PASS line, 2 on a usage error.
set -eu

tests="TestIdleLongPollLatencyUnderLoad TestLeaseLatencyUnderLoad"

# usage_error: print the usage line and leave with status 2.
usage_error() {
  echo "usage: latency_step.sh LOG -- COMMAND [ARG...]" >&2
  exit 2
}

# require_pass NAME: succeed when the log holds the result line "--- PASS: NAME (1.23s)" as a whole
# line, else say what the log shows. A test's own log line that merely contains that text does not
# count, nor does an indented subtest result.
require_pass() {
  if grep -q -x -E -e "--- PASS: $1 \([0-9]+(\.[0-9]+)?s\)" "$log"; then
    return 0
  fi
  echo "latency step: $1 did not pass (skipped or not run)" >&2
  grep -F -e "$1" "$log" >&2 || echo "  (no line names it)" >&2
  return 1
}

if [ "$#" -lt 3 ] || [ "$2" != "--" ]; then
  usage_error
fi
log="$1"
shift 2

rc=0
sh "$(dirname "$0")/gotest.sh" "$log" -- "$@" || rc=$?
if [ "$rc" -ne 0 ]; then
  exit "$rc"
fi

missing=0
for name in $tests; do
  require_pass "$name" || missing=1
done
exit "$missing"
