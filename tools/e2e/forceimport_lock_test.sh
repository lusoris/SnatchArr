#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# One force-import run per host (PR 1521 review: two client targets started at once by make -j
# collide on the fixed ports): the harness must take the host lock before its first docker
# call. No Docker needed: a stub docker first on PATH logs its arguments and fails, so a run
# that gets the lock stops at its first image pull (PULL_TRIES=1, no retry pause).
#
#   held   a live process holds the lock: the run is refused after the bound, never calls
#          docker and leaves the holder's lock in place
#   stale  the lock names a finished process: the run takes it over, reaches docker and
#          releases the lock on exit
#   bare   the lock has no pid file (its holder was killed between mkdir and the pid write):
#          the run takes it over after MKDIR_LOCK_BARE_SECONDS, reaches docker and releases it
#   stuck  the lock names a finished process but sits in read-only directories, as another
#          user's lock under a sticky /tmp: the run gives up after the bound instead of spinning
#   free   no lock: the run reaches docker and releases the lock on exit
#
#   tools/e2e/forceimport_lock_test.sh
#
# SNATCHARR_FORCEIMPORT_HARNESS names another harness to check (planted cases); default
# tools/e2e/forceimport_live.sh. Exit status: 0 every case holds, 1 otherwise.
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
harness=${SNATCHARR_FORCEIMPORT_HARNESS:-$root/tools/e2e/forceimport_live.sh}
tmp=$(mktemp -d)
trap 'chmod -R u+w "$tmp" 2>/dev/null; rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin"
cat >"$tmp/bin/docker" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_DOCKER_LOG"
exit 1
EOF
chmod +x "$tmp/bin/docker"
lock="$tmp/forceimport.lock"
failed=0

# run CASE: run the harness against the lock, ended after 30 s; sets out (its output), rc (124
# when it was ended) and calls (docker calls).
run() {
    : >"$tmp/$1.docker"
    rc=0
    out=$(PATH="$tmp/bin:$PATH" STUB_DOCKER_LOG="$tmp/$1.docker" PULL_TRIES=1 \
        SNATCHARR_FORCEIMPORT_LOCK="$lock" SNATCHARR_FORCEIMPORT_LOCK_SECONDS=1 MKDIR_LOCK_BARE_SECONDS=1 \
        timeout 30 bash "$harness" 2>&1) || rc=$?
    calls=$(wc -l <"$tmp/$1.docker")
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

mkdir "$lock"
printf '%s\n' "$$" >"$lock/pid"
run held
why=""
if [ "$rc" -eq 0 ]; then why="the run passed"; fi
if [ "$calls" -ne 0 ]; then why="docker called $calls times while the lock was held"; fi
if [ -z "$why" ] && ! grep -q -F -e "held for 1s" <<<"$out"; then why="no held-for-1s message"; fi
if [ -z "$why" ] && [ ! -d "$lock" ]; then why="the refused run removed the lock of the holder"; fi
verdict held "$why"
rm -rf "$lock"

sh -c 'exit 0' &
dead=$!
wait "$dead"
mkdir "$lock"
printf '%s\n' "$dead" >"$lock/pid"
run stale
why=""
if ! grep -q -F -e "took over" <<<"$out"; then why="no took-over note"; fi
if [ -z "$why" ] && [ "$calls" -eq 0 ]; then why="docker never called"; fi
if [ -z "$why" ] && [ -d "$lock" ]; then why="lock left after the run"; fi
verdict stale "$why"
rm -rf "$lock"

mkdir "$lock"
run bare
why=""
if ! grep -q -F -e "left without a pid file" <<<"$out"; then why="no takeover note for the lock without a pid file"; fi
if [ -z "$why" ] && [ "$calls" -eq 0 ]; then why="docker never called"; fi
if [ -z "$why" ] && [ -d "$lock" ]; then why="lock left after the run"; fi
verdict bare "$why"
rm -rf "$lock"

if [ "$(id -u)" -eq 0 ]; then
    echo "skip stuck: root writes into read-only directories, so the lock cannot be made unremovable"
else
    free_lock=$lock
    lock="$tmp/ro/forceimport.lock"
    mkdir -p "$lock"
    printf '%s\n' "$dead" >"$lock/pid"
    chmod 555 "$lock" "$tmp/ro"
    run stuck
    why=""
    if [ "$rc" -eq 124 ]; then why="the run still waited after 30 s, past its 1 s bound"; fi
    if [ -z "$why" ] && [ "$rc" -eq 0 ]; then why="the run passed"; fi
    if [ -z "$why" ] && [ "$calls" -ne 0 ]; then why="docker called $calls times without the lock"; fi
    if [ -z "$why" ] && ! grep -q -F -e "held for 1s" <<<"$out"; then why="no held-for-1s message"; fi
    verdict stuck "$why"
    chmod 755 "$tmp/ro" "$lock"
    lock=$free_lock
fi

run free
why=""
if [ "$calls" -eq 0 ]; then why="docker never called"; fi
if [ -z "$why" ] && [ -d "$lock" ]; then why="lock left after the run"; fi
verdict free "$why"
exit "$failed"
