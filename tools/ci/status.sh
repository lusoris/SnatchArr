#!/bin/sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Check the complete "CI success" job against the rule table below.
# Check its dependencies, their conditions and their first steps separately.
#
#   tools/ci/status.sh [--root DIR] WORKFLOW
#
# Called workflows and local actions are read below DIR, by default the repository of this
# script, so the result does not depend on the current directory.
#
# Exit status: 0 passed, 1 refused, 2 usage. Needs awk, cat, cut, dirname, grep and sort.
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

# A uses: value that is read to its end in its own line: a path in this repository without a
# ".." part, or another action. A comment may follow.
READABLE_USES='^([.](/[A-Za-z0-9_.-]*[A-Za-z0-9_-])+|[A-Za-z0-9][^ ]*)( +#.*)?$'

# Most levels of local actions that call each other, as on GitHub.
ACTION_LEVELS=10

# excepted_steps: the one step that may set continue-on-error, behind the name of its job and
# followed by the next step. Without the suite report that next step fails for each fix(deps)
# commit and names it. Both must stand word for word, so no other command can take the name and
# the next step cannot be switched off. Comments, blank lines and the pin may differ.
excepted_steps() {
  cat <<'EOF'
release-e2e-map
      - name: Download the e2e suite report
        continue-on-error: true
        uses: actions/download-artifact@PIN
        with:
          name: e2e-report-${{ github.event.pull_request.head.sha }}
          path: ${{ runner.temp }}/suite
      - name: Check that every release feat/fix maps to an e2e test
        env:
          RELEASE_E2E_SUITE_REPORT: ${{ runner.temp }}/suite/e2e-report.json
          RELEASE_E2E_SUITE_COMMIT: ${{ github.event.pull_request.head.sha }}
        run: |
          git fetch --tags --force
          make release-e2e-check
EOF
}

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

# Keep jobs at the root and outside any header value. env and defaults reach every job, the
# status job too: a file named by BASH_ENV runs before each of its steps.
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
        if (!sub(/^(name|run-name|on|permissions|concurrency):/, "", line)) return 0
      } else if (!sub(/^ +[A-Za-z_][A-Za-z0-9_-]*:/, "", line) &&
                 !sub(/^ +- /, " ", line)) return 0
      can_indent = (line == "")
      return can_indent || flow_list(line) ||
             line ~ /^ +[A-Za-z0-9$][A-Za-z0-9_.$\/{}()&|=!\047 *-]*$/
    }
    /^jobs:$/ { exit }
    /^ *(#|$)/ { next }
    /^(env|defaults):/ {
      print "line " NR ": set env and defaults in a job, not for the whole workflow: " $0
      exit 1
    }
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

# check_values FILE: refuse a quoted or bracketed value unless this rule reads it to its end in
# its own line. Outside quotes only plain characters may stand between brackets, since parsers
# differ on where # opens a comment. Some parsers accept its next line in any column, so it
# could pass for a job or a job key here and take the lines after it out of the step rules. The
# text of a | or > block is skipped. A block must open behind its key or dash, or its base
# column is unknown. A key or value behind a "?" or ":" of its own is refused for the same
# reason. Before a block only dashes, plain anchors and tags and one plain or quoted key may
# stand, so a comment opens no block.
check_values() {
  awk '
    function quoted(text) {
      if (match(text, /^"([^"\\]|\\.)*"/)) return RLENGTH
      return match(text, /^\047([^\047]|\047\047)*\047/) ? RLENGTH : 0
    }
    # Length of the bracketed value that opens text, or 0 if it is not read to its end here.
    # A quoted text opens only behind "[", "{", "," or ": "; elsewhere a quote may be plain text.
    function bracketed(text,    i, char, size, depth, before) {
      for (i = 1; i <= length(text); i += size) {
        char = substr(text, i, 1); size = 1
        if (char ~ /["\047]/) {
          size = quoted(substr(text, i))
          if (!size || before !~ /([[{,]|: ) *$/) return 0
        } else if (char !~ /[][{} A-Za-z0-9_.,:\/-]/) return 0
        if (char ~ /[[{]/) depth++
        if (char ~ /[]}]/ && --depth == 0) return i
        before = before char
      }
      return 0
    }
    function skip(count) { rest = substr(rest, count + 1); at += count } # Drop count characters.
    # Read past dashes, anchors, tags and one key; base is the column a block must exceed.
    function ends_here(    size, keys, opened) {
      for (keys = 0; keys <= 1; keys++) {
        while (match(rest, /^(-|[&!][A-Za-z0-9_!-]*) +/)) {
          if (rest ~ /^-/) { base = at; opened = 1 }
          skip(RLENGTH)
        }
        if (rest ~ /^#/) return 1
        block = (keys || opened) && rest ~ /^[|>][+-]?( +#.*| *)$/; if (block) return 1
        if (rest ~ /^([|>]|[?:]( |$))/ || rest ~ /^[&!].*[^A-Za-z0-9_!-]/) { unread = 1; return 0 }
        if (rest ~ /^["\047[{]/) {
          size = rest ~ /^["\047]/ ? quoted(rest) : bracketed(rest); if (!size) return 0
          if (substr(rest, size + 1) ~ /^ *(#|$)/) return 1
          if (keys || substr(rest, size + 1) !~ /^ *:( |$)/) return 0
          if (rest ~ /^[[{]/) { unread = 1; return 0 }
          base = at; skip(size)
        } else {
          if (keys || !match(rest, /:( |$)/)) return 1
          if (rest !~ /^[A-Za-z0-9_.\/-]+ *:( |$)/) { unread = 1; return 0 }
          base = at; skip(RSTART - 1)
        }
        match(rest, /^ *: */); skip(RLENGTH)
      }
      return 1
    }
    /^jobs:$/ { in_jobs = 1; next }
    !in_jobs || /^ *$/ { next }
    { match($0, /^ */); at = RLENGTH; rest = substr($0, at + 1) }
    block && at > base { next }
    { block = unread = 0 }
    /^ *#/ { next }
    !ends_here() {
      print "jobs: " (unread ? "unreadable value line: " : "quoted or bracketed value not read to its end: ") $0
      refused = 1
    }
    END { if (refused) exit 1 }
  ' "$1" >&2
}

# STEP_RECORDS: the awk functions of check_steps that keep each step and judge the exception.
# They call refuse of check_steps.
STEP_RECORDS='
  # end_step: keep the step that ends here, then clear what is known about it.
  function end_step() {
    if (text != "") { steps++; owner[steps] = job; texts[steps] = text; hides[steps] = hidden }
    text = key = ""; hidden = 0; split("", seen)
  }
  # folded: LINE with a full action pin and its comment as a marker.
  function folded(line,    pin) {
    if (line !~ /^      (- |  )uses: [^ ]+@/) return line
    pin = substr(line, index(line, "@") + 1)
    sub(/ # [^ ]+$/, "", pin)
    if (length(pin) != 40 || pin !~ /^[0-9a-f]+$/) return line
    return substr(line, 1, index(line, "@")) "PIN"
  }
  # judge_steps: accept continue-on-error only on the excepted step before its next step.
  function judge_steps(    i, both, used) {
    for (i = 1; i <= steps; i++) {
      if (!hides[i]) continue
      both = owner[i] "\n" texts[i] (owner[i + 1] == owner[i] ? texts[i + 1] : "")
      if (both == ENVIRON["EXCEPTION"] "\n") used++
      else refuse("job " owner[i] ": continue-on-error hides a failed step from the job")
    }
    if (ENVIRON["EXCEPTION"] != "" && used != 1)
      refuse("the excepted step and its next step must stand once, word for word as in tools/ci/status.sh")
  }
'

# check_steps FILE EXCEPTION: read each step key and refuse continue-on-error, which hides a
# failed step from its job. A step key stands at column 8 or behind "      - ". Deeper lines
# belong to the key above them. A step that sets the key must stand with its job and the next
# step as in EXCEPTION, and EXCEPTION must stand once. An anchor changes that text, so no other
# job can reuse the step.
# A second rule does not depend on columns: from "jobs:" on, the name of the key may stand only on
# a comment line or as the key of an excepted step. An escape code that can spell it may stand
# only on a comment line.
check_steps() {
  EXCEPTION="$2" READABLE_USES="$READABLE_USES" awk "$STEP_RECORDS"'
    function refuse(message) { print message; refused = 1 }
    # unreadable: refuse the current line, whose shape the check does not know.
    function unreadable() { refuse("job " job ": unreadable step line: " $0) }
    /^jobs:$/ { in_jobs = 1; next }
    !in_jobs || /^ *(#|$)/ { next }
    /\\[xuU][0-9A-Fa-f]/ { refuse("jobs: an escape code can spell a key: " $0) }
    index($0, "continue-on-error") { words[NR] = $0 }
    /^  [A-Za-z0-9_-]+:$/ { end_step(); job = substr($0, 3, length($0) - 3); in_steps = 0; next }
    # After an anchor on a step, only another step may set its name again, or an alias could name
    # something else. The text of a script counts too. &&name and a longer name are no such anchor.
    !(in_steps && /^      - &[A-Za-z0-9_-]+$/) {
      for (label in anchors) if ($0 ~ ("(^|[^&])&" label "([^A-Za-z0-9_-]|$)"))
        refuse("job " job ": the name of a step anchor may not stand again: " $0)
    }
    /^    [^ ]/ {
      end_step(); in_steps = ($0 == "    steps:")
      if (/^    steps/ && !in_steps) unreadable()
      next
    }
    !in_steps { next }
    /^      - / { end_step(); in_step = 1 }
    { text = text folded($0) "\n" }
    /^         / { if (key == "" || key == "uses") unreadable(); next }
    /^      - &[A-Za-z0-9_-]+$/ { anchors[substr($0, 10)] = 1; next }
    /^      - \*[A-Za-z0-9_-]+$/ {
      if (!(substr($0, 10) in anchors)) unreadable()
      in_step = 0
      next
    }
    !in_step || !/^      (- |  )[a-z][a-z-]*:( |$)/ { unreadable(); next }
    {
      line = substr($0, 9); key = substr(line, 1, index(line, ":") - 1)
      if (key in seen) unreadable()
      seen[key] = 1
      if (key == "uses" && substr(line, 7) !~ ENVIRON["READABLE_USES"]) unreadable()
      if (key == "continue-on-error") { hidden = 1; delete words[NR] }
    }
    END {
      # The last step ends with the file.
      end_step(); judge_steps()
      for (line in words) refuse("jobs: continue-on-error may stand only on a comment line: " words[line])
      if (refused) exit 1
    }
  ' "$1" >&2
}

# called_workflows FILE: the local workflow files that jobs of FILE call.
called_workflows() {
  awk '
    /^jobs:$/ { in_jobs = 1; next }
    !in_jobs || !/^    uses:/ { next }
    /^    uses: \.\/\.github\/workflows\/[A-Za-z0-9_.-]+$/ { print substr($0, 13); next }
    /^    uses: [A-Za-z0-9][^ ]*( +#.*)?$/ { next }
    { print "jobs: unreadable called workflow: " $0 | "cat >&2"; refused = 1 }
    END { if (refused) exit 1 }
  ' "$1"
}

# prefixed NAME: standard input with NAME in front of each line.
prefixed() {
  NAME="$1" awk '{ print ENVIRON["NAME"] ": " $0 }'
}

# check_called_file FILE: a called workflow keeps the layout, header, job and step rules. A
# further local call is refused, because only one level is read.
check_called_file() {
  if [ ! -r "$1" ]; then
    echo "cannot read the called workflow" >&2
    return 1
  fi
  check_ascii "$1" || return 1
  check_jobs_block "$1" || return 1
  check_header "$1" || return 1
  check_job_keys "$1" || return 1
  check_values "$1" || return 1
  check_steps "$1" "" || return 1
  deeper="$(called_workflows "$1")" || return 1
  [ -z "$deeper" ] && return 0
  echo "a called workflow must not call another local workflow: $deeper" >&2
  return 1
}

# check_called FILE: check each local workflow that a job of FILE calls.
check_called() {
  called="$(called_workflows "$1")" || return 1
  [ -n "$called" ] || return 0
  called_rc=0
  while read -r called_file; do
    if ! called_errors="$(check_called_file "$ROOT/$called_file" 2>&1)"; then
      printf '%s\n' "$called_errors" | prefixed "$called_file" >&2
      called_rc=1
    fi
  done <<EOF
$called
EOF
  return "$called_rc"
}

# local_actions FILE START: the actions of this repository that FILE uses. START matches the text
# before such a path.
local_actions() {
  START="$2" awk '
    match($0, ENVIRON["START"]) && substr($0, RLENGTH + 1) ~ /^[.]\// {
      path = substr($0, RLENGTH + 1); sub(/ .*/, "", path); print path
    }
  ' "$1"
}

# check_action_file FILE: a local action must not hide a failed step either. Its layout is free,
# so this rule does not depend on columns: continue-on-error may stand only on a comment line,
# and the word uses only there or as the key of a readable value. A key that may be spelled
# another way is refused.
check_action_file() {
  if [ ! -r "$1" ]; then
    echo "cannot read the local action" >&2
    return 1
  fi
  check_ascii "$1" || return 1
  READABLE_USES="$READABLE_USES" awk '
    # refuse: print MESSAGE with the current line.
    function refuse(message) { print message ": " $0; refused = 1 }
    /^ *(#|$)/ { next }
    { match($0, /^ *(- )?/) }
    column && RLENGTH > column { refuse("the value of uses goes on") }
    { column = 0 }
    index($0, "continue-on-error") { refuse("continue-on-error may stand only on a comment line") }
    /\\[xuU][0-9A-Fa-f]/ || /[^ ]\\$/ || /^ *(- +)*[?]( |$)/ { refuse("a key may be spelled here") }
    !/(^|[^A-Za-z0-9_-])uses([^A-Za-z0-9_-]|$)/ { next }
    substr($0, RLENGTH + 1, 6) == "uses: " && substr($0, RLENGTH + 7) ~ ENVIRON["READABLE_USES"] {
      column = RLENGTH
      next
    }
    { refuse("unreadable uses line") }
    END { if (refused) exit 1 }
  ' "$1" >&2
}

# workflow_actions FILE: the local actions in the steps of FILE and of the workflows it calls.
workflow_actions() {
  local_actions "$1" '^      (- |  )uses: '
  called_workflows "$1" 2>/dev/null | while read -r called_file; do
    [ ! -r "$ROOT/$called_file" ] || local_actions "$ROOT/$called_file" '^      (- |  )uses: '
  done
}

# check_actions FILE: check each local action that FILE reaches, also through other local actions.
check_actions() {
  todo="$(workflow_actions "$1" | sort -u)"
  checked=""
  actions_rc=0
  level=0
  while [ -n "$todo" ]; do
    level=$((level + 1))
    if [ "$level" -gt "$ACTION_LEVELS" ]; then
      echo "local actions call each other more than $ACTION_LEVELS levels deep" >&2
      return 1
    fi
    found=""
    while read -r action; do
      action_file="${action#./}/action.yml"
      if ! action_errors="$(check_action_file "$ROOT/$action_file" 2>&1)"; then
        printf '%s\n' "$action_errors" | prefixed "$action_file" >&2
        actions_rc=1
        continue
      fi
      found="$found
$(local_actions "$ROOT/$action_file" '^ *(- )?uses: ')"
    done <<EOF
$todo
EOF
    checked="$checked
$todo"
    # Read each action once, so actions that call each other end the loop too.
    todo="$(printf '%s\n' "$found" | CHECKED="$checked" awk '
      BEGIN { count = split(ENVIRON["CHECKED"], paths, "\n"); for (i = 1; i <= count; i++) seen[paths[i]] = 1 }
      $0 != "" && !seen[$0]++
    ')"
  done
  return "$actions_rc"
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
  ROOT="$ROOT" awk '
    /^jobs:$/ { in_jobs = 1; next }
    !in_jobs || /^#/ { next }
    /^  [A-Za-z0-9_-]+:$/ { job = substr($0, 3, length($0) - 3); in_steps = 0; seen = 0; next }
    job != "" && !seen && /^    uses: \.\// {
      file = ENVIRON["ROOT"] "/" substr($0, 13)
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
  check_values "$file" || wf_rc=1
  check_steps "$file" "$(excepted_steps)" || wf_rc=1
  check_called "$file" || wf_rc=1
  check_actions "$file" || wf_rc=1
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

ROOT="$(dirname "$0")/../.."
if [ "$#" -eq 3 ] && [ "$1" = --root ]; then
  ROOT="$2"
  shift 2
fi

case "$#:${1:-}" in
  1:-* | 1:)
    echo "usage: ${0##*/} [--root DIR] WORKFLOW" >&2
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
    echo "usage: ${0##*/} [--root DIR] WORKFLOW" >&2
    exit 2
    ;;
esac
