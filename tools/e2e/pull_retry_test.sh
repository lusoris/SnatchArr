#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Cases for pull_retry.sh, the semgrep-scan timeout skip, setup-buildx QEMU deadline and inspect deadlines.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
helper=${PULL_RETRY_SOURCE:-$here/pull_retry.sh}
# shellcheck source=tools/e2e/pull_retry.sh
. "$helper"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
failed=0
export PULL_WAIT=0
INSPECT_DEADLINE_SECONDS=30
QEMU_DEADLINE_SECONDS=300

# fake_pull N: fails until it has been called N times, then succeeds; counts calls in $work/n.
# shellcheck disable=SC2329 # called through pull_retry
fake_pull() {
    local n
    n=$(($(cat "$work/n") + 1))
    echo "$n" >"$work/n"
    [ "$n" -ge "$1" ]
}

# expect NAME WANT_STATUS WANT_CALLS TRIES SUCCEED_ON: run pull_retry against fake_pull and check count.
expect() {
    local name=$1 want=$2 calls=$3 status=0
    echo 0 >"$work/n"
    PULL_TRIES=$4 pull_retry fake_pull "$5" 2>/dev/null || status=$?
    if [ "$status" = "$want" ] && [ "$(cat "$work/n")" = "$calls" ]; then
        echo "ok   $name"
    else
        echo "FAIL $name: status $status after $(cat "$work/n") calls, want $want after $calls" >&2
        failed=1
    fi
}

# build_notimeout_dir DIR: link sleep's directory plus mktemp, excluding timeout and container tools.
build_notimeout_dir() {
    local dir=$1 sleep_dir
    mkdir -p "$dir"
    sleep_dir=$(dirname "$(command -v sleep)")
    ln -sf "$sleep_dir"/* "$dir/"
    ln -sf "$(command -v mktemp)" "$dir/mktemp"
    rm -f "$dir/timeout" "$dir/gtimeout" "$dir/docker" "$dir/podman"
}

# fallback_case NAME WANT_STATUS MAX_SECONDS COMMAND...: in a fresh bash whose PATH has no timeout and
# no gtimeout, source pull_retry.sh and run COMMAND; require WANT_STATUS within MAX_SECONDS.
fallback_case() {
    local name=$1 want=$2 max=$3 status=0 start=$SECONDS
    shift 3
    # shellcheck disable=SC2016 # $1 and $@ expand in the inner bash, not here
    env PATH="$work/notimeout" PULL_TRIES=1 "$BASH" -c '. "$1" && shift && "$@"' fallback "$helper" "$@" \
        2>"$work/fallback-err" || status=$?
    if [ "$status" = "$want" ] && [ $((SECONDS - start)) -le "$max" ]; then
        echo "ok   $name"
    else
        echo "FAIL $name: status $status after $((SECONDS - start))s, want $want within ${max}s: $(cat "$work/fallback-err")" >&2
        failed=1
    fi
}

# check_fallback_deadline: without GNU timeout, sourcing pull_retry.sh still gives every caller a deadline.
check_fallback_deadline() {
    build_notimeout_dir "$work/notimeout"
    fallback_case "fallback ends a hung program with 124" 124 10 timeout 1 sleep 30
    fallback_case "fallback passes the program's status" 3 10 timeout 5 sh -c 'exit 3'
    fallback_case "fallback kills a program that ignores TERM after --kill-after" 124 10 \
        timeout --kill-after=1 1 sh -c 'trap "" TERM; exec sleep 30'
    fallback_case "fallback: pull_retry timeout N runs the pull" 0 10 pull_retry timeout 5 true
    fallback_case "fallback: duration 0 sets no deadline" 0 10 timeout 0 true
    fallback_case "fallback refuses a duration that is not whole seconds" 125 10 timeout 1m true
    fallback_case "fallback refuses a combined 5:1:2 duration pair" 125 10 timeout --kill-after=1:2 5 true
    fallback_case "fallback refuses an empty kill-after" 125 10 timeout --kill-after= 5 true
    fallback_case "fallback accepts a split -k operand" 0 10 timeout -k 1 5 true
    fallback_case "fallback accepts an attached -k operand" 0 10 timeout -k1 5 true
    fallback_case "fallback accepts a split --kill-after operand" 0 10 timeout --kill-after 1 5 true
}

# check_fallback_errexit: in a set -e shell a watchdog stopped after its first sleep has ended still exits
# cleanly and in silence. The replaced pull_retry_signal holds it there until the stop has come.
check_fallback_errexit() {
    local status=0 out script
    # shellcheck disable=SC2016 # $1 and $2 expand in the inner bash, not here
    script='. "$1"; pull_retry_signal() { kill "-$1" "$2" && sleep 1; }; timeout 1 sleep 30'
    out=$(env PATH="$work/notimeout" "$BASH" -ec "$script" errexit-case "$helper" 2>&1) || status=$?
    if [ "$status" -eq 124 ] && [ -z "$out" ]; then
        echo "ok   fallback is silent in a set -e shell"
    else
        echo "FAIL fallback in a set -e shell: status $status, output: $out" >&2
        failed=1
    fi
}

# check_gtimeout_preferred: with gtimeout on PATH and no timeout, sourcing pull_retry.sh uses gtimeout.
check_gtimeout_preferred() {
    local status=0
    mkdir -p "$work/gtimeout-bin"
    printf '#!/bin/sh\necho gtimeout >>"%s/gtimeout-calls"\nshift\nexec "$@"\n' "$work" >"$work/gtimeout-bin/gtimeout"
    chmod +x "$work/gtimeout-bin/gtimeout"
    : >"$work/gtimeout-calls"
    # shellcheck disable=SC2016 # $1 expands in the inner bash, not here
    env PATH="$work/gtimeout-bin:$work/notimeout" "$BASH" -c '. "$1" && timeout 5 true' gtimeout-case "$helper" || status=$?
    if [ "$status" -eq 0 ] && grep -qx gtimeout "$work/gtimeout-calls"; then
        echo "ok   gtimeout is used when timeout is absent"
    else
        echo "FAIL gtimeout: status $status, calls: $(cat "$work/gtimeout-calls")" >&2
        failed=1
    fi
}

# check_missing_timeout: require pull_retry timeout ... to return 127 immediately when timeout is absent.
check_missing_timeout() {
    local status=0 want_msg='pull_retry: timeout is not on PATH; a pull needs a deadline (install GNU coreutils)'
    local name=${1:-missing timeout fails without retrying}
    build_notimeout_dir "$work/notimeout"
    printf '#!/bin/sh\necho called >>"%s/calls"\n' "$work" >"$work/stub_cmd"
    chmod +x "$work/stub_cmd"
    : >"$work/calls"
    (unset -f timeout; PATH="$work/notimeout" PULL_TRIES=4 pull_retry timeout 10 "$work/stub_cmd") 2>"$work/err" || status=$?
    if [ "$status" -eq 127 ] && [ ! -s "$work/calls" ] && grep -Fq -- "$want_msg" "$work/err"; then
        echo "ok   $name"
    else
        echo "FAIL $name: status $status, calls $(wc -l <"$work/calls"), err: $(cat "$work/err")" >&2
        failed=1
    fi
}

# check_semgrep_timeout_skip: require Makefile semgrep-scan to skip cleanly when timeout is absent.
check_semgrep_timeout_skip() {
    local status=0 out recipe want='semgrep-scan: skipped: timeout is not on PATH (the image pull needs a deadline)'
    mkdir -p "$work/stub-docker"
    printf '#!/bin/sh\necho stub-docker >>"%s/docker-calls"\nexit 1\n' "$work" >"$work/stub-docker/docker"
    chmod +x "$work/stub-docker/docker"
    : >"$work/docker-calls"
    recipe=$(awk '/^semgrep-scan:/ { in_t=1; next } in_t && /^\t/ { sub(/^\t/, ""); gsub(/\$\$/, "$"); print; next } in_t && NF { exit }' "$root/Makefile")
    out=$(cd "$root" && PATH="$work/stub-docker:$work/notimeout" /bin/sh -ec "$recipe" 2>&1) || status=$?
    if [ "$status" -eq 0 ] && [ ! -s "$work/docker-calls" ] && grep -Fq -- "$want" <<<"$out"; then
        echo "ok   semgrep-scan skips when timeout is absent"
    else
        echo "FAIL semgrep-scan skip: status $status, out: $out" >&2
        failed=1
    fi
}

# check_qemu_and_inspect_deadlines: require bounded QEMU install and bounded docker image inspect lines.
check_qemu_and_inspect_deadlines() {
    local action="$root/.github/actions/setup-buildx/action.yml" script ok_all=1
    local want_qemu="run: timeout $QEMU_DEADLINE_SECONDS docker run --rm --privileged --pull never \"\$BINFMT_IMAGE\" --install all"
    if grep -Fq -- "$want_qemu" "$action"; then
        echo "ok   setup-buildx QEMU step carries ${QEMU_DEADLINE_SECONDS}s deadline"
    else
        echo "FAIL setup-buildx QEMU step missing ${QEMU_DEADLINE_SECONDS}s deadline" >&2
        failed=1
    fi
    for script in tools/ci/workflow-check.sh tools/deploy/kubeconform.sh tools/e2e/postgres.sh tools/e2e/web_visual.sh; do
        if ! grep -Eq "timeout ${INSPECT_DEADLINE_SECONDS} (\"\\\$DOCKER\"|docker) image inspect .*\\|\\|" "$root/$script"; then
            echo "FAIL $script missing timeout ${INSPECT_DEADLINE_SECONDS} before image inspect" >&2
            ok_all=0
            failed=1
        fi
    done
    if [ "$ok_all" -eq 1 ]; then
        echo "ok   all four image inspect calls carry ${INSPECT_DEADLINE_SECONDS}s deadline"
    fi
}

# check_split_tool_dirs: model macOS's separate /bin/sleep and /usr/bin/mktemp on any host.
check_split_tool_dirs() (
    local tool status=0
    mkdir -p "$work/split-bin"
    for tool in sleep sh rm; do
        ln -s "$(builtin command -v "$tool")" "$work/split-bin/$tool"
    done
    # shellcheck disable=SC2329 # build_notimeout_dir calls this command lookup override.
    # command: answer the sleep lookup with the split-bin copy, defer every other lookup to the builtin.
    command() {
        if [ "$*" = '-v sleep' ]; then
            printf '%s\n' "$work/split-bin/sleep"
        else
            builtin command "$@"
        fi
    }
    build_notimeout_dir "$work/split-path"
    # shellcheck disable=SC2016 # Expanded by the fresh shell.
    env PATH="$work/split-path" "$BASH" -c '. "$1"; timeout 5 true' split "$helper" || status=$?
    if [ "$status" -eq 0 ]; then
        echo 'ok   fallback with split sleep and mktemp directories'
    else
        echo "FAIL split sleep and mktemp directories: status $status" >&2
        return 1
    fi
)

# check_inherited_timeout: model the function installed when GNU timeout is initially absent.
check_inherited_timeout() (
    failed=0
    # shellcheck disable=SC2329 # pull_retry discovers this inherited function by name.
    # timeout: stand in for an inherited GNU timeout by delegating to pull_retry_deadline.
    timeout() { pull_retry_deadline "$@"; }
    check_missing_timeout 'inherited timeout function removed'
    [ "$failed" -eq 0 ]
)

# check_missing_operand: a subprocess deadline catches a non-progressing shift even under retry.
check_missing_operand() {
    python3 - "$helper" <<'PY'
import os
import signal
import subprocess
import sys
script = '. "$1"; PULL_TRIES=1 PULL_WAIT=0; if [ "$2" = retry ]; then pull_retry pull_retry_deadline "$3"; else pull_retry_deadline "$3"; fi'
failed = False
cases = [(mode, opt) for mode in ('retry', 'direct') for opt in ('-k', '--kill-after', '--kill-after=')]
for mode, option in cases:
    want = 1 if mode == 'retry' else 125
    with subprocess.Popen(['bash', '-c', script, 'missing-operand', sys.argv[1], mode, option],
                          stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                          start_new_session=True) as child:
        try:
            _, err = child.communicate(timeout=2)
        except subprocess.TimeoutExpired:
            os.killpg(child.pid, signal.SIGKILL)
            _ = child.communicate()
            print(f'FAIL fallback missing operand {mode} {option}: hung', flush=True)
            failed = True
            continue
        if child.returncode != want or b'pull_retry_deadline:' not in err:
            print(f'FAIL fallback missing operand {mode} {option}: {child.returncode} {err!r}')
            failed = True
        else:
            print(f'ok   fallback missing operand {mode} {option}')
sys.exit(int(failed))
PY
}

# check_fallback_stdin: a positive deadline keeps the caller's stdin for the command (an asynchronous
# subshell would read /dev/null).
check_fallback_stdin() {
    local got rc=0
    build_notimeout_dir "$work/notimeout"
    ln -sf "$(command -v cat)" "$work/notimeout/cat"
    printf 'caller-input\n' >"$work/stdin-in"
    # shellcheck disable=SC2016 # $1 expands in the inner bash, not here
    got=$(env PATH="$work/notimeout" "$BASH" -c '. "$1"; timeout 5 cat' stdin-case "$helper" <"$work/stdin-in" 2>&1) || rc=$?
    if [ "$rc" -eq 0 ] && [ "$got" = caller-input ]; then
        echo "ok   fallback keeps the caller's stdin"
    else
        echo "FAIL fallback stdin: rc $rc, got '$got'" >&2
        failed=1
    fi
}

# check_watchdog_marker_failure: a marker that cannot be written must not stop the watchdog from
# signalling, even in a set -e shell.
check_watchdog_marker_failure() {
    local status=0 gone=no
    # shellcheck disable=SC2016 # expands in the inner bash
    env "$BASH" -ec '. "$1"; sleep 4217 & pid=$!; pull_retry_deadline_watch 1 0 /nonexistent-dir/marker "$pid" & wait "$!" || true; if kill -0 "$pid" 2>/dev/null; then kill -KILL "$pid"; exit 9; fi' marker-case "$helper" 2>/dev/null || status=$?
    [ "$status" -eq 0 ] && gone=yes
    if [ "$gone" = yes ]; then
        echo "ok   watchdog signals when the marker write fails"
    else
        echo "FAIL watchdog marker write failure: status $status" >&2
        failed=1
    fi
}

# check_fallback_traps_kept: the caller's INT and TERM traps are the same after a deadline call, and no eval runs.
check_fallback_traps_kept() {
    local got
    build_notimeout_dir "$work/notimeout"
    # shellcheck disable=SC2016 # expands in the inner bash
    got=$(env PATH="$work/notimeout" "$BASH" -c 'trap "echo mine" INT; . "$1"; timeout 5 true; trap -p INT; trap -p TERM' traps-case "$helper" 2>&1)
    if [ "$got" = "trap -- 'echo mine' SIGINT" ] && ! grep -Eq '^[[:space:]]*(eval|exec "\$@")?[[:space:]]*eval[[:space:]]' "$helper"; then
        echo "ok   fallback keeps the caller's traps and uses no eval"
    else
        echo "FAIL fallback traps: $got" >&2
        failed=1
    fi
}

# check_fallback_interrupt: SIGINT to the caller leaves no watchdog and no marker behind.
check_fallback_interrupt() {
    build_notimeout_dir "$work/notimeout"
    mkdir -p "$work/intr-tmp"
    python3 -I - "$helper" "$work/notimeout" "$work/intr-tmp" <<'PY' || failed=1
import os, signal, subprocess, sys, time
helper, path, tmp = sys.argv[1:4]
env = dict(os.environ, PATH=path, TMPDIR=tmp)
child = subprocess.Popen(['bash', '-c', '. "$1"; timeout 4219 sleep 4218', 'intr', helper], env=env, start_new_session=True)
time.sleep(1.5)
os.killpg(child.pid, signal.SIGINT)  # the terminal's Ctrl-C reaches the whole foreground group
try:
    child.wait(timeout=10)
except subprocess.TimeoutExpired:
    os.killpg(child.pid, signal.SIGKILL)
    print('FAIL fallback interrupt: caller did not exit')
    sys.exit(1)
time.sleep(0.5)
left = []
for pid in filter(str.isdigit, os.listdir('/proc')):
    try:
        cmd = open(f'/proc/{pid}/cmdline', 'rb').read().split(b'\0')
    except OSError:
        continue
    if cmd[:2] in ([b'sleep', b'4218'], [b'sleep', b'4219']):
        left.append(int(pid))
for pid in left:
    os.kill(pid, signal.SIGKILL)
if left or os.listdir(tmp):
    print(f'FAIL fallback interrupt: leftover processes {left}, files {os.listdir(tmp)}')
    sys.exit(1)
print('ok   fallback interrupt leaves no watchdog or marker')
PY
}

expect "first try succeeds" 0 1 4 1
expect "last allowed try succeeds" 0 4 4 4
expect "never succeeds: refused after the bound" 1 4 4 99
expect "one try allowed, it fails" 1 1 1 2
# A docker compose call that hangs ends at DC_SECONDS with status 124 (a fake docker sleeps).
mkdir "$work/bin"
printf '#!/bin/sh\nexec sleep 30\n' >"$work/bin/docker"
chmod +x "$work/bin/docker"
start=$SECONDS
status=0
PATH="$work/bin:$PATH" DC_SECONDS=1 compose pull --quiet || status=$?
if [ "$status" = 124 ] && [ $((SECONDS - start)) -lt 10 ]; then
    echo "ok   a hung compose call ends at the bound"
else
    echo "FAIL a hung compose call: status $status after $((SECONDS - start))s, want 124 within 10s" >&2
    failed=1
fi
check_missing_timeout
check_fallback_deadline
check_fallback_errexit
check_fallback_stdin
check_watchdog_marker_failure
check_fallback_traps_kept
check_fallback_interrupt
check_gtimeout_preferred
check_semgrep_timeout_skip
check_qemu_and_inspect_deadlines
check_split_tool_dirs || failed=1
check_inherited_timeout || failed=1
check_missing_operand || failed=1
exit "$failed"
