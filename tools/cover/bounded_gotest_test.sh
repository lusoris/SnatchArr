#!/bin/sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Planted cases for bounded_gotest.sh. Valid bounds up to 30m (1800s) invoke `go test` with the
# exact argument list; missing, zero, negative, non-decimal-safe, malformed or >30m bounds, any
# repeated timeout flag on the command line (including -test.timeout after -args) or in GOFLAGS,
# and -C without DIR exit 2 without starting `go test`; real `go` passes green and fails red.
#
#   tools/cover/bounded_gotest_test.sh
#
# Exit status: 0 every case behaved as recorded, 1 otherwise.
set -eu

HERE=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
failed=0

stub_bin="$tmp/bin"
marker="$tmp/go_test_started"
mkdir -p "$stub_bin"

cat >"$stub_bin/go" <<'EOF'
#!/bin/sh
set -eu
if [ "$#" -ge 2 ] && [ "$1" = "-C" ]; then
  if [ "$#" -ge 4 ] && [ "$3" = "env" ] && [ "$4" = "GOFLAGS" ]; then
    if [ "${STUB_GO_ENV_RC:-0}" -ne 0 ]; then
      exit "${STUB_GO_ENV_RC}"
    fi
    printf '%s\n' "${STUB_GOFLAGS:-}"
    exit 0
  fi
elif [ "$#" -ge 2 ] && [ "$1" = "env" ] && [ "$2" = "GOFLAGS" ]; then
  if [ "${STUB_GO_ENV_RC:-0}" -ne 0 ]; then
    exit "${STUB_GO_ENV_RC}"
  fi
  printf '%s\n' "${STUB_GOFLAGS:-}"
  exit 0
fi
: >"${STUB_MARKER:?}"
printf '%s\n' "$@"
exit "${STUB_GO_TEST_RC:-0}"
EOF
chmod +x "$stub_bin/go"

nl='
'

# join_lines ARG...: print each ARG on its own line (no trailing newline stripped by $()).
join_lines() {
  first=1
  for item in "$@"; do
    if [ "$first" -eq 1 ]; then
      printf '%s' "$item"
      first=0
    else
      printf '\n%s' "$item"
    fi
  done
}

# expect_pass NAME GOFLAGS WANT -- ARG...: stub `go test` runs, exits 0, and receives WANT lines.
expect_pass() {
  name=$1
  stub_flags=$2
  want_out=$3
  shift 4
  rm -f "$marker"
  got=0
  out=$(
    PATH="$stub_bin:$PATH" \
    STUB_MARKER="$marker" \
    STUB_GOFLAGS="$stub_flags" \
    STUB_GO_ENV_RC=0 \
    STUB_GO_TEST_RC=0 \
    sh "$HERE/bounded_gotest.sh" "$@" 2>&1
  ) || got=$?
  if [ "$got" -ne 0 ]; then
    printf 'FAIL %s: exit %s, want 0\n  %s\n' "$name" "$got" "$out" >&2
    failed=1
    return 0
  fi
  if [ ! -f "$marker" ]; then
    printf 'FAIL %s: stub go test did not run\n' "$name" >&2
    failed=1
    return 0
  fi
  if [ "$out" != "$want_out" ]; then
    printf 'FAIL %s: argv mismatch\n--- got ---\n%s\n--- want ---\n%s\n' "$name" "$out" "$want_out" >&2
    failed=1
    return 0
  fi
  printf 'ok   %s: exit 0\n' "$name"
}

# expect_refuse NAME GOFLAGS NEEDLE1 NEEDLE2 -- ARG...: exits 2 with both needles; no `go test`.
expect_refuse() {
  name=$1
  stub_flags=$2
  n1=$3
  n2=$4
  shift 5
  rm -f "$marker"
  got=0
  out=$(
    PATH="$stub_bin:$PATH" \
    STUB_MARKER="$marker" \
    STUB_GOFLAGS="$stub_flags" \
    STUB_GO_ENV_RC=0 \
    STUB_GO_TEST_RC=0 \
    sh "$HERE/bounded_gotest.sh" "$@" 2>&1
  ) || got=$?
  if [ "$got" -ne 2 ]; then
    printf 'FAIL %s: exit %s, want 2\n  %s\n' "$name" "$got" "$out" >&2
    failed=1
    return 0
  fi
  if [ -e "$marker" ]; then
    printf 'FAIL %s: refused call started go test\n' "$name" >&2
    failed=1
    return 0
  fi
  for needle in "$n1" "$n2"; do
    if [ -n "$needle" ]; then
      case "$out" in
        *"$needle"*) ;;
        *)
          printf 'FAIL %s: stderr lacks "%s"\n  %s\n' "$name" "$needle" "$out" >&2
          failed=1
          return 0
          ;;
      esac
    fi
  done
  printf 'ok   %s: exit 2\n' "$name"
}

# expect_status NAME WANT ENV_RC TEST_RC WANT_MARKER -- ARG...: verify exit propagation.
expect_status() {
  name=$1
  want=$2
  env_rc=$3
  test_rc=$4
  want_marker=$5
  shift 6
  rm -f "$marker"
  got=0
  out=$(
    PATH="$stub_bin:$PATH" \
    STUB_MARKER="$marker" \
    STUB_GOFLAGS="" \
    STUB_GO_ENV_RC="$env_rc" \
    STUB_GO_TEST_RC="$test_rc" \
    sh "$HERE/bounded_gotest.sh" "$@" 2>&1
  ) || got=$?
  if [ "$got" -ne "$want" ]; then
    printf 'FAIL %s: exit %s, want %s\n  %s\n' "$name" "$got" "$want" "$out" >&2
    failed=1
    return 0
  fi
  if [ "$want_marker" -eq 1 ] && [ ! -f "$marker" ]; then
    printf 'FAIL %s: expected go test to run\n' "$name" >&2
    failed=1
    return 0
  fi
  if [ "$want_marker" -eq 0 ] && [ -e "$marker" ]; then
    printf 'FAIL %s: go test must not run when go env fails\n' "$name" >&2
    failed=1
    return 0
  fi
  printf 'ok   %s: exit %s\n' "$name" "$got"
}

# expect_real WANT NAME DIR NEEDLE...: run real `go` in testdata/DIR and check status + output.
expect_real() {
  want=$1
  name=$2
  dir=$3
  shift 3
  got=0
  out=$(
    cd "$HERE/testdata/$dir" &&
      GOWORK=off GOFLAGS=-mod=mod sh "$HERE/bounded_gotest.sh" 30s -count=1 ./... 2>&1
  ) || got=$?
  if [ "$got" -ne "$want" ]; then
    printf 'FAIL %s: exit %s, want %s\n  %s\n' "$name" "$got" "$want" "$out" >&2
    failed=1
    return 0
  fi
  for needle in "$@"; do
    case "$out" in
      *"$needle"*) ;;
      *)
        printf 'FAIL %s: output lacks "%s"\n  %s\n' "$name" "$needle" "$out" >&2
        failed=1
        return 0
        ;;
    esac
  done
  printf 'ok   %s: exit %s\n' "$name" "$got"
}

# 1. Passing bounds and octal-safe leading zeros.
expect_pass pass_120s "" "test${nl}-timeout=120s${nl}./..." -- 120s ./...
expect_pass pass_30m "" "test${nl}-timeout=30m${nl}./..." -- 30m ./...
expect_pass pass_1800s "" "test${nl}-timeout=1800s${nl}./..." -- 1800s ./...
expect_pass pass_1s "" "test${nl}-timeout=1s${nl}./..." -- 1s ./...
expect_pass pass_08m "" "test${nl}-timeout=08m${nl}./..." -- 08m ./...
expect_pass pass_010m "" "test${nl}-timeout=010m${nl}./..." -- 010m ./...
expect_pass pass_030m "" "test${nl}-timeout=030m${nl}./..." -- 030m ./...
expect_pass pass_001800s "" "test${nl}-timeout=001800s${nl}./..." -- 001800s ./...

# 2. Refused timeout forms (value + bound named, go test never started).
expect_refuse refuse_no_args "" "usage:" "1800s" --
expect_refuse refuse_empty "" "''" "1800s" -- "" ./...
expect_refuse refuse_0s "" "'0s'" "1800s" -- 0s ./...
expect_refuse refuse_00m "" "'00m'" "1800s" -- 00m ./...
expect_refuse refuse_000000s "" "'000000s'" "1800s" -- 000000s ./...
expect_refuse refuse_31m "" "'31m'" "1800s" -- 31m ./...
expect_refuse refuse_031m "" "'031m'" "1800s" -- 031m ./...
expect_refuse refuse_1801s "" "'1801s'" "1800s" -- 1801s ./...
expect_refuse refuse_no_unit "" "'10'" "1800s" -- 10 ./...
expect_refuse refuse_1h "" "'1h'" "1800s" -- 1h ./...
expect_refuse refuse_compound "" "'1m30s'" "1800s" -- 1m30s ./...
expect_refuse refuse_neg "" "'-5s'" "1800s" -- -5s ./...
expect_refuse refuse_plus "" "'+5s'" "1800s" -- +5s ./...
expect_refuse refuse_ms "" "'500ms'" "1800s" -- 500ms ./...
expect_refuse refuse_unit_s "" "'s'" "1800s" -- s ./...
expect_refuse refuse_unit_m "" "'m'" "1800s" -- m ./...
expect_refuse refuse_7digits "" "'1000000s'" "1800s" -- 1000000s ./...
expect_refuse refuse_7digits_zeros "" "'0000010s'" "1800s" -- 0000010s ./...

# 3. Repeated timeout spellings before and after -args / --args.
expect_refuse repeat_timeout "" "-timeout" "" -- 10m -timeout 5m ./...
expect_refuse repeat_timeout_eq "" "-timeout=5m" "" -- 10m -timeout=5m ./...
expect_refuse repeat_dd_timeout "" "--timeout" "" -- 10m --timeout 5m ./...
expect_refuse repeat_dd_timeout_eq "" "--timeout=5m" "" -- 10m --timeout=5m ./...
expect_refuse repeat_test_timeout "" "-test.timeout" "" -- 10m -test.timeout 5m ./...
expect_refuse repeat_test_timeout_eq "" "-test.timeout=5m" "" -- 10m -test.timeout=5m ./...
expect_refuse repeat_dd_test_timeout "" "--test.timeout" "" -- 10m --test.timeout 5m ./...
expect_refuse repeat_dd_test_timeout_eq "" "--test.timeout=5m" "" -- 10m --test.timeout=5m ./...
expect_refuse repeat_after_run_val "" "-timeout" "" -- 10m -run -timeout ./...
expect_refuse repeat_run_consumes_args "" "-timeout=5m" "" -- 10m -run -args -timeout=5m ./...

expect_pass after_args_custom_timeout "" \
  "$(join_lines test -timeout=10m ./... -args -timeout=5s --timeout 5s)" -- \
  10m ./... -args -timeout=5s --timeout 5s
expect_pass after_dd_args_custom_timeout "" \
  "$(join_lines test -timeout=10m ./... --args -timeout=5s)" -- \
  10m ./... --args -timeout=5s

expect_refuse after_args_test_timeout "" "-test.timeout" "" -- 10m ./... -args -test.timeout 5s
expect_refuse after_args_test_timeout_eq "" "-test.timeout=5s" "" -- 10m ./... -args -test.timeout=5s
expect_refuse after_args_dd_test_timeout "" "--test.timeout" "" -- 10m ./... -args --test.timeout 5s
expect_refuse after_args_dd_test_timeout_eq "" "--test.timeout=5s" "" -- 10m ./... -args --test.timeout=5s
expect_refuse after_dd_args_test_timeout "" "-test.timeout" "" -- 10m ./... --args -test.timeout 5s
expect_refuse after_dd_args_test_timeout_eq "" "-test.timeout=5s" "" -- 10m ./... --args -test.timeout=5s
expect_refuse after_dd_args_dd_test_timeout_eq "" "--test.timeout=5s" "" -- 10m ./... --args --test.timeout=5s

# 4. GOFLAGS handling and `go env` failure propagation.
expect_refuse goflags_timeout "-timeout=45m" "-timeout=45m" "GOFLAGS" -- 10m ./...
expect_refuse goflags_multi_timeout "-p=4 --timeout=45m" "--timeout=45m" "GOFLAGS" -- 10m ./...
expect_refuse goflags_test_timeout "-test.timeout=45m" "-test.timeout=45m" "GOFLAGS" -- 10m ./...
expect_refuse goflags_dd_test_timeout "--test.timeout=45m" "--test.timeout=45m" "GOFLAGS" -- 10m ./...
expect_refuse goflags_bare_timeout "-timeout" "-timeout" "GOFLAGS" -- 10m ./...
expect_refuse goflags_single_quoted "'-timeout=45m'" "-timeout=45m" "GOFLAGS" -- 10m ./...
expect_refuse goflags_double_quoted '"-timeout=45m"' "-timeout=45m" "GOFLAGS" -- 10m ./...
expect_pass goflags_p4 "-p=4" "test${nl}-timeout=10m${nl}./..." -- 10m ./...
expect_pass goflags_quoted_ldflags '"-ldflags=-s -w" -p=4' "test${nl}-timeout=10m${nl}./..." -- 10m ./...
expect_status go_env_fails 3 3 0 0 -- 10m ./...

# 5. -C DIR placement and missing DIR refusal.
expect_pass chdir_before_test "" \
  "$(join_lines -C api test -timeout=10m -parallel=1 ./internal/workergrpc/)" -- \
  10m -C api -parallel=1 ./internal/workergrpc/
expect_refuse chdir_missing_dir "" "-C" "directory" -- 10m -C
expect_refuse chdir_empty_dir "" "-C" "directory" -- 10m -C ""
expect_refuse chdir_late "" "-C" "TIMEOUT" -- 10m -v -C api ./...

# 6. Arguments with spaces and with `$$` / `$` kept intact as single arguments.
dollar='$'
dollar_arg="arg${dollar}${dollar}with${dollar}dollar"
expect_pass preserve_space_and_dollars "" \
  "$(join_lines test -timeout=10m '-run=Test With Space' "$dollar_arg" ./...)" -- \
  10m '-run=Test With Space' "$dollar_arg" ./...

# 7. Exit status of `go test` handed on.
expect_status gotest_exit_1 1 0 1 1 -- 10m ./...
expect_status gotest_exit_5 5 0 5 1 -- 10m ./...

# 8. Real `go` over testdata/green (including -C) and testdata/red.
expect_real 0 real_green green "ok"
expect_real 1 real_red red "--- FAIL: TestPlantedRed" "planted failure: this line must reach the gate log"

got_c=0
out_c=$(GOWORK=off GOFLAGS=-mod=mod sh "$HERE/bounded_gotest.sh" 30s -C "$HERE/testdata/green" -count=1 ./... 2>&1) || got_c=$?
if [ "$got_c" -ne 0 ]; then
  printf 'FAIL real_green_chdir: exit %s, want 0\n  %s\n' "$got_c" "$out_c" >&2
  failed=1
else
  printf 'ok   real_green_chdir: exit 0\n'
fi

exit "$failed"
