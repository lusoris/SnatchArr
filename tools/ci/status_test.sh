#!/bin/sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Planted cases for status.sh: job results with the verdict the rule must give, then the CI
# workflow against the rule table, unchanged and with one defect planted at a time.
#
#   tools/ci/status_test.sh
#
# Exit status: 0 every case behaved as recorded, 1 otherwise. Needs jq and awk.
set -eu

HERE="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=tools/ci/test_lib.sh
. "$HERE/test_lib.sh"
WORKFLOW="$HERE/../../.github/workflows/ci.yml"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

# Every job ran and succeeded; the change filter selected every component.
ALL="$(jq -n '
  [ "workflows", "renovate-presets", "secret-scan", "semgrep", "trivy", "changes", "commits", "api-lint", "api-test", "api-security", "api-openapi",
    "worker", "e2e", "image-smoke", "dev-compose", "dlclients-live", "arr-forceimport-live", "arr-pushtitle-live", "integrations-live", "web", "web-e2e-api", "web-visual", "proto", "deploy", "contracts", "governance", "docs", "licences", "logos", "release-e2e-map" ]
  | map({key: ., value: {result: "success", outputs: {}}}) | from_entries
  | .changes.outputs = ( [ "api", "worker", "web", "proto", "deploy", "governance", "contracts", "docs", "licences", "logos" ]
                         | map({key: ., value: "true"}) | from_entries )
')"
# No component selected: every filtered job is skipped.
NONE="$(printf '%s' "$ALL" | jq '
  .changes.outputs |= map_values("false")
  | (.["api-lint"], .["api-test"], .["api-security"], .["api-openapi"], .worker, .e2e, .["image-smoke"], .["dev-compose"], .["dlclients-live"], .["arr-forceimport-live"], .["arr-pushtitle-live"], .["integrations-live"], .web, .["web-e2e-api"], .["web-visual"],
     .proto, .deploy, .contracts, .governance, .docs, .licences, .["release-e2e-map"]).result = "skipped"
')"

accepted=0
refused=0

# expect WANT NAME COMMITS_EXPECTED BASE [JQ EDIT [NEEDLE]]: the rule must exit WANT (0 or 1)
# on BASE after JQ EDIT, and name NEEDLE when it refuses.
expect() {
  want="$1" name="$2" commits="$3" needs="$(printf '%s' "$4" | jq -c "${5:-.}")" needle="${6:-}"
  got=0
  out="$(NEEDS="$needs" COMMITS_EXPECTED="$commits" sh "$HERE/status.sh" 2>&1)" || got=$?
  check_case "$name" "$want" "$got" "$needle" "$out" "refused without"
  if [ "$want" -eq 0 ]; then accepted=$((accepted + 1)); else refused=$((refused + 1)); fi
  echo "ok   $name"
}

expect 0 "every job ran" true "$ALL"
expect 0 "no component changed" true "$NONE"
expect 0 "bot pull request or push: commits skipped" false "$NONE" '.commits.result = "skipped"'
expect 0 "only proto changed: e2e ran, the api jobs did not" true "$NONE" \
  '.changes.outputs.proto = "true" | (.proto, .e2e, .["image-smoke"]).result = "success"'
RELEASE_EXPECTED=true expect 0 "release-please pull request: release-e2e-map and web-e2e-api ran" false "$NONE" \
  '.commits.result = "skipped" | (.["release-e2e-map"], .["web-e2e-api"]).result = "success"'
RELEASE_EXPECTED=true expect 1 "release-please pull request, release-e2e-map skipped" false "$NONE" \
  '.commits.result = "skipped" | .["web-e2e-api"].result = "success"' "job release-e2e-map: skipped, must succeed"
RELEASE_EXPECTED=true expect 1 "release-please pull request, web-e2e-api skipped" false "$NONE" \
  '.commits.result = "skipped" | .["release-e2e-map"].result = "success"' "job web-e2e-api: skipped, must succeed"

expect 1 "workflows failed" true "$ALL" '.workflows.result = "failure"' "job workflows: failure, must succeed"
expect 1 "workflows skipped" true "$NONE" '.workflows.result = "skipped"' "job workflows: skipped, must succeed"
expect 1 "renovate-presets failed" true "$ALL" '.["renovate-presets"].result = "failure"' "job renovate-presets: failure, must succeed"
expect 1 "renovate-presets skipped" true "$NONE" '.["renovate-presets"].result = "skipped"' "job renovate-presets: skipped, must succeed"
expect 1 "changes failed, the rest skipped" true "$NONE" \
  '.changes = {result: "failure", outputs: {}}' "job changes: failure, must succeed"
expect 1 "api selected, api-test skipped" true "$ALL" \
  '.["api-test"].result = "skipped"' "job api-test: skipped, must succeed"
expect 1 "api selected, the live download clients skipped" true "$ALL" \
  '.["dlclients-live"].result = "skipped"' "job dlclients-live: skipped, must succeed"
expect 1 "api selected, the live force import skipped" true "$ALL" \
  '.["arr-forceimport-live"].result = "skipped"' "job arr-forceimport-live: skipped, must succeed"
expect 1 "api selected, the live push title skipped" true "$ALL" \
  '.["arr-pushtitle-live"].result = "skipped"' "job arr-pushtitle-live: skipped, must succeed"
expect 1 "only proto changed, e2e skipped" true "$NONE" \
  '.changes.outputs.proto = "true" | (.proto, .["image-smoke"]).result = "success"' "job e2e: skipped, must succeed"
expect 1 "docs changed, docs skipped" true "$NONE" \
  '.changes.outputs.docs = "true"' "job docs: skipped, must succeed"
expect 1 "licences changed, licences skipped" true "$NONE" \
  '.changes.outputs.licences = "true"' "job licences: skipped, must succeed"
expect 1 "web cancelled" true "$ALL" '.web.result = "cancelled"' "job web: cancelled, must succeed"
expect 1 "unselected job failed" true "$NONE" \
  '.deploy.result = "failure"' "job deploy: failure, may only be skipped"
expect 1 "commits skipped on a maintainer pull request" true "$NONE" \
  '.commits.result = "skipped"' "job commits: skipped, must succeed"
expect 1 "commits failed (draft)" true "$ALL" '.commits.result = "failure"' "job commits: failure, must succeed"
expect 1 "commits failed although not expected" false "$NONE" \
  '.commits.result = "failure"' "job commits: failure, may only be skipped"
expect 1 "job without a rule" true "$ALL" \
  '.stray = {result: "success", outputs: {}}' "job stray: no rule in tools/ci/status.sh"
expect 1 "job missing from needs" true "$ALL" 'del(.governance)' "job governance: not in needs, must succeed"
expect 1 "results are not an object" true '[]' . "the job results could not be read"

# Unreadable input and a missing COMMITS_EXPECTED must not pass either.
for row in "empty results|true|1" "broken results|true|1" "commits expectation missing||2"; do
  name="${row%%|*}" rest="${row#*|}"
  needs="$ALL"
  [ "$name" = "empty results" ] && needs=""
  [ "$name" = "broken results" ] && needs="{"
  got=0
  NEEDS="$needs" COMMITS_EXPECTED="${rest%%|*}" sh "$HERE/status.sh" > /dev/null 2>&1 || got=$?
  if [ "$got" -ne "${rest#*|}" ]; then
    echo "FAIL $name: exit $got, want ${rest#*|}" >&2
    exit 1
  fi
  refused=$((refused + 1))
  echo "ok   $name"
done

# mirror_refuses NAME NEEDLE AWK_PROGRAM: the workflow with one planted edit must be refused.
mirror_refuses() {
  awk "$3" "$WORKFLOW" > "$WORK/ci.yml"
  if cmp -s "$WORKFLOW" "$WORK/ci.yml"; then
    echo "FAIL $1: the planted edit changed nothing" >&2
    exit 1
  fi
  if out="$(sh "$HERE/status.sh" mirror "$WORK/ci.yml" 2>&1)"; then
    printf 'FAIL %s: accepted\n%s\n' "$1" "$out" >&2
    exit 1
  fi
  case "$out" in
    *"$2"*) ;;
    *)
      printf 'FAIL %s: refused without "%s"\n%s\n' "$1" "$2" "$out" >&2
      exit 1
      ;;
  esac
  refused=$((refused + 1))
  echo "ok   $1"
}

mirror_rc=0
mirror_out="$(sh "$HERE/status.sh" mirror "$WORKFLOW" 2>&1)" || mirror_rc=$?
check_case "the CI workflow matches the rule table" 0 "$mirror_rc" "matches the rule table" "$mirror_out"
accepted=$((accepted + 1))
echo "ok   the CI workflow matches the rule table"

mirror_refuses "job dropped from the needs of status" "job governance: not needed by the status job" \
  '!/^      - governance$/'
mirror_refuses "job that is not in the rule table" "job stray: no rule in tools/ci/status.sh" \
  '{ sub(/^  governance:$/, "  stray:"); print }'
mirror_refuses "condition of a job changed" \
  "job e2e: the workflow does not carry the condition of its rule (api,worker,proto)" \
  '/^    if: needs.changes.outputs.api == .true. .. needs.changes.outputs.worker / {
     print "    if: needs.changes.outputs.api == \047true\047"; next } { print }'
mirror_refuses "filter put on the workflows job" \
  "job workflows: the workflow does not carry the condition of its rule (always)" \
  '{ print } /^    name: Workflows / { print "    if: needs.changes.outputs.governance == \047true\047" }'
mirror_refuses "status no longer runs always" 'status: must run with "if: always()"' \
  '{ sub(/^    if: always\(\)$/, "    if: success()"); print }'
mirror_refuses "commits condition differs from the expectation" \
  "job commits: the workflow does not carry the condition of its rule (commits)" \
  '/^    if: github.event_name == / { print "    if: github.event_name == \047pull_request\047"; next } { print }'
# Planted bot-skip cases (#1069): the edit lands on the commits job and on COMMITS_EXPECTED
# alike, so the two still match and only the binding check can refuse it. SWAP replaces the
# text in SWAP_FROM with SWAP_TO once per line.
# shellcheck disable=SC2016 # an awk program: $0 is awk's record, not shell expansion
SWAP='{ i = index($0, ENVIRON["SWAP_FROM"])
        if (i) $0 = substr($0, 1, i - 1) ENVIRON["SWAP_TO"] substr($0, i + length(ENVIRON["SWAP_FROM"]))
        print }'
SKIP="!(github.event.pull_request.head.repo.full_name == github.repository && contains(fromJSON('[\"renovate[bot]\",\"snatcharr-release[bot]\"]'), github.event.pull_request.user.login) && !startsWith(github.head_ref, 'bot/'))"
export SWAP_FROM SWAP_TO
SWAP_FROM="$SKIP"
SWAP_TO="(github.event.pull_request.user.type != 'Bot' || startsWith(github.head_ref, 'bot/'))"
mirror_refuses "bots skipped by account type" \
  "status: COMMITS_EXPECTED skips pull requests by account type" "$SWAP"
SWAP_FROM="github.event.pull_request.head.repo.full_name == github.repository && "
SWAP_TO=""
mirror_refuses "bot skip not bound to this repository" \
  "status: COMMITS_EXPECTED does not bind the bot skip to this repository and the bot logins" "$SWAP"
SWAP_FROM="contains(fromJSON('[\"renovate[bot]\",\"snatcharr-release[bot]\"]'), github.event.pull_request.user.login) && "
mirror_refuses "bot skip not bound to the bot logins" \
  "status: COMMITS_EXPECTED does not bind the bot skip to this repository and the bot logins" "$SWAP"
# Planted draft cases (#147): the changes job stops a draft for every component job it feeds.
mirror_refuses "draft step dropped from the changes job" \
  'job changes: the first step is not "Stop on a draft pull request"' \
  '/^  changes:$/ { in_changes = 1 } /^  [a-z-]+:$/ && !/^  changes:$/ { in_changes = 0 }
   in_changes && /^      - (name: Stop on a draft pull request|\*stop-draft)$/ { skip = 1; next }
   skip && /^      - / { skip = 0 } !skip { print }'
mirror_refuses "draft step dropped from the semgrep job" \
  'job semgrep: the first step is not "Stop on a draft pull request"' \
  '/^  semgrep:$/ { in_job = 1 } /^  [a-z-]+:$/ && !/^  semgrep:$/ { in_job = 0 }
   in_job && /^      - (name: Stop on a draft pull request|\*stop-draft)$/ { skip = 1; next }
   skip && /^      - / { skip = 0 } !skip { print }'
# The jobs share the step through the YAML anchor &stop-draft: an alias reads the anchor's name.
# shellcheck disable=SC2016 # an awk program: $0 is awk's record, not shell expansion
mirror_refuses "anchored draft step names another step" \
  'job semgrep: the first step is not "Stop on a draft pull request"' \
  'prev == "      - &stop-draft" { sub(/name: Stop on a draft pull request$/, "name: Stop early") }
   { print; prev = $0 }'
mirror_refuses "expectation of the commits job removed" "status: no COMMITS_EXPECTED expression" \
  '!/^ *COMMITS_EXPECTED: /'
mirror_refuses "expectation of the release job removed" "status: no RELEASE_EXPECTED expression" \
  '!/^ *RELEASE_EXPECTED: /'

mirror_refuses "reusable commits workflow missing draft step" \
  'job commits: the first step is not "Stop on a draft pull request"' \
  '{ sub(/uses: \.\/\.github\/workflows\/commit-policy\.yml/, "uses: ./.github/workflows/nonexistent.yml"); print }'

echo "status rule: $accepted accepted, $refused refused"
