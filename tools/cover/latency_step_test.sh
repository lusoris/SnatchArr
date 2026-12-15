#!/bin/sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Planted cases for latency_step.sh. A skipped or missing latency test must fail the step and be
# named; two passes must be silent; a failing command keeps its status; a bad call is a usage error;
# go test without -parallel=1 is refused unrun; off Linux the step skips unrun. Stub go and uname
# commands in the temp folder stand in for the real ones.
#
#   tools/cover/latency_step_test.sh
#
# Exit status: 0 every case behaved as recorded, 1 otherwise.
set -eu

HERE="$(cd "$(dirname "$0")" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
failed=0
# Every case runs with a uname that prints Linux unless it puts its own stub first, so the cases
# behave the same on a macOS or Windows host.
mkdir -p "$tmp/linux"
printf '#!/bin/sh\necho Linux\n' >"$tmp/linux/uname"
chmod +x "$tmp/linux/uname"
PATH="$tmp/linux:$PATH"
export PATH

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

# stubs OS: a folder with uname printing OS and go printing both PASS lines and leaving a marker.
stubs() {
  dir="$tmp/stub-$1"
  mkdir -p "$dir"
  printf '#!/bin/sh\necho %s\n' "$1" >"$dir/uname"
  printf '#!/bin/sh\n: >"%s"\nprintf "%%s\\n%%s\\n" "%s" "%s"\n' "$tmp/ran" "$pass1" "$pass2" >"$dir/go"
  chmod +x "$dir/uname" "$dir/go"
  printf '%s' "$dir"
}

# expect_stub WANT NAME OS RAN NEEDLES -- COMMAND...: latency_step.sh over COMMAND with the stubs of
# OS first on PATH exits WANT, prints every NEEDLE, and ran the stub go when RAN is yes, else not.
expect_stub() {
  want="$1"
  name="$2"
  dir=$(stubs "$3")
  ran="$4"
  shift 4
  needles=""
  while [ "$1" != "--" ]; do
    needles="$needles$1$nl"
    shift
  done
  shift
  rm -f "$tmp/ran"
  got=0
  out=$(PATH="$dir:$PATH" sh "$HERE/latency_step.sh" "$tmp/$name.log" -- "$@" 2>&1) || got=$?
  if [ "$ran" = yes ] && [ ! -e "$tmp/ran" ]; then
    echo "FAIL $name: the command did not run" >&2
    failed=1
    return 0
  fi
  if [ "$ran" = no ] && [ -e "$tmp/ran" ]; then
    echo "FAIL $name: the command ran" >&2
    failed=1
    return 0
  fi
  set -f
  old_ifs=$IFS
  IFS=$nl
  # shellcheck disable=SC2086 # one needle per line
  check "$want" "$name" "$got" "$out" $needles
  IFS=$old_ifs
  set +f
}

expect_stub 2 go_test_not_serial Linux no \
  "go test needs -parallel=1: both latency tests call t.Parallel and must not overlap" -- go test -v ./pkg/
expect_stub 0 go_dir_test_serial Linux yes -- go -C api test -parallel=1 -v ./pkg/
expect_stub 0 parallel_two_args Linux yes -- go test -parallel 1 -v ./pkg/
expect_stub 0 skipped_on_darwin Darwin no \
  "latency step: skipped on Darwin: the wall-clock bounds are calibrated on the Linux CI runner" -- go test -parallel=1 ./pkg/
expect_stub 0 linux_runs Linux yes -- go test -parallel=1 -v ./pkg/
exit "$failed"
