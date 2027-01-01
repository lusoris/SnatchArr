#!/bin/sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Check the CI workflow, then plant changes to the status job and its dependencies.
#
#   tools/ci/status_test.sh
#
# Exit status: 0 every case behaved as recorded, 1 otherwise.
# Needs awk, cmp, cp, dirname, grep, mkdir, mktemp, rm, sh and the programs used by status.sh.
set -eu

HERE="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=tools/ci/test_lib.sh disable=SC1091
. "$HERE/test_lib.sh"
ROOT="$(cd "$HERE/../.." && pwd)"
WORKFLOW="$ROOT/.github/workflows/ci.yml"
STATUS_SH="${STATUS_SH:-$HERE/status.sh}"
# Some cases change the directory, so a relative override is made absolute here.
case "$STATUS_SH" in
  /*) ;;
  *) STATUS_SH="$PWD/$STATUS_SH" ;;
esac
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
  out="$(sh "$STATUS_SH" --root "$ROOT" "$WORK/ci.yml" 2>&1)" || got=$?
  check_case "$1" 1 "$got" "$2" "$out" "refused without"
  refused=$((refused + 1))
  echo "ok   $1"
}

clean_rc=0
clean_out="$(sh "$STATUS_SH" --root "$ROOT" "$WORKFLOW" 2>&1)" || clean_rc=$?
check_case "the CI workflow matches the rule table" 0 "$clean_rc" "matches the rule table" "$clean_out"
accepted=$((accepted + 1))
echo "ok   the CI workflow matches the rule table"

# Put status first, omit the pin comment and leave a blank line before the next job.
# shellcheck disable=SC2016 # $0 is the awk record.
awk '
  /^jobs:$/ { jobs = 1; print; next }
  /^  [A-Za-z0-9_-]+:$/ { status = /^  status:$/ }
  jobs && !status { other = other $0 "\n"; next }
  /re-actors\/alls-green@/ { sub(/ # .*/, "") }
  { print }
  END { print ""; print "  # Other jobs"; printf "%s", other }
' "$WORKFLOW" > "$WORK/ci.yml"
got=0
out="$(sh "$STATUS_SH" --root "$ROOT" "$WORK/ci.yml" 2>&1)" || got=$?
check_case "status before another job without a pin comment" 0 "$got" "matches the rule table" "$out"
accepted=$((accepted + 1))
echo "ok   status before another job without a pin comment"

awk '{ sub(/^  # Other jobs$/, "# Other jobs"); print }' "$WORK/ci.yml" > "$WORK/comment.yml"
if cmp -s "$WORK/ci.yml" "$WORK/comment.yml"; then
  echo "FAIL column 0 comment: the planted edit changed nothing" >&2
  exit 1
fi
got=0
out="$(sh "$STATUS_SH" --root "$ROOT" "$WORK/comment.yml" 2>&1)" || got=$?
check_case "column 0 comment between jobs" 0 "$got" "matches the rule table" "$out"
accepted=$((accepted + 1))
echo "ok   column 0 comment between jobs"

awk '/^    name: Trivy / { print "    name: Scan \044{{ matrix.x }}"; next } { print }' \
  "$WORKFLOW" > "$WORK/ci.yml"
if cmp -s "$WORKFLOW" "$WORK/ci.yml"; then
  echo "FAIL matrix after a distinct name: the planted edit changed nothing" >&2
  exit 1
fi
got=0
out="$(sh "$STATUS_SH" --root "$ROOT" "$WORK/ci.yml" 2>&1)" || got=$?
check_case "matrix after a distinct name" 0 "$got" "matches the rule table" "$out"
accepted=$((accepted + 1))
echo "ok   matrix after a distinct name"

ASCII="only plain ASCII text is read"
trivy_line="$(awk '/^    name: Trivy / { print NR; exit }' "$WORKFLOW")"
# Check the ASCII error and line number (case name, replacement line).
refuses_byte() {
  expected="line $trivy_line: $ASCII"
  TRIVY_TEXT="$2" refuses "$1" "$expected" \
    '/^    name: Trivy / { print ENVIRON["TRIVY_TEXT"]; next } { print }'
  if [ "$out" != "$expected" ]; then
    echo "FAIL $1: expected just the line number and the ASCII rule" >&2
    exit 1
  fi
}

refuses_byte "carriage return in name" "$(printf '    name: Trivy\015    continue-on-error: true')"
refuses_byte "carriage return in comment" "$(printf '    # x\015    continue-on-error: true')"
refuses_byte "U+0085 in name" "$(printf '    name: Trivy\302\205    continue-on-error: true')"
refuses_byte "U+2028 in comment" "$(printf '    # x\342\200\250    continue-on-error: true')"
refuses_byte "tab in name" "$(printf '    name: Trivy\011scan')"

workflow_lines="$(awk 'END { print NR }' "$WORKFLOW")"
# Check the jobs block error (case name, offset from the last line, awk edit).
refuses_block() {
  expected="line $((workflow_lines + $2)): jobs must be the last top-level key and no value may go on in column 0. Use exactly one jobs: line."
  refuses "$1" "$expected" "$3"
  if [ "$out" != "$expected" ]; then
    echo "FAIL $1: expected only the jobs rule and line number" >&2
    exit 1
  fi
}

# Move logos after status and put a job after the continued value.
# shellcheck disable=SC2016 # $0 is the awk record.
HIDDEN_JOB='
  /^  [A-Za-z0-9_-]+:$/ { logos = /^  logos:$/ }
  logos { saved = saved $0 "\n"; next }
  { print }
  END {
    printf "%s", saved
    print ENVIRON["ENV_LINES"]
    print "  hidden:"
    print "    runs-on: ubuntu-26.04"
    print "    steps:"
    print "      - run: echo hidden"
  }'
ENV_LINES='    env: {A: b,
}' refuses_block "job after a flow mapping" 2 "$HIDDEN_JOB"
ENV_LINES='    env:
      A: "b
c"' refuses_block "job after quoted text" 3 "$HIDDEN_JOB"
refuses_block "second jobs line" 1 '{ print } END { print "jobs:" }'
refuses_block "top-level key after jobs" 1 '{ print } END { print "run-name: CI" }'
refuses_block "document marker after jobs" 1 '{ print } END { print "---" }'
refuses_block "missing jobs line" 0 '!/^jobs:$/'

REPLACE_HEADER='
  /^jobs:$/ { print ENVIRON["HEADER"]; jobs = 1 }
  jobs { print }'
HEADER='# Triggers
name: CI # workflow name

on: # events
  push:
    branches:
      - main
      # Release branches
      - release/*
  pull_request:
    types: [opened, synchronize] # events' awk "$REPLACE_HEADER" "$WORKFLOW" > "$WORK/ci.yml"
got=0
out="$(sh "$STATUS_SH" --root "$ROOT" "$WORK/ci.yml" 2>&1)" || got=$?
check_case "header with comments and lists" 0 "$got" "matches the rule table" "$out"
accepted=$((accepted + 1))
echo "ok   header with comments and lists"

# Check the header error (case name, expected line number, replacement header).
refuses_header() {
  HEADER="$3" refuses "$1" "line $2: unreadable line before jobs:" "$REPLACE_HEADER"
}

# The quoted name consumes the jobs line. YAML sees only the first jobs mapping.
refuses "indented root with a different status job" "line 1: unreadable line before jobs:" '
  /^jobs:$/ {
    print "  jobs: {status: {name: CI success, runs-on: ubuntu-26.04, steps: [{run: exit 0}]}}"
    print "  name: \""
    print "jobs:"
    print "  # \""
    jobs = 1
    next
  }
  jobs { print }'
refuses_header "indented root after a comment" 2 '# Workflow
  name: CI'
refuses_header "unknown root key" 1 'other: CI'
refuses_header "quoted jobs key" 1 '"jobs":'
refuses_header "jobs key with a blank before the colon" 1 'jobs :'
refuses_header "jobs key with a value" 1 'jobs: {}'
refuses_header "document marker before jobs" 1 '---'
refuses_header "double quote before jobs" 2 'permissions:
  X: "start'
refuses_header "single quote before jobs" 1 "name: 'start"
refuses_header "open flow mapping before jobs" 1 'permissions: {A: b,'
refuses_header "open flow list before jobs" 2 'on:
  push: [a,'
refuses_header "quoted list entry before jobs" 2 'on:
  - "start'
refuses_header "quoted value in a list mapping" 3 'on:
  schedule:
    - cron: "start'
refuses_header "literal block before jobs" 2 'permissions:
  X: |'
refuses_header "folded block before jobs" 1 'name: >-'
refuses_header "anchor before jobs" 1 'name: &label CI'
refuses_header "alias before jobs" 1 'name: *label'
refuses_header "alias inside a flow list" 1 'on: [push, *label]'
refuses_header "tag before jobs" 1 'name: !!str CI'
refuses_header "plain value folded across a blank" 3 'name: CI

  - more'
refuses_header "folded plain list entry" 3 'on:
  - push
    - more'

# Check the env and defaults error (case name, header, its first line).
refuses_whole_workflow() {
  HEADER="$2" refuses "$1" \
    "line 1: set env and defaults in a job, not for the whole workflow: $3" "$REPLACE_HEADER"
}
refuses_whole_workflow "BASH_ENV for every job" 'env:
  BASH_ENV: tools/ci/x.sh' "env:"
refuses_whole_workflow "empty env for every job" 'env: {}' "env: {}"
refuses_whole_workflow "shell for every job" 'defaults:
  run:
    shell: bash' "defaults:"
refuses_header "quoted env key" 1 '"env":
  BASH_ENV: x'
refuses_header "env key with a blank before the colon" 1 'env : {}'

UNREADABLE="jobs: unreadable line:"
refuses "escaped continue-on-error" "$UNREADABLE     \"continue\\u002don-error\": true" \
  '{ print } /^  trivy:$/ { print "    \"continue\\u002don-error\": true" }'
refuses "explicit continue-on-error key" "$UNREADABLE     ? continue-on-error" \
  '{ print } /^  trivy:$/ { print "    ? continue-on-error"; print "    : true" }'
refuses "tagged continue-on-error" "$UNREADABLE     !!str continue-on-error: true" \
  '{ print } /^  trivy:$/ { print "    !!str continue-on-error: true" }'
refuses "anchored continue-on-error" "$UNREADABLE     &k continue-on-error: true" \
  '{ print } /^  trivy:$/ { print "    &k continue-on-error: true" }'
refuses "merged continue-on-error" "$UNREADABLE     <<: {continue-on-error: true}" \
  '{ print } /^  trivy:$/ { print "    <<: {continue-on-error: true}" }'
refuses "quoted merge key" "$UNREADABLE     \"<<\": {continue-on-error: true}" \
  '{ print } /^  trivy:$/ { print "    \"<<\": {continue-on-error: true}" }'
refuses "tab indent" "$ASCII" \
  '/^    name: Trivy / { print "\tname: Trivy"; next } { print }'
refuses "tab after five spaces" "$ASCII" \
  '{ print } /^    steps:$/ && !seen++ { print "     \t- run: true" }'
refuses "one space indent" "$UNREADABLE  env:" \
  '{ print } /^  trivy:$/ { print " env:" }'
refuses "three space indent" "$UNREADABLE    env:" \
  '{ print } /^  trivy:$/ { print "   env:" }'
refuses "missing space after colon" "$UNREADABLE     env:{}" \
  '{ print } /^  trivy:$/ { print "    env:{}" }'
refuses "key before the first job" "$UNREADABLE     env: {}" \
  '{ print } /^jobs:$/ { print "    env: {}" }'
refuses "job without keys" "$UNREADABLE   trivy:" \
  '{ print } /^  trivy:$/ { print "  trivy:" }'
refuses "six spaces before the first job key" "$UNREADABLE       name: Trivy" \
  '/^  trivy:$/ { trivy = 1 } /^  [^ ]/ && !/^  trivy:$/ { trivy = 0 }
   trivy && /^    / { printf "  " } { print }'
refuses "continued condition after a comment" "job api-lint: if must be one line" \
  '/^  api-lint:$/ { lint = 1 } { print }
   lint && /^    if: / { print "    # More"; print "      && false"; lint = 0 }'
refuses "empty condition" "job trivy: if must be one line" \
  '{ print } /^  trivy:$/ { print "    if: # empty" }'
refuses "empty block condition" "job trivy: if must be one line" \
  '{ print } /^  trivy:$/ { print "    if: >-" }'

ONE_LINE="job trivy: name must be one line"
RESERVED="job trivy: only the status job may be called CI success"
refuses "empty name" "$ONE_LINE" \
  '/^    name: Trivy / { print "    name:"; next } { print }'
refuses "continued name" "$ONE_LINE" \
  '/^    name: Trivy / { print "    name: CI"; print "      success"; next } { print }'
refuses "continued name after a blank" "$ONE_LINE" \
  '/^    name: Trivy / { print "    name: CI"; print ""; print "      success"; next } { print }'
refuses "escaped job name" "$UNREADABLE     name: \"CI \\x73uccess\"" \
  '/^    name: Trivy / { print "    name: \"CI \\x73uccess\""; next } { print }'
refuses "folded name across two lines" "$ONE_LINE" \
  '/^    name: Trivy / { print "    name: >-"; print "      CI"; print "      success"; next } { print }'
refuses "expression as job name" "$RESERVED" \
  '/^    name: Trivy / { print "    name: \044{{ format(\047CI {0}\047, \047success\047) }}"; next } { print }'
refuses "matrix after CI" "$RESERVED" \
  '/^    name: Trivy / { print "    name: CI \044{{ matrix.x }}"; next } { print }'

JOB="status: the job differs from the rule table"
refuses "continued status condition" "$JOB" \
  '{ print } /^    if: always\(\)$/ { print "      && false" }'
refuses "status container" "$JOB" \
  '{ print } /^  status:$/ { print "    container: ghcr.io/example/image:latest" }'
refuses "status on a self-hosted runner" "$JOB" \
  '/^  status:$/ { in_status = 1 }
   in_status && /^    runs-on: / { print "    runs-on: self-hosted"; next } { print }'
refuses "status environment" "$JOB" \
  '{ print } /^  status:$/ { print "    env:"; print "      BASH_ENV: x" }'
refuses "status renamed" "$JOB" \
  '{ sub(/^    name: CI success$/, "    name: Other"); print }'
refuses "status name moved to a needed job" \
  "job workflows: only the status job may be called CI success" \
  '/^    name: Workflows / { print "    name: CI success"; next }
   { sub(/^    name: CI success$/, "    name: Other"); print }'
refuses "quoted CI success in another job name" \
  "job workflows: only the status job may be called CI success" \
  '/^    name: Workflows / { print "    name: \"Other CI success check\""; next } { print }'
refuses "CI success in a folded job name" \
  "job workflows: name must be one line" \
  '/^    name: Workflows / { print "    name: >-"; print "      CI success"; next } { print }'
refuses "comment inside status" "$JOB" \
  '{ print } /^    name: CI success$/ { print "    # A comment" }'
refuses "blank line inside status needs" "$JOB" \
  '{ print } /^      - commits$/ { print "" }'
refuses "quoted job key" 'jobs: unreadable line:   "stray":' \
  '{ print } /^jobs:$/ { print "  \"stray\":" }'
refuses "job key with a trailing comment" "jobs: unreadable line:   stray: # note" \
  '{ print } /^jobs:$/ { print "  stray: # note" }'
refuses "quoted job-level if" "jobs: unreadable line:     'if': false" \
  '{ print } /^  workflows:$/ { print "    \047if\047: false" }'
refuses "quoted job-level name" 'jobs: unreadable line:     "name": Workflows' \
  '/^    name: Workflows / { sub(/name:/, "\"name\":") } { print }'

refuses "continue-on-error on governance" \
  "job governance: continue-on-error hides its failure from the status job" \
  '{ print } /^  governance:$/ { print "    continue-on-error: true" }'
refuses "quoted continue-on-error on status" "$JOB" \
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
refuses "status no longer runs always" "$JOB" \
  '{ sub(/^    if: always\(\)$/, "    if: success()"); print }'
refuses "commits condition differs from allowed-skips" \
  "$JOB" \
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
refuses "commits missing in allowed-skips" "$JOB" \
  '!/&& \047commits,\047 \|\| \047\047 \}\}$/'
refuses "web missing in allowed-skips" "$JOB" \
  '!/&& \047web,\047 \|\| \047\047 \}\}$/'
refuses "one output dropped from the e2e entry only" "$JOB" \
  '/&& \047e2e,\047/ { sub(/ \|\| needs\.changes\.outputs\.proto == \047true\047/, "") } { print }'
refuses "workflows added to allowed-skips" "$JOB" \
  '{ print } /^          allowed-skips: >-$/ { print "            \044{{ !(true) && \047workflows,\047 || \047\047 }}" }'
refuses "trap form in allowed-skips" "$JOB" \
  '/&& \047web,\047/ { print "            \044{{ needs.changes.outputs.web == \047true\047 && \047\047 || \047web,\047 }}"; next } { print }'
refuses "condition in allowed-skips differs from the job" "$JOB" \
  '/&& \047worker,\047/ { sub(/outputs\.worker/, "outputs.proto") } { print }'
refuses "job behind a # in allowed-skips" "$JOB" \
  '{ print } /&& \047commits,\047/ { print "            # trivy," }'
refuses "action pinned to a tag" "$JOB" \
  '{ sub(/re-actors\/alls-green@[0-9a-f]+/, "re-actors/alls-green@v1.3.0"); print }'
refuses "literal PIN in place of a commit" "$JOB" \
  '{ sub(/re-actors\/alls-green@.*/, "re-actors/alls-green@PIN"); print }'
refuses "action pinned to a shortened commit" "$JOB" \
  '{ sub(/re-actors\/alls-green@[0-9a-f]+/, "re-actors/alls-green@b5b5b37"); print }'
refuses "action replaced by another" "$JOB" \
  '{ sub(/re-actors\/alls-green@/, "other/alls-green@"); print }'
refuses "allowed-failures: trivy added" "$JOB" \
  '{ print } /^          jobs: \$\{\{ toJSON\(needs\) \}\}$/ { print "          allowed-failures: trivy" }'
refuses "jobs: line removed" "$JOB" \
  '!/^          jobs: /'
refuses "extra step before the action" "$JOB" \
  '/^  status:$/ { in_status = 1 } in_status && /^    steps:$/ {
     print; print "      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1"; next } { print }'
refuses "extra step after a comment" "$JOB" \
  '{ print } /&& \047release-e2e-map,\047/ { print "    # Another step"; print "      - run: exit 1" }'
refuses "unknown job in allowed-skips" "$JOB" \
  '{ print } /^          allowed-skips: >-$/ { print "            \044{{ !(true) && \047stray,\047 || \047\047 }}" }'
refuses "duplicate job in allowed-skips" "$JOB" \
  '/&& \047web,\047/ { print } { print }'
refuses "other text in allowed-skips" "$JOB" \
  '{ print } /^          allowed-skips: >-$/ { print "            web," }'
refuses "allowed-skips not a folded block" "$JOB" \
  '{ sub(/^          allowed-skips: >-$/, "          allowed-skips: |"); print }'
refuses "unexpected input passed to action" "$JOB" \
  '{ print } /^          jobs: \$\{\{ toJSON\(needs\) \}\}$/ { print "          extra-input: x" }'

STEP="job trivy: continue-on-error hides a failed step from the job"
STEP_LINE="job trivy: unreadable step line:"
export PLANT
# Put PLANT behind the first step of the trivy job, or behind the last one.
# shellcheck disable=SC2016 # an awk program: $0 is the awk record.
FIRST_STEP='{ print } /^  trivy:$/ { trivy = 1 }
  trivy && /^      - \*stop-draft$/ { print ENVIRON["PLANT"]; trivy = 0 }'
# shellcheck disable=SC2016 # an awk program: $0 is the awk record.
LAST_STEP='/^  trivy:$/ { trivy = 1; print; next }
  trivy && /^(  [A-Za-z0-9_-]+:|  #.*)$/ { print ENVIRON["PLANT"]; trivy = 0 }
  { print }'

PLANT='      - run: exit 1
        continue-on-error: true' refuses "step with continue-on-error" "$STEP" "$FIRST_STEP"
PLANT='      - continue-on-error: true
        run: exit 1' refuses "continue-on-error as the first step key" "$STEP" "$FIRST_STEP"
PLANT='      - run: exit 1
        continue-on-error: true' refuses "last step with continue-on-error" "$STEP" "$LAST_STEP"
# shellcheck disable=SC2016 # a workflow expression
PLANT='      - run: exit 1
        continue-on-error: ${{ always() }}' refuses "continue-on-error from an expression" "$STEP" "$FIRST_STEP"
PLANT='      - run: exit 1
        continue-on-error:
          true' refuses "continue-on-error with its value on the next line" "$STEP" "$FIRST_STEP"
PLANT='      - run: |
          echo text
        continue-on-error: true' refuses "continue-on-error behind a run block" "$STEP" "$FIRST_STEP"
PLANT='      - &hidden
        run: exit 1
        continue-on-error: true' refuses "anchored step with continue-on-error" "$STEP" "$FIRST_STEP"
PLANT='      - run: exit 1
        "continue-on-error": true' refuses "quoted step key" "$STEP_LINE" "$FIRST_STEP"
PLANT='      - "continue-on-error": true
        run: exit 1' refuses "quoted first step key" "$STEP_LINE" "$FIRST_STEP"
PLANT='      - run: exit 1
        "continue\u002don-error": true' refuses "escaped step key" "$STEP_LINE" "$FIRST_STEP"
PLANT='      - run: exit 1
        ? continue-on-error
        : true' refuses "explicit step key" "$STEP_LINE" "$FIRST_STEP"
PLANT='      - run: exit 1
        !!str continue-on-error: true' refuses "tagged step key" "$STEP_LINE" "$FIRST_STEP"
PLANT='      - run: exit 1
        &k continue-on-error: true' refuses "anchored step key" "$STEP_LINE" "$FIRST_STEP"
PLANT='      - run: exit 1
        continue-on-error : true' refuses "step key with a blank before the colon" "$STEP_LINE" "$FIRST_STEP"
PLANT='      - run: exit 1
        <<: {continue-on-error: true}' refuses "merged step key" "$STEP_LINE" "$FIRST_STEP"
PLANT='      - {run: exit 1, continue-on-error: true}' \
  refuses "step as a flow mapping" "$STEP_LINE" "$FIRST_STEP"
PLANT='      -   run: exit 1
          continue-on-error: true' refuses "step keys at column 10" "$STEP_LINE" "$FIRST_STEP"
PLANT='      - &hidden
          run: exit 1
          continue-on-error: true' refuses "keys at column 10 behind an anchor" "$STEP_LINE" "$FIRST_STEP"
PLANT='      -
        run: exit 1
        continue-on-error: true' refuses "dash alone on its line" "$STEP_LINE" "$FIRST_STEP"
PLANT='        - run: exit 1
          continue-on-error: true' refuses "step list at column 8" "$STEP_LINE" "$FIRST_STEP"
PLANT='      - run: exit 0
        run: exit 1' refuses "step key twice" "$STEP_LINE" "$FIRST_STEP"
PLANT='      - run: exit 1
        env: &hidden {run: exit 1, continue-on-error: true}
      - *hidden' refuses "alias of a mapping that is no step" "$STEP_LINE" "$FIRST_STEP"
ANCHOR_LINE="job trivy: the name of a step anchor may not stand again:"
PLANT='      - &hidden
        run: exit 0
      - run: exit 0
        env: &hidden {run: exit 1, continue-on-error: true}
      - *hidden' refuses "step anchor given to a mapping" "$ANCHOR_LINE         env: &hidden {run" "$FIRST_STEP"
refuses "step anchor given to the env of a job" "$ANCHOR_LINE     env: &stop-draft" \
  '{ print } /^  trivy:$/ { print "    env: &stop-draft"; print "      A: b" }'
refuses "step anchor given to an entry of runs-on" "$ANCHOR_LINE       - &stop-draft" \
  '{ print } /^  trivy:$/ { print "    runs-on:"; print "      - &stop-draft"; print "        ubuntu-26.04" }'
refuses "steps as a flow list" "$STEP_LINE     steps: [{run: exit 1, continue-on-error: true}]" \
  '/^  trivy:$/ { trivy = 1 } /^  [^ ]/ && !/^  trivy:$/ { trivy = 0 }
   trivy && /^    steps:$/ { print "    steps: [{run: exit 1, continue-on-error: true}]"; next }
   trivy && /^      / { next } { print }'

# Some parsers let a quoted or bracketed value go on in any column. Its next line then passes
# for a job or a job key, and the step key after it for text outside the steps.
VALUE_LINE="jobs: quoted or bracketed value not read to its end:"
PLANT='      - run: exit 1
        name: "a
    env: b"
        continue-on-error: true' refuses "open double quote in a step" "$VALUE_LINE         name: \"a" "$FIRST_STEP"
PLANT="      - run: exit 1
        name: 'it''s a
    env: b'
        continue-on-error: true" refuses "open single quote in a step" "$VALUE_LINE         name: 'it''s a" "$FIRST_STEP"
PLANT='      - run: exit 1
        env: {A: b,
    env: c}
        continue-on-error: true' refuses "open bracket in a step" "$VALUE_LINE         env: {A: b," "$FIRST_STEP"
PLANT='      - run: exit 1
        env: {A: "}", B: [c],
    env: d}
        continue-on-error: true' refuses "open bracket behind closed values" "$VALUE_LINE         env: {A: \"}\"" "$FIRST_STEP"
PLANT='      - run: exit 1
        env: {A: [b]
    env: c}
        continue-on-error: true' refuses "open bracket behind an inner one" "$VALUE_LINE         env: {A: [b]" "$FIRST_STEP"
PLANT='      - run: exit 1
        env: {A: b #}
    env: c}
        continue-on-error: true' refuses "bracket closed only in a comment" "$VALUE_LINE         env: {A: b #}" "$FIRST_STEP"
PLANT='      - run: exit 1
        env: {A: b,#}
    env: c}
        continue-on-error: true' refuses "bracket closed only in a comment behind a comma" "$VALUE_LINE         env: {A: b,#}" "$FIRST_STEP"
PLANT='      - run: exit 1
        env: [#]
    env: c}
        continue-on-error: true' refuses "bracket closed only in a comment behind the opening bracket" "$VALUE_LINE         env: [#]" "$FIRST_STEP"
PLANT='      - run: exit 1
        env: {A: "x",#}
    env: c}
        continue-on-error: true' refuses "bracket closed only in a comment behind a quoted text" "$VALUE_LINE         env: {A: \"x\",#}" "$FIRST_STEP"
PLANT='      - run: exit 1
        env: {A: [!<]> b}
    env: c}
        continue-on-error: true' refuses "bracket closed only in a tag" "$VALUE_LINE         env: {A: [!<]> b}" "$FIRST_STEP"
PLANT='      - run: exit 1
        env: [a"[", b]
    env: c]
        continue-on-error: true' refuses "bracket opened inside a plain text with quotes" "$VALUE_LINE         env: [a\"[\", b]" "$FIRST_STEP"
PLANT='      - run: exit 1
        env: {A: "} #"
    env: c}
        continue-on-error: true' refuses "bracket closed only in a quoted text" "$VALUE_LINE         env: {A: \"} #\"" "$FIRST_STEP"
PLANT='      - run: exit 1
        with:
          - !!str "a
    env: b"
        continue-on-error: true' refuses "open quote behind dash and tag" "$VALUE_LINE           - !!str \"a" "$FIRST_STEP"
PLANT='      - run: exit 1
        with:
          "k": &x "a
    env: b"
        continue-on-error: true' refuses "open quote behind a quoted key and an anchor" "$VALUE_LINE           \"k\": &x \"a" "$FIRST_STEP"
PLANT='      - name: |
          text
        env: "a
    env: b"
        continue-on-error: true' refuses "open quote behind a text block" "$VALUE_LINE         env: \"a" "$FIRST_STEP"
PLANT='      - run: exit 1
        with:
          - |
            text
          - "a
    env: b"
        continue-on-error: true' refuses "open quote behind a text block in a list" "$VALUE_LINE           - \"a" "$FIRST_STEP"

# The column of a "?", a ":" or a "|" on its own does not tell how far its block reaches.
UNREAD_LINE="jobs: unreadable value line:"
PLANT='      - run: exit 1
        env:
          ?
            |-
              A
          : "open
    env: b"
        continue-on-error: true' refuses "question mark on its own line" "$UNREAD_LINE           ?" "$FIRST_STEP"
PLANT='      - run: exit 1
        env:
          ? A
          : B: "open
    env: b"
        continue-on-error: true' refuses "key behind a question mark" "$UNREAD_LINE           ? A" "$FIRST_STEP"
PLANT='      - run: exit 1
        env:
          : B: "open
    env: b"
        continue-on-error: true' refuses "mapping behind a colon" "$UNREAD_LINE           : B: \"open" "$FIRST_STEP"
PLANT='      - run: exit 1
        with:
          -
            |-
              A
          - "open
    env: b"
        continue-on-error: true' refuses "text block below a bare dash" "$UNREAD_LINE             |-" "$FIRST_STEP"
PLANT='      - run: exit 1
        with:
          -
            &x >-
              A
          - "open
    env: b"
        continue-on-error: true' refuses "text block with an anchor below a bare dash" "$UNREAD_LINE             &x >-" "$FIRST_STEP"
PLANT='      - run: exit 1
        with:
          - ? A
          - "open
    env: b"
        continue-on-error: true' refuses "question mark behind a dash" "$UNREAD_LINE           - ? A" "$FIRST_STEP"

# A comment behind an anchor, a tag or a plain value opens no block, so the quote below it counts.
PLANT='      - run: exit 1
        env:
          !!str # y: |
                    "open
    env: b"
        continue-on-error: true' refuses "open quote behind a tag and a comment" "$VALUE_LINE                     \"open" "$FIRST_STEP"
PLANT='      - run: exit 1
        env:
          &x # y: |
                    "open
    env: b"
        continue-on-error: true' refuses "open quote behind an anchor and a comment" "$VALUE_LINE                     \"open" "$FIRST_STEP"
PLANT="      - run: exit 1
        env:
          !!str # y: |
                    'open
    env: b'
        continue-on-error: true" refuses "open single quote behind a tag and a comment" "$VALUE_LINE                     'open" "$FIRST_STEP"
PLANT='      - run: exit 1
        with:
          - a # y: |' refuses "text block in the comment of a plain value" "$UNREAD_LINE           - a # y: |" "$FIRST_STEP"
PLANT='      - run: exit 1
        with:
          k: |x' refuses "text block with unknown marks" "$UNREAD_LINE           k: |x" "$FIRST_STEP"
PLANT='      - run: exit 1
        with:
          k: !<a> |' refuses "text block behind an unknown tag" "$UNREAD_LINE           k: !<a> |" "$FIRST_STEP"
PLANT='      - run: exit 1
        with:
          [a]: |' refuses "text block behind a bracketed key" "$UNREAD_LINE           [a]: |" "$FIRST_STEP"
PLANT='      - run: exit 1
        env: {A: g++}' refuses "sign outside the plain characters" "$VALUE_LINE         env: {A: g++}" "$FIRST_STEP"

# From "jobs:" on, the name of the key is refused in each line but a comment and the excepted step.
WORD_LINE="jobs: continue-on-error may stand only on a comment line:"
PLANT='      - uses: docker://alpine
        with:
          continue-on-error: true' refuses "continue-on-error as an input" "$WORD_LINE           continue-on-error: true" "$FIRST_STEP"
PLANT='      - run: |
          continue-on-error: true' refuses "continue-on-error in a script" "$WORD_LINE           continue-on-error: true" "$FIRST_STEP"
PLANT='      - run: |
          "continue\x2don-error": true' refuses "escape code in a script" \
  "jobs: an escape code can spell a key:           \"continue\\x2don-error\": true" "$FIRST_STEP"
PLANT='      - run: exit 0 # continue-on-error' refuses "continue-on-error behind a command" \
  "$WORD_LINE       - run: exit 0 # continue-on-error" "$FIRST_STEP"

EXCEPTION="the excepted step and its next step must stand once, word for word as in tools/ci/status.sh"
HIDES="job release-e2e-map: continue-on-error hides a failed step from the job"
refuses "exception without the key" "$EXCEPTION" '!/^        continue-on-error: true$/'
refuses "exception without its step" "$EXCEPTION" \
  '{ sub(/^      - name: Download the e2e suite report$/, "      - name: Other"); print }'
refuses "another step takes the key of the exception" "$HIDES" \
  '/^        continue-on-error: true$/ { next } { print }
   /^      - name: Check that every release feat\/fix maps/ { print "        continue-on-error: true" }'
refuses "another step takes the name of the exception" "$HIDES" \
  '/^      - name: Download the e2e suite report$/ {
     print; print "        continue-on-error: true"; print "        run: exit 1"
     print "      - name: Get the e2e suite report"; next }
   /^        continue-on-error: true$/ { next } { print }'
refuses "excepted step with another action" "$HIDES" \
  '{ sub(/uses: actions\/download-artifact@/, "uses: actions/upload-artifact@"); print }'
refuses "excepted step with a short pin" "$HIDES" \
  '{ sub(/uses: actions\/download-artifact@.*/, "uses: actions/download-artifact@v8"); print }'
refuses "excepted step with another input" "$HIDES" \
  '{ sub(/^          path: .*\/suite$/, "          path: other"); print }'
refuses "name of the exception that goes on" "$HIDES" \
  '{ print } /^      - name: Download the e2e suite report$/ { print "          and more" }'
refuses "step behind the exception switched off" "$HIDES" \
  '{ print } /^      - name: Check that every release feat\/fix maps/ { print "        if: false" }'
refuses "step behind the exception with another command" "$HIDES" \
  '{ sub(/^          make release-e2e-check$/, "          make release-e2e-check || true"); print }'
refuses "step between the exception and its check" "$HIDES" \
  '/^      - name: Check that every release feat\/fix maps/ { print "      - run: exit 0" } { print }'
# shellcheck disable=SC2016 # $0 is the awk record.
refuses "excepted steps that stand twice" "$EXCEPTION" \
  '/^      - name: Download the e2e suite report$/ { copy = 1 }
   /^      # A fork head runs its own code here/ { printf "%s", saved; copy = 0 }
   copy { saved = saved $0 "\n" } { print }'
refuses "exception with an anchor" "$EXCEPTION" \
  '/^      - name: Download the e2e suite report$/ {
     print "      - &report"; print "        name: Download the e2e suite report"; next } { print }'
PLANT='      - name: Download the e2e suite report
        run: exit 1
        continue-on-error: true' refuses "step of the exception in another job" "$STEP" "$FIRST_STEP"

# The path of a local action must be read to its end, or its file goes unread.
PLANT='      - uses: "./.github/actions/setup-go"' refuses "quoted local action" \
  "unreadable step line:       - uses: \"./.github/actions/setup-go\"" "$FIRST_STEP"
PLANT='      - uses: ./.github/actions/../setup-go' refuses "local action outside its directory" \
  "unreadable step line:       - uses: ./.github/actions/../setup-go" "$FIRST_STEP"
PLANT='      - uses:
          ./.github/actions/setup-go' refuses "local action below its key" \
  "unreadable step line:       - uses:" "$FIRST_STEP"
PLANT='      - uses: ./.github/actions/setup
          go' refuses "local action that goes on" "unreadable step line:           go" "$FIRST_STEP"
PLANT='      - uses: ./.github/actions/nonexistent' refuses "local action that is missing" \
  ".github/actions/nonexistent/action.yml: cannot read the local action" "$FIRST_STEP"

# The name in a comment, and text that looks like a value in a script, are no step key.
PLANT='      - name: Words only
        # continue-on-error: true
        uses: docker://alpine
        with:
          list:
            - |
              text: "open
            - # text: |
              plain
          more: >- # text
            ? {open
      - run: |
          echo "a

          b: [
          last"
      - &build
        name: Named step
        run: make first &&build
        env: &build-env {A: b}
      - *stop-draft' awk "$FIRST_STEP" "$WORKFLOW" > "$WORK/ci.yml"
if cmp -s "$WORKFLOW" "$WORK/ci.yml"; then
  echo "FAIL continue-on-error as text: the planted edit changed nothing" >&2
  exit 1
fi
got=0
out="$(sh "$STATUS_SH" --root "$ROOT" "$WORK/ci.yml" 2>&1)" || got=$?
check_case "continue-on-error as text" 0 "$got" "matches the rule table" "$out"
accepted=$((accepted + 1))
echo "ok   continue-on-error as text"

CALLED=.github/workflows/commit-policy.yml
mkdir -p "$WORK/tree/.github/workflows" "$WORK/tree/tools/ci"
cp "$WORKFLOW" "$ROOT/$CALLED" "$WORK/tree/.github/workflows/"
cp -R "$ROOT/.github/actions" "$WORK/tree/.github/actions"
cp "$STATUS_SH" "$WORK/tree/tools/ci/status.sh"

# Without --root the called files are those beside the script, whatever the current directory is.
got=0
out="$(cd / && sh "$WORK/tree/tools/ci/status.sh" "$WORK/tree/.github/workflows/ci.yml" 2>&1)" || got=$?
check_case "run from another directory" 0 "$got" "matches the rule table" "$out"
accepted=$((accepted + 1))
echo "ok   run from another directory"

# refuses_file FILE NAME NEEDLE AWK_PROGRAM: ci.yml is unchanged, FILE of the tree is edited.
refuses_file() {
  awk "$4" "$ROOT/$1" > "$WORK/tree/$1"
  if cmp -s "$ROOT/$1" "$WORK/tree/$1"; then
    echo "FAIL $2: the planted edit changed nothing" >&2
    exit 1
  fi
  got=0
  out="$(sh "$STATUS_SH" --root "$WORK/tree" "$WORKFLOW" 2>&1)" || got=$?
  cp "$ROOT/$1" "$WORK/tree/$1"
  check_case "$2" 1 "$got" "$1: $3" "$out" "refused without"
  refused=$((refused + 1))
  echo "ok   $2"
}
# refuses_called NAME NEEDLE AWK_PROGRAM: the workflow that ci.yml calls is edited.
refuses_called() { refuses_file "$CALLED" "$@"; }
refuses_called "called workflow: step with continue-on-error" \
  "job commits: continue-on-error hides a failed step from the job" \
  '{ print } /^      - name: Check the policy against its cases$/ { print "        continue-on-error: true" }'
# The rule table does not list the jobs of a called workflow, so only the value rule stops this.
refuses_called "called workflow: open quote that hides a job line" \
  "jobs: quoted or bracketed value not read to its end:         shell: \"a" \
  '{ print } /^      - name: Check the policy against its cases$/ {
     print "        shell: \"a"; print "  more:"; print "    env: b\""; print "        continue-on-error: true" }'
refuses_called "called workflow: job with continue-on-error" \
  "job commits: continue-on-error hides its failure from the status job" \
  '{ print } /^  commits:$/ { print "    continue-on-error: true" }'
refuses_called "called workflow: BASH_ENV for every job" \
  "line 1: set env and defaults in a job, not for the whole workflow: env:" \
  'NR == 1 { print "env:"; print "  BASH_ENV: x" } { print }'
refuses_called "called workflow: another local call" \
  "a called workflow must not call another local workflow: .github/workflows/other.yml" \
  '{ print } END { print "  other:"; print "    uses: ./.github/workflows/other.yml" }'
refuses_called "called workflow: second jobs line" "line " '{ print } END { print "jobs:" }'
# Each line of a message names its file, here the last one.
refuses_called "called workflow: two errors" \
  "jobs: continue-on-error may stand only on a comment line:       - run: exit 0 # continue-on-error" \
  '{ print } END { print "        continue-on-error: true"; print "      - run: exit 0 # continue-on-error" }'
if printf '%s\n' "$out" | grep -qv "^$CALLED: "; then
  printf 'FAIL called workflow: two errors: a line does not name its file\n%s\n' "$out" >&2
  exit 1
fi

# setup-go is used by ci.yml and by setup-licences, build-e2e-images by ci.yml alone.
ACTION=.github/actions/setup-go/action.yml
ACTION_WORD="continue-on-error may stand only on a comment line: "
SPELLED="a key may be spelled here: "
USES_LINE="unreadable uses line: "
refuses_file "$ACTION" "local action: step with continue-on-error" \
  "$ACTION_WORD      continue-on-error: true" '{ print } END { print "      continue-on-error: true" }'
refuses_file "$ACTION" "local action: escaped key" "$SPELLED      \"continue\\x2don-error\": true" \
  '{ print } END { print "      \"continue\\x2don-error\": true" }'
refuses_file "$ACTION" "local action: key behind a question mark" "$SPELLED      ? \"continue-on" \
  '{ print } END { print "      ? \"continue-on"; print "        -error\""; print "      : true" }'
refuses_file "$ACTION" "local action: key across two lines" "$SPELLED    - {\"continue-on-\\" \
  '{ print } END { print "    - {\"continue-on-\\"; print "      error\": true}" }'
refuses_file "$ACTION" "local action: carriage return" "line 1: $ASCII" 'NR == 1 { printf "# x\r" } { print }'
refuses_file "$ACTION" "local action: quoted action" "$USES_LINE    - uses: \"./.github/actions/x\"" \
  '{ print } END { print "    - uses: \"./.github/actions/x\"" }'
refuses_file "$ACTION" "local action: quoted uses key" "$USES_LINE    - \"uses\": ./x" \
  '{ print } END { print "    - \"uses\": ./x" }'
refuses_file "$ACTION" "local action: bracketed step" "$USES_LINE    - {uses: ./x}" \
  '{ print } END { print "    - {uses: ./x}" }'
refuses_file "$ACTION" "local action: action that goes on" "the value of uses goes on:         more" \
  '{ print } END { print "    - uses: ./x"; print "        more" }'

# An action that only another local action uses is read too.
cp "$WORK/tree/$ACTION" "$WORK/setup-go.yml"
printf '    - uses: ./planted/1 # nested\n' >> "$WORK/tree/$ACTION"
# planted_rc NAME WANT_RC NEEDLE: check ci.yml against the tree with the planted actions.
planted_rc() {
  got=0
  out="$(sh "$STATUS_SH" --root "$WORK/tree" "$WORKFLOW" 2>&1)" || got=$?
  check_case "$1" "$2" "$got" "$3" "$out"
  if [ "$2" -eq 0 ]; then accepted=$((accepted + 1)); else refused=$((refused + 1)); fi
  echo "ok   $1"
}
# plant_chain LAST END: planted/1 uses planted/2 and so on up to LAST, whose step is END.
plant_chain() {
  link=1
  while [ "$link" -le "$1" ]; do
    mkdir -p "$WORK/tree/planted/$link"
    step="uses: ./planted/$((link + 1))"
    [ "$link" -lt "$1" ] || step="$2"
    printf 'runs:\n  using: composite\n  steps:\n    - %s\n' "$step" > "$WORK/tree/planted/$link/action.yml"
    link=$((link + 1))
  done
}
plant_chain 2 'continue-on-error: true'
planted_rc "local action: nested step with continue-on-error" 1 "planted/2/action.yml: $ACTION_WORD"
plant_chain 2 'uses: ./planted/1'
planted_rc "local action: two that use each other" 0 "matches the rule table"
plant_chain 9 'run: exit 0'
planted_rc "local action: ten levels" 0 "matches the rule table"
plant_chain 10 'run: exit 0'
planted_rc "local action: eleven levels" 1 "local actions call each other more than 10 levels deep"
cp "$WORK/setup-go.yml" "$WORK/tree/$ACTION"
refuses "called workflow that is missing" \
  ".github/workflows/nonexistent.yml: cannot read the called workflow" \
  '{ sub(/commit-policy\.yml$/, "nonexistent.yml"); print }'
refuses "quoted called workflow" "jobs: unreadable called workflow:" \
  '{ sub(/uses: \.\/\.github\/workflows\/commit-policy\.yml$/, "uses: \"./.github/workflows/commit-policy.yml\""); print }'

echo "status rule: $accepted accepted, $refused refused"
