#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris
# SPDX-License-Identifier: EUPL-1.2
#
# Self-test of tools/e2e/web-e2e-api.sh: which database it uses, which ports it picks, and how
# cleanup() bounds child shutdown and hands on the exit status. Needs neither Docker nor Postgres:
# a stub `docker` records that it was called, and the launcher cases end before the first service
# starts.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
listener_pid=''
trap 'stop_listener; rm -rf "$work"' EXIT
failed=0

# Stop and reap only the listener owned by this test, including on an early exit.
stop_listener() {
    local status=0
    [ -n "$listener_pid" ] || return 0
    if kill -0 "$listener_pid" 2>/dev/null && ! kill -TERM "$listener_pid" 2>/dev/null; then
        echo "FAIL stop listener pid $listener_pid" >&2
        failed=1
    fi
    wait "$listener_pid" 2>/dev/null || status=$?
    if [ "$status" -ne 0 ] && [ "$status" -ne 143 ]; then
        echo "FAIL listener pid $listener_pid ended with status $status" >&2
        failed=1
    fi
    listener_pid=''
}

printf '#!/bin/sh\necho "stub docker called" >&2\nexit 9\n' >"$work/docker"
chmod +x "$work/docker"

# expect NAME PATTERN [VAR=VALUE...]: the launcher must fail, and its output must match PATTERN.
expect() {
    local name=$1 pattern=$2 out status=0
    shift 2
    out=$(env -i PATH="$work:$PATH" SMOKE_API_BIN=/bin/false SMOKE_FAKEARR_BIN=/bin/false \
        "$@" python3 -I "$script_dir/../ci/run_bounded.py" 60 bash "$script_dir/web-e2e-api.sh" 2>&1) || status=$?
    if [ "$status" -eq 1 ] || [ "$status" -eq 9 ]; then
        if [[ "$out" =~ $pattern ]]; then
            echo "ok   $name"
            return 0
        fi
    fi
    echo "FAIL $name: status $status, output '$out' (pattern '$pattern')" >&2
    failed=1
}

one=postgres://db.invalid/one
two=postgres://db.invalid/two

# Print a random free start port with a free, valid next port for the clash cases.
random_port() {
    python3 -I -c 'import socket
for _ in range(50):
    with socket.socket() as probe:
        probe.bind(("127.0.0.1", 0))
        port = probe.getsockname()[1]
    if port == 65535:
        continue
    try:
        with socket.socket() as adjacent:
            adjacent.bind(("127.0.0.1", port + 1))
    except OSError:
        continue
    print(port)
    break
else:
    raise RuntimeError("no adjacent free ports after 50 attempts")'
}

# Hold a random start port with a free next port; the launcher must advance into the override.
expect_busy_port() {
    local port tries=0
    python3 -I -c 'import os, socket, sys, time
for _ in range(50):
    listener = socket.socket()
    listener.bind(("127.0.0.1", 0))
    port = listener.getsockname()[1]
    if port < 65535:
        try:
            with socket.socket() as adjacent:
                adjacent.bind(("127.0.0.1", port + 1))
        except OSError:
            pass
        else:
            break
    # Release an unsuitable port before trying another candidate.
    listener.close()
else:
    raise RuntimeError("no adjacent free ports after 50 attempts")
with listener:
    listener.listen(128)
    with open(sys.argv[1] + ".part", "w", encoding="utf-8") as ready:
        ready.write(str(listener.getsockname()[1]))
    os.replace(sys.argv[1] + ".part", sys.argv[1])
    time.sleep(120)' "$work/listener-port" >"$work/listener.log" 2>&1 &
    listener_pid=$!
    while [ ! -f "$work/listener-port" ] && [ "$tries" -lt 50 ]; do
        sleep 0.1
        tries=$((tries + 1))
    done
    if [ ! -f "$work/listener-port" ]; then
        echo "FAIL listener holds no port after 5 s" >&2
        cat "$work/listener.log" >&2
        failed=1
    else
        port=$(cat "$work/listener-port")
        expect "busy start port advances to the next free port" \
            '^web-e2e-api: port [0-9]+ is chosen for both api and jellyfin_api$' \
            SMOKE_DSN=$one SMOKE_JELLYFIN_DSN=$two \
            SMOKE_API_PORT="$port" SMOKE_JELLYFIN_API_PORT="$((port + 1))"
    fi
    stop_listener
}

expect "no second DSN: postgres.sh starts a container" '^stub docker called$' SMOKE_DSN=$one
expect "the same DSN twice is refused" 'SMOKE_JELLYFIN_DSN must name another database' \
    SMOKE_DSN=$one SMOKE_JELLYFIN_DSN=$one
# The whole output is the port message, so the stub docker was not called.
port=$(random_port)
expect "two DSNs: no Docker, and one port for both APIs is refused" \
    '^web-e2e-api: port [0-9]+ is chosen for both api and jellyfin_api$' \
    SMOKE_DSN=$one SMOKE_JELLYFIN_DSN=$two SMOKE_API_PORT="$port" SMOKE_JELLYFIN_API_PORT="$port"
# The second API's default must move above the first API's port. The clash with an override at
# the expected port shows which one the launcher picked.
port=$(random_port)
expect "second API port defaults above the first" \
    '^web-e2e-api: port [0-9]+ is chosen for both jellyfin_api and jellyfin_grpc$' \
    SMOKE_DSN=$one SMOKE_JELLYFIN_DSN=$two SMOKE_API_PORT="$port" SMOKE_JELLYFIN_GRPC_PORT="$((port + 1))"
port=$(random_port)
expect "second gRPC port defaults above the first" \
    '^web-e2e-api: port [0-9]+ is chosen for both jellyfin_api and jellyfin_grpc$' \
    SMOKE_DSN=$one SMOKE_JELLYFIN_DSN=$two SMOKE_GRPC_PORT="$port" SMOKE_JELLYFIN_API_PORT="$((port + 1))"
expect_busy_port

sed -n '/^cleanup() {/,/^}/p' "$script_dir/web-e2e-api.sh" >"$work/cleanup.sh"
if [ ! -s "$work/cleanup.sh" ]; then
    echo "FAIL extract cleanup(): function not found in web-e2e-api.sh" >&2
    exit 1
fi

CLEANUP_LOG_MARKER="cleanup-log-tail-marker"

# Write the child script once for all cleanup cases, leaving argument expansion to the child.
write_cleanup_child() {
    cat >"$work/child.sh" <<'CHILD'
        set -euo pipefail
        cleanup_file=$1 mode=$2 want_code=$3 log_dir=$4 pid_file=$5 ready_file=$6
        LOG_DIR=$log_dir
        PIDS=()
        # The sourced file is the cleanup() text extracted at run time.
        . "$cleanup_file"
        trap cleanup EXIT
        case "$mode" in
        empty) ;;
        crash | exited)
            child_code=0
            if [ "$mode" = "crash" ]; then child_code=3; fi
            (exit "$child_code") >/dev/null 2>&1 &
            child=$!; PIDS+=("$child"); printf "%s\n" "$child" >"$pid_file"
            tries=0
            while kill -0 "$child" 2>/dev/null && [ "$tries" -lt 50 ]; do
                sleep 0.1; tries=$((tries + 1))
            done
            ! kill -0 "$child" 2>/dev/null
            ;;
        term | ignore)
            python3 -c "import pathlib, signal, sys, time
handler = signal.SIG_IGN if sys.argv[1] == \"ignore\" else signal.SIG_DFL
signal.signal(signal.SIGTERM, handler)
pathlib.Path(sys.argv[2]).write_text(\"ok\", encoding=\"utf-8\")
time.sleep(60)" "$mode" "$ready_file" >/dev/null 2>&1 &
            child=$!
            PIDS+=("$child")
            printf "%s\n" "$child" >"$pid_file"
            tries=0
            while [ ! -f "$ready_file" ] && [ "$tries" -lt 50 ]; do
                sleep 0.1
                tries=$((tries + 1))
            done
            [ -f "$ready_file" ]
            ;;
        esac
        exit "$want_code"
CHILD
}

# run_cleanup_case MODE EXIT_CODE CASE_DIR: executes extracted cleanup() under a 15 s timeout.
run_cleanup_case() {
    local mode=$1 want_code=$2 case_dir=$3 start
    mkdir -p "$case_dir/logs"
    printf '%s\n' "$CLEANUP_LOG_MARKER" >"$case_dir/logs/service.log"
    CLEANUP_STATUS=0
    CLEANUP_PID=""
    start=$SECONDS
    CLEANUP_OUT=$(python3 -I "$script_dir/../ci/run_bounded.py" 15 bash "$work/child.sh" "$work/cleanup.sh" "$mode" "$want_code" \
        "$case_dir/logs" "$case_dir/pid" "$case_dir/ready" 2>&1) || CLEANUP_STATUS=$?
    CLEANUP_ELAPSED=$((SECONDS - start))
    if [ -f "$case_dir/pid" ]; then
        CLEANUP_PID=$(cat "$case_dir/pid")
    fi
}

# check_cleanup_log NAME WANT_CODE: verifies CLEANUP_OUT holds the log marker iff WANT_CODE is non-zero.
check_cleanup_log() {
    local name=$1 want_code=$2
    if [ "$want_code" -ne 0 ] && [[ "$CLEANUP_OUT" != *"$CLEANUP_LOG_MARKER"* ]]; then
        echo "FAIL $name: missing log marker '$CLEANUP_LOG_MARKER' in '$CLEANUP_OUT'" >&2
        failed=1
        return 0
    fi
    if [ "$want_code" -eq 0 ] && [[ "$CLEANUP_OUT" == *"$CLEANUP_LOG_MARKER"* ]]; then
        echo "FAIL $name: unexpected log marker '$CLEANUP_LOG_MARKER' in '$CLEANUP_OUT'" >&2
        failed=1
        return 0
    fi
    echo "ok   $name"
}

# check_cleanup_status NAME MODE WANT_CODE: verifies wait-status and log-tail diagnostics in CLEANUP_OUT.
check_cleanup_status() {
    local name=$1 mode=$2 want_code=$3
    if [[ "$CLEANUP_OUT" == *"ended before SIGTERM"* ]]; then
        echo "FAIL $name: unexpected ended-before-SIGTERM line in '$CLEANUP_OUT'" >&2
        failed=1
        return 0
    fi
    if [ "$mode" = "crash" ]; then
        if [ -z "$CLEANUP_PID" ] || [[ "$CLEANUP_OUT" != *"web-e2e-api: service pid $CLEANUP_PID ended with status 3"* ]]; then
            echo "FAIL $name: missing status 3 line naming pid $CLEANUP_PID in '$CLEANUP_OUT'" >&2
            failed=1
            return 0
        fi
    elif [[ "$CLEANUP_OUT" == *"ended with status"* ]]; then
        echo "FAIL $name: unexpected ended-with-status line in '$CLEANUP_OUT'" >&2
        failed=1
        return 0
    fi
    check_cleanup_log "$name" "$want_code"
}

# expect_cleanup NAME MODE WANT_CODE: verifies bounded child exit, diagnostic lines, and handed-on status.
expect_cleanup() {
    local name=$1 mode=$2 want_code=$3 case_dir
    case_dir=$(mktemp -d "$work/case.XXXXXX")
    run_cleanup_case "$mode" "$want_code" "$case_dir"
    if [ -n "$CLEANUP_PID" ] && kill -0 "$CLEANUP_PID" 2>/dev/null; then
        echo "FAIL $name: child pid $CLEANUP_PID still alive after cleanup" >&2
        if ! kill -KILL "$CLEANUP_PID" 2>/dev/null; then
            echo "web-e2e-api_test: child pid $CLEANUP_PID ended before SIGKILL" >&2
        fi
        failed=1
        return 0
    fi
    if [ "$CLEANUP_STATUS" -ne "$want_code" ] || [ "$CLEANUP_ELAPSED" -ge 15 ] || [ -e "$case_dir/logs" ]; then
        echo "FAIL $name: status $CLEANUP_STATUS (want $want_code), ${CLEANUP_ELAPSED}s (<15s), out '$CLEANUP_OUT'" >&2
        failed=1
        return 0
    fi
    if [ "$mode" = "ignore" ] && [[ "$CLEANUP_OUT" != *"KILL"* || "$CLEANUP_OUT" != *"$CLEANUP_PID"* ]]; then
        echo "FAIL $name: missing KILL line naming pid $CLEANUP_PID in '$CLEANUP_OUT'" >&2
        failed=1
        return 0
    fi
    if [ "$mode" != "ignore" ] && [[ "$CLEANUP_OUT" == *"KILL"* ]]; then
        echo "FAIL $name: unexpected KILL line in '$CLEANUP_OUT'" >&2
        failed=1
        return 0
    fi
    check_cleanup_status "$name" "$mode" "$want_code"
}

write_cleanup_child
expect_cleanup "cleanup with empty PIDS under set -u hands on exit 0" empty 0
expect_cleanup "cleanup with TERM-responsive child gets no KILL line" term 0
expect_cleanup "cleanup hands on non-zero exit code without KILL line" term 7
expect_cleanup "cleanup kills TERM-ignoring child inside 15 s and hands on exit code" ignore 5
expect_cleanup "cleanup stays quiet when child already ended with status 0" exited 0
expect_cleanup "cleanup reports child that ended with status 3 and hands on exit 0" crash 0

exit "$failed"
