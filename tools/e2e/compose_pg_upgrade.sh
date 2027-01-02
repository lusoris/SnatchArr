#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Postgres major upgrade of a homelab compose install (#252): starts deploy/homelab/compose.yaml
# on the previous Postgres major (storetest.PreviousMajorImage), completes the first-run setup
# and logs in, then runs the upgrade steps of docs/install-compose.md ("Postgres major upgrade")
# in order and proves
#   a. the new major serves the database (server major = storetest.Major);
#   b. every table of the public schema holds the same rows as before (row content hash);
#   c. the setup stays complete and the admin logs in with the password set before the upgrade;
#   d. the documented way back serves the old major with the rows it had before the upgrade.
#
# Image overrides (SMOKE_API_IMAGE, SMOKE_WORKER_IMAGE, SMOKE_POSTGRES_MIRROR): compose_lib.sh.
# UPGRADE_PLANT skips one documented step, and the test must refuse the result:
#   skip-move     start the new major on the old data directory;
#   skip-restore  start the new major on an empty data directory and never restore.
# Needs docker compose, curl, jq and openssl.
set -euo pipefail

label="compose-pg-upgrade"
# shellcheck source=tools/e2e/compose_lib.sh
. "$(dirname "$0")/compose_lib.sh"

storetest="$root/api/internal/store/storetest/storetest.go"
pin() { sed -n "s/^\t$1 *= *\"\?\([^\"]*\)\"\?\$/\1/p" "$storetest"; }
old_image=$(pin PreviousMajorImage)
old_major=$(pin PreviousMajor)
new_major=$(pin Major)
[ -n "$old_image" ] && [ -n "$old_major" ] && [ -n "$new_major" ] ||
    fail "could not read the Postgres pins from $storetest"

compose_init
# The install before the upgrade: compose.yaml with the previous-major image. Images from 18 on
# keep their data in a per-major directory below /var/lib/postgresql, the mount of compose.yaml.
sed -e "s#^\( *image: \)postgres:.*#\1$(mirrored "$old_image")#" \
    "$compose" >"$work/compose-old.yaml"
grep -q "postgres-data:/var/lib/postgresql\$" "$work/compose-old.yaml" ||
    fail "no postgres-data volume line in $compose"
new_files=("${files[@]}")
old_files=(-f "$work/compose-old.yaml")
if [ -f "$work/override.yaml" ]; then
    old_files+=(-f "$work/override.yaml")
fi
files=("${old_files[@]}")

psql_at() { dc exec -T postgres psql -U snatcharr -d snatcharr -v ON_ERROR_STOP=1 -Atc "$1"; }

server_major() { psql_at 'SHOW server_version_num' | awk '{ print int($1 / 10000) }'; }

fingerprint() {
    dc exec -T postgres psql -U snatcharr -d snatcharr -v ON_ERROR_STOP=1 -At \
        <"$root/tools/e2e/fingerprint.sql"
}

login() {
    curl -fsS --max-time 10 -o /dev/null -H 'Content-Type: application/json' \
        -d "{\"username\":\"admin\",\"password\":\"$password\"}" "$api/api/v1/auth/login"
}

# in_volume SCRIPT: run SCRIPT in a shell of the postgres image on the data volume, stack down.
in_volume() { dc run --rm --no-deps --entrypoint sh postgres -c "cd /var/lib/postgresql && $1"; }

# upgrade: steps 1 to 3 of the documentation up to the restore, on the running old install.
upgrade() {
    local aside="data-pg$old_major"
    dc stop api worker >/dev/null
    fingerprint >"$work/before.txt"
    dc exec -T postgres pg_dump -U snatcharr --format=custom snatcharr >"$work/snatcharr.dump" ||
        fail "pg_dump failed"
    dc exec -T postgres pg_restore --list <"$work/snatcharr.dump" >/dev/null ||
        fail "pg_dump wrote an unreadable dump"
    dc down
    files=("${new_files[@]}")
    if [ "${UPGRADE_PLANT:-}" != skip-move ]; then
        in_volume "mkdir $aside &&
            for entry in *; do [ \"\$entry\" = $aside ] || mv \"\$entry\" $aside/ || exit 1; done" ||
            fail "moving the old data directory aside failed"
    fi
    dc up -d --quiet-pull --wait --wait-timeout 240 postgres ||
        fail "the new postgres $new_major did not turn healthy"
    if [ "${UPGRADE_PLANT:-}" != skip-restore ]; then
        dc exec -T postgres pg_restore -U snatcharr --no-owner --exit-on-error --dbname=snatcharr \
            <"$work/snatcharr.dump" || fail "pg_restore failed"
    fi
}

# go_back: the documented way back to the old major while the old data directory is still there.
go_back() {
    local aside="data-pg$old_major"
    dc down
    in_volume "test -d $aside && rm -rf $new_major &&
        for entry in $aside/*; do
            { [ ! -e \"\$entry\" ] && [ ! -L \"\$entry\" ]; } || mv \"\$entry\" . || exit 1
        done && rmdir $aside" ||
        fail "moving the old data directory back failed"
    files=("${old_files[@]}")
}

# same_rows MAJOR: the database runs on MAJOR and holds the rows of before.txt (nothing writes yet).
same_rows() {
    [ "$(server_major)" = "$1" ] || fail "the install runs Postgres $(server_major), want $1"
    fingerprint >"$work/after.txt"
    diff -u "$work/before.txt" "$work/after.txt" >&2 || fail "data read-back differs on Postgres $1"
    echo "ok   Postgres $1: all $(wc -l <"$work/after.txt") tables read back unchanged"
}

# 1. An install on the previous major with a completed setup and one login.
dc config --quiet
dc up -d --quiet-pull --wait --wait-timeout 240 || fail "services did not turn healthy on $old_major"
[ "$(server_major)" = "$old_major" ] || fail "the install runs Postgres $(server_major), want $old_major"
password="upgrade-$(secret)"
complete_setup "$password" || fail "setup on $old_major failed"
login || fail "login on $old_major failed"
echo "ok   Postgres $old_major install: setup done"

# 2. The documented upgrade, read back from the database alone.
upgrade
grep -q '^schema_migrations 1 ' "$work/before.txt" || fail "no migration row before the upgrade"
grep -q '^users 1 ' "$work/before.txt" || fail "no user row before the upgrade"
same_rows "$new_major"
dc up -d --wait --wait-timeout 240 || fail "services did not turn healthy on $new_major"
login || fail "login on $new_major before going back failed"
echo "ok   API and worker ran on Postgres $new_major before the way back"

# 3. The documented way back, then the upgrade once more, read back through the API as well.
go_back
# A move that stopped at its first entry leaves the saved directory empty; the way back takes that too.
in_volume "mkdir data-pg$old_major" || fail "creating an empty saved directory failed"
go_back
dc up -d --wait --wait-timeout 240 postgres || fail "postgres $old_major did not turn healthy after going back"
same_rows "$old_major"
dc up -d --wait --wait-timeout 240 || fail "services did not turn healthy after going back"
login || fail "login after going back to $old_major failed"
echo "ok   back on Postgres $old_major, admin logs in"
upgrade
same_rows "$new_major"
dc up -d --wait --wait-timeout 240 || fail "services did not turn healthy on $new_major"
status=$(curl -fsS --max-time 10 "$api/api/v1/auth/setup/status") || fail "GET setup/status failed"
jq -e '.setup_complete == true' >/dev/null <<<"$status" ||
    fail "setup/status after the upgrade is $status, want setup_complete true"
login || fail "login with the password set on $old_major failed"
echo "ok   setup complete, admin logs in"

# 4. The documented clean-up of the old data directory leaves the install running.
dc exec -T postgres rm -rf "/var/lib/postgresql/data-pg$old_major" ||
    fail "removing the old data directory failed"
dc restart postgres >/dev/null
dc up -d --wait --wait-timeout 240 || fail "services did not turn healthy after the clean-up"
[ "$(psql_at 'SELECT count(*) FROM users')" = 1 ] || fail "user row missing after the clean-up"
echo "ok   old data directory removed, install still serves the data"
echo "compose Postgres $old_major -> $new_major upgrade passed"
