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
printf '%s\n' "${NPROC_VALUE-4}"
EOF
chmod +x "$tmp/bin/nproc"
for value in 1 15 16 17 99999999999999999999; do
  want="$value"
  [ "${#value}" -le 2 ] && [ "$value" -le 16 ] || want=16
  check_parallel "$want" "gomax-$value" "GOMAXPROCS=$value"
done
for value in unset empty zero negative alpha mixed leading-zero; do
  case "$value" in
    unset) check_parallel 4 "gomax-$value" "NPROC_VALUE=4" ;;
    empty) check_parallel 4 "gomax-$value" "GOMAXPROCS=" "NPROC_VALUE=4" ;;
    zero) check_parallel 4 "gomax-$value" "GOMAXPROCS=0" "NPROC_VALUE=4" ;;
    negative) check_parallel 4 "gomax-$value" "GOMAXPROCS=-1" "NPROC_VALUE=4" ;;
    alpha) check_parallel 4 "gomax-$value" "GOMAXPROCS=abc" "NPROC_VALUE=4" ;;
    mixed) check_parallel 4 "gomax-$value" "GOMAXPROCS=4x" "NPROC_VALUE=4" ;;
    leading-zero) check_parallel 4 "gomax-$value" "GOMAXPROCS=04" "NPROC_VALUE=4" ;;
  esac
done
check_parallel 16 nproc-cap NPROC_VALUE=32

# check_fallback runs with a missing nproc stub and a selected getconf stub.
check_fallback() {
  want="$1"
  name="$2"
  getconf_value="$3"
  mkdir -p "$tmp/$name"
  cat > "$tmp/$name/nproc" <<'EOF'
#!/bin/sh
exit 127
EOF
  cat > "$tmp/$name/getconf" <<EOF
#!/bin/sh
printf '%s\\n' '$getconf_value'
EOF
  chmod +x "$tmp/$name/nproc" "$tmp/$name/getconf"
  got=0
  out=$(unset GOMAXPROCS; PATH="$tmp/$name:$PATH" sh "$HERE/test_parallel.sh" 2>"$tmp/$name.err") || got=$?
  if [ "$got" -ne 0 ] || [ "$out" != "$want" ]; then
    echo "FAIL $name: exit $got, output '$out', want '$want'" >&2
    failed=1
  else
    echo "ok   $name: $out"
  fi
}
check_fallback 6 getconf-fallback 6
check_fallback 1 cpu-fallback-failure invalid
if ! grep -Fq 'CPU count unavailable' "$tmp/cpu-fallback-failure.err"; then
  echo 'FAIL cpu-fallback-failure: missing stderr diagnostic' >&2
  failed=1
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
