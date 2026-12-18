# shellcheck shell=bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Sourced by the live tests that start real releases from a registry (dlclients_live.sh).
# A registry answers a burst of pulls with a rate limit now and then
# ("error from registry: retry-after ..."), which failed a whole CI job on 2026-10-17. The
# images are pulled before `up`, a bounded number of times with a jittered wait between tries.
#
# compose bounds the time of each docker compose call, so a pull try that hangs fails and is
# tried again: one hung try took a CI job to its 15 min timeout on 2026-10-18.
#
# PULL_TRIES (default 4) bounds the tries; PULL_WAIT (default 15) is the first wait in seconds,
# doubled after each failed try, plus up to half of it at random.
#
# Deadlines (HISS-21): every pull and image inspect runs under timeout. Sourcing this file on a
# host without GNU timeout on PATH (stock macOS) defines a timeout function: gtimeout when
# Homebrew coreutils provides it, else pull_retry_deadline below, so the callers run unchanged.

# pull_retry COMMAND...: runs COMMAND (a pull) until it succeeds or PULL_TRIES tries failed.
pull_retry() {
    if [ "${1:-}" = timeout ] && ! command -v timeout >/dev/null 2>&1; then
        echo "pull_retry: timeout is not on PATH; a pull needs a deadline (install GNU coreutils)" >&2
        return 127
    fi
    local tries=${PULL_TRIES:-4} wait=${PULL_WAIT:-15} try
    for ((try = 1; try <= tries; try++)); do
        if "$@"; then
            return 0
        fi
        if [ "$try" -lt "$tries" ]; then
            local pause=$((wait + RANDOM % (wait / 2 + 1)))
            echo "pull_retry: pull failed (try $try of $tries), next try in ${pause}s" >&2
            sleep "$pause"
            wait=$((wait * 2))
        fi
    done
    echo "pull_retry: pull failed $tries times" >&2
    return 1
}

# pull_retry_signal SIGNAL PID: signals the direct children of PID (where the host has pkill), then
# PID. Its status is that of the second signal: 1 when PID has already ended. Callers test it.
pull_retry_signal() {
    pkill "-$1" -P "$2" 2>/dev/null
    kill "-$1" "$2" 2>/dev/null
}

# pull_retry_deadline_watch SECONDS KILL_AFTER MARKER PID: signal a timed-out command.
pull_retry_deadline_watch() {
    nap=
    # Under set -e a failed kill (the sleep has ended) would end the trap with status 1.
    # INT too: a Ctrl-C reaches the whole foreground group, the watchdog included, and its sleep must not outlive it.
    trap 'kill "$nap" 2>/dev/null || exit 0; exit 0' TERM INT
    sleep "$1" & nap=$! && wait "$nap"
    # A failed marker write (full tmpfs) must not stop the signals: the deadline still holds.
    { echo expired >"$3"; } 2>/dev/null || echo "pull_retry_deadline: cannot write the deadline marker $3" >&2
    pull_retry_signal TERM "$4" || exit 0
    sleep "$2" & nap=$! && wait "$nap"
    pull_retry_signal KILL "$4" || exit 0
}

# pull_retry_deadline_interrupt WATCHDOG PID: the caller was interrupted; stop the watchdog, end COMMAND.
pull_retry_deadline_interrupt() {
    local gone=0
    # Either may have ended already; only both gone is worth a note.
    kill -TERM "$1" 2>/dev/null || gone=1
    pull_retry_signal TERM "$2" || gone=$((gone + 2))
    [ "$gone" -lt 3 ] || echo "pull_retry_deadline: watchdog and command had already ended" >&2
}

# pull_retry_deadline [--foreground] [--kill-after=N | -k N] SECONDS COMMAND...: the part of GNU
# timeout these scripts use, for hosts without it. Sends TERM to COMMAND after SECONDS and KILL
# N seconds later (default 0; SECONDS 0 sets no deadline); returns 124 when the deadline ended COMMAND, else its status.
# --foreground is accepted and changes nothing: COMMAND runs as a child of this shell either way.
pull_retry_deadline() (
    local kill_after=0 seconds marker pid watchdog status=0 watch_status=0 option budget=$# interrupted=0
    for ((option = 0; option < budget; option++)); do
        [ "$#" -gt 0 ] || break
        case $1 in
        --foreground) shift ;;
        --kill-after=*) kill_after=${1#--kill-after=} && shift ;;
        -k | --kill-after)
            if [ "$#" -lt 2 ]; then
                echo "pull_retry_deadline: $1 requires a duration" >&2
                return 125
            fi
            kill_after=$2 && shift 2 ;;
        -k?*) kill_after=${1#-k} && shift ;;
        *) break ;;
        esac
    done
    seconds=${1:-}
    case "$seconds" in
    '' | *[!0-9]*) echo "pull_retry_deadline: durations must be whole seconds" >&2 && return 125 ;;
    esac
    case "$kill_after" in
    '' | *[!0-9]*) echo "pull_retry_deadline: durations must be whole seconds" >&2 && return 125 ;;
    esac
    shift
    if [ "$#" -eq 0 ]; then
        echo "pull_retry_deadline: no command" >&2
        return 125
    fi
    if [ "$seconds" -eq 0 ]; then
        "$@" # GNU timeout: a duration of 0 sets no deadline.
        return
    fi
    marker=$(mktemp) || return 125
    # A program is exec'd so the signals reach it; a shell function runs in this subshell, and its
    # direct children get the signals too (pkill -P, where the host has it).
    (
        if [ "$(type -t "$1")" = file ]; then
            exec "$@"
        fi
        "$@"
    ) 0<&0 & # explicit 0<&0: an asynchronous subshell would otherwise read /dev/null, not the caller's stdin
    pid=$!
    pull_retry_deadline_watch "$seconds" "$kill_after" "$marker" "$pid" &
    watchdog=$!
    # The body is a subshell, so these traps never reach the caller. An INT or TERM must not leave the watchdog (and its marker) behind.
    trap 'interrupted=130; pull_retry_deadline_interrupt "$watchdog" "$pid"' INT
    trap 'interrupted=143; pull_retry_deadline_interrupt "$watchdog" "$pid"' TERM
    wait "$pid" 2>/dev/null || status=$?
    if [ "$interrupted" -ne 0 ]; then
        wait "$pid" 2>/dev/null || status=$?
        status=$interrupted
    fi
    if kill -TERM "$watchdog" 2>/dev/null; then
        wait "$watchdog" 2>/dev/null || watch_status=$?
        # 143: the TERM came before the watchdog had set its trap.
        if [ "$watch_status" -ne 0 ] && [ "$watch_status" -ne 143 ]; then
            echo "pull_retry_deadline: the watchdog ended with status $watch_status" >&2
        fi
    fi
    if [ "$interrupted" -eq 0 ] && [ -s "$marker" ]; then
        status=124
    fi
    rm -f "$marker"
    return "$status"
)

if ! command -v timeout >/dev/null 2>&1; then
    if command -v gtimeout >/dev/null 2>&1; then
        # timeout ARGS...: GNU timeout from Homebrew coreutils.
        timeout() { gtimeout "$@"; }
    else
        # timeout ARGS...: the bash deadline above.
        timeout() { pull_retry_deadline "$@"; }
    fi
fi

# compose ARGS...: one docker compose call, ended after DC_SECONDS (default 300) seconds.
compose() {
    timeout --foreground --kill-after=10 "${DC_SECONDS:-300}" docker compose "$@"
}
