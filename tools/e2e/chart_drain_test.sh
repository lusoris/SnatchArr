#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Unit tests for tools/e2e/chart_drain.sh: empty listing, failed listing with empty stdout,
# second-poll drain, per-call --request-timeout bounds, and timeout shrinking under DRAIN_SECS.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
drain_lib="${CHART_DRAIN_SH:-$script_dir/chart_drain.sh}"
label="chart-install"
ns="snatcharr-test"
release="snatcharr"

# fail prints a prefixed message to stderr and exits 1, matching chart_install.sh via live_lib.sh.
fail() {
    echo "${label:?set label before sourcing live_lib.sh}: $*" >&2
    exit 1
}
export -f fail

# shellcheck source=tools/e2e/chart_drain.sh
. "$drain_lib"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/bin"

cat >"$work/bin/kubectl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"${STUB_WORK:?}/kubectl.log"
for arg in "$@"; do
    case "$arg" in
    scale)
        exit 0
        ;;
    get)
        n=$(($(cat "$STUB_WORK/get_count") + 1))
        printf '%s\n' "$n" >"$STUB_WORK/get_count"
        case "${STUB_MODE:?}" in
        empty)
            exit 0
            ;;
        fail)
            echo "Error from server: apiserver unavailable" >&2
            exit 1
            ;;
        pods-then-empty)
            if [ "$n" -eq 1 ]; then
                echo "pod/snatcharr-api-0"
            fi
            exit 0
            ;;
        *)
            echo "unknown STUB_MODE: $STUB_MODE" >&2
            exit 2
            ;;
        esac
        ;;
    esac
done
echo "unexpected kubectl args: $*" >&2
exit 2
EOF
chmod +x "$work/bin/kubectl"
export PATH="$work/bin:$PATH"
export STUB_WORK="$work"

failed=0

# reset_stub clears the logged kubectl invocations and resets the pod-listing counter.
reset_stub() {
    : >"$work/kubectl.log"
    echo 0 >"$work/get_count"
}

# run_drained MODE [DRAIN_OVERRIDE] runs drained in a fresh strict shell with STUB_MODE=MODE.
run_drained() {
    local mode=$1 drain_override=${2:-}
    reset_stub
    STUB_MODE="$mode" DRAIN_SECS_OVERRIDE="$drain_override" bash -c '
        set -euo pipefail
        label=$1 ns=$2 release=$3
        if [ -n "${DRAIN_SECS_OVERRIDE:-}" ]; then
            DRAIN_SECS="$DRAIN_SECS_OVERRIDE"
        fi
        . "$4"
        drained
    ' _ "$label" "$ns" "$release" "$drain_lib"
}

# check_timeouts MAX_SECS [WANT_SHRUNK] verifies every logged kubectl call carries
# --request-timeout=<n>s with n in 1..MAX_SECS, and when WANT_SHRUNK=1 that a value is < MAX_SECS.
check_timeouts() {
    local max_secs=$1 want_shrunk=${2:-0} line tok val saw_line=0 saw_shrunk=0 found
    while IFS= read -r line; do
        saw_line=1
        found=""
        for tok in $line; do
            case "$tok" in
            --request-timeout=*)
                found=${tok#--request-timeout=}
                ;;
            esac
        done
        if [[ ! "$found" =~ ^([0-9]+)s$ ]]; then
            echo "missing or malformed --request-timeout in: $line" >&2
            return 1
        fi
        val=${BASH_REMATCH[1]}
        if ((val < 1 || val > max_secs)); then
            echo "--request-timeout=${val}s outside 1..${max_secs} in: $line" >&2
            return 1
        fi
        if ((val < max_secs)); then
            saw_shrunk=1
        fi
    done <"$work/kubectl.log"
    if ((saw_line == 0)); then
        echo "no kubectl calls logged" >&2
        return 1
    fi
    if ((want_shrunk == 1 && saw_shrunk == 0)); then
        echo "no logged --request-timeout shrank below ${max_secs}s" >&2
        return 1
    fi
    return 0
}

# Case 1: drain-empty-listing
status=0
out=$(run_drained empty 2>&1) || status=$?
if [ "$status" -eq 0 ] && [ "$(cat "$work/get_count")" -eq 1 ]; then
    echo "ok drain-empty-listing"
else
    echo "FAIL drain-empty-listing: status $status, gets $(cat "$work/get_count"), out '$out'" >&2
    failed=1
fi

# Case 2: drain-failed-listing
status=0
out=$(run_drained fail 3 2>&1) || status=$?
if [ "$status" -ne 0 ] && [[ "$out" == *"apiserver unavailable"* ]]; then
    echo "ok drain-failed-listing"
else
    echo "FAIL drain-failed-listing: status $status, out '$out'" >&2
    failed=1
fi

# Case 3: drain-pods-then-empty
status=0
out=$(run_drained pods-then-empty 2>&1) || status=$?
if [ "$status" -eq 0 ] && [ "$(cat "$work/get_count")" -eq 2 ]; then
    echo "ok drain-pods-then-empty"
else
    echo "FAIL drain-pods-then-empty: status $status, gets $(cat "$work/get_count"), out '$out'" >&2
    failed=1
fi

# Case 4: drain-request-timeout
status=0
out=$(run_drained pods-then-empty 2>&1) || status=$?
if [ "$status" -eq 0 ] && check_timeouts 30 0; then
    echo "ok drain-request-timeout"
else
    echo "FAIL drain-request-timeout: status $status, out '$out'" >&2
    failed=1
fi

# Case 5: drain-timeout-shrinks
status=0
out=$(run_drained pods-then-empty 5 2>&1) || status=$?
if [ "$status" -eq 0 ] && check_timeouts 5 1; then
    echo "ok drain-timeout-shrinks"
else
    echo "FAIL drain-timeout-shrinks: status $status, out '$out'" >&2
    failed=1
fi

if [ "$failed" -ne 0 ]; then
    exit 1
fi
echo "chart_drain: all cases passed"
