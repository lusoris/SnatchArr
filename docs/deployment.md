<!--
SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
SPDX-License-Identifier: CC-BY-SA-4.0
-->

# Deployment

Two images, one chart. The API image carries the UI; the worker only dials the API. For a
single Docker host see [Install with Docker Compose](install-compose.md).
Both are distroless static, non-root (65532), read-only, and satisfy the *restricted*
Pod Security Standard.

| Artifact | Where |
| --- | --- |
| `ghcr.io/lusoris/snatcharr-api` | Go control plane + embedded SPA (HTTP 8080, gRPC 9090) |
| `ghcr.io/lusoris/snatcharr-worker` | Rust snatch-worker (HTTP 8081: `/livez`, `/readyz`, `/metrics`) |
| `oci://ghcr.io/lusoris/charts/snatcharr` | Helm chart |

Every image and the chart are signed with cosign (keyless, GitHub OIDC) and carry a SLSA
build provenance attestation in the registry. The GitHub release holds the chart archive, an
SPDX SBOM per image, a checksum file `snatcharr-<version>-SHA256SUMS` over those files, and
`snatcharr-<version>-provenance.sigstore.json`: one provenance attestation that names every
file of the page, the checksum file included, as its subject. Images carry version tags only
(see [Image tags](#image-tags)); `latest` stopped moving at 0.8.1.

Verify an artifact before you deploy it. The check needs only `cosign` (2.4 or later) and no
forge login. It requires the signing certificate to name one of this repository's release
workflows, run on the release tag at the commit of that tag, so an artifact built from any
other commit is refused. After 0.2.1 the images and the chart are built, signed and attested
in `.github/workflows/release-build.yml`, a reusable workflow that only builds and restores no
cache (SLSA Build Level 3); the files of the release page and every earlier release are signed
by `.github/workflows/release.yml`. The check accepts these two workflows and no other. Look
the commit up once:

```sh
git ls-remote https://github.com/lusoris/SnatchArr 'refs/tags/v0.2.1^{}' refs/tags/v0.2.1
```

The last line is the commit (an annotated tag prints two lines; the `^{}` one is the commit).
Then check both images and the chart in the registry:

```sh
COMMIT=<commit of the tag>
tools/release/verify.sh ghcr.io/lusoris/snatcharr-api:0.2.1 lusoris/SnatchArr refs/tags/v0.2.1 "$COMMIT"
tools/release/verify.sh ghcr.io/lusoris/snatcharr-worker:0.2.1 lusoris/SnatchArr refs/tags/v0.2.1 "$COMMIT"
tools/release/verify.sh ghcr.io/lusoris/charts/snatcharr:0.2.1 lusoris/SnatchArr refs/tags/v0.2.1 "$COMMIT"
```

and the files of the release page, downloaded from the web page or with `gh release download`
into one directory:

```sh
tools/release/verify-page.sh page 0.2.1 lusoris/SnatchArr refs/tags/v0.2.1 "$COMMIT"
```

`verify.sh` prints the identity and commit it verified and runs these commands, which also
work without a checkout:

```sh
cosign verify ghcr.io/lusoris/charts/snatcharr:0.2.1 \
  --certificate-identity-regexp '^https://github\.com/lusoris/SnatchArr/\.github/workflows/release(-build)?\.yml@refs/tags/v0\.2\.1$' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-github-workflow-sha "$COMMIT"
cosign verify-attestation --new-bundle-format --type https://slsa.dev/provenance/v1 \
  ghcr.io/lusoris/charts/snatcharr:0.2.1 \
  --certificate-identity-regexp '^https://github\.com/lusoris/SnatchArr/\.github/workflows/release(-build)?\.yml@refs/tags/v0\.2\.1$' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-github-workflow-sha "$COMMIT"
```

For a file of the page, `verify-page.sh` checks the checksum file, refuses a file it does not
list, and runs `cosign verify-blob-attestation --new-bundle-format --bundle
snatcharr-<version>-provenance.sigstore.json` with the same identity flags on each file.

The release workflow (`.github/workflows/release.yml`, job `verify`) runs the same checks on
both images, the chart and the page, and fails the release when one is not covered. Before
that it proves the refusals: an unattested chart, another commit, another git ref and another
repository, and a prefix of the git ref or a ref whose dots would match any character
(`tools/release/verify-selftest.sh`), and for the page a wrong commit and a changed
chart with a rewritten checksum file.

Older releases: the release page carries checksum file and provenance bundle from 0.2.1 on;
earlier pages are not covered. 0.2.0 published nothing (no images, chart or page files; its
release notes say so): use 0.2.1, which carries the same changes. The chart carries an attestation from 0.1.5 on;
the charts up to 0.1.4 are signed only. 0.1.1 was rebuilt by hand from `main`: verify it with
`refs/heads/main` and commit `e0b3e17b1fd0cc81ed8756e43da2bb690fe3e53e`. A rebuild runs on the
tag it builds (`gh workflow run release.yml --ref v0.2.1 -f tag=v0.2.1`); the workflow
refuses to start on any other ref.

## Releases

### Image tags

Each release tags both images with these names and no others:

| Release | Image tags |
| --- | --- |
| Stable, `vX.Y.Z` | `X.Y.Z`, `X.Y` |
| Prerelease, `vX.Y.Z-rc.N` | `X.Y.Z-rc.N` |

`X.Y.Z` always names the same image. `X.Y` moves to the newest patch of that minor release, a
backport included; a prerelease never moves it. Pin `X.Y.Z`, ideally with its digest, when a
deployment must not change on its own. The chart is published under its version only.

`.github/workflows/release-build.yml` sets `flavor: latest=false` on `docker/metadata-action`
and runs `tools/release/image_tags_check.py` on its output before the build pushes anything:
the release stops when the tags are not exactly the set above. The CI `workflows` job and
`make workflows-verify` run the same script on every pull request. It replays the tag sets
measured from the pinned action
(`tools/release/testdata/image_tags/metadata-action-v6.2.0.jsonl`; the default flavor adds
`latest` to every stable release) and refuses a workflow that drops the flavor, adds a tag
pattern, or lets the build run without the check. The check step must run the script and
nothing else, with no `if:`, no `continue-on-error` and the default shell, and a step that
reads the tags after it must not run on failure (`always()`, `failure()`, `cancelled()`):

```sh
python3 -I tools/release/image_tags_check.py --self-test
python3 -I tools/release/image_tags_check.py
```

Exit 0 means the tags or workflows pass, 3 lists each refusal, 1 is an input or parse error.

Releases up to 0.8.1 also tagged both images `latest`. Later releases do not push it, so it
stays on 0.8.1:

| Image | `latest`, `0.8.1` and `0.8` resolve to |
| --- | --- |
| `ghcr.io/lusoris/snatcharr-api` | `sha256:555df7419e647ea4f0bc25bfed0e6890dab43ed0e3250dc311897d5074006d49` |
| `ghcr.io/lusoris/snatcharr-worker` | `sha256:6f1649ba6f905b1fb6f1895af1ad1d2866987cc0b158fb9fb8cc2d0b9df8226c` |

`latest` stays rather than being deleted. The registry deletes a whole package version, not a
single tag, and the version that carries `latest` also carries `0.8.1` and `0.8`: deleting it
would break every pull of `0.8.1`, `0.8` and those digests, including deployments that already
pinned them. Moving `latest` to each new release would bring back the floating tag this change
removes.

#### Migrate off latest

A deployment that pulls `latest` keeps running 0.8.1 and gets no later release. To move it:

1. Confirm what it runs. A container keeps the image it started from, so one that started
   before 0.8.1 still runs an older release although `latest` now names 0.8.1. Read the
   image of the running container, not the tag in the registry. Each command prints the
   registry digest; Docker also prints the version label of the image:

   ```sh
   # Docker and Compose, in the directory of compose.yaml (worker likewise)
   docker image inspect --format '{{json .RepoDigests}} {{index .Config.Labels "org.opencontainers.image.version"}}' \
     "$(docker inspect --format '{{.Image}}' "$(docker compose ps -q api)")"
   # Kubernetes, release snatcharr (component worker likewise)
   kubectl get pods -l app.kubernetes.io/instance=snatcharr,app.kubernetes.io/component=api \
     -o jsonpath='{range .items[*]}{.status.containerStatuses[0].imageID}{"\n"}{end}'
   ```

   When the digest is the 0.8.1 one in the table above, step 2 changes nothing on restart.
   Any other digest is an older release, and a restart that pulls `latest` moves it to 0.8.1:
   pin the version the label names instead, or read the release notes up to 0.8.1 first.
   The tag itself resolves in the registry with
   `skopeo inspect --format '{{.Digest}}' docker://ghcr.io/lusoris/snatcharr-api:latest`.

2. Pin the same image by version and digest:
   - Docker and Compose: `image: ghcr.io/lusoris/snatcharr-api:0.8.1@sha256:555df7419e647ea4f0bc25bfed0e6890dab43ed0e3250dc311897d5074006d49`,
     and the worker likewise. Docker pulls by the digest and keeps the tag for reading.
   - Helm: set `image.api.tag` and `image.worker.tag` to `0.8.1@sha256:<digest>` with the
     digests above. An empty tag takes the `appVersion` of the chart you install instead: the
     same image only with the 0.8.1 chart, and the newer release with any later chart. The
     chart fails the render for `latest`, with or without a digest, and names this section
     (`deploy/helm/snatcharr/tests/image_test.yaml`).
   - skopeo and other tools that refuse a tag and a digest together: use the digest alone,
     `docker://ghcr.io/lusoris/snatcharr-api@sha256:555df7419e647ea4f0bc25bfed0e6890dab43ed0e3250dc311897d5074006d49`.

3. Upgrade as usual: [Compose](install-compose.md#upgrade) or [Helm](#helm).
   `deploy/homelab/compose.yaml` pins both images by version and digest, and Renovate can
   move a `X.Y.Z@sha256:` pin from release to release. The chart renders
   `<repository>:<appVersion>` without a digest when the tags are empty. To keep a digest pin
   across an upgrade, set both tags to `X.Y.Z@sha256:<digest>` of the new release. Releases
   after 0.8.1 list those digests in the `artifacthub.io/images` annotation of the chart
   (step `inject image digests into Chart.yaml annotations` of
   `.github/workflows/release-build.yml`; the 0.8.1 chart lists tags only):
   `helm show chart oci://ghcr.io/lusoris/charts/snatcharr --version X.Y.Z`.

### Release notes closing claims

Release pull requests also run `make release-closes-check` in the `release-e2e-map` CI job. After offline planted cases, `tools/ci/release_closes_check.py` checks linked or bare `closes #N` claims in the newest `CHANGELOG.md` version section against GitHub issue states (`--repository` or `GITHUB_REPOSITORY`; `--api-dir` for offline fixtures). Exit 0 means all claimed issues are closed or no claims exist; exit 3 lists each open issue with its changelog line and the commit that line links to; exit 1 means an input or API failure, including more than 500 closing claims.

Cross-repository claims (`closes owner/repo#N` or links naming another GitHub repository) are checked against their own repository. The release workflow re-checks the tagged changelog at release time in case an issue was reopened after the pull request check. In the `release-e2e-map` job the step that holds the GitHub token is skipped for fork heads, because that job runs pull request code.

### Release dogfood gate

Before the release workflow builds or pushes an artifact (`job dogfood-gate`, `.github/workflows/release-dogfood-gate.yml`), `tools/release/dogfood_gate.py` checks the release-please tag commit against `release-please-config.json`. The tag commit must have one parent, touch only the manifest, changelog and `extra-files` paths declared in `release-please-config.json`, and its first-parent commit on `main` must carry a newest commit status `snatcharr/dogfood=success`. Release refuses the tag otherwise.

After the cluster serves that `main` commit, record the MCP dogfood pass (`SNATCHARR_URL` and `SNATCHARR_API_KEY` in the environment):

```sh
python3 -I tools/release/dogfood_pass.py --repository <owner>/<repository> --commit <main sha> --instance <label> --post
```

`dogfood_pass.py` checks `/api/v1/system/status` for `<main sha>`, exercises `/api/v1/mcp` over Streamable HTTP (`initialize`, `tools/list`, and `tools/call` on every read-only tool with no required inputs), and posts `snatcharr/dogfood=success` when at least one read-only tool ran and none failed (`make release-dogfood-check` runs the offline self-tests). `--instance` names the instance the pass ran on (for example `cluster`) in the status description and the output; the pass refuses to run without it. The gate accepts only a success whose description names the live instance (`cluster` by default, `--live-instance` to change), so post with `--instance cluster` from the live cluster only; a pass on another instance records its own label and does not satisfy the gate.

### Release page stays a draft until the gates pass

When a release pull request merges, release-please (`release-please-config.json`: `"draft": true`, `"force-tag-creation": true`) creates a draft GitHub release and pushes the `vX.Y.Z` tag immediately with the release GitHub App token (`.github/workflows/release-please.yml`). The tag push (`on: push: tags: ['v*']`) starts `.github/workflows/release.yml`, which runs `dogfood-gate`, `image-smoke`, `build`, `release-files`, and `verify` while the release page is still a draft (`release-files` and `verify` hold `permissions: contents: write` because GitHub exposes draft releases only to callers with push access). Only after every gate succeeds does the final job `publish` (`needs: [meta, dogfood-gate, image-smoke, build, release-files, verify]`) run `gh release edit "$TAG" --draft=false --verify-tag` and confirm via `gh release view "$TAG" --json isDraft,publishedAt` that `isDraft` is `false`.

To rebuild or re-verify an existing release tag by manual dispatch (idempotent when the tag's release is already published):

```sh
gh workflow run release.yml --ref vX.Y.Z -f tag=vX.Y.Z
```

`tools/ci/release_publish_order_check.py` runs in the CI `workflows` job on every pull request and in `make workflows-verify`, enforcing this ordering across `release-please-config.json` and `.github/workflows/*.yml` and `*.yaml`. It allow-lists release actions and `gh release` subcommands, and treats mutating release REST calls through `gh api`, `curl`, or `wget` as publishing. It also scans relative repository `.sh` and `.py` files named in run commands one level deep, including literal Python subprocess and shell commands; calls from those scripts to further scripts are not followed:

```sh
python3 -I tools/ci/release_publish_order_check.py --self-test
python3 -I tools/ci/release_publish_order_check.py
```

Exit codes:

- `0`: `release-please-config.json` sets `"draft": true` and `"force-tag-creation": true`, `release.yml` does not trigger on `release` (`published` or `created`), only `release.yml` publishes a release, and every publishing job transitively `needs` `dogfood-gate`, `image-smoke`, `build`, `release-files`, and `verify`.
- `1`: an input or parse error (missing or unreadable file, invalid JSON, YAML, shell quoting or Python, a duplicate mapping key, invalid release trigger types, or an exceeded scan bound).
- `3`: a policy violation (missing `draft: true` or `force-tag-creation: true`, a `release` `published`/`created` trigger, a workflow without a publishing job, an operation outside the allow-lists, publishing outside `release.yml`, or a publishing job that does not transitively depend on every required gate).

## Helm

For installations with Seerr links, follow the [Seerr upgrade and rollback procedure](seerr.md#upgrading-and-rolling-back).

Requirements: Kubernetes 1.29+, and the
[CloudNativePG](https://cloudnative-pg.io/) operator unless you bring your own Postgres.

```sh
helm install snatcharr oci://ghcr.io/lusoris/charts/snatcharr \
  --namespace snatcharr --create-namespace \
  --set config.publicUrl=https://snatcharr.example.com \
  --set api.ingress.enabled=true \
  --set 'api.ingress.hosts[0].host=snatcharr.example.com' \
  --set 'api.ingress.hosts[0].paths[0].path=/' \
  --set 'api.ingress.hosts[0].paths[0].pathType=Prefix' \
  --set networkPolicy.enabled=true
```

The first visit runs the setup wizard. `helm status` prints the port-forward command when
no Ingress or HTTPRoute is enabled.

When exposing the API behind an Ingress or reverse proxy, configure `config.trustedProxies`
(or `APP_SNATCHARR_PROXY_TRUSTED`) with the proxy or ingress controller CIDRs. The API uses
this list to trust `X-Forwarded-For` and resolve the client IP. Without trusted proxies,
all forwarded requests appear to arrive from the proxy's IP address, so 5 failed login
attempts by any client will lock out the proxy IP and block all users from logging in.

CI installs the chart on every pull request that touches `deploy/` or a Dockerfile
(`make e2e-chart-install`, `tools/e2e/chart_install.sh`): the defaults on CloudNativePG and an
upgrade from published chart 0.8.1 (`CHART_ROLLING_VERSION`) and from the newest published
chart when that differs, each until the API and worker Deployments are Available
and `/readyz` answers 200, and the upgrade must keep the generated Secret. A planted install
whose Secret holds the published development crypto key must be refused first, with the API's
error named.

### What the chart renders

| Resource | Notes |
| --- | --- |
| Job `-api-strategy-migration` | pre-install and pre-upgrade hook with its own ServiceAccount, Role and RoleBinding; see [API Deployment strategy migration](#api-deployment-strategy-migration) |
| Deployment `-api` | `Recreate` strategy; probes on `/startupz`, `/livez`, `/readyz` (readiness: Postgres and the leader gate, which is down while the election fails or a periodic loop failed to start); `/tmp` is a memory-backed emptyDir; `replicaCount` may exceed 1, periodic work runs on the elected replica |
| Deployment `-worker` | dials `<release>-api:9090`; liveness probe on `/livez` (port `worker.httpPort`, 8081), which fails once no API call succeeded for `worker.staleSecs` (180 s); readiness probe on `/readyz`, which also fails until the first successful API call (a lease long-poll returns within `worker.leaseWaitSecs`), so the Deployment is Available only once its workers reached the API; `/metrics` there counts failed API calls per call in `snatcharr_worker_api_failures_total`; optional HPA 1..4 on CPU, or a KEDA ScaledObject on queued runs (below) |
| Service `-api` | `http` 8080, `grpc` 9090 (h2c) |
| Ingress or HTTPRoute | `api.ingress.*` or `api.httpRoute.*` |
| CNPG `Cluster` `-db` | `postgres.cnpg.*`; the API reads the DSN from the operator's `-db-app` Secret |
| Secret `-secrets` | crypto key, CSRF secret, API-key HMAC secret, worker token |
| NetworkPolicy | worker may only reach the API, `networkPolicy.arrCidrs` and `networkPolicy.arrPeers` (both empty allow no *arr egress, never all of it); the API also reaches public HTTPS (`networkPolicy.publicHttpsEgress`); gRPC only from the worker |
| ServiceMonitor | `serviceMonitor.enabled` scrapes `/metrics` on the API |
| PodDisruptionBudget | per component, opt-in |

The image tags default to the chart's `appVersion`, so chart and images move together. A pinned
release tag (`image.api.tag`, `image.worker.tag`) older than the templates need fails the render:
the worker probes need a worker image newer than 0.2.1. The minimum per component lives in
`snatcharr.minImageVersion` (`templates/_helpers.tpl`); `tests/image_test.yaml` holds the planted
case, chart 0.1.8 with worker image 0.1.5. A tag that is no release, such as a commit build, is
not compared.

### API Deployment strategy migration

Chart 0.9.0 runs the API Deployment with `Recreate`, so an older API process never writes Seerr
links next to a newer one ([Seerr upgrade and rollback](seerr.md#upgrading-and-rolling-back)).
A Deployment that an earlier chart created under `RollingUpdate` still carries the
`spec.strategy.rollingUpdate` block the API server defaulted. Server-side apply cannot remove it,
because no field manager owns it, so the upgrade fails:

```text
spec.strategy.rollingUpdate: Forbidden: may not be specified when strategy `type` is 'Recreate'
```

Server-side apply is the Helm 4 default for `helm install`; `helm upgrade` and `helm rollback`
default to `--server-side auto`, which keeps the release's previous method. The ArgoCD
`Application` in `deploy/argocd/` applies server-side too.

The chart therefore runs a pre-install and pre-upgrade hook first
(`templates/api-strategy-migration.yaml`, on by default through `api.strategyMigration.enabled`).
Its Job runs `snatcharr-api migrate-deployment-strategy <api-deployment>` and sends one JSON
merge patch with field manager `snatcharr-strategy-migration`:

```json
{"spec":{"strategy":{"type":"Recreate","rollingUpdate":null}}}
```

- RBAC: the hook's own ServiceAccount, Role and RoleBinding grant `patch` on the one API
  Deployment by name and nothing else. Helm deletes them and the Job once the hook succeeds.
  When the Job fails, Helm still deletes the ServiceAccount, Role and RoleBinding, which
  succeeded before it, and keeps the failed Job for its log until the next hook run.
- Names: the hook objects take the chart's full name plus `-api-strategy-migration`. A full
  name longer than 40 characters becomes its first 31 characters, a hyphen and 8 hex digits
  of its SHA-256, so the Job name stays within the 63-character label limit and two releases
  in one namespace whose long full names share a prefix keep separate hook objects. When the
  31st character is a hyphen, it is dropped, so the prefix has 30 characters and the name
  carries one hyphen before the digits.
- Deadline: the Job has 240 seconds, image pull included, and retries twice.
- Fresh install: the API Deployment does not exist yet, the API server answers 404, and the
  Job exits 0 without a change.
- ArgoCD runs the hook as a `PreSync` hook.
- Image: the subcommand ships from API image 0.9.0. Both the `Recreate` strategy and the hook
  apply from API image 0.9.0 (`snatcharr.apiStrategyMigration` in `templates/_helpers.tpl`) or a
  pinned non-release build tag; while `Chart.yaml` still carries `appVersion: 0.8.1` and
  `image.api.tag` is empty, the chart omits both and keeps the default `RollingUpdate` strategy. A
  pinned release `image.api.tag` whose version number is older than 0.9.0 fails the render; the
  check compares only the version number, so it accepts 0.9.0 prereleases such as `0.9.0-rc.1` and
  turns on the strategy and the hook for them. Operators must not rely on the check to reject such
  a prerelease, and should pin one only if it ships the `migrate-deployment-strategy` subcommand.
- Scheduling: the hook Job takes `nodeSelector`, `tolerations` and only `nodeAffinity` from
  `api.affinity`; `podAffinity` and `podAntiAffinity` stay on the API Deployment so a required pod
  affinity cannot hold the hook pod `Pending` before any API pod exists.
- NetworkPolicy: the chart's policies select only the API and worker pods. In a namespace with
  its own default-deny egress policy, allow pods labelled
  `app.kubernetes.io/component=api-strategy-migration` to reach the Kubernetes API server.
- Without hooks (`helm upgrade --no-hooks`, `api.strategyMigration.enabled=false`, or a tool
  that drops Helm hooks), send the same patch once before the upgrade:

```sh
kubectl -n <namespace> get deployment \
  -l app.kubernetes.io/instance=<release>,app.kubernetes.io/component=api
kubectl -n <namespace> patch deployment <api-deployment> --type merge \
  --field-manager snatcharr-strategy-migration \
  -p '{"spec":{"strategy":{"type":"Recreate","rollingUpdate":null}}}'
```

A rollback to an earlier chart keeps `Recreate` under server-side apply, because the migration's
field manager still owns `spec.strategy.type`, and returns to `RollingUpdate` under client-side
apply. Drain the API before every rollback as the
[Seerr rollback procedure](seerr.md#upgrading-and-rolling-back) describes; the next upgrade's
hook migrates the Deployment again. A rollback across a database migration also needs the
database restored to a point before the upgrade
([Restore to a point before an upgrade](#restore-to-a-point-before-an-upgrade)): the older API
refuses the newer schema at start and writes nothing.

Checks: `tests/api_strategy_test.yaml` and `tests/api_strategy_migration_test.yaml` in the chart
hold the image version gate, the rendered hook, its RBAC, the `nodeAffinity`-only rule and the
opt-out; `api/internal/strategymigrate` tests DNS-1123 subdomain name validation, CA verification,
the patch, the 404 path and refused answers, including a 200 answer for another object;
`tools/e2e/chart_drain_test.sh` tests `tools/e2e/chart_drain.sh` against failed pod listings and
request-timeout bounds. `tools/e2e/chart_install.sh` (CI job `e2e-chart-install`) installs chart
0.8.1, the last published chart on `RollingUpdate`, fails unless its Deployment persisted
`rollingUpdate`, upgrades with that original Deployment, then drains, rolls back, restores
replicas and upgrades again, and requires the strategy to be exactly `{"type":"Recreate"}` after
each upgrade. It reads the schema version before and after the upgrade: when the upgrade moved
it, the rolled-back API must crash-loop with golang-migrate's `no migration found for version`
error, no API pod may be ready, and the version and dirty flag must stay unchanged; without a
move the rollback must become Ready. It repeats the same steps from the newest published chart
when that is another version.

### Worker autoscaling

The worker runs `worker.replicaCount` replicas unless one of two autoscalers owns the count,
between `worker.autoscaling.minReplicas` and `maxReplicas` (1..4):

- `worker.autoscaling.enabled=true`: a HorizontalPodAutoscaler on CPU
  (`targetCPUUtilizationPercentage`, 70). A worker waits on *arr most of the time, so CPU rises
  late.
- `worker.autoscaling.keda.enabled=true`: a KEDA `ScaledObject`
  (`templates/worker-scaledobject.yaml`) on queued runs. Prerequisites: [KEDA](https://keda.sh) in
  the cluster and a Prometheus that scrapes the API `/metrics` (for example
  `serviceMonitor.enabled=true` with the Prometheus Operator). Set
  `worker.autoscaling.keda.serverAddress` to that Prometheus. The default query is
  `max(snatcharr_runs{status="queued",namespace="<release namespace>"})`: the elected API replica
  exports the gauge every 30 seconds, and `max` keeps a stale series of a former leader from being
  added. `keda.query` replaces it, for example when your Prometheus labels the namespace
  differently. The worker count targets `keda.threshold` queued runs per replica, by default
  `worker.concurrency`. KEDA reads Prometheus, never the database, so it needs no database
  credentials.

The two are exclusive: KEDA creates its own HorizontalPodAutoscaler, and the chart refuses to
render both. With either one the Deployment leaves `replicas` to the autoscaler.

`make kind-keda-proof` (`tools/e2e/keda_scale.sh`, after `make kind-up`, inside the incus VM only)
installs KEDA and a minimal Prometheus (`deploy/kustomize/kind/prometheus.yaml`) and applies the
chart with `deploy/kustomize/kind/values-keda.yaml`. With 50 runs queued it first requires the
worker to stay at one replica while the query is planted to read 0, then to scale up within 120
seconds on the chart's query, and back to one replica within 600 seconds after every run is
cancelled.

### Metrics

The API and worker both serve Prometheus metrics on `/metrics`. See the comprehensive [Metrics and Observability](metrics.md) reference for metric names, types, labels, scrape configuration (ServiceMonitor and PodMonitor), Grafana dashboard setup, and leader-only domain state gauge behaviors.

### NetworkPolicy and in-cluster *arr apps

`networkPolicy.arrCidrs` allows egress by IP range. That reaches *arr apps outside the
cluster, but some CNIs never apply CIDR rules to traffic between pods they manage: Cilium
states that "CIDR rules do not apply to traffic where both sides of the connection are
either managed by Cilium" (its layer 3 policy docs). If your *arr apps, Seerr, Prowlarr
or download clients run as pods in the same cluster, select them in `networkPolicy.arrPeers`:

```yaml
networkPolicy:
  enabled: true
  arrPeers:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: media
```

An entry without `ports` allows every port of the pods it selects. To allow one port per
app, give the entry a `ports` list; the chart then renders an egress rule of its own for it:

```yaml
networkPolicy:
  enabled: true
  arrCidrs: []
  arrPeers:
    - podSelector:
        matchLabels:
          app.kubernetes.io/name: lidarr
      ports:
        - port: 8686
          protocol: TCP
```

A `podSelector` without a `namespaceSelector` selects pods in the release namespace only.
Each `ports` entry needs a `port` (number or port name) and may set `protocol` (TCP by
default) and `endPort`. `arrPeers` accepts `podSelector`, `namespaceSelector` and `ports`
only; IP ranges belong in `arrCidrs`, which always excludes the cloud metadata address and
allows every port. A rule for one port of an IP range belongs in `networkPolicy.extraEgress`.

### NetworkPolicy and public HTTPS

The API calls services on the internet: OIDC discovery of your identity provider, catalogue
sources and update checks. With `networkPolicy.enabled=true` the chart allows the API, not
the worker, TCP 443 to every IPv4 and IPv6 address outside `networkPolicy.publicHttpsEgress.except`:

| Range | Why it is excluded |
| --- | --- |
| `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16` | private networks (RFC 1918); *arr apps there go through `arrCidrs` |
| `100.64.0.0/10` | shared address space (RFC 6598), used by carrier NAT and some overlay networks |
| `169.254.0.0/16` | link-local, which holds the cloud metadata address `169.254.169.254` |
| `fc00::/7`, `fe80::/10` | IPv6 unique-local and link-local |

Without this rule a call to a public service waits until its timeout; the UI then says that
a network policy may be blocking egress. To keep the API off the internet, set:

```yaml
networkPolicy:
  enabled: true
  publicHttpsEgress:
    enabled: false
```

A narrower rule, for example to your identity provider's address only, belongs in
`networkPolicy.extraEgress`. `tests/networkpolicy_test.yaml` in the chart holds the rule with
the toggle on and off.

When a policy drops the packets, the API sees a dial timeout. The catalogue sources page then
shows the hint "egress may be blocked by network policy" with the raw error behind an expander
(`web/src/lib/egress.ts` decides which errors count).

### Secrets

The chart needs four secrets. Leave them empty and Helm generates them once, reusing the
existing Secret on upgrades (`helm.sh/resource-policy: keep`). Tools that render without
cluster access, such as ArgoCD, cannot reuse them, so create the Secret first:

```sh
kubectl -n snatcharr create secret generic snatcharr-secrets \
  --from-literal=crypto-key="$(openssl rand -hex 32)" \
  --from-literal=csrf-secret="$(openssl rand -hex 32)" \
  --from-literal=apikey-secret="$(openssl rand -base64 36)" \
  --from-literal=worker-token="$(openssl rand -base64 36)"
```

and set `secrets.existingSecret=snatcharr-secrets`. The crypto key encrypts every *arr
API key and download-client password at rest; losing it means re-entering them.

The Helm chart generates a random bootstrap secret (`setup-secret`) into the Secret by default,
locking `POST /auth/setup` on new clusters. Retrieve it for the first-run setup wizard:

```sh
kubectl -n snatcharr get secret snatcharr-secrets -o jsonpath="{.data.setup-secret}" | base64 -d; echo
```

If supplying an `existingSecret`, add `--from-literal=setup-secret="$(openssl rand -base64 36)"`
(or set `secrets.setupSecret`). When `existingSecret` is used without `setup-secret`, the deployment marks
the environment variable optional so existing clusters continue running without breaking.

### Postgres

`postgres.cnpg.enabled=true` (default) renders a CloudNativePG `Cluster` with
`postgres.cnpg.instances` replicas and `postgres.cnpg.storage.size` per instance;
`postgres.cnpg.extraSpec` is merged verbatim for backups, affinity or parameters, and
`postgres.cnpg.bootstrap` replaces the default `initdb` bootstrap, for a restore (see
[Backup and restore](#backup-and-restore)).
For an external database set `postgres.cnpg.enabled=false` and point
`postgres.external.dsnSecretRef` at a Secret holding the DSN. Only the API connects to
Postgres.

`sslmode=require` in the DSN encrypts the connection without checking the server
certificate. To verify it against the cluster CA (`verify-full`), mount the CA and point
the API at it. The settings override the DSN, and the CA file is re-read for every new
connection, so a rotated CA applies without a restart. With CloudNativePG the CA lives in
the `<cluster>-ca` Secret; mount only its `ca.crt`, never `ca.key`:

```yaml
config:
  extraEnv:
    - name: APP_DB_SSL_MODE
      value: verify-full
    - name: APP_DB_SSL_ROOTCERT
      value: /etc/snatcharr/db-ca/ca.crt
api:
  extraVolumes:
    - name: db-ca
      secret:
        secretName: pg-cluster-ca
        items:
          - key: ca.crt
            path: ca.crt
  extraVolumeMounts:
    - name: db-ca
      mountPath: /etc/snatcharr/db-ca
      readOnly: true
```

`verify-full` also checks the host name, so the DSN must name a host on the server
certificate, such as CloudNativePG's `<cluster>-rw.<namespace>.svc`.

The schema migrations that run at start use the same settings: a migrator that inherits
`APP_DB_DSN` also takes the `APP_DB_SSL_*` values and, when set, the password from the
`db.password_file` config key. A path in `APP_DB_SSL_*` must not contain a space. Before 0.1.3
the migrator ignored these settings and the API crash-looped on
`x509: certificate signed by unknown authority`; on 0.1.2 and older, add `sslrootcert=<path>` to
the DSN itself. An explicit `APP_DB_MIGRATE_DSN` is used exactly as given: it carries its own
password and TLS parameters. `TestMigratorConnection` in `api/internal/app` checks both rules
against a real server.

#### Backup and restore

With CloudNativePG, back up through the Barman Cloud plugin (the operator's in-tree
`barmanObjectStore` is deprecated). Install cert-manager and the plugin in the operator's
namespace as the plugin's installation docs describe, create an `ObjectStore` for your S3
bucket, and turn on WAL archiving in the chart:

```yaml
postgres:
  cnpg:
    extraSpec:
      plugins:
        - name: barman-cloud.cloudnative-pg.io
          isWALArchiver: true
          parameters:
            barmanObjectName: snatcharr-backups
```

Take base backups with a `ScheduledBackup` or an on-demand `Backup` of `method: plugin`. Keep
a copy of the `<release>-secrets` Secret with the backups: its crypto key decrypts the *arr API
keys and download-client passwords in the database, and a restored database without it means
re-entering them. The chart keeps this Secret when the release is uninstalled.

To restore, install the chart with a recovery bootstrap instead of `initdb`, pointing an
external cluster at the store and at the `serverName` of the lost cluster (by default its name,
`<release>-db`):

```yaml
postgres:
  cnpg:
    bootstrap:
      recovery:
        source: backup
        database: snatcharr
        owner: snatcharr
    extraSpec:
      externalClusters:
        - name: backup
          plugin:
            name: barman-cloud.cloudnative-pg.io
            parameters:
              barmanObjectName: snatcharr-backups
              serverName: snatcharr-db
```

`database` and `owner` make the operator create the `<release>-db-app` Secret the API reads its
DSN from. The recovered cluster archives nothing until you add the `plugins` entry again; give it
a new `serverName` parameter (for example `snatcharr-db-restored`) so it does not write into the
archive it was restored from. A bootstrap key inside `extraSpec` is refused, since it would
repeat the chart's own.

`make e2e-cnpg-backup-restore` runs these steps in CI on a kind cluster with the operator,
cert-manager, the plugin and a RustFS store (`tools/e2e/cnpg_backup_restore.sh`). It completes
the setup, takes a base backup, uninstalls the release and its database, and restores. It then
checks that every table reads back unchanged, that archiving runs again under the new
`serverName`, and that the API starts with the setup complete and the old password. A planted
reinstall without the recovery bootstrap must be refused first.

##### Restore to a point before an upgrade

To return to the database as it was before an upgrade, for example to roll back across a
migration, stop the recovery before the upgrade with a `recoveryTarget`. Without one the
operator replays the archived WAL to its end, the upgrade's migration included, and the older
API still refuses the schema. CloudNativePG offers two targets for this (upstream
`docs/src/recovery.md`, "Recovery targets"):

- `targetTime`: a time after the pre-upgrade base backup and before the upgrade started, with an
  explicit zone (RFC 3339). The operator picks the closest base backup before that time.
- `backupID` of the pre-upgrade backup with `targetImmediate: true`: the recovery stops where
  that backup ended.

```yaml
postgres:
  cnpg:
    bootstrap:
      recovery:
        source: backup
        database: snatcharr
        owner: snatcharr
        recoveryTarget:
          targetTime: "2026-12-08T09:00:00Z"
```

The operator runs a bootstrap only when it creates the cluster, so the restore replaces the
database. Uninstall the release with `helm uninstall <release> --wait` (the chart keeps the
`<release>-secrets` Secret), wait until no pod or PersistentVolumeClaim labelled
`cnpg.io/cluster=<release>-db` is left, then install the older chart version under the same
release name with this bootstrap and the `externalClusters` entry above. Give archiving a new
`serverName` as above. `make e2e-cnpg-backup-restore` runs the uninstall and the restore
without a recovery target.

#### Postgres major upgrade

CI, the release checks and the dev compose run Postgres 19. An installed database keeps the
major it was initialised with until you move it; SnatchArr itself needs no change for the
move, only a restart onto the upgraded database, after which its migrations bring the schema
to the current version.

**CloudNativePG** (`postgres.cnpg.*`): the operator upgrades in place from CloudNativePG 1.26.0
on (upstream `docs/src/postgres_upgrades.md`, "Offline In-Place Major Upgrades"). Postgres 19
needs CloudNativePG 1.30 or later (upstream `docs/src/supported_releases.md`), so upgrade the
operator first. An operator upgrade also restarts the instances of every cluster it manages. Set
`postgres.cnpg.imageName` to a Postgres 19 operand image built on the same OS distribution as
the running one and apply the chart. The operator then:

- stops every instance, replicas included, so the database is down for the whole upgrade;
- runs a job named after the primary with the suffix `-major-upgrade`, which calls
  `pg_upgrade --link`;
- restarts the primary and clones the replicas again, which takes long on a large database.

If the job fails, set `imageName` back to the previous image: the operator removes the failed
job and starts the old major again, with the data unchanged. With an empty `imageName` the
operator writes its default image into the cluster when the cluster is created, so an existing
cluster keeps its major when the operator moves on. A new cluster gets the default of the
operator at that time, Postgres 19 from CloudNativePG 1.30.3 on. Set `imageName` to an image of
the old major before you recover a cluster from a base backup of that major: a physical backup
does not start on another one. Afterwards run `ANALYZE` (statistics are not
carried over) and take a new base backup: point-in-time recovery does not cross the major
upgrade. With the Barman Cloud plugin, change `serverName` together with `imageName` so the
new timeline does not write into the old archive. Postgres 17.0 to 17.5 refuse the upgrade
while `max_slot_wal_keep_size` is set to anything but `-1`: upgrade to 17.6 or later first.

With the chart the whole upgrade is one value change:

```sh
helm upgrade snatcharr oci://ghcr.io/lusoris/charts/snatcharr --reuse-values \
  --set postgres.cnpg.imageName=ghcr.io/cloudnative-pg/postgresql:19.0-system-trixie
kubectl wait cluster/snatcharr-db --timeout=30m \
  --for=jsonpath='{.status.pgDataImageInfo.majorVersion}'=19
```

`make e2e-cnpg-pg-upgrade` runs this in CI on a kind cluster with the operator. It installs the
chart on the previous-major operand image `OLD_IMAGE` and changes the image to the current-major
image `NEW_IMAGE`, both pinned in `tools/e2e/cnpg_pg_upgrade.sh` (Postgres 18 to 19). It then
checks that the operator reports major 19, that every table reads back unchanged, that the
migration version is at least 7, and that the API starts with
the setup complete and the old password. A planted chart upgrade without the image change
must be refused first (`tools/e2e/cnpg_pg_upgrade.sh`). CI runs it on the API and worker
images built from the checkout (`UPGRADE_API_IMAGE`, `UPGRADE_WORKER_IMAGE`), because a release
pull request pins an appVersion whose images are not published yet; without them the test runs
the released images of the chart's appVersion.

**External Postgres** (`postgres.external.dsnSecretRef`): dump and restore with the client
tools of the new major. Stop the API first, so nothing writes during the dump (`kubectl scale deployment
<fullname>-api --replicas=0`; the full name is the release name when it
contains `snatcharr`, else `<release>-snatcharr`), then run against the old and the new
server:

```sh
pg_dump --format=custom --dbname="$OLD_DSN" \
  | pg_restore --no-owner --exit-on-error --dbname="$NEW_DSN"
```

Point the DSN Secret at the new server and scale the API up again. The new database must
exist and be owned by the role in `NEW_DSN`. `TestPostgresMajorUpgradeByDumpRestore` in
`api/internal/store` runs exactly this command from a Postgres 18 database holding a full
0.1.8 dataset into Postgres 19. It compares every table before and after the restore, then
migrates and reads instances, policies, runs, events and processed items through the API's
queries.

**Homelab compose** (`deploy/homelab/compose.yaml`): dump with the old image, move the old data
directory aside inside the volume, start the new image and restore. The commands are in
[install-compose.md](install-compose.md#postgres-major-upgrade), and
`make e2e-compose-pg-upgrade` runs them from a Postgres 18 install with a data read-back.

**Dev compose** (`deploy/compose/docker-compose.yml`): the volume is mounted at
`/var/lib/postgresql`, where the 19 image keeps its data in a per-major directory. A volume
first initialised by an 18 image, or an older one, does not start on 19: the container exits with `Error: in
18+, these Docker images are configured to store database data in a format which is
compatible with "pg_ctlcluster"` and points at the old data it found.

**On a Docker host that runs the homelab bundle, or ever ran it, do not remove this volume.**
Both compose files use the project name `snatcharr` and the volume `postgres-data`, so it is the same volume
and holds the homelab database, also while that stack is stopped or its containers are removed.
Docker keeps no record of which compose file filled a volume, so no command can show that it is
safe to delete. Move that database with the homelab steps above, and give the dev
stack its own project and volume with `COMPOSE_PROJECT_NAME=snatcharr-dev make dev`.

Set the same variable for every other command on that stack, for example
`COMPOSE_PROJECT_NAME=snatcharr-dev docker compose -f deploy/compose/docker-compose.yml down`.
Without it the command acts on the homelab project.

Only on a host that never ran the homelab bundle is the data disposable. There
`docker compose -f deploy/compose/docker-compose.yml down --volumes` removes the volume, and the
next `make dev` initialises it on 19. If you are not sure, keep the volume and use the separate
project.

### Configarr

Already running [Configarr](https://github.com/raydak-labs/configarr)? Mount the same
files and SnatchArr imports every instance from them (linked mode):

```yaml
configarr:
  enabled: true
  existingConfigMap: configarr-config   # key config.yml
  existingSecret: configarr-secrets     # key secrets.yml (optional)
```

### Coexistence with Cleanuparr

SnatchArr no longer integrates Cleanuparr: operators who keep Cleanuparr must not let it act on the same queues as SnatchArr's queue management.

## ArgoCD

`deploy/argocd/` holds an `AppProject` and an `Application` that track `main` with
automated prune and self-heal, server-side apply and retries. Override values under
`spec.source.helm.valuesObject`; keep `secrets.existingSecret` set, see above.

## Local cluster

`make kind-up` builds both images, starts an incus VM (`tools/incus-kind-vm.sh`, 6 CPUs
and 12 GiB by default), creates a kind cluster inside it, installs CloudNativePG and
applies `deploy/kustomize/kind` (restricted namespace, NetworkPolicy on, throwaway
secrets). kind never runs in host Docker: its kubelet changes kernel settings such as
`vm.overcommit_memory` that are not namespaced, so on the host it would change the
workstation's kernel (#61).

The host reaches the cluster through a dedicated kubeconfig:

```bash
export KUBECONFIG=$PWD/.kind/snatcharr.kubeconfig
kubectl -n snatcharr port-forward svc/snatcharr-api 8080:8080
```

`make kind-down` deletes the VM, its profile and the kubeconfig. The VM needs incus with
KVM on the host; `SNATCHARR_KIND_VM_CPUS` and `SNATCHARR_KIND_VM_MEMORY` size it. For plain
local development `make dev` starts Postgres with Docker Compose and runs the three
processes on the host.

## End-to-end image smoke

`make e2e-image-smoke` validates the built container images locally and in CI before release images are pushed:

- Builds `snatcharr-api:e2e` (with embedded SvelteKit SPA) and `snatcharr-worker:e2e` (Rust musl binary).
- Runs `tools/e2e/smoke.sh` in image mode against a temporary Postgres container (`tools/e2e/postgres.sh`).
- Proves distroless non-root execution (user `65532:65532`, `--read-only`, `--cap-drop ALL`, `no-new-privileges`).
- Proves the api image carries the CA bundle (`/etc/ssl/certs/ca-certificates.crt`) its outbound HTTPS calls read; the worker embeds its root certificates.
- Proves the embedded SvelteKit SPA serves `index.html` (text/html with SvelteKit markers) and hashed static assets (`/_app/immutable/...`).
- Proves runtime IANA time zone database availability by creating a disabled schedule window in `Europe/Berlin`: the API validates the zone with the image's zone data, since the binary embeds none.
- Proves multi-worker run leasing, stamina caps, afterglow deduplication, and liveness probes.
- Runs the api and both workers under the chart's `resources.limits.memory` (`docker run --memory`, no swap) and fails when a container's peak (cgroup `memory.peak`) passes 80 % of that limit (`MEM_SHARE`, `tools/e2e/mem_limits.sh`, cases in `tools/e2e/mem_limits_test.sh`). Measured on 2026-10-17: api 171 MiB of 256 MiB (67 %), each worker 8 MiB of 128 MiB. Raise a limit in `values.yaml` before the smoke fails, not after a pod is killed.

The release workflow runs the same smoke on amd64 before it pushes images, then builds both images for arm64 and runs `tools/e2e/arm64-check.sh`. The check reads the ELF header of each entrypoint and refuses a binary that is not aarch64, because both Dockerfiles cross-compile on the build platform and an image labelled arm64 can carry an amd64 binary. It then runs each binary under QEMU: the API must stop on one of the config errors the check lists, the worker must log its start. CI's image smoke runs the same check on the amd64 images (`CHECK_ARCH=amd64`), so a changed startup error fails the pull request, not the release; `tools/e2e/arm64-check_test.sh` holds the cases of the list.

To run the image smoke locally:

```sh
make e2e-image-smoke
```

To run against pre-built images without re-building:

```sh
SMOKE_SKIP_BUILD=1 E2E_API_IMAGE=<api-image> E2E_WORKER_IMAGE=<worker-image> make e2e-image-smoke
```

### Soak

`make e2e-soak` keeps the image smoke running for `SOAK_SECONDS` (default 600) after its checks. The API rotates every gRPC connection after `SOAK_CONNECTION_AGE` (default `15s`, instead of the production 2 minutes), so the workers' lease long-polls (30 s, the production default) cross many rotations. Every `SOAK_ROUND_SECONDS` (default 20) the soak starts a missing run on Sonarr and Radarr, then fails the round on:

- any failed worker API call (`snatcharr_worker_api_failures_total` on either worker grew);
- any failed run;
- a last worker contact (`worker_last_contact_at` in `/api/v1/system/status`) older than `SOAK_MAX_CONTACT_AGE` seconds (default 45: the long-poll plus 15).

At the end, at least two runs per round must be done. The workflow `.github/workflows/soak.yml` runs it nightly and on demand; a failure on main opens or comments on the issue "Soak fails on main". The soak catches lease calls cut at a connection rotation, calls a closing connection refused before sending them, and an event stream a closing connection refused before sending it (resent once on the next connection), which a shorter smoke run does not reach.

```sh
SOAK_SECONDS=1800 make e2e-soak
```
