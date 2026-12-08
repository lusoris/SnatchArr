#!/bin/sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Planted cases for latency_step.sh. A skipped or missing latency test must fail the step and be
# named; two passes must be silent; a failing command keeps its status; a bad call is a usage error.
#
#   tools/cover/latency_step_test.sh
#
# Exit status: 0 every case behaved as recorded, 1 otherwise.
set -eu

HERE="$(cd "$(dirname "$0")" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
failed=0

pass1="--- PASS: TestIdleLongPollLatencyUnderLoad (3.14s)"
pass2="--- PASS: TestLeaseLatencyUnderLoad (2.71s)"
skip1="--- SKIP: TestIdleLongPollLatencyUnderLoad (0.00s)"
skip2="--- SKIP: TestLeaseLatencyUnderLoad (0.00s)"
nl='
'

# check WANT NAME GOT OUT NEEDLE...: compare an exit status and the output with what is wanted
# (no NEEDLE: the output must be empty).
check() {
  want="$1"
  name="$2"
  got="$3"
  out="$4"
  shift 4
  if [ "$got" -ne "$want" ]; then
    echo "FAIL $name: exit $got, want $want" >&2
    printf '  %s\n' "$out" >&2
    failed=1
    return 0
  fi
  if [ "$#" -eq 0 ] && [ -n "$out" ]; then
    echo "FAIL $name: printed output on a pass" >&2
    printf '  %s\n' "$out" >&2
    failed=1
    return 0
  fi
  for needle in "$@"; do
    case "$out" in
    *"$needle"*) ;;
    *)
      echo "FAIL $name: output lacks \"$needle\"" >&2
      printf '  %s\n' "$out" >&2
      failed=1
      return 0
      ;;
    esac
  done
  echo "ok   $name: exit $got"
}

# expect WANT NAME OUTPUT NEEDLE...: latency_step.sh over a command printing OUTPUT exits WANT and
# prints every NEEDLE.
expect() {
  want="$1"
  name="$2"
  output="$3"
  shift 3
  got=0
  out=$(sh "$HERE/latency_step.sh" "$tmp/$name.log" -- sh -c 'printf "%s\n" "$1"' sh "$output" 2>&1) || got=$?
  check "$want" "$name" "$got" "$out" "$@"
}

expect 0 both_pass "$pass1$nl$pass2"
expect 1 second_skipped "$pass1$nl$skip2" "TestLeaseLatencyUnderLoad did not pass" "$skip2"
expect 1 first_skipped "$skip1$nl$pass2" "TestIdleLongPollLatencyUnderLoad did not pass" "$skip1"
expect 1 second_missing "$pass1" "TestLeaseLatencyUnderLoad did not pass" "(no line names it)"
# A t.Log line holding the marker before the skip, and an indented subtest result, are no pass.
logged="    latency_test.go:40: --- PASS: TestLeaseLatencyUnderLoad (1.00s)"
expect 1 marker_in_log_line "$pass1$nl$logged$nl$skip2" "TestLeaseLatencyUnderLoad did not pass" "$skip2"
expect 1 indented_pass "$pass1$nl    $pass2" "TestLeaseLatencyUnderLoad did not pass"

got=0
out=$(sh "$HERE/latency_step.sh" "$tmp/fail.log" -- sh -c 'exit 3' 2>&1) || got=$?
check 3 command_fails "$got" "$out" "test command failed (exit 3)"

got=0
out=$(sh "$HERE/latency_step.sh" "$tmp/usage.log" go test 2>&1) || got=$?
check 2 usage "$got" "$out" "usage: latency_step.sh"
exit "$failed"
