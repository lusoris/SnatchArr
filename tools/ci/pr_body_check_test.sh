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

printf '%s\n' '# Title only' '- [ ] item' >"$work/no-heading-template.md"
expect "template without a section heading" 2 "no ## heading" "$work/good.md" "$work/no-heading-template.md"

if grep -qE '^\s+bash tools/ci/pr_body_check_test.sh$' "$HERE/../../Makefile" &&
    grep -qF 'tools/ci/pr_body_check.py --body-file' "$HERE/../../.github/workflows/commit-policy.yml"; then
    echo "ok   wired into hooks-verify and the commit policy workflow"
else
    echo "FAIL wiring: Makefile hooks-verify or commit-policy.yml does not run the check"
    failed=1
fi

if [ "$failed" -ne 0 ]; then
    exit 1
fi
echo "pr_body_check: all cases passed"
