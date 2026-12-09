#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# One force-import run per host (PR 1521 review: two client targets started at once by make -j
# collide on the fixed ports): the harness must take the host lock (tools/ci/file_lock.sh)
# before its first docker call. No Docker needed: a stub docker first on PATH logs its
# arguments and fails, so a run that gets the lock stops at its first image pull (PULL_TRIES=1,
# no retry pause).
#
#   held    a live process holds the lock: the run is refused after the bound, never calls
#           docker and leaves the holder's lock in place
#   killed  the holder was killed with SIGKILL: the run gets the lock at once, reaches docker
#           and leaves the lock free on exit
#   free    no holder: the run reaches docker and leaves the lock free on exit
#
#   tools/e2e/forceimport_lock_test.sh
#
# SNATCHARR_FORCEIMPORT_HARNESS names another harness to check (planted cases); default
# tools/e2e/forceimport_live.sh. Exit status: 0 every case holds, 1 otherwise.
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
harness=${SNATCHARR_FORCEIMPORT_HARNESS:-$root/tools/e2e/forceimport_live.sh}
lib=$root/tools/ci/file_lock.sh
tmp=$(mktemp -d)
holder=""
trap '[ -z "$holder" ] || kill -9 "$holder" 2>/dev/null; rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin"
cat >"$tmp/bin/docker" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_DOCKER_LOG"
exit 1
EOF
chmod +x "$tmp/bin/docker"
lock="$tmp/forceimport.flock"
failed=0

# run CASE: run the harness against the lock, ended after 30 s; sets out (its output), rc (124
# when it was ended) and calls (docker calls).
run() {
    : >"$tmp/$1.docker"
    rc=0
    out=$(PATH="$tmp/bin:$PATH" STUB_DOCKER_LOG="$tmp/$1.docker" PULL_TRIES=1 \
        SNATCHARR_FORCEIMPORT_LOCK="$lock" SNATCHARR_FORCEIMPORT_LOCK_SECONDS=1 \
        timeout 30 bash "$harness" 2>&1) || rc=$?
    calls=$(wc -l <"$tmp/$1.docker")
}

# lock_free: 0 when a fresh sh gets the lock at once (it releases it on exit).
lock_free() {
    sh -c '. "$1"; file_lock "$2" 0' sh "$lib" "$lock" 2>/dev/null
}

# verdict CASE WHY: print ok, or FAIL with WHY and the run's last output lines.
verdict() {
    if [ -z "$2" ]; then
        echo "ok   $1"
        return 0
    fi
    echo "FAIL $1: $2" >&2
    tail -n 5 <<<"$out" | sed 's/^/  /' >&2
    failed=1
}

rm -f "$tmp/held"
sh -c '. "$1"; file_lock "$2" 5 || exit 9; : >"$3"; exec sleep 60' sh "$lib" "$lock" "$tmp/held" &
holder=$!
for _ in $(seq 1 50); do
    if [ -f "$tmp/held" ]; then
        break
    fi
    sleep 0.1
done
out=""
why=""
if [ ! -f "$tmp/held" ]; then why="the holder never got the lock"; fi
if [ -z "$why" ]; then
    run held
    if [ "$rc" -eq 0 ]; then why="the run passed"; fi
    if [ "$calls" -ne 0 ]; then why="docker called $calls times while the lock was held"; fi
    if [ -z "$why" ] && ! grep -q -F -e "held for 1s" <<<"$out"; then why="no held-for-1s message"; fi
    if [ -z "$why" ] && lock_free; then why="the refused run released the holder's lock"; fi
fi
verdict held "$why"

holder_rc=0
kill -9 "$holder" 2>/dev/null || holder_rc=$?
wait "$holder" 2>/dev/null || holder_rc=$?
holder=""
run killed
why=""
if [ "$holder_rc" -ne 137 ]; then why="the holder ended with status $holder_rc, not by the test's SIGKILL"; fi
if [ -z "$why" ] && [ "$calls" -eq 0 ]; then why="docker never called after the holder was killed"; fi
if [ -z "$why" ] && ! lock_free; then why="lock still held after the run"; fi
verdict killed "$why"

run free
why=""
if [ "$calls" -eq 0 ]; then why="docker never called"; fi
if [ -z "$why" ] && ! lock_free; then why="lock still held after the run"; fi
verdict free "$why"
exit "$failed"
