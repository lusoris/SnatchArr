#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Tests for the API key check of tools/e2e/forceimport/arr_setup.py (`arr_setup.py WORK
# --check-keys`) on temporary folders with random keys; no Docker, no network. A key in any
# regular file below WORK (dl left out) is refused and the file is named, never the key.
#
#   bash tools/e2e/forceimport_keys_test.sh
#
# Exit status: 0 every case behaved as recorded, 1 otherwise.
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
setup="$root/tools/e2e/forceimport/arr_setup.py"
python_bin=python3
if command -v mise >/dev/null 2>&1; then
    python_bin=$(mise which python3)
fi
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
failed=0
sonarr_key=$(od -An -tx1 -N16 /dev/urandom | tr -d ' \n')
radarr_key=$(od -An -tx1 -N16 /dev/urandom | tr -d ' \n')
long_key=$(head -c 65538 /dev/zero | tr '\0' 'k')

# fresh NAME: an empty WORK folder for case NAME with the files the harness writes, no key.
fresh() {
    local work="$tmp/$1"
    mkdir -p "$work/dl/library" "$work/stalled/title"
    printf '[{"kind":"sonarr","url":"http://127.0.0.1:1"}]\n' >"$work/live.json"
    printf 'abc\n' >"$work/client.pass"
    printf '%s' "$work"
}

# check NAME WANT NEEDLE WORK [ENV...]: run the check on WORK with both keys set (ENV, the
# arguments of env, replaces that pair), compare the exit status with WANT, require NEEDLE in
# the output (empty: no output), and refuse output that holds a key.
check() {
    local name=$1 want=$2 needle=$3 work=$4 got=0 out
    shift 4
    [ "$#" -gt 0 ] || set -- SNATCHARR_LIVE_KEY_SONARR="$sonarr_key" SNATCHARR_LIVE_KEY_RADARR="$radarr_key"
    out=$(env "$@" "$python_bin" -I "$setup" "$work" --check-keys 2>&1) || got=$?
    if [[ "$out" == *"$sonarr_key"* || "$out" == *"$radarr_key"* || "$out" == *"$long_key"* ]]; then
        echo "FAIL $name: output holds a key" >&2
        failed=1
    elif [ "$got" -ne "$want" ]; then
        echo "FAIL $name: exit $got, want $want: $out" >&2
        failed=1
    elif [ -z "$needle" ] && [ -n "$out" ]; then
        echo "FAIL $name: printed output on a pass: $out" >&2
        failed=1
    elif [ -n "$needle" ] && [[ "$out" != *"$needle"* ]]; then
        echo "FAIL $name: output lacks \"$needle\": $out" >&2
        failed=1
    else
        echo "ok   $name: exit $got"
    fi
}

work=$(fresh clean)
check clean 0 "" "$work"

work=$(fresh live_json)
printf '[{"api_key":"%s"}]\n' "$sonarr_key" >"$work/live.json"
check key_in_live_json 1 "live.json holds an *arr API key" "$work"

work=$(fresh subfolder)
printf 'x %s y\n' "$radarr_key" >"$work/stalled/title/notes.txt"
check key_in_subfolder 1 "stalled/title/notes.txt holds an *arr API key" "$work"

work=$(fresh key_named_file)
printf '%s\n' "$sonarr_key" >"$work/stalled/$sonarr_key"
check key_named_file 1 "stalled/<key> holds an *arr API key" "$work"

work=$(fresh ordinary_named_file)
printf '%s\n' "$sonarr_key" >"$work/stalled/ordinary.txt"
check ordinary_name_visible 1 "stalled/ordinary.txt holds an *arr API key" "$work"

if [ "$(id -u)" -eq 0 ]; then
    echo "skip unreadable_key_folder: root can list chmod 000 folders"
    echo "skip unreadable_key_file: root can read chmod 000 files"
else
    work=$(fresh unreadable_key_folder)
    mkdir "$work/stalled/$radarr_key"
    chmod 000 "$work/stalled/$radarr_key"
    check unreadable_key_folder 1 "cannot list $work/stalled/<key>" "$work"
    chmod 700 "$work/stalled/$radarr_key"

    work=$(fresh unreadable_key_file)
    : >"$work/stalled/$sonarr_key"
    chmod 000 "$work/stalled/$sonarr_key"
    check unreadable_key_file 1 "cannot read $work/stalled/<key>" "$work"
    chmod 600 "$work/stalled/$sonarr_key"
fi

# The key starts 10 bytes before the end of the first 65536-byte block.
work=$(fresh boundary)
{ head -c 65526 /dev/zero | tr '\0' 'a'; printf '%s\n' "$sonarr_key"; } >"$work/stalled/big.bin"
check key_across_block 1 "stalled/big.bin holds an *arr API key" "$work"

# The 65537-byte overlap must retain the entire first block, including the key's start.
work=$(fresh long_key)
printf 'aaaaaaaaaa%s' "$long_key" >"$work/stalled/long.bin"
check key_longer_than_block 1 "stalled/long.bin holds an *arr API key" "$work" \
    SNATCHARR_LIVE_KEY_SONARR="$long_key" SNATCHARR_LIVE_KEY_RADARR="$radarr_key"

work=$(fresh below_dl)
printf '%s\n' "$sonarr_key" >"$work/dl/library/config.txt"
check key_below_dl_ignored 0 "" "$work"

work=$(fresh unset)
check unset_key_refused 1 "SNATCHARR_LIVE_KEY_RADARR is not set" "$work" \
    -u SNATCHARR_LIVE_KEY_RADARR SNATCHARR_LIVE_KEY_SONARR="$sonarr_key"

work=$(fresh many)
for i in $(seq 1 201); do : >"$work/stalled/f$i"; done
check too_many_files 1 "more than 200 files" "$work"

exit "$failed"
