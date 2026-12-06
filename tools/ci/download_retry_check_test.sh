#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Unit tests for download_retry_check.py; fixtures never execute curl.
# shellcheck disable=SC2016 # Fixture variables must remain literal shell source.
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
check=${DOWNLOAD_RETRY_CHECK:-$HERE/download_retry_check.py}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=tools/ci/test_lib.sh
. "$HERE/test_lib.sh"

# expect NAME WANT_STATUS NEEDLE SETUP [SOURCE]: plant a fixture and check output.
expect() {
    local name=$1 want=$2 needle=$3 setup=$4 repo out status=0
    repo="$work/$name"
    new_repo "$repo"
    (cd "$repo" && "$setup" "${5-}")
    if [ "$name" = budget-pull-retry-sh-drift ]; then
        out=$(cd "$repo" && python3 -I "$check" --pull-retry-source "$repo/drift.sh" 2>&1) || status=$?
    else
        out=$(cd "$repo" && python3 -I "$check" 2>&1) || status=$?
    fi
    check_case "$name" "$want" "$status" "$needle" "$out"
    echo "ok   $name"
}

# setup_missing: tracked HTTPS file download without retry, on physical line 2.
setup_missing() {
    printf '%s\n' '#!/bin/sh' 'curl --output archive.tar.gz https://example.invalid/archive' > download.sh
    git add download.sh
}

# setup_continued: retry on second physical line protects a variable-URL download.
setup_continued() {
    printf '%s\\\n%s\n' 'curl --output "$archive" ' '  --retry 5 "$url"' > download.sh
    git add download.sh
}

# setup_poll: /dev/null output is a health poll, not a file download.
setup_poll() {
    printf '%s\n' 'curl -o /dev/null "$url"' > poll.sh
    git add poll.sh
}

# setup_remote: remote-name output is a download even without a local filename.
setup_remote() {
    printf '%s\n' 'curl -O https://example.invalid/archive' > remote.sh
    git add remote.sh
}

# setup_short: short file-output option with a variable URL still requires retry.
setup_short() {
    printf '%s\n' 'curl -o "$archive" "$url"' > short.sh
    git add short.sh
}

# setup_remote_long: long remote-name option also requires retry.
setup_remote_long() {
    printf '%s\n' 'curl --remote-name "$url"' > remote.sh
    git add remote.sh
}

# setup_retry_all_errors: retry modifiers alone do not enable retries.
setup_retry_all_errors() {
    printf '%s\n' 'curl --retry-all-errors -O "$url"' > modifier.sh
    git add modifier.sh
}

# setup_separate: a later command's retry cannot protect an earlier download.
setup_separate() {
    printf '%s\n' 'curl -O "$url"; curl --retry 5 "$other"' > separate.sh
    git add separate.sh
}

# setup_untracked: an untracked download must not enter the scan.
setup_untracked() {
    printf '%s\n' 'curl -o archive https://example.invalid/archive' > untracked.sh
}

# setup_clean: tracked script without downloads.
setup_clean() {
    printf '%s\n' '#!/bin/sh' 'echo ready' > clean.sh
    git add clean.sh
}

# setup_capture: response captures are not standalone file downloads.
setup_capture() {
    printf '%s\n' 'body=$(curl "$url")' 'status=$(curl -o "$page" -w "%{http_code}" "$url")' > capture.sh
    git add capture.sh
}

# setup_testdata: planted downloads below tools/**/testdata/** stay excluded.
setup_testdata() {
    mkdir -p tools/ci/testdata/nested
    printf '%s\n' 'curl -O "$url"' > tools/ci/testdata/nested/fixture.sh
    git add tools/ci/testdata
}

# setup_pull_sh: a tracked shell pull without the retry wrapper is refused.
setup_pull_sh() {
    printf '%s\n' 'docker pull --quiet "$IMAGE"' > pull.sh
    git add pull.sh
}

# setup_pull_make: a Makefile pull without the retry wrapper is refused.
setup_pull_make() {
    printf '%s\n%s\n' 'pull:' '	docker pull --quiet "$$IMAGE"' > Makefile
    git add Makefile
}

# setup_pull_workflow: a workflow timeout does not replace pull_retry.
setup_pull_workflow() {
    mkdir -p .github/workflows
    printf '%s\n' 'jobs:' '  pull:' '    steps:' '      - run: |' '          timeout 300 docker pull --quiet "$X"' > .github/workflows/x.yml
    git add .github/workflows/x.yml
}

# setup_buildx_no_prepull: setup-buildx without an earlier pull_retry step is refused.
setup_buildx_no_prepull() {
    mkdir -p .github/actions/setup-buildx
    printf '%s\n' 'runs:' '  using: composite' '  steps:' '    - uses: docker/setup-buildx-action@v1' > .github/actions/setup-buildx/action.yml
    git add .github/actions/setup-buildx/action.yml
}

# setup_pull_retry: shell, Makefile and workflow pulls all use pull_retry.
setup_pull_retry() {
    mkdir -p .github/workflows
    printf '%s\n' 'pull_retry timeout 300 docker pull --quiet "$IMAGE"' > pull.sh
    printf '%s\n%s\n' 'pull:' '	pull_retry timeout 300 docker pull --quiet "$$IMAGE"' > Makefile
    printf '%s\n' 'jobs:' '  pull:' '    # pull budget: 0 min + pull_retry worst case 23 min = 23 min' '    timeout-minutes: 23' '    steps:' '      - run: |' '          pull_retry timeout 300 docker pull --quiet "$X"' > .github/workflows/x.yml
    git add pull.sh Makefile .github/workflows/x.yml
}

# setup_buildx_prepull: an earlier pull_retry step protects setup-buildx.
setup_buildx_prepull() {
    mkdir -p .github/actions/setup-buildx
    printf '%s\n' 'runs:' '  using: composite' '  steps:' '    - shell: bash' '      run: pull_retry timeout 300 docker pull --quiet "$IMAGE"' '    - uses: docker/setup-buildx-action@v1' > .github/actions/setup-buildx/action.yml
    git add .github/actions/setup-buildx/action.yml
}

# setup_pull_testdata: image pulls below tools/**/testdata/** stay excluded.
setup_pull_testdata() {
    mkdir -p tools/x/testdata
    printf '%s\n' 'docker pull x' > tools/x/testdata/pull.sh
    git add tools/x/testdata/pull.sh
}

# setup_pull_comment: a commented image pull is not a command.
setup_pull_comment() {
    printf '%s\n' '# docker pull x' > comment.sh
    git add comment.sh
}

# setup_image_pull: docker image pull is covered by the same retry rule.
setup_image_pull() {
    printf '%s\n' 'docker image pull x' > image.sh
    git add image.sh
}

# setup_pull_bash_c ARGS: plant a pull inside bash -c.
setup_pull_bash_c() { setup_command "bash -c 'docker pull x'"; }
# setup_pull_sh_c ARGS: plant a pull inside sh -c.
setup_pull_sh_c() { setup_command 'sh -ec "docker pull x"'; }
# setup_pull_subst ARGS: plant a pull inside command substitution.
setup_pull_subst() { setup_command 'id=$(docker pull -q x)'; }
# setup_pull_docker_var ARGS: plant pulls through Docker variables.
setup_pull_docker_var() {
    printf '%s\n' '"$DOCKER" pull x' '$DOCKER pull x' '${DOCKER} pull x' '"${DOCKER}" image pull x' > download.sh
    git add download.sh
}
# setup_run_bare ARGS: plant an unprotected run.
setup_run_bare() { setup_command 'docker run --rm x'; }
# setup_create_bare ARGS: plant an unprotected create.
setup_create_bare() { setup_command 'docker create --name c x'; }
# setup_run_subst ARGS: plant an unprotected run in substitution.
setup_run_subst() { setup_command 'cid=$(docker run -d x)'; }
# setup_run_wrapper ARGS: plant an unprotected wrapped run.
setup_run_wrapper() { setup_command 'start api docker run --rm x'; }
# setup_run_docker_var ARGS: plant an unprotected variable run.
setup_run_docker_var() { setup_command '"$DOCKER" run --rm x'; }
# setup_run_container ARGS: plant an unprotected container run.
setup_run_container() { setup_command 'docker container run x'; }
# setup_run_pull_missing ARGS: plant a run with an unsafe pull policy.
setup_run_pull_missing() { setup_command 'docker run --pull missing x'; }
# setup_pull_bash_c_retry ARGS: plant a retried pull inside bash -c.
setup_pull_bash_c_retry() {
    setup_command "bash -c '. tools/e2e/pull_retry.sh && pull_retry timeout 300 docker pull --quiet \"\$1\"' p \"\$X\""
}
# setup_run_pull_never ARGS: plant protected run variants.
setup_run_pull_never() {
    printf '%s\n' 'docker run --pull never --rm x' 'docker create --pull=never --name c x' \
        'cid=$(docker run --pull never -d x)' 'start api docker run --pull never --rm x' \
        '"$DOCKER" run --pull never --rm x' 'docker container run --pull never x' \
        'docker run --pull=never x' > download.sh
    git add download.sh
}
# setup_run_quoted ARGS: plant literal quoted Docker text.
setup_run_quoted() { setup_command 'printf '\''%s\n'\'' "docker run x"'; }
# setup_run_comment ARGS: plant a Docker comment.
setup_run_comment() { setup_command '# docker run x'; }
# setup_nested_twice ARGS: plant two nested shell levels.
setup_nested_twice() { setup_command "bash -c 'sh -c \"docker pull x\"'"; }
# setup_run_testdata ARGS: plant a run in excluded testdata.
setup_run_testdata() {
    mkdir -p tools/x/testdata
    printf '%s\n' 'docker run x' > tools/x/testdata/run.sh
    git add tools/x/testdata/run.sh
}
# setup_qemu_action ARGS: plant a forbidden QEMU action.
setup_qemu_action() {
    mkdir -p .github/actions/example
    printf '%s\n' 'runs:' '  using: composite' '  steps:' \
        '    - shell: bash' '      run: pull_retry timeout 300 docker pull x' \
        '    - uses: docker/setup-qemu-action@v1' > .github/actions/example/action.yml
    git add .github/actions/example/action.yml
}
# setup_binfmt_run ARGS: plant a protected binfmt run.
setup_binfmt_run() {
    mkdir -p .github/actions/example
    printf '%s\n' 'runs:' '  using: composite' '  steps:' \
        '    - shell: bash' '      run: pull_retry timeout 300 docker pull x' \
        '    - shell: bash' '      run: docker run --rm --privileged --pull never "$BINFMT_IMAGE" --install all' \
        > .github/actions/example/action.yml
    git add .github/actions/example/action.yml
}

# setup_self: quoted fixtures in this test script must not become executable commands.
setup_self() {
    cp "$HERE/download_retry_check_test.sh" self.sh
    git add self.sh
}

# setup_read_error: a missing tracked file must fail the check, never silently pass.
setup_read_error() {
    setup_clean
    rm clean.sh
}

# setup_command SOURCE: track shell text without executing the fixture.
setup_command() {
    printf '%s\n' "$1" > download.sh
    git add download.sh
}

# setup_pull_quoted_subst ARGS: plant a quoted pull substitution.
setup_pull_quoted_subst() { setup_command 'out="$(docker pull img 2>&1)" || rc=$?'; }
# setup_run_quoted_subst ARGS: plant a quoted run substitution.
setup_run_quoted_subst() { setup_command 'echo "$(docker run img)"'; }
# setup_create_quoted_subst ARGS: plant a quoted create substitution.
setup_create_quoted_subst() { setup_command 'id="$(docker create img)"'; }
# setup_pull_mid_string ARGS: plant a pull between quoted text.
setup_pull_mid_string() { setup_command 'x="a $(docker pull img) b"'; }
# setup_pull_quoted_retry ARGS: plant a retried quoted pull.
setup_pull_quoted_retry() { setup_command 'out="$(pull_retry timeout 60 docker pull img)"'; }
# setup_run_quoted_never ARGS: plant a protected quoted run.
setup_run_quoted_never() { setup_command 'echo "$(docker run --pull never img)"'; }
# setup_subst_single_quoted ARGS: plant literal single-quoted substitution text.
setup_subst_single_quoted() { setup_command "echo '\$(docker pull img)'"; }
# setup_subst_escaped ARGS: plant escaped substitution text.
setup_subst_escaped() { setup_command 'echo "\$(docker pull img)"'; }
# setup_subst_arith ARGS: plant arithmetic expansion.
setup_subst_arith() { setup_command 'n=$((1 + 2))'; }
# setup_subst_nested_twice ARGS: plant a second shell level outside scan depth.
setup_subst_nested_twice() { setup_command "x=\"\$(bash -c 'docker pull img')\""; }

# setup_budget_job COMMENT TIMEOUT COMMAND: track a workflow job with one command.
setup_budget_job() {
    mkdir -p .github/workflows
    printf '%s\n' 'jobs:' '  pull:' > .github/workflows/x.yml
    if [ -n "$1" ]; then printf '%s\n' "$1" >> .github/workflows/x.yml; fi
    printf '%s\n' "    timeout-minutes: $2" '    steps:' '      - run: |' "          $3" >> .github/workflows/x.yml
    git add .github/workflows/x.yml
}

# setup_budget_missing ARGS: omit the budget comment on a pull job.
setup_budget_missing() { setup_budget_job '' 31 'pull_retry timeout 120 docker pull x'; }
# setup_budget_wrong_sum ARGS: declare an inconsistent total.
setup_budget_wrong_sum() { setup_budget_job '    # pull budget: 20 min + pull_retry worst case 11 min = 30 min' 30 'pull_retry timeout 120 docker pull x'; }
# setup_budget_low_p ARGS: understate the pull duration.
setup_budget_low_p() { setup_budget_job '    # pull budget: 20 min + pull_retry worst case 10 min = 30 min' 30 'pull_retry timeout 120 docker pull x'; }
# setup_budget_comment_arith ARGS: keep the total correct while declaring the wrong pull minutes.
setup_budget_comment_arith() { setup_budget_job '    # pull budget: 20 min + pull_retry worst case 10 min = 31 min' 31 'pull_retry timeout 120 docker pull x'; }
# setup_budget_after_timeout ARGS: place the budget comment below the job timeout.
setup_budget_after_timeout() {
    mkdir -p .github/workflows
    printf '%s\n' 'jobs:' '  pull:' '    timeout-minutes: 31' \
        '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min' \
        '    steps:' '      - run: |' '          pull_retry timeout 120 docker pull x' > .github/workflows/x.yml
    git add .github/workflows/x.yml
}
# setup_budget_no_job_timeout ARGS: omit the job timeout beneath the budget comment.
setup_budget_no_job_timeout() {
    mkdir -p .github/workflows
    printf '%s\n' 'jobs:' '  pull:' \
        '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min' \
        '    steps:' '      - run: |' '          pull_retry timeout 120 docker pull x' > .github/workflows/x.yml
    git add .github/workflows/x.yml
}
# setup_budget_no_timeout ARGS: omit the pull command deadline.
setup_budget_no_timeout() { setup_budget_job '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min' 31 'pull_retry docker pull x'; }
# setup_budget_sets_tries ARGS: override the checked retry policy.
setup_budget_sets_tries() {
    setup_budget_job '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min' 31 'pull_retry timeout 120 docker pull x'
    awk '/^    steps:$/ { print "    env:"; print "      PULL_TRIES: 9" } { print }' \
        .github/workflows/x.yml > .github/workflows/x.yml.tmp
    mv .github/workflows/x.yml.tmp .github/workflows/x.yml
    git add .github/workflows/x.yml
}
# setup_budget_ok ARGS: declare the exact one-pull budget.
setup_budget_ok() { setup_budget_job '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min' 31 'pull_retry timeout 120 docker pull x'; }
# setup_budget_stale ARGS: declare a budget without a pull.
setup_budget_stale() { setup_budget_job '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min' 31 'echo ready'; }

# setup_budget_action_base COMMENT: track an action with two pull commands.
setup_budget_action_base() {
    mkdir -p .github/actions/pull .github/workflows
    printf '%s\n' 'runs:' '  using: composite' '  steps:' '    - run: |' '        pull_retry timeout 120 docker pull a' '        pull_retry timeout 120 docker pull b' > .github/actions/pull/action.yml
    printf '%s\n' 'jobs:' '  pull:' "$1" '    timeout-minutes: 42' '    steps:' '      - uses: ./.github/actions/pull' > .github/workflows/x.yml
    git add .github/actions/pull/action.yml .github/workflows/x.yml
}
# setup_budget_action ARGS: understate two action pulls.
setup_budget_action() { setup_budget_action_base '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min'; }
# setup_budget_action_ok ARGS: declare both action pulls.
setup_budget_action_ok() { setup_budget_action_base '    # pull budget: 20 min + pull_retry worst case 22 min = 42 min'; }
# setup_budget_action_finding_once ARGS: share one missing deadline across two jobs.
setup_budget_action_finding_once() {
    mkdir -p .github/actions/pull .github/workflows
    printf '%s\n' 'runs:' '  using: composite' '  steps:' '    - run: |' \
        '        pull_retry docker pull x' > .github/actions/pull/action.yml
    printf '%s\n' 'jobs:' '  first:' \
        '    # pull budget: 20 min + pull_retry worst case 0 min = 20 min' \
        '    timeout-minutes: 20' '    steps:' '      - uses: ./.github/actions/pull' \
        '  second:' '    # pull budget: 20 min + pull_retry worst case 0 min = 20 min' \
        '    timeout-minutes: 20' '    steps:' '      - uses: ./.github/actions/pull' > .github/workflows/x.yml
    git add .github/actions/pull/action.yml .github/workflows/x.yml
}

# setup_budget_script_base COMMENT: track a named script with one pull.
setup_budget_script_base() {
    mkdir -p tools/ci .github/workflows
    printf '%s\n' 'pull_retry timeout 120 docker pull x' > tools/ci/pull.sh
    printf '%s\n' 'jobs:' '  pull:' "$1" '    timeout-minutes: 31' '    steps:' '      - run: bash tools/ci/pull.sh' > .github/workflows/x.yml
    git add tools/ci/pull.sh .github/workflows/x.yml
}
# setup_budget_script ARGS: understate the named script duration.
setup_budget_script() { setup_budget_script_base '    # pull budget: 20 min + pull_retry worst case 0 min = 20 min (tools/ci/pull.sh)'; }
# setup_budget_script_ok ARGS: declare the named script duration.
setup_budget_script_ok() { setup_budget_script_base '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min (tools/ci/pull.sh)'; }

# setup_budget_boundary_base P: track 120s and 60s pulls with an exact-minute ceiling.
setup_budget_boundary_base() {
    setup_budget_job "    # pull budget: 20 min + pull_retry worst case $1 min = $((20 + $1)) min" "$((20 + $1))" 'pull_retry timeout 120 docker pull x'
    printf '%s\n' '          pull_retry timeout 60 docker pull y' >> .github/workflows/x.yml
}
# setup_budget_boundary ARGS: declare the exact 18-minute ceiling.
setup_budget_boundary() { setup_budget_boundary_base 18; }
# setup_budget_boundary_low ARGS: understate the ceiling by one minute.
setup_budget_boundary_low() { setup_budget_boundary_base 17; }

# setup_budget_pull_retry_sh_drift ARGS: copy a retry source without its tries default.
setup_budget_pull_retry_sh_drift() {
    setup_budget_ok
    sed 's/tries=${PULL_TRIES:-4}/tries=${PULL_TRIES}/' "$HERE/../e2e/pull_retry.sh" > drift.sh
}

# expect_command NAME STATUS SOURCE [DOWNLOADS]: check one shell command.
expect_command() {
    local name=$1 want=$2 source=$3 downloads=${4:-1} needle
    if [[ $want == 1 ]]; then
        needle='download.sh:1: curl download without --retry'
    elif [[ $want == 2 ]]; then
        needle='download_retry_check: cannot run:'
    else
        needle="download_retry_check: ok ($downloads downloads, 0 pulls, 0 runs)"
    fi
    expect "$name" "$want" "$needle" setup_command "$source"
}

expect missing 1 'download.sh:2: curl download without --retry' setup_missing
expect continued 0 'download_retry_check: ok (1 downloads, 0 pulls, 0 runs)' setup_continued
expect poll 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_poll
expect remote 1 'remote.sh:1: curl download without --retry' setup_remote
expect short 1 'short.sh:1: curl download without --retry' setup_short
expect remote-long 1 'remote.sh:1: curl download without --retry' setup_remote_long
expect retry-all-errors 1 'modifier.sh:1: curl download without --retry' setup_retry_all_errors
expect separate 1 'separate.sh:1: curl download without --retry' setup_separate
expect untracked 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_untracked
expect clean 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_clean
expect capture 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_capture
expect testdata 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_testdata
expect self 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_self
expect read-error 2 'download_retry_check: cannot run:' setup_read_error

expect pull-sh 1 'pull.sh:1: docker pull without pull_retry' setup_pull_sh
expect pull-make 1 'Makefile:2: docker pull without pull_retry' setup_pull_make
expect pull-workflow 1 'x.yml:5: docker pull without pull_retry' setup_pull_workflow
expect buildx-no-prepull 1 'action.yml:4: docker/setup-buildx-action step without a pull_retry pre-pull' setup_buildx_no_prepull
expect pull-retry 0 'download_retry_check: ok (0 downloads, 3 pulls, 0 runs)' setup_pull_retry
expect buildx-prepull 0 'download_retry_check: ok (0 downloads, 1 pulls, 0 runs)' setup_buildx_prepull
expect pull-testdata 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_pull_testdata
expect pull-comment 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_pull_comment
expect image-pull 1 'image.sh:1: docker pull without pull_retry' setup_image_pull

expect pull-bash-c 1 'download.sh:1: docker pull without pull_retry' setup_pull_bash_c
expect pull-sh-c 1 'download.sh:1: docker pull without pull_retry' setup_pull_sh_c
expect pull-subst 1 'download.sh:1: docker pull without pull_retry' setup_pull_subst
expect pull-docker-var 1 '4 retry finding(s)' setup_pull_docker_var
expect run-bare 1 'download.sh:1: docker run without --pull never' setup_run_bare
expect create-bare 1 'download.sh:1: docker create without --pull never' setup_create_bare
expect run-subst 1 'download.sh:1: docker run without --pull never' setup_run_subst
expect run-wrapper 1 'download.sh:1: docker run without --pull never' setup_run_wrapper
expect run-docker-var 1 'download.sh:1: docker run without --pull never' setup_run_docker_var
expect run-container 1 'download.sh:1: docker run without --pull never' setup_run_container
expect run-pull-missing 1 'download.sh:1: docker run without --pull never' setup_run_pull_missing
expect qemu-action 1 'docker/setup-qemu-action pulls its image again' setup_qemu_action
expect pull-bash-c-retry 0 'download_retry_check: ok (0 downloads, 1 pulls, 0 runs)' setup_pull_bash_c_retry
expect run-pull-never 0 'download_retry_check: ok (0 downloads, 0 pulls, 7 runs)' setup_run_pull_never
expect binfmt-run 0 'download_retry_check: ok (0 downloads, 1 pulls, 1 runs)' setup_binfmt_run
expect run-quoted 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_run_quoted
expect run-comment 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_run_comment
# One nested shell level is scanned by design.
expect nested-twice 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_nested_twice
expect run-testdata 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_run_testdata

expect pull-quoted-subst 1 'docker pull without pull_retry' setup_pull_quoted_subst
expect run-quoted-subst 1 'docker run without --pull never' setup_run_quoted_subst
expect create-quoted-subst 1 'docker create without --pull never' setup_create_quoted_subst
expect pull-mid-string 1 'docker pull without pull_retry' setup_pull_mid_string
expect pull-quoted-retry 0 'download_retry_check: ok (0 downloads, 1 pulls, 0 runs)' setup_pull_quoted_retry
expect run-quoted-never 0 'download_retry_check: ok (0 downloads, 0 pulls, 1 runs)' setup_run_quoted_never
expect subst-single-quoted 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_subst_single_quoted
expect subst-escaped 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_subst_escaped
expect subst-arith 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_subst_arith
# One command-substitution level is scanned by design.
expect subst-nested-twice 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_subst_nested_twice

expect budget-missing 1 'job pull pull budget needs exactly one comment' setup_budget_missing
expect budget-wrong-sum 1 'job pull pull budget expected 20 + 11 = 31 min' setup_budget_wrong_sum
expect budget-low-p 1 'job pull pull budget expected 20 + 11 = 31 min' setup_budget_low_p
expect budget-comment-arith 1 '.github/workflows/x.yml:3: job pull pull budget expected 20 + 11 = 31 min, timeout-minutes 31' setup_budget_comment_arith
expect budget-after-timeout 1 '.github/workflows/x.yml:2: job pull pull budget must precede timeout-minutes' setup_budget_after_timeout
expect budget-no-job-timeout 1 '.github/workflows/x.yml:2: job pull pull budget must precede timeout-minutes' setup_budget_no_job_timeout
expect budget-no-timeout 1 'pull_retry without timeout N' setup_budget_no_timeout
expect budget-sets-tries 1 'job pull sets PULL_TRIES or PULL_WAIT' setup_budget_sets_tries
expect budget-action 1 'job pull pull budget expected 20 + 22 = 42 min' setup_budget_action
expect budget-script 1 'job pull pull budget expected 20 + 11 = 31 min' setup_budget_script
expect budget-stale 1 'job pull pull budget needs exactly one comment' setup_budget_stale
expect budget-ok 0 '1 budgeted jobs' setup_budget_ok
expect budget-action-ok 0 '1 budgeted jobs' setup_budget_action_ok
expect budget-script-ok 0 '1 budgeted jobs' setup_budget_script_ok
expect budget-boundary 0 '1 budgeted jobs' setup_budget_boundary
expect budget-boundary-low 1 'job pull pull budget expected 20 + 18 = 38 min' setup_budget_boundary_low
expect budget-pull-retry-sh-drift 2 'pull_retry policy must define each bound exactly once' setup_budget_pull_retry_sh_drift

# test_budget_action_finding_once ARGS: require one output line for one shared action defect.
test_budget_action_finding_once() {
    local repo="$work/budget-action-finding-once" out status=0 finding count
    finding='.github/actions/pull/action.yml:5: pull_retry without timeout N'
    new_repo "$repo"
    (cd "$repo" && setup_budget_action_finding_once)
    out=$(cd "$repo" && python3 -I "$check" 2>&1) || status=$?
    check_case budget-action-finding-once 1 "$status" "$finding" "$out"
    check_case budget-action-finding-once 1 "$status" 'download_retry_check: 2 retry finding(s)' "$out"
    count=$(printf '%s\n' "$out" | awk -v needle="$finding" '$0 == needle { count++ } END { print count+0 }')
    if [ "$count" -ne 1 ]; then
        printf 'FAIL budget-action-finding-once: finding appears %s times, want 1\n%s\n' "$count" "$out" >&2
        exit 1
    fi
    echo 'ok   budget-action-finding-once'
}
test_budget_action_finding_once

expect_command retry-zero 1 'curl --retry 0 -o f https://x'
expect_command retry-equals-zero 1 'curl --retry=0 -o f https://x'
expect_command retry-equals-positive 0 'curl --retry=3 -o f https://x'
expect_command retry-one 0 'curl --retry 1 -o f https://x'
expect_command retry-negative 1 'curl --retry -1 -o f https://x'
expect_command retry-invalid 1 'curl --retry invalid -o f https://x'
expect_command retry-equals-invalid 1 'curl --retry=invalid -o f https://x'
expect_command retry-fraction 1 'curl --retry=1.5 -o f https://x'
expect_command retry-underscores 1 'curl --retry=1_0 -o f https://x'
expect_command retry-explicit-plus 0 'curl --retry=+3 -o f https://x'
expect_command retry-missing-value 1 'curl -o f https://x --retry'
expect_command retry-empty-value 1 'curl --retry= -o f https://x'
expect_command retry-last-zero 1 'curl --retry 3 --retry 0 -o f https://x'

expect_command wrapper-env 1 'env curl -o f https://x'
expect_command wrapper-assignment 1 'FOO=1 curl -o f https://x'
expect_command wrapper-env-assignment 1 'env VAR=1 curl -o f https://x'
expect_command wrapper-env-flag 1 'env -i curl -o f https://x'
expect_command wrapper-sudo-flag 1 'sudo -E curl -o f https://x'
expect_command wrapper-sudo-user 1 'sudo -u root curl -o f https://x'
expect_command wrapper-nice-value 1 'nice -n 10 curl -o f https://x'
expect_command not-a-wrapper 0 'echo curl -o f https://x' 0
expect_command wrapper-env-retry 0 'env curl --retry 3 -o f https://x'
expect_command wrapper-nested 1 'FOO=1 env -i BAR=2 command curl -o f https://x'
for wrapper in sudo exec time nice command; do
    expect_command "wrapper-$wrapper" 1 "$wrapper curl -o f https://x"
done

expect_command quoted-fragment 1 'curl -o f "https://x/a#b"'
expect_command comment-retry 1 'curl -o f https://x # --retry 3'
expect_command fragment-retry 0 'curl --retry 3 -o f https://x/a#b'
expect_command fragment-before-output 1 'curl https://x/a#b -o f'
expect_command fragment-before-retry 0 'curl -o f https://x/a#b --retry 3'
expect_command comment-unclosed-quote 1 'curl -o f https://x # " --retry 3'
expect_command malformed-quote 2 'curl -o f "https://x'

expect_command redirect-attached 1 'curl https://x >f'
expect_command redirect-separate 1 'curl https://x > f'
expect_command redirect-append 1 'curl https://x >>f'
expect_command redirect-fd-one 1 'curl https://x 1>f'
expect_command redirect-fd-one-append 1 'curl https://x 1>>f'
expect_command redirect-both 1 'curl https://x &>f'
expect_command redirect-both-append 1 'curl https://x &>>f'
expect_command redirect-append-separate 1 'curl https://x >> f'
expect_command redirect-fd-one-separate 1 'curl https://x 1> f'
expect_command redirect-fd-one-append-separate 1 'curl https://x 1>> f'
expect_command redirect-both-separate 1 'curl https://x &> f'
expect_command redirect-both-append-separate 1 'curl https://x &>> f'
expect_command redirect-null 0 'curl https://x > /dev/null' 0
expect_command redirect-stderr 0 'curl https://x 2>f' 0
expect_command redirect-stderr-append 0 'curl https://x 2>>f' 0
expect_command redirect-background 0 'curl https://x & > f' 0
expect_command redirect-retry 0 'curl --retry 3 https://x > f'
expect_command redirect-dash 1 'curl https://x > -'
expect_command output-dash 0 'curl https://x -o -' 0
expect_command redirect-adjacent-url 1 'curl https://x>f'
expect_command redirect-spaced-fd 1 'curl https://x 2 > f'
expect_command redirect-after-retried-command 1 'curl --retry 3 https://x; curl https://y > f'

# Quoted and escaped hashes remain words; only shell comments end the line.
expect_command hash-single-quoted 1 "echo '# heading'; curl -o archive https://x/f"
expect_command hash-double-quoted 1 'echo "# heading"; curl -o archive https://x/f'
expect_command hash-escaped 1 'echo \#x; curl -o archive https://x/f'
expect_command hash-empty-quote-prefix 1 'echo ""#x; curl -o archive https://x/f'
expect_command comment-after-separator 0 'echo ready;# curl -o archive https://x/f' 0

# Remote-name defaults yield to explicit per-URL output and the disabling flag.
expect_command remote-name-all 1 'curl --remote-name-all https://x/f'
expect_command remote-name-all-retry 0 'curl --remote-name-all --retry 3 https://x/f'
expect_command remote-name-all-stdout 0 'curl --remote-name-all -o - https://x' 0
expect_command remote-name-all-output-stdout 0 'curl --remote-name-all --output - https://x' 0
expect_command remote-name-all-disabled 0 'curl --remote-name-all --no-remote-name-all https://x' 0
expect_command remote-name-all-null 0 'curl --remote-name-all -o /dev/null https://x' 0
expect_command remote-name-all-mixed 1 'curl --remote-name-all -o - https://x https://y'

# Each curl operation resets retry and output options at either next separator.
expect_command next-missing-retry 1 'curl --retry 3 -o first https://x --next -o second https://y'
expect_command next-both-retry 0 'curl --retry 3 -o first https://x --next --retry 2 -o second https://y' 2
expect_command next-poll 0 'curl --retry 3 -o first https://x --next -o /dev/null https://y'
expect_command next-short-missing-retry 1 'curl --retry 3 -o first https://x -: -o second https://y'
expect_command next-short-both-retry 0 'curl --retry 3 -o first https://x -: --retry 2 -o second https://y' 2
expect_command next-reset-remote-name-all 0 'curl --remote-name-all --retry 3 https://x --next https://y'

# Command paths identify curl by basename without matching a longer command name.
expect_command curl-absolute-path 1 '/usr/bin/curl -o archive https://x/a'
expect_command curl-absolute-retry 0 '/usr/local/bin/curl --retry 2 -o archive https://x/a'
expect_command curl-relative-path 1 './curl -o archive https://x/a'
expect_command curl-variable-path 1 '"$CURL_DIR"/curl -o archive https://x/a'
expect_command curl-longer-name 0 'curlx -o f https://x' 0

# Short clusters consume output/config values; uppercase O remains a plain flag.
expect_command cluster-output-separate 1 'curl -fsSLo archive https://x/a'
expect_command cluster-output-attached 1 'curl -fsSLoarchive https://x/a'
expect_command cluster-remote-name 1 'curl -fsSLO https://x/a'
expect_command cluster-stdout 0 'curl -fsSLo - https://x/a' 0
expect_command cluster-output-retry 0 'curl -fsSLo f --retry 3 https://x/a'
expect_command cluster-output-missing 2 'curl https://x/a -fsSLo'
expect_command cluster-config-attached 0 'curl -fsSKoptions https://x/a' 0
expect_command cluster-config-separate 0 'curl -fsSK options https://x/a' 0

# Value-taking short options end clusters and consume their entire argument.
expect_command user-attached 0 'curl -uroot https://x' 0
expect_command header-attached-null 0 'curl -H"X: foo" -o /dev/null https://x' 0
expect_command request-attached 0 'curl -sXGETo f https://x' 0
expect_command referer-separate-output 1 'curl -e https://ref -o out https://x'
expect_command referer-separate-retry 0 'curl --retry 3 -e https://ref -o out https://x'
expect_command user-separate 0 'curl -u o https://x' 0
expect_command cluster-silent-output 1 'curl -sSo f https://x'
expect_command cluster-silent-stdout 0 'curl -fsSLo - https://x' 0
expect_command referer-only 0 'curl -e https://ref -o out' 0
expect_command referer-before-stdout 0 'curl -e https://ref -o - https://x -o out' 0

# test_self_no_sed_i: forbid non-portable GNU sed in-place or multiline one-liners in this test.
test_self_no_sed_i() {
    if grep -En 'sed[[:space:]]+-[i]|\\[n]' "$HERE/download_retry_check_test.sh" | grep -v 'printf ' >/dev/null; then
        printf 'FAIL self-portable-no-sed-i: non-portable sed edit found\n' >&2
        exit 1
    fi
    echo 'ok   self-portable-no-sed-i'
}
test_self_no_sed_i

# setup_pull_retry_no_timeout_sh: tracked shell script running pull_retry without timeout N.
setup_pull_retry_no_timeout_sh() {
    printf '%s\n' 'pull_retry docker pull x' > pull.sh
    git add pull.sh
}

# setup_workflow_yaml: tracked .yaml workflow with an unwrapped docker pull.
setup_workflow_yaml() {
    mkdir -p .github/workflows
    printf '%s\n' 'jobs:' '  pull:' '    steps:' '      - run: |' '          docker pull x' > .github/workflows/x.yaml
    git add .github/workflows/x.yaml
}

# setup_action_yaml: tracked action.yaml composite action with an unwrapped docker pull.
setup_action_yaml() {
    mkdir -p .github/actions/x
    printf '%s\n' 'runs:' '  using: composite' '  steps:' '    - shell: bash' '      run: docker pull x' > .github/actions/x/action.yaml
    git add .github/actions/x/action.yaml
}

# setup_global_context_pull: unwrapped pull behind a Docker --context global option.
setup_global_context_pull() { setup_command 'docker --context ci pull x'; }
# setup_global_host_pull_ok: protected pull with a Docker --host global option.
setup_global_host_pull_ok() { setup_command 'pull_retry timeout 120 docker --host unix:///x pull x'; }
# setup_global_short_context_run: unprotected run behind a Docker -c global option.
setup_global_short_context_run() { setup_command 'docker -c ci run x'; }
# setup_global_unknown_opt: unknown leading Docker option fails closed.
setup_global_unknown_opt() { setup_command 'docker --unknown-opt pull x'; }

# setup_env_unset_pull_retry: pull_retry passed as env -u value does not protect docker pull.
setup_env_unset_pull_retry() { setup_command 'env -u pull_retry docker pull x'; }
# setup_env_unset_eq_pull_retry: pull_retry passed via --unset= does not protect docker pull.
setup_env_unset_eq_pull_retry() { setup_command 'env --unset=pull_retry docker pull x'; }
# setup_env_unset_timeout_pull_retry: env -u pull_retry before timeout does not protect docker pull.
setup_env_unset_timeout_pull_retry() { setup_command 'env -u pull_retry timeout 60 docker pull x'; }
# setup_env_unset_space_timeout_pull_retry: env --unset pull_retry before timeout does not protect docker pull.
setup_env_unset_space_timeout_pull_retry() { setup_command 'env --unset pull_retry timeout 60 docker pull x'; }
# setup_env_unset_eq_timeout_pull_retry: env --unset=pull_retry before timeout does not protect docker pull.
setup_env_unset_eq_timeout_pull_retry() { setup_command 'env --unset=pull_retry timeout 60 docker pull x'; }
# setup_pull_retry_env_assign_ok: pull_retry in command position directly and after env assignment.
setup_pull_retry_env_assign_ok() {
    printf '%s\n' 'pull_retry timeout 120 docker pull x' 'env A=1 pull_retry timeout 120 docker pull x' > download.sh
    git add download.sh
}
# setup_pull_retry_timeout_flag_ok: timeout flag before duration in a budgeted workflow pull.
setup_pull_retry_timeout_flag_ok() {
    setup_budget_job '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min' 31 \
        'pull_retry timeout --foreground 120 docker pull x'
}

# setup_run_after_image: --pull never in the container command after the image does not protect run.
setup_run_after_image() { setup_command 'docker run x echo --pull never'; }
# setup_run_before_image_ok: --pull never variants placed in run/create options before the image.
setup_run_before_image_ok() {
    printf '%s\n' 'docker run --pull never x' 'docker run --pull=never -it x sh' \
        'docker create --rm --pull never x' > download.sh
    git add download.sh
}

# setup_echo_docker_clean: non-executed docker words passed to echo and printf stay clean.
setup_echo_docker_clean() {
    printf '%s\n' 'echo docker pull x' 'printf "%s\n" docker run x' > download.sh
    git add download.sh
}
# setup_timeout_unwrapped_pull: timeout without pull_retry remains an unwrapped pull finding.
setup_timeout_unwrapped_pull() { setup_command 'timeout 120 docker pull x'; }

# setup_subst_retry_no_timeout: workflow command substitution holding pull_retry without timeout.
setup_subst_retry_no_timeout() {
    setup_budget_job '    # pull budget: 20 min + pull_retry worst case 0 min = 20 min' 20 \
        'out="$(pull_retry docker pull x)"'
}
# setup_subst_retry_no_budget: workflow command substitution holding bounded pull_retry without budget.
setup_subst_retry_no_budget() { setup_budget_job '' 20 'out="$(pull_retry timeout 120 docker pull x)"'; }
# setup_subst_retry_budget_ok: workflow command substitution counted into an exact one-pull budget.
setup_subst_retry_budget_ok() {
    setup_budget_job '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min' 31 \
        'out="$(pull_retry timeout 120 docker pull x)"'
}

# setup_dash_run_no_budget: inline - run: step with pull_retry requires a job pull budget.
setup_dash_run_no_budget() {
    mkdir -p .github/workflows
    printf '%s\n' 'jobs:' '  pull:' '    timeout-minutes: 20' '    steps:' \
        '      - run: pull_retry timeout 120 docker pull x' > .github/workflows/x.yml
    git add .github/workflows/x.yml
}
# setup_dash_run_single_quoted: single-quoted - run: scalar holding pull_retry without timeout.
setup_dash_run_single_quoted() {
    mkdir -p .github/workflows
    printf '%s\n' 'jobs:' '  pull:' '    timeout-minutes: 20' '    steps:' \
        "      - run: 'pull_retry docker pull x'" > .github/workflows/x.yml
    git add .github/workflows/x.yml
}
# setup_dash_run_double_quoted: double-quoted - run: scalar holding pull_retry without timeout.
setup_dash_run_double_quoted() {
    mkdir -p .github/workflows
    printf '%s\n' 'jobs:' '  pull:' '    timeout-minutes: 20' '    steps:' \
        '      - run: "pull_retry docker pull x"' > .github/workflows/x.yml
    git add .github/workflows/x.yml
}

# setup_buildx_second_job: pre-pull in job first must not satisfy setup-buildx in job second.
setup_buildx_second_job() {
    mkdir -p .github/workflows
    printf '%s\n' 'jobs:' \
        '  first:' \
        '    # pull budget: 10 min + pull_retry worst case 11 min = 21 min' \
        '    timeout-minutes: 21' \
        '    steps:' \
        '      - shell: bash' \
        '        run: pull_retry timeout 120 docker pull x' \
        '      - uses: docker/setup-buildx-action@v1' \
        '  second:' \
        '    timeout-minutes: 10' \
        '    steps:' \
        '      - uses: docker/setup-buildx-action@v1' > .github/workflows/x.yml
    git add .github/workflows/x.yml
}

# setup_budget_unlisted_script: calling tools/ci/pull.sh without a budget comment is refused.
setup_budget_unlisted_script() {
    mkdir -p tools/ci .github/workflows
    printf '%s\n' 'pull_retry timeout 120 docker pull x' > tools/ci/pull.sh
    printf '%s\n' 'jobs:' '  pull:' '    timeout-minutes: 31' '    steps:' \
        '      - run: bash tools/ci/pull.sh' > .github/workflows/x.yml
    git add tools/ci/pull.sh .github/workflows/x.yml
}
# setup_budget_missing_source: omitting the discovered script from the budget comment is refused.
setup_budget_missing_source() {
    setup_budget_script_base '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min'
}
# setup_budget_stale_source: naming an uncalled script in the budget comment is refused.
setup_budget_stale_source() {
    mkdir -p tools/ci .github/workflows
    printf '%s\n' 'pull_retry timeout 120 docker pull x' > tools/ci/pull.sh
    printf '%s\n' 'pull_retry timeout 120 docker pull y' > tools/ci/other.sh
    printf '%s\n' 'jobs:' '  pull:' \
        '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min (tools/ci/pull.sh, tools/ci/other.sh)' \
        '    timeout-minutes: 31' '    steps:' '      - run: bash tools/ci/pull.sh' > .github/workflows/x.yml
    git add tools/ci/pull.sh tools/ci/other.sh .github/workflows/x.yml
}

# write_make_script_fixture COMMENT: track a Makefile target calling tools/ci/pull.sh and a workflow job.
write_make_script_fixture() {
    mkdir -p tools/ci .github/workflows
    printf '%s\n' 'pull_retry timeout 120 docker pull x' > tools/ci/pull.sh
    printf 'pull-target:\n\tbash tools/ci/pull.sh\n' > Makefile
    printf '%s\n' 'jobs:' '  pull:' > .github/workflows/x.yml
    if [ -n "$1" ]; then printf '%s\n' "$1" >> .github/workflows/x.yml; fi
    printf '%s\n' '    timeout-minutes: 31' '    steps:' '      - run: make pull-target' >> .github/workflows/x.yml
    git add tools/ci/pull.sh Makefile .github/workflows/x.yml
}
# setup_make_script_missing: make target calling pulling script without budget comment is refused.
setup_make_script_missing() { write_make_script_fixture ''; }
# setup_make_script_ok: make target calling pulling script with exact script budget passes.
setup_make_script_ok() {
    write_make_script_fixture '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min (tools/ci/pull.sh)'
}

# write_make_chain_fixture COMMENT: track prerequisite chain a -> b -> c where c pulls directly.
write_make_chain_fixture() {
    mkdir -p .github/workflows
    printf 'a: b\nb: c\nc:\n\tpull_retry timeout 120 docker pull x\n' > Makefile
    printf '%s\n' 'jobs:' '  pull:' > .github/workflows/x.yml
    if [ -n "$1" ]; then printf '%s\n' "$1" >> .github/workflows/x.yml; fi
    printf '%s\n' '    timeout-minutes: 31' '    steps:' '      - run: make a' >> .github/workflows/x.yml
    git add Makefile .github/workflows/x.yml
}
# setup_make_chain_missing: prerequisite chain pull without budget comment is refused.
setup_make_chain_missing() { write_make_chain_fixture ''; }
# setup_make_chain_ok: prerequisite chain pull with exact make c budget passes.
setup_make_chain_ok() {
    write_make_chain_fixture '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min (make c)'
}

# setup_make_target_cap: 65 chained Makefile targets exceed MAX_MAKE_TARGETS (64).
setup_make_target_cap() {
    local idx=0
    mkdir -p .github/workflows
    : > Makefile
    while [ "$idx" -lt 65 ]; do
        printf 't%s: t%s\n' "$idx" "$((idx + 1))" >> Makefile
        idx=$((idx + 1))
    done
    printf 't65:\n\techo done\n' >> Makefile
    printf '%s\n' 'jobs:' '  pull:' '    timeout-minutes: 10' '    steps:' '      - run: make t0' > .github/workflows/x.yml
    git add Makefile .github/workflows/x.yml
}

# write_script_twice_fixture COMMENT TIMEOUT: call tools/ci/pull.sh twice in one job.
write_script_twice_fixture() {
    mkdir -p tools/ci .github/workflows
    printf '%s\n' 'pull_retry timeout 120 docker pull x' > tools/ci/pull.sh
    printf '%s\n' 'jobs:' '  pull:' "$1" "    timeout-minutes: $2" '    steps:' \
        '      - run: |' '          bash tools/ci/pull.sh a' '          bash tools/ci/pull.sh b' > .github/workflows/x.yml
    git add tools/ci/pull.sh .github/workflows/x.yml
}
# setup_script_twice_low: calling tools/ci/pull.sh twice with a one-pull budget is refused.
setup_script_twice_low() {
    write_script_twice_fixture '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min (tools/ci/pull.sh)' 31
}
# setup_script_twice_ok: calling tools/ci/pull.sh twice with a two-pull budget passes.
setup_script_twice_ok() {
    write_script_twice_fixture '    # pull budget: 20 min + pull_retry worst case 22 min = 42 min (tools/ci/pull.sh)' 42
}

# setup_workflow_env_tries: workflow-level env setting PULL_TRIES above jobs: is refused.
setup_workflow_env_tries() {
    mkdir -p .github/workflows
    printf '%s\n' 'env:' '  PULL_TRIES: 9' 'jobs:' '  pull:' \
        '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min' \
        '    timeout-minutes: 31' '    steps:' \
        '      - run: pull_retry timeout 120 docker pull x' > .github/workflows/x.yml
    git add .github/workflows/x.yml
}

# write_buildx_caller_fixture STEP_TIMEOUT: track setup-buildx action and one caller workflow job.
write_buildx_caller_fixture() {
    mkdir -p .github/actions/setup-buildx .github/workflows
    printf '%s\n' 'runs:' '  using: composite' '  steps:' \
        '    - shell: bash' '      run: |' \
        '        pull_retry timeout 120 docker pull a' \
        '        pull_retry timeout 120 docker pull b' \
        '    - uses: docker/setup-buildx-action@v1' > .github/actions/setup-buildx/action.yml
    printf '%s\n' 'jobs:' '  build:' \
        '    # pull budget: 20 min + pull_retry worst case 22 min = 42 min' \
        '    timeout-minutes: 42' '    steps:' \
        '      - uses: ./.github/actions/setup-buildx' > .github/workflows/x.yml
    if [ -n "$1" ]; then
        printf '        timeout-minutes: %s\n' "$1" >> .github/workflows/x.yml
    fi
    git add .github/actions/setup-buildx/action.yml .github/workflows/x.yml
}
# setup_buildx_caller_no_timeout: caller of ./.github/actions/setup-buildx without step timeout-minutes.
setup_buildx_caller_no_timeout() { write_buildx_caller_fixture ''; }
# setup_buildx_caller_low_timeout: caller of ./.github/actions/setup-buildx with timeout-minutes 26 (< 27).
setup_buildx_caller_low_timeout() { write_buildx_caller_fixture '26'; }
# setup_buildx_caller_ok: caller of ./.github/actions/setup-buildx with timeout-minutes 27.
setup_buildx_caller_ok() { write_buildx_caller_fixture '27'; }

expect pull-retry-no-timeout-sh 1 'pull.sh:1: pull_retry without timeout N' setup_pull_retry_no_timeout_sh
expect workflow-yaml 1 '.github/workflows/x.yaml:5: docker pull without pull_retry' setup_workflow_yaml
expect action-yaml 1 '.github/actions/x/action.yaml:5: docker pull without pull_retry' setup_action_yaml

expect docker-global-context-pull 1 'download.sh:1: docker pull without pull_retry' setup_global_context_pull
expect docker-global-host-pull-ok 0 'download_retry_check: ok (0 downloads, 1 pulls, 0 runs)' setup_global_host_pull_ok
expect docker-global-short-context-run 1 'download.sh:1: docker run without --pull never' setup_global_short_context_run
expect docker-global-unknown-option 1 'download.sh:1: docker command with an unknown global option' setup_global_unknown_opt

expect pull-env-unset-pull-retry 1 'download.sh:1: docker pull without pull_retry' setup_env_unset_pull_retry
expect pull-env-unset-eq-pull-retry 1 'download.sh:1: docker pull without pull_retry' setup_env_unset_eq_pull_retry
expect pull-env-unset-timeout-pull-retry 1 'download.sh:1: docker pull without pull_retry' setup_env_unset_timeout_pull_retry
expect pull-env-unset-space-timeout-pull-retry 1 'download.sh:1: docker pull without pull_retry' setup_env_unset_space_timeout_pull_retry
expect pull-env-unset-eq-timeout-pull-retry 1 'download.sh:1: docker pull without pull_retry' setup_env_unset_eq_timeout_pull_retry
expect pull-retry-env-assign-ok 0 'download_retry_check: ok (0 downloads, 2 pulls, 0 runs)' setup_pull_retry_env_assign_ok
expect pull-retry-timeout-flag-ok 0 '1 budgeted jobs' setup_pull_retry_timeout_flag_ok

expect run-pull-never-after-image 1 'download.sh:1: docker run without --pull never' setup_run_after_image
expect run-pull-never-before-image-ok 0 'download_retry_check: ok (0 downloads, 0 pulls, 3 runs)' setup_run_before_image_ok

expect echo-docker-clean 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_echo_docker_clean
expect timeout-unwrapped-pull 1 'download.sh:1: docker pull without pull_retry' setup_timeout_unwrapped_pull

expect subst-pull-retry-no-timeout 1 'pull_retry without timeout N' setup_subst_retry_no_timeout
expect subst-pull-retry-no-budget 1 'job pull pull budget needs exactly one comment' setup_subst_retry_no_budget
expect subst-pull-retry-budget-ok 0 '1 budgeted jobs' setup_subst_retry_budget_ok

expect dash-run-no-budget 1 'job pull pull budget needs exactly one comment' setup_dash_run_no_budget
expect dash-run-single-quoted-no-timeout 1 'pull_retry without timeout N' setup_dash_run_single_quoted
expect dash-run-double-quoted-no-timeout 1 'pull_retry without timeout N' setup_dash_run_double_quoted

expect buildx-prepull-second-job 1 '.github/workflows/x.yml:12: docker/setup-buildx-action step without a pull_retry pre-pull' setup_buildx_second_job

expect budget-unlisted-script 1 'job pull pull budget needs exactly one comment' setup_budget_unlisted_script
expect budget-script-missing-source 1 'job pull pull budget sources must be (tools/ci/pull.sh)' setup_budget_missing_source
expect budget-script-stale-source 1 'job pull pull budget sources must be (tools/ci/pull.sh)' setup_budget_stale_source
expect budget-make-script-missing 1 'job pull pull budget needs exactly one comment' setup_make_script_missing
expect budget-make-script-ok 0 '1 budgeted jobs' setup_make_script_ok
expect budget-make-prereq-chain-missing 1 'job pull pull budget needs exactly one comment' setup_make_chain_missing
expect budget-make-prereq-chain-ok 0 '1 budgeted jobs' setup_make_chain_ok
expect budget-make-target-cap 1 'job pull exceeds 64 make targets' setup_make_target_cap

expect budget-script-twice-low 1 'job pull pull budget expected 20 + 22 = 42 min' setup_script_twice_low
expect budget-script-twice-ok 0 '1 budgeted jobs' setup_script_twice_ok

expect budget-workflow-env-sets-tries 1 'workflow sets PULL_TRIES or PULL_WAIT' setup_workflow_env_tries

expect buildx-caller-no-step-timeout 1 'job build step 1 using ./.github/actions/setup-buildx needs timeout-minutes >= 27' setup_buildx_caller_no_timeout
expect buildx-caller-low-step-timeout 1 'job build step 1 using ./.github/actions/setup-buildx needs timeout-minutes >= 27' setup_buildx_caller_low_timeout
expect buildx-caller-step-timeout-ok 0 '1 budgeted jobs' setup_buildx_caller_ok

echo "download_retry_check: all cases passed"
