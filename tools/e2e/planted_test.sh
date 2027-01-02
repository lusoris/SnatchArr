#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Cases for planted.sh: refusal and timeout handling, validation of both limits, TERM-ignoring
# grandchildren under both uutils-like and host timeout, labelled and traceback reasons, and Go
# test, build, setup, slash-label, and gomod reasons that must survive container-log noise.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=tools/ci/test_lib.sh
. "$here/../ci/test_lib.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
failed=0
if ! command -v ps >/dev/null 2>&1; then
    echo "FAIL wait_gone: ps command is unavailable" >&2
    exit 1
fi

# The script under test: PLANT=bad fails with "refused bad", PLANT=quiet passes, PLANT=hang and
# HANG_CLEAN=1 sleep past the bound, PLANT=hangchild spawns a TERM-ignoring child that holds
# stdout open before hanging itself, PLANT=labelled, spaced, traceback, gotest, gobuild, gosetup,
# slashlabel, and gomod print reasons followed by container noise, and PLANT=hanglabelled prints a
# reason before hanging. PLANT=fds tells whether a descriptor of the keeper reached the script. The
# clean run passes.
cat >"$work/check.sh" <<'SCRIPT'
case "${PLANT:-}" in
bad) echo "refused bad" >&2; exit 1 ;;
quiet) exit 0 ;;
hang) sleep 120 ;;
fds)
    if { : <&8; } 2>/dev/null || { : >&9; } 2>/dev/null; then
        echo "keeper descriptor open" >&2
    else
        echo "keeper descriptors closed" >&2
    fi
    exit 1
    ;;
hangchild)
    trap '' TERM
    bash -c 'trap "" TERM; i=0; while [ "$i" -lt 40 ]; do sleep 1; i=$((i + 1)); done' &
    printf '%s\n' "$!" >"${CHILD_PID_FILE:?}"
    i=0
    while [ "$i" -lt 40 ]; do
        sleep 1
        i=$((i + 1))
    done
    ;;
hanglabelled) echo "check: the hang reason" >&2; for i in $(seq 30); do echo "api-1 | noise $i"; done; sleep 120 ;;
labelled) echo "check: the real reason" >&2; for i in $(seq 30); do echo "api-1 | noise $i"; done; exit 1 ;;
spaced) echo "pushtitle check: the spaced reason" >&2; for i in $(seq 30); do echo "api-1 | noise $i"; done; exit 1 ;;
gotest)
    printf '%s\n' '=== RUN   TestLive' '    live_test.go:61: the go test reason' '--- FAIL: TestLive (0.01s)' '    --- FAIL: TestLive/sub (0.01s)' 'FAIL' >&2
    printf 'FAIL\texample.com/m/a\t0.001s\n' >&2
    ;;
gobuild)
    printf '%s\n' '# example.com/m/b [example.com/m/b.test]' 'b/b_test.go:5:28: the compile reason' >&2
    printf 'FAIL\texample.com/m/b [build failed]\n' >&2
    ;;
gosetup)
    printf '%s\n' '# example.com/setupshape' 'setup_test.go:2:8: the setup reason' >&2
    printf 'FAIL\texample.com/setupshape [setup failed]\nFAIL\n' >&2
    ;;
slashlabel) echo 'testutil/pg: start shared container: the slash reason' >&2 ;;
gomod)
    printf '%s\n' 'go: errors parsing go.mod:' 'go.mod:3: the go.mod reason' '/work/m/go.mod:5: the absolute reason' 'go: errors parsing go.work:' '../go.work:3: the go.work reason' 'vendor/notgo.mod:4: the lookalike line' >&2
    ;;
traceback)
    printf '%s\n' 'Traceback (most recent call last):' '  File "check.py", line 9, in <module>' '    main()' 'TimeoutError: the traceback reason' >&2
    for i in $(seq 30); do echo "api-1 | noise $i"; done
    exit 1
    ;;
esac
case "${PLANT:-}" in
gotest|gobuild|gosetup|slashlabel|gomod)
    for i in $(seq 30); do
        if [ "$i" -eq 1 ]; then
            echo '2026/11/16 15:52:47 Creating container for image x: y'
        else
            echo "api-1 | noise $i"
        fi
    done
    exit 1
    ;;
esac
[ "${HANG_CLEAN:-0}" = 1 ] && sleep 120
exit 0
SCRIPT

# Stub timeout that mirrors uutils timeout: runs in its own process group, sends TERM to the
# whole group at the bound while ignoring TERM itself, and after the grace sends KILL only to its
# direct child before exiting 137.
mkdir "$work/stub-bin"
cat >"$work/stub-bin/timeout" <<'STUB'
#!/usr/bin/env python3
import os
import signal
import subprocess
import sys


def main() -> int:
    """Run a command with a uutils-like group TERM and direct-child-only KILL escalation."""
    marker = os.environ.get("STUB_MARKER")
    if marker:
        with open(marker, "w", encoding="utf-8") as fh:
            fh.write("1\n")
    grace = 0.0
    args = sys.argv[1:]
    while args and args[0].startswith("-"):
        opt = args.pop(0)
        if opt == "--":
            break
        if opt.startswith("--kill-after="):
            grace = float(opt.split("=", 1)[1].rstrip("s"))
        elif opt in ("--kill-after", "-k"):
            grace = float(args.pop(0).rstrip("s"))
        elif opt.startswith("-k"):
            grace = float(opt[2:].rstrip("s"))
        else:
            print(f"stub timeout: unsupported option {opt}", file=sys.stderr)
            return 125
    bound = float(args[0].rstrip("s"))
    cmd = args[1:]
    try:
        os.setpgid(0, 0)
    except PermissionError:
        if os.getpgrp() != os.getpid():
            raise
    proc = subprocess.Popen(cmd)
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
    try:
        rc = proc.wait(timeout=bound)
        return 128 - rc if rc < 0 else rc
    except subprocess.TimeoutExpired:
        group = os.getpgrp()
        if group != os.getpid() or group <= 1:
            print(f"stub timeout: unsafe process group {group}", file=sys.stderr)
            return 125
        try:
            os.killpg(group, signal.SIGTERM)
        except ProcessLookupError:
            pass
    status = 124
    if grace > 0:
        try:
            proc.wait(timeout=grace)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait(timeout=5)
            status = 137
    else:
        proc.wait(timeout=5)
    override = os.environ.get("STUB_GROUP_FILE_TEXT")
    if override is not None and len(cmd) > 4:
        with open(cmd[4], "w", encoding="utf-8") as fh:
            fh.write(override + "\n")
    keeper_text = os.environ.get("STUB_KEEPER_FILE_TEXT")
    if keeper_text is not None and len(cmd) > 5:
        with open(cmd[5], "w", encoding="utf-8") as fh:
            fh.write(keeper_text + "\n")
    return status


if __name__ == "__main__":
    sys.exit(main())
STUB
chmod +x "$work/stub-bin/timeout"

# Bash reads this file before planted.sh and replaces its kill builtin for group-file cases.
cat >"$work/kill-stub.sh" <<'STUB'
if [ -n "${PREVIOUS_BASH_ENV:-}" ]; then
    . "$PREVIOUS_BASH_ENV"
fi
# Record the arguments without sending a signal.
kill() {
    printf '%s\n' "$*" >>"$KILL_LOG"
    return 1
}
STUB

# Guard real signals when a case does not install its own kill stub.
cat >"$work/kill-guard.sh" <<'STUB'
if [ -n "${PREVIOUS_BASH_ENV:-}" ]; then
    . "$PREVIOUS_BASH_ENV"
fi
# guard_group_number TEXT: true for a decimal process group number from 2 to 999999999.
guard_group_number() {
    [[ $1 =~ ^[0123456789]{1,9}$ ]] && [ "$1" -ge 2 ]
}
# guard_form ARGUMENTS...: true only for -s SIGNAL -- -TARGET with a real signal and one target.
guard_form() {
    [ "$#" -eq 4 ] && [ "$1" = -s ] && [ "$2" != 0 ] && [ "$3" = -- ] && [[ $4 == -* ]]
}
# Refuse targets outside the bounded decimal process group range and the guard's own group.
kill() {
    local target=${4-} own_group=""
    own_group=$(ps -o pgid= -p $$ 2>/dev/null) || own_group=""
    own_group=${own_group//[[:space:]]/}
    if ! guard_form "$@" || ! guard_group_number "${target#-}" || ! guard_group_number "$own_group" ||
        [ "${target#-}" -eq "$own_group" ]; then
        echo "planted_test: refusing unsafe kill target '$target'" >&2
        return 1
    fi
    builtin kill "$@"
}
STUB

# check_kill_env KIND FILE: fail before cases if the selected BASH_ENV did not install a kill function.
check_kill_env() {
    local kind=$1 file=$2 loaded=""
    # Use a script file because a -c shell can read ~/.bashrc instead of BASH_ENV.
    cat >"$work/check-kill-env.sh" <<'STUB'
type -t kill
STUB
    local status=0
    loaded=$(env -u POSIXLY_CORRECT PREVIOUS_BASH_ENV="${BASH_ENV-}" \
        BASH_ENV="$file" KILL_LOG="$work/kill.log" bash "$work/check-kill-env.sh") || status=$?
    if [ "$status" -ne 0 ]; then
        echo "FAIL $kind: BASH_ENV probe exited $status" >&2
        exit 1
    elif [ "$loaded" != function ]; then
        echo "FAIL $kind: BASH_ENV did not install kill function (got '$loaded')" >&2
        exit 1
    fi
}

check_kill_env stub "$work/kill-stub.sh"
check_kill_env guard "$work/kill-guard.sh"

# Pure guard check: replace builtin with a recorder so no signal can be sent.
cat >"$work/check-kill-guard.sh" <<'STUB'
# builtin records attempted signals without sending them.
builtin() { printf "%s\n" "$*" >>"$BUILTIN_LOG"; }
for target in 0 1 -1 -0 01 "" 1x 2; do
    : >"$BUILTIN_LOG"
    if kill -s KILL -- "$target" 2>"$GUARD_ERR"; then
        echo "FAIL guard: accepted unsafe target $target" >&2; exit 1
    fi
    if [ -s "$BUILTIN_LOG" ] || ! grep -q "refusing unsafe kill target" "$GUARD_ERR"; then
        echo "FAIL guard: unsafe target $target reached builtin or lacked refusal" >&2; exit 1
    fi
done
if kill -s 0 -- -2 2>"$GUARD_ERR"; then
    echo "FAIL guard: accepted signal-zero probe" >&2; exit 1
fi
if [ -s "$BUILTIN_LOG" ] || ! grep -q "refusing unsafe kill target" "$GUARD_ERR"; then
    echo "FAIL guard: signal-zero probe reached builtin or lacked refusal" >&2; exit 1
fi
for target in -2 -3; do
    : >"$BUILTIN_LOG"
    if kill -s KILL -- "$target" -4 2>"$GUARD_ERR"; then
        echo "FAIL guard: accepted multiple targets $target" >&2; exit 1
    fi
    if [ -s "$BUILTIN_LOG" ] || ! grep -q "refusing unsafe kill target" "$GUARD_ERR"; then
        echo "FAIL guard: multiple targets reached builtin or lacked refusal" >&2; exit 1
    fi
done
own_group=77
: >"$BUILTIN_LOG"
if kill -s KILL -- "-$own_group" 2>"$GUARD_ERR"; then
    echo "FAIL guard: accepted own process group" >&2; exit 1
fi
if [ -s "$BUILTIN_LOG" ] || ! grep -q "refusing unsafe kill target" "$GUARD_ERR"; then
    echo "FAIL guard: own process group reached builtin or lacked refusal" >&2; exit 1
fi
: >"$BUILTIN_LOG"
if ! kill -s KILL -- -2 || [ "$(cat "$BUILTIN_LOG")" != "kill -s KILL -- -2" ]; then
    echo "FAIL guard: target -2 was not recorded" >&2; exit 1
fi
STUB
mkdir "$work/guard-bin"
cat >"$work/guard-bin/ps" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' 77
STUB
chmod +x "$work/guard-bin/ps"
env -u POSIXLY_CORRECT PATH="$work/guard-bin:$PATH" PREVIOUS_BASH_ENV="${BASH_ENV-}" BASH_ENV="$work/kill-guard.sh" \
    BUILTIN_LOG="$work/builtin.log" GUARD_ERR="$work/guard.err" bash "$work/check-kill-guard.sh"

# run_planted [ENV=VALUE...] -- CASE...: run planted.sh and retain its output, status, and time.
run_planted() {
    local status=0 start
    local envs=("PLANTED_SECONDS=2")
    while [ "$1" != -- ]; do envs+=("$1"); shift; done
    shift
    start=$SECONDS
    RUN_OUTPUT=$(env -u POSIXLY_CORRECT PREVIOUS_BASH_ENV="${BASH_ENV-}" \
        BASH_ENV="$work/kill-guard.sh" "${envs[@]}" \
        bash "$here/planted.sh" PLANT "$work/check.sh" "$@" 2>&1) || status=$?
    RUN_STATUS=$status
    RUN_TOOK=$((SECONDS - start))
}

# expect NAME WANT_STATUS WANT_TEXT [ENV=VALUE...] -- CASE...: assert refusal/pass and output text.
expect() {
    local name=$1 want=$2 text=$3
    shift 3
    run_planted "$@"
    if [ "$want" = 0 ] && [ "$RUN_STATUS" != 0 ]; then
        echo "FAIL $name: status $RUN_STATUS, want 0: $RUN_OUTPUT" >&2
        failed=1
    elif [ "$want" != 0 ] && [ "$RUN_STATUS" = 0 ]; then
        echo "FAIL $name: passed, want a refusal" >&2
        failed=1
    elif [[ $RUN_OUTPUT != *"$text"* ]]; then
        echo "FAIL $name: output lacks '$text': $RUN_OUTPUT" >&2
        failed=1
    elif [ "$RUN_TOOK" -gt 30 ]; then
        echo "FAIL $name: took ${RUN_TOOK}s, past the 2 s bound plus the kill grace" >&2
        failed=1
    else
        echo "ok   $name"
    fi
}

# expect_absent NAME TEXT [ENV=VALUE...] -- CASE...: require refusal with TEXT absent from output.
expect_absent() {
    local name=$1 text=$2
    shift 2
    run_planted "$@"
    if [ "$RUN_STATUS" = 0 ]; then
        echo "FAIL $name: passed, want a refusal" >&2
        failed=1
    elif [[ $RUN_OUTPUT == *"$text"* ]]; then
        echo "FAIL $name: output contains '$text': $RUN_OUTPUT" >&2
        failed=1
    elif [ "$RUN_TOOK" -gt 30 ]; then
        echo "FAIL $name: took ${RUN_TOOK}s, past the 2 s bound plus the kill grace" >&2
        failed=1
    else
        echo "ok   $name"
    fi
}

# expect_group_text TEXT WANT_MESSAGE WANT_LOG [NAME [KEEPER [GUARD [ALIVE [OWN_GROUP]]]]]: check group validation.
expect_group_text() {
    local group_text=$1 want_message=$2 want_log=$3 name=${4:-"group text '$1'"}
    local keeper_text=${5:-99999999} guard=${6:-stub}
    local keeper_alive=${7:-1} own_group=${8:-3}
    local kill_log="$work/kill.log" want_file="$work/kill.want"
    rm -f "$kill_log" "$work/stub.ran"
    if [ -n "$want_log" ]; then
        printf '%s\n' "$want_log" >"$want_file"
    else
        : >"$want_file"
    fi
    run_planted STUB_GROUP_FILE_TEXT="$group_text" STUB_KEEPER_FILE_TEXT="$keeper_text" \
        STUB_KEEPER_ALIVE="$keeper_alive" \
        STUB_OWN_PGID="$own_group" \
        STUB_PGID="$group_text" KILL_LOG="$kill_log" \
        PREVIOUS_BASH_ENV="${BASH_ENV-}" BASH_ENV="$work/kill-$guard.sh" \
        STUB_MARKER="$work/stub.ran" PATH="$work/stub-bin:$PATH" -- "hang:never"
    if [ ! -f "$work/stub.ran" ]; then
        echo "FAIL $name: stub timeout did not run" >&2
        failed=1
    elif [ "$RUN_STATUS" = 0 ]; then
        echo "FAIL $name: passed, want a refusal" >&2
        failed=1
    elif [[ $RUN_OUTPUT != *"$want_message"* ]]; then
        echo "FAIL $name: output lacks '$want_message': $RUN_OUTPUT" >&2
        failed=1
    elif [ "$RUN_TOOK" -gt 30 ]; then
        echo "FAIL $name: took ${RUN_TOOK}s, past the 2 s bound plus the kill grace" >&2
        failed=1
    elif [ -f "$kill_log" ] && ! cmp -s "$want_file" "$kill_log"; then
        echo "FAIL $name: unexpected kill log:" >&2
        cat "$kill_log" >&2
        failed=1
    elif [ ! -f "$kill_log" ] && [ -s "$want_file" ]; then
        echo "FAIL $name: kill log missing, want '$want_log'" >&2
        failed=1
    else
        echo "ok   $name"
    fi
}

# valid_pid accepts only decimal process IDs above one.
valid_pid() {
    [[ $1 =~ ^0*([2-9]|[1-9][0-9]+)$ ]]
}

# is_zombie PID: true when ps shows PID as ended but not yet reaped. A failed ps is no proof, so it is false.
is_zombie() {
    local state
    state=$(ps -o stat= -p "$1" 2>/dev/null) || return 1
    [[ $state =~ ^[[:space:]]*Z ]]
}

# wait_gone PID SECONDS: true once process PID is gone or a zombie, polling at most SECONDS.
# Empty output proves the end only while ps can still show this shell.
wait_gone() {
    local pid=$1 limit=$2 waited=0 process=""
    while [ "$waited" -le "$limit" ]; do
        process=$(ps -o pid= -p "$pid" 2>/dev/null) || process=""
        if [ -z "$process" ] && [ -n "$(ps -o pid= -p "$$" 2>/dev/null)" ]; then
            return 0
        fi
        is_zombie "$pid" && return 0
        waited=$((waited + 1))
        [ "$waited" -gt "$limit" ] || sleep 1
    done
    return 1
}

# hangchild_run_problem WANT_STUB: print what is wrong with the last run of the hangchild case, or nothing.
hangchild_run_problem() {
    local want_stub=$1 ran=0
    [ ! -f "$work/stub.ran" ] || ran=1
    if [ "$ran" != "$want_stub" ]; then
        echo "stub timeout ran=$ran, want $want_stub"
    elif [ "$RUN_STATUS" = 0 ]; then
        echo "passed, want a refusal"
    elif [ "$RUN_TOOK" -gt 15 ]; then
        echo "took ${RUN_TOOK}s, want within 15s"
    elif [[ $RUN_OUTPUT != *"case hangchild of $work/check.sh did not end within 2s"* ]]; then
        echo "output lacks 'did not end within 2s': $RUN_OUTPUT"
    fi
}

# hangchild_pid_problem PID: print what is wrong with the grandchild of the hangchild case, or nothing.
hangchild_pid_problem() {
    local child_pid=$1
    if ! valid_pid "$child_pid"; then
        echo "grandchild wrote no valid pid: '$child_pid'"
    elif ! wait_gone "$child_pid" 5; then
        echo "grandchild $child_pid still alive after 5s"
    fi
}

# end_grandchild PID: end a grandchild that outlived its case.
end_grandchild() {
    if valid_pid "$1" && [ -n "$(ps -o pid= -p "$1" 2>/dev/null)" ] && ! command kill -s KILL "$1" 2>/dev/null; then
        echo "planted_test: grandchild $1 exited before cleanup" >&2
    fi
}

# expect_hangchild NAME WANT_STUB [ENV=VALUE...]: assert a TERM-ignoring grandchild ends and dies.
expect_hangchild() {
    local name=$1 want_stub=$2 child_pid="" problem=""
    shift 2
    rm -f "$work/child.pid" "$work/stub.ran"
    run_planted PLANTED_GRACE=1 CHILD_PID_FILE="$work/child.pid" STUB_MARKER="$work/stub.ran" \
        "$@" -- "hangchild:never"
    if [ -r "$work/child.pid" ]; then
        child_pid=$(cat "$work/child.pid")
    fi
    problem=$(hangchild_run_problem "$want_stub")
    [ -n "$problem" ] || problem=$(hangchild_pid_problem "$child_pid")
    if [ -n "$problem" ]; then
        echo "FAIL $name: $problem" >&2
        failed=1
    else
        echo "ok   $name"
    fi
    end_grandchild "$child_pid"
}

# expect_wait_gone NAME WANT PID: wait_gone PID with a 1 s limit ends as WANT, gone or alive.
expect_wait_gone() {
    local name=$1 want=$2 pid=$3 got=alive
    if wait_gone "$pid" 1; then
        got=gone
    fi
    if [ "$got" = "$want" ]; then
        echo "ok   $name"
    else
        echo "FAIL $name: wait_gone reports $got, want $want" >&2
        failed=1
    fi
}

# check_wait_gone: a zombie counts as gone, a live process and one whose state cannot be read do not.
check_wait_gone() {
    local holder zombie="" tries=0
    # The sleep that replaces this shell never reaps the child, so the child stays a zombie. A shell could still reap
    # it, so the child ends only after zombie.go exists, and that is written once ps shows the holder as sleep.
    bash -c 'for ((i = 0; i < 60; i++)); do [ -e "$2" ] && break; sleep 1; done &
        printf "%s\n" "$!" >"$1"; exec sleep 120' _ "$work/zombie.pid" "$work/zombie.go" &
    holder=$!
    while [ "$tries" -lt 50 ] && ! { [ -s "$work/zombie.pid" ] && is_zombie "$(cat "$work/zombie.pid")"; }; do
        if [[ $(ps -o comm= -p "$holder" 2>/dev/null) == *sleep* ]]; then
            : >"$work/zombie.go"
        fi
        sleep 1
        tries=$((tries + 1))
    done
    if [ -s "$work/zombie.pid" ]; then
        zombie=$(cat "$work/zombie.pid")
    fi
    if ! valid_pid "$zombie" || [ -z "$(ps -o pid= -p "$zombie" 2>/dev/null)" ]; then
        echo "FAIL a zombie counts as gone: no zombie to test, pid '$zombie'" >&2
        failed=1
    else
        expect_wait_gone "a zombie counts as gone" gone "$zombie"
        # ps: stub that fails, so the process state cannot be read.
        # shellcheck disable=SC2329 # is_zombie calls this ps
        ps() { return 1; }
        expect_wait_gone "an unreadable process state is no proof of the end" alive "$zombie"
        unset -f ps
    fi
    expect_wait_gone "a live process is not gone" alive "$holder"
    command kill -s KILL "$holder"
    if wait "$holder" 2>/dev/null; then
        echo "FAIL a live process is not gone: the holder ended by itself" >&2
        failed=1
    fi
}

check_wait_gone
mkdir "$work/bounded-tmp"
run_planted TMPDIR="$work/bounded-tmp" -- "quiet:anything"
if [ -n "$(find "$work/bounded-tmp" -mindepth 1 -print -quit)" ]; then
    echo "FAIL bounded normal end: TMPDIR contains a leftover directory" >&2
    failed=1
else
    echo "ok   bounded normal end removes its directory"
fi
run_planted TMPDIR="$work/bounded-tmp" -- "hang:never"
if [ -n "$(find "$work/bounded-tmp" -mindepth 1 -print -quit)" ]; then
    echo "FAIL bounded hang: TMPDIR contains a leftover directory" >&2
    failed=1
else
    echo "ok   bounded hang removes its directory"
fi
# mkfifo stub: ends the shell that runs bounded, its direct parent, after the temporary directory exists.
mkdir "$work/mkfifo-bin"
# shellcheck disable=SC2016 # the variables belong to the stub
printf '%s\n' '#!/usr/bin/env bash' ': >"$MKFIFO_MARKER"' 'command kill -s TERM "$PPID"' >"$work/mkfifo-bin/mkfifo"
chmod +x "$work/mkfifo-bin/mkfifo"
run_planted TMPDIR="$work/bounded-tmp" MKFIFO_MARKER="$work/mkfifo.ran" PATH="$work/mkfifo-bin:$PATH" -- "quiet:anything"
if [ ! -f "$work/mkfifo.ran" ] || [ "$RUN_STATUS" = 0 ]; then
    echo "FAIL bounded ended by a signal: stub did not run or the run passed" >&2
    failed=1
elif [ -n "$(find "$work/bounded-tmp" -mindepth 1 -print -quit)" ]; then
    echo "FAIL bounded ended by a signal: TMPDIR contains a leftover directory" >&2
    failed=1
else
    echo "ok   bounded ended by a signal removes its directory"
fi
keeper_pid_file="$work/keeper.pid"
run_planted TMPDIR="$work/bounded-tmp" PLANTED_KEEPER_PID_FILE="$keeper_pid_file" -- "quiet:anything"
keeper_pid=""
if [ -r "$keeper_pid_file" ]; then
    keeper_pid=$(cat "$keeper_pid_file")
fi
if ! valid_pid "$keeper_pid"; then
    echo "FAIL bounded immediate end: keeper pid is missing or invalid '$keeper_pid'" >&2
    failed=1
elif ! wait_gone "$keeper_pid" 5; then
    echo "FAIL bounded immediate end: keeper $keeper_pid remains after 5s" >&2
    failed=1
else
    echo "ok   bounded immediate end leaves no keeper process"
fi
expect "refused plant, clean pass" 0 "planted case bad refused: refused bad" -- "bad:refused bad"
expect "a plant that passes is refused" 1 "case quiet passed" -- "quiet:anything"
expect "a wrong message is refused" 1 "failed without 'other text'" -- "bad:other text"
expect "a case inherits no keeper descriptor" 0 "refused: keeper descriptors closed" -- "fds:keeper descriptors closed"
expect "a hung planted case ends at the bound" 1 "case hang of $work/check.sh did not end within 2s" -- "hang:never"
expect "a hung clean run ends at the bound" 1 "clean run of $work/check.sh did not end within 2s" HANG_CLEAN=1 -- "bad:refused bad"
# A script that reports through compose_lib.sh fail() prints "<label>: <reason>"; a wrong
# message must still show that reason, though 30 container log lines push it out of the tail.
expect "a label reason line survives the log tail" 1 "check: the real reason" -- "labelled:other text"
# check.py exits with "pushtitle check: <reason>" (a space in the label) or, on an error it does
# not catch, a Python traceback; both must show though the log tail pushes them out (main
# 4b94304b CI run 43294646878 hid the reason of a failed v3 idonly run).
expect "a spaced label reason line survives the log tail" 1 "pushtitle check: the spaced reason" -- "spaced:other text"
expect "a traceback survives the log tail" 1 "TimeoutError: the traceback reason" -- "traceback:other text"
expect "a traceback keeps its frames" 1 'File "check.py", line 9' -- "traceback:other text"
expect "a traceback keeps its header" 1 "Traceback (most recent call last):" -- "traceback:other text"
# Go test output uses indented failure and test-log lines plus tab-separated package summaries.
expect "Go test log reason survives the log tail" 1 "live_test.go:61: the go test reason" -- "gotest:other text"
expect "Go subtest failure survives the log tail" 1 "--- FAIL: TestLive/sub" -- "gotest:other text"
expect "Go package failure survives the log tail" 1 $'FAIL\texample.com/m/a' -- "gotest:other text"
expect "Go compile reason survives the log tail" 1 "b/b_test.go:5:28: the compile reason" -- "gobuild:other text"
expect "Go build failure survives the log tail" 1 "[build failed]" -- "gobuild:other text"
expect "Go setup reason survives the log tail" 1 "the setup reason" -- "gosetup:other text"
expect "Go setup failure survives the log tail" 1 "[setup failed]" -- "gosetup:other text"
expect "slash label reason survives the log tail" 1 "testutil/pg: start shared container: the slash reason" -- "slashlabel:other text"
# Go module and workspace parse reasons include a module-file path and line number.
expect "Go module reason survives the log tail" 1 "go.mod:3: the go.mod reason" -- "gomod:other text"
expect "absolute Go module reason survives the log tail" 1 "/work/m/go.mod:5: the absolute reason" -- "gomod:other text"
expect "Go workspace reason survives the log tail" 1 "../go.work:3: the go.work reason" -- "gomod:other text"
expect_absent "Go module lookalike stays filtered" "notgo.mod:4" -- "gomod:other text"
# Container noise stays filtered from the reason prelude and falls outside the final log tail.
expect_absent "label noise stays outside the log tail" "api-1 | noise 5" -- "labelled:other text"
expect_absent "Go test noise stays outside the log tail" "api-1 | noise 5" -- "gotest:other text"
expect_absent "testcontainers setup log stays filtered" "Creating container for image x" -- "gotest:other text"
# A case that hangs after its reason line ends at the bound and still shows that reason.
expect "a hung case keeps its reason line" 1 "check: the hang reason" -- "hanglabelled:never"
expect_hangchild "a hung grandchild ignoring TERM ends under uutils-like timeout" 1 \
    PATH="$work/stub-bin:$PATH"
expect_hangchild "a hung grandchild ignoring TERM ends under host timeout" 0
# Each ps call takes a second, so the checks before the group signal outlast the grace of 1 second.
mkdir "$work/slow-bin"
real_ps=$(abs_command ps)
printf '%s\n' '#!/usr/bin/env bash' 'sleep 1' "exec '$real_ps' \"\$@\"" >"$work/slow-bin/ps"
chmod +x "$work/slow-bin/ps"
expect_hangchild "a hung grandchild ignoring TERM ends though ps is slow" 1 \
    PATH="$work/slow-bin:$work/stub-bin:$PATH"
expect_group_text "" "unreadable or empty group file /" "" "an empty group file is reported on stderr"
expect_group_text 0 "invalid process group" ""
expect_group_text 1 "invalid process group '1'" "" "process group 1 is refused without signalling"
expect_group_text 01 "invalid process group" ""
expect_group_text -1 "invalid process group" ""
expect_group_text 1x "invalid process group" ""
expect_group_text "2 3" "invalid process group" ""
cat >"$work/stub-bin/ps" <<'STUB'
#!/usr/bin/env bash
case "${2-}" in
pid=) [ "${STUB_KEEPER_ALIVE:-1}" = 1 ] || exit 1; printf '%s\n' "${4-99999999}" ;;
stat=) [ "${STUB_KEEPER_ALIVE:-1}" = 1 ] || exit 1; printf '%s\n' S ;;
pgid=)
    if [ "${4-}" = "${STUB_KEEPER_FILE_TEXT:-99999999}" ]; then
        printf '%s\n' "${STUB_PGID:-3}"
    elif [ "${STUB_OWN_PGID:-3}" = error ]; then
        exit 1
    else
        printf '%s\n' "${STUB_OWN_PGID:-3}"
    fi
    ;;
*) printf '%s\n' "${STUB_PGID:-3}" ;;
esac
STUB
chmod +x "$work/stub-bin/ps"
expect_group_text 2 "process group 2 was already gone" "-s KILL -- -2" "live keeper permits group signal" 12345
expect_group_text 4194305 "process group 4194305 was already gone" "-s KILL -- -4194305"
expect_group_text 2 "process group 2 was already gone" "" "gone keeper prevents group signal" 12345 stub 0
cat >"$work/stub-bin/ps" <<'STUB'
#!/usr/bin/env bash
case "${2-}" in
pid=) printf '%s\n' "${4-12345}" ;;
stat=) printf '%s\n' S ;;
pgid=) [ "${4-}" = "${STUB_KEEPER_FILE_TEXT:-99999999}" ] && printf '%s\n' 5 || printf '%s\n' 3 ;;
esac
STUB
expect_group_text 2 "process group 2 was already gone" "" "keeper in another group prevents group signal" 12345
cat >"$work/stub-bin/ps" <<'STUB'
#!/usr/bin/env bash
case "${2-}" in
pid=) printf '%s\n' "${4-12345}" ;;
stat=) printf '%s\n' Z+ ;;
pgid=) [ "${4-}" = "${STUB_KEEPER_FILE_TEXT:-99999999}" ] && printf '%s\n' "${STUB_PGID:-2}" || printf '%s\n' 3 ;;
esac
STUB
expect_group_text 2 "process group 2 was already gone" "" "ended keeper not yet reaped prevents group signal" 12345
cat >"$work/stub-bin/ps" <<'STUB'
#!/usr/bin/env bash
case "${2-}" in
pid=) printf '%s\n' "${4-12345}" ;;
stat=) printf '%s\n' S ;;
pgid=) [ "${4-}" = "${STUB_KEEPER_FILE_TEXT:-99999999}" ] && printf '%s\n' "${STUB_PGID:-4194305}" || exit 1 ;;
esac
STUB
expect_group_text 4194305 "cannot read own process group" "" \
    "unreadable own process group is refused without signalling" 12345 stub 1 error
cat >"$work/stub-bin/ps" <<'STUB'
#!/usr/bin/env bash
case "${2-}" in
pid=) printf '%s\n' "${4-12345}" ;;
stat=) printf '%s\n' S ;;
pgid=) [ "${4-}" = "${STUB_KEEPER_FILE_TEXT:-99999999}" ] && printf '%s\n' "${STUB_PGID:-4194305}" || printf '%s\n' x ;;
esac
STUB
expect_group_text 4194305 "invalid own process group 'x'" "" \
    "nondecimal own process group is refused without signalling" 12345 stub 1 x
cat >"$work/stub-bin/ps" <<'STUB'
#!/usr/bin/env bash
printf '  %s\n' 3
STUB
expect_group_text 3 "refusing own process group 3" "" "own process group is refused without signalling" 12345 stub 1 3
rm -f "$work/stub-bin/ps"
expect "PLANTED_GRACE 0 is refused" 1 "PLANTED_GRACE must be decimal 1 to 600" PLANTED_GRACE=0 -- "bad:refused bad"
expect "PLANTED_GRACE 601 is refused" 1 "PLANTED_GRACE must be decimal 1 to 600" PLANTED_GRACE=601 -- "bad:refused bad"
expect "PLANTED_GRACE abc is refused" 1 "PLANTED_GRACE must be decimal 1 to 600" PLANTED_GRACE=abc -- "bad:refused bad"
expect "empty PLANTED_GRACE is refused" 1 "PLANTED_GRACE must be decimal 1 to 600" PLANTED_GRACE="" -- "bad:refused bad"
expect "PLANTED_GRACE 600 is accepted" 0 "planted case bad refused: refused bad" PLANTED_GRACE=600 -- "bad:refused bad"
for seconds in 0 86401 2.5 1m -1; do
    expect "PLANTED_SECONDS $seconds is refused" 1 "PLANTED_SECONDS must be decimal 1 to 86400, got '$seconds'" \
        PLANTED_SECONDS="$seconds" -- "bad:refused bad"
done
expect "PLANTED_SECONDS 86400 is accepted" 0 "planted case bad refused: refused bad" PLANTED_SECONDS=86400 -- "bad:refused bad"
expect "limits 08 and 09 are decimal" 0 "planted case bad refused: refused bad" PLANTED_SECONDS=08 PLANTED_GRACE=09 -- "bad:refused bad"
# This timeout runs nothing and prints the grace, the limit and the wait of the keeper in seconds.
mkdir "$work/args-bin"
cat >"$work/args-bin/timeout" <<'STUB'
#!/usr/bin/env bash
echo "limits ${1#*=} $2 ${10}"
exit 1
STUB
chmod +x "$work/args-bin/timeout"
expect "the keeper outlasts a grace with a leading zero" 1 "planted case bad refused: limits 100 2 132" \
    PLANTED_GRACE=0100 PATH="$work/args-bin:$PATH" -- "bad:limits 100 2 132"
expect "the keeper outlasts a limit with a leading zero" 1 "planted case bad refused: limits 1 100 131" \
    PLANTED_SECONDS=0100 PLANTED_GRACE=1 PATH="$work/args-bin:$PATH" -- "bad:limits 1 100 131"
expect "no planted case is refused" 1 "no planted case" --
exit "$failed"
