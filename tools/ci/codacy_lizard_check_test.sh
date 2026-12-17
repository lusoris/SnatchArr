#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Plant unusable Lizard cache entries; the wrapper must rebuild each one and reuse a usable one without
# a write. Planted interpreters and a planted `python3 -m venv` keep every case but the first offline:
# two wrappers on one empty cache must leave one environment, a wrapper must not move an environment
# while another holds the cache lock, and a failed or interrupted install must leave nothing behind. Also check that its pip call sets a socket timeout and a retry count, and that
# workflows-verify takes the base ref of the shrink check from LIZARD_BASE_REF, which CI sets as it
# sets OPENGREP_BASE_REF. Every wait runs under tools/ci/run_bounded.py.
set -euo pipefail

# Keep the Windows POSIX patterns in sync with codacy_lizard_check.sh.
case "$(uname -s)" in
  MINGW* | MSYS* | CYGWIN*)
    echo "codacy-lizard: skipped: this POSIX wrapper cannot use Windows venv Scripts" >&2
    exit 0
    ;;
esac

HERE=$(cd "$(dirname "$0")" && pwd)
wrapper=$HERE/codacy_lizard_check.sh
requirements=$HERE/../lizard/requirements.txt
root=$(cd "$HERE/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

requirements_hash=$(python3 -I -c 'import hashlib, sys; print(hashlib.sha256(open(sys.argv[1], "rb").read()).hexdigest()[:12])' "$requirements")

# fail MESSAGE: print MESSAGE on stderr and end the suite with exit 1.
fail() {
    echo "codacy_lizard_check_test: $*" >&2
    exit 1
}
# bounded SECONDS COMMAND...: run COMMAND through run_bounded.py, which ends it after the limit.
bounded() {
    python3 -I "$HERE/run_bounded.py" "$@"
}
# Names directly inside a cache directory, dot entries included, except the cache lock file.
entries() {
    local name
    for name in $(cd "$1" && ls -A); do
        [ "$name" = .lizard.lock ] || printf '%s\n' "$name"
    done
}
# usable_env DIR: true when the interpreter of the environment DIR imports every required module.
usable_env() {
    "$1/bin/python" -I -c 'import lizard, pathspec, pygments, yaml' > /dev/null 2>&1
}

# Planted tooling: `python3 -m venv DIR` writes DIR/bin/python from $fake/interpreter, which stands
# for a venv. Its imports succeed once its planted pip ran; the planted pip logs its arguments, waits
# for FAKE_PEERS peers to arrive, and then succeeds, fails (FAKE_PIP=fail) or hangs (FAKE_PIP=hang).
real_python3=$(command -v python3)
fake=$work/fake
mkdir -p "$fake/bin"
cat > "$fake/bin/python3" <<'SH'
#!/bin/sh
if [ "$1 $2" = '-m venv' ]; then
  mkdir -p "$3/bin"
  cp "$FAKE_INTERPRETER" "$3/bin/python"
  chmod +x "$3/bin/python"
  # FAKE_MUTATE_REQ: change the requirements file after the wrapper keyed the cache, before pip.
  [ -z "${FAKE_MUTATE_REQ:-}" ] || echo '# changed after keying' >> "$FAKE_MUTATE_REQ"
  exit 0
fi
exec "$REAL_PYTHON3" "$@"
SH
cat > "$fake/interpreter" <<'SH'
#!/bin/sh
env_dir=${0%/*}/..
if [ "$2" = -c ]; then
  [ -z "${FAKE_USABLE_LOG:-}" ] || echo "$0" >> "$FAKE_USABLE_LOG"
  test -f "$env_dir/ready"
  exit "$?"
fi
if [ "$2" = -m ]; then
  echo "$*" >> "$FAKE_LOG"
  prev=
  for arg in "$@"; do
    [ "$prev" != -r ] || cp "$arg" "$FAKE_LOG.req"
    prev=$arg
  done
  : > "$FAKE_RV/$$"
  waited=0
  while [ "$(ls "$FAKE_RV" | wc -l)" -lt "${FAKE_PEERS:-1}" ] && [ "$waited" -lt 50 ]; do
    sleep 0.2
    waited=$((waited + 1))
  done
  [ "${FAKE_PIP:-ok}" != hang ] || sleep 60
  [ "${FAKE_PIP:-ok}" = ok ] || exit 3
  : > "$env_dir/ready"
fi
exit 0
SH
chmod +x "$fake/bin/python3" "$fake/interpreter"

# planted CACHE [NAME=VALUE...]: run the wrapper under the planted tooling with its own pip log.
planted() {
    local cache=$1
    shift
    mkdir -p "$cache.rv"
    bounded 60 env PATH="$fake/bin:$PATH" REAL_PYTHON3="$real_python3" FAKE_INTERPRETER="$fake/interpreter" \
        FAKE_LOG="$cache.log" FAKE_RV="$cache.rv" "$@" sh "$wrapper" "$cache" --self-test
}
# planted_ok LABEL CACHE [NAME=VALUE...]: the run must exit 0.
planted_ok() {
    local label=$1 status=0
    shift
    planted "$@" > "$work/out" 2>&1 || status=$?
    if [ "$status" -ne 0 ]; then
        cat "$work/out"
        fail "$label: wrapper exited $status"
    fi
}
# only_env CACHE LABEL: the cache holds exactly one environment, rebuilt from the plant, and no marker
# or private directory; echoes its path.
only_env() {
    local names
    names=$(entries "$1")
    case "$names" in
        lizard-*-*.*) ;;
        *) fail "$2: expected one environment in $1, found: $names" ;;
    esac
    case "$names" in
        *$'\n'*) fail "$2: expected one environment in $1, found: $names" ;;
    esac
    [ -f "$1/$names/ready" ] || fail "$2: environment was not rebuilt"
    [ ! -e "$1/$names/.installed" ] || fail "$2: the .installed marker remains"
    printf '%s\n' "$1/$names"
}
# pip_runs CACHE: print how many times the planted pip ran for CACHE.
pip_runs() {
    wc -l < "$1.log" | tr -d ' '
}

# A new cache builds one environment with a bounded pip run in its private directory.
fresh=$work/fresh
planted_ok 'fresh cache' "$fresh"
fresh_venv=$(only_env "$fresh" 'fresh cache')
cache_key=${fresh_venv##*/lizard-}
[ "$(pip_runs "$fresh")" = 1 ] || fail "fresh cache: expected one pip run, got $(pip_runs "$fresh")"
case " $(cat "$fresh.log") " in
    *' -I -m pip install '*' --timeout 15 --retries 2'*' --require-hashes '*)
        echo 'ok   pip install runs through bin/python -I and names a socket timeout and a retry count' ;;
    *) fail "pip install without -I -m pip, --timeout 15 --retries 2 or --require-hashes: $(cat "$fresh.log")" ;;
esac

# The requirements file changes between keying and install: the planted `python3 -m venv` appends to it
# after the wrapper named the cache key. The key and the install must come from one snapshot, so pip
# must read the content that was hashed, and the environment is published under that key. The wrapper
# runs from a copy of its tree, so the repository file stays untouched.
mutroot=$work/mutroot
mkdir -p "$mutroot/tools/ci" "$mutroot/tools/lizard"
cp "$wrapper" "$HERE/file_lock.sh" "$mutroot/tools/ci/"
cp "$requirements" "$mutroot/tools/lizard/requirements.txt"
mutated=$work/mutated
mkdir -p "$mutated.rv"
status=0
bounded 60 env PATH="$fake/bin:$PATH" REAL_PYTHON3="$real_python3" FAKE_INTERPRETER="$fake/interpreter" \
    FAKE_LOG="$mutated.log" FAKE_RV="$mutated.rv" FAKE_MUTATE_REQ="$mutroot/tools/lizard/requirements.txt" \
    sh "$mutroot/tools/ci/codacy_lizard_check.sh" "$mutated" --self-test > "$work/out" 2>&1 || status=$?
if [ "$status" -ne 0 ]; then
    cat "$work/out"
    fail "changed requirements: wrapper exited $status"
fi
# Print the first 12 hex digits of the SHA-256 of the file named by $1.
file_hash() {
    python3 -I -c 'import hashlib, sys; print(hashlib.sha256(open(sys.argv[1], "rb").read()).hexdigest()[:12])' "$1"
}
[ "$(file_hash "$mutroot/tools/lizard/requirements.txt")" != "$requirements_hash" ] || fail 'changed requirements: the plant did not change the file'
mutated_venv=$(only_env "$mutated" 'changed requirements')
[ "${mutated_venv##*/lizard-}" = "$cache_key" ] || fail "changed requirements: published under ${mutated_venv##*/}, expected lizard-$cache_key"
[ "$(file_hash "$mutated.log.req")" = "$requirements_hash" ] || fail 'changed requirements: pip installed other requirements than the ones the cache key names'
echo 'ok   requirements changed between keying and install: the install matches the cache key'

# A usable environment is reused without any write.
touch "$work/stamp"
sleep 1
before=$(find "$fresh" | sort)
planted_ok 'usable cache' "$fresh"
[ "$(pip_runs "$fresh")" = 1 ] || fail 'usable cache: pip ran again'
[ "$(find "$fresh" | sort)" = "$before" ] || fail 'usable cache: the cache listing changed'
[ -z "$(find "$fresh" -newer "$work/stamp" -print)" ] || fail 'usable cache: something was written'
echo 'ok   usable environment reused without a write'

# An executable interpreter that cannot import lizard, with a finished-looking install, is rebuilt.
cannot_import=$work/cannot-import
mkdir -p "$cannot_import/lizard-$cache_key/bin"
cat > "$cannot_import/lizard-$cache_key/bin/python" <<'SH'
#!/bin/sh
[ "$2" != -c ] || exit 1
exit 0
SH
chmod +x "$cannot_import/lizard-$cache_key/bin/python"
touch "$cannot_import/lizard-$cache_key/.installed" "$cannot_import/lizard-$cache_key/stale"
planted_ok 'interpreter without lizard' "$cannot_import"
only_env "$cannot_import" 'interpreter without lizard' > /dev/null
[ ! -e "$cannot_import/lizard-$cache_key/stale" ] || fail 'interpreter without lizard: stale files remain'
[ "$(pip_runs "$cannot_import")" = 1 ] || fail 'interpreter without lizard: expected one pip run'
echo 'ok   executable interpreter that cannot import lizard rebuilt'

# A real venv without pip, as a failed earlier install leaves it, is rebuilt.
no_pip=$work/no-pip
mkdir -p "$no_pip"
"$real_python3" -m venv --without-pip "$no_pip/lizard-$cache_key"
planted_ok 'environment without pip' "$no_pip"
no_pip_venv=$(only_env "$no_pip" 'environment without pip')
[ ! -e "$no_pip_venv/pyvenv.cfg" ] || fail 'environment without pip: the old environment remains'
echo 'ok   environment without pip rebuilt'

# Two wrappers started together on an empty cache both pass and leave one environment.
parallel=$work/parallel
mkdir -p "$parallel.rv"
bounded 90 env PATH="$fake/bin:$PATH" REAL_PYTHON3="$real_python3" FAKE_INTERPRETER="$fake/interpreter" \
    FAKE_LOG="$parallel.log" FAKE_RV="$parallel.rv" FAKE_PEERS=2 \
    sh "$wrapper" "$parallel" --self-test > "$work/first" 2>&1 &
first_pid=$!
bounded 90 env PATH="$fake/bin:$PATH" REAL_PYTHON3="$real_python3" FAKE_INTERPRETER="$fake/interpreter" \
    FAKE_LOG="$parallel.log" FAKE_RV="$parallel.rv" FAKE_PEERS=2 \
    sh "$wrapper" "$parallel" --self-test > "$work/second" 2>&1 &
second_pid=$!
first_status=0
second_status=0
wait "$first_pid" || first_status=$?
wait "$second_pid" || second_status=$?
if [ "$first_status" -ne 0 ] || [ "$second_status" -ne 0 ]; then
    cat "$work/first" "$work/second"
    fail "parallel wrappers exited $first_status and $second_status"
fi
only_env "$parallel" 'parallel wrappers' > /dev/null
echo "ok   two wrappers on one empty cache: one environment, no private directory ($(pip_runs "$parallel") installs)"

# A failed install exits non-zero and leaves nothing in the cache.
failing=$work/failing
status=0
planted "$failing" FAKE_PIP=fail > "$work/out" 2>&1 || status=$?
[ "$status" -ne 0 ] || fail 'a failed pip install passed'
[ -z "$(entries "$failing")" ] || fail "failed install left: $(entries "$failing")"
[ "$(pip_runs "$failing")" = 1 ] || fail 'failed install: pip did not run'
echo 'ok   failed install exits non-zero and leaves no environment'

# TERM during the install removes the private directory. run_bounded.py runs directly here: its pid
# receives the signal and passes it to the wrapper's process group.
interrupted=$work/interrupted
mkdir -p "$interrupted.rv"
python3 -I "$HERE/run_bounded.py" 60 env PATH="$fake/bin:$PATH" REAL_PYTHON3="$real_python3" FAKE_INTERPRETER="$fake/interpreter" \
    FAKE_LOG="$interrupted.log" FAKE_RV="$interrupted.rv" FAKE_PIP=hang \
    sh "$wrapper" "$interrupted" --self-test > "$work/out" 2>&1 &
wrapper_pid=$!
waited=0
while [ ! -s "$interrupted.log" ] && [ "$waited" -lt 100 ]; do
    sleep 0.1
    waited=$((waited + 1))
done
[ -s "$interrupted.log" ] || fail 'interrupted install: pip never started'
[ -n "$(entries "$interrupted")" ] || fail 'interrupted install: no private directory to remove'
kill -TERM "$wrapper_pid"
status=0
wait "$wrapper_pid" || status=$?
[ "$status" -ne 0 ] || fail 'interrupted install exited 0'
[ -z "$(entries "$interrupted")" ] || fail "interrupted install left: $(entries "$interrupted")"
echo 'ok   TERM during the install removes the private directory'

# Real install: a broken interpreter at the current key is rebuilt, and an old requirements-only
# directory is left alone and never run.
real=$work/real
old_venv=$real/lizard-$requirements_hash
broken_venv=$real/lizard-$cache_key
mkdir -p "$old_venv/bin" "$broken_venv/bin"
for dir in "$old_venv" "$broken_venv"; do
    printf '%s\n' '#!/bin/sh' 'exit 1' > "$dir/bin/python"
    chmod +x "$dir/bin/python"
    touch "$dir/.installed"
done
status=0
bounded 300 sh "$wrapper" "$real" --self-test > "$work/out" 2>&1 || status=$?
if [ "$status" -ne 0 ]; then
    cat "$work/out"
    fail "broken interpreter case failed ($status)"
fi
usable_env "$broken_venv" || fail 'broken interpreter: the rebuilt environment cannot import lizard'
[ ! -e "$broken_venv/.installed" ] || fail 'broken interpreter: the .installed marker remains'
[ "$(entries "$real" | wc -l | tr -d ' ')" = 2 ] || fail "broken interpreter: expected two directories, found: $(entries "$real")"
[ -f "$old_venv/.installed" ] || fail 'requirements-only cache was changed'
echo 'ok   broken interpreter rebuilt; requirements-only cache ignored'

# A wrapper publishes only under the cache lock and rechecks there: while another holder keeps the
# lock, the planted unusable environment stays in place; the usable one that holder publishes before
# it releases the lock is kept and never moved, not even away and back. The planted interpreter logs
# every environment the wrapper checks (FAKE_USABLE_LOG).
locked=$work/locked
locked_venv=$locked/lizard-$cache_key
mkdir -p "$locked_venv/bin"
cp "$fake/interpreter" "$locked_venv/bin/python"
chmod +x "$locked_venv/bin/python"
touch "$locked_venv/planted-unusable"
(
    # shellcheck source=tools/ci/file_lock.sh
    . "$HERE/file_lock.sh"
    file_lock "$locked/.lizard.lock" 10 || exit 1
    : > "$work/lock-held"
    for _ in $(seq 1 300); do
        [ ! -e "$work/lock-release" ] || exit 0
        sleep 0.1
    done
) &
holder=$!
for _ in $(seq 1 100); do
    [ ! -e "$work/lock-held" ] || break
    sleep 0.1
done
[ -e "$work/lock-held" ] || fail 'cache lock: the holder did not take the lock'
planted "$locked" FAKE_USABLE_LOG="$work/locked-usable.log" > "$work/locked-out" 2>&1 &
waiter=$!
for _ in $(seq 1 100); do
    [ ! -s "$locked.log" ] || break
    sleep 0.1
done
[ -s "$locked.log" ] || fail 'cache lock: the wrapper never ran pip'
sleep 1
[ -e "$locked_venv/planted-unusable" ] || fail 'cache lock: the wrapper moved the environment while another process held the cache lock'
mv "$locked_venv" "$work/locked-aside"
mkdir -p "$locked_venv/bin"
cp "$fake/interpreter" "$locked_venv/bin/python"
chmod +x "$locked_venv/bin/python"
touch "$locked_venv/ready" "$locked_venv/published-by-holder"
: > "$work/lock-release"
wait "$holder" || fail 'cache lock: the holder failed'
status=0
wait "$waiter" || status=$?
[ "$status" -eq 0 ] || { cat "$work/locked-out"; fail "cache lock: wrapper exited $status"; }
[ -e "$locked_venv/published-by-holder" ] || fail 'cache lock: the wrapper replaced the environment published under the lock'
# Moving it away and back leaves the same end state but breaks a run that starts it in between.
if grep -qF '/.lizard-old.' "$work/locked-usable.log"; then
    fail 'cache lock: the wrapper moved the environment published under the lock away before keeping it'
fi
only_env "$locked" 'cache lock' > /dev/null
echo 'ok   publication waits for the cache lock and keeps an environment published meanwhile'

# The shrink check of workflows-verify compares against LIZARD_BASE_REF. Read as text: make -n would run the
# recipe, since .ONESHELL joins it with its $(MAKE) line.
# shellcheck disable=SC2016 # make expands $(LIZARD_BASE_REF), not this shell
if grep -qxF 'LIZARD_BASE_REF ?= origin/main' "$root/Makefile" &&
   grep -qF 'codacy_lizard_check.sh .cache/lizard --base-ref "$(LIZARD_BASE_REF)"' "$root/Makefile"; then
    echo 'ok   workflows-verify takes LIZARD_BASE_REF'
else
    echo 'codacy_lizard_check_test: workflows-verify does not pass LIZARD_BASE_REF to the shrink check' >&2
    exit 1
fi

# CI gives both shrink checks the pull request base commit, falling back to the pushed commit on a push.
# Equal values alone are not enough: both set to the head commit would compare the baseline with itself.
ci=$root/.github/workflows/ci.yml
# shellcheck disable=SC2016 # the GitHub Actions expression is matched as text
want_base='${{ github.event.pull_request.base.sha || github.sha }}'
opengrep_base=$(sed -n 's/^ *OPENGREP_BASE_REF: //p' "$ci")
lizard_base=$(sed -n 's/^ *LIZARD_BASE_REF: //p' "$ci")
if [ "$opengrep_base" != "$want_base" ] || [ "$lizard_base" != "$want_base" ]; then
    echo "codacy_lizard_check_test: ci.yml base refs differ from '$want_base': OPENGREP_BASE_REF '$opengrep_base', LIZARD_BASE_REF '$lizard_base'" >&2
    exit 1
fi
echo 'ok   CI passes the pull request base commit to both shrink checks'
