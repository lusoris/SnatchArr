#!/bin/sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Run the wall-clock latency tests alone and require that both of them passed. The tests skip
# under -race and under -cover, and a skip exits 0, so the exit status cannot tell a skip from a
# pass (issue 1297). The step checks the go test -v log for go test's own result line per test,
# "--- PASS: NAME (1.23s)" as a whole line. Both tests call t.Parallel, so a go test command
# that does not run them with -parallel=1 is refused: their wall-clock workloads must not overlap.
# The check reads the command line of a program named go, and there only go test. Among what it
# does not see: GOFLAGS, a go_GOOS_GOARCH_exec program on PATH, an external linker named in
# -ldflags, a parallelism that the test code sets itself, and any other program.
# Off Linux the step skips with its reason: the bounds are calibrated on the Linux CI runner.
# LATENCY_STEP_TIMEOUT sets the test command's deadline in seconds (default 1800).
#
#   tools/cover/latency_step.sh LOG -- go test -parallel=1 -v -run '^(TestA|TestB)$' ./pkg/
#
# Exit status: 0 when both tests passed or when skipped off Linux, the command's when it fails,
# 124 or 137 at a deadline, 1 when a test has no PASS line, 2 on a usage error, a bad
# LATENCY_STEP_TIMEOUT, no uname output or a go test command the step refuses.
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

# is_go_test COMMAND...: locate the test subcommand after an optional -C DIR or -C=DIR. No other
# option may stand there: go accepts "go -- test", and a form this check cannot read is refused.
is_go_test() {
  [ "${1##*/}" = go ] || return 1
  case "${2-}" in
  -C|--C) test_arg=4 ;;
  -C=*|--C=*) test_arg=3 ;;
  *) test_arg=2 ;;
  esac
  [ "$#" -ge "$test_arg" ] || return 1
  shift "$((test_arg - 1))"
  case "$1" in
  -*)
    echo "latency step: go $1 before the subcommand is refused: only -C DIR may stand there" >&2
    exit 2
    ;;
  esac
  [ "$1" = test ]
}

# classify_flag ARG: set flag_name and flag_kind, refusing flags of unknown arity.
classify_flag() {
  # Go 1.27.5, src/cmd/go/internal: test/testflag.go:32-81, work/build.go:312-374,
  # base/flag.go:56-79. See work/build.go:402 and test/test.go:569 for boolean overrides.
  flag_name=${1%%=*}
  flag_name=${flag_name#-}
  flag_name=${flag_name#-}
  case "$flag_name" in
  exec|toolexec)
    echo "latency step: go test $1 is refused: the program it names could change -parallel" >&2
    exit 2
    ;;
  a|asan|buildvcs|c|cover|json|linkshared|modcacherw|msan|n|race|trimpath|work|x)
    flag_kind=bool
    return 0
    ;;
  C|asmflags|buildmode|compiler|covermode|coverpkg|debug-actiongraph|debug-runtime-trace|\
  debug-trace|gccgoflags|gcflags|installsuffix|ldflags|mod|modfile|o|overlay|p|pgo|\
  pkgdir|tags|vet)
    flag_kind=value
    return 0
    ;;
  esac

  # Only flags forwarded to the test binary have test.* aliases (test/flagdefs.go:11-41).
  flag_name=${flag_name#test.}
  case "$flag_name" in
  artifacts|benchmem|failfast|fullpath|short|v) flag_kind=bool ;;
  bench|benchtime|blockprofile|blockprofilerate|count|coverprofile|cpu|cpuprofile|fuzz|\
  fuzzminimizetime|fuzztime|list|memprofile|memprofilerate|mutexprofile|mutexprofilefraction|\
  outputdir|parallel|run|shuffle|skip|timeout|trace) flag_kind=value ;;
  *)
    printf 'latency step: go test flag %s is not known to this check\n' "$1" >&2
    exit 2
    ;;
  esac
}

# serial COMMAND...: require the last -parallel flag to be 1. What follows -args goes to the test
# binary unread by go, and a package may register flags of its own there, so the arity of a flag
# after -args cannot be known here: the step refuses -args instead of reading past it. The same
# holds for an argument that is no flag once a flag has ended the package list: go passes it and
# all that follows to the test binary (Go 1.27.5, test/testflag.go, testFlags).
serial() {
  shift "$test_arg"
  parallel=
  packages=before
  while [ "$#" -gt 0 ]; do
    arg=$1
    shift
    case "$arg" in
    -args|--args)
      echo "latency step: go test $arg is refused: test binary arguments could change -parallel" >&2
      exit 2
      ;;
    --) break ;;
    -?*) classify_flag "$arg" ;;
    *)
      if [ "$packages" = ended ]; then
        echo "latency step: go test argument $arg is refused: it ends the flags go test reads" >&2
        exit 2
      fi
      packages=open
      continue
      ;;
    esac
    [ "$packages" = before ] || packages=ended
    [ "$flag_kind" = bool ] && continue
    # A split value is consumed even when it looks like a flag (cmdflag/flag.go:92-111).
    case "$arg" in
    *=*) value=${arg#*=} ;;
    *)
      [ "$#" -gt 0 ] || return 1
      value=$1
      shift
      ;;
    esac
    if [ "$flag_name" = parallel ]; then
      parallel=$value
    fi
  done
  [ "$parallel" = 1 ]
}

# with_timeout SECONDS LABEL COMMAND...: report deadline expiry or a kill and preserve the exit status.
with_timeout() {
  seconds=$1
  label=$2
  shift 2
  rc=0
  timeout -k 5 "$seconds" "$@" || rc=$?
  case "$rc" in
  124) echo "latency step: $label timed out after $seconds seconds" >&2 ;;
  137) echo "latency step: $label was killed: by the $seconds second deadline or by another SIGKILL" >&2 ;;
  esac
  return "$rc"
}

# platform: off Linux, timeout may be absent, so only uname may run unbounded.
platform() {
  if command -v timeout >/dev/null 2>&1; then
    with_timeout 10 "uname -s" uname -s
  else
    uname -s
  fi
}

if [ "$#" -lt 3 ] || [ "$2" != "--" ]; then
  usage_error
fi
log="$1"
shift 2

os=$(platform)
if [ -z "$os" ]; then
  echo "latency step: uname -s returned no output" >&2
  exit 2
fi
if [ "$os" != Linux ]; then
  echo "latency step: skipped on $os: the wall-clock bounds are calibrated on the Linux CI runner" >&2
  exit 0
fi
if is_go_test "$@" && ! serial "$@"; then
  echo "latency step: go test needs -parallel=1: both latency tests call t.Parallel and must not overlap" >&2
  exit 2
fi

limit=${LATENCY_STEP_TIMEOUT:-1800}
if ! [ "$limit" -gt 0 ] 2>/dev/null; then
  echo "latency step: LATENCY_STEP_TIMEOUT must be a positive number of seconds" >&2
  exit 2
fi
with_timeout "$limit" gotest.sh sh "$(dirname "$0")/gotest.sh" "$log" -- "$@"

missing=0
for name in $tests; do
  require_pass "$name" || missing=1
done
exit "$missing"
