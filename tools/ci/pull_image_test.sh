#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Check image pull arguments, deadline stub, retry outcomes and usage errors.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export PULL_IMAGE_TEST_WORK=$work
export PATH="$work:$PATH"

cat >"$work/timeout" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
if [[ ! "${1:-}" =~ ^[1-9][0-9]*$ ]]; then
    printf 'timeout stub: expected positive integer, got %s\n' "${1:-}" >&2
    exit 125
fi
printf '%s\n' "$1" >>"$PULL_IMAGE_TEST_WORK/timeouts"
shift
exec "$@"
STUB
chmod +x "$work/timeout"

cat >"$work/docker" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
work=$PULL_IMAGE_TEST_WORK
read -r count <"$work/count"
count=$((count + 1))
printf '%s\n' "$count" >"$work/count"
printf -v arguments ' %q' "$@"
printf '%s\n' "${arguments:1}" >>"$work/calls"
[ "$count" -eq "$PULL_IMAGE_TEST_SUCCEED_ON" ]
STUB
chmod +x "$work/docker"

failed=0
image=example.invalid/img:1
pull_call="pull --quiet $image"
two_calls="$pull_call"$'\n'"$pull_call"
one_timeout='120'
two_timeouts=$'120\n120'
usage='usage: pull_image.sh IMAGE'

# expect NAME STATUS CALLS TIMEOUTS SUCCEED_ON ERROR ARGS...: run the helper and check its result.
expect() {
    local name=$1 want_status=$2 want_calls=$3 want_timeouts=$4 succeed_on=$5 want_error=$6
    local status=0 calls timeouts reason=''
    shift 6
    printf '0\n' >"$work/count"
    : >"$work/calls"
    : >"$work/timeouts"
    (cd "$work" && PULL_TRIES=2 PULL_WAIT=0 PULL_IMAGE_TEST_SUCCEED_ON=$succeed_on \
        bash "$here/pull_image.sh" "$@") 2>"$work/stderr" || status=$?
    calls=$(cat "$work/calls")
    timeouts=$(cat "$work/timeouts")
    if [ "$status" -ne "$want_status" ]; then
        reason="status $status, want $want_status"
    elif [ "$calls" != "$want_calls" ]; then
        printf -v reason 'docker calls %q, want %q' "$calls" "$want_calls"
    elif [ "$timeouts" != "$want_timeouts" ]; then
        printf -v reason 'timeouts %q, want %q' "$timeouts" "$want_timeouts"
    elif [ -n "$want_error" ] && ! grep -Fq -- "$want_error" "$work/stderr"; then
        reason="stderr missing $want_error"
    fi
    if [ -z "$reason" ]; then
        printf 'ok   %s\n' "$name"
    else
        printf 'FAIL %s: %s\n' "$name" "$reason" >&2
        failed=1
    fi
}

# pulls-once: succeed on the first attempt with the expected docker arguments.
pulls_once() {
    expect pulls-once 0 "$pull_call" "$one_timeout" 1 '' "$image"
}

# fails-then-pulls: succeed on the last allowed attempt.
fails_then_pulls() {
    expect fails-then-pulls 0 "$two_calls" "$two_timeouts" 2 '' "$image"
}

# fails-every-try: report failure after two attempts.
fails_every_try() {
    expect fails-every-try 1 "$two_calls" "$two_timeouts" 0 'pull_retry: pull failed 2 times' "$image"
}

# no-argument: reject a missing image before calling docker.
no_argument() {
    expect no-argument 2 '' '' 1 "$usage"
}

# two-arguments: reject an extra argument before calling docker.
two_arguments() {
    expect two-arguments 2 '' '' 1 "$usage" "$image" extra
}

# empty-argument: reject an empty image before calling docker.
empty_argument() {
    expect empty-argument 2 '' '' 1 "$usage" ''
}

# timeout-stub-invalid: verify the timeout stub exits 125 on non-positive durations.
timeout_stub_invalid() {
    local status=0
    "$work/timeout" 0 true 2>/dev/null || status=$?
    if [ "$status" -eq 125 ]; then
        printf 'ok   timeout-stub-invalid\n'
    else
        printf 'FAIL timeout-stub-invalid: status %s, want 125\n' "$status" >&2
        failed=1
    fi
}

pulls_once
fails_then_pulls
fails_every_try
no_argument
two_arguments
empty_argument
timeout_stub_invalid
exit "$failed"
