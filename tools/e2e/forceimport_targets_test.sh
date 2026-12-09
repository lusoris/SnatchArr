#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Each force-import client target must run its own client whatever the caller exported: with
# SNATCHARR_FORCEIMPORT_CLIENT set to another client, `make -n` of the target must show the
# planted.sh call with SNATCHARR_FORCEIMPORT_CLIENT=<its client> (PR 1521 review: the
# qBittorrent target inherited an exported transmission and ran Transmission twice).
#
#   tools/e2e/forceimport_targets_test.sh
#
# FORCEIMPORT_TARGETS_MAKEFILE names another Makefile to check (planted cases); default the
# repository Makefile. Exit status: 0 every target names its client, 1 otherwise.
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
makefile=${FORCEIMPORT_TARGETS_MAKEFILE:-$root/Makefile}
failed=0

# check TARGET OTHER: make -n of arr-forceimport-live-TARGET, with OTHER exported, must set TARGET.
check() {
    local out
    if ! out=$(SNATCHARR_FORCEIMPORT_CLIENT="$2" make --no-print-directory -n -C "$root" -f "$makefile" \
        "arr-forceimport-live-$1" 2>&1); then
        echo "FAIL $1: make -n failed: $out" >&2
        failed=1
        return 0
    fi
    if grep -q -F -e "SNATCHARR_FORCEIMPORT_CLIENT=$1 bash tools/e2e/planted.sh" <<<"$out"; then
        echo "ok   $1: sets SNATCHARR_FORCEIMPORT_CLIENT=$1 with $2 exported"
    else
        echo "FAIL $1: no planted.sh call with SNATCHARR_FORCEIMPORT_CLIENT=$1 ($2 exported):" >&2
        grep -F -e "planted.sh" <<<"$out" >&2 || echo "  (no planted.sh line)" >&2
        failed=1
    fi
}

check qbittorrent transmission
check transmission qbittorrent
exit "$failed"
