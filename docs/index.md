<!--
SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
SPDX-License-Identifier: CC-BY-SA-4.0
-->

# SnatchArr

![Get what you're missing.](assets/fluid/readme-dark.png#only-dark)
![Get what you're missing.](assets/fluid/readme-light.png#only-light)

SnatchArr asks your media managers to find missing releases and upgrades within a search budget you control.

[Install with Docker Compose](install-compose.md){ .md-button .md-button--primary }
[Deploy on Kubernetes](deployment.md){ .md-button }

[How searches work](concepts.md)

Connect Sonarr, Radarr, Lidarr, Whisparr or [Readarr](readarr.md). Set an hourly
limit for each instance. SnatchArr sends searches in small batches, waits before
retrying an item and slows down when your download client is busy.

It is a from-scratch rewrite of the Huntarr lineage ([newtarr](https://github.com/elfhosted/newtarr)):
same intent, none of the code.

## Why another one

| Huntarr / newtarr | SnatchArr |
| --- | --- |
| One setting set per app, shared by all instances | A snatch policy **per instance** |
| Hourly cap checked once per cycle | Search budget debited **per dispatch**, shared across workers |
| Processed items never expire | Retry cooldown per item, separate for missing and upgrades |
| Looks at the *arr queue size only | Watches qBittorrent, Transmission, Deluge, rTorrent, SABnzbd and NZBGet for backpressure |
| Python, single process, JSON files | Go control plane, Rust worker, Postgres, Helm, OpenAPI 3.1 |

## Where things live

- [Concepts](concepts.md): snatches, afterglow, stamina, foreplay, quickies.
- [Configuration](configuration.md): environment, profiles, Configarr link.
- [Download clients](download-clients.md): discovery, backpressure, bandwidth pacing.
- [Seerr](seerr.md): requests snatched first, request dashboard, instance import.
- [Prowlarr](prowlarr.md): indexer stamina, limits, and gate semantics.
- [API](api.md): the OpenAPI contract and how to talk to it.
- [Deployment](deployment.md): images, Helm chart, CloudNativePG, ArgoCD, kind.
- [Architecture decisions](adr/README.md): why it is built the way it is.

## Status

Pre-alpha, released: versions and their notes are on the
[releases page](https://github.com/lusoris/SnatchArr/releases).

Code is [EUPL-1.2](https://github.com/lusoris/SnatchArr/blob/main/LICENSES/EUPL-1.2.txt),
documentation is CC BY-SA 4.0.
