#!/bin/sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Run the wall-clock latency tests alone and require that both of them passed. The tests skip
# under -race and under -cover, and a skip exits 0, so the exit status cannot tell a skip from a
# pass (issue 1297). The step checks the go test -v log for go test's own result line per test,
# "--- PASS: NAME (1.23s)" as a whole line. Both tests call t.Parallel, so a go test command
# without -parallel=1 is refused before it runs: their wall-clock workloads must not overlap.
# Off Linux the step skips with its reason: the bounds are calibrated on the Linux CI runner.
#
#   tools/cover/latency_step.sh LOG -- go test -parallel=1 -v -run '^(TestA|TestB)$' ./pkg/
#
# Exit status: the command's when it fails, 1 when a test has no PASS line, 2 on a usage error
# or a go test command without -parallel=1, 0 when skipped off Linux.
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

# is_go_test COMMAND...: succeed when the command is go test, also with go -C DIR before test.
is_go_test() {
  [ "$#" -ge 2 ] && [ "$(basename "$1")" = go ] || return 1
  if [ "$2" = -C ]; then
    [ "$#" -ge 4 ] && [ "$4" = test ]
    return
  fi
  [ "$2" = test ]
}

# serial COMMAND...: succeed when an argument is -parallel=1, or -parallel followed by 1.
serial() {
  prev=
  for arg in "$@"; do
    if [ "$arg" = -parallel=1 ] || { [ "$prev" = -parallel ] && [ "$arg" = 1 ]; }; then
      return 0
    fi
    prev=$arg
  done
  return 1
}

if [ "$#" -lt 3 ] || [ "$2" != "--" ]; then
  usage_error
fi
log="$1"
shift 2

os=$(uname -s)
if [ "$os" != Linux ]; then
  echo "latency step: skipped on $os: the wall-clock bounds are calibrated on the Linux CI runner" >&2
  exit 0
fi
if is_go_test "$@" && ! serial "$@"; then
  echo "latency step: go test needs -parallel=1: both latency tests call t.Parallel and must not overlap" >&2
  exit 2
fi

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
