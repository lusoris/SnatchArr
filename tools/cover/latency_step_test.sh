#!/bin/sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Planted cases for latency_step.sh. A skipped or missing latency test must fail the step and be
# named; two passes must be silent; a failing command keeps its status; a bad call is a usage error;
# go test without an effective -parallel=1, with -args, -exec, -toolexec, an unknown flag or a late
# positional argument, and any go command with an option other than -C before the subcommand, is
# refused unrun; off Linux the step skips unrun. Stub go and uname commands in the temp folder stand
# in for the real ones.
#
#   tools/cover/latency_step_test.sh
#
# Exit status: 0 every case behaved as recorded, 1 otherwise.
set -eu

if ! command -v timeout >/dev/null 2>&1; then
  printf '%s\n' 'latency_step_test: skipped: timeout(1) not found; the fixtures need a deadline (HISS-02)' >&2
  exit 0
fi

HERE="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=tools/ci/test_lib.sh
. "$HERE/../ci/test_lib.sh"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
failed=0
# Values from the caller's environment must not reach the cases.
unset LATENCY_STEP_TIMEOUT STUB_UNAME_SLEEP STUB_GO_SLEEP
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

# run_step ARG...: bound each fixture independently of the step's own deadlines.
run_step() {
  got=0
  out=$(timeout -k 5 15 sh "$HERE/latency_step.sh" "$@" 2>&1) || got=$?
}

# check WANT NAME GOT OUT NEEDLE...: compare status and output (silent if no NEEDLE).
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

# Keep only the tools needed to enter the harness; timeout must be absent from this PATH.
if [ "${LATENCY_STEP_SKIP_FIXTURE:-}" != 1 ]; then
  no_timeout="$tmp/no-timeout"
  mkdir -p "$no_timeout"
  for tool in sh mkdir chmod printf rm mktemp dirname; do
    search=$PATH:
    while [ -n "$search" ]; do
      base=${search%%:*}
      search=${search#*:}
      [ -n "$base" ] || base=.
      if [ -x "$base/$tool" ] && [ ! -d "$base/$tool" ]; then
        ln -s "$(cd "$base" && pwd)/$tool" "$no_timeout/$tool"
        break
      fi
    done
    if [ ! -e "$no_timeout/$tool" ]; then
      echo "FAIL timeout_missing: cannot isolate $tool" >&2
      failed=1
    fi
  done
  got=0
  timeout_bin="$(abs_command timeout)"
  out=$(PATH="$no_timeout" LATENCY_STEP_SKIP_FIXTURE=1 "$timeout_bin" -k 5 15 sh "$0" 2>&1) || got=$?
  check 0 timeout_missing "$got" "$out" \
    'latency_step_test: skipped: timeout(1) not found; the fixtures need a deadline (HISS-02)'
fi

# expect WANT NAME OUTPUT NEEDLE...: check the step over a command printing OUTPUT.
expect() {
  want="$1"
  name="$2"
  output="$3"
  shift 3
  run_step "$tmp/$name.log" -- printf '%s\n' "$output"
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

run_step "$tmp/fail.log" -- sh -c 'exit 3'
check 3 command_fails "$got" "$out" "test command failed (exit 3)"

# Status 137 is any SIGKILL, so the message must not claim that the deadline caused it.
run_step "$tmp/killed.log" -- sh -c "exit 137"
check 137 command_killed "$got" "$out" \
  "gotest.sh was killed: by the 1800 second deadline or by another SIGKILL"

run_step "$tmp/usage.log" go test
check 2 usage "$got" "$out" "usage: latency_step.sh"

# stubs OS: a folder with uname printing OS and go printing both PASS lines and leaving a marker.
stubs() {
  dir="$tmp/stub-$1"
  mkdir -p "$dir"
  cat >"$dir/uname" <<EOF
#!/bin/sh
if [ -n "\${STUB_UNAME_SLEEP:-}" ]; then sleep "\$STUB_UNAME_SLEEP"; fi
printf '%s' "$1"
EOF
  cat >"$dir/go" <<EOF
#!/bin/sh
: >"$tmp/ran"
if [ -n "\${STUB_GO_SLEEP:-}" ]; then sleep "\$STUB_GO_SLEEP"; fi
printf '%s\n' "$pass1" "$pass2"
EOF
  chmod +x "$dir/uname" "$dir/go"
  printf '%s' "$dir"
}

# expect_stub WANT NAME OS RAN NEEDLES -- COMMAND...: check status, output and whether go ran.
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
  old_path=$PATH
  PATH="$dir:$PATH"
  run_step "$tmp/$name.log" -- "$@"
  PATH=$old_path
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
refusal="go test needs -parallel=1"
expect_stub 2 parallel_overridden Linux no "$refusal" -- go test -parallel=1 -parallel=8 ./pkg/
expect_stub 0 double_dash_equals Linux yes -- go test --parallel=1 ./pkg/
expect_stub 0 double_dash_split Linux yes -- go test --parallel 1 ./pkg/
expect_stub 0 last_serial Linux yes -- go test -parallel=8 --parallel 1 ./pkg/
expect_stub 2 last_split Linux no "$refusal" -- go test -parallel=1 --parallel 8 ./pkg/
expect_stub 2 dir_equals_not_serial Linux no "$refusal" -- go -C=api test ./pkg/
expect_stub 2 long_dir_not_serial Linux no "$refusal" -- go --C api test ./pkg/
expect_stub 2 long_dir_equals_not_serial Linux no "$refusal" -- go --C=api test ./pkg/
# go drops a leading --, so both lines would run the tests at the default parallelism.
option_refusal="go -- before the subcommand is refused: only -C DIR may stand there"
expect_stub 2 terminator_before_test Linux no "$option_refusal" -- go -- test ./pkg/
expect_stub 2 terminator_after_dir Linux no "$option_refusal" -- go -C api -- test ./pkg/
expect_stub 0 other_subcommand Linux yes -- go version
args_refusal="is refused: test binary arguments could change -parallel"
expect_stub 2 after_args Linux no "go test -args $args_refusal" -- \
  go test -parallel=1 ./pkg/ -args -test.parallel=4
expect_stub 2 after_long_args Linux no "go test --args $args_refusal" -- \
  go test -parallel=1 ./pkg/ --args -test.parallel=4
# A package may register a Boolean -run: go test accepts the line and runs with parallelism 4.
expect_stub 2 after_args_custom_bool Linux no "go test -args $args_refusal" -- \
  go test -parallel=1 ./pkg/ -args -run -test.parallel=4
expect_stub 2 after_args_empty Linux no "go test -args $args_refusal" -- go test -parallel=1 ./pkg/ -args
# go starts the test binary through the -exec program, which can append -test.parallel=4; -toolexec
# wraps the linker that writes the binary.
exec_refusal="is refused: the program it names could change -parallel"
expect_stub 2 exec_equals Linux no "go test -exec=./wrap $exec_refusal" -- go test -parallel=1 -exec=./wrap ./pkg/
expect_stub 2 exec_split Linux no "go test --exec $exec_refusal" -- go test --exec ./wrap -parallel=1 ./pkg/
expect_stub 2 toolexec Linux no "go test -toolexec $exec_refusal" -- go test -toolexec ./wrap -parallel=1 ./pkg/
expect_stub 0 exec_as_run_value Linux yes -- go test -run -exec -parallel=1 ./pkg/
expect_stub 0 args_as_run_value Linux yes -- go test -run -args -parallel=1 ./pkg/
expect_stub 2 after_terminator Linux no "$refusal" -- go test -- -parallel=1
expect_stub 0 after_package Linux yes -- go test ./pkg/ -parallel=1
expect_stub 2 override_after_package Linux no "$refusal" -- go test -parallel=1 ./pkg/ -parallel=8
# A flag ends the package list; go passes the next argument that is no flag, and all after it, to
# the test binary, so the last -parallel below never takes effect.
late_refusal="is refused: it ends the flags go test reads"
expect_stub 2 late_argument Linux no "go test argument foo $late_refusal" -- \
  go test -parallel=4 ./pkg/ -v foo -parallel=1
expect_stub 2 late_argument_alias Linux no "go test argument foo $late_refusal" -- \
  go test -parallel=4 ./pkg/ -run X foo -test.parallel=1
expect_stub 0 two_packages Linux yes -- go test -v ./pkg/ ./other/ -run X -parallel=1
expect_stub 0 split_run Linux yes -- go test -count=1 -run X -parallel=1 ./pkg/
expect_stub 2 parallel_as_run_value Linux no "$refusal" -- go test -run -parallel=1 ./pkg/
expect_stub 0 before_terminator Linux yes -- go test -parallel=1 -- -parallel=8
expect_stub 2 unknown_flag Linux no "latency step: go test flag -nosuchflag is not known to this check" \
  -- go test -parallel=1 -nosuchflag ./pkg/
expect_stub 0 make_latency Linux yes \
  -- go -C api test -parallel=1 -count=1 -v -run '^(A|B)$' ./internal/workergrpc/
expect_stub 2 parallel_as_build_value Linux no "$refusal" -- go test --ldflags -parallel=1 ./pkg/
expect_stub 0 boolean_flags Linux yes -- go test -v=true -buildvcs -race -parallel=1 ./pkg/
expect_stub 0 terminator_as_value Linux yes -- go test --run -- ./pkg/ --parallel 1
expect_stub 2 test_alias_override Linux no "$refusal" -- go test -parallel=1 --test.parallel 8
expect_stub 0 test_alias_value Linux yes -- go test -test.run -parallel=8 -test.parallel=1
expect_stub 2 unknown_alias Linux no "latency step: go test flag --test.race=true is not known to this check" \
  -- go test -parallel=1 --test.race=true
expect_stub 2 missing_value Linux no "$refusal" -- go test -parallel=1 --parallel
expect_stub 2 empty_uname "" no "uname -s returned no output" -- go test -parallel=1 ./pkg/
# These are exported and unset by name: an assignment in front of a function call stays set after the
# call in some shells (bash 3.2 as sh, the macOS default) and would leak into the next cases.
export STUB_UNAME_SLEEP=12
expect_stub 124 uname_timeout Linux no \
  "uname -s timed out after 10 seconds" -- go test -parallel=1 ./pkg/
unset STUB_UNAME_SLEEP
export LATENCY_STEP_TIMEOUT=2 STUB_GO_SLEEP=4
expect_stub 124 go_timeout Linux yes \
  "gotest.sh timed out after 2 seconds" -- go test -parallel=1 ./pkg/
unset STUB_GO_SLEEP
export LATENCY_STEP_TIMEOUT=0
expect_stub 2 zero_timeout Linux no \
  "LATENCY_STEP_TIMEOUT" -- go test -parallel=1 ./pkg/
unset LATENCY_STEP_TIMEOUT
expect_stub 0 skipped_on_darwin Darwin no \
  "latency step: skipped on Darwin: the wall-clock bounds are calibrated on the Linux CI runner" -- go test -parallel=1 ./pkg/
expect_stub 0 linux_runs Linux yes -- go test -parallel=1 -v ./pkg/
exit "$failed"
