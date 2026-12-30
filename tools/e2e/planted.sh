#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Runs an end-to-end script once per planted defect, then once clean. Each case
# "plant:message" sets the environment variable VAR to plant; the run must fail and print
# message, or the check proves nothing. The clean run must pass.
#
# Every run ends after PLANTED_SECONDS (default 600) and then fails with the tail of its output.
# A script that exits by itself and leaves a child holding the captured output pipe open keeps the
# run waiting until that child ends. A run that hung once took the whole CI job to its timeout with
# nothing in the log, since the output of a planted case is captured (main, 2026-10-18).
# PLANTED_GRACE (default 60 when unset; decimal 1 to 600, empty or anything else fails) sets the
# seconds after TERM before timeout escalates to KILL.
#
#   tools/e2e/planted.sh VAR script.sh "plant:message"...
set -euo pipefail

# in_decimal_range VALUE MIN [MAX]: true when VALUE is decimal digits from MIN to MAX.
in_decimal_range() {
    case "$1" in
    '' | *[!0123456789]*) return 1 ;;
    esac
    if [ "${#1}" -gt 9 ] || [ "$1" -lt "$2" ]; then
        return 1
    fi
    if [ "$#" -ge 3 ] && [ "$1" -gt "$3" ]; then
        return 1
    fi
    return 0
}

var=$1
script=$2
shift 2
seconds=${PLANTED_SECONDS:-600}
grace=${PLANTED_GRACE-60}
if ! in_decimal_range "$grace" 1 600; then
    echo "planted: PLANTED_GRACE must be decimal 1 to 600, got '$grace'" >&2
    exit 1
fi
[ "$#" -gt 0 ] || { echo "planted: no planted case for $script" >&2; exit 1; }
bounded_group_file=""

# bounded NAME COMMAND...: runs COMMAND for at most $seconds; a run past it fails as a hang.
# Both GNU and uutils timeout start a new process group and send TERM to the whole group at the
# bound, so the script's EXIT trap still cleans up. After $grace seconds GNU timeout sends KILL
# to the whole group, whereas uutils timeout sends KILL only to its direct child and returns
# once that child dies. A grandchild that ignores TERM would keep a captured pipe open, so
# bounded records timeout's PID (the process group ID) and sends KILL to the whole group before
# returning. If the direct child exits on TERM, timeout returns 124 and the group receives KILL
# immediately.
bounded() {
    local name=$1 status=0 group="" own_group=""
    shift
    bounded_group_file=$(mktemp)
    trap '[ -z "$bounded_group_file" ] || rm -f "$bounded_group_file"' EXIT
    # shellcheck disable=SC2016 # expanded by the inner bash, whose parent is timeout
    timeout --kill-after="$grace" "$seconds" \
        bash -c 'printf "%s\n" "$PPID" >"$1" && shift && exec "$@"' \
        planted "$bounded_group_file" "$@" || status=$?
    if [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; then
        if [ ! -r "$bounded_group_file" ] || ! group=$(cat "$bounded_group_file" 2>/dev/null) || [ -z "$group" ]; then
            echo "planted: unreadable or empty group file $bounded_group_file" >&2
        elif ! in_decimal_range "$group" 2; then
            echo "planted: invalid process group '$group' in $bounded_group_file" >&2
        else
            group=$((10#$group))
            if ! own_group=$(ps -o pgid= -p $$ 2>/dev/null); then
                echo "planted: cannot read own process group" >&2
            else
                own_group=${own_group//[[:space:]]/}
                if ! in_decimal_range "$own_group" 1; then
                    echo "planted: invalid own process group '$own_group'" >&2
                elif [ "$group" -eq "$((10#$own_group))" ]; then
                    echo "planted: refusing own process group $group" >&2
                elif ! kill -s KILL -- "-$group" 2>/dev/null; then
                    echo "planted: process group $group was already gone" >&2
                fi
            fi
        fi
        echo "planted: $name of $script did not end within ${seconds}s" >&2
    fi
    rm -f "$bounded_group_file"
    bounded_group_file=""
    return "$status"
}

# print_reasons prints each Python traceback from its Traceback header through its first
# unindented exception line; FAIL followed by space or tab and standalone FAIL;
# Go --- FAIL lines at any indentation and indented _test.go log lines; unindented .go:line:column
# errors, # package headers, and go.mod or go.work path diagnostics; and lowercase labels starting
# with a lowercase letter or digit, followed by lowercase letters, digits, spaces, hyphens, slashes,
# dots, or underscores. Issue 1198 adds the Go failure shapes hidden by the planted log tail.
print_reasons() {
    awk '
        /^Traceback / { tb = 1; print; next }
        tb && /^[ \t]/ { print; next }
        tb { tb = 0; print; next }
        /^[ \t]*--- FAIL: / { print; next }
        /^FAIL([ \t]|$)/ { print; next }
        /^[ \t]+[^[:space:]]+_test\.go:[0-9]+:[ \t]/ { print; next }
        /^[^[:space:]]+\.go:[0-9]+:[0-9]+:[ \t]/ { print; next }
        /^([^[:space:]]*\/)?go\.(mod|work):[0-9]+:[ \t]/ { print; next }
        /^# [^ ]/ { print; next }
        /^[a-z0-9][a-z0-9 ._\/-]*: / { print }
    '
}

for case in "$@"; do
    plant=${case%%:*}
    want=${case#*:}
    status=0
    out=$(bounded "case $plant" env "$var=$plant" bash "$script" 2>&1) || status=$?
    if [ "$status" -eq 0 ]; then
        echo "planted: case $plant passed; $script checks nothing" >&2
        exit 1
    fi
    if [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; then
        # Reason lines precede container logs; print them before the tail.
        printf '%s\n' "$out" | print_reasons >&2
        printf '%s\n' "$out" | tail -20 >&2
        exit 1
    fi
    case "$out" in
    *"$want"*) echo "ok   planted case $plant refused: $want" ;;
    *)
        # Reason lines precede container logs; print them before the tail.
        printf '%s\n' "$out" | print_reasons >&2
        printf '%s\n' "$out" | tail -20 >&2
        echo "planted: case $plant failed without '$want'" >&2
        exit 1
        ;;
    esac
done
bounded "clean run" bash "$script"
