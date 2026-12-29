#!/bin/sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Planted cases for status.sh: the CI workflow against the rule table, unchanged and with one
# defect planted at a time.
#
#   tools/ci/status_test.sh
#
# Exit status: 0 every case behaved as recorded, 1 otherwise. Needs awk and cmp.
set -eu

HERE="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=tools/ci/test_lib.sh disable=SC1091
. "$HERE/test_lib.sh"
WORKFLOW="$HERE/../../.github/workflows/ci.yml"
STATUS_SH="${STATUS_SH:-$HERE/status.sh}"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

accepted=0
refused=0

got=0
out="$(sh "$STATUS_SH" 2>&1)" || got=$?
check_case "no arguments" 2 "$got" "usage:" "$out"
refused=$((refused + 1))
echo "ok   no arguments"

got=0
out="$(sh "$STATUS_SH" mirror "$WORKFLOW" 2>&1)" || got=$?
check_case "legacy mirror subcommand" 2 "$got" "usage:" "$out"
refused=$((refused + 1))
echo "ok   legacy mirror subcommand"

# refuses NAME NEEDLE AWK_PROGRAM: the workflow with one planted edit must be refused.
refuses() {
  awk "$3" "$WORKFLOW" > "$WORK/ci.yml"
  if cmp -s "$WORKFLOW" "$WORK/ci.yml"; then
    echo "FAIL $1: the planted edit changed nothing" >&2
    exit 1
  fi
  got=0
  out="$(sh "$STATUS_SH" "$WORK/ci.yml" 2>&1)" || got=$?
  check_case "$1" 1 "$got" "$2" "$out" "refused without"
  refused=$((refused + 1))
  echo "ok   $1"
}

clean_rc=0
clean_out="$(sh "$STATUS_SH" "$WORKFLOW" 2>&1)" || clean_rc=$?
check_case "the CI workflow matches the rule table" 0 "$clean_rc" "matches the rule table" "$clean_out"
accepted=$((accepted + 1))
echo "ok   the CI workflow matches the rule table"

refuses "continue-on-error on governance" \
  "job governance: continue-on-error hides its failure from the status job" \
  '{ print } /^  governance:$/ { print "    continue-on-error: true" }'
refuses "quoted continue-on-error on status" \
  "job status: continue-on-error hides its failure from the status job" \
  '{ print } /^  status:$/ { print "    \"continue-on-error\": false" }'
refuses "job dropped from the needs of status" "job governance: not needed by the status job" \
  '!/^      - governance$/'
refuses "unknown need after a comment" "job stray: no rule in tools/ci/status.sh" \
  '{ print } /^      - release-e2e-map$/ { print "      # More jobs"; print "      - stray" }'
refuses "job that is not in the rule table" "job stray: no rule in tools/ci/status.sh" \
  '{ sub(/^  governance:$/, "  stray:"); print }'
refuses "condition of a job changed" \
  "job e2e: the workflow does not carry the condition of its rule (api,worker,proto)" \
  '/^    if: needs.changes.outputs.api == .true. .. needs.changes.outputs.worker / {
     print "    if: needs.changes.outputs.api == \047true\047"; next } { print }'
refuses "filter put on the workflows job" \
  "job workflows: the workflow does not carry the condition of its rule (always)" \
  '{ print } /^    name: Workflows / { print "    if: needs.changes.outputs.governance == \047true\047" }'
refuses "filter after the steps of the workflows job" \
  "job workflows: the workflow does not carry the condition of its rule (always)" \
  '/^  [A-Za-z0-9_-]+:$/ {
     if (in_workflows) print "    if: false"
     in_workflows = /^  workflows:$/
   } { print }'
refuses "status no longer runs always" 'status: must run with "if: always()"' \
  '{ sub(/^    if: always\(\)$/, "    if: success()"); print }'
refuses "commits condition differs from allowed-skips" \
  "status: the steps differ from the rule table" \
  '/^    if: github.event_name == / { sub(/\047bot\/\047/, "\047other/\047") } { print }'
# Planted bot-skip cases (#1069): the edit lands on the commits job and on allowed-skips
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
refuses "bots skipped by account type" \
  "job commits: if condition skips pull requests by account type" "$SWAP"
SWAP_FROM="github.event.pull_request.head.repo.full_name == github.repository && "
SWAP_TO=""
refuses "bot skip not bound to this repository" \
  "job commits: if condition does not bind the bot skip to this repository and the bot logins" "$SWAP"
SWAP_FROM="contains(fromJSON('[\"renovate[bot]\",\"snatcharr-release[bot]\"]'), github.event.pull_request.user.login) && "
SWAP_TO=""
refuses "bot skip not bound to the bot logins" \
  "job commits: if condition does not bind the bot skip to this repository and the bot logins" "$SWAP"
# Planted draft cases (#147): the changes job stops a draft for every component job it feeds.
refuses "draft step dropped from the changes job" \
  'job changes: the first step is not "Stop on a draft pull request"' \
  '/^  changes:$/ { in_changes = 1 } /^  [a-z-]+:$/ && !/^  changes:$/ { in_changes = 0 }
   in_changes && /^      - (name: Stop on a draft pull request|\*stop-draft)$/ { skip = 1; next }
   skip && /^      - / { skip = 0 } !skip { print }'
refuses "draft step dropped from the semgrep job" \
  'job semgrep: the first step is not "Stop on a draft pull request"' \
  '/^  semgrep:$/ { in_job = 1 } /^  [a-z-]+:$/ && !/^  semgrep:$/ { in_job = 0 }
   in_job && /^      - (name: Stop on a draft pull request|\*stop-draft)$/ { skip = 1; next }
   skip && /^      - / { skip = 0 } !skip { print }'
# The jobs share the step through the YAML anchor &stop-draft: an alias reads the anchor's name.
# shellcheck disable=SC2016 # an awk program: $0 is awk's record, not shell expansion
refuses "anchored draft step names another step" \
  'job semgrep: the first step is not "Stop on a draft pull request"' \
  'prev == "      - &stop-draft" { sub(/name: Stop on a draft pull request$/, "name: Stop early") }
   { print; prev = $0 }'
refuses "condition of the commits job removed" "job commits: has no if condition" \
  '!/^    if: github\.event_name == /'
refuses "condition of the release-e2e-map job removed" "job release-e2e-map: has no if condition" \
  '!/^    if: startsWith\(github\.head_ref, \047release-please--\047\)$/'
refuses "reusable commits workflow missing draft step" \
  'job commits: the first step is not "Stop on a draft pull request"' \
  '{ sub(/uses: \.\/\.github\/workflows\/commit-policy\.yml/, "uses: ./.github/workflows/nonexistent.yml"); print }'

# Planted re-actors/alls-green and allowed-skips cases.
STEPS="status: the steps differ from the rule table"
refuses "commits missing in allowed-skips" "$STEPS" \
  '!/&& \047commits,\047 \|\| \047\047 \}\}$/'
refuses "web missing in allowed-skips" "$STEPS" \
  '!/&& \047web,\047 \|\| \047\047 \}\}$/'
refuses "one output dropped from the e2e entry only" "$STEPS" \
  '/&& \047e2e,\047/ { sub(/ \|\| needs\.changes\.outputs\.proto == \047true\047/, "") } { print }'
refuses "workflows added to allowed-skips" "$STEPS" \
  '{ print } /^          allowed-skips: >-$/ { print "            \044{{ !(true) && \047workflows,\047 || \047\047 }}" }'
refuses "trap form in allowed-skips" "$STEPS" \
  '/&& \047web,\047/ { print "            \044{{ needs.changes.outputs.web == \047true\047 && \047\047 || \047web,\047 }}"; next } { print }'
refuses "condition in allowed-skips differs from the job" "$STEPS" \
  '/&& \047worker,\047/ { sub(/outputs\.worker/, "outputs.proto") } { print }'
refuses "job behind a # in allowed-skips" "$STEPS" \
  '{ print } /&& \047commits,\047/ { print "            # trivy," }'
refuses "action pinned to a tag" "$STEPS" \
  '{ sub(/re-actors\/alls-green@[0-9a-f]+/, "re-actors/alls-green@v1.3.0"); print }'
refuses "literal PIN in place of a commit" "$STEPS" \
  '{ sub(/re-actors\/alls-green@.*/, "re-actors/alls-green@PIN"); print }'
refuses "action pinned to a shortened commit" "$STEPS" \
  '{ sub(/re-actors\/alls-green@[0-9a-f]+/, "re-actors/alls-green@b5b5b37"); print }'
refuses "action replaced by another" "$STEPS" \
  '{ sub(/re-actors\/alls-green@/, "other/alls-green@"); print }'
refuses "allowed-failures: trivy added" "$STEPS" \
  '{ print } /^          jobs: \$\{\{ toJSON\(needs\) \}\}$/ { print "          allowed-failures: trivy" }'
refuses "jobs: line removed" "$STEPS" \
  '!/^          jobs: /'
refuses "extra step before the action" "$STEPS" \
  '/^  status:$/ { in_status = 1 } in_status && /^    steps:$/ {
     print; print "      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1"; next } { print }'
refuses "extra step after a comment" "$STEPS" \
  '{ print } /&& \047release-e2e-map,\047/ { print "    # Another step"; print "      - run: exit 1" }'
refuses "unknown job in allowed-skips" "$STEPS" \
  '{ print } /^          allowed-skips: >-$/ { print "            \044{{ !(true) && \047stray,\047 || \047\047 }}" }'
refuses "duplicate job in allowed-skips" "$STEPS" \
  '/&& \047web,\047/ { print } { print }'
refuses "other text in allowed-skips" "$STEPS" \
  '{ print } /^          allowed-skips: >-$/ { print "            web," }'
refuses "allowed-skips not a folded block" "$STEPS" \
  '{ sub(/^          allowed-skips: >-$/, "          allowed-skips: |"); print }'
refuses "unexpected input passed to action" "$STEPS" \
  '{ print } /^          jobs: \$\{\{ toJSON\(needs\) \}\}$/ { print "          extra-input: x" }'

echo "status rule: $accepted accepted, $refused refused"
