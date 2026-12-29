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

# Use MARKDOWN_PYTHON_BIN when set, else the cached venv under .cache/markdown-venv, building or
# refreshing it with tools/ci/markdown_venv.sh when missing or at another markdown-it-py version.
venv_dir="$(cd "$HERE/../.." && pwd)/.cache/markdown-venv"
md_python="${MARKDOWN_PYTHON_BIN:-$venv_dir/bin/python}"
pin=$(sed -n 's/^markdown-it-py==\([^ ]*\).*/\1/p' "$HERE/markdown-requirements.txt")
if [ -z "${MARKDOWN_PYTHON_BIN:-}" ] && {
    [ ! -x "$md_python" ] ||
        ! "$md_python" -I -c 'import importlib.metadata as m, sys; sys.exit(m.version("markdown-it-py") != sys.argv[1])' "$pin" >/dev/null 2>&1
}; then
    if ! bash "$HERE/markdown_venv.sh" "$venv_dir"; then
        echo "error: failed to install markdown-it-py via tools/ci/markdown_venv.sh" >&2
        exit 1
    fi
fi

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

# expect_run NAME WANT_STATUS WANT_TEXT CMD...: run CMD and compare its exit status and output.
expect_run() {
    local name=$1 want=$2 text=$3 out status
    shift 3
    set +e
    out=$("$@" 2>&1)
    status=$?
    set -e
    if [ "$status" -ne "$want" ] || ! grep -qF -- "$text" <<<"$out"; then
        echo "FAIL $name: status $status (want $want), output: $out"
        failed=1
    else
        echo "ok   $name"
    fi
}

# expect NAME WANT_STATUS WANT_TEXT BODYFILE [TEMPLATE]: run the check and compare status and output.
expect() {
    expect_run "$1" "$2" "$3" "$md_python" -I "$check" --template "${5:-$template}" --body-file "$4"
}

first_item=$(items | head -n 1)

good_body "$work/good.md"
expect "every section filled and every item checked" 0 "ok (" "$work/good.md"

printf '%s\n' '## Description' '' 'Moves the plugin repository and updates the ADRs that name it.' >"$work/description-only.md"
expect 'description without the Pre-Merge Verification Checklist section (PR 973)' 1 "missing section: ## Pre-Merge Verification Checklist" "$work/description-only.md"

printf '%s\n' 'A plain summary paragraph.' '' '## Summary by Sourcery' '' '## Description' 'x' \
    '## Pre-Merge Verification Checklist' >"$work/bot-headings.md"
items | sed 's/^/- [x] /' >>"$work/bot-headings.md"
expect "headings only inside a bot section" 1 "missing section: ## Description" "$work/bot-headings.md"

printf '%s\n' 'A plain summary paragraph.' '' \
    '<!-- This is an auto-generated comment: release notes by coderabbit.ai -->' '' \
    '## Description' 'x' '## Pre-Merge Verification Checklist' >"$work/bot-comment.md"
items | sed 's/^/- [x] /' >>"$work/bot-comment.md"
expect "headings only after a bot comment" 1 "missing section: ## Description" "$work/bot-comment.md"

sed -n '/^## Description$/,/^## Pre-Merge/p' "$template" | sed '$d' >"$work/comment-only.md"
sed -n '/^## Pre-Merge/,$p' "$work/good.md" >>"$work/comment-only.md"
expect "description holding only the template comment" 1 "empty section: ## Description" "$work/comment-only.md"

sed "1,/^- \[x\] /s/^- \[x\] \(.*\)$/- [ ] \1/" "$work/good.md" >"$work/unchecked.md"
expect "item unchecked without a reason" 1 "unchecked without a reason: $first_item" "$work/unchecked.md"

sed "1,/^- \[x\] /s/^- \[x\] \(.*\)$/- [ ] \1 — not applicable: no public API/" "$work/good.md" >"$work/reason.md"
expect "item unchecked with a reason" 0 "ok (" "$work/reason.md"

# GFM accepts any run of spaces or tabs between the task marker and the label.
for gap in '  ' $'\t' $' \t '; do
    sed "s/^- \[x\] /- [x]$gap/" "$work/good.md" >"$work/gap.md"
    expect "checked items with $(printf '%q' "$gap") after the marker" 0 "ok (" "$work/gap.md"
    sed "s/^- \[x\] /- [ ]$gap/" "$work/good.md" >"$work/gap-open.md"
    expect "unchecked items with $(printf '%q' "$gap") after the marker" 1 "unchecked without a reason: $first_item" "$work/gap-open.md"
    sed "1,/^- \[x\] /s/^- \[x\] \(.*\)$/- [ ]$gap\1 — not applicable/" "$work/good.md" >"$work/gap-reason.md"
    expect "reason after an item with $(printf '%q' "$gap") after the marker" 0 "ok (" "$work/gap-reason.md"
done
sed 's/^- \[x\] /- [x]/' "$work/good.md" >"$work/gap-none.md"
expect "no whitespace after the marker is no task item" 1 "missing checklist item: $first_item" "$work/gap-none.md"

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

# Multi-line code spans and escaped backticks follow CommonMark inline rules.
# shellcheck disable=SC2016 # the backticks are Markdown, not command substitution
{
    {
        printf '%s\n' '## Description' '' 'Use `first' 'then <!--` as literal text.' ''
        sed -n '/^## Pre-Merge/,$p' "$work/good.md"
    } >"$work/multiline-span.md"
    expect 'code span across a line break holds the comment opener (CodeRabbit 4743728896)' 0 "ok (" "$work/multiline-span.md"
    {
        printf '%s\n' '## Description' '' 'Use \` then `<!--`.' ''
        sed -n '/^## Pre-Merge/,$p' "$work/good.md"
    } >"$work/escaped-tick.md"
    expect 'escaped backtick before a code span (CodeRabbit 4743728910)' 0 "ok (" "$work/escaped-tick.md"
}
# with_first_item NAME LINE...: write good_body with its first checklist item replaced by LINE... to $work/NAME.md.
with_first_item() {
    local name=$1
    shift
    good_body "$work/$name.md"
    {
        sed '/^- \[x\] /,$d' "$work/$name.md"
        printf '%s\n' "$@"
        items | tail -n +2 | sed 's/^/- [x] /'
    } >"$work/$name.tmp"
    mv "$work/$name.tmp" "$work/$name.md"
}
describe html-br '<br>'
expect 'tag-only <br> description (CodeRabbit 4758046661)' 1 "empty section: ## Description" "$work/html-br.md"
describe html-inline-br '<br> <br>'
expect 'inline tags only <br> <br> (CodeRabbit 4758046661)' 1 "empty section: ## Description" "$work/html-inline-br.md"
describe html-p '<p>Explains the change.</p>'
expect '<p>Explains the change.</p> fills the section (CodeRabbit 4758046661)' 0 "ok (" "$work/html-p.md"
describe html-mid-br 'Explains<br>the change.'
expect 'text with <br> inside fills the section (CodeRabbit 4758046661)' 0 "ok (" "$work/html-mid-br.md"
# shellcheck disable=SC2016 # the backticks are Markdown, not command substitution
{
    with_first_item span-marker '- `[x] '"$first_item"'`'
    expect 'task marker inside a code span (CodeRabbit 4758046668)' 1 "missing checklist item: $first_item" "$work/span-marker.md"
    with_first_item escaped-marker '- \[x] '"$first_item"
    expect 'escaped task marker \[x] (CodeRabbit 4758046668)' 1 "missing checklist item: $first_item" "$work/escaped-marker.md"
    with_first_item bold-label "- [x] **$first_item**"
    expect 'checked item with bold label (CodeRabbit 4758046668)' 0 "ok (" "$work/bold-label.md"
}
with_first_item continuation-reason "- [ ] $first_item" '  Not applicable'
expect 'reason on a continuation line only (CodeRabbit 4758046676, Copilot 4757968930)' 1 "unchecked without a reason: $first_item" "$work/continuation-reason.md"
with_first_item same-line-and-continuation "- [ ] $first_item — not applicable: docs only" '  more detail'
expect 'same-line reason with a continuation line (CodeRabbit 4758046676, Copilot 4757968930)' 0 "ok (" "$work/same-line-and-continuation.md"
describe html-quoted-gt '<div title=">"></div>'
expect 'quoted > in HTML block tag <div title=">"></div> (CodeRabbit 4759472827)' 1 "empty section: ## Description" "$work/html-quoted-gt.md"
describe html-inline-quoted-gt '<span title=">"></span>'
expect 'quoted > in inline HTML tag <span title=">"></span> (CodeRabbit 4759472827)' 1 "empty section: ## Description" "$work/html-inline-quoted-gt.md"
describe html-quoted-gt-text '<div title=">">Explains the change.</div>'
expect '<div title=">">Explains the change.</div> fills the section (CodeRabbit 4759472827)' 0 "ok (" "$work/html-quoted-gt-text.md"
describe html-attr-comment-opener '<div title="<!--">Explains the change.</div>'
expect '<div title="<!--">Explains the change.</div> fills the section (Copilot 4768105510)' 0 "ok (" "$work/html-attr-comment-opener.md"
describe html-unterminated-comment '<div><!-- Explains the change.</div>'
expect 'unterminated comment in an HTML block is no text (Copilot 4768105510)' 1 "empty section: ## Description" "$work/html-unterminated-comment.md"
{
    printf '%s\n' '## Description' '' '<div>Explains the change.' '<![example]>' '</div>' ''
    sed -n '/^## Pre-Merge/,$p' "$work/good.md"
} >"$work/marked-section.md"
refusing_tokenizer=$(printf '%s\n' \
    'import _markupbase' \
    'import html.parser' \
    'import runpy' \
    'import sys' \
    'def refuse(*args, **kwargs):' \
    '    del args, kwargs' \
    '    raise AssertionError("unknown status keyword '\''example'\'' in marked section")' \
    '_markupbase.ParserBase.parse_marked_section = refuse' \
    'def old_declaration(self, offset):' \
    '    return self.parse_marked_section(offset)' \
    'html.parser.HTMLParser.parse_html_declaration = old_declaration' \
    'sys.argv = sys.argv[1:]' \
    'runpy.run_path(sys.argv[0], run_name="__main__")')
expect_run 'HTML block the tokenizer refuses fails closed (CodeRabbit 4760973658)' 2 "cannot run: cannot read an HTML block" "$md_python" -I -c "$refusing_tokenizer" "$check" --template "$template" --body-file "$work/marked-section.md"
old_close_tokenizer=$(printf '%s\n' \
    'import html.parser' \
    'import runpy' \
    'import sys' \
    'def old_close(self):' \
    '    rest = self.rawdata' \
    '    self.rawdata = ""' \
    '    if rest:' \
    '        self.handle_data(rest)' \
    'html.parser.HTMLParser.close = old_close' \
    'sys.argv = sys.argv[1:]' \
    'runpy.run_path(sys.argv[0], run_name="__main__")')
expect_run 'unterminated comment handed over at close is no text (older tokenizer)' 1 "empty section: ## Description" "$md_python" -I -c "$old_close_tokenizer" "$check" --template "$template" --body-file "$work/html-unterminated-comment.md"
with_first_item comment-in-marker '- [<!-- note -->x] '"$first_item"
expect 'comment inside task-marker brackets (CodeRabbit 4759472836)' 1 "missing checklist item: $first_item" "$work/comment-in-marker.md"
with_first_item comment-before-checked "- <!-- note -->[x] $first_item"
expect 'comment before checked task marker (Copilot 6138051736)' 1 "missing checklist item: $first_item" "$work/comment-before-checked.md"
with_first_item comment-before-unchecked "- <!-- note -->[ ] $first_item not applicable"
expect 'comment before unchecked task marker with same-line reason (Copilot 6138051736)' 1 "missing checklist item: $first_item" "$work/comment-before-unchecked.md"
with_first_item comment-after-item "- [x] $first_item"' <!-- note -->'
expect 'checked item with trailing HTML comment (CodeRabbit 4759472836)' 0 "ok (" "$work/comment-after-item.md"
# shellcheck disable=SC2016 # the backticks are Markdown, not command substitution
{
    with_first_item span-continuation-reason "- [ ] $first_item "'`' '  Not applicable`'
    expect 'code span across line break carries no same-line reason (CodeRabbit 4759472853)' 1 "unchecked without a reason: $first_item" "$work/span-continuation-reason.md"
    with_first_item span-same-line-reason "- [ ] $first_item "'`not applicable`'
    expect 'same-line code span reason (CodeRabbit 4759472853)' 0 "ok (" "$work/span-same-line-reason.md"
    with_first_item punctuation-reason "- [ ] $first_item ..."
    expect 'punctuation-only reason refused (CodeRabbit 4759472853)' 1 "unchecked without a reason: $first_item" "$work/punctuation-reason.md"
}
with_first_item comment-crosses-line "- [ ] $first_item <!-- not applicable" '  -->'
expect 'comment across the line break hides the reason (Copilot 4760858636)' 1 "unchecked without a reason: $first_item" "$work/comment-crosses-line.md"
with_first_item one-line-comment "- [ ] $first_item <!-- not applicable -->"
expect 'reason inside a one-line comment (Copilot 4760858636)' 1 "unchecked without a reason: $first_item" "$work/one-line-comment.md"
with_first_item image-alt-reason "- [ ] $first_item ![not applicable](x.png)"
expect 'image alt text is no reason (rendered-text oracle)' 1 "unchecked without a reason: $first_item" "$work/image-alt-reason.md"
with_first_item inline-html-reason "- [ ] $first_item <details>not applicable</details>"
expect 'reason inside inline HTML (rendered-text oracle)' 1 "unchecked without a reason: $first_item" "$work/inline-html-reason.md"
with_first_item after-inline-html "- [ ] $first_item <!-- note --> not applicable"
expect 'reason after inline HTML is not read (rendered-text oracle)' 1 "unchecked without a reason: $first_item" "$work/after-inline-html.md"
with_first_item before-trailing-comment "- [ ] $first_item not applicable <!-- note -->"
expect 'reason before a trailing comment (rendered-text oracle)' 0 "ok (" "$work/before-trailing-comment.md"
expect_run 'rendered-text oracle: every accepted reason is visible' 0 "oracle ok:" "$md_python" -I "$HERE/pr_body_check_oracle_test.py"
{
    printf '%s\n' '## Description' '' 'Text <!-- a'
    sed -n '/^## Pre-Merge/,$p' "$work/good.md"
    printf '%s\n' '' '-->'
} >"$work/unclosed-inline-comment.md"
expect 'a heading ends a paragraph with an unclosed comment opener' 0 "ok (" "$work/unclosed-inline-comment.md"

expect_run 'no markdown-it-py' 2 "cannot run: markdown-it-py is not installed" \
    python3 -I -S "$check" --template "$template" --body-file "$work/good.md"

mkdir "$work/pin"
cp "$check" "$HERE/func_headers_check.py" "$work/pin/"
printf '%s\n' 'markdown-it-py==0.0.1' >"$work/pin/markdown-requirements.txt"
expect_run 'installed markdown-it-py differs from the pin' 2 "pins 0.0.1" \
    "$md_python" -I "$work/pin/pr_body_check.py" --template "$template" --body-file "$work/good.md"

mkdir "$work/nopin"
cp "$check" "$HERE/func_headers_check.py" "$work/nopin/"
printf '%s\n' 'mdurl==0.1.2' >"$work/nopin/markdown-requirements.txt"
expect_run 'requirements without a markdown-it-py pin' 2 "pins no markdown-it-py version" \
    "$md_python" -I "$work/nopin/pr_body_check.py" --template "$template" --body-file "$work/good.md"

expect_run 'markdown_venv.sh without a DIR' 2 "usage: markdown_venv.sh DIR" \
    bash "$HERE/markdown_venv.sh"

policy=$HERE/../../.github/workflows/commit-policy.yml
# job NAME [FILE]: one job of a workflow, from its key line to the next job key or the end.
job() {
    awk -v key="  $1:" '$0 == key { on = 1; print; next } on && /^  [a-z_-]+:$/ { exit } on' "${2:-$policy}"
}
# step JOB NAME: one step of a job without comment lines; a key behind a comment still belongs to it.
step() {
    job "$1" | awk -v name="      - name: $2" \
        '/^ *#/ { next } $0 == name { on = 1; print; next } /^      - / { on = 0 } on'
}
# job_keys NAME: the job without its steps and comment lines, keys after the steps included.
job_keys() {
    job "$1" | awk '/^ *(#|$)/ { next } /^    [^ ]/ { skip = 0 } !skip; /^    steps:$/ { skip = 1 }'
}
read_step='Read the current pull request description'
body_step='Check the pull request description against the template'
scope_step='Check that the description names every changed file'
venv_step='markdown-it-py for the description parser (pinned by hash)'

# wired NAME CMD...: CMD must succeed.
wired() {
    local name=$1
    shift
    if "$@"; then
        echo "ok   wiring: $name"
    else
        echo "FAIL wiring: $name"
        failed=1
    fi
}
# same_step JOB NAME: the step must equal standard input, so a dropped command, an added condition,
# continue-on-error or a masked exit status fails.
same_step() { diff -u - <(step "$1" "$2"); }

# A job larger than a pipe holds, with the wanted step first: step must read it to its end, or job dies of
# a broken pipe.
long_job() {
    local i policy=$work/long.yml
    {
        printf '  long:\n    steps:\n      - name: first\n        run: true\n'
        for ((i = 0; i < 4000; i++)); do printf '      - name: later step number %s\n        run: true\n' "$i"; done
    } >"$policy"
    step long first >"$work/long-step"
}
wired 'a step at the start of a long job' long_job
wired 'hooks-verify runs these cases' \
    grep -qE '^\s+bash tools/ci/pr_body_check_test.sh$' "$HERE/../../Makefile"
wired 'trigger types' \
    grep -qxF '    types: [opened, edited, reopened, synchronize, ready_for_review]' "$policy"
# same_keys JOB: the job keys must equal standard input, so continue-on-error, a wider permission, a
# default shell or a changed condition fails.
same_keys() { diff -u - <(job_keys "$1"); }
wired 'workflow keys: no default shell or other key' \
    [ "$(grep -E '^[^ #]' "$policy" | tr '\n' ' ')" = 'name: Commit policy on: permissions: jobs: ' ]
wired 'workflow permissions' [ "$(sed -n '/^permissions:/,/^$/p' "$policy")" = 'permissions:
  contents: read' ]
wired 'commits job keys' same_keys commits <<'EOF'
  commits:
    name: Commit messages (Conventional Commits + DCO)
    if: ${{ !contains(github.workflow_ref, '/.github/workflows/commit-policy.yml@') }}
    runs-on: ubuntu-26.04
    timeout-minutes: 5
    permissions:
      contents: read
      pull-requests: read # one step reads the current description
    steps:
EOF
wired 'description job keys' same_keys description <<'EOF'
  description:
    name: Pull request description
    if: ${{ contains(github.workflow_ref, '/.github/workflows/commit-policy.yml@') && !github.event.pull_request.draft && !(github.event.pull_request.head.repo.full_name == github.repository && contains(fromJSON('["renovate[bot]","snatcharr-release[bot]","dependabot[bot]"]'), github.event.pull_request.user.login) && !startsWith(github.head_ref, 'bot/')) }}
    runs-on: ubuntu-26.04
    timeout-minutes: 5
    steps:
EOF
grants=$(job commits "$HERE/../../.github/workflows/ci.yml" | sed -n '/^    permissions:$/,/^    uses:/p')
wired 'ci.yml grants the commits job that read and nothing wider' [ "$grants" = '    permissions:
      contents: read
      pull-requests: read
    uses: ./.github/workflows/commit-policy.yml' ]
for name in commits description; do
    wired "$name job: pinned parser" same_step "$name" "$venv_step" <<'EOF'
      - name: markdown-it-py for the description parser (pinned by hash)
        run: bash tools/ci/markdown_venv.sh "$RUNNER_TEMP/markdown"
EOF
done
wired 'commits job: runs these cases' same_step commits 'Check the description checker against its cases' <<'EOF'
      - name: Check the description checker against its cases
        run: MARKDOWN_PYTHON_BIN="$RUNNER_TEMP/markdown/bin/python" bash tools/ci/pr_body_check_test.sh
EOF
wired 'commits job: current description' same_step commits "$read_step" <<'EOF'
      - name: Read the current pull request description
        if: ${{ github.event_name == 'pull_request' && (github.event.pull_request.user.type != 'Bot' || !(github.event.pull_request.head.repo.full_name == github.repository && contains(fromJSON('["renovate[bot]","snatcharr-release[bot]","dependabot[bot]"]'), github.event.pull_request.user.login) && !startsWith(github.head_ref, 'bot/'))) }}
        env:
          GH_TOKEN: ${{ github.token }}
          NUMBER: ${{ github.event.pull_request.number }}
        run: |
          timeout 60 gh api "repos/$GITHUB_REPOSITORY/pulls/$NUMBER" --jq '.body // ""' > "$RUNNER_TEMP/body.md"
EOF
# same_automation: the read step and the scope step carry the same non-empty automation condition.
same_automation() {
    local read_auto scope_auto
    read_auto=$(step commits "$read_step" | sed -n "s/^        if: \${{ github\.event_name == 'pull_request' && (github\.event\.pull_request\.user\.type != 'Bot' || !(\(.*\))) }}$/\1/p")
    scope_auto=$(step commits "$scope_step" | sed -n "s/^        if: \${{ github\.event_name == 'pull_request' && !(\(.*\)) }}$/\1/p")
    [ -n "$scope_auto" ] && [ "$read_auto" = "$scope_auto" ]
}
wired 'commits job: read and scope steps share the automation condition' same_automation
# A second read could see a later revision, so that no single one passed both checks.
wired 'commits job: one read of the description for both checks' \
    [ "$(job commits | grep -c -e 'gh api' -e 'pull_request\.body')" = 1 ]
wired 'commits job: the read comes before both checks' \
    [ "$(job commits | grep -xF -e "      - name: $read_step" -e "      - name: $body_step" -e "      - name: $scope_step" | sed -n 1p)" = "      - name: $read_step" ]
wired 'commits job: base template' same_step commits "$body_step" <<'EOF'
      - name: Check the pull request description against the template
        if: github.event_name == 'pull_request' && github.event.pull_request.user.type != 'Bot'
        env:
          BASE: ${{ github.event.pull_request.base.sha }}
        run: |
          git show "$BASE:.github/pull_request_template.md" > "$RUNNER_TEMP/template.md"
          "$RUNNER_TEMP/markdown/bin/python" -I tools/ci/pr_body_check.py --body-file "$RUNNER_TEMP/body.md" --template "$RUNNER_TEMP/template.md"
EOF
wired 'description job: event description, base template' same_step description "$body_step" <<'EOF'
      - name: Check the pull request description against the template
        if: github.event.pull_request.user.type != 'Bot'
        env:
          BODY: ${{ github.event.pull_request.body }}
          BASE: ${{ github.event.pull_request.base.sha }}
        run: |
          printf '%s\n' "$BODY" > "$RUNNER_TEMP/body.md"
          git show "$BASE:.github/pull_request_template.md" > "$RUNNER_TEMP/template.md"
          "$RUNNER_TEMP/markdown/bin/python" -I tools/ci/pr_body_check.py --body-file "$RUNNER_TEMP/body.md" --template "$RUNNER_TEMP/template.md"
EOF

# Run the commits job's read and check as the runner does (bash -e), with gh and git replaced by stubs that
# accept only the expected request: gh prints $BODY_FILE or fails, git prints the real template.
stubs=$work/stubs
mkdir -p "$stubs" "$work/runner/markdown/bin"
cat >"$stubs/gh" <<'EOF'
#!/bin/sh
[ "$*" = 'api repos/o/r/pulls/7 --jq .body // ""' ] || { echo "unexpected gh call: $*" >&2; exit 9; }
[ -n "$BODY_FILE" ] || { echo 'gh: Not Found (HTTP 404)' >&2; exit 1; }
cat "$BODY_FILE"
EOF
cat >"$stubs/git" <<'EOF'
#!/bin/sh
[ "$*" = 'show base1:.github/pull_request_template.md' ] || { echo "unexpected git call: $*" >&2; exit 9; }
cat .github/pull_request_template.md
EOF
printf '#!/bin/sh\nexec "%s" "$@"\n' "$md_python" >"$work/runner/markdown/bin/python"
chmod +x "$stubs/gh" "$stubs/git" "$work/runner/markdown/bin/python"
for name in "$read_step" "$body_step"; do
    step commits "$name" | sed -n '/^        run: |$/,$p' | sed -e 1d -e 's/^          //'
done >"$work/step.sh"
# run_step BODY_FILE: both steps with that current description; an empty name is a failed read.
run_step() {
    (cd "$HERE/../.." && env PATH="$stubs:$PATH" BODY_FILE="$1" GITHUB_REPOSITORY=o/r NUMBER=7 \
        BASE=base1 RUNNER_TEMP="$work/runner" bash -e "$work/step.sh")
}
printf '%s\n' 'No template here.' >"$work/step-bad.md"
expect_run 'commits job step: bad description' 1 'missing section' run_step "$work/step-bad.md"
expect_run 'commits job step: rerun after the correction' 0 'ok (' run_step "$work/good.md"
expect_run 'commits job step: failed read' 1 'HTTP 404' run_step ''

if [ "$failed" -ne 0 ]; then
    exit 1
fi
echo "pr_body_check: all cases passed"
