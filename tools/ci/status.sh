#!/bin/sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Check the complete "CI success" job against the rule table below.
# Check its dependencies, their conditions and their first steps separately.
#
#   tools/ci/status.sh WORKFLOW
#
# Exit status: 0 passed, 1 refused, 2 usage. Needs awk, cat, cut, grep and sort.
set -eu

# One job per line with what selects it: "always", "commits" (the condition of job commits),
# "release" (the condition of job release-e2e-map), or the outputs of the changes job, any of
# which selects the job.
RULES='workflows always
secret-scan always
semgrep always
trivy always
changes always
commits commits
api-lint api
api-test api
api-security api
api-openapi api
metadata-proxy metadata_proxy
worker worker
e2e api,worker,proto
image-smoke api,worker,proto,web,deploy
dev-compose deploy
dlclients-live api
arr-forceimport-live api
arr-pushtitle-live api
integrations-live api,web
web web
web-e2e-api api,web,release
web-visual web
proto proto
deploy deploy
contracts contracts
governance governance
docs docs
licences licences
logos logos
release-e2e-map release'

DRAFT_STEP='Stop on a draft pull request'

# Keep only the first line number. Only grep exit 1 means no match.
check_ascii() {
  bad_line="$({
    LC_ALL=C grep -an -m 1 '[^ -~]' "$1" || [ "$?" -eq 1 ] || echo error
  } | LC_ALL=C cut -d: -f1)" || return 1
  case "$bad_line" in
    '') return 0 ;;
    error) return 1 ;;
    *) echo "line $bad_line: only plain ASCII text is read" >&2; return 1 ;;
  esac
}

# Keep jobs at the root and outside any header value.
check_header() {
  LC_ALL=C awk '
    function flow_list(value,    items, count, i) {
      if (!sub(/^ +\[ */, "", value) || !sub(/ *\]$/, "", value)) return 0
      count = split(value, items, ",")
      for (i = 1; i <= count; i++)
        if (items[i] !~ /^ *[A-Za-z0-9_.][A-Za-z0-9_.\/*-]* *$/) return 0
      return 1
    }
    function readable(line,    indent) {
      sub(/ +#.*/, "", line)
      sub(/ +$/, "", line)
      match(line, /^ */)
      indent = RLENGTH
      # A deeper line can fold into the previous value.
      if (indent > previous && !can_indent) return 0
      previous = indent
      if (indent == 0) {
        if (!sub(/^(name|run-name|on|permissions|concurrency|env|defaults):/, "", line)) return 0
      } else if (!sub(/^ +[A-Za-z_][A-Za-z0-9_-]*:/, "", line) &&
                 !sub(/^ +- /, " ", line)) return 0
      can_indent = (line == "")
      return can_indent || flow_list(line) ||
             line ~ /^ +[A-Za-z0-9$][A-Za-z0-9_.$\/{}()&|=!\047 *-]*$/
    }
    /^jobs:$/ { exit }
    /^ *(#|$)/ { next }
    !readable($0) {
      print "line " NR ": unreadable line before jobs: " $0
      exit 1
    }
  ' "$1" >&2
}

# Keep every job in view through the end of the file.
check_jobs_block() {
  awk '
    function refuse(line) {
      print "line " line ": jobs must be the last top-level key and no value may go on in column 0. Use exactly one jobs: line."
      exit 1
    }
    !in_jobs { in_jobs = ($0 == "jobs:"); next }
    /^($|[ #])/ { next }
    { refuse(NR) }
    END { if (!in_jobs) refuse(NR + 1) }
  ' "$1" >&2
}

# workflow_jobs FILE: "<job>|<job-level if expression>" per job of the workflow.
workflow_jobs() {
  awk '
    /^jobs:$/ { in_jobs = 1; next }
    in_jobs && /^  [A-Za-z0-9_-]+:$/ {
      if (job != "") print job "|" cond
      job = substr($0, 3, length($0) - 3); cond = ""
      next
    }
    in_jobs && job != "" && /^    if: / { cond = substr($0, 9) }
    END { if (job != "") print job "|" cond }
  ' "$1"
}

# Read only known job keys. Reserve CI success for status.
check_job_keys() {
  awk '
    function refuse(message) { print message; refused = 1 }
    function unreadable(line) { refuse("jobs: unreadable line: " line) }
    # Report when "name" or "if" lacks a single-line value.
    function one_line() { refuse("job " job ": " key " must be one line") }
    # Reject jobs with no keys, then clear the job and key.
    function end_job() {
      if (job != "" && key == "") unreadable("  " job ":")
      job = key = ""
    }
    function reserved(value,    expr) {
      if (index(value, "CI success")) return 1
      # An expression can supply the rest of the reserved name.
      expr = index(value, "\044{{")
      return expr && substr(value, 1, expr - 1) == substr("CI success", 1, expr - 1)
    }
    /^jobs:$/ { in_jobs = 1; next }
    !in_jobs || /^ *(#|$)/ { next }
    /^  [A-Za-z0-9_-]+:$/ {
      end_job(); job = substr($0, 3, length($0) - 3)
      next
    }
    /^     / {
      if (key == "") unreadable($0)
      else if (key == "name" || key == "if") one_line()
      next
    }
    /^    continue-on-error *:/ {
      refuse("job " job ": continue-on-error hides its failure from the status job")
      next
    }
    job == "" || !/^    (name|if|needs|uses|with|secrets|permissions|outputs|env|defaults|strategy|runs-on|environment|concurrency|container|services|snapshot|timeout-minutes|steps):( |$)/ {
      unreadable($0)
      next
    }
    {
      key = substr($1, 1, length($1) - 1)
      if (key != "name" && key != "if") next
      value = $0
      sub(/^    (name|if): */, "", value)
      if (value ~ /^($|#|[>|])/) one_line()
      else if (key == "name" && job != "status" && reserved(value))
        refuse("job " job ": only the status job may be called CI success")
      else if (key == "name" && value !~ /^[A-Za-z0-9]/) unreadable($0)
    }
    END { end_job(); if (refused) exit 1 }
  ' "$1" >&2
}

# status_needs FILE: the jobs the status job needs, one per line.
status_needs() {
  awk '
    /^jobs:$/ { in_jobs = 1; next }
    !in_jobs || /^[[:space:]]*(#|$)/ { next }
    /^  [A-Za-z0-9_-]+:$/ { in_status = ($0 == "  status:"); in_needs = 0; next }
    in_status && /^    needs:$/ { in_needs = 1; next }
    in_needs && /^      - / { print substr($0, 9); next }
    { in_needs = 0 }
  ' "$1"
}

# first_steps FILE: "<job>|<name of its first step>" per job of the workflow.
first_steps() {
  awk '
    /^jobs:$/ { in_jobs = 1; next }
    !in_jobs || /^#/ { next }
    /^  [A-Za-z0-9_-]+:$/ { job = substr($0, 3, length($0) - 3); in_steps = 0; seen = 0; next }
    job != "" && !seen && /^    uses: \.\// {
      file = substr($0, 13)
      while ((getline line < file) > 0) {
        if (line ~ /^      - /) {
          step = line; sub(/^      - (name: )?/, "", step)
          print job "|" step
          seen = 1
          break
        }
      }
      close(file)
      next
    }
    job != "" && /^    steps:$/ { in_steps = 1; next }
    # Read the name after &stop-draft and reuse it for *stop-draft.
    anchored != "" {
      step = $0
      if (sub(/^        name: /, "", step)) draft = step; else step = "&stop-draft"
      print anchored "|" step; anchored = ""; next
    }
    in_steps && !seen && /^      - / {
      step = $0; sub(/^      - (name: )?/, "", step); seen = 1
      if (step == "&stop-draft") { anchored = job; next }
      if (step == "*stop-draft" && draft != "") step = draft
      print job "|" step
    }
  ' "$1"
}

# Read the whole status job. Fold the needs list and the full action pin into markers.
# Hold blank lines and job comments until another line places them inside the job.
status_job() {
  awk '
    /^jobs:$/ { in_jobs = 1; next }
    !in_jobs { next }
    /^  [A-Za-z0-9_-]+:$/ { in_status = ($0 == "  status:"); pending = "" }
    !in_status { next }
    /^[[:blank:]]*$/ || /^(  )?#/ { pending = pending $0 "\n"; next }
    { printf "%s", pending; pending = "" }
    in_needs && /^      - / {
      if (items++ == 0) print "      - JOBS"
      next
    }
    { in_needs = ($0 == "    needs:"); items = 0 }
    /^        uses: re-actors\/alls-green@/ {
      pin = substr($0, index($0, "@") + 1)
      sub(/ # [^ ]+$/, "", pin)
      if (length(pin) == 40 && pin ~ /^[0-9a-f]+$/) $0 = substr($0, 1, index($0, "@")) "PIN"
      else bad_pin = 1
    }
    { print }
    END { if (bad_pin) exit 1 }
  ' "$1"
}

# Print the required job. Allow a skip only when the job condition is false.
expected_job() {
  cat <<'EOF'
  status:
    name: CI success
    if: always()
    needs:
      - JOBS
    runs-on: ubuntu-26.04
    timeout-minutes: 5
    permissions: {}
    steps:
      - name: Check every job result
        uses: re-actors/alls-green@PIN
        with:
          jobs: ${{ toJSON(needs) }}
          allowed-skips: >-
EOF
  while read -r ex_job ex_on; do
    [ "$ex_on" = always ] && continue
    printf "            \${{ !(%s) && '%s,' || '' }}\n" "$(expected_if "$ex_on" "$1" "$2")" "$ex_job"
  done <<EOF
$RULES
EOF
}

# job_condition JOBS JOB: prints the job-level if expression of JOB from JOBS.
job_condition() {
  JOBS="$1" JOB="$2" awk '
    BEGIN {
      n = split(ENVIRON["JOBS"], lines, "\n")
      prefix = ENVIRON["JOB"] "|"; plen = length(prefix)
      for (i = 1; i <= n; i++) {
        if (substr(lines[i], 1, plen) == prefix) {
          print substr(lines[i], plen + 1)
          exit
        }
      }
    }
  '
}

# expected_if ON COMMITS_EXPRESSION RELEASE_EXPRESSION: the job-level condition a rule stands for.
expected_if() {
  case "$1" in
    always) echo "" ;;
    commits) printf '%s\n' "$2" ;;
    release) printf '%s\n' "$3" ;;
    *)
      ON="$1" REL="$3" awk 'BEGIN {
        n = split(ENVIRON["ON"], parts, ",")
        for (i = 1; i <= n; i++) {
          cond = (parts[i] == "release" ? ENVIRON["REL"] : "needs.changes.outputs." parts[i] " == \047true\047")
          printf "%s%s", (i > 1 ? " || " : ""), cond
        }
        print ""
      }'
      ;;
  esac
}

# bot_skip_bound COMMITS_EXPRESSION: a bot pull request skips the commit policy only from a
# branch in this repository and from a listed bot login. A skip by account type would let a
# fork or any other bot account through (#1069).
bot_skip_bound() {
  case "$1" in
    *user.type*)
      echo "job commits: if condition skips pull requests by account type; name the bot logins" >&2
      return 1
      ;;
    *"github.event.pull_request.head.repo.full_name == github.repository && contains(fromJSON('"*"'), github.event.pull_request.user.login)"*)
      return 0
      ;;
  esac
  echo "job commits: if condition does not bind the bot skip to this repository and the bot logins" >&2
  return 1
}

# Check the job conditions, draft steps and status dependencies against RULES.
check_rule_table() {
  tbl_jobs="$1" tbl_needs="$2" tbl_steps="$3" tbl_commits="$4" tbl_release="$5"
  tbl_rc=0
  while read -r job on; do
    # Filtered jobs depend on changes, which stops drafts. The other jobs check drafts themselves.
    case "$on" in
      always | commits | release)
        if ! printf '%s\n' "$tbl_steps" | grep -qxF "$job|$DRAFT_STEP"; then
          echo "job $job: the first step is not \"$DRAFT_STEP\"" >&2
          tbl_rc=1
        fi
        ;;
    esac
    if { [ "$on" != "commits" ] || [ -n "$tbl_commits" ]; } && { [ "$on" != "release" ] || [ -n "$tbl_release" ]; }; then
      want="$(expected_if "$on" "$tbl_commits" "$tbl_release")"
      if ! printf '%s\n' "$tbl_jobs" | grep -qxF "$job|$want"; then
        echo "job $job: the workflow does not carry the condition of its rule ($on)" >&2
        tbl_rc=1
      fi
    fi
    if ! printf '%s\n' "$tbl_needs" | grep -qxF "$job"; then
      echo "job $job: not needed by the status job" >&2
      tbl_rc=1
    fi
  done <<EOF
$RULES
EOF
  unknown="$({
    printf '%s\n' "$tbl_jobs" | cut -d'|' -f1
    printf '%s\n' "$tbl_needs"
  } | sort -u | while read -r job; do
    if [ -n "$job" ] && [ "$job" != status ] && ! printf '%s\n' "$RULES" | cut -d' ' -f1 | grep -qxF "$job"; then
      echo "job $job: no rule in tools/ci/status.sh"
    fi
  done)"
  if [ -n "$unknown" ]; then
    printf '%s\n' "$unknown" >&2
    tbl_rc=1
  fi
  return "$tbl_rc"
}

# check_workflow WORKFLOW: refuses a CI workflow that does not match the rule table.
check_workflow() {
  file="$1"
  check_ascii "$file" || return 1
  check_jobs_block "$file" || return 1
  check_header "$file" || return 1
  jobs="$(workflow_jobs "$file")"
  needs="$(status_needs "$file")"
  steps="$(first_steps "$file")"
  commits_expr="$(job_condition "$jobs" commits)"
  release_expr="$(job_condition "$jobs" release-e2e-map)"
  wf_rc=0
  check_job_keys "$file" || wf_rc=1
  if [ -z "$commits_expr" ]; then
    echo "job commits: has no if condition" >&2
    wf_rc=1
  elif ! bot_skip_bound "$commits_expr"; then
    wf_rc=1
  fi
  if [ -z "$release_expr" ]; then
    echo "job release-e2e-map: has no if condition" >&2
    wf_rc=1
  fi
  want_job="$(expected_job "$commits_expr" "$release_expr")"
  if ! got_job="$(status_job "$file")" || [ "$got_job" != "$want_job" ]; then
    printf 'status: the job differs from the rule table\nexpected:\n%s\nfound:\n%s\n' "$want_job" "$got_job" >&2
    wf_rc=1
  fi
  check_rule_table "$jobs" "$needs" "$steps" "$commits_expr" "$release_expr" || wf_rc=1
  [ "$wf_rc" -eq 0 ] && echo "$file matches the rule table"
  return "$wf_rc"
}

case "$#:${1:-}" in
  1:-* | 1:)
    echo "usage: ${0##*/} WORKFLOW" >&2
    exit 2
    ;;
  1:*)
    if [ ! -r "$1" ]; then
      echo "error: cannot read $1" >&2
      exit 1
    fi
    check_workflow "$1"
    ;;
  *)
    echo "usage: ${0##*/} WORKFLOW" >&2
    exit 2
    ;;
esac
