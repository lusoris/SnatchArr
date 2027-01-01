#!/bin/sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Planted cases for gotest.sh. A planted red go test must fail the wrapper and show its name
# and its message; a green one must pass with no output; a bad call is a usage error.
#
#   tools/cover/gotest_test.sh
#
# Exit status: 0 every case behaved as recorded, 1 otherwise.
set -eu

HERE="$(cd "$(dirname "$0")" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
failed=0

# expect WANT NAME DIR NEEDLE...: gotest.sh over go test in DIR exits WANT and prints every NEEDLE
# (no NEEDLE: prints nothing).
expect() {
  want="$1"
  name="$2"
  dir="$3"
  shift 3
  got=0
  out=$(cd "$HERE/testdata/$dir" && GOWORK=off GOFLAGS=-mod=mod sh "$HERE/gotest.sh" "$tmp/$name.log" -- go test -count=1 ./... 2>&1) || got=$?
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

expect 1 planted_red red "--- FAIL: TestPlantedRed" "planted failure: this line must reach the gate log"
expect 0 green green

got=0
sh "$HERE/gotest.sh" "$tmp/usage.log" go test >/dev/null 2>&1 || got=$?
if [ "$got" -ne 2 ]; then
  echo "FAIL usage: exit $got, want 2" >&2
  failed=1
else
  echo "ok   usage: exit $got"
fi
# Inspect the expanded coverage recipe without starting the PostgreSQL fleet.
check_jobs() {
  want="$1"
  shift
  (unset API_TEST_PARALLEL; env MAKEFLAGS='' "$@" make -C "$HERE/../.." --no-print-directory -n api-cover) > "$tmp/recipe"
  if ! grep -Fq -- "gotest.sh tmp/cover-test.log -- go test -p=$want " "$tmp/recipe"; then
    echo "FAIL api-cover: missing package limit $want" >&2
    failed=1
  fi
}
check_jobs 1 GOMAXPROCS=1
check_jobs 16 GOMAXPROCS=32
check_jobs 3 GOMAXPROCS=8 API_TEST_PARALLEL=3

# check_parallel runs test_parallel.sh with a controlled nproc stub and checks stdout.
check_parallel() {
  want="$1"
  name="$2"
  shift 2
  got=0
  out=$(unset GOMAXPROCS; env PATH="$tmp/bin:$PATH" "$@" sh "$HERE/test_parallel.sh" 2>"$tmp/$name.err") || got=$?
  if [ "$got" -ne 0 ] || [ "$out" != "$want" ]; then
    echo "FAIL $name: exit $got, output '$out', want '$want'" >&2
    failed=1
  else
    echo "ok   $name: $out"
  fi
}

mkdir -p "$tmp/bin"
cat > "$tmp/bin/nproc" <<'EOF'
#!/bin/sh
if [ "${OMP_NUM_THREADS+x}" = x ] || [ "${OMP_THREAD_LIMIT+x}" = x ]; then
  printf '%s\n' 64
else
  printf '%s\n' 4
fi
EOF
chmod +x "$tmp/bin/nproc"
check_parallel 4 omp-threads OMP_NUM_THREADS=64
check_parallel 4 omp-limit OMP_THREAD_LIMIT=64
for value in 1 15 16 17 99999999999999999999; do
  want="$value"
  [ "${#value}" -le 2 ] && [ "$value" -le 16 ] || want=16
  check_parallel "$want" "gomax-$value" "GOMAXPROCS=$value"
done
for value in unset empty zero negative alpha mixed leading-zero; do
  case "$value" in
    unset) check_parallel 4 "gomax-$value" ;;
    empty) check_parallel 4 "gomax-$value" "GOMAXPROCS=" ;;
    zero) check_parallel 4 "gomax-$value" "GOMAXPROCS=0" ;;
    negative) check_parallel 4 "gomax-$value" "GOMAXPROCS=-1" ;;
    alpha) check_parallel 4 "gomax-$value" "GOMAXPROCS=abc" ;;
    mixed) check_parallel 4 "gomax-$value" "GOMAXPROCS=4x" ;;
    leading-zero) check_parallel 4 "gomax-$value" "GOMAXPROCS=04" ;;
  esac
done
cat > "$tmp/bin/nproc" <<'EOF'
#!/bin/sh
printf '%s\n' 32
EOF
check_parallel 16 nproc-cap

# write_stub writes a command stub that prints VALUE and exits STATUS.
write_stub() {
  stub_path="$1"
  stub_value="$2"
  stub_status="$3"
  stub_key="${4-}"
  cat > "$stub_path" <<EOF
#!/bin/sh
if [ -n '$stub_key' ] && [ "\${1-}" != '$stub_key' ]; then
  exit 1
fi
printf '%s\\n' '$stub_value'
exit '$stub_status'
EOF
  chmod +x "$stub_path"
}

# check_fallback runs status-controlled nproc and getconf stubs.
check_fallback() {
  want="$1"
  name="$2"
  nproc_value="$3"
  nproc_status="$4"
  getconf_value="$5"
  getconf_status="$6"
  mkdir -p "$tmp/$name"
  write_stub "$tmp/$name/nproc" "$nproc_value" "$nproc_status"
  write_stub "$tmp/$name/getconf" "$getconf_value" "$getconf_status" _NPROCESSORS_ONLN
  got=0
  out=$(unset GOMAXPROCS; PATH="$tmp/$name:$PATH" sh "$HERE/test_parallel.sh" 2>"$tmp/$name.err") || got=$?
  if [ "$got" -ne 0 ] || [ "$out" != "$want" ]; then
    echo "FAIL $name: exit $got, output '$out', want '$want'" >&2
    failed=1
  else
    echo "ok   $name: $out"
  fi
}
check_fallback 6 getconf-fallback 9 1 6 0
check_fallback 1 cpu-fallback-failure 9 1 invalid 0
check_fallback 1 cpu-fallback-status 9 1 9 1
for name in cpu-fallback-failure cpu-fallback-status; do
  if ! grep -Fq 'CPU count unavailable' "$tmp/$name.err"; then
    echo "FAIL $name: missing stderr diagnostic" >&2
    failed=1
  fi
done

# The api-verify shared test recipe uses the same package limit.
if ! grep -Fq "env GOFLAGS=\"\$\$(go env GOFLAGS) -p=\$(API_TEST_PARALLEL)\"" "$HERE/../../Makefile"; then
  echo 'FAIL api-verify-race: missing shared test parallelism' >&2
  failed=1
else
  echo 'ok   api-verify-race: shared test parallelism'
fi

# The unset GOMAXPROCS make expansion uses the same nproc fallback as the script.
cat > "$tmp/bin/nproc" <<'EOF'
#!/bin/sh
printf '%s\n' 4
EOF
(unset GOMAXPROCS API_TEST_PARALLEL; env MAKEFLAGS='' PATH="$tmp/bin:$PATH" make -C "$HERE/../.." --no-print-directory -n api-cover) > "$tmp/default-recipe"
if ! grep -Fq -- 'gotest.sh tmp/cover-test.log -- go test -p=4 ' "$tmp/default-recipe"; then
  echo 'FAIL api-cover-default: missing package limit 4' >&2
  failed=1
else
  echo 'ok   api-cover-default: 4'
fi
exit "$failed"
