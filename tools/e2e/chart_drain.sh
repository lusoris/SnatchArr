# shellcheck shell=bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2

KUBE_REQUEST_SECS="${KUBE_REQUEST_SECS:-30}"
DRAIN_SECS="${DRAIN_SECS:-180}"

# drained scales the API Deployment to 0 and waits up to DRAIN_SECS until a successful pod listing
# is empty, bounding every kubectl request by KUBE_REQUEST_SECS and the remaining drain budget.
drained() {
    local start=$SECONDS left req_secs pods err_file last_err="" rc
    left=$((DRAIN_SECS < 1 ? 1 : DRAIN_SECS))
    req_secs=$((KUBE_REQUEST_SECS < left ? KUBE_REQUEST_SECS : left))
    kubectl -n "${ns:?set ns before calling drained}" --request-timeout="${req_secs}s" \
        scale "deploy/${release:?set release before calling drained}-api" --replicas=0 >/dev/null ||
        fail "could not scale ${release}-api to 0 in $ns"
    while ((SECONDS - start < DRAIN_SECS)); do
        left=$((DRAIN_SECS - (SECONDS - start)))
        if ((left < 1)); then
            left=1
        fi
        req_secs=$((KUBE_REQUEST_SECS < left ? KUBE_REQUEST_SECS : left))
        err_file=$(mktemp)
        if pods=$(kubectl -n "$ns" --request-timeout="${req_secs}s" \
            get pods -l app.kubernetes.io/component=api -o name 2>"$err_file"); then
            rm -f "$err_file"
            if [ -z "$pods" ]; then
                return 0
            fi
            last_err=""
        else
            rc=$?
            last_err=$(cat "$err_file")
            rm -f "$err_file"
            last_err="${last_err:-kubectl get pods exited $rc}"
        fi
        left=$((DRAIN_SECS - (SECONDS - start)))
        if ((left <= 0)); then
            break
        fi
        sleep "$((left < 2 ? left : 2))"
    done
    if [ -n "$last_err" ]; then
        fail "could not list API pods in $ns within ${DRAIN_SECS}s: $last_err"
    fi
    fail "API pods still present in $ns ${DRAIN_SECS}s after scaling to 0"
}
