#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Cases for pr_body_check.py: each writes one pull request description into a throwaway
# directory and checks it against the real template, comparing the exit status and the output.
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
check=$HERE/pr_body_check.py
template=$HERE/../../.github/pull_request_template.md
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
failed=0

# items: every checklist item of the template, one per line, read from the template itself.
items() {
    sed -n 's/^- \[ \] //p' "$template"
}

# good_body FILE: a description that fills every section and checks every item.
good_body() {
    {
        printf '%s\n' '## Description' '' 'Adds the description check.' '' '## Pre-Merge Verification Checklist' ''
        items | sed 's/^/- [x] /'
    } >"$1"
}

# expect NAME WANT_STATUS WANT_TEXT BODYFILE [TEMPLATE]: run the check and compare status and output.
expect() {
    local name=$1 want=$2 text=$3 body=$4 tmpl=${5:-$template} out status
    set +e
    out=$(python3 -I "$check" --template "$tmpl" --body-file "$body" 2>&1)
    status=$?
    set -e
    if [ "$status" -ne "$want" ] || ! printf '%s' "$out" | grep -qF -- "$text"; then
        echo "FAIL $name: status $status (want $want), output: $out"
        failed=1
    else
        echo "ok   $name"
    fi
}

first_item=$(items | head -n 1)

good_body "$work/good.md"
expect "every section filled and every item checked" 0 "ok (" "$work/good.md"

printf '%s\n' 'A plain summary paragraph.' '' '## Summary by Sourcery' '' '## Description' 'x' \
    '## Pre-Merge Verification Checklist' >"$work/bot-headings.md"
items | sed 's/^/- [x] /' >>"$work/bot-headings.md"
expect "headings only inside a bot section" 1 "missing section: ## Description" "$work/bot-headings.md"

sed -n '/^## Description$/,/^## Pre-Merge/p' "$template" | sed '$d' >"$work/comment-only.md"
sed -n '/^## Pre-Merge/,$p' "$work/good.md" >>"$work/comment-only.md"
expect "description holding only the template comment" 1 "empty section: ## Description" "$work/comment-only.md"

sed "1,/^- \[x\] /s/^- \[x\] \(.*\)$/- [ ] \1/" "$work/good.md" >"$work/unchecked.md"
expect "item unchecked without a reason" 1 "unchecked without a reason: $first_item" "$work/unchecked.md"

sed "1,/^- \[x\] /s/^- \[x\] \(.*\)$/- [ ] \1 — not applicable: no public API/" "$work/good.md" >"$work/reason.md"
expect "item unchecked with a reason" 0 "ok (" "$work/reason.md"

grep -vF -- "- [x] $first_item" "$work/good.md" >"$work/deleted.md"
expect "item line deleted" 1 "missing checklist item: $first_item" "$work/deleted.md"

cp "$work/good.md" "$work/trailer.md"
printf '%s\n' '' '## Summary by CodeRabbit' '' '- [ ] junk' '## Description' >>"$work/trailer.md"
expect "trailing bot section ignored" 0 "ok (" "$work/trailer.md"

sed 's/^- \[x\] /- [X] /' "$work/good.md" >"$work/upper.md"
expect "upper-case X checks an item" 0 "ok (" "$work/upper.md"

sed 's/^## Description$/### Description/' "$work/good.md" >"$work/h3.md"
expect "third-level heading is not the section" 1 "missing section: ## Description" "$work/h3.md"

expect "missing body file" 2 "cannot run" "$work/absent.md"

printf '%s\n' '# Title only' 'Some text.' >"$work/no-heading-template.md"
expect "template without a section heading" 2 "no ## heading" "$work/good.md" "$work/no-heading-template.md"

printf '%s\n' '# Title' '- [ ] item' '## Section' >"$work/item-first-template.md"
expect "template item before its first heading" 2 "item before its first ## heading" "$work/good.md" "$work/item-first-template.md"

last_item=$(items | tail -n 1)
grep -vF -- "- [x] $last_item" "$work/good.md" >"$work/deleted-last.md"
expect "last item line deleted" 1 "missing checklist item: $last_item" "$work/deleted-last.md"

{
    printf '%s\n' '## Description' '' 'Adds the description check.' ''
    items | sed 's/^/- [x] /'
    printf '%s\n' '' '## Pre-Merge Verification Checklist' ''
} >"$work/items-elsewhere.md"
expect "checked items under another heading" 1 "missing checklist item: $first_item" "$work/items-elsewhere.md"

for mark in '```' '~~~~'; do
    {
        printf '%s\n' 'An example of the form:' '' "${mark}markdown"
        cat "$work/good.md"
        printf '%s\n' "$mark"
    } >"$work/fenced.md"
    expect "sections only inside a $mark fence" 1 "missing section: ## Description" "$work/fenced.md"
done

{
    printf '%s\n' '```' '## Description' '- [x] junk' '````'
    cat "$work/good.md"
} >"$work/fence-closed.md"
expect "fenced example before the real sections" 0 "ok (" "$work/fence-closed.md"

# Each would-be closer alone: when it wrongly closes the fence, the sections after it count.
# shellcheck disable=SC2016 # the backticks are literal fence text
for case in 'shorter run:````:```' 'run of the other character:```:~~~' 'run with text after it:```:``` not a closer'; do
    IFS=: read -r name open close <<<"$case"
    {
        printf '%s\n' "$open" '## Description' "$close"
        cat "$work/good.md"
    } >"$work/fence-open.md"
    expect "fence not closed by a $name" 1 "missing section: ## Description" "$work/fence-open.md"
done

# GitHub allows only spaces and tabs after a closing fence: a tab closes, a no-break space does not.
{
    printf '%s\n' '```' '## Description' "$(printf '```\t')"
    cat "$work/good.md"
} >"$work/fence-tab.md"
expect "fence closed by a run with a tab after it" 0 "ok (" "$work/fence-tab.md"
{
    printf '%s\n' '```' '## Description' "$(printf '```\xc2\xa0')"
    cat "$work/good.md"
} >"$work/fence-nbsp.md"
expect "fence not closed by a run with a no-break space after it" 1 "missing section: ## Description" "$work/fence-nbsp.md"

# A backtick in the info string of a backtick run makes the line inline code, not a fence;
# a tilde fence may carry one.
# shellcheck disable=SC2016 # the backticks are literal fence text
{
    printf '%s\n' '```example```' ''
    cat "$work/good.md"
} >"$work/inline-code.md"
expect "inline code of three backticks opens no fence" 0 "ok (" "$work/inline-code.md"
# shellcheck disable=SC2016 # the backticks are literal info string text
{
    printf '%s\n' '~~~ a`b' '## Description'
    cat "$work/good.md"
} >"$work/tilde-tick.md"
expect "tilde fence with a backtick in its info string" 1 "missing section: ## Description" "$work/tilde-tick.md"

# Inside a code block a bot heading or a comment opener is literal text and cuts nothing;
# inside a comment a fence is.
for literal in '## Summary by Example' '<!-- This is an auto-generated comment' '<!-- left open'; do
    {
        printf '%s\n' '```' "$literal" '```'
        cat "$work/good.md"
    } >"$work/fenced-literal.md"
    expect "fenced '$literal' before the real sections" 0 "ok (" "$work/fenced-literal.md"
done
{
    printf '%s\n' '<!--' '```' '-->'
    cat "$work/good.md"
} >"$work/comment-fence.md"
expect "fence inside a comment opens no block" 0 "ok (" "$work/comment-fence.md"

# GitHub ends a line only at a newline: a description joined with U+2028 is one line to it.
python3 -I -c 'import sys; t = open(sys.argv[1], encoding="utf-8").read(); open(sys.argv[2], "w", encoding="utf-8").write(t.replace("\n", " ") + "\n")' \
    "$work/good.md" "$work/separators.md"
expect "description joined by U+2028 is one line" 1 "missing section: ## Description" "$work/separators.md"

# GitHub refuses a description over 65536 characters, so 65536 newlines plus the one the workflow
# adds is the longest body CI can hand over; the cap must let it through and refuse one more.
max_lines=65537
{
    printf '%s\n' '## Description' ''
    awk -v n="$((max_lines - 2 - $(sed -n '/^## Pre-Merge/,$p' "$work/good.md" | wc -l)))" \
        'BEGIN { for (i = 0; i < n; i++) print "x" }'
    sed -n '/^## Pre-Merge/,$p' "$work/good.md"
} >"$work/long.md"
expect "description of MAX_LINES lines" 0 "ok (" "$work/long.md"
printf '%s\n' 'one line too many' >>"$work/long.md"
expect "description of MAX_LINES + 1 lines" 2 "more than $max_lines" "$work/long.md"

# describe NAME LINE: write good.md with its description line replaced by LINE to $work/NAME.md.
describe() {
    awk -v line="$2" '$0 == "Adds the description check." { print line; next } { print }' \
        "$work/good.md" >"$work/$1.md"
}
# A code span is literal text to GitHub, a comment opener inside one included; the span closes
# only at a backtick run of the opener's length, and an unmatched run is literal backticks.
# shellcheck disable=SC2016 # the backticks are Markdown, not command substitution
{
    describe codespan 'Handle `<!--` as literal text.'
    expect "comment opener inside a code span" 0 "ok (" "$work/codespan.md"
    describe codespan2 'Use ``a ` <!-- b`` here.'
    expect "comment opener inside a double-backtick span" 0 "ok (" "$work/codespan2.md"
    describe codespanlong 'Span `a ``<!--`` b` here.'
    expect "a longer backtick run does not close a span" 0 "ok (" "$work/codespanlong.md"
    describe codespanrun 'Mixed ``` run and `<!--` span.'
    expect "an unmatched backtick run stays literal" 0 "ok (" "$work/codespanrun.md"
}

# A line starting with <!-- opens an HTML block that ends with the whole line holding -->, so
# text after --> on that line is never a heading; a heading on the next line still counts.
{
    printf '%s\n' '<!-- note' '-->## Description' 'Details' ''
    sed -n '/^## Pre-Merge/,$p' "$work/good.md"
} >"$work/blocksuffix.md"
expect "heading after a comment block closer on its line" 1 "missing section: ## Description" "$work/blocksuffix.md"
{
    printf '%s\n' '<!-- note -->## Description' 'Details' ''
    sed -n '/^## Pre-Merge/,$p' "$work/good.md"
} >"$work/blocksuffix1.md"
expect "heading after a one-line comment block" 1 "missing section: ## Description" "$work/blocksuffix1.md"
{
    printf '%s\n' '   <!-- note' '-->' '## Description' 'Details' ''
    sed -n '/^## Pre-Merge/,$p' "$work/good.md"
} >"$work/blockvalid.md"
expect "heading on the line after an indented comment block" 0 "ok (" "$work/blockvalid.md"
# A comment opened inside a line keeps the text after its closer on that same line.
{
    printf '%s\n' 'Text <!-- a' '-->## Description' 'Details' ''
    sed -n '/^## Pre-Merge/,$p' "$work/good.md"
} >"$work/inlinesuffix.md"
expect "heading after an inline comment closer on its line" 1 "missing section: ## Description" "$work/inlinesuffix.md"

policy=$HERE/../../.github/workflows/commit-policy.yml
# The Pull request description job: from its key line to the next job key or the end of the file.
job=$(awk '/^  description:$/ { on = 1; print; next } on && /^  [a-z_-]+:$/ { exit } on' "$policy")
direct="contains(github.workflow_ref, '/.github/workflows/commit-policy.yml@')"
# shellcheck disable=SC2016 # the workflow lines hold literal $RUNNER_TEMP and $BASE
if grep -qE '^\s+bash tools/ci/pr_body_check_test.sh$' "$HERE/../../Makefile" &&
    grep -qxF '    types: [opened, edited, reopened, synchronize, ready_for_review]' "$policy" &&
    grep -qxF "    if: \${{ !$direct }}" "$policy" &&
    printf '%s\n' "$job" | grep -qxF '    name: Pull request description' &&
    printf '%s\n' "$job" | grep -qxF "    if: \${{ $direct && !github.event.pull_request.draft && github.event.pull_request.user.type != 'Bot' }}" &&
    printf '%s\n' "$job" | grep -qF 'git show "$BASE:.github/pull_request_template.md" > "$RUNNER_TEMP/template.md"' &&
    printf '%s\n' "$job" | grep -qF 'tools/ci/pr_body_check.py --body-file "$RUNNER_TEMP/body.md" --template "$RUNNER_TEMP/template.md"'; then
    echo "ok   wired into hooks-verify and the Pull request description job of commit-policy.yml (own trigger, base template)"
else
    echo "FAIL wiring: hooks-verify, the trigger types, a job condition or the base template check of the Pull request description job in commit-policy.yml is missing"
    failed=1
fi

if [ "$failed" -ne 0 ]; then
    exit 1
fi
echo "pr_body_check: all cases passed"
