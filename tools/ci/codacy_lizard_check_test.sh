#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Plant stale and incomplete Lizard cache entries; the wrapper must replace both. Also check that its
# pip call sets a socket timeout and a retry count, and that workflows-verify takes the base ref of the
# shrink check from LIZARD_BASE_REF, which CI sets as it sets OPENGREP_BASE_REF.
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

# Old requirements-only cache contains a broken interpreter that must never run.
old_cache=$work/old-cache
old_venv=$old_cache/lizard-$requirements_hash
mkdir -p "$old_venv/bin"
printf '%s\n' '#!/bin/sh' 'exit 1' > "$old_venv/bin/python"
chmod +x "$old_venv/bin/python"
touch "$old_venv/.installed"
if output=$(sh "$wrapper" "$old_cache" --self-test 2>&1); then
    printf '%s\n' "$output"
    echo 'ok   requirements-only cache ignored'
else
    status=$?
    printf '%s\n' "$output"
    echo "codacy_lizard_check_test: stale cache case failed ($status)" >&2
    exit "$status"
fi

set -- "$old_cache"/lizard-*
if [ "$#" -ne 2 ]; then
    echo "codacy_lizard_check_test: expected one current cache, found: $*" >&2
    exit 1
fi
old_name=lizard-$requirements_hash
first_name=${1##*/}
second_name=${2##*/}
if [ "$first_name" = "$old_name" ]; then
    discovered_venv=$2
elif [ "$second_name" = "$old_name" ]; then
    discovered_venv=$1
else
    echo "codacy_lizard_check_test: expected $old_name and one current cache, found: $first_name $second_name" >&2
    exit 1
fi
if [ ! -d "$discovered_venv" ] || [ ! -x "$discovered_venv/bin/python" ] || [ ! -f "$discovered_venv/.installed" ]; then
    echo "codacy_lizard_check_test: incomplete current cache: ${discovered_venv##*/}" >&2
    exit 1
fi
cache_key=${discovered_venv##*/}
cache_key=${cache_key#lizard-}

# Current cache key with an install marker but no interpreter must be rebuilt.
incomplete_cache=$work/incomplete-cache
incomplete_venv=$incomplete_cache/lizard-$cache_key
mkdir -p "$incomplete_venv"
touch "$incomplete_venv/.installed"
if output=$(sh "$wrapper" "$incomplete_cache" --self-test 2>&1); then
    printf '%s\n' "$output"
    echo 'ok   incomplete current cache recreated'
else
    status=$?
    printf '%s\n' "$output"
    echo "codacy_lizard_check_test: incomplete cache case failed ($status)" >&2
    exit "$status"
fi

# A pip that records its arguments and fails: the install must name its network bounds.
bounds_cache=$work/bounds-cache
bounds_venv=$bounds_cache/lizard-$cache_key
mkdir -p "$bounds_venv/bin"
printf '%s\n' '#!/bin/sh' 'exit 0' > "$bounds_venv/bin/python"
# shellcheck disable=SC2016 # $* expands in the planted pip, not here
printf '%s\n' '#!/bin/sh' 'echo "$*" > "${0%/*}/pip-args"' 'exit 3' > "$bounds_venv/bin/pip"
chmod +x "$bounds_venv/bin/python" "$bounds_venv/bin/pip"
if sh "$wrapper" "$bounds_cache" --self-test > "$work/bounds-out" 2>&1; then
    echo 'codacy_lizard_check_test: a failed pip install passed' >&2
    exit 1
fi
case " $(cat "$bounds_venv/bin/pip-args") " in
  *' --timeout 15 --retries 2 '*) echo 'ok   pip install names a socket timeout and a retry count' ;;
  *)
    echo "codacy_lizard_check_test: pip install without --timeout 15 --retries 2: $(cat "$bounds_venv/bin/pip-args")" >&2
    exit 1
    ;;
esac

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

# CI gives the Lizard check the base commit it gives the Opengrep check.
ci=$root/.github/workflows/ci.yml
opengrep_base=$(sed -n 's/^ *OPENGREP_BASE_REF: //p' "$ci")
lizard_base=$(sed -n 's/^ *LIZARD_BASE_REF: //p' "$ci")
if [ -z "$opengrep_base" ] || [ "$lizard_base" != "$opengrep_base" ]; then
    echo "codacy_lizard_check_test: ci.yml LIZARD_BASE_REF '$lizard_base' differs from OPENGREP_BASE_REF '$opengrep_base'" >&2
    exit 1
fi
echo 'ok   CI passes the same base commit to both shrink checks'
