#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Cases for pr_scope_check.py: each writes one pull request description and one list of changed
# paths into a throwaway directory, runs the check against the real .codacy.yml, and compares the
# exit status and the output. Cases 1 to 3 use the changed files of PRs 1293
# and 1267 with short descriptions that leave out the same files as the real ones did.
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
check=$HERE/pr_scope_check.py
config=$HERE/../../.codacy.yml
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
failed=0

# Use PYTHON_BIN when set, else the cached venv under .cache/scope-venv, building or refreshing it
# when PyYAML or the pinned markdown-it-py is missing.
venv_dir="$(cd "$HERE/../.." && pwd)/.cache/scope-venv"
# usable PYTHON: it runs what the check imports, at the pinned markdown-it-py version.
usable() {
    "$1" -I -c 'import sys; sys.path.insert(0, sys.argv[1]); import yaml, pr_body_check; pr_body_check.load_parser()' "$HERE" >/dev/null 2>&1
}
if [ -z "${PYTHON_BIN:-}" ]; then
    PYTHON_BIN=$venv_dir/bin/python
    if ! usable "$PYTHON_BIN"; then
        bash "$HERE/markdown_venv.sh" "$venv_dir"
        bash "$HERE/pyyaml_venv.sh" "$venv_dir"
    fi
fi

# verdict NAME WANT_STATUS WANT_TEXT STATUS OUTPUT: compare one finished run with what it must be.
verdict() {
    if [ "$4" -ne "$2" ] || ! grep -qF -- "$3" <<<"$5"; then
        echo "FAIL $1: status $4 (want $2), output: $5"
        failed=1
    else
        echo "ok   $1"
    fi
}

# expect NAME WANT_STATUS WANT_TEXT BODYFILE PATHSFILE [CONFIG]: run the check (against CONFIG
# instead of the real .codacy.yml when given) and compare status and output.
expect() {
    local name=$1 want=$2 text=$3 body=$4 paths=$5 out status
    local args=(--body-file "$body" --paths-file "$paths" --config "${6:-$config}")
    set +e
    out=$("$PYTHON_BIN" -I "$check" "${args[@]}" 2>&1)
    status=$?
    set -e
    verdict "$name" "$want" "$text" "$status" "$out"
}

# body FILE LINE...: a description with a Description heading and the given lines.
body() {
    local file=$1
    shift
    printf '%s\n' '## Description' '' "$@" >"$file"
}

# paths FILE PATH...: the changed paths as git diff -z writes them, each ended by NUL.
paths() {
    local file=$1
    shift
    printf '%s\0' "$@" >"$file"
}

paths "$work/1293.txt" api/internal/policies/service.go api/internal/snatch/memory.go \
    api/internal/snatch/runs.go api/internal/snatch/runs_integration_test.go \
    api/internal/workergrpc/complete_holder_integration_test.go \
    api/internal/workergrpc/contact_integration_test.go api/internal/workergrpc/server.go
body "$work/1293.md" "The completion handler in \`api/internal/workergrpc/server.go\` now records the holder." \
    "\`api/internal/snatch/runs.go\` gains the lookup it calls." \
    "Tests: \`api/internal/workergrpc/contact_integration_test.go\` and \`api/internal/workergrpc/complete_holder_integration_test.go\`." \
    '' 'Closes #1289'
expect "PR 1293 replay: policies/service.go unnamed" 1 "not named in the description: api/internal/policies/service.go" "$work/1293.md" "$work/1293.txt"
expect "PR 1293 replay: snatch/memory.go unnamed" 1 "not named in the description: api/internal/snatch/memory.go" "$work/1293.md" "$work/1293.txt"

paths "$work/1267.txt" docs/deployment.md worker/crates/snatch-worker/src/backoff.rs \
    worker/crates/snatch-worker/src/executor.rs worker/crates/snatch-worker/src/logship.rs \
    worker/crates/snatch-worker/src/main.rs worker/crates/snatch-worker/src/resend.rs
body "$work/1267.md" "Retries go through \`resend::once_more\` with \`crate::backoff::jitter\`." \
    "Callers in \`executor.rs\` and \`logship.rs\`; operator notes in \`docs/deployment.md\`." \
    "New: \`worker/crates/snatch-worker/src/backoff.rs\`, \`worker/crates/snatch-worker/src/resend.rs\`." \
    '' 'Closes #1251'
expect "PR 1267 replay: main.rs unnamed" 1 "not named in the description: worker/crates/snatch-worker/src/main.rs" "$work/1267.md" "$work/1267.txt"

cp "$work/1293.md" "$work/1293-named.md"
printf '%s\n' "\`api/internal/policies/service.go\` and \`memory.go\` change because the holder lookup needs the policy row." >>"$work/1293-named.md"
expect "every changed path named with a reason" 0 "ok (7 changed paths" "$work/1293-named.md" "$work/1293.txt"

body "$work/dir.md" "The whole of \`worker/crates/snatch-worker/src/\` moves to the new retry helper." "Notes: \`docs/deployment.md\`."
expect "parent directory written with a trailing slash" 0 "ok (6 changed paths" "$work/dir.md" "$work/1267.txt"

body "$work/dir-noslash.md" 'The whole of worker/crates/snatch-worker/src moves to the new retry helper.' "Notes: \`docs/deployment.md\`."
expect "parent directory without the trailing slash" 1 "not named" "$work/dir-noslash.md" "$work/1267.txt"

paths "$work/gen.txt" api/internal/build/oas/oas_server_gen.go web/src/lib/api/schema.d.ts
body "$work/plain.md" 'Regenerated from the OpenAPI document.'
expect "generated outputs exempt" 0 "ok (2 changed paths" "$work/plain.md" "$work/gen.txt"

paths "$work/beside.txt" api/internal/snatch/runs.go api/internal/snatch/runs_integration_test.go
body "$work/runs.md" "Fixes the lookup in \`runs.go\`."
expect "test file beside a named file" 0 "ok (2 changed paths" "$work/runs.md" "$work/beside.txt"

paths "$work/elsewhere.txt" api/internal/snatch/runs.go api/internal/store/storetest/storetest_test.go
expect "test file in another directory, unnamed" 1 "not named in the description: api/internal/store/storetest/storetest_test.go" "$work/runs.md" "$work/elsewhere.txt"

paths "$work/server.txt" api/internal/workergrpc/server.go
body "$work/comment.md" 'Fixes the handler.' '<!-- api/internal/workergrpc/server.go -->'
expect "name only inside an HTML comment" 1 "not named" "$work/comment.md" "$work/server.txt"

body "$work/bot.md" 'Fixes the handler.' '' '## Summary by CodeRabbit' '' "- \`api/internal/workergrpc/server.go\`: holder recorded"
expect "name only inside a trailing bot section" 1 "not named" "$work/bot.md" "$work/server.txt"

body "$work/lookalike.md" "Fixes the handler in \`xserver.go\`."
expect "look-alike file name" 1 "not named" "$work/lookalike.md" "$work/server.txt"
for root in ./ /; do
    body "$work/root.md" "Fixes the handler in ${root}api/internal/workergrpc/server.go."
    expect "full path with a leading $root" 0 "ok (1 changed paths" "$work/root.md" "$work/server.txt"
    body "$work/root.md" "Everything in ${root}api/internal/ changes."
    expect "parent directory with a leading $root" 0 "ok (1 changed paths" "$work/root.md" "$work/server.txt"
    body "$work/root.md" "Fixes the handler in ${root}server.go."
    expect "a file of that name in the repository root, ${root}server.go" 1 "not named" "$work/root.md" "$work/server.txt"
done
body "$work/tail.md" "Fixes the handler in \`workergrpc/server.go\`."
expect "end of the path from a directory name on" 0 "ok (1 changed paths" "$work/tail.md" "$work/server.txt"
for other in api/internal/other/server.go web/api/internal/workergrpc/server.go ../server.go; do
    body "$work/other.md" "Fixes the handler in \`$other\`."
    expect "same file name in another path: $other" 1 "not named" "$work/other.md" "$work/server.txt"
done
body "$work/taildir.md" "Only the SPA client in \`web/src/lib/api/\` changes."
expect "top directory as the end of another directory" 1 "not named" "$work/taildir.md" "$work/server.txt"
body "$work/topdir.md" "Everything in api/ and ./docs/ changes."
expect "top directory named by itself" 0 "ok (1 changed paths" "$work/topdir.md" "$work/server.txt"
# A path below a directory names that one path, whatever character its next part starts with.
# shellcheck disable=SC2016 # literal characters of a path or of Markdown, nothing to expand
for deeper in '+page.svelte' '(app)/x.svelte' '[id]/x.svelte' '@x.ts' '{a,b}.ts' '$x.ts' '~x.ts' '#x.ts' '.x.ts' 'x y.ts'; do
    body "$work/deeper.md" "Only \`api/internal/workergrpc/$deeper\` changes."
    expect "code span below the directory: $deeper" 1 "not named" "$work/deeper.md" "$work/server.txt"
done
# shellcheck disable=SC2016 # literal characters of a path or of Markdown, nothing to expand
for deeper in '+page.svelte' '(app)/x.svelte' '[id]/x.svelte' '@x.ts' '{a,b}.ts' '`x`.ts' '<b>x</b>.ts'; do
    body "$work/deeper.md" "Only api/internal/workergrpc/$deeper changes."
    expect "plain text below the directory: $deeper" 1 "not named" "$work/deeper.md" "$work/server.txt"
done
# A leading bracket can be part of a route path or a mark around it.
for route in '(app)/+page.svelte' '[id]/+page.svelte'; do
    paths "$work/route.txt" "web/src/routes/$route"
    for text in "$route" "($route)" "\"$route\"" "\`$route\`"; do
        body "$work/route.md" "Changes $text, as asked."
        expect "route named as $text" 0 "ok (1 changed paths" "$work/route.md" "$work/route.txt"
    done
done
body "$work/aftercode.md" "Only \`web\`/api/internal/workergrpc/server.go changes."
expect "path that starts with a code span" 1 "not named" "$work/aftercode.md" "$work/server.txt"
# shellcheck disable=SC2016 # literal characters of a path or of Markdown, nothing to expand
for all in 'api/**' '`api/internal/**`' '(api/)' '**api/**'; do
    body "$work/all.md" "Everything in $all changes."
    expect "whole directory written as $all" 0 "ok (1 changed paths" "$work/all.md" "$work/server.txt"
done
for longer in server.go/handler server.go/ server.go.bak server.go.d/x server.go-old server.gob; do
    body "$work/longer.md" "Fixes the handler in \`$longer\`."
    expect "longer name $longer" 1 "not named" "$work/longer.md" "$work/server.txt"
done
for ending in '.' ', then more.' '; done' ')' '...' ':12' ':12-20).' '#L12-L20' "'s case" '<br>and more'; do
    body "$work/ending.md" "Fixes the handler in server.go$ending"
    expect "complete name before '$ending'" 0 "ok (1 changed paths" "$work/ending.md" "$work/server.txt"
done

for quoted in '"server.go"' '(server.go)' '<b>server.go</b>' '[server.go](https://example.invalid)' '**server.go**' '„server.go“'; do
    body "$work/quoted.md" "Fixes the handler in $quoted."
    expect "complete name in $quoted" 0 "ok (1 changed paths" "$work/quoted.md" "$work/server.txt"
done

body "$work/wrap.md" 'Fixes the handler in' 'server.go' 'only.'
expect "name on a line of its own" 0 "ok (1 changed paths" "$work/wrap.md" "$work/server.txt"
paths "$work/bracket.txt" 'docs/notes (old)'
# shellcheck disable=SC2016 # the backticks are Markdown, not command substitution
body "$work/bracket.md" 'Drops `docs/notes (old)`.'
expect "a closing bracket is part of the name" 0 "ok (1 changed paths" "$work/bracket.md" "$work/bracket.txt"

# The path itself can end with a mark that also closes a phrase or a sentence.
paths "$work/closing.txt" 'docs/(old)'
for ending in '' '.' '),' ':12.' "'s case"; do
    body "$work/closing.md" "Drops docs/(old)$ending"
    expect "docs/(old) before '$ending'" 0 "ok (1 changed paths" "$work/closing.md" "$work/closing.txt"
done
body "$work/closing.md" 'Drops docs/(old.'
expect "a missing closing bracket is not added" 1 "not named" "$work/closing.md" "$work/closing.txt"
body "$work/closing.md" 'Drops docs/(old)........'
expect "eight marks after the name" 0 "ok (1 changed paths" "$work/closing.md" "$work/closing.txt"
body "$work/closing.md" 'Drops docs/(old).........'
expect "nine marks after the name" 1 "not named" "$work/closing.md" "$work/closing.txt"

body "$work/details.md" '<details>' "The handler in server.go changes." '</details>'
expect "name in the text of an HTML block" 0 "ok (1 changed paths" "$work/details.md" "$work/server.txt"
# shellcheck disable=SC2016 # the backticks are Markdown, not command substitution
body "$work/fence.md" '```' 'server.go' '```'
expect "name in a code block" 0 "ok (1 changed paths" "$work/fence.md" "$work/server.txt"
body "$work/spancomment.md" "The \`<!--\` in server.go changes, \`-->\` stays."
expect "comment markers in code spans hide nothing" 0 "ok (1 changed paths" "$work/spancomment.md" "$work/server.txt"
body "$work/inlinecomment.md" 'Fixes the handler <!-- server.go --> only.'
expect "name only inside an inline comment" 1 "not named" "$work/inlinecomment.md" "$work/server.txt"

body "$work/alt.md" 'Fixes the handler. ![api/internal/workergrpc/server.go](x.png)'
expect "name only in an image's alt text" 1 "not named" "$work/alt.md" "$work/server.txt"
body "$work/afterimage.md" 'See ![a drawing](x.png) for server.go.'
expect "name beside an image" 0 "ok (1 changed paths" "$work/afterimage.md" "$work/server.txt"

# An image is no text, so a name ends where it stands.
for text in 'server.go![a drawing](x.png)' '![a drawing](x.png)server.go' 'api/internal/![a drawing](x.png)'; do
    body "$work/touching.md" "Fixes $text here."
    expect "name that touches an image: $text" 0 "ok (1 changed paths" "$work/touching.md" "$work/server.txt"
done
body "$work/touching.md" 'Fixes xserver![a drawing](x.png).go and x![a drawing](x.png)/server.go.'
expect "an image does not join two parts to a name" 1 "not named" "$work/touching.md" "$work/server.txt"

# A tag that shows a break ends a name, so two table cells or list entries are never one name.
for text in '<table><tr><td>server</td><td>.go</td></tr></table>' '<ul><li>server</li><li>.go</li></ul>' \
    '<div>server</div><div>.go</div>' '<p>server<img src="x.png">.go</p>' 'Fixes <div>server</div><div>.go</div>'; do
    body "$work/cells.md" "$text"
    expect "a tag does not join two parts to a name: $text" 1 "not named" "$work/cells.md" "$work/server.txt"
done
for text in '<table><tr><td>server.go</td><td>handler</td></tr></table>' '<ul><li>handler</li><li>server.go</li></ul>' \
    '<div>server<b>.go</b></div>' '<div><CODE>server</CODE>.go</div>' '<div>server<!-- x -->.go</div>' 'Fixes server<EM>.go</EM>.'; do
    body "$work/cells.md" "$text"
    expect "name in HTML as the reader sees it: $text" 0 "ok (1 changed paths" "$work/cells.md" "$work/server.txt"
done
# A placeholder in a path is no break: it frees neither the directory before it nor the name after it.
paths "$work/deep.txt" api/internal/workergrpc/server.go
for text in 'Adds api/internal/<pkg>/handler.go per package.' 'See api/<name>.go.' 'See api/<x-y>.go.' 'See old_<name>server.go.' \
    '<div>api/<pkg>/handler.go</div>' 'See api/<table>/handler.go.' '<div>api/<b></b><TABLE>/handler.go</div>' \
    'See old_<font color="red">server.go</font>.'; do
    body "$work/holder.md" "$text"
    expect "a placeholder names nothing: $text" 1 "not named" "$work/holder.md" "$work/deep.txt"
done
for text in '<table><tr><td>api/</td><td>x</td></tr></table>' 'Moves api/<br>and docs/.' '<ul><li>x<li>server.go<li>y</ul>' \
    '<p><time>server</time>.go</p>'; do
    body "$work/holder.md" "$text"
    expect "a name beside a break counts: $text" 0 "ok (1 changed paths" "$work/holder.md" "$work/deep.txt"
done
paths "$work/makefile.txt" Makefile
for text in '<div>api/<table>/Makefile.</div>' 'See api/<table>/Makefile.' '<div>api/<table><b>/Makefile</b></div>'; do
    body "$work/holder.md" "$text"
    expect "a placeholder names no root file: $text" 1 "not named" "$work/holder.md" "$work/makefile.txt"
done
for text in '<div>docs/<li>Makefile</li></div>' 'See /Makefile.' '<table><tr><td>/Makefile</td></tr></table>'; do
    body "$work/holder.md" "$text"
    expect "a root file beside a break counts: $text" 0 "ok (1 changed paths" "$work/holder.md" "$work/makefile.txt"
done
# shellcheck disable=SC2016 # the backticks are Markdown, not command substitution
body "$work/holder.md" 'See `x`' '/Makefile changed.'
expect "a root file on the line after a code span counts" 0 "ok (1 changed paths" "$work/holder.md" "$work/makefile.txt"
# A literal SLASH_TAG (U+FDD0) in the description is replaced by GAP, so it neither frees nor hides /Makefile.
slash_tag=$(printf '\xef\xb7\x90')
for tail in '/Makefile:1:not named' '(/Makefile):1:not named' ' /Makefile:0:ok (1 changed paths'; do
    IFS=: read -r suffix want text <<<"$tail"
    body "$work/holder.md" "See ${slash_tag}${suffix}."
    expect "literal U+FDD0 before '$suffix' in a paragraph" "$want" "$text" "$work/holder.md" "$work/makefile.txt"
    body "$work/holder.md" '```' "${slash_tag}${suffix}" '```'
    expect "literal U+FDD0 before '$suffix' in a fenced block" "$want" "$text" "$work/holder.md" "$work/makefile.txt"
    body "$work/holder.md" "<div>${slash_tag}${suffix}</div>"
    expect "literal U+FDD0 before '$suffix' in an HTML block" "$want" "$text" "$work/holder.md" "$work/makefile.txt"
done

# A test file is covered by a changed, non-exempt, named file beside it and by nothing else.
paths "$work/pytest.txt" tools/ci/status.py tools/ci/status_test.py
body "$work/pytest.md" "Fixes \`status.py\`."
expect "_test.py beside a named changed file" 0 "ok (2 changed paths" "$work/pytest.md" "$work/pytest.txt"
expect "_test.py beside an unnamed changed file is found too" 1 "2 changed path(s)" "$work/plain.md" "$work/pytest.txt"
# Every form of test file is covered by the named file beside it, and covers no other file itself.
for test in a_test.go a_test.py a_test.sh a.test.ts a.spec.ts test_a.py; do
    paths "$work/forms.txt" "pkg/impl.x" "pkg/$test"
    body "$work/forms.md" "Fixes \`impl.x\`."
    expect "$test beside a named file" 0 "ok (2 changed paths" "$work/forms.md" "$work/forms.txt"
    paths "$work/forms.txt" "pkg/$test" pkg/other_test.go
    body "$work/forms.md" "Extends \`$test\`."
    expect "a named $test covers no test beside it" 1 "not named in the description: pkg/other_test.go" "$work/forms.md" "$work/forms.txt"
done
for dir in testdata tests; do
    paths "$work/forms.txt" "pkg/$dir/run.x" "pkg/$dir/case_test.go"
    body "$work/forms.md" "Extends \`run.x\`."
    expect "a named file under $dir covers no file beside it" 1 "not named in the description: pkg/$dir/case_test.go" "$work/forms.md" "$work/forms.txt"
done
paths "$work/lonetest.txt" tools/ci/status_test.py
expect "test beside a named file the pull request does not change" 1 "not named in the description: tools/ci/status_test.py" "$work/pytest.md" "$work/lonetest.txt"
paths "$work/exemptbeside.txt" web/src/lib/api/schema.d.ts web/src/lib/api/client.test.ts
body "$work/exemptbeside.md" "Regenerates \`schema.d.ts\`."
expect "test beside a named exempt file" 1 "not named in the description: web/src/lib/api/client.test.ts" "$work/exemptbeside.md" "$work/exemptbeside.txt"

# Paths come from a real git diff -z, so a name git would quote stays as it is.
repo=$work/repo
odd_names=("docs/über.md" 'docs/a "quoted" name.md' $'docs/two\nlines.md' 'docs/trail.md ')
git init -q "$repo"
# git_c ARG...: git in the scratch repository with its own identity, unsigned and without hooks.
git_c() { git -C "$repo" -c user.name=t -c user.email=t@example.invalid -c commit.gpgsign=false -c core.hooksPath=/dev/null "$@"; }
git_c commit -q --allow-empty -m base
mkdir "$repo/docs"
for name in "${odd_names[@]}"; do
    printf 'x\n' >"$repo/$name"
done
git_c add -A
git_c commit -q -m change
git_c diff -z --name-only HEAD~1...HEAD >"$work/odd.txt"
# shellcheck disable=SC2016 # the backticks are Markdown, not command substitution
body "$work/odd.md" 'Notes in docs/über.md, `docs/a "quoted" name.md` and `docs/trail.md `.'
expect "quoted and non-ASCII names: only the unnamed one is found, on one line" 1 "not named in the description: 'docs/two\nlines.md'" "$work/odd.md" "$work/odd.txt"
expect "quoted and non-ASCII names: one finding" 1 "1 changed path(s)" "$work/odd.md" "$work/odd.txt"
body "$work/odddir.md" "Everything in \`docs/\`."
expect "a directory names every odd path below it" 0 "ok (4 changed paths" "$work/odddir.md" "$work/odd.txt"
paths "$work/trail.txt" 'docs/trail.md '
body "$work/trail.md" 'Notes in docs/trail.md, no space after it.'
expect "a trailing space is part of the name" 1 "not named" "$work/trail.md" "$work/trail.txt"
printf '%s\n' api/internal/workergrpc/server.go >"$work/lines.txt"
expect "newline-separated paths refused" 2 "does not end with NUL" "$work/plain.md" "$work/lines.txt"

: >"$work/empty.txt"
expect "no changed path" 0 "ok (0 changed paths" "$work/plain.md" "$work/empty.txt"

# A Python without PyYAML must end with 2 like every other check that cannot run, not with 1.
set +e
out=$("$PYTHON_BIN" -I -c 'import runpy, sys
sys.modules["yaml"] = None
sys.argv = sys.argv[1:]
runpy.run_path(sys.argv[0], run_name="__main__")' "$check" --body-file "$work/plain.md" --paths-file "$work/server.txt" --config "$config" 2>&1)
status=$?
set -e
verdict "Python without PyYAML" 2 "cannot run" "$status" "$out"
expect "missing paths file" 2 "cannot run" "$work/plain.md" "$work/absent.txt"

# Boundary: MAX_PATHS (2000) applies after exempt paths are removed; MAX_LISTED (100000) bounds the raw list.
seq -f 'bulk/f%g.txt' 1 2000 | tr '\n' '\0' >"$work/2000.txt"
seq -f 'bulk/f%g.txt' 1 2001 | tr '\n' '\0' >"$work/2001.txt"
{
    seq -f 'api/internal/build/f%g.go' 1 2001
    printf 'bulk/f1.txt\n'
} | tr '\n' '\0' >"$work/2001-exempt.txt"
{
    seq -f 'bulk/f%g.txt' 1 2000
    printf 'api/internal/build/f1.go\n'
} | tr '\n' '\0' >"$work/2000-and-exempt.txt"
seq -f 'api/internal/build/f%.0f.go' 1 100001 | tr '\n' '\0' >"$work/100001.txt"
body "$work/bulk.md" "Every file under \`bulk/\` changes."
expect "exactly 2000 changed paths" 0 "ok (2000 changed paths" "$work/bulk.md" "$work/2000.txt"
expect "2001 changed paths" 2 "2001 non-exempt changed paths, more than 2000" "$work/bulk.md" "$work/2001.txt"
expect "2001 exempt paths and 1 named path" 0 "ok (2002 changed paths" "$work/bulk.md" "$work/2001-exempt.txt"
expect "2000 named paths and 1 exempt path" 0 "ok (2001 changed paths" "$work/bulk.md" "$work/2000-and-exempt.txt"
expect "100001 listed paths" 2 "lists 100001 paths, more than 100000" "$work/bulk.md" "$work/100001.txt"

# A Codacy configuration without a usable exclude_paths list fails closed.
printf '%s\n' 'exclude_paths:' '  - a/**' 'exclude_paths:' '  - b/**' >"$work/dup.yml"
printf '%s\n' 'exclude_paths: api/**' >"$work/str.yml"
printf '%s\n' 'exclude_paths: [1, 2]' >"$work/int.yml"
printf '%s\n' 'exclude_paths: [' >"$work/broken.yml"
expect "configuration file missing" 2 "cannot read" "$work/plain.md" "$work/server.txt" "$work/absent.yml"
expect "configuration with a duplicate key" 2 "duplicate key 'exclude_paths'" "$work/plain.md" "$work/server.txt" "$work/dup.yml"
expect "exclude_paths not a list" 2 "has no exclude_paths list of strings" "$work/plain.md" "$work/server.txt" "$work/str.yml"
expect "exclude_paths entries not strings" 2 "has no exclude_paths list of strings" "$work/plain.md" "$work/server.txt" "$work/int.yml"
expect "configuration that is no YAML" 2 "cannot read" "$work/plain.md" "$work/server.txt" "$work/broken.yml"

printf '%s\n' '? [a, b]' ': 1' 'exclude_paths:' '  - gen/**' >"$work/listkey.yml"
expect "configuration with a list as a key" 2 "unhashable key" "$work/plain.md" "$work/server.txt" "$work/listkey.yml"

# covered() reads exact paths and dir/** only, so any other pattern stops the check.
for pattern in '**/*.go' 'api/*.go' 'api/**/gen' '!api/**' 'web/[id].ts' '/**' ''; do
    printf 'exclude_paths:\n  - "%s"\n' "$pattern" >"$work/glob.yml"
    expect "unsupported exclude_paths entry '$pattern'" 2 "is neither an exact path nor dir/**" "$work/plain.md" "$work/server.txt" "$work/glob.yml"
done
printf '%s\n' 'exclude_paths:' '  - api/internal/workergrpc/**' >"$work/supported.yml"
expect "supported dir/** entry exempts" 0 "ok (1 changed paths" "$work/plain.md" "$work/server.txt" "$work/supported.yml"

policy=$HERE/../../.github/workflows/commit-policy.yml
# job NAME: one job of the policy workflow, from its key line to the next job key or the end.
job() {
    awk -v key="  $1:" '$0 == key { on = 1; print; next } on && /^  [a-z_-]+:$/ { exit } on' "$policy"
}
# step JOB NAME: one step of a job without comment lines.
step() {
    job "$1" | awk -v name="      - name: $2" \
        '/^ *#/ { next } $0 == name { on = 1; print; next } on && /^      - / { exit } on'
}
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
# same_step JOB NAME: the step must equal standard input, so a dropped command or option, an added
# condition or a masked exit status fails.
same_step() { diff -u - <(step "$1" "$2"); }
scope_step='Check that the description names every changed file'
# The pull requests whose description a tool writes from its own template.
automation="github.event.pull_request.head.repo.full_name == github.repository && contains(fromJSON('[\"renovate[bot]\",\"snatcharr-release[bot]\",\"dependabot[bot]\"]'), github.event.pull_request.user.login) && !startsWith(github.head_ref, 'bot/')"

wired 'hooks-verify runs these cases' \
    grep -qE '^\s+bash tools/ci/pr_scope_check_test.sh$' "$HERE/../../Makefile"
wired 'a description edit starts the workflow' \
    grep -qE '^    types: \[.*\bedited\b.*\]$' "$policy"
for name in commits description; do
    wired "$name job: PyYAML beside the parser" same_step "$name" 'PyYAML for the scope check (pinned by hash)' <<'EOF'
      - name: PyYAML for the scope check (pinned by hash)
        run: bash tools/ci/pyyaml_venv.sh "$RUNNER_TEMP/markdown"
EOF
done
wired 'commits job: runs these cases' same_step commits 'Check the scope checker against its cases' <<'EOF'
      - name: Check the scope checker against its cases
        run: PYTHON_BIN="$RUNNER_TEMP/markdown/bin/python" bash tools/ci/pr_scope_check_test.sh
EOF
wired 'commits job: the exception is named in the result' same_step commits 'Report the scope check exception' <<EOF
      - name: Report the scope check exception
        if: \${{ github.event_name == 'pull_request' && $automation }}
        env:
          LOGIN: \${{ github.event.pull_request.user.login }}
        run: |
          echo "::notice title=Changed-file scope not checked::\$LOGIN writes its description from its own template."
          echo "Changed-file scope not checked: \$LOGIN writes its description from its own template." >> "\$GITHUB_STEP_SUMMARY"
EOF
wired 'commits job: every other pull request, base exemptions, NUL paths' same_step commits "$scope_step" <<EOF
      - name: Check that the description names every changed file
        if: \${{ github.event_name == 'pull_request' && !($automation) }}
        env:
          BASE: \${{ github.event.pull_request.base.sha }}
          HEAD: \${{ github.event.pull_request.head.sha }}
        run: |
          git show "\$BASE:.codacy.yml" > "\$RUNNER_TEMP/scope-codacy.yml"
          git diff -z --no-renames --name-only "\$BASE...\$HEAD" > "\$RUNNER_TEMP/scope-paths"
          "\$RUNNER_TEMP/markdown/bin/python" -I tools/ci/pr_scope_check.py --body-file "\$RUNNER_TEMP/body.md" --paths-file "\$RUNNER_TEMP/scope-paths" --config "\$RUNNER_TEMP/scope-codacy.yml"
EOF
wired 'description job: event description, base exemptions, NUL paths' same_step description "$scope_step" <<'EOF'
      - name: Check that the description names every changed file
        env:
          BODY: ${{ github.event.pull_request.body }}
          BASE: ${{ github.event.pull_request.base.sha }}
          HEAD: ${{ github.event.pull_request.head.sha }}
        run: |
          printf '%s\n' "$BODY" > "$RUNNER_TEMP/scope-body.md"
          git show "$BASE:.codacy.yml" > "$RUNNER_TEMP/scope-codacy.yml"
          git diff -z --no-renames --name-only "$BASE...$HEAD" > "$RUNNER_TEMP/scope-paths"
          "$RUNNER_TEMP/markdown/bin/python" -I tools/ci/pr_scope_check.py --body-file "$RUNNER_TEMP/scope-body.md" --paths-file "$RUNNER_TEMP/scope-paths" --config "$RUNNER_TEMP/scope-codacy.yml"
EOF

# The condition of the job and of its two checks: only the pull requests whose description a tool
# writes skip the job, and any other bot account skips the template check alone.
wired 'description job: every other bot runs the scope check' \
    diff -u - <(job description | grep -E '^    if: ') <<EOF
    if: \${{ contains(github.workflow_ref, '/.github/workflows/commit-policy.yml@') && !github.event.pull_request.draft && !($automation) }}
EOF
wired 'description job: the template check is for people' \
    diff -u - <(step description 'Check the pull request description against the template' | grep -E '^        if: ') <<'EOF'
        if: github.event.pull_request.user.type != 'Bot'
EOF

# Run the description job's step as the runner does (bash -e) in a repository whose change adds a
# file and exempts it in its own .codacy.yml: only the base commit's list counts.
trust=$work/trust
runner=$work/runner
mkdir -p "$trust/tools/ci" "$trust/src" "$runner/markdown/bin"
cp "$HERE"/{pr_scope_check,pr_body_check,codacy_config,func_headers_check}.py "$HERE/markdown-requirements.txt" "$trust/tools/ci/"
printf '#!/bin/sh\nexec "%s" "$@"\n' "$PYTHON_BIN" >"$runner/markdown/bin/python"
chmod +x "$runner/markdown/bin/python"
git init -q "$trust"
repo=$trust
printf '%s\n' 'exclude_paths:' '  - gen/**' >"$trust/.codacy.yml"
mkdir "$trust/lib"
seq 1 40 >"$trust/lib/moved.go"
git_c add -A
git_c commit -q -m base
printf '%s\n' 'exclude_paths:' '  - gen/**' '  - src/**' >"$trust/.codacy.yml"
printf 'x\n' >"$trust/src/hidden.go"
mkdir "$trust/gen"
git_c mv lib/moved.go gen/moved.go
git_c add -A
git_c commit -q -m change
base=$(git_c rev-parse HEAD~1)
head=$(git_c rev-parse HEAD)
step description "$scope_step" | sed -n '/^        run: |$/,$p' | sed -e 1d -e 's/^          //' >"$work/step.sh"
# step_case NAME WANT_STATUS WANT_TEXT BODY: the step's status and output for the description BODY.
step_case() {
    local name=$1 want=$2 text=$3 out status=0
    out=$(cd "$trust" && env BODY="$4" BASE="$base" HEAD="$head" RUNNER_TEMP="$runner" bash -e "$work/step.sh" 2>&1) || status=$?
    if [ "$status" -ne "$want" ] || ! grep -qF -- "$text" <<<"$out"; then
        echo "FAIL $name: status $status (want $want), output: $out"
        failed=1
    else
        echo "ok   $name"
    fi
}
step_case "a pull request cannot exempt its own file" 1 "not named in the description: src/hidden.go" 'Extends .codacy.yml, drops lib/moved.go.'
step_case "a file moved to an exempt directory" 1 "not named in the description: lib/moved.go" 'Extends .codacy.yml for src/hidden.go.'
step_case "the edited description clears the finding" 0 "ok (4 changed paths" 'Extends .codacy.yml for src/hidden.go, moves lib/moved.go.'

if [ "$failed" -ne 0 ]; then
    exit 1
fi
echo "pr_scope_check: all cases passed"
