<!--
SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
SPDX-License-Identifier: CC-BY-SA-4.0
-->

# Install with Docker Compose

One Docker host runs Postgres, the SnatchArr API (which serves the web UI) and one snatch
worker. The bundle lives in `deploy/homelab/`: `compose.yaml` and `env.example`. For
Kubernetes use the Helm chart instead, see [Deployment](deployment.md).

You need Docker Engine with the Compose plugin (`docker compose version`) and `openssl` to
generate the secrets.

## Install

1. Copy `deploy/homelab/compose.yaml` and `deploy/homelab/env.example` into an empty
   directory on the host, for example `/opt/snatcharr`. Take both files from the release tag
   you install, so the image pins match that release.
2. Create `.env` from the example and fill in every secret, each one generated with
   `openssl rand -hex 32`:

   ```sh
   cp env.example .env
   chmod 600 .env
   ```

   Compose refuses to start while a required secret is empty and names the missing one.
3. Set how the UI is reached. `SNATCHARR_BIND=127.0.0.1` publishes it on this host only;
   use `0.0.0.0` to reach it from the LAN. Set `SNATCHARR_PUBLIC_URL` to the address users
   open. On plain HTTP set `SNATCHARR_SESSION_SECURE=false`, since the browser drops secure
   cookies there; behind an HTTPS reverse proxy keep it `true`.
4. Start the stack and wait until every service with a health check reports healthy:

   ```sh
   docker compose up -d --wait
   docker compose ps
   ```

5. Open `SNATCHARR_PUBLIC_URL`. The first visit lands on the setup screen: create the admin
   account and enter `SNATCHARR_SETUP_SECRET` from `.env`. Then add your *arr instances.

All three containers run with a read-only root file system, no Linux capabilities and
`no-new-privileges`. Only the UI port is published; the worker reaches the API over the
compose network on gRPC port 9090.

## Health checks

Postgres reports its health through `pg_isready`, and the API starts only once Postgres is
healthy. The API and worker images are distroless: they carry no shell and no `curl`, so a
health check has to be a command of the binary itself. Both binaries answer a `healthcheck`
subcommand (`/snatcharr-api healthcheck` asks `/readyz`, `/snatch-worker healthcheck` asks
`/livez`; exit 0 = healthy). `compose.yaml` does not call it yet, so `docker compose up --wait`
returns once the API and worker containers run, which can be a few seconds before the API answers.

`make e2e-compose-smoke` starts this bundle with images built from the checkout, adds both
health checks, and checks that every service turns healthy, that `/setup` serves the UI and
that `/api/v1/auth/setup/status` reports a fresh install. CI runs it on
every pull request that changes the API, the worker, the web UI, their protocol or the
deployment files.

## Upgrade

For installations with Seerr links, follow the [Seerr upgrade and rollback procedure](seerr.md#upgrading-and-rolling-back).

**Check the Postgres major first.** If the `postgres` image of the new `compose.yaml` has another
major than yours, do not replace the file yet: the steps below do not move the database, and the
first command of the [Postgres major upgrade](#postgres-major-upgrade) needs your old
`compose.yaml`. Follow that section instead.

Read the release notes first, then take a backup (below). A bundle that pulls `latest` runs
0.8.1 and gets no later release: pin it first ([Migrate off latest](deployment.md#migrate-off-latest)). Replace `compose.yaml` with the one
from the new release tag, compare `env.example` for new variables, and restart:

```sh
docker compose pull
docker compose up -d --wait
```

The API applies its database migrations on start. Do not skip the backup: migrations only
move forward, and a downgrade needs the backup taken before the upgrade.

`make e2e-compose-app-upgrade` tests this path: seeds an install on the previous release,
restarts on candidate images, and verifies that schema migrations advance, settings and data
read back unchanged, the admin logs in and stored credentials decrypt. CI runs it on every
pull request that changes the API, the worker, the web UI, their protocol or the deployment
files.

A new Postgres major does not start on a data volume of the previous major. Move the database
across as below.

### Postgres major upgrade

This bundle ships Postgres 19 and mounts its volume at `/var/lib/postgresql`. An install that
runs Postgres 18 keeps its data in `18/docker` on that volume; one that runs Postgres 17, or
any earlier major, keeps it at `/var/lib/postgresql/data`. The official image refuses to start
19 on a volume that holds either ("there appears to be PostgreSQL data in"), so nothing starts
empty by accident. Coming from 18 the mount stays at `/var/lib/postgresql` and only the
directory on the volume changes, from `18/docker` to `19/docker`; coming from 17 or earlier the
mount itself moves up from `/var/lib/postgresql/data`. A `compose.yaml` of your own that still
mounts the `/data` path needs that change in step 2. The steps below leave Postgres 18; coming
from another major, replace `pg18` in every command. If you already replaced the old
`compose.yaml`, take it back from the release tag you ran before.

Each block stops at the first command that fails. Fix the cause before you go on: nothing
removes your old data before step 4.

1. With the old `compose.yaml` still in place, stop the API and worker, dump the database, check
   that the dump is readable and stop the rest:

   ```sh
   docker compose stop api worker &&
     docker compose exec -T postgres pg_dump -U snatcharr --format=custom snatcharr > snatcharr-pg18.dump &&
     docker compose exec -T postgres pg_restore --list < snatcharr-pg18.dump > /dev/null &&
     docker compose down
   ```

2. Put the new `compose.yaml` in place, then move the old data directory aside inside the
   volume. It stays there until you remove it, so you can go back:

   ```sh
   docker compose run --rm --no-deps --entrypoint sh postgres -c 'cd /var/lib/postgresql &&
     mkdir data-pg18 &&
     for entry in *; do [ "$entry" = data-pg18 ] || mv "$entry" data-pg18/ || exit 1; done'
   ```

   If the move stops partway, run the command under "To go back" below, then repeat this block.

3. Start the new Postgres on the emptied volume, restore the dump and start the rest:

   ```sh
   docker compose up -d --wait postgres &&
     docker compose exec -T postgres pg_restore -U snatcharr --no-owner --exit-on-error \
       --dbname=snatcharr < snatcharr-pg18.dump &&
     docker compose up -d --wait
   ```

   If `pg_restore` fails, the API stays stopped. Repeat this block with `--clean --if-exists`
   added to `pg_restore`, so it replaces what the failed run left behind. Do not repeat step 1:
   it would write over the dump.

4. Once SnatchArr runs and shows your data, remove the old data directory. After that you can
   only go back with a dump:

   ```sh
   docker compose exec -T postgres rm -rf /var/lib/postgresql/data-pg18
   ```

To go back before step 4, move the old data directory back. This drops everything written since
the upgrade. Do not use `docker compose down --volumes`: it deletes the old data directory too.
With the new `compose.yaml` still in place, run:

```sh
docker compose down &&
  docker compose run --rm --no-deps --entrypoint sh postgres -c 'cd /var/lib/postgresql &&
    test -d data-pg18 && rm -rf 19 &&
    for entry in data-pg18/*; do
      { [ ! -e "$entry" ] && [ ! -L "$entry" ]; } || mv "$entry" . || exit 1
    done && rmdir data-pg18'
```

Then put the old `compose.yaml` back and start it with `docker compose up -d --wait`.

`make e2e-compose-pg-upgrade` runs these steps on an install created on the previous major
(the image `api/internal/store/storetest` pins as `PreviousMajorImage`). It compares every
table of the database before and after, checks that setup stays complete and that the admin
logs in with the old password. It then lets the API and worker run on the new
major, goes back to the old one as described above, also with a saved directory that is still
empty, compares every table again and repeats the upgrade. No test runs the steps from
Postgres 17 or earlier.
It also runs twice with a step skipped, once without the move
in step 2 and once without the restore in step 3, and must refuse both. CI runs it on every
pull request that changes the API, the worker, the web UI, their protocol or the deployment
files.

## Backup and restore

Back up two things together: the database and `.env`. Without `SNATCHARR_CRYPTO_KEY` the *arr
API keys stored in the database cannot be decrypted.

```sh
docker compose exec -T postgres pg_dump -U snatcharr --format=custom snatcharr > snatcharr.dump
```

To restore, stop the API and worker so nothing writes, restore into the running Postgres, and
start them again:

```sh
docker compose stop api worker
docker compose exec -T postgres pg_restore -U snatcharr --clean --if-exists --no-owner \
  --exit-on-error --dbname=snatcharr < snatcharr.dump
docker compose up -d --wait
```

## Remove

`docker compose down` stops the stack and keeps the data volume. `docker compose down
--volumes` also deletes the database.
