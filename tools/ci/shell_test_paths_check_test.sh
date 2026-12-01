#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Unit tests for shell_test_paths_check.py and abs_command in test_lib.sh.
# shellcheck disable=SC2016 # Fixture text must stay literal shell source.
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
check=$HERE/shell_test_paths_check.py
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cv='command -v'

# shellcheck source=tools/ci/test_lib.sh
. "$HERE/test_lib.sh"

# setup_capture: a $(...) capture on physical line 2.
setup_capture() {
    track a_test.sh '#!/bin/sh' 'go_bin="$(command -v go)"'
}

# setup_backtick: a backtick capture.
setup_backtick() {
    track a_test.sh 'go_bin=`command -v go`'
}

# setup_stderr_only: stderr to /dev/null still keeps the captured stdout.
setup_stderr_only() {
    track a_test.sh 'p="$(command -v python3 2>/dev/null)"'
}

# setup_bare_capture: an unquoted capture in an if condition.
setup_bare_capture() {
    track a_test.sh 'if ! p=$(command -v python3.10); then exit 1; fi'
}

# setup_continued: the capture spans a backslash continuation.
setup_continued() {
    # shellcheck disable=SC1003 # Fixture line 1 ends in a backslash continuation.
    track a_test.sh 'g="$(command \' '  -v go)"'
}

# setup_count: two captures, two findings.
setup_count() {
    track a_test.sh 'a="$(command -v go)"' 'b="$(command -v git)"'
}

# setup_presence: a presence test with stdout to /dev/null is allowed.
setup_presence() {
    track a_test.sh 'if command -v go >/dev/null 2>&1; then :; fi'
}

# setup_presence_spaced: a space before /dev/null is allowed.
setup_presence_spaced() {
    track a_test.sh 'if ! command -v git > /dev/null 2>&1; then exit 1; fi'
}

# setup_presence_stderr_first: stderr redirected before stdout is allowed.
setup_presence_stderr_first() {
    track a_test.sh 'command -v go 2>/dev/null >/dev/null || exit 1'
}

# setup_comment: a commented capture is not scanned.
setup_comment() {
    track a_test.sh '# go_bin="$(command -v go)"'
}

# setup_single_quoted: a capture inside single quotes is fixture text.
setup_single_quoted() {
    track a_test.sh "printf '%s\\n' 'x=\$($cv go)'"
}

# setup_lookalike: abs_command is the helper, not a capture.
setup_lookalike() {
    track a_test.sh 'g="$(abs_command go)"'
}

# setup_not_test: a script outside the *_test.sh scope.
setup_not_test() {
    track tools/x.sh 'g="$(command -v go)"'
}

# setup_testdata: a test script under tools/**/testdata is a fixture.
setup_testdata() {
    track tools/ci/testdata/a_test.sh 'g="$(command -v go)"'
}

# setup_untracked: an untracked test script is not scanned.
setup_untracked() {
    printf '%s\n' 'g="$(command -v go)"' > a_test.sh
}

# setup_read_error: a tracked script deleted from the tree cannot be read.
setup_read_error() {
    track a_test.sh 'g="$(command -v go)"'
    rm a_test.sh
}

run_repo_case capture 1 setup_capture 'a_test.sh:2: command -v output used'
run_repo_case backtick 1 setup_backtick 'a_test.sh:1: command -v output used'
run_repo_case stderr-only 1 setup_stderr_only 'a_test.sh:1: command -v output used'
run_repo_case bare-capture 1 setup_bare_capture 'a_test.sh:1: command -v output used'
run_repo_case continued 1 setup_continued 'a_test.sh:1: command -v output used'
run_repo_case count 1 setup_count 'shell_test_paths_check: 2 command -v capture(s)'
run_repo_case presence 0 setup_presence 'shell_test_paths_check: ok (1 test scripts)'
run_repo_case presence-spaced 0 setup_presence_spaced 'shell_test_paths_check: ok (1 test scripts)'
run_repo_case presence-stderr-first 0 setup_presence_stderr_first 'shell_test_paths_check: ok (1 test scripts)'
run_repo_case comment 0 setup_comment 'shell_test_paths_check: ok (1 test scripts)'
run_repo_case single-quoted 0 setup_single_quoted 'shell_test_paths_check: ok (1 test scripts)'
run_repo_case lookalike 0 setup_lookalike 'shell_test_paths_check: ok (1 test scripts)'
run_repo_case not-test 0 setup_not_test 'shell_test_paths_check: ok (0 test scripts)'
run_repo_case testdata 0 setup_testdata 'shell_test_paths_check: ok (0 test scripts)'
run_repo_case untracked 0 setup_untracked 'shell_test_paths_check: ok (0 test scripts)'
run_repo_case read-error 2 setup_read_error 'shell_test_paths_check: cannot run:'

mkdir -p "$work/abs/bin"
printf '%s\n' '#!/bin/sh' > "$work/abs/bin/tool"
chmod +x "$work/abs/bin/tool"
abs_dir=$(cd "$work/abs" && pwd)

# abs_case NAME WANT_RC NEEDLE GOT GOT_RC: holds one abs_command result to
# WANT_RC and NEEDLE; a passing rc 0 result must also start with /.
abs_case() {
    check_case "$1" "$2" "$5" "$3" "$4"
    if [ "$5" -eq 0 ]; then
        case "$4" in
            /*) ;;
            *)
                printf 'FAIL %s: not absolute: %s\n' "$1" "$4" >&2
                exit 1
                ;;
        esac
    fi
    echo "ok   $1"
}

status=0
got=$(cd "$abs_dir" && PATH="bin:$PATH" abs_command tool) || status=$?
abs_case abs-relative-entry 0 "$abs_dir/bin/tool" "$got" "$status"

status=0
got=$(cd "$abs_dir" && shopt -s expand_aliases && alias g='/usr/bin/git status' && abs_command g) || status=$?
abs_case abs-alias-slash 1 "" "$got" "$status"

status=0
got=$(cd "$abs_dir" && abs_command cd) || status=$?
abs_case abs-builtin 1 "" "$got" "$status"

status=0
got=$(cd "$abs_dir" && abs_command no-such-tool-shellcmdv) || status=$?
abs_case abs-missing 127 "" "$got" "$status"

status=0
got=$(cd "$abs_dir/bin" && PATH=":$PATH" abs_command tool) || status=$?
abs_case abs-empty-entry 0 "$abs_dir/bin/tool" "$got" "$status"

status=0
got=$(cd "$abs_dir" && PATH="./bin:$PATH" abs_command tool) || status=$?
abs_case abs-dot-entry 0 "$abs_dir/bin/tool" "$got" "$status"
if [ "$got" != "$abs_dir/bin/tool" ]; then
    printf 'FAIL abs-dot-entry: got %s, want %s\n' "$got" "$abs_dir/bin/tool" >&2
    exit 1
fi

echo "shell_test_paths_check_test: all cases passed"
