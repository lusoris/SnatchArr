#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Cases for pr_scope_check.py: each writes one pull request description and one list of changed
# paths into a throwaway directory, runs the check against the real .codacy.yml, and compares the
# exit status and the output. Cases 1 to 3 replay PRs 1293 and 1267, whose descriptions left out
# the files that carried the changes their linked issues did not ask for.
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
check=$HERE/pr_scope_check.py
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
failed=0

# expect NAME WANT_STATUS WANT_TEXT BODYFILE PATHSFILE [CONFIG]: run the check (against CONFIG
# instead of the real .codacy.yml when given) and compare status and output.
expect() {
    local name=$1 want=$2 text=$3 body=$4 paths=$5 out status
    local args=(--body-file "$body" --paths-file "$paths")
    if [ "$#" -ge 6 ]; then
        args+=(--config "$6")
    fi
    set +e
    out=$(python3 -I "$check" "${args[@]}" 2>&1)
    status=$?
    set -e
    if [ "$status" -ne "$want" ] || ! printf '%s' "$out" | grep -qF -- "$text"; then
        echo "FAIL $name: status $status (want $want), output: $out"
        failed=1
    else
        echo "ok   $name"
    fi
}

# body FILE LINE...: a description with a Description heading and the given lines.
body() {
    local file=$1
    shift
    printf '%s\n' '## Description' '' "$@" >"$file"
}

# paths FILE PATH...: one changed path per line.
paths() {
    local file=$1
    shift
    printf '%s\n' "$@" >"$file"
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

: >"$work/empty.txt"
expect "no changed path" 0 "ok (0 changed paths" "$work/plain.md" "$work/empty.txt"

expect "missing paths file" 2 "cannot run" "$work/plain.md" "$work/absent.txt"

# Boundary: exactly MAX_PATHS (2000) paths run; one more refuses to run.
seq -f 'bulk/f%g.txt' 1 2000 >"$work/2000.txt"
seq -f 'bulk/f%g.txt' 1 2001 >"$work/2001.txt"
body "$work/bulk.md" "Every file under \`bulk/\` changes."
expect "exactly 2000 changed paths" 0 "ok (2000 changed paths" "$work/bulk.md" "$work/2000.txt"
expect "2001 changed paths" 2 "lists 2001 paths, more than 2000" "$work/bulk.md" "$work/2001.txt"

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

if grep -qE '^\s+bash tools/ci/pr_scope_check_test.sh$' "$HERE/../../Makefile" &&
    grep -qF 'tools/ci/pr_scope_check.py --body-file' "$HERE/../../.github/workflows/commit-policy.yml"; then
    echo "ok   wired into hooks-verify and the commit policy workflow"
else
    echo "FAIL wiring: Makefile hooks-verify or commit-policy.yml does not run the check"
    failed=1
fi

if [ "$failed" -ne 0 ]; then
    exit 1
fi
echo "pr_scope_check: all cases passed"
