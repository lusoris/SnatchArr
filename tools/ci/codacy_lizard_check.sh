#!/bin/sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Install the Codacy-pinned Lizard in a requirements-keyed cache, then check the worktree.
# An environment is reused only when it imports its modules; a new one is built privately and renamed in.
# Usage: codacy_lizard_check.sh CACHE_DIR [check arguments]
set -eu

cache="${1:?usage: codacy_lizard_check.sh CACHE_DIR [check arguments]}"
shift
# Keep the Windows POSIX patterns in sync with codacy_lizard_check_test.sh.
case "$(uname -s)" in
  MINGW* | MSYS* | CYGWIN*)
    echo "codacy-lizard: skipped: this POSIX wrapper cannot use Windows venv Scripts" >&2
    exit 0
    ;;
esac
here="$(cd "$(dirname "$0")" && pwd)"
root="$(cd "$here/../.." && pwd)"
# shellcheck source=tools/ci/file_lock.sh
. "$here/file_lock.sh"
requirements="$root/tools/lizard/requirements.txt"
mkdir -p "$cache"
cache="$(cd "$cache" && pwd)"
build=""
aside=""
snapshot=""
# Remove the private build directory, any displaced environment and the requirements snapshot;
# also runs on INT and TERM.
cleanup() {
  [ -z "$build" ] || rm -rf "$build"
  [ -z "$aside" ] || rm -rf "$aside"
  [ -z "$snapshot" ] || rm -f "$snapshot"
  build=""
  aside=""
  snapshot=""
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
# One copy of the requirements file names the cache key and feeds pip, so a change of the file in
# between cannot publish an install of other requirements under the old key. It sits outside the
# cache, so a run that reuses an environment still writes nothing there.
snapshot="$(mktemp "${TMPDIR:-/tmp}/lizard-req.XXXXXX")"
cp "$requirements" "$snapshot"
venv_key="$(python3 -I -c 'import hashlib, sys; digest = hashlib.sha256(open(sys.argv[1], "rb").read()).hexdigest()[:12]; print(digest + "-" + sys.implementation.name + "-" + str(sys.version_info.major) + "." + str(sys.version_info.minor))' "$snapshot")"
# Prefix v2 marks environments installed from the snapshot that names the key; raise it when that guarantee changes.
venv="$cache/lizard-v2-$venv_key"
# An environment is usable only when its own interpreter imports every module the check needs.
usable() {
  "$1/bin/python" -I -c 'import lizard, pathspec, pygments, yaml' >/dev/null 2>&1
}
# rename(2): fails when the target is a non-empty directory, where mv would move into it.
rename() {
  python3 -I -c 'import os, sys; os.rename(sys.argv[1], sys.argv[2])' "$1" "$2"
}
# Build and verify a venv in a private directory beside the final path. Its console scripts keep the
# private path in their shebangs, so every step goes through bin/python.
install_env() {
  build="$(mktemp -d "$cache/.lizard-build.XXXXXX")"
  python3 -m venv "$build"
  # A 15 s socket timeout and 2 retries bound each download, as in pyyaml_venv.sh.
  "$build/bin/python" -I -m pip install --quiet --disable-pip-version-check --timeout 15 --retries 2 \
    --require-hashes -r "$snapshot"
  if ! usable "$build"; then
    echo "codacy-lizard: the new environment cannot import its requirements" >&2
    return 1
  fi
}
# Publish the verified build at the final path, under the cache lock (tools/ci/file_lock.sh,
# at most 300 s), so no wrapper moves an environment another one published after its first
# check, and release the lock after replace. When the lock is unavailable (file_lock 2) or
# still held after 300 s, fail without publishing.
publish() {
  lock_rc=0
  file_lock "$cache/.lizard.lock" 300 || lock_rc=$?
  case "$lock_rc" in
    0) ;;
    2) echo "codacy-lizard: cache lock $cache/.lizard.lock unavailable; not publishing $venv" >&2; return 1 ;;
    *) echo "codacy-lizard: cache lock $cache/.lizard.lock still held after 300 s" >&2; return 1 ;;
  esac
  publish_rc=0
  replace || publish_rc=$?
  file_unlock
  return "$publish_rc"
}
# replace: the publication step of publish, called only while the cache lock is held. It runs under
# replace ||, so set -e is off inside it and every command checks its own failure. A usable
# environment at the final path wins and the own build stays for cleanup; otherwise any entry at
# the final path is renamed aside (and restored if usable) before renaming the own build in.
replace() {
  if usable "$venv"; then
    return 0
  fi
  if [ -e "$venv" ] || [ -L "$venv" ]; then
    if ! aside="$(mktemp -d "$cache/.lizard-old.XXXXXX")" || [ -z "$aside" ]; then
      aside=""
      echo "codacy-lizard: cannot create a directory in $cache; not publishing $venv" >&2
      return 1
    fi
    if rename "$venv" "$aside/env" 2>/dev/null && usable "$aside/env"; then
      # A usable environment appeared between the check and the move; put it back. When that fails,
      # the own build and the check below decide.
      if rename "$aside/env" "$venv" 2>/dev/null; then
        return 0
      fi
    fi
  fi
  if rename "$build" "$venv" 2>/dev/null; then
    build=""
    return 0
  fi
  if ! usable "$venv"; then
    echo "codacy-lizard: cannot publish $venv" >&2
    return 1
  fi
  return 0
}
if ! usable "$venv"; then
  install_env
  publish
fi
# exec skips the EXIT trap.
cleanup
cd "$root"
exec "$venv/bin/python" -I tools/ci/codacy_lizard_check.py "$@"
