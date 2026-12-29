<!--
SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>

SPDX-License-Identifier: EUPL-1.2
-->

# SnatchArr Metadata Proxy (`metadata-proxy`)

`snatcharr-metadata-proxy` is the standalone outbound metadata proxy for SnatchArr ("snatch" means acquire a missing or cutoff-unmet media item, and "Arr" refers to the \*arr family of media applications; pronounce it "snatch-arr"), specified in [ADR-0049](../docs/adr/0049-metadata-proxy.md). Slice 1 implements the `CONNECT` forward-proxy binary in `log` and `enforce` modes, exposing one dedicated listener port per participating application (so the bounded `app` metric label requires no proxy credentials), refusing non-`CONNECT` plain-HTTP requests, refusing seeded indexer/download-client hosts, blocking built-in special-purpose IP ranges (private, loopback, link-local, CGNAT, and non-global-unicast IPv6) plus operator-configured `denied_prefixes` (where operators must list their cluster Service CIDRs before use) at dial time, and serving Kubernetes health probes (`/livez`, `/readyz`, `/startupz`) and Prometheus metrics (`/metrics`) on a separate admin HTTP listener.

## Configuration

The table below writes keys with dots for short; in a file, nest them below `metadata_proxy:` as in [config.example.yaml](config.example.yaml). Settings load through `golusoris/core/config` under the `metadata_proxy` key tree from `/etc/snatcharr/metadata-proxy.yaml` (if present), the file named by `APP_METADATA_PROXY_CONFIG_FILE` (required when set; it is checked and read once, and those bytes are what loads, so a later change to the path cannot reach startup), and `APP_*` environment variables (highest precedence).

`metadata_proxy.mode` applies to every listener of the instance. Switch an instance to `enforce` only after every app on it has passed its log-mode window, as required by [ADR-0049](../docs/adr/0049-metadata-proxy.md#rollout). Apps still in log mode need a separate instance until then.

| YAML key | Environment variable | Default | Description |
| :--- | :--- | :--- | :--- |
| `http.addr` | `APP_HTTP_ADDR` | `":8080"` | Admin HTTP listener address serving `/livez`, `/readyz`, `/startupz`, and `/metrics`. |
| `metadata_proxy.mode` | `APP_METADATA_PROXY_MODE` | `"log"` | `log` tunnels hosts outside `allow_hosts` (after hard refusals) and logs a warning; `enforce` refuses them with `403 Forbidden`. |
| `metadata_proxy.listeners` | `APP_METADATA_PROXY_LISTENERS` | *(required)* | List of `{app, port}` entries in YAML (or comma-separated `app:port` pairs in env). Ports must be unique and within `1..65535`. |
| `metadata_proxy.allow_hosts` | `APP_METADATA_PROXY_ALLOW_HOSTS` | `[]` | Metadata-provider host allow-list. Supports case-insensitive exact hosts (`skyhook.sonarr.tv`) and leading-dot subdomain suffixes (`.sonarr.tv`); a single trailing dot is ignored. Required when `mode` is `enforce`. |
| `metadata_proxy.refuse_hosts` | `APP_METADATA_PROXY_REFUSE_HOSTS` | `[]` | Seeded indexer and download-client hosts refused with `403` in both modes before any dial; same pattern syntax as `allow_hosts`. |
| `metadata_proxy.ports` | `APP_METADATA_PROXY_PORTS` | `[443]` | Allowed `CONNECT` destination ports (`1..65535`), as a YAML integer list or comma-separated integers in env. |
| `metadata_proxy.denied_prefixes` | `APP_METADATA_PROXY_DENIED_PREFIXES` | `[]` | Extra IPv4/IPv6 CIDRs refused at dial time in addition to built-in loopback, RFC 1918 private, link-local, CGNAT, and non-global-unicast IPv6 ranges. Cluster Service CIDRs are not auto-discovered: configure your cluster's Service CIDRs here before use (required whenever a cluster uses ranges outside the built-in deny list). IPv4-mapped IPv6 prefixes (`/96..128`) normalize to IPv4 prefixes. |
| `metadata_proxy.dial_timeout` | `APP_METADATA_PROXY_DIAL_TIMEOUT` | `10s` | Positive deadline for outbound TCP resolution and connection establishment, at most `30s`. |
| `metadata_proxy.idle_timeout` | `APP_METADATA_PROXY_IDLE_TIMEOUT` | `2m` | Closes a tunnel after this positive duration with no bytes transferred in either direction. |
| `metadata_proxy.max_tunnel` | `APP_METADATA_PROXY_MAX_TUNNEL` | `30m` | Positive maximum lifetime of any single established `CONNECT` tunnel. |
| `metadata_proxy.max_tunnels` | `APP_METADATA_PROXY_MAX_TUNNELS` | `256` | Positive upper bound on concurrent open tunnels per listener (`503` when full). |

The proxy resolves an approved hostname as an absolute name, so DNS search suffixes from the host are not applied. Short cluster names therefore do not resolve through the proxy.

Startup fails immediately with a wrapped error when no listener is configured, an app name or port is duplicated, any port is non-integer or outside `1..65535`, `mode` is not `log` or `enforce`, `mode` is `enforce` with an empty `allow_hosts`, a host pattern or CIDR is malformed, an explicit `APP_METADATA_PROXY_CONFIG_FILE` stat or read fails or times out, names a non-regular file or exceeds 1 MiB, or any timeout or concurrency bound is non-positive. It also fails when the file or the environment holds an unknown or misspelled key below `metadata_proxy`, when a file writes a key with dots (`metadata_proxy.mode: enforce`) instead of nesting it below `metadata_proxy:`, when a key has no value (`refuse_hosts:` with nothing after it, or an `APP_METADATA_PROXY_*` setting that is set but blank; write `[]` in the file for an empty list), when `allow_hosts`, `refuse_hosts` or `denied_prefixes` holds anything but strings, when `max_tunnels` is not a whole number or a listener `app` is not a string, when `dial_timeout`, `idle_timeout` or `max_tunnel` is written without a unit (use a string such as `10s`), or when `dial_timeout` is above `30s`.

Some mistakes do not stop startup. Only the first document of a YAML file is read, so settings after a `---` separator have no effect. A section or variable name that does not start like `metadata_proxy`, separators and case aside, is taken for another module's. A list in a later source replaces the list of an earlier one; the two are not combined. A blank `APP_METADATA_PROXY_CONFIG_FILE` counts as unset. While no other file is named, `/etc/snatcharr/metadata-proxy.yaml` counts as absent when the proxy cannot access it: name the file in `APP_METADATA_PROXY_CONFIG_FILE` to make it required.

A Kubernetes Service named `app-metadata-proxy` injects `APP_METADATA_PROXY_*` variables into pods, which now stop startup: set `enableServiceLinks: false` on the pod or give the Service another name.

## Seed `refuse_hosts` before routing the first app

`metadata_proxy.refuse_hosts` is the proxy's own list. It is separate from the proxy bypass list that each app needs, and filling one does not fill the other. It is empty by default. While it is empty, this second line of defence is off, yet the proxy still starts and reports ready. A host that is missing from an app's bypass list is then tunnelled in `log` mode.

1. Fill `refuse_hosts` with the public host of every indexer and download client configured in every app. The entries are host names or leading-dot suffixes. IP literals are rejected at startup, and `refuse_hosts` does not cover a target that an app addresses by IP. Add each public address that an app uses directly to `denied_prefixes` instead, as `/32` for IPv4 or `/128` for IPv6 (for example `198.51.100.7/32`).
2. Restart the proxy. The lists are compiled once at startup, so editing the file or sending `SIGHUP` does not change what a running proxy refuses.
3. While the proxy runs in `log` mode, verify each entry with a `CONNECT` through one of its listeners. `enforce` mode cannot prove the entry, because it also refuses every unlisted host with the same result. Replace `indexer.example.com` with the host from your entry, and for a suffix entry use a host name under that suffix:

```bash
curl -sS -o /dev/null -w '%{http_connect}\n' --noproxy '' --proxy http://127.0.0.1:8081 https://indexer.example.com:443/
```

The expected output is `403`, and `curl` also reports a failed tunnel and exits non-zero. A `403` alone is not proof, because a refused port or IP address returns it too. The proof is a proxy log line with `"metadata-proxy: tunnel finished"`, your host and `result=refused_host` (the exact layout depends on the log format). Do not use `metadata_proxy_tunnels_total` as proof: its `host` label does not name a host outside `allow_hosts`, and any other request through the same listener can increase the same counter.

An output of `200`, `502`, `503` or `504` means the entry did not match, because the request passed the host check and went on to the tunnel limit (`503`) or the dial (`200`, `502`, `504`). A `200` also means that `curl` sent one `GET /` request to the host. With `000` (for example, the proxy is unreachable) or `400` (malformed target) the host check did not run, so look at the log, fix the cause and repeat.

Check each address in `denied_prefixes` with the same command and the address as the target, for example `https://198.51.100.7:443/` (an IPv6 address goes in square brackets). The output is again `403`, and the log line names the address with `result=refused_ip`.

## Running locally

Both examples below bind the `CONNECT` listeners on all network interfaces (`:port`) without client authentication (`APP_HTTP_ADDR` restricts only the admin HTTP listener), and `log` mode tunnels unlisted public destinations that pass `refuse_hosts`, `ports`, and the dial SSRF guard. Restrict inbound access on those listener ports to trusted clients (for example with host firewall rules or network namespaces) before running either command on a shared network.

Run from the repository root with the example configuration file:

```bash
APP_METADATA_PROXY_CONFIG_FILE=metadata-proxy/config.example.yaml \
  go run ./metadata-proxy/cmd/snatcharr-metadata-proxy
```

Or run purely from environment variables:

```bash
APP_HTTP_ADDR=127.0.0.1:18080 \
APP_METADATA_PROXY_MODE=log \
APP_METADATA_PROXY_LISTENERS=sonarr:18081,radarr:18082 \
APP_METADATA_PROXY_ALLOW_HOSTS=skyhook.sonarr.tv,api.radarr.video \
  go run ./metadata-proxy/cmd/snatcharr-metadata-proxy
```

Verify probes and metrics against the environment-variable example above (labeled `metadata_proxy_*` collectors emit samples only after a proxy request records an outcome, so send one local plain-HTTP request that the `CONNECT` listener rejects with `405` without dialing upstream first):

```bash
curl -fsS http://127.0.0.1:18080/readyz
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:18081/
curl -fsS http://127.0.0.1:18080/metrics | grep '^metadata_proxy_refused_tunnels_total'
```

Readiness (`/readyz`) checks that configuration is loaded, every configured `CONNECT` listener is bound without a serve error, and graceful shutdown has not begun (`golusoris/k8s/health` fails `/readyz` with `503` during the `health.drain.delay` drain window while the `CONNECT` listeners remain bound before closing); it never dials an upstream metadata provider.

## `result` metric label values

`metadata_proxy_tunnels_total` (`app`, `host`, `result`, `mode`) and `metadata_proxy_tunnel_duration_seconds` (`app`, `host`, `result`) bound the `result` label to the following fixed allow-list:

| `result` | HTTP status | Meaning |
| :--- | :--- | :--- |
| `ok` | `200` | `CONNECT` tunnel established and closed cleanly or after idle/lifetime expiry. A clean end of one side is passed on as a half-close, so the other direction keeps running until it ends or the idle, lifetime or shutdown bound closes the tunnel. |
| `refused_method` | `405` | Non-`CONNECT` HTTP method refused (`Allow: CONNECT` returned; target/query/headers never logged). |
| `refused_target` | `400` | Malformed `CONNECT` authority (`host:port` missing or invalid). |
| `refused_host` | `403` | Target host matched `refuse_hosts`, or fell outside `allow_hosts` in `enforce` mode. |
| `refused_port` | `403` | Target port is not in `metadata_proxy.ports`. |
| `refused_ip` | `403` | Resolved IP address was blocked at dial time by the SSRF guard or `denied_prefixes`. |
| `refused_limit` | `503` | Listener reached `metadata_proxy.max_tunnels` concurrent open tunnels. |
| `dial_timeout` | `504` | Outbound TCP dial exceeded `metadata_proxy.dial_timeout`. |
| `dial_error` | `502` (or none after hijack) | Outbound TCP dial failed for another network error (for example, connection refused or DNS lookup failure), or post-dial tunnel setup failed (`Hijack`, clearing connection deadlines, or writing the `200 Connection established` response; no HTTP status can be sent once hijacked). |
| `transfer_error` | `200` | `CONNECT` tunnel established, then a transfer was cut short: the client bytes buffered before the `200` could not be written upstream, or a read or write in either direction failed with an unexpected error (for example a connection reset, or a broken pipe while the other side was still sending). Bytes moved before the failure are counted in `metadata_proxy_tunnel_bytes_total`. |

All pre-tunnel refusals (`400`, `403`, `405`, `503`) also increment `metadata_proxy_refused_tunnels_total{app}`. Hosts matching `allow_hosts` record their normalized `allow_hosts` entry on `host`; unlisted hosts fold into `other`.

## Slice 2 roadmap

Slice 2 adds provider-aware reverse-proxy caching for metadata providers whose base URL an application lets the operator point at the proxy (Lidarr, Readarr and its forks, Whisparr metadata base, Jellyfin MusicBrainz, and allow-listed read-only StashBox GraphQL queries), backed by `golusoris/cache/twotier` (in-process L1 plus Dragonfly L2) and the reverse-proxy metric family (`metadata_proxy_requests_total`, `metadata_proxy_duplicate_requests_total`, and `metadata_proxy_request_duration_seconds`).
