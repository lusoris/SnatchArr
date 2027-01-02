#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Runs an end-to-end script once per planted defect, then once clean. Each case
# "plant:message" sets the environment variable VAR to plant; the run must fail and print
# message, or the check proves nothing. The clean run must pass.
#
# Every run ends after PLANTED_SECONDS (default 600 when unset or empty; decimal 1 to 86400, anything
# else fails) and then fails with the tail of its output.
# A script that exits by itself and leaves a child holding the captured output pipe open keeps the
# run waiting until that child ends. A run that hung once took the whole CI job to its timeout with
# nothing in the log, since the output of a planted case is captured (main, 2026-10-18).
# PLANTED_GRACE (default 60 when unset; decimal 1 to 600, empty or anything else fails) sets the
# seconds after TERM before timeout escalates to KILL.
# When set, PLANTED_KEEPER_PID_FILE receives a copy of each run's keeper process id for the test.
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

# decimal_setting NAME VALUE MAX: print VALUE, decimal from 1 to MAX, without leading zeros, or fail. Arithmetic
# would read a leading zero as octal, whereas timeout reads it as decimal.
decimal_setting() {
    if ! in_decimal_range "$2" 1 "$3"; then
        echo "planted: $1 must be decimal 1 to $3, got '$2'" >&2
        return 1
    fi
    echo "$((10#$2))"
}

var=$1
script=$2
shift 2
seconds=$(decimal_setting PLANTED_SECONDS "${PLANTED_SECONDS:-600}" 86400)
grace=$(decimal_setting PLANTED_GRACE "${PLANTED_GRACE-60}" 600)
[ "$#" -gt 0 ] || { echo "planted: no planted case for $script" >&2; exit 1; }
bounded_group_file=""
bounded_keeper_file=""
bounded_fifo=""
bounded_dir=""

# bounded_cleanup closes the FIFO writer so the keeper exits by end-of-file, then removes its files.
bounded_cleanup() {
    exec 9>&-
    [ -z "$bounded_group_file" ] || rm -f "$bounded_group_file"
    [ -z "$bounded_keeper_file" ] || rm -f "$bounded_keeper_file"
    [ -z "$bounded_fifo" ] || rm -f "$bounded_fifo"
    [ -z "$bounded_dir" ] || rmdir "$bounded_dir"
    bounded_group_file=""
    bounded_keeper_file=""
    bounded_fifo=""
    bounded_dir=""
}

# bounded_keeper_matches confirms the recorded keeper is live in its recorded group.
bounded_keeper_matches() {
    local group=$1 keeper_file=$2 keeper="" keeper_pid="" keeper_group="" keeper_state=""
    if [ ! -r "$keeper_file" ] || ! IFS= read -r keeper <"$keeper_file" || ! in_decimal_range "$keeper" 2; then
        return 1
    fi
    keeper_pid=$((10#$keeper))
    if ! keeper=$(ps -o pid= -p "$keeper_pid" 2>/dev/null) || [ -z "${keeper//[[:space:]]/}" ]; then
        return 1
    fi
    if ! keeper_state=$(ps -o stat= -p "$keeper_pid" 2>/dev/null) || [[ $keeper_state =~ ^[[:space:]]*Z ]]; then
        return 1
    fi
    if ! keeper_group=$(ps -o pgid= -p "$keeper_pid" 2>/dev/null); then
        return 1
    fi
    keeper_group=${keeper_group//[[:space:]]/}
    in_decimal_range "$keeper_group" 2 && [ "$((10#$keeper_group))" -eq "$((10#$group))" ]
}

# bounded_group_is_safe preserves validation of the group that contains this checker.
bounded_group_is_safe() {
    local group=$1 own_group=""
    if ! own_group=$(ps -o pgid= -p $$ 2>/dev/null); then
        echo "planted: cannot read own process group" >&2
        return 1
    fi
    own_group=${own_group//[[:space:]]/}
    if ! in_decimal_range "$own_group" 1; then
        echo "planted: invalid own process group '$own_group'" >&2
        return 1
    fi
    if [ "$group" -eq "$((10#$own_group))" ]; then
        echo "planted: refusing own process group $group" >&2
        return 1
    fi
}

# bounded_signal validates the recorded group and keeper before sending a group signal.
bounded_signal() {
    local group_file=$1 keeper_file=$2 group=""
    if [ ! -r "$group_file" ] || ! IFS= read -r group <"$group_file" || [ -z "$group" ]; then
        echo "planted: unreadable or empty group file $group_file" >&2
        return
    fi
    if ! in_decimal_range "$group" 2; then
        echo "planted: invalid process group '$group' in $group_file" >&2
        return
    fi
    if ! bounded_keeper_matches "$group" "$keeper_file"; then
        echo "planted: process group $group was already gone" >&2
        return
    fi
    if ! bounded_group_is_safe "$group"; then
        return
    fi
    if ! kill -s KILL -- "-$group" 2>/dev/null; then
        echo "planted: process group $group was already gone" >&2
    fi
}

# bounded NAME COMMAND...: runs COMMAND for at most $seconds; a run past it fails as a hang.
# Both GNU and uutils timeout start a new process group and send TERM to the whole group at the
# bound, so the script's EXIT trap still cleans up. After $grace seconds GNU timeout sends KILL
# to the whole group, whereas uutils timeout sends KILL only to its direct child and returns
# once that child dies. A grandchild that ignores TERM would keep a captured pipe open, so
# bounded records timeout's PID (the process group ID) and sends KILL to the whole group before
# returning. If the direct child exits on TERM, timeout returns 124 and the group receives KILL
# immediately.
# The keeper proves that the recorded group still exists. It waits 30 seconds past the last signal
# of timeout, so slow ps calls in bounded_signal still find it. It ends earlier by end-of-file when
# bounded closes the FIFO.
bounded() {
    local name=$1 status=0
    shift
    bounded_dir=$(mktemp -d)
    bounded_group_file=$bounded_dir/group
    bounded_keeper_file=$bounded_dir/keeper
    bounded_fifo=$bounded_dir/keeper.fifo
    trap 'bounded_cleanup' EXIT
    mkfifo "$bounded_fifo"
    exec 9<>"$bounded_fifo"
    # shellcheck disable=SC2016 # expanded by the inner bash, whose parent is timeout
    timeout --kill-after="$grace" "$seconds" \
        bash -c 'exec 8<"$3"; bash -c '\''trap "" TERM; exec >/dev/null 2>&1; IFS= read -r -t "$1" _ <&8 || :'\'' keeper "$4" 8<&8 9>&- &
            keeper=$!; printf "%s\n" "$PPID" >"$1"; printf "%s\n" "$keeper" >"$2";
            if [ -n "${PLANTED_KEEPER_PID_FILE:-}" ]; then cp "$2" "$PLANTED_KEEPER_PID_FILE"; fi
            exec 8<&- 9>&-; shift 4; exec "$@"' \
        planted "$bounded_group_file" "$bounded_keeper_file" "$bounded_fifo" "$((seconds + grace + 30))" "$@" || status=$?
    if [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; then
        bounded_signal "$bounded_group_file" "$bounded_keeper_file"
        echo "planted: $name of $script did not end within ${seconds}s" >&2
    fi
    bounded_cleanup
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
