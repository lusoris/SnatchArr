#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Cases for tools/ci/file_lock.sh, each in a fresh sh that sources it:
#
#   held      a live holder: the waiter fails after its 1 s bound and names the holder's process
#   killed    the holder was killed with SIGKILL: the lock is free at once, nothing taken over
#   child     the holder exited but a child it started still runs: the lock stays held until
#             that child ends
#   unlock    the holder called file_unlock and still runs: the lock is free
#   no-fcntl  a python3 without fcntl: file_lock returns 2 and says why
#   no-file   LOCK cannot be opened (a directory): file_lock returns 2, the shell keeps running
#   bad-bound SECONDS is not a whole number: file_lock returns 2
#
#   tools/ci/file_lock_test.sh
#
# FILE_LOCK_LIB names another library to check (planted cases); default tools/ci/file_lock.sh.
# Needs python3 with fcntl (Linux, macOS). Exit status: 0 every case holds, 1 otherwise.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=tools/ci/test_lib.sh
. "$HERE/test_lib.sh"
lib=${FILE_LOCK_LIB:-$HERE/file_lock.sh}
tmp=$(mktemp -d)
holder=""
trap '[ -z "$holder" ] || kill -9 "$holder" 2>/dev/null; rm -rf "$tmp"' EXIT
lock="$tmp/test.flock"
failed=0

# verdict CASE WHY: print ok, or FAIL with WHY.
verdict() {
    if [ -z "$2" ]; then
        echo "ok   $1"
        return 0
    fi
    echo "FAIL $1: $2" >&2
    failed=1
}

# take SECONDS: a fresh sh takes the lock with this bound and exits; sets rc and err (its stderr).
take() {
    rc=0
    err=$(sh -c '. "$1"; file_lock "$2" "$3"' sh "$lib" "$lock" "$1" 2>&1 >/dev/null) || rc=$?
}

# hold PROGRAM: start a sh that takes the lock, touches $tmp/held, then runs PROGRAM, in which $3
# is that path; sets holder to its process id once held. 1 when it did not hold the lock within 5 s.
hold() {
    rm -f "$tmp/held"
    sh -c '. "$1"; file_lock "$2" 5 || exit 9; : >"$3"; eval "$4"' sh "$lib" "$lock" "$tmp/held" "$1" &
    holder=$!
    for _ in $(seq 1 50); do
        if [ -f "$tmp/held" ]; then
            return 0
        fi
        sleep 0.1
    done
    return 1
}

# stop CASE: kill the holder with SIGKILL and reap it; a FAIL for CASE when it had ended another way.
stop() {
    local rc=0
    kill -9 "$holder" 2>/dev/null || rc=$?
    wait "$holder" 2>/dev/null || rc=$?
    holder=""
    if [ "$rc" -ne 137 ]; then
        verdict "$1" "the holder ended with status $rc, not by the test's SIGKILL"
    fi
}

why=""
if ! hold 'exec sleep 60'; then why="the holder never got the lock"; fi
start=$SECONDS
take 1
took=$((SECONDS - start))
if [ -z "$why" ] && [ "$rc" -ne 1 ]; then why="rc $rc, want 1 while held"; fi
if [ -z "$why" ] && ! grep -q -F -e "held for 1s by process $holder" <<<"$err"; then why="no 'held for 1s by process $holder' in: $err"; fi
if [ -z "$why" ] && [ "$took" -gt 4 ]; then why="the waiter took ${took}s past its 1 s bound"; fi
verdict held "$why"

stop held
take 0
why=""
if [ "$rc" -ne 0 ]; then why="rc $rc after the holder was killed: $err"; fi
verdict killed "$why"

why=""
# shellcheck disable=SC2016 # expanded by the holder's shell
if ! hold 'sleep 60 & echo $! >"$3.child"; exit 0'; then why="the holder never got the lock"; fi
if [ -z "$why" ] && ! wait "$holder"; then why="the holder failed before it left its child running"; fi
holder=""
child=""
if [ -f "$tmp/held.child" ]; then
    read -r child <"$tmp/held.child"
fi
take 0
if [ -z "$why" ] && [ "$rc" -ne 1 ]; then why="rc $rc while the child of the holder runs, want 1"; fi
if [ -z "$child" ]; then
    why=${why:-"the holder wrote no process id of its child"}
elif ! kill -9 "$child" 2>/dev/null; then
    why=${why:-"the child $child had ended before the test ended it"}
fi
sleep 0.2
take 0
if [ -z "$why" ] && [ "$rc" -ne 0 ]; then why="rc $rc after the child ended: $err"; fi
verdict child "$why"

why=""
# shellcheck disable=SC2016 # expanded by the holder's shell
if ! hold 'file_unlock; : >"$3.unlocked"; exec sleep 60'; then why="the holder never got the lock"; fi
for _ in $(seq 1 50); do
    if [ -f "$tmp/held.unlocked" ]; then
        break
    fi
    sleep 0.1
done
take 0
if [ -z "$why" ] && [ "$rc" -ne 0 ]; then why="rc $rc after file_unlock: $err"; fi
verdict unlock "$why"
stop unlock

mkdir -p "$tmp/nofcntl"
# abs_command: an absolute path, whatever PATH entry found python3 (the stand-in runs from another directory).
real_python=$(abs_command python3) || { echo "FAIL no-fcntl: no absolute path to python3" >&2; exit 1; }
cat >"$tmp/nofcntl/python3" <<EOF
#!/bin/sh
# python3 stand-in: runs the -I -c program of file_lock with the fcntl module hidden.
[ "\$1" = -I ] && [ "\$2" = -c ] || exit 97
code=\$3
shift 3
exec "$real_python" -I -c "import sys
sys.modules['fcntl'] = None
\$code" "\$@"
EOF
chmod +x "$tmp/nofcntl/python3"
rc=0
err=$(PATH="$tmp/nofcntl:$PATH" sh -c '. "$1"; file_lock "$2" 0' sh "$lib" "$lock" 2>&1 >/dev/null) || rc=$?
why=""
if [ "$rc" -ne 2 ]; then why="rc $rc, want 2"; fi
if [ -z "$why" ] && ! grep -q -F -e "needs fcntl.flock" <<<"$err"; then why="no 'needs fcntl.flock' in: $err"; fi
verdict no-fcntl "$why"

mkdir -p "$tmp/dir.flock"
rc=0
out=$(sh -c '. "$1"; file_lock "$2" 0; echo "rc=$?"' sh "$lib" "$tmp/dir.flock" 2>&1) || rc=$?
why=""
if [ "$rc" -ne 0 ]; then why="the shell ended with $rc instead of returning"; fi
if [ -z "$why" ] && ! grep -q -F -e "rc=2" <<<"$out"; then why="no rc=2 in: $out"; fi
if [ -z "$why" ] && ! grep -q -F -e "cannot open the lock file" <<<"$out"; then why="no 'cannot open the lock file' in: $out"; fi
verdict no-file "$why"

take 1s
why=""
if [ "$rc" -ne 2 ]; then why="rc $rc, want 2"; fi
if [ -z "$why" ] && ! grep -q -F -e "whole number" <<<"$err"; then why="no 'whole number' in: $err"; fi
verdict bad-bound "$why"

exit "$failed"
