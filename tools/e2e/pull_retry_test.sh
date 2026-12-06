#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Cases for pull_retry.sh, the semgrep-scan timeout skip, setup-buildx QEMU deadline and inspect deadlines.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
# shellcheck source=tools/e2e/pull_retry.sh
. "$here/pull_retry.sh"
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

# build_notimeout_dir DIR: populate DIR with symlinks from sleep's directory except timeout.
build_notimeout_dir() {
    local dir=$1 sleep_dir
    mkdir -p "$dir"
    sleep_dir=$(dirname "$(command -v sleep)")
    ln -sf "$sleep_dir"/* "$dir/"
    rm -f "$dir/timeout" "$dir/docker" "$dir/podman"
}

# check_missing_timeout: require pull_retry timeout ... to return 127 immediately when timeout is absent.
check_missing_timeout() {
    local status=0 want_msg='pull_retry: timeout is not on PATH; a pull needs a deadline (install GNU coreutils)'
    build_notimeout_dir "$work/notimeout"
    printf '#!/bin/sh\necho called >>"%s/calls"\n' "$work" >"$work/stub_cmd"
    chmod +x "$work/stub_cmd"
    : >"$work/calls"
    (PATH="$work/notimeout" PULL_TRIES=4 pull_retry timeout 10 "$work/stub_cmd") 2>"$work/err" || status=$?
    if [ "$status" -eq 127 ] && [ ! -s "$work/calls" ] && grep -Fq -- "$want_msg" "$work/err"; then
        echo "ok   missing timeout fails without retrying"
    else
        echo "FAIL missing timeout: status $status, calls $(wc -l <"$work/calls"), err: $(cat "$work/err")" >&2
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
    if [ "$status" -eq 0 ] && [ ! -s "$work/docker-calls" ] && printf '%s\n' "$out" | grep -Fq -- "$want"; then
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
check_semgrep_timeout_skip
check_qemu_and_inspect_deadlines
exit "$failed"
