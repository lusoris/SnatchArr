#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Proves the write path of rule id_matched (ADR-0013) on real Sonarr and Radarr
# (tools/e2e/forceimport/compose.yaml), never on a live stack. Each app grabs one release by
# ID under a title it cannot parse, so the queue item blocks with the ID-match note; the
# Sonarr torrent also holds an unmapped file. TestLiveForceImport
# (api/internal/arrclient/forceimport_live_test.go) then reads the queue and sweeps once in act
# mode through queue.Service.SweepAll, which sends the ManualImport through the production
# client; the test checks the import the service sent and reads the queue back. The run
# must pass and must not skip, and each library must hold exactly the one imported file.
#
# The second stage covers stalled handling and removal; rule failed is not driven here. Each
# app also grabs a parseable release whose data the download client never finds, so the torrent stays
# downloading without progress. TestLiveStalledRemoval sweeps twice in act mode (rule
# stalled) through queue.Service.SweepAll: the second sweep removes the item with the rule's
# flags; the test reads the queue back, and verify_removal.py then checks that the download
# client dropped the torrent and the *arr blocklist holds the release.
#
# The *arr API keys are read from the apps' config.xml into shell variables and pass only
# through the environment (SNATCHARR_LIVE_KEY_SONARR, SNATCHARR_LIVE_KEY_RADARR); no file
# the harness writes holds one. arr_setup.py checks this when it has written its files, and
# `arr_setup.py WORK --check-keys` checks it again at the end of the run (dl left out).
#
# SNATCHARR_FORCEIMPORT_CLIENT picks the download client of both apps for the run:
# qbittorrent (default) or transmission. One run starts one client; Transmission gets the
# shared /downloads folder as its download directory, so it seeds and the apps import
# like with qBittorrent.
#
# Runs take a host lock (tools/ci/file_lock.sh) before they start a container, so client
# targets started at once run one after the other: SNATCHARR_FORCEIMPORT_LOCK names it (default
# snatcharr-forceimport-live.lock in the temp folder), SNATCHARR_FORCEIMPORT_LOCK_SECONDS bounds
# the wait (default 3600).
#
# SNATCHARR_FORCEIMPORT_PLANT plants a case the rule must refuse:
#   audio        the videos carry no audio track, so the *arr rejects every candidate
#   unmapped     the Sonarr torrent holds two unmapped files and no episode file
#   second-line  the test adds a second problem to each item's status lines
#   skip         the test never sends the import, so the read-back finds the item queued
#   keep         the stalled rule runs in observe mode, so no removal is sent and the item stays queued
#   seeded       the stalled release's data sits in the save path, so it completes
#   noblock      the stalled rule removes without the blocklist flag
#   held         (transmission only) the harness adds the removed torrent back before the check
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
plant=${SNATCHARR_FORCEIMPORT_PLANT:-}
project="snatcharr-forceimport-$$"
work=$(mktemp -d)
dl="$work/dl"
sonarr="http://127.0.0.1:${SONARR_PORT:-18201}"
radarr="http://127.0.0.1:${RADARR_PORT:-18202}"
qbit="http://127.0.0.1:${QBITTORRENT_PORT:-18203}"
transmission="http://127.0.0.1:${TRANSMISSION_PORT:-18204}"
client=${SNATCHARR_FORCEIMPORT_CLIENT:-qbittorrent}
FORCEIMPORT_DOWNLOADS=$dl
FORCEIMPORT_UID=$(id -u)
FORCEIMPORT_GID=$(id -g)
export FORCEIMPORT_DOWNLOADS FORCEIMPORT_UID FORCEIMPORT_GID

case "$client" in
qbittorrent | transmission) ;;
*) echo "forceimport-live: unknown SNATCHARR_FORCEIMPORT_CLIENT '$client'" >&2; exit 1 ;;
esac
cprof=()
FORCEIMPORT_TRANSMISSION_PASS=$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')
export FORCEIMPORT_TRANSMISSION_PASS
if [ "$client" = transmission ]; then cprof=(--profile transmission); fi
if [ "$plant" = held ] && [ "$client" != transmission ]; then
    echo "forceimport-live: plant held needs SNATCHARR_FORCEIMPORT_CLIENT=transmission" >&2
    exit 1
fi

case "$plant" in
'' | held | audio | unmapped | second-line | skip | keep | seeded | noblock) ;;
*) echo "forceimport-live: unknown SNATCHARR_FORCEIMPORT_PLANT '$plant'" >&2; exit 1 ;;
esac

# shellcheck source=tools/e2e/pull_retry.sh
. "$root/tools/e2e/pull_retry.sh"
# dc ARGS...: docker compose of this run's project, with the profile of the chosen client.
dc() { compose -p "$project" -f "$root/tools/e2e/forceimport/compose.yaml" "${cprof[@]}" "$@"; }

# cleanup: on exit, print the app logs of a failed run, remove the compose project and the work
# dir, and release the host lock.
cleanup() {
    status=$?
    if [ "$status" -ne 0 ] && ! dc logs --no-color --tail 30 sonarr radarr "$client"; then
        echo "forceimport-live: could not read the app logs" >&2
    fi
    if ! dc down -v --remove-orphans >/dev/null 2>&1; then
        echo "forceimport-live: could not remove project $project" >&2
    fi
    rm -rf "$work"
    file_unlock
    exit "$status"
}

# One run per host: every run publishes the same fixed ports, so a second run, such as
# another client target started by make -j, waits here until the first has removed its stack.
# The wait comes before the first docker call; a refused run leaves the holder's stack alone.
# shellcheck source=tools/ci/file_lock.sh
. "$root/tools/ci/file_lock.sh"
lock=${SNATCHARR_FORCEIMPORT_LOCK:-${TMPDIR:-/tmp}/snatcharr-forceimport-live.flock}
if ! file_lock "$lock" "${SNATCHARR_FORCEIMPORT_LOCK_SECONDS:-3600}"; then
    rm -rf "$work"
    echo "forceimport-live: another run holds the host lock $lock" >&2
    exit 1
fi
trap cleanup EXIT

label="forceimport-live"
# shellcheck source=tools/e2e/live_lib.sh
. "$(dirname "$0")/live_lib.sh"

# api_key SERVICE: the key the *arr wrote into its config.xml on first start.
api_key() {
    local i key
    for i in $(seq 1 60); do
        key=$(dc exec -T "$1" sed -n 's:.*<ApiKey>\(.*\)</ApiKey>.*:\1:p' /config/config.xml 2>/dev/null | tr -d '\r')
        if [ -n "$key" ]; then printf '%s' "$key"; return 0; fi
        sleep 1
    done
    fail "$1 wrote no API key within 60 s (tries: $i)"
}

# video PATH: a 25-minute black video, long enough for the *arr's sample check, with a
# silent audio track unless plant=audio.
video() {
    local audio=(-f lavfi -i anullsrc=r=8000:cl=mono -c:a aac -b:a 8k)
    if [ "$plant" = audio ]; then audio=(); fi
    dc run --rm -T --quiet-pull --user "$FORCEIMPORT_UID:$FORCEIMPORT_GID" --entrypoint ffmpeg ffmpeg \
        -loglevel error -f lavfi -i color=c=black:s=64x36:r=1 "${audio[@]}" -t 1500 \
        -c:v libx264 -preset ultrafast "/downloads/$1" || fail "ffmpeg could not write $1"
}

# media: one torrent per app under dl/torrents, its info hash in WORK/<app>.hash.
media() {
    local show="Totally Unrelated Show S01E02 1080p WEB-DL x264-SNATCH"
    local movie="Ganz Anderer Film 1999 1080p WEB-DL x264-SNATCH"
    mkdir -p "$dl/library/tv" "$dl/library/movies" "$dl/torrents" "$dl/$show" "$dl/$movie"
    video "$movie/$movie.mkv"
    # Sonarr parses S09E99 to an episode the series lacks: the candidate is rejected. It
    # takes the grab-history mapping only when it is the download's one file, so the unmapped
    # plant puts a second unmappable file in its place.
    cp "$dl/$movie/$movie.mkv" "$dl/$show/Bonus Feature S09E99.mkv"
    if [ "$plant" = unmapped ]; then
        cp "$dl/$movie/$movie.mkv" "$dl/$show/Bonus Feature S09E98.mkv"
    else
        cp "$dl/$movie/$movie.mkv" "$dl/$show/$show.mkv"
    fi
    python3 -I "$root/tools/e2e/forceimport/mktorrent.py" "$dl/$show" "$dl/torrents/sonarr.torrent" >"$work/sonarr.hash"
    python3 -I "$root/tools/e2e/forceimport/mktorrent.py" "$dl/$movie" "$dl/torrents/radarr.torrent" >"$work/radarr.hash"
    stalled
}

# stalled: one torrent per app whose data is not under the client's download directory (it
# sits under WORK/stalled), so the client never finds data or peers; plant=seeded copies it
# into that directory, so the download completes.
stalled() {
    local app title
    mkdir -p "$work/stalled"
    for app in sonarr radarr; do
        case "$app" in
        sonarr) title="Breaking Bad S01E03 1080p WEB-DL x264-SNATCH" ;;
        *) title="Fight Club 1999 1080p WEB-DL x264-SNATCH" ;;
        esac
        mkdir -p "$work/stalled/$title"
        head -c 2097152 /dev/urandom >"$work/stalled/$title/$title.mkv"
        python3 -I "$root/tools/e2e/forceimport/mktorrent.py" "$work/stalled/$title" "$dl/torrents/$app-stalled.torrent" >"$work/$app-stalled.hash"
        if [ "$plant" = seeded ]; then cp -R "$work/stalled/$title" "$dl/$title"; fi
    done
}

# library DIR: the imported files; exactly one, so the unmapped file stayed behind.
library() {
    local n
    n=$(find "$dl/library/$1" -type f -name '*.mkv' | wc -l)
    [ "$n" -eq 1 ] || fail "library/$1 holds $n files, want 1: $(find "$dl/library/$1" -type f)"
    echo "ok   imported $(find "$dl/library/$1" -type f -name '*.mkv' -printf '%P\n')"
}

# client_url: the URL that tells the chosen download client is up.
client_url() {
    if [ "$client" = transmission ]; then echo "$transmission/transmission/web/"; else echo "$qbit"; fi
}

# client_pass: the password the *arr download client logs in with, written into WORK.
client_pass() {
    if [ "$client" = transmission ]; then printf '%s' "$FORCEIMPORT_TRANSMISSION_PASS"; else qbit_password; fi
}

pull_retry dc --profile tools pull --quiet
dc up -d --pull never sonarr radarr "$client" files
for url in "$sonarr" "$radarr" "$(client_url)"; do
    answers "$url"
done
(
    umask 077
    client_pass >"$work/client.pass"
)
SNATCHARR_LIVE_KEY_SONARR=$(api_key sonarr)
SNATCHARR_LIVE_KEY_RADARR=$(api_key radarr)
export SNATCHARR_LIVE_KEY_SONARR SNATCHARR_LIVE_KEY_RADARR
media
python3 -I "$root/tools/e2e/forceimport/arr_setup.py" "$work" "$plant"

if ! out=$(cd "$root" && SNATCHARR_FORCEIMPORT_LIVE="$work/live.json" \
    go test -count=1 -run '^TestLiveForceImport$' -v ./api/internal/arrclient/ 2>&1); then
    printf '%s\n' "$out" >&2
    fail "TestLiveForceImport failed"
fi
case "$out" in
*"--- SKIP"*) printf '%s\n' "$out" >&2; fail "TestLiveForceImport skipped" ;;
*"--- PASS: TestLiveForceImport "*) ;;
*) printf '%s\n' "$out" >&2; fail "TestLiveForceImport did not run" ;;
esac

if ! out=$(cd "$root" && SNATCHARR_STALLED_LIVE="$work/stalled.json" \
    go test -count=1 -run '^TestLiveStalledRemoval$' -v ./api/internal/arrclient/ 2>&1); then
    printf '%s\n' "$out" >&2
    fail "TestLiveStalledRemoval failed"
fi
case "$out" in
*"--- SKIP"*) printf '%s\n' "$out" >&2; fail "TestLiveStalledRemoval skipped" ;;
*"--- PASS: TestLiveStalledRemoval "*) ;;
*) printf '%s\n' "$out" >&2; fail "TestLiveStalledRemoval did not run" ;;
esac
python3 -I "$root/tools/e2e/forceimport/verify_removal.py" "$work"
python3 -I "$root/tools/e2e/forceimport/arr_setup.py" "$work" --check-keys
echo "ok   Sonarr and Radarr removed the stalled torrent from $client through the production client, blocklisted"
library tv
library movies
echo "ok   Sonarr and Radarr force-imported the ID-matched download from $client, the unmapped file left behind"
