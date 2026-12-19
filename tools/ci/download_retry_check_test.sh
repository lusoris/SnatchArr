#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Unit tests for download_retry_check.py; fixtures never execute curl.
# shellcheck disable=SC2016 # Fixture variables must remain literal shell source.
# shellcheck disable=SC2329 # expect dispatches fixture functions by name.
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
check=${DOWNLOAD_RETRY_CHECK:-$HERE/download_retry_check.py}
# Each case runs inside its own fixture repository, so a relative override is resolved against the
# directory the suite started in; an absolute one is kept.
case $check in
    /*) ;;
    *) check=$PWD/$check ;;
esac
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
failed=0
# Every checker run ends after this many seconds; 124 is a test failure, not a policy finding.
CHECK_SECONDS=120

# shellcheck source=tools/ci/test_lib.sh
. "$HERE/test_lib.sh"

# expect NAME WANT_STATUS NEEDLE SETUP [SOURCE]: plant a fixture and check output.
expect() {
    local name=$1 want=$2 needle=$3 setup=$4 repo out status=0
    repo="$work/$name"
    new_repo "$repo"
    (cd "$repo" && "$setup" "${5-}")
    if [ "$name" = budget-pull-retry-sh-drift ]; then
        out=$(cd "$repo" && run_bounded "$CHECK_SECONDS" python3 -I "$check" --pull-retry-source "$repo/drift.sh" 2>&1) || status=$?
    else
        out=$(cd "$repo" && run_bounded "$CHECK_SECONDS" python3 -I "$check" --pull-retry-source "$HERE/../e2e/pull_retry.sh" 2>&1) || status=$?
    fi
    if [ "$status" -eq 124 ]; then
        echo "FAIL $name: the checker did not end within ${CHECK_SECONDS}s" >&2
        failed=1
        return
    fi
    if (check_case "$name" "$want" "$status" "$needle" "$out"); then
        echo "ok   $name"
    else
        failed=1
    fi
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

# write_buildx_prepull_action COMMAND: plant setup-buildx after a shell step that runs COMMAND.
write_buildx_prepull_action() {
    mkdir -p .github/actions/setup-buildx
    printf '%s\n' 'runs:' '  using: composite' '  steps:' '    - shell: bash' "      run: $1" \
        '    - uses: docker/setup-buildx-action@v1' > .github/actions/setup-buildx/action.yml
    git add .github/actions/setup-buildx/action.yml
}
# setup_buildx_inspect_not_prepull: pull_retry around docker image inspect fetches nothing.
setup_buildx_inspect_not_prepull() { write_buildx_prepull_action 'pull_retry timeout 120 docker image inspect alpine'; }
# setup_buildx_image_pull_prepull: pull_retry around docker image pull is a pre-pull.
setup_buildx_image_pull_prepull() { write_buildx_prepull_action 'pull_retry timeout 120 docker image pull alpine'; }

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
# setup_qemu_action_quoted: a single-quoted uses value selects the same forbidden QEMU action.
setup_qemu_action_quoted() {
    mkdir -p .github/actions/example
    printf '%s\n' 'runs:' '  using: composite' '  steps:' \
        '    - shell: bash' '      run: pull_retry timeout 300 docker pull x' \
        "    - uses: 'docker/setup-qemu-action@v1'" > .github/actions/example/action.yml
    git add .github/actions/example/action.yml
}
# setup_buildx_no_prepull_quoted: a double-quoted setup-buildx step without a pre-pull is refused.
setup_buildx_no_prepull_quoted() {
    mkdir -p .github/actions/setup-buildx
    printf '%s\n' 'runs:' '  using: composite' '  steps:' '    - uses: "docker/setup-buildx-action@v1"' > .github/actions/setup-buildx/action.yml
    git add .github/actions/setup-buildx/action.yml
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
expect qemu-action-quoted 1 'action.yml:6: docker/setup-qemu-action pulls its image again' setup_qemu_action_quoted
expect buildx-no-prepull-quoted 1 'action.yml:4: docker/setup-buildx-action step without a pull_retry pre-pull' setup_buildx_no_prepull_quoted
expect buildx-inspect-not-prepull 1 'action.yml:6: docker/setup-buildx-action step without a pull_retry pre-pull' setup_buildx_inspect_not_prepull
expect buildx-image-pull-prepull-ok 0 'download_retry_check: ok' setup_buildx_image_pull_prepull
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
    out=$(cd "$repo" && run_bounded "$CHECK_SECONDS" python3 -I "$check" --pull-retry-source "$HERE/../e2e/pull_retry.sh" 2>&1) || status=$?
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

# setup_kill_after_low: --kill-after=60 lets one 120 s attempt run 180 s; the 120 s budget is refused.
setup_kill_after_low() {
    setup_budget_job '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min' 31 \
        'pull_retry timeout --kill-after=60 120 docker pull x'
}
# setup_kill_after_ok: a budget that charges 120 + 60 s per attempt passes.
setup_kill_after_ok() {
    setup_budget_job '    # pull budget: 20 min + pull_retry worst case 15 min = 35 min' 35 \
        'pull_retry timeout --kill-after=60 120 docker pull x'
}
# setup_kill_after_short_ok: the separate -k 60 and the clustered -vk60 forms charge the same window.
setup_kill_after_short_ok() {
    setup_budget_job '    # pull budget: 20 min + pull_retry worst case 30 min = 50 min' 50 \
        'pull_retry timeout -k 60 120 docker pull x && pull_retry timeout -vk60 120 docker pull y'
}
# setup_kill_after_unknown: a kill-after window that is not a plain number leaves the deadline unknown.
setup_kill_after_unknown() {
    setup_budget_job '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min' 31 \
        'pull_retry timeout --kill-after=1m 120 docker pull x'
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
# setup_comment_subst: a command substitution inside a shell comment never runs.
setup_comment_subst() { setup_command '# Example: $(docker pull alpine)'; }
# setup_trailing_comment_subst: a substitution in executable text still counts when a comment follows it.
setup_trailing_comment_subst() { setup_command 'out="$(docker pull alpine)" # pull for the example'; }
# setup_else_pull: a docker pull in the else branch runs, so it is an unwrapped pull.
setup_else_pull() { setup_command 'if false; then :; else docker pull x; fi'; }
# setup_else_curl: a curl download in the else branch runs, so it needs --retry.
setup_else_curl() { setup_command 'if false; then :; else curl -O "$url"; fi'; }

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
# write_script_word_fixture RUN: track tools/ci/pull.sh (one pull) and tools/ci/runner.sh, and a
# job without a budget comment whose only step runs RUN.
write_script_word_fixture() {
    mkdir -p tools/ci .github/workflows
    printf '%s\n' 'pull_retry timeout 120 docker pull x' > tools/ci/pull.sh
    printf '%s\n' 'bash "$1"' > tools/ci/runner.sh
    printf '%s\n' 'jobs:' '  pull:' '    timeout-minutes: 31' '    steps:' "      - run: $1" > .github/workflows/x.yml
    git add tools/ci/pull.sh tools/ci/runner.sh .github/workflows/x.yml
}
# setup_script_path_echoed: a script path passed to echo runs nothing, so the job needs no budget.
setup_script_path_echoed() { write_script_word_fixture 'echo tools/ci/pull.sh'; }
# setup_script_path_runner: the known planted.sh contract executes its second argument.
setup_script_path_runner() {
    write_script_word_fixture 'bash tools/e2e/planted.sh PLANT tools/ci/pull.sh bad:message'
    mkdir -p tools/e2e
    printf '%s\n' 'script=$2' 'shift 2' '[ "$#" -gt 0 ] || exit 1' 'for case in "$@"; do bash "$script"; done' 'bash "$script"' > tools/e2e/planted.sh
    git add tools/e2e/planted.sh
}
# setup_script_path_timeout: a script run under timeout needs a budget.
setup_script_path_timeout() { write_script_word_fixture 'timeout 600 bash tools/ci/pull.sh'; }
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

# write_bare_make_job: track the Makefile written before and a job without a budget comment that
# runs a bare make.
write_bare_make_job() {
    mkdir -p .github/workflows
    printf '%s\n' 'jobs:' '  pull:' '    timeout-minutes: 31' '    steps:' '      - run: make' > .github/workflows/x.yml
    git add Makefile .github/workflows/x.yml
}
# setup_bare_make_first_target: a bare make runs the first target, which pulls.
setup_bare_make_first_target() {
    printf 'pull:\n\tpull_retry timeout 120 docker pull x\nother:\n\techo other\n' > Makefile
    write_bare_make_job
}
# setup_bare_make_default_goal: .DEFAULT_GOAL names the pulling target although it is not the first.
setup_bare_make_default_goal() {
    printf '.DEFAULT_GOAL := pull\nother:\n\techo other\npull:\n\tpull_retry timeout 120 docker pull x\n' > Makefile
    write_bare_make_job
}
# setup_bare_make_other_goal: .DEFAULT_GOAL names a target that does not pull, so the job needs no budget.
setup_bare_make_other_goal() {
    printf '.DEFAULT_GOAL := other\npull:\n\tpull_retry timeout 120 docker pull x\nother:\n\techo other\n' > Makefile
    write_bare_make_job
}

# write_make_job RUN BUDGET TIMEOUT: track the Makefile written before and a job that runs RUN, with
# budget comment BUDGET (empty: none) and timeout-minutes TIMEOUT.
write_make_job() {
    mkdir -p .github/workflows
    printf '%s\n' 'jobs:' '  pull:' > .github/workflows/x.yml
    if [ -n "$2" ]; then printf '%s\n' "$2" >> .github/workflows/x.yml; fi
    printf '%s\n' "    timeout-minutes: $3" '    steps:' "      - run: $1" >> .github/workflows/x.yml
    git add Makefile .github/workflows/x.yml
}
# write_submake_makefile: all runs pull as a prerequisite and again through a sub-make.
write_submake_makefile() { printf 'pull:\n\tpull_retry timeout 120 docker pull x\nall: pull\n\t$(MAKE) pull\n' > Makefile; }
# setup_submake_repeat_low: the sub-make runs pull a second time, so a one-pull budget is refused.
setup_submake_repeat_low() {
    write_submake_makefile
    write_make_job 'make all' '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min (make pull)' 31
}
# setup_submake_repeat_ok: a budget for both runs of pull passes.
setup_submake_repeat_ok() {
    write_submake_makefile
    write_make_job 'make all' '    # pull budget: 20 min + pull_retry worst case 22 min = 42 min (make pull)' 42
}
# setup_make_goals_shared_prereq: make a b is one process, so the shared prerequisite pull runs once.
setup_make_goals_shared_prereq() {
    printf 'pull:\n\tpull_retry timeout 120 docker pull x\na: pull\nb: pull\n' > Makefile
    write_make_job 'make a b' '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min (make pull)' 31
}
# setup_submake_recursive: a target that runs itself through a sub-make hits the job-wide target cap.
setup_submake_recursive() {
    printf 'loop:\n\t$(MAKE) loop\n' > Makefile
    write_make_job 'make loop' '' 10
}

# write_make_target_chain COUNT: track a Makefile chain t1 -> t2 -> ... -> tCOUNT of exactly COUNT
# targets (the last one has a recipe) and a job that runs make t1.
write_make_target_chain() {
    local idx=1
    mkdir -p .github/workflows
    : > Makefile
    while [ "$idx" -lt "$1" ]; do
        printf 't%s: t%s\n' "$idx" "$((idx + 1))" >> Makefile
        idx=$((idx + 1))
    done
    printf 't%s:\n\techo done\n' "$1" >> Makefile
    printf '%s\n' 'jobs:' '  pull:' '    timeout-minutes: 10' '    steps:' '      - run: make t1' > .github/workflows/x.yml
    git add Makefile .github/workflows/x.yml
}
# setup_make_target_cap: 65 chained Makefile targets exceed MAX_MAKE_TARGETS (64).
setup_make_target_cap() { write_make_target_chain 65; }
# setup_make_target_at_cap: exactly 64 chained Makefile targets are accepted.
setup_make_target_at_cap() { write_make_target_chain 64; }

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
# setup_workflow_env_quoted_tries: a double-quoted PULL_TRIES key is the same override.
setup_workflow_env_quoted_tries() {
    mkdir -p .github/workflows
    printf '%s\n' 'env:' '  "PULL_TRIES": "9"' 'jobs:' '  pull:' \
        '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min' \
        '    timeout-minutes: 31' '    steps:' \
        '      - run: pull_retry timeout 120 docker pull x' > .github/workflows/x.yml
    git add .github/workflows/x.yml
}
# setup_jobs_key_comment: jobs: and job keys with a trailing comment still open the job blocks.
setup_jobs_key_comment() {
    mkdir -p .github/workflows
    printf '%s\n' 'jobs: # all jobs' '  "pull": # the pull job' '    timeout-minutes: 31' '    steps:' \
        '      - run: pull_retry timeout 120 docker pull x' > .github/workflows/x.yml
    git add .github/workflows/x.yml
}

# write_step_scope_fixture WORKFLOW_ENV BUDGET TIMEOUT STEP...: track a workflow with an optional
# top-level env line pair WORKFLOW_ENV (empty: none), one pull job with budget comment BUDGET and
# timeout-minutes TIMEOUT, and the given step lines.
write_step_scope_fixture() {
    local wf_env=$1 budget=$2 minutes=$3
    shift 3
    mkdir -p .github/workflows
    : > .github/workflows/x.yml
    if [ -n "$wf_env" ]; then printf '%s\n' 'env:' "  $wf_env" >> .github/workflows/x.yml; fi
    printf '%s\n' 'jobs:' '  pull:' "$budget" "    timeout-minutes: $minutes" '    steps:' "$@" >> .github/workflows/x.yml
    git add .github/workflows/x.yml
}
# setup_step_env_wins_low: step B's env sets T to 600, so a budget for step A's T=120 is refused.
setup_step_env_wins_low() {
    write_step_scope_fixture '' '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min' 31 \
        '      - run: T=120' '      - env:' "          T: '600'" '        run: pull_retry timeout "$T" docker pull x'
}
# setup_step_env_wins_ok: the budget for 600 s attempts passes.
setup_step_env_wins_ok() {
    write_step_scope_fixture '' '    # pull budget: 20 min + pull_retry worst case 43 min = 63 min' 63 \
        '      - run: T=120' '      - env:' "          T: '600'" '        run: pull_retry timeout "$T" docker pull x'
}
# setup_step_other_assignment: T assigned only in another step's shell is unknown in this step.
setup_step_other_assignment() {
    write_step_scope_fixture '' '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min' 31 \
        '      - run: T=120' '      - run: pull_retry timeout "$T" docker pull x'
}
# setup_step_same_step_assignment: T assigned earlier in the same step resolves.
setup_step_same_step_assignment() {
    write_step_scope_fixture '' '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min' 31 \
        '      - run: |' '          T=120' '          pull_retry timeout "$T" docker pull x'
}
# setup_step_later_assignment: T assigned after its use in the same step is unknown at the use.
setup_step_later_assignment() {
    write_step_scope_fixture '' '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min' 31 \
        '      - run: |' '          pull_retry timeout "$T" docker pull x' '          T=120'
}
# setup_step_workflow_env: a workflow-level env value reaches every step.
setup_step_workflow_env() {
    write_step_scope_fixture 'T: 120' '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min' 31 \
        '      - run: pull_retry timeout "$T" docker pull x'
}
# setup_step_github_env_write: a step writing T to $GITHUB_ENV changes it for later steps, so T is unknown.
setup_step_github_env_write() {
    write_step_scope_fixture 'T: 120' '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min' 31 \
        '      - run: echo "T=600" >> "$GITHUB_ENV"' '      - run: pull_retry timeout "$T" docker pull x'
}

# write_run_scalar_fixture LINE...: track a workflow whose job pull has one step; LINE... start at line 4.
write_run_scalar_fixture() {
    mkdir -p .github/workflows
    printf '%s\n' 'jobs:' '  pull:' '    steps:' "$@" > .github/workflows/x.yml
    git add .github/workflows/x.yml
}
# setup_run_folded_pull: in run: >- the equally indented lines docker and pull alpine are one command.
setup_run_folded_pull() { write_run_scalar_fixture '      - run: >-' '          docker' '          pull alpine'; }
# setup_run_folded_pull_retry: a folded pull_retry command needs a job budget.
setup_run_folded_pull_retry() { write_run_scalar_fixture '      - run: >-' '          pull_retry timeout 120' '          docker pull x'; }
# setup_run_literal_lines: in run: | the same lines stay two commands, neither a pull.
setup_run_literal_lines() { write_run_scalar_fixture '      - run: |' '          docker' '          pull alpine'; }
# setup_run_folded_more_indented: a more-indented line keeps its line breaks in a folded block.
setup_run_folded_more_indented() { write_run_scalar_fixture '      - run: >-' '          docker' '            pull alpine'; }
# setup_run_plain_multiline: a plain scalar continued on the next line folds into one command.
setup_run_plain_multiline() { write_run_scalar_fixture '      - run: docker' '          pull alpine'; }
# setup_run_double_quoted_multiline: a double-quoted scalar continued on the next line folds too.
setup_run_double_quoted_multiline() { write_run_scalar_fixture '      - run: "docker' '          pull alpine"'; }
# setup_run_defaults_mapping: defaults: run: holds a mapping, not a command.
setup_run_defaults_mapping() {
    mkdir -p .github/workflows
    printf '%s\n' 'defaults:' '  run:' '    shell: docker pull alpine' 'jobs:' '  pull:' '    steps:' '      - run: echo ok' > .github/workflows/x.yml
    git add .github/workflows/x.yml
}

# write_buildx_caller_fixture STEP_TIMEOUT [PULL_B_TIMEOUT [PULL_MINUTES [PREFIX [SUFFIX]]]]: track the setup-buildx action
# (pulls of 120 s and PULL_B_TIMEOUT s, default 120, then a 300 s binfmt install) and one caller job whose
# budget declares PULL_MINUTES (default 22) of pulls; PREFIX and SUFFIX wrap the install command.
write_buildx_caller_fixture() {
    mkdir -p .github/actions/setup-buildx .github/workflows
    printf '%s\n' 'runs:' '  using: composite' '  steps:' \
        '    - shell: bash' '      run: |' \
        '        pull_retry timeout 120 docker pull a' \
        "        pull_retry timeout ${2:-120} docker pull b" \
        '    - shell: bash' \
        "      run: ${4:-}timeout 300 docker run --rm --privileged --pull never b --install all${5:-}" \
        '    - uses: docker/setup-buildx-action@v1' > .github/actions/setup-buildx/action.yml
    printf '%s\n' 'jobs:' '  build:' \
        "    # pull budget: 20 min + pull_retry worst case ${3:-22} min = $((20 + ${3:-22})) min" \
        "    timeout-minutes: $((20 + ${3:-22}))" '    steps:' \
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
# setup_buildx_caller_raised_pull_low: the action's second pull now takes 180 s, so 27 minutes is too short.
setup_buildx_caller_raised_pull_low() { write_buildx_caller_fixture '27' 180 26; }
# setup_buildx_caller_raised_pull_ok: the floor follows the action: 11 + 15 + 5 = 31 minutes.
setup_buildx_caller_raised_pull_ok() { write_buildx_caller_fixture '31' 180 26; }
# setup_buildx_caller_nested_low: the 300 s install inside bash -c still counts, so 26 minutes is too short.
setup_buildx_caller_nested_low() { write_buildx_caller_fixture '26' '' '' "bash -c '" "'"; }
# setup_buildx_caller_nested_ok: the same nested install at the 27 minute floor passes.
setup_buildx_caller_nested_ok() { write_buildx_caller_fixture '27' '' '' "bash -c '" "'"; }
# setup_buildx_caller_unknown_pull: a pull deadline the check cannot read leaves no floor to meet.
setup_buildx_caller_unknown_pull() { write_buildx_caller_fixture '27' '"$X"'; }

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
expect kill-after-low 1 'job pull pull budget expected 20 + 15 = 35 min' setup_kill_after_low
expect kill-after-ok 0 '1 budgeted jobs' setup_kill_after_ok
expect kill-after-short-ok 0 '1 budgeted jobs' setup_kill_after_short_ok
expect kill-after-unknown 1 'pull_retry without timeout N' setup_kill_after_unknown

expect run-pull-never-after-image 1 'download.sh:1: docker run without --pull never' setup_run_after_image
expect run-pull-never-before-image-ok 0 'download_retry_check: ok (0 downloads, 0 pulls, 3 runs)' setup_run_before_image_ok

expect echo-docker-clean 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_echo_docker_clean
expect timeout-unwrapped-pull 1 'download.sh:1: docker pull without pull_retry' setup_timeout_unwrapped_pull
expect else-pull 1 'download.sh:1: docker pull without pull_retry' setup_else_pull
expect comment-subst-clean 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_comment_subst
expect trailing-comment-subst 1 'download.sh:1: docker pull without pull_retry' setup_trailing_comment_subst
expect else-curl 1 'download.sh:1: curl download without --retry' setup_else_curl

expect subst-pull-retry-no-timeout 1 'pull_retry without timeout N' setup_subst_retry_no_timeout
expect subst-pull-retry-no-budget 1 'job pull pull budget needs exactly one comment' setup_subst_retry_no_budget
expect subst-pull-retry-budget-ok 0 '1 budgeted jobs' setup_subst_retry_budget_ok

expect dash-run-no-budget 1 'job pull pull budget needs exactly one comment' setup_dash_run_no_budget
expect dash-run-single-quoted-no-timeout 1 'pull_retry without timeout N' setup_dash_run_single_quoted
expect dash-run-double-quoted-no-timeout 1 'pull_retry without timeout N' setup_dash_run_double_quoted

expect buildx-prepull-second-job 1 '.github/workflows/x.yml:12: docker/setup-buildx-action step without a pull_retry pre-pull' setup_buildx_second_job

expect budget-unlisted-script 1 'job pull pull budget needs exactly one comment' setup_budget_unlisted_script
expect script-path-echoed-clean 0 'download_retry_check: ok (0 downloads, 1 pulls, 0 runs) (0 budgeted jobs)' setup_script_path_echoed
expect script-path-runner 1 'job pull pull budget needs exactly one comment' setup_script_path_runner
expect script-path-timeout 1 'job pull pull budget needs exactly one comment' setup_script_path_timeout
expect budget-script-missing-source 1 'job pull pull budget sources must be (tools/ci/pull.sh)' setup_budget_missing_source
expect budget-script-stale-source 1 'job pull pull budget sources must be (tools/ci/pull.sh)' setup_budget_stale_source
expect budget-make-script-missing 1 'job pull pull budget needs exactly one comment' setup_make_script_missing
expect budget-make-script-ok 0 '1 budgeted jobs' setup_make_script_ok
expect budget-make-prereq-chain-missing 1 'job pull pull budget needs exactly one comment' setup_make_chain_missing
expect budget-make-prereq-chain-ok 0 '1 budgeted jobs' setup_make_chain_ok
expect budget-make-target-cap 1 'job pull exceeds 64 make targets' setup_make_target_cap
expect submake-repeat-low 1 'job pull pull budget expected 20 + 22 = 42 min' setup_submake_repeat_low
expect submake-repeat-ok 0 '1 budgeted jobs' setup_submake_repeat_ok
expect make-goals-shared-prereq-ok 0 '1 budgeted jobs' setup_make_goals_shared_prereq
expect submake-recursive-cap 1 'job pull exceeds 64 make targets' setup_submake_recursive
expect bare-make-first-target 1 'job pull pull budget needs exactly one comment' setup_bare_make_first_target
expect bare-make-default-goal 1 'job pull pull budget needs exactly one comment' setup_bare_make_default_goal
expect bare-make-other-goal-clean 0 '(0 budgeted jobs)' setup_bare_make_other_goal
expect budget-make-target-at-cap 0 'download_retry_check: ok' setup_make_target_at_cap

expect budget-script-twice-low 1 'job pull pull budget expected 20 + 22 = 42 min' setup_script_twice_low
expect budget-script-twice-ok 0 '1 budgeted jobs' setup_script_twice_ok

expect budget-workflow-env-sets-tries 1 'workflow sets PULL_TRIES or PULL_WAIT' setup_workflow_env_tries
expect budget-workflow-env-quoted-tries 1 'workflow sets PULL_TRIES or PULL_WAIT' setup_workflow_env_quoted_tries
expect jobs-key-comment 1 'job pull pull budget needs exactly one comment' setup_jobs_key_comment

expect step-env-wins-low 1 'job pull pull budget expected 20 + 43 = 63 min' setup_step_env_wins_low
expect step-env-wins-ok 0 '1 budgeted jobs' setup_step_env_wins_ok
expect step-other-assignment 1 'x.yml:7: pull_retry without timeout N' setup_step_other_assignment
expect step-same-step-assignment-ok 0 '1 budgeted jobs' setup_step_same_step_assignment
expect step-later-assignment 1 'x.yml:7: pull_retry without timeout N' setup_step_later_assignment
expect step-workflow-env-ok 0 '1 budgeted jobs' setup_step_workflow_env
expect step-github-env-write 1 'x.yml:9: pull_retry without timeout N' setup_step_github_env_write

expect run-folded-pull 1 'x.yml:5: docker pull without pull_retry' setup_run_folded_pull
expect run-folded-pull-retry 1 'job pull pull budget needs exactly one comment' setup_run_folded_pull_retry
expect run-literal-lines-clean 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_run_literal_lines
expect run-folded-more-indented-clean 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_run_folded_more_indented
expect run-plain-multiline 1 'x.yml:4: docker pull without pull_retry' setup_run_plain_multiline
expect run-double-quoted-multiline 1 'x.yml:4: docker pull without pull_retry' setup_run_double_quoted_multiline
expect run-defaults-mapping-clean 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_run_defaults_mapping

expect buildx-caller-no-step-timeout 1 'job build step 1 using ./.github/actions/setup-buildx needs timeout-minutes >= 27' setup_buildx_caller_no_timeout
expect buildx-caller-low-step-timeout 1 'job build step 1 using ./.github/actions/setup-buildx needs timeout-minutes >= 27' setup_buildx_caller_low_timeout
expect buildx-caller-step-timeout-ok 0 '1 budgeted jobs' setup_buildx_caller_ok
expect buildx-caller-raised-pull-low 1 'job build step 1 using ./.github/actions/setup-buildx needs timeout-minutes >= 31' setup_buildx_caller_raised_pull_low
expect buildx-caller-raised-pull-ok 0 '1 budgeted jobs' setup_buildx_caller_raised_pull_ok
expect buildx-caller-unknown-pull 1 'needs timeout-minutes >= a deadline its action declares readably' setup_buildx_caller_unknown_pull

# setup_signal_budget OPTIONS: track a timeout whose options must establish a deadline.
setup_signal_budget() {
    setup_budget_job '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min' 31 \
        "pull_retry timeout $1 120 docker pull x"
}
# setup_signal_bound OPTIONS: charge both the initial duration and the final kill window.
setup_signal_bound() {
    setup_budget_job '    # pull budget: 20 min + pull_retry worst case 15 min = 35 min' 35 \
        "pull_retry timeout $1 120 docker pull x"
}
# setup_conditional_prepull GUARD: a conditional pre-pull cannot protect an unconditional action.
setup_conditional_prepull() {
    mkdir -p .github/actions/x
    printf '%s\n' 'runs:' '  using: composite' '  steps:' "    - if: $1" \
        '      run: pull_retry timeout 120 docker pull x' \
        '    - uses: docker/setup-buildx-action@v1' > .github/actions/x/action.yml
    git add .github/actions/x/action.yml
}
# setup_conditional_workflow GUARD: the same path rule applies to workflow steps.
setup_conditional_workflow() {
    setup_budget_ok
    printf '%s\n' "        if: $1" '      - uses: docker/setup-buildx-action@v1' >> .github/workflows/x.yml
    git add .github/workflows/x.yml
}
# setup_unconditional_before_skipped: a later skipped pull does not erase an earlier valid pull.
setup_unconditional_before_skipped() {
    setup_conditional_prepull '${{ false }}'
    sed ' /  steps:/a\
    - run: pull_retry timeout 120 docker pull x
' .github/actions/x/action.yml > .github/actions/x/new.yml
    mv .github/actions/x/new.yml .github/actions/x/action.yml
    git add .github/actions/x/action.yml
}
# setup_quoted_keys QUOTE: quote every mapping key, keeping the original fixture semantics.
setup_quoted_keys() {
    local quote=$1
    "$quoted_setup"
    python3 - "$quote" <<'PY'
import pathlib
import re
import sys
for path in pathlib.Path('.github').rglob('*.yml'):
    text = re.sub(r'^(\s*(?:-\s+)?)([\w-]+):',
                  lambda m: m[1] + sys.argv[1] + m[2] + sys.argv[1] + ':',
                  path.read_text(), flags=re.M)
    path.write_text(text)
PY
    git add .github
}
# setup_assignment_variant MUTATION: a mutation after a literal makes the deadline unknown.
setup_assignment_variant() {
    local source
    printf -v source '%s\n' 'T=120' "          $1" '          pull_retry timeout "$T" docker pull x'
    setup_budget_job '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min' 31 \
        "$source"
}
# setup_assignment_script MUTATION: shell-file constants obey the same invalidation rules.
setup_assignment_script() {
    local source
    printf -v source '%s\n' 'T=120' "$1" 'pull_retry timeout "$T" docker pull x'
    setup_command "$source"
}
# setup_late_github_env WRITE: a later write must not invalidate an earlier step's deadline.
setup_late_github_env() {
    write_step_scope_fixture 'T: 120' '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min' 31 \
        '      - run: pull_retry timeout "$T" docker pull x' "      - run: $1"
}
# setup_same_step_github_env: exported environment changes only after the writing step finishes.
setup_same_step_github_env() {
    write_step_scope_fixture 'T: 120' '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min' 31 \
        '      - run: |' '          echo "T=600" >> "$GITHUB_ENV"' \
        '          pull_retry timeout "$T" docker pull x'
}
# setup_make_scope OPTIONS: a foreign file or directory cannot select the root default goal.
setup_make_scope() {
    mkdir -p child
    printf 'first:\n\techo ready\n' > child/Makefile
    printf 'pull:\n\tpull_retry timeout 120 docker pull x\n' > Makefile
    setup_budget_job '' 31 "make $1"
    git add Makefile
}
# setup_default_reset ASSIGNMENT: an empty default restarts selection at the following target.
setup_default_reset() {
    printf 'first:\n\techo ready\n%s\npull:\n\tpull_retry timeout 120 docker pull x\n' "$1" > Makefile
    write_bare_make_job
}
# setup_report_argument COMMAND: an ordinary script prints its data argument and never executes it.
setup_report_argument() {
    write_script_word_fixture "$1"
    printf '%s\n' 'printf "%s\n" "$1"' > tools/ci/report.sh
    git add tools/ci/report.sh
}
# setup_planted_argument COMMAND: only planted.sh's second argument is an executed script.
setup_planted_argument() {
    setup_report_argument "$1"
    mkdir -p tools/e2e
    printf '%s\n' 'script=$2' 'shift 2' '[ "$#" -gt 0 ] || exit 1' 'for case in "$@"; do bash "$script"; done' 'bash "$script"' > tools/e2e/planted.sh
    git add tools/e2e/planted.sh
}
# setup_inline_pull: inline run keys must reach the Docker policy check after YAML decoding.
setup_inline_pull() { write_run_scalar_fixture '      - run: docker pull x'; }
# setup_inline_run: inline run keys must reach the implicit image-pull policy check.
setup_inline_run() { write_run_scalar_fixture '      - run: docker run x'; }
# setup_inline_deadline: inline run keys must reach the retry deadline check.
setup_inline_deadline() { write_run_scalar_fixture '      - run: pull_retry docker pull x'; }
# setup_planted_budget: the runner's case run and clean run both consume retry budgets.
setup_planted_budget() {
    setup_planted_argument 'bash tools/e2e/planted.sh PLANT tools/ci/pull.sh bad:message'
    setup_budget_job '    # pull budget: 20 min + pull_retry worst case 22 min = 42 min (tools/ci/pull.sh)' 42 \
        "bash tools/e2e/planted.sh PLANT tools/ci/pull.sh bad:message ${1:-}"
}
# setup_default_clear_at_end: no subsequent rule means there is no default goal to expand.
setup_default_clear_at_end() {
    printf 'pull:\n\tpull_retry timeout 120 docker pull x\n.DEFAULT_GOAL :=\n' > Makefile
    write_bare_make_job
}
# setup_escaped_key STYLE: encode structural YAML keys with supported hexadecimal escapes.
setup_escaped_key() {
    "$quoted_setup"
    python3 - "$1" <<'PY'
import pathlib
import re
import sys
style = sys.argv[1]
width = {'x': 2, 'u': 4, 'U': 8}[style]
keys = 'jobs|steps|run|uses|env|timeout-minutes|if|name'
for path in pathlib.Path('.github').rglob('*.yml'):
    def replace(match):
        """Encode a structural mapping key without changing the value."""
        escaped = ''.join(chr(92) + style + format(ord(c), f'0{width}x') for c in match[2])
        return match[1] + '"' + escaped + '" :'
    path.write_text(re.sub(r'^(\s*(?:-\s+)?)(' + keys + '):', replace, path.read_text(), flags=re.M))
PY
    git add .github
}

for sig in CONT STOP TSTP TTIN TTOU CHLD CLD URG WINCH 0; do
    expect "signal-$sig" 1 'pull_retry without timeout N' setup_signal_budget "--signal=$sig"
    expect "signal-kill-bound-$sig" 0 '1 budgeted jobs' setup_signal_bound "--signal=$sig -k60"
done
for style in x u U; do
    quoted_setup=setup_inline_pull
    expect "escaped-inline-pull-$style" 1 'docker pull without pull_retry' setup_escaped_key "$style"
    quoted_setup=setup_budget_missing
    expect "escaped-jobs-budget-$style" 1 'pull budget needs exactly one comment' setup_escaped_key "$style"
    quoted_setup=setup_buildx_no_prepull
    expect "escaped-uses-buildx-$style" 1 'step without a pull_retry pre-pull' setup_escaped_key "$style"
    quoted_setup=setup_step_workflow_env
    expect "escaped-env-steps-$style" 0 '1 budgeted jobs' setup_escaped_key "$style"
done
# Signal numbers come from the host, never from an architecture-specific literal table.
for sig in CONT STOP TSTP TTIN TTOU CHLD URG WINCH; do
    expect "signal-number-$sig" 1 'pull_retry without timeout N' setup_signal_budget "-s $(kill -l "$sig")"
done
for opt in '--signal CONT' '-sCONT' '-vsCONT' '-ps CONT' '--signal=SIGCONT' '--signal=cont'; do
    expect "signal-spelling-${opt// /_}" 1 'pull_retry without timeout N' setup_signal_budget "$opt"
done
for opt in '--signal=CONT --kill-after=60' '-sCONT -k60' '-vsCONT -vk60' '--signal CONT --kill-after 60'; do
    expect "signal-bound-${opt// /_}" 0 '1 budgeted jobs' setup_signal_bound "$opt"
done
expect signal-zero-kill 1 'pull_retry without timeout N' setup_signal_budget '--signal=CONT -k0'
expect signal-overridden-unsafe 1 'pull_retry without timeout N' setup_signal_budget '-sTERM -sCONT'
expect signal-overridden-safe 0 '1 budgeted jobs' setup_signal_budget '-sCONT -sTERM'
expect kill-after-last-value 0 '1 budgeted jobs' setup_signal_bound '-k120 -k60'
expect kill-after-disabled 1 'pull_retry without timeout N' setup_signal_budget '-sCONT -k60 -k0'
expect terminating-zero-kill 0 '1 budgeted jobs' setup_signal_budget '-sTERM -k0'
expect signal-bound-underbudget 1 'pull budget expected 20 + 15 = 35' setup_signal_budget '-sCONT -k60'

for guard in 'false' '${{ false }}' '${{ inputs.pull }}'; do
    expect "conditional-action-${guard// /_}" 1 'step without a pull_retry pre-pull' setup_conditional_prepull "$guard"
    expect "conditional-workflow-${guard// /_}" 1 'step without a pull_retry pre-pull' setup_conditional_workflow "$guard"
done
expect unconditional-before-skipped 0 'download_retry_check: ok' setup_unconditional_before_skipped
expect unconditional-true 0 'download_retry_check: ok' setup_conditional_prepull '${{ true }}'

for quote in "'" '"'; do
    quoted_setup=setup_inline_pull
    expect "quoted-inline-pull-$quote" 1 'docker pull without pull_retry' setup_quoted_keys "$quote"
    quoted_setup=setup_inline_run
    expect "quoted-inline-run-$quote" 1 'docker run without --pull never' setup_quoted_keys "$quote"
    quoted_setup=setup_inline_deadline
    expect "quoted-inline-deadline-$quote" 1 'pull_retry without timeout N' setup_quoted_keys "$quote"
    quoted_setup=setup_pull_workflow
    expect "quoted-run-pull-$quote" 1 'docker pull without pull_retry' setup_quoted_keys "$quote"
    quoted_setup=setup_budget_no_timeout
    expect "quoted-run-deadline-$quote" 1 'pull_retry without timeout N' setup_quoted_keys "$quote"
    quoted_setup=setup_budget_missing
    expect "quoted-jobs-budget-$quote" 1 'pull budget needs exactly one comment' setup_quoted_keys "$quote"
    quoted_setup=setup_buildx_no_prepull
    expect "quoted-uses-buildx-$quote" 1 'step without a pull_retry pre-pull' setup_quoted_keys "$quote"
    quoted_setup=setup_qemu_action
    expect "quoted-uses-qemu-$quote" 1 'docker/setup-qemu-action pulls its image again' setup_quoted_keys "$quote"
    quoted_setup=setup_step_workflow_env
    expect "quoted-env-timeout-steps-$quote" 0 '1 budgeted jobs' setup_quoted_keys "$quote"
    quoted_setup=setup_budget_action_ok
    expect "quoted-local-action-$quote" 0 '1 budgeted jobs' setup_quoted_keys "$quote"
    quoted_setup=setup_buildx_caller_low_timeout
    expect "quoted-caller-timeout-$quote" 1 'needs timeout-minutes >= 27' setup_quoted_keys "$quote"
    quoted_setup=setup_run_folded_pull
    expect "quoted-folded-run-$quote" 1 'docker pull without pull_retry' setup_quoted_keys "$quote"
done

for mutation in 'T+=0' 'export T+=0' 'declare T+=0' 'readonly T+=0' 'T[0]=600' 'T[0]+=0' '((T += 480))' '((T -= 10))' '((T *= 5))' '((T /= 2))' '((T %= 70))' '((T <<= 1))' '((T >>= 1))' '((T &= 60))' '((T |= 600))' '((T ^= 600))' '((T++))' '((++T))' '((T--))' '((--T))' 'let "T <<= 2"' 'read T' 'read -r T' 'unset T' 'printf -v T %s 600' 'echo "$((T += 480))"'; do
    expect "assignment-step-${mutation// /_}" 1 'pull_retry without timeout N' setup_assignment_variant "$mutation"
    expect "assignment-script-${mutation// /_}" 1 'pull_retry without timeout N' setup_assignment_script "$mutation"
done
for write in 'echo "T=600" >> "$GITHUB_ENV"' 'printf "%s\n" "T=600" >> "${GITHUB_ENV}"' 'cat values >> "$GITHUB_ENV"'; do
    expect "env-after-step-${write// /_}" 0 '1 budgeted jobs' setup_late_github_env "$write"
done
expect env-after-own-step 0 '1 budgeted jobs' setup_same_step_github_env

for opts in '-f child/Makefile' '-fchild/Makefile' '--file child/Makefile' '--file=child/Makefile' '--makefile child/Makefile' '--makefile=child/Makefile' '-C child' '-Cchild' '--directory child' '--directory=child' '-C ..' '-C..' '-f Makefile -f child/Makefile' '-sfchild/Makefile' '-sCchild' '-f' '--file' '-C' '--directory'; do
    expect "foreign-make-${opts// /_}" 0 '(0 budgeted jobs)' setup_make_scope "$opts"
done
for opts in '-f ./Makefile' '-f./Makefile' '--file=./Makefile' '--makefile ./Makefile' '-C .' '-C./' '--directory=.' '--directory ./' '-sf./Makefile' '-sC./' '-C child -C ..' '--directory child --directory ..' '--'; do
    expect "root-make-${opts// /_}" 1 'pull budget needs exactly one comment' setup_make_scope "$opts"
done
for opts in '--old-file ignored' '--assume-old ignored' '--new-file ignored' '--what-if ignored' '--assume-new ignored' '--include-dir include'; do
    expect "make-option-operand-${opts// /_}" 1 'pull budget needs exactly one comment' setup_make_scope "$opts"
done
for assignment in '.DEFAULT_GOAL :=' '.DEFAULT_GOAL =' '.DEFAULT_GOAL ::=' '.DEFAULT_GOAL :::='; do
    expect "default-reset-${assignment// /_}" 1 'pull budget needs exactly one comment' setup_default_reset "$assignment"
done
expect default-conditional-keeps-first 0 '(0 budgeted jobs)' setup_default_reset '.DEFAULT_GOAL ?= pull'
expect default-append-empty-keeps-first 0 '(0 budgeted jobs)' setup_default_reset '.DEFAULT_GOAL +='
expect default-clear-at-end 0 '(0 budgeted jobs)' setup_default_clear_at_end
for command in 'bash tools/ci/report.sh tools/ci/pull.sh' 'sh tools/ci/report.sh tools/ci/pull.sh' './tools/ci/report.sh tools/ci/pull.sh' 'timeout 5 bash tools/ci/report.sh tools/ci/pull.sh'; do
    expect "script-data-${command// /_}" 0 '(0 budgeted jobs)' setup_report_argument "$command"
done
expect planted-script-executed 1 'pull budget needs exactly one comment' setup_planted_argument 'bash tools/e2e/planted.sh PLANT tools/ci/pull.sh bad:message'
expect planted-data-not-executed 0 '(0 budgeted jobs)' setup_planted_argument 'bash tools/e2e/planted.sh PLANT tools/ci/report.sh tools/ci/pull.sh'
expect planted-no-cases 0 '(0 budgeted jobs)' setup_planted_argument 'bash tools/e2e/planted.sh PLANT tools/ci/pull.sh'
expect planted-both-runs-budget 0 '1 budgeted jobs' setup_planted_budget
expect planted-redirect-budget 0 '1 budgeted jobs' setup_planted_budget '> output.log'
for opts in '-s' '-es' '-n' '--dump-strings' '--help'; do
    expect "launcher-data-$opts" 0 '(0 budgeted jobs)' setup_report_argument "bash $opts tools/ci/pull.sh"
done
for opts in '--norc' '--noprofile' '--posix' '-o errexit' '--'; do
    expect "launcher-script-${opts// /_}" 1 'pull budget needs exactly one comment' setup_report_argument "bash $opts tools/ci/pull.sh"
done

# setup_shell_line LINE: track a shell script holding LINE.
setup_shell_line() {
    printf '%s\n' "$1" > run.sh
    git add run.sh
}
# setup_quoted_separator: a quoted ; is data, so printf prints it and docker pull never runs.
setup_quoted_separator() { setup_shell_line "printf '%s\\n' ';' docker pull x"; }
# setup_real_separator: an unquoted ; ends the printf, so the docker pull runs unprotected.
setup_real_separator() { setup_shell_line "printf '%s\\n' ready; docker pull x"; }
# setup_escaped_separator: a backslash-escaped ; is data as well.
setup_escaped_separator() { setup_shell_line "printf '%s\\n' \\; docker pull x"; }
# setup_dash_c_script_operand COMMAND: track a pull job whose only step runs COMMAND, no budget comment.
setup_dash_c_script_operand() {
    mkdir -p .github/workflows
    printf '%s\n' 'jobs:' '  pull:' '    timeout-minutes: 31' '    steps:' "      - run: $1" > .github/workflows/x.yml
    git add .github/workflows/x.yml
}
# setup_yaml_newline_comment: the line break a double-quoted YAML escape decodes ends the shell comment.
setup_yaml_newline_comment() {
    mkdir -p .github/workflows
    printf '%s\n' 'jobs:' '  pull:' '    steps:' '      - run: "echo ready # note\n docker pull x"' > .github/workflows/x.yml
    git add .github/workflows/x.yml
}
# setup_yaml_newline_single: a single-quoted scalar decodes no line break, so its comment hides the rest.
setup_yaml_newline_single() {
    write_run_scalar_fixture "      - run: 'echo ready # note docker pull x'"
}
# setup_deep_jobs: job ids indented four spaces under jobs: are still jobs.
setup_deep_jobs() {
    mkdir -p .github/workflows
    printf '%s\n' 'jobs:' '    pull:' '        timeout-minutes: 31' '        steps:' \
        '          - run: pull_retry timeout 120 docker pull x' > .github/workflows/x.yml
    git add .github/workflows/x.yml
}
# setup_deep_jobs_budget: the same job with its budget comment at the job's own indent passes.
setup_deep_jobs_budget() {
    mkdir -p .github/workflows
    printf '%s\n' 'jobs:' '    pull:' \
        '        # pull budget: 20 min + pull_retry worst case 11 min = 31 min' \
        '        timeout-minutes: 31' '        steps:' \
        '          - run: pull_retry timeout 120 docker pull x' > .github/workflows/x.yml
    git add .github/workflows/x.yml
}
# setup_script_later_constant ORDER: pull.sh prices its pull with T; ORDER says whether T=120 comes before or after.
setup_script_later_constant() {
    mkdir -p tools/ci
    if [ "$1" = after ]; then
        printf '%s\n' 'pull_retry timeout "$T" docker pull x' 'T=120' > tools/ci/pull.sh
    else
        printf '%s\n' 'T=120' 'pull_retry timeout "$T" docker pull x' > tools/ci/pull.sh
    fi
    git add tools/ci/pull.sh
}
# setup_timeout_make: a make call under timeout still runs make, so its pull needs a budget.
setup_timeout_make() {
    printf 'pull:\n\tpull_retry timeout 120 docker pull x\n' > Makefile
    write_make_job 'timeout 600 make pull' "$1" 31
}
# setup_source_override "KIND ASSIGNMENT": a pulling script, Makefile or local action with its own
# PULL_TRIES / PULL_WAIT.
setup_source_override() {
    local assignment=${1#* }
    case ${1%% *} in
    script) mkdir -p tools/ci && printf '%s\n' "$assignment pull_retry timeout 120 docker pull x" > tools/ci/pull.sh && git add tools/ci/pull.sh ;;
    make) printf 'pull:\n\t%s pull_retry timeout 120 docker pull x\n' "$assignment" > Makefile && git add Makefile ;;
    action)
        mkdir -p .github/actions/x
        printf '%s\n' 'runs:' '  using: composite' '  steps:' '    - shell: bash' "      env: { $assignment }" \
            '      run: pull_retry timeout 120 docker pull x' > .github/actions/x/action.yml
        git add .github/actions/x/action.yml ;;
    esac
}
# setup_source_default_expansion: reading ${PULL_TRIES:-4} is no override.
setup_source_default_expansion() {
    mkdir -p tools/ci
    printf '%s\n' 'echo "${PULL_TRIES:-4}"' 'pull_retry timeout 120 docker pull x' > tools/ci/pull.sh
    git add tools/ci/pull.sh
}
# setup_source_constant_override: an override that names a file constant within the policy is allowed.
setup_source_constant_override() {
    mkdir -p tools/ci
    printf '%s\n' 'readonly TRIES=3' 'PULL_TRIES="$TRIES" pull_retry timeout 120 docker pull x' > tools/ci/pull.sh
    git add tools/ci/pull.sh
}

expect quoted-separator-data 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_quoted_separator
expect real-separator-pull 1 'run.sh:1: docker pull without pull_retry' setup_real_separator
expect escaped-separator-data 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_escaped_separator
expect dash-c-script-operand-data 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_dash_c_script_operand "bash report.sh -c 'docker pull x'"
expect dash-c-cluster-payload 1 'x.yml:5: docker pull without pull_retry' setup_dash_c_script_operand "bash -ec 'docker pull x'"
expect dash-c-option-then-payload 1 'x.yml:5: docker pull without pull_retry' setup_dash_c_script_operand "bash -o pipefail -c 'docker pull x'"
expect dash-c-long-flag-payload 1 'x.yml:5: docker pull without pull_retry' setup_dash_c_script_operand "bash --norc -c 'docker pull x'"
expect yaml-newline-ends-comment 1 'x.yml:4: docker pull without pull_retry' setup_yaml_newline_comment
expect yaml-single-quote-comment-hides 0 'download_retry_check: ok (0 downloads, 0 pulls, 0 runs)' setup_yaml_newline_single
expect deep-jobs-missing-budget 1 'pull budget needs exactly one comment' setup_deep_jobs
expect deep-jobs-budget-ok 0 '1 budgeted jobs' setup_deep_jobs_budget
expect script-later-constant 1 'tools/ci/pull.sh:1: pull_retry without timeout N' setup_script_later_constant after
expect script-earlier-constant 0 'download_retry_check: ok' setup_script_later_constant before
expect timeout-make-needs-budget 1 'pull budget needs exactly one comment' setup_timeout_make ''
expect timeout-make-budget-ok 0 '1 budgeted jobs' setup_timeout_make '    # pull budget: 20 min + pull_retry worst case 11 min = 31 min (make pull)'
expect script-override-tries 1 'tools/ci/pull.sh:1: PULL_TRIES override is not a value within the pull_retry policy (4)' setup_source_override 'script PULL_TRIES=9'
expect script-override-wait 1 'tools/ci/pull.sh:1: PULL_WAIT override is not a value within the pull_retry policy (15)' setup_source_override 'script PULL_WAIT=600'
expect script-override-unknown 1 'PULL_TRIES override is not a value within the pull_retry policy' setup_source_override 'script PULL_TRIES="$N"'
expect script-override-shorter-ok 0 'download_retry_check: ok' setup_source_override 'script PULL_TRIES=3'
expect make-recipe-override 1 'Makefile:2: PULL_TRIES override is not a value within the pull_retry policy' setup_source_override 'make PULL_TRIES=9'
expect action-override-yaml 1 'action.yml:5: PULL_TRIES override is not a value within the pull_retry policy' setup_source_override 'action PULL_TRIES: 9'
expect source-default-expansion-ok 0 'download_retry_check: ok' setup_source_default_expansion
expect source-constant-override-ok 0 'download_retry_check: ok' setup_source_constant_override
expect buildx-caller-nested-timeout-low 1 'needs timeout-minutes >= 27' setup_buildx_caller_nested_low
expect buildx-caller-nested-timeout-ok 0 '1 budgeted jobs' setup_buildx_caller_nested_ok

# Check retained constants directly: output-sized state, independent of unrelated assignments/no-ops.
if run_bounded "$CHECK_SECONDS" python3 -I - "$check" <<'PY'
import importlib.util
import signal
import sys
spec = importlib.util.spec_from_file_location('checker', sys.argv[1])
checker = importlib.util.module_from_spec(spec)
spec.loader.exec_module(checker)
failed = False
signals = ['TERM', 'KILL', str(signal.SIGTERM)]
if hasattr(signal, 'SIGRTMIN'):
    signals += ['RTMIN', 'RTMAX', 'RTMIN+1', 'RTMAX-1', str(signal.SIGRTMIN + 1)]
for name in signals:
    result = checker.parse_timeout(['timeout', '--signal=' + name, '120', 'docker', 'pull', 'x'], {})
    if result != (120, 3):
        print(f'FAIL terminating-signal-{name}: {result}')
        failed = True
    else:
        print(f'ok   terminating-signal-{name}')
operands = [(1, ': "$UNUSED"'), (2, 'pull_retry timeout -- "$T" docker pull x'),
            (3, 'pull_retry timeout -vk"$K" "$T" docker pull x'),
            (4, 'out="$(pull_retry timeout --kill-after=${K} ${T} docker pull x)"')]
resolved = checker.step_line_constants(operands, {'T': 120, 'K': 60, 'UNUSED': 999})
expected = {2: {'T': 120}, 3: {'T': 120, 'K': 60}, 4: {'T': 120, 'K': 60}}
if resolved != expected:
    print(f'FAIL constants-operands: {resolved}')
    failed = True
else:
    print('ok   constants-operands')
original = checker.assigned_value
calls = 0
def counted(*args):
    """Count constant resolution work independently of the retained-result assertion."""
    global calls
    calls += 1
    return original(*args)
checker.assigned_value = counted
for size in (500, 1000):
    calls = 0
    runs = list(enumerate([f'V{i}=120' for i in range(size)] + [':'] * size +
                          ['pull_retry timeout "$V0" docker pull x'], 1))
    result = checker.step_line_constants(runs, {})
    retained = sum(map(len, result.values()))
    print(f'constants-sparse-{size}: retained={retained}, resolutions={calls}', flush=True)
    if retained != 1 or calls != 1 or result[2 * size + 1] != {'V0': 120}:
        failed = True
if failed:
    sys.exit(1)
print('ok   constants-sparse')
PY
then :; else failed=1; fi
if [ "$failed" -eq 0 ]; then
    echo "download_retry_check: all cases passed"
fi
exit "$failed"
