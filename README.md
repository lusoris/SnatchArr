<!--
SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>

SPDX-License-Identifier: CC-BY-SA-4.0
-->
<!-- markdownlint-disable MD013 MD033 MD041 -->

<div align="center">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/fluid/readme-dark.png" />
  <img src="docs/assets/fluid/readme-light.png" alt="SnatchArr — Get what you're missing." width="1200" />
</picture>

SnatchArr asks your media managers to find missing releases and upgrades within a search budget you control.

[Install with Docker Compose](https://lusoris.github.io/SnatchArr/install-compose/) · [Deploy on Kubernetes](https://lusoris.github.io/SnatchArr/deployment/)

[Read the guide](https://lusoris.github.io/SnatchArr/) · [Download a release](https://github.com/lusoris/SnatchArr/releases)

[![Release](https://img.shields.io/static/v1?label=release&message=v0.8.1&style=for-the-badge&color=b295ff&labelColor=141229)](https://github.com/lusoris/SnatchArr/releases) <!-- x-release-please-version -->
[![Licence](https://img.shields.io/static/v1?label=licence&message=EUPL-1.2%20%C2%B7%20CC%20BY-SA%204.0&style=for-the-badge&color=e2a000&labelColor=141229)](LICENSES/)
[![Docs](https://img.shields.io/static/v1?label=docs&message=GitHub%20Pages&style=for-the-badge&color=71c1f7&labelColor=141229)](https://lusoris.github.io/SnatchArr/)

</div>

Connect Sonarr, Radarr, Lidarr, Whisparr or [Readarr](https://lusoris.github.io/SnatchArr/readarr/). SnatchArr sends searches in small batches, waits before retrying an item and slows down when your download client is busy.

## 🏷️ The name

- **Meaning:** To *snatch* is to acquire a missing or cutoff-unmet item, and “Arr” refers to the family of \*arr applications ([ADR-0020](docs/adr/0020-snatch-policy-defaults-and-presets.md), [ADR-0049](docs/adr/0049-metadata-proxy.md)).
- **Origin:** Combines *snatch* with the **\*arr** suite naming convention from Sonarr and Radarr, following the Huntarr ([newtarr](https://github.com/elfhosted/newtarr)) lineage.
- **Mark:** The two strokes of the [Fluid Precision S](docs/adr/0051-fluid-precision.md) trace the first letter of SnatchArr. The original mark remains available in settings.
- **Pronunciation:** "snatch-arr" ([ADR-0020](docs/adr/0020-snatch-policy-defaults-and-presets.md), [ADR-0049](docs/adr/0049-metadata-proxy.md)).

## 🎯 Why SnatchArr

| Huntarr / newtarr | SnatchArr |
| :--- | :--- |
| One setting set per app, shared by all instances | A snatch policy **per instance** |
| Hourly cap checked once per cycle | Stamina debited **for granted targets before dispatch** in a rolling 60-minute window, shared across workers |
| Processed items never expire | Afterglow with an exponential-backoff TTL per item, separate for missing and upgrades |
| Looks at the *arr queue size only | Watches qBittorrent, Transmission, Deluge, rTorrent, SABnzbd and NZBGet for backpressure |
| Python, single process, JSON files | Go control plane, Rust worker, Postgres, Helm, OpenAPI 3.1 |

- **Prowlarr indexer awareness:** Reads [Prowlarr](https://lusoris.github.io/SnatchArr/prowlarr/) query limits in read-only mode and defers snatches when all automatic-search indexers on an instance are exhausted.
- **Seerr request priority:** Syncs approved [Seerr](https://lusoris.github.io/SnatchArr/seerr/) requests and searches requested movies and series ahead of the backlog within normal stamina caps.
- **Observe-first queue management:** Classifies stalled, slow, failed, import-blocked and unwanted items through the \*arr queue API ([Queue management](https://lusoris.github.io/SnatchArr/queue-management/)), starting every rule in `observe` mode before any removal or force-import.
- **Deterministic dry-run previews:** Evaluates candidate filtering, selection and stamina quotes without dispatching searches or writing afterglow memory ([Concepts](https://lusoris.github.io/SnatchArr/concepts/#preview-and-dry-run)).

## 📸 Screenshots

Captured from an invented demo state, never a live instance; each image follows your light or dark theme. `make readme-screenshots` captures them again in the pinned Playwright image.

<table>
<tr>
<td width="50%"><picture>
<source media="(prefers-color-scheme: dark)" srcset="docs/assets/screenshots/overview-dark.png">
<img src="docs/assets/screenshots/overview-light.png" alt="Overview page showing hourly search use, instance health, schedules and recent searches" width="420">
</picture><br><sub>Overview</sub></td>
<td width="50%"><picture>
<source media="(prefers-color-scheme: dark)" srcset="docs/assets/screenshots/activity-dark.png">
<img src="docs/assets/screenshots/activity-light.png" alt="Activity page: the live feed of dispatched searches" width="420">
</picture><br><sub>Activity</sub></td>
</tr>
<tr>
<td width="50%"><picture>
<source media="(prefers-color-scheme: dark)" srcset="docs/assets/screenshots/instances-dark.png">
<img src="docs/assets/screenshots/instances-light.png" alt="Instances page: the Sonarr, Radarr and Lidarr instances SnatchArr drives" width="420">
</picture><br><sub>Instances</sub></td>
<td width="50%"><picture>
<source media="(prefers-color-scheme: dark)" srcset="docs/assets/screenshots/automation-dark.png">
<img src="docs/assets/screenshots/automation-light.png" alt="Automation page: schedule windows that pause snatching or override the hourly cap" width="420">
</picture><br><sub>Automation</sub></td>
</tr>
<tr>
<td width="50%"><picture>
<source media="(prefers-color-scheme: dark)" srcset="docs/assets/screenshots/connections-dark.png">
<img src="docs/assets/screenshots/connections-light.png" alt="Connections page showing two linked download clients and a linked Seerr, with Prowlarr and Configarr unlinked" width="420">
</picture><br><sub>Connections</sub></td>
<td width="50%"><picture>
<source media="(prefers-color-scheme: dark)" srcset="docs/assets/screenshots/system-dark.png">
<img src="docs/assets/screenshots/system-light.png" alt="System page: installation-wide settings" width="420">
</picture><br><sub>System</sub></td>
</tr>
</table>

## 🚀 Get started

Deploy on Kubernetes with the signed OCI Helm chart:

```sh
helm install snatcharr oci://ghcr.io/lusoris/charts/snatcharr --namespace snatcharr --create-namespace
```

The default install needs the CloudNativePG operator. For an external Postgres instead, set `postgres.cnpg.enabled=false` and point `postgres.external.dsnSecretRef` at a Secret that holds the DSN. Details, ArgoCD and a kind recipe: [Deployment](https://lusoris.github.io/SnatchArr/deployment/).

For a single Docker host, use the homelab Docker Compose bundle (`deploy/homelab/`): [Install with Docker Compose](https://lusoris.github.io/SnatchArr/install-compose/).

### Instances from Configarr

If you already run [Configarr](https://github.com/raydak-labs/configarr), point SnatchArr at its `config.yml` and `secrets.yml` and every instance is imported (and kept in sync) instead of being configured twice.

## 🧩 Architecture at a glance

```mermaid
%%{init: {'theme': 'base', 'themeVariables': {'fontFamily': 'ui-sans-serif, Segoe UI, Helvetica, Arial, sans-serif', 'fontSize': '15px', 'primaryColor': '#141229', 'primaryTextColor': '#f0f1fc', 'primaryBorderColor': '#b295ff', 'lineColor': '#b295ff', 'edgeLabelBackground': '#141229', 'tertiaryColor': '#080717'}}}%%
flowchart TD
  Web["web/ · SvelteKit SPA"]:::input
  API["api/ · Go 1.27 Control Plane"]:::step
  PG[("PostgreSQL / CNPG")]:::store
  Worker["worker/ · Rust snatch-worker"]:::step
  Arr["Sonarr · Radarr · Lidarr<br/>Whisparr · Readarr"]:::ext
  Aux["Prowlarr · Seerr · Configarr<br/>Download Clients"]:::ext
  Web <-->|"OpenAPI 3.1 + SSE"| API
  API <-->|"State, stamina & afterglow"| PG
  Worker -->|"gRPC WorkerService (lease/pull)"| API
  Worker -->|"Batch searches"| Arr
  API -.->|"Read limits & requests"| Aux
  classDef input fill:#080717,stroke:#71c1f7,stroke-width:2px,color:#f0f1fc
  classDef step fill:#141229,stroke:#b295ff,stroke-width:2px,color:#f0f1fc
  classDef store fill:#141229,stroke:#e2a000,stroke-width:2px,color:#f0f1fc
  classDef ext fill:#b295ff,stroke:#080717,stroke-width:2px,color:#080717
```

It is a from-scratch, cloud-native rewrite of the Huntarr lineage ([newtarr](https://github.com/elfhosted/newtarr)), built on the lusoris stack:

| Component | Stack |
| :--- | :--- |
| `api/` | Go 1.27 control plane on [golusoris](https://github.com/plurano/golusoris) with [goenvoy](https://github.com/plurano/goenvoy) *arr clients, OpenAPI 3.1, RFC 9457, SSE |
| `worker/` | Rust snatch-worker (tokio + tonic) that leases snatch runs from the API over gRPC |
| `web/` | SvelteKit SPA on [sveltesentio](https://github.com/plurano/sveltesentio), WCAG 2.2 AA / EN 301 549, en + de |
| `deploy/` | Distroless OCI images, Helm chart, CloudNativePG, ArgoCD |

## 📚 Guides and reference

| Guide | What it covers |
| :--- | :--- |
| [Concepts](https://lusoris.github.io/SnatchArr/concepts/) | Snatches, per-cycle selection, afterglow, stamina, foreplay, circuit breaker, quickies, schedules, dry-run previews, live SSE events |
| [Configuration](https://lusoris.github.io/SnatchArr/configuration/) | `APP_*` and `SNATCH_*` environment variables, runtime settings, profiles, OIDC and proxy-header SSO, Configarr linked mode |
| [Deployment](https://lusoris.github.io/SnatchArr/deployment/) | Signed OCI images, Helm chart, cosign and SLSA verification, CloudNativePG backup/restore and major upgrades, KEDA autoscaling, NetworkPolicy, ArgoCD, kind in incus VM, [Docker Compose](https://lusoris.github.io/SnatchArr/install-compose/) |
| [Queue management](https://lusoris.github.io/SnatchArr/queue-management/) | Observe-first strike rules, status-line classifier, ID-matched force-import, and [Download clients](https://lusoris.github.io/SnatchArr/download-clients/) backpressure |
| [Prowlarr](https://lusoris.github.io/SnatchArr/prowlarr/) | Read-only indexer stamina monitoring and query-limit gate semantics |
| [Seerr](https://lusoris.github.io/SnatchArr/seerr/) | Priority snatching for approved requests, request dashboard, and instance import |
| [Readarr (legacy)](https://lusoris.github.io/SnatchArr/readarr/) | Frozen legacy Readarr support and tested forks (Bookshelf, Chaptarr, Faustvii Readarr) |
| [API](https://lusoris.github.io/SnatchArr/api/) | OpenAPI 3.1 HTTP contract, RFC 9457 problem details, authentication, and gRPC `WorkerService` |
| [Metrics](https://lusoris.github.io/SnatchArr/metrics/) | Prometheus endpoints on API and worker, leader-only domain state gauges, ServiceMonitor, PodMonitor, and Grafana dashboard |
| [Roadmap](https://lusoris.github.io/SnatchArr/roadmap/) | Open version milestones (`0.9`–`0.15` and metadata provider tracks) generated from GitHub milestones |
| [ADRs](https://lusoris.github.io/SnatchArr/adr/) | Architectural Decision Records documenting control/data-plane split, pacing, UI, security, and integrations |

## 🤝 Contribute

Contributions follow the [Contributing Guide](CONTRIBUTING.md) and the canonical agent operating harness in [AGENTS.md](AGENTS.md):

- **Local setup:** `make setup` installs git hooks and initializes local state; `make dev` starts Postgres via Docker Compose alongside the API, worker, and web dev servers.
- **Verification gate:** Run `make verify-all` before opening a pull request. Every public interface requires positive, negative, and boundary tests (`HISS-15`), every route must pass Playwright + `axe-core` with zero WCAG 2.2 AA violations (`make web-e2e`), and commit subjects follow [Conventional Commits](CONTRIBUTING.md) and every commit carries a [`Signed-off-by` line](.github/workflows/commit-policy.yml).

## 💬 Support

- **Documentation:** <https://lusoris.github.io/SnatchArr/>
- **Bug reports and feature requests:** [GitHub Issues](https://github.com/lusoris/SnatchArr/issues)
- **Questions and community discussion:** [GitHub Discussions](https://github.com/lusoris/SnatchArr/discussions)
- **Security vulnerabilities:** Report privately under [SECURITY.md](SECURITY.md) rather than opening a public issue.

## 📈 Roadmap and releases

Pre-alpha, released: versions and their notes are on the [releases page](https://github.com/lusoris/SnatchArr/releases). Open version milestones (`0.9` through `0.15` and the `Metadata:*` tracks) are tracked on the [Roadmap](https://lusoris.github.io/SnatchArr/roadmap/) (`docs/roadmap.md`) and [GitHub Milestones](https://github.com/lusoris/SnatchArr/milestones).

Releases are cut by Release Please (`.github/workflows/release-please.yml`) and gated by `.github/workflows/release.yml` on a live cluster MCP dogfood status (`snatcharr/dogfood=success`, `.github/workflows/release-dogfood-gate.yml`) and end-to-end `amd64`/`arm64` image smoke checks. Each release publishes `ghcr.io/lusoris/snatcharr-api`, `ghcr.io/lusoris/snatcharr-worker` and the chart `oci://ghcr.io/lusoris/charts/snatcharr` (version tags only; `latest` stopped at 0.8.1, see [Image tags](https://lusoris.github.io/SnatchArr/deployment/#image-tags)), all cosign-signed with SLSA build provenance attestations, built in `.github/workflows/release-build.yml` at SLSA Build Level 3 for every release after v0.2.1; both images come with an SPDX SBOM, and the release page stays a draft until `verify` confirms every signature, checksum (`SHA256SUMS`), and provenance bundle (`provenance.sigstore.json`).

## ⚖️ Upstream and licence

<img src="web/static/brand/fluid/favicon-dark.svg" alt="" width="72" align="right" />

SnatchArr is a from-scratch, cloud-native rewrite of the Huntarr lineage ([newtarr](https://github.com/elfhosted/newtarr)), built on [golusoris](https://github.com/plurano/golusoris), [goenvoy](https://github.com/plurano/goenvoy) and [sveltesentio](https://github.com/plurano/sveltesentio).

Code: [EUPL-1.2](LICENSES/EUPL-1.2.txt). Documentation: [CC BY-SA 4.0](LICENSES/CC-BY-SA-4.0.txt). REUSE-compliant.

The [Fluid Precision artwork](LICENSES/LicenseRef-SnatchArr-Brand.txt) may be distributed with SnatchArr.

The legacy mark is derived from ["Female vulva.svg"](https://commons.wikimedia.org/wiki/File:Female_vulva.svg) by T. Kebert, Wikimedia Commons, [CC BY-SA 4.0](LICENSES/CC-BY-SA-4.0.txt), modified: cropped to the vulva, clitoral glans enlarged, vaginal opening shaded, recoloured ([ADR-0017](docs/adr/0017-anatomical-brand-mark.md)).

## Project checks and community

[![HISS-21](https://img.shields.io/static/v1?label=standards&message=HISS-21&style=for-the-badge&color=b295ff&labelColor=141229)](AGENTS.md)
[![Conventional Commits](https://img.shields.io/static/v1?label=commits&message=Conventional%20Commits&style=for-the-badge&color=b295ff&labelColor=141229)](CONTRIBUTING.md)
[![REUSE](https://img.shields.io/static/v1?label=REUSE&message=compliant&style=for-the-badge&color=71c1f7&labelColor=141229)](https://api.reuse.software/info/github.com/lusoris/SnatchArr)
[![WCAG 2.2 AA](https://img.shields.io/static/v1?label=a11y&message=WCAG%202.2%20AA&style=for-the-badge&color=71c1f7&labelColor=141229)](docs/adr/0015-ui-design-system-and-layout.md)
[![Issues](https://img.shields.io/static/v1?label=issues&message=GitHub&style=for-the-badge&color=71c1f7&labelColor=141229)](https://github.com/lusoris/SnatchArr/issues)
[![Discussions](https://img.shields.io/static/v1?label=discussions&message=GitHub&style=for-the-badge&color=71c1f7&labelColor=141229)](https://github.com/lusoris/SnatchArr/discussions)
[![Security policy](https://img.shields.io/static/v1?label=security&message=policy&style=for-the-badge&color=e2a000&labelColor=141229)](SECURITY.md)
[![Discord](https://img.shields.io/static/v1?label=Discord&message=join&style=for-the-badge&color=71c1f7&labelColor=141229&logo=discord&logoColor=white)](https://discord.gg/xrNmh56vb7)

## Standards & Governance

Governance: [praetor](https://github.com/tekmora/praetor) (HISS invariants, canonical `AGENTS.md`).

<!-- praetor:readme-governance:start -->
[![HISS Adopted][praetor-hiss-badge]][praetor-hiss-agents]

Praetor manages this repository's declared governance policy. This managed
block records adoption state; it is not a verification certificate.

**Verification**: `make verify-all` runs the repository's configured
verification cascade.

**HISS Audit**: `praetorctl audit` enforces policy, generated-surface
integrity, and the debt ratchet.

**Context Sync**: `praetorctl compile-context --verify` verifies every
generated agent context against `AGENTS.md`.

**Debt Baseline**: `.standards-baseline.json` anchors the debt ratchet at
0 recorded infractions; audit forbids growth.

[praetor-hiss-badge]: https://img.shields.io/badge/Standards-HISS%20Adopted-blue
[praetor-hiss-agents]: https://github.com/lusoris/SnatchArr/blob/HEAD/AGENTS.md
<!-- praetor:readme-governance:end -->
