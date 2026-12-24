#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris
# SPDX-License-Identifier: EUPL-1.2
#
# Self-test of the start of tools/e2e/web-e2e-api.sh: which database it uses and which ports it
# picks. Needs neither Docker nor Postgres: a stub `docker` records that it was called, and every
# other case ends at the port check, before the first service starts.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
failed=0

printf '#!/bin/sh\necho "stub docker called" >&2\nexit 9\n' >"$work/docker"
chmod +x "$work/docker"

# expect NAME PATTERN [VAR=VALUE...]: the launcher must fail, and its output must match PATTERN.
expect() {
    local name=$1 pattern=$2 out status=0
    shift 2
    out=$(env -i PATH="$work:$PATH" SMOKE_API_BIN=/bin/false SMOKE_FAKEARR_BIN=/bin/false \
        "$@" timeout 60 bash "$script_dir/web-e2e-api.sh" 2>&1) || status=$?
    if [ "$status" -eq 1 ] || [ "$status" -eq 9 ]; then
        if [[ "$out" =~ $pattern ]]; then
            echo "ok   $name"
            return 0
        fi
    fi
    echo "FAIL $name: status $status, output '$out' (pattern '$pattern')" >&2
    failed=1
}

one=postgres://db.invalid/one
two=postgres://db.invalid/two

expect "no second DSN: postgres.sh starts a container" '^stub docker called$' SMOKE_DSN=$one
expect "the same DSN twice is refused" 'SMOKE_JELLYFIN_DSN must name another database' \
    SMOKE_DSN=$one SMOKE_JELLYFIN_DSN=$one
# The whole output is the port message, so the stub docker was not called.
expect "two DSNs: no Docker, and one port for both APIs is refused" \
    '^web-e2e-api: port 28180 is chosen for both api and jellyfin_api$' \
    SMOKE_DSN=$one SMOKE_JELLYFIN_DSN=$two SMOKE_API_PORT=28180 SMOKE_JELLYFIN_API_PORT=28180
# The second API's default must move above the first API's port. The clash with an override at
# the expected port shows which one the launcher picked.
expect "second API port defaults above the first" \
    '^web-e2e-api: port 28182 is chosen for both jellyfin_api and jellyfin_grpc$' \
    SMOKE_DSN=$one SMOKE_JELLYFIN_DSN=$two SMOKE_API_PORT=28181 SMOKE_JELLYFIN_GRPC_PORT=28182
expect "second gRPC port defaults above the first" \
    '^web-e2e-api: port 28192 is chosen for both jellyfin_api and jellyfin_grpc$' \
    SMOKE_DSN=$one SMOKE_JELLYFIN_DSN=$two SMOKE_GRPC_PORT=28191 SMOKE_JELLYFIN_API_PORT=28192

exit "$failed"
