#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Chart install and upgrade on a real cluster (#144). A server-side dry run cannot see a pod that
# never becomes Ready: 0.1.0 shipped a CSRF secret the API refused at start. This test
#   1. planted: installs the chart with an existing Secret that holds the published development
#      crypto key, which the chart renders but the API refuses in the prod profile; wait_ready
#      must refuse the install and name that error from the API log;
#   2. installs the chart with its defaults on CloudNativePG, waits until the API and worker
#      Deployments are Available and GET /readyz answers 200 through a port-forward, the API
#      strategy is exactly Recreate and the strategy migration hook left nothing behind (#1359);
#   3. installs a published chart on its released images, upgrades it to the chart of this
#      checkout and checks the same, plus that the generated Secret survived the upgrade
#      unchanged. Helm 4 installs with server-side apply and upgrades with the method of the
#      previous release, so the upgrade takes the server-side path that rejected the inherited
#      rollingUpdate (#1359); a second identical upgrade checks the hook is idempotent;
#   4. rolls that release back to the published chart after draining the API (docs/seerr.md)
#      and restores the replicas. When the upgrade moved the schema version, the older API must
#      refuse the newer schema with golang-migrate's "no migration found" error and leave the
#      version unchanged (a rollback across a migration needs the pre-upgrade backup restored,
#      docs/deployment.md "Backup and restore"); without a schema move it must become Ready.
#      Then it upgrades to this checkout once more.
# Steps 3 and 4 run from CHART_ROLLING_VERSION (default 0.8.1, the last published chart whose
# API Deployment used RollingUpdate), which must persist a rollingUpdate for the hook to clear,
# and again from CHART_PREVIOUS_VERSION (default: the newest version in the OCI repository) when
# that is another version.
# Each step runs in its own namespace, deleted before the next one starts.
#
# Needs a cluster with the CloudNativePG operator (CI: the kind cluster of the deploy job; on a
# workstation only inside a VM), helm, kubectl and curl. CHART_API_IMAGE and CHART_WORKER_IMAGE
# (repository:tag, already present on the nodes, for example through kind load) run the chart of
# this checkout on those images with pullPolicy Never; unset, it runs the released images of its
# appVersion. Every install and upgrade below requires the Recreate strategy, which the chart sets
# only for an API image of 0.9.0 or later or a pinned non-release tag, so before any install the
# script renders the API Deployment with these images and stops unless it is Recreate: while the
# appVersion is older, set CHART_API_IMAGE.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
chart="$root/deploy/helm/snatcharr"
oci=oci://ghcr.io/lusoris/charts/snatcharr
release=snatcharr
port="${CHART_PORT:-18283}"
ready_secs="${CHART_READY_SECS:-480}"
work=$(mktemp -d)
ns=""
pf=""

label="chart-install"
# shellcheck source=tools/e2e/live_lib.sh
. "$(dirname "$0")/live_lib.sh"
# shellcheck source=tools/e2e/chart_drain.sh
. "$(dirname "$0")/chart_drain.sh"

# diagnose prints what an operator needs to see why an install is not Ready.
diagnose() {
    kubectl -n "$1" get pods,deploy,cluster -o wide >&2 || echo "chart-install: no state in $1" >&2
    kubectl -n "$1" get events --sort-by=.lastTimestamp 2>/dev/null | tail -20 >&2 ||
        echo "chart-install: no events in $1" >&2
    kubectl -n "$1" logs "deploy/$release-api" --tail 30 >&2 || echo "chart-install: no API log in $1" >&2
}

drop_namespace() {
    if [ -n "$pf" ]; then
        kill "$pf" 2>/dev/null || echo "chart-install: port-forward already gone" >&2
        pf=""
    fi
    if [ -n "$ns" ] && [ "${CHART_KEEP:-0}" != 1 ]; then
        kubectl delete namespace "$ns" --timeout=180s >/dev/null 2>&1 ||
            echo "chart-install: could not delete namespace $ns" >&2
    fi
    ns=""
}

cleanup() {
    status=$?
    if [ "$status" -ne 0 ] && [ -n "$ns" ]; then
        diagnose "$ns"
    fi
    drop_namespace
    rm -rf "$work"
    exit "$status"
}
trap cleanup EXIT

new_namespace() {
    drop_namespace
    ns="snatcharr-$1"
    kubectl create namespace "$ns" >/dev/null
}

# api_log prints the last API log lines, with the kubectl logs flags $@. It fails when there is no
# log to read: an error, an empty log, or the kubelet's "unable to retrieve container logs"
# placeholder, which kubectl prints as the log itself with exit status 0.
api_log() {
    local out
    out=$(kubectl -n "$ns" logs "deploy/$release-api" "$@" --tail 20 2>/dev/null) || return 1
    case "$out" in
    "" | "unable to retrieve container logs"*) return 1 ;;
    esac
    printf '%s\n' "$out"
}

# crashing names an API container that restarted at least three times, with its last log lines.
# While the kubelet replaces the container, neither log can be read; that is no verdict yet, and
# the next poll asks again.
crashing() {
    local restarts log
    restarts=$(kubectl -n "$ns" get pods -l app.kubernetes.io/component=api \
        -o jsonpath='{range .items[*]}{.status.containerStatuses[0].restartCount}{"\n"}{end}')
    for r in $restarts; do
        if [ "${r:-0}" -ge 3 ]; then
            log=$(api_log --previous) || log=$(api_log) || return 1
            printf '%s\n' "$log"
            return 0
        fi
    done
    return 1
}

available() {
    [ "$(kubectl -n "$ns" get deploy "$release-$1" -o jsonpath='{.status.conditions[?(@.type=="Available")].status}')" = True ]
}

# wait_ready waits up to ready_secs for the API and worker Deployments to be Available and for
# GET /readyz to answer 200. It fails at once when the API crash-loops, with the API log.
wait_ready() {
    local start=$SECONDS log
    while ((SECONDS - start < ready_secs)); do
        if log=$(crashing); then
            fail "API crash-loops in $ns: $log"
        fi
        if available api && available worker; then
            break
        fi
        sleep 5
    done
    if ! available api || ! available worker; then
        fail "API or worker not Available in $ns after ${ready_secs}s"
    fi
    kubectl -n "$ns" port-forward "deploy/$release-api" "$port:8080" >"$work/pf.log" 2>&1 &
    pf=$!
    for _ in $(seq 30); do
        if curl -fsS --max-time 2 -o /dev/null "http://127.0.0.1:$port/readyz"; then
            echo "ok   $ns Ready in $((SECONDS - start))s: API and worker Available, /readyz 200"
            return 0
        fi
        sleep 1
    done
    fail "GET /readyz in $ns did not answer 200"
}

# strategy prints the API Deployment's spec.strategy as the API server returns it (JSON).
strategy() {
    kubectl -n "$ns" --request-timeout="${KUBE_REQUEST_SECS}s" \
        get deploy "$release-api" -o jsonpath='{.spec.strategy}'
}

# migrated fails unless the API strategy is exactly type Recreate without rollingUpdate and no
# object of the strategy migration hook is left in the namespace ($1 names the step).
migrated() {
    local got left
    got=$(strategy)
    [ "$got" = '{"type":"Recreate"}' ] || fail "$1: API strategy is $got, want {\"type\":\"Recreate\"}"
    left=$(kubectl -n "$ns" --request-timeout="${KUBE_REQUEST_SECS}s" \
        get job,serviceaccount,role,rolebinding \
        -l app.kubernetes.io/component=api-strategy-migration -o name)
    [ -z "$left" ] || fail "$1: strategy migration hook objects left: $left"
    echo "ok   $1: API strategy exactly Recreate, no hook object left"
}

# applied fails unless a field manager holds the API Deployment through server-side apply.
applied() {
    local managers
    managers=$(kubectl -n "$ns" --request-timeout="${KUBE_REQUEST_SECS}s" \
        get deploy "$release-api" \
        -o jsonpath='{range .metadata.managedFields[?(@.operation=="Apply")]}{.manager}{" "}{end}')
    [ -n "$managers" ] || fail "$1: no server-side apply manager on the API Deployment"
    echo "ok   $1: server-side apply by ${managers% }"
}

# secret_keys prints the generated Secret one key per line, sorted (a go-template ranges over a
# map in key order).
secret_keys() {
    # shellcheck disable=SC2016 # a go-template, not shell expansion
    kubectl -n "$ns" get secret "$release-secrets" \
        -o go-template='{{range $k, $v := .data}}{{$k}}={{$v}}{{"\n"}}{{end}}'
}

# schema_version prints the migration version and dirty flag of the release database as
# "VERSION DIRTY" (for example "62 f"), read with psql in the primary instance of the chart's
# CloudNativePG cluster.
schema_version() {
    local cluster="$release-db" primary db out
    primary=$(kubectl -n "$ns" --request-timeout="${KUBE_REQUEST_SECS}s" \
        get cluster "$cluster" -o jsonpath='{.status.currentPrimary}')
    db=$(kubectl -n "$ns" --request-timeout="${KUBE_REQUEST_SECS}s" \
        get cluster "$cluster" -o jsonpath='{.spec.bootstrap.initdb.database}')
    if [ -z "$primary" ] || [ -z "$db" ]; then
        fail "cluster $cluster in $ns names no primary instance or database"
    fi
    out=$(kubectl -n "$ns" --request-timeout="${KUBE_REQUEST_SECS}s" exec "$primary" -c postgres -- \
        psql -d "$db" -X -A -t -q -F ' ' -c 'SELECT version, dirty FROM schema_migrations') ||
        fail "could not read schema_migrations in cluster $cluster"
    case "$out" in
    *$'\n'*) fail "schema_migrations in cluster $cluster holds more than one row: $out" ;;
    [0-9]*' '[tf]) printf '%s\n' "$out" ;;
    *) fail "unexpected schema_migrations row in cluster $cluster: $out" ;;
    esac
}

# refused waits up to ready_secs for the API of the rolled-back chart $1 to crash-loop on the
# schema "VERSION DIRTY" $2 that the upgrade left, with golang-migrate's "no migration found for
# version" error in its log. It fails when an API pod is ready, when the API stops for another
# reason, and when the schema version or dirty flag changed.
refused() {
    local start=$SECONDS log="" ready
    while ((SECONDS - start < ready_secs)); do
        if log=$(crashing); then
            break
        fi
        log=""
        sleep 5
    done
    case "$log" in
    "") fail "the API of chart $1 did not crash-loop on schema version ${2%% *} within ${ready_secs}s" ;;
    *"no migration found for version ${2%% *}"*) ;;
    *) fail "the API of chart $1 stopped on schema version ${2%% *} for another reason: $log" ;;
    esac
    ready=$(kubectl -n "$ns" --request-timeout="${KUBE_REQUEST_SECS}s" \
        get deploy "$release-api" -o jsonpath='{.status.readyReplicas}')
    [ "${ready:-0}" -eq 0 ] || fail "the API of chart $1 has $ready ready pods on schema version ${2%% *}"
    [ "$(schema_version)" = "$2" ] || fail "the API of chart $1 changed schema version and dirty flag $2"
    echo "ok   rollback to chart $1 refused schema version ${2%% *}: no ready API pod, schema unchanged"
}

# require_recreate_api stops the run before any install unless the chart, rendered with the images
# of this run, gives the API Deployment the Recreate strategy that every check below requires. The
# chart's own image gate decides, so the script holds no copy of the version rule.
require_recreate_api() {
    local rendered
    rendered=$(helm template "$release" "$chart" "${images[@]}" \
        --show-only templates/api-deployment.yaml) || fail "helm template of the API Deployment failed"
    grep -qE '^[[:space:]]+type: Recreate$' <<<"$rendered" ||
        fail "the API image ${CHART_API_IMAGE:-of the released appVersion} gets no Recreate strategy from" \
            "the chart: set CHART_API_IMAGE to an API image of 0.9.0 or later"
}

add_image api "${CHART_API_IMAGE:-}"
add_image worker "${CHART_WORKER_IMAGE:-}"
echo "chart-install: api image ${CHART_API_IMAGE:-released appVersion}, worker image ${CHART_WORKER_IMAGE:-released appVersion}"
require_recreate_api
small=(--set postgres.cnpg.storage.size=1Gi)

# 1. Planted: the chart renders an install the API refuses; wait_ready must say so.
new_namespace plant
dev_key=$(sed -n 's/^const DevCryptoKey = "\([0-9a-f]*\)"$/\1/p' "$root/api/internal/config/config.go")
[ -n "$dev_key" ] || fail "planted: DevCryptoKey not found in api/internal/config/config.go"
kubectl -n "$ns" create secret generic planted \
    --from-literal=crypto-key="$dev_key" --from-literal=csrf-secret="$(openssl rand -hex 32)" \
    --from-literal=apikey-secret="$(openssl rand -hex 24)" \
    --from-literal=worker-token="$(openssl rand -hex 24)" \
    --from-literal=setup-secret="$(openssl rand -hex 24)" >/dev/null
helm install "$release" "$chart" -n "$ns" "${images[@]}" "${small[@]}" \
    --set secrets.existingSecret=planted >/dev/null
if out=$( (wait_ready) 2>&1); then
    fail "planted: an install on the published development key became Ready"
fi
case "$out" in
*"crash-loops"*"published development key"*) echo "ok   planted development-key install refused" ;;
*) fail "planted: refused for another reason: $out" ;;
esac

# 2. The default install of this checkout.
new_namespace install
helm install "$release" "$chart" -n "$ns" "${images[@]}" "${small[@]}" >/dev/null
wait_ready
migrated "fresh install"

# rollback_leg VERSION REPLICAS SCHEMA: step 4 after the upgrade from published chart VERSION in
# the current namespace. REPLICAS is the API replica count of the published install, SCHEMA the
# "VERSION DIRTY" of its database before the upgrade.
rollback_leg() {
    local previous=$1 replicas=$2 schema_from=$3 schema_to
    schema_to=$(schema_version)
    case "$schema_to" in
    *' f') ;;
    *) fail "the upgrade from chart $previous left the schema dirty: $schema_to" ;;
    esac
    echo "ok   schema version ${schema_from%% *} on chart $previous, ${schema_to%% *} after the upgrade"

    # 4. Roll back to the published chart with the API drained first (docs/seerr.md), then upgrade
    # again. Revision 1 is the published install; its replica count comes back after the rollback.
    # An older API cannot start on a schema the upgrade migrated: that rollback needs the
    # pre-upgrade backup restored (docs/deployment.md), so here the older API must refuse it.
    drained
    helm rollback "$release" 1 -n "$ns" >/dev/null
    kubectl -n "$ns" --request-timeout="${KUBE_REQUEST_SECS}s" \
        scale "deploy/$release-api" --replicas="${replicas:-1}" >/dev/null
    if [ "$schema_to" = "$schema_from" ]; then
        kubectl -n "$ns" rollout status "deploy/$release-api" --timeout="${ready_secs}s" >/dev/null ||
            fail "API rollout after the rollback to chart $previous did not finish"
        wait_ready
        kill "$pf" 2>/dev/null || echo "chart-install: port-forward already gone" >&2
        pf=""
        echo "ok   rollback to chart $previous after draining: Ready, API strategy $(strategy)"
    else
        refused "$previous" "$schema_to"
    fi
    helm upgrade "$release" "$chart" -n "$ns" --reuse-values "${images[@]}" >/dev/null
    kubectl -n "$ns" rollout status "deploy/$release-api" --timeout="${ready_secs}s" >/dev/null ||
        fail "API rollout after the upgrade following the rollback did not finish"
    wait_ready
    migrated "upgrade after the rollback to chart $previous"
}

# upgrade_leg VERSION STEP NEED: steps 3 and 4 from published chart VERSION in namespace
# snatcharr-STEP. NEED=rolling fails unless that chart persisted a rollingUpdate, so the strategy
# hook has a field to clear and the checks below cannot pass without it.
upgrade_leg() {
    # 3. Upgrade from the published chart.
    local previous=$1 need=$3 before replicas round schema_from
    new_namespace "$2"
    helm install "$release" "$oci" --version "$previous" -n "$ns" "${small[@]}" >/dev/null
    wait_ready
    echo "ok   published chart $previous installed"
    kill "$pf" 2>/dev/null || echo "chart-install: port-forward already gone" >&2
    pf=""
    secret_keys >"$work/secret-before.txt"
    before=$(strategy)
    case "$before" in
    *'"rollingUpdate":'*) echo "ok   chart $previous persisted the API strategy $before: the hook has a field to clear" ;;
    *) [ "$need" != rolling ] ||
        fail "chart $previous persisted the API strategy $before: no rollingUpdate, so the hook would not be exercised"
        echo "chart-install: chart $previous persisted the API strategy $before: no rollingUpdate, the hook only confirms" ;;
    esac
    applied "chart $previous install"
    replicas=$(kubectl -n "$ns" --request-timeout="${KUBE_REQUEST_SECS}s" \
        get deploy "$release-api" -o jsonpath='{.spec.replicas}')
    schema_from=$(schema_version)
    for round in first second; do
        helm upgrade "$release" "$chart" -n "$ns" --reuse-values "${images[@]}" >/dev/null
        kubectl -n "$ns" rollout status "deploy/$release-api" --timeout="${ready_secs}s" >/dev/null ||
            fail "API rollout after the $round upgrade from $previous did not finish"
        wait_ready
        kill "$pf" 2>/dev/null || echo "chart-install: port-forward already gone" >&2
        pf=""
        migrated "$round upgrade from chart $previous"
        applied "$round upgrade from chart $previous"
    done
    secret_keys >"$work/secret-after.txt"
    cmp -s "$work/secret-before.txt" "$work/secret-after.txt" ||
        fail "the generated Secret changed in the upgrade from $previous"
    echo "ok   upgrade from chart $previous to this checkout: Ready, Secret unchanged"
    rollback_leg "$previous" "$replicas" "$schema_from"
}

rolling="${CHART_ROLLING_VERSION:-0.8.1}"
previous="${CHART_PREVIOUS_VERSION:-$(helm show chart "$oci" | sed -n 's/^version: //p')}"
[ -n "$previous" ] || fail "no published chart version found at $oci"
upgrade_leg "$rolling" upgrade rolling
if [ "$previous" != "$rolling" ]; then
    upgrade_leg "$previous" upgrade-newest any
fi
echo "chart install, upgrade and rollback passed"
