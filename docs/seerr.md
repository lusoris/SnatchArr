<!--
SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
SPDX-License-Identifier: CC-BY-SA-4.0
-->

# Seerr

[Seerr](https://github.com/seerr-team/seerr) users ask for things; SnatchArr makes sure
those things get snatched first. The integration is read-only: SnatchArr never approves,
declines, retries or otherwise touches a request.

## Linking a Seerr server

`POST /api/v1/seerr` with the Seerr URL and an API key (Settings → General in Seerr).
Several links are fine. Each link can name a **fallback** Sonarr and Radarr instance for
requests whose Seerr server cannot be matched to a SnatchArr instance by URL or API key.

`POST /api/v1/seerr/{id}/import-instances` reads the Sonarr and Radarr servers Seerr is
configured with (API keys included) and creates a SnatchArr instance for each one that
does not exist yet, so nothing has to be typed twice. Imported instances carry the source
`seerr` and stay editable.

## What is synced

Every five minutes (or on `POST /api/v1/seerr/{id}/sync`) SnatchArr fetches the
**approved but not yet available** requests (`filter=processing`) and maps each one:

1. **Instance**: the Seerr server the request names, matched by URL or API key (4K
   servers to 4K requests), else Seerr's default server for that media type, else the
   link's fallback.
2. **Entity**: the Radarr movie (by TMDB id) or Sonarr series (by TVDB id) in that
   instance's library. A request whose media Seerr has not added to the *arr yet stays
   unresolved and is retried on the next sync.
3. **Title** and **requester**, for the dashboard.

Requests Seerr no longer lists as processing are dropped from the cache.

## Priority snatching

Resolved requests are handed to the worker with every snatch of that instance. Candidates
that belong to a requested movie or series are picked **before** anything else, within the
normal per-cycle count and stamina, so a request never waits behind the backlog. Afterglow
still applies: a requested item that was just searched rests like any other.

## Request dashboard

`GET /api/v1/seerr/requests` lists every cached request with its Seerr statuses, the
resolved instance and entity, when it was last snatched, and, for unresolved ones, why.
`POST /api/v1/seerr/requests/{linkId}/{requestId}/snatch` queues a quickie focused on that
one request.

| Field | Meaning |
| --- | --- |
| `request_status` | Seerr `MediaRequestStatus`: 1 pending, 2 approved, 3 declined, 4 failed, 5 completed |
| `media_status` | Seerr `MediaStatus`: 1 unknown, 2 pending, 3 processing, 4 partially available, 5 available |
| `resolved` | Mapped to an instance and a library entity; snatched first |
| `unresolved_reason` | What is missing when `resolved` is false |
| `last_snatched_at` | Last time a snatch searched for it |

## Upgrading and rolling back

Earlier API versions could match a Seerr TVDB identifier to an unrelated Whisparr v2
entity with the same numeric TPDB identifier. Drain older API processes before running
the corrected sync against the same database. Both scheduled and manual syncs write links.

- On Helm upgrades, the API Deployment uses `Recreate`. The API and UI are unavailable
  between revisions. Workers can reconnect once the API returns. If multiple releases
  share the database, drain every old API across those releases first. A pre-upgrade hook
  moves a Deployment that an earlier chart created from `RollingUpdate` to `Recreate`; see
  [API Deployment strategy migration](deployment.md#api-deployment-strategy-migration).
- For Compose or other deployments, stop every old API process and wait for its database
  sessions to close before starting the new API.
- The corrected sync ships with API 0.9.0. A released chart runs the API image of its own
  version, but a chart from a checkout before that release still says `appVersion: 0.8.1`
  and runs the older API, whose sync keeps the incorrect associations. On such a checkout,
  set `image.api.tag` to 0.9.0 or later before the sync.
- After the upgrade, sync each Seerr link using `POST /api/v1/seerr/{linkId}/sync`.
  A successful sync removes the incorrect association while preserving the request.

For a Helm rollback to an older chart, pause any GitOps reconciliation or API autoscaler
that could restore replicas during the drain.

1. For each release sharing the database, find its API Deployment in the release namespace
   by the labels `app.kubernetes.io/instance=<release>,app.kubernetes.io/component=api`.
   Take the intended replica count from `helm get manifest <release> --revision <N>` in
   that namespace. Target revisions can specify different counts.
2. Scale all those API Deployments to zero. Wait for all matching pods to terminate and
   their database sessions to close before running `helm rollback <release> <N>`.
3. Restore the target replica count for each release, verify the API rollout completes,
   and resume reconciliation against the intended revision.

A rollback across a database migration does not complete this way. When the upgrade applied
a migration, the older API refuses to start on the newer schema (its log names
`no migration found for version <N>`) and changes nothing, so its rollout never finishes.
Either upgrade to the newer chart again, or restore the database to a point before the upgrade
and install the older chart on it, as
[Restore to a point before an upgrade](deployment.md#restore-to-a-point-before-an-upgrade)
describes. A restore without a recovery target replays the upgrade's migration too, and the
older API still refuses the schema.

A rollback to an earlier chart keeps `Recreate` when the release uses server-side apply and
returns to `RollingUpdate` when it uses client-side apply. Either way the drain above keeps
older and newer API processes apart, and the next upgrade's hook migrates the Deployment again.

The previous version can recreate incorrect links. Drain and resync again when rolling forward.
