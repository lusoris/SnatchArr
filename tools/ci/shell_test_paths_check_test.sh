#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Unit tests for shell_test_paths_check.py, and abs_command and file_sha256 in test_lib.sh.
# SHELL_TEST_PATHS_CHECK and TEST_LIB override the files under test for mutation runs.
# shellcheck disable=SC2016 # Fixture text must stay literal shell source.
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
REPO_ROOT=$(cd "$HERE/../.." && pwd)
check=${SHELL_TEST_PATHS_CHECK:-$HERE/shell_test_paths_check.py}
test_lib=${TEST_LIB:-$HERE/test_lib.sh}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cv='command -v'

# shellcheck source=tools/ci/test_lib.sh
. "$test_lib"
ensure_shell_parser_python

# run_parser_case NAME WANT_RC SETUP NEEDLE...: builds a fresh repository at
# $work/NAME, runs SETUP inside it, runs `"$SHELL_PARSER_PYTHON_BIN" -I $check --root`
# on it, and holds the exit code to WANT_RC and the output to each NEEDLE.
run_parser_case() {
    local case_name=$1 case_want=$2 case_setup=$3
    shift 3
    local case_dir="$work/$case_name" case_status=0 case_out case_needle
    new_repo "$case_dir"
    (cd "$case_dir" && "$case_setup")
    case_out=$(run_bounded 120 "$SHELL_PARSER_PYTHON_BIN" -I "$check" --root "$case_dir" 2>&1) || case_status=$?
    for case_needle in "$@"; do
        check_case "$case_name" "$case_want" "$case_status" "$case_needle" "$case_out"
    done
    echo "ok   $case_name"
}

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

# setup_attached_redirect: attached >/dev/null redirect without space passes (C1Bh, C18T, EXtT).
setup_attached_redirect() {
    track a_test.sh 'if command -v go>/dev/null; then :; fi'
}

# setup_double_quoted_text: literal text in double quotes passes (C1Bm, EXtT).
setup_double_quoted_text() {
    track a_test.sh 'printf '\''%s\n'\'' "use command -v git"'
}

# setup_double_quoted_subst: command substitution inside double quotes is still caught (C1Bm).
setup_double_quoted_subst() {
    track a_test.sh 'printf '\''%s\n'\'' "got $(command -v git)"'
}

# setup_ansi_c_quote: '#' inside ANSI-C $'...' does not hide later code (C1Bq).
setup_ansi_c_quote() {
    cat << 'EOF' > a_test.sh
printf '%s\n' $'it\'s # text'; p=$(command -v git)
EOF
    git add a_test.sh
}

# setup_separate_redirect: redirect on a separate statement does not cover command -v (C18r).
setup_separate_redirect() {
    track a_test.sh 'p=$(command -v sh 2>/dev/null; >/dev/null)'
}

# setup_overridden_redirect: later redirect away from /dev/null is a finding (C18r).
setup_overridden_redirect() {
    track a_test.sh 'command -v sh >/dev/null >captured'
}

# setup_dup_self: 1>&1 after >/dev/null keeps fd1 on /dev/null and passes (EXtL).
setup_dup_self() {
    track a_test.sh 'p=$(command -v go >/dev/null 1>&1)'
}

# setup_dup_err_before_devnull: 2>&1 before >/dev/null still leaves fd1 on /dev/null.
setup_dup_err_before_devnull() {
    track a_test.sh 'command -v go 2>&1 >/dev/null'
}

# setup_stdout_to_stderr: >&2 sends output to stderr, not /dev/null, so it is a finding.
setup_stdout_to_stderr() {
    track a_test.sh 'command -v go >&2'
}

# setup_closed_stdout: closing fd1 with >&- discards output and passes.
setup_closed_stdout() {
    track a_test.sh 'command -v go >&-'
}

# setup_quoted_name: quoted "command" name is unquoted and caught (EXrC).
setup_quoted_name() {
    track a_test.sh 'p=$("command" -v go)'
}

# setup_eval_capture: literal eval containing a capture is re-parsed and caught (EXrC).
setup_eval_capture() {
    track a_test.sh "eval 'p=\$(command -v go)'"
}

# setup_sh_c_devnull: sh -c with stdout redirected to /dev/null passes (EXrC).
setup_sh_c_devnull() {
    track a_test.sh "sh -c 'command -v go >/dev/null'"
}

# setup_sh_c_double_dash: -- after -c is an option terminator, not the script (R4).
setup_sh_c_double_dash() {
    track a_test.sh "sh -c -- 'p=\$(command -v go)'"
}

# setup_bash_c_double_dash_devnull: -- after -c still re-parses the script (R4).
setup_bash_c_double_dash_devnull() {
    track a_test.sh "bash -c -- 'command -v go >/dev/null'"
}

# setup_sh_c_dash_script: a dash-led script after -c is the script operand (R4).
setup_sh_c_dash_script() {
    track a_test.sh 'sh -c -- -x'
}

# setup_env_chdir_short: env -C consumes its directory and unwraps the command (R5).
setup_env_chdir_short() {
    track a_test.sh 'p=$(env -C /tmp command -v go)'
}

# setup_env_chdir_equals: env --chdir= consumes its directory and unwraps (R5).
setup_env_chdir_equals() {
    track a_test.sh 'p=$(env --chdir=/tmp command -v go)'
}

# setup_env_chdir_long: env --chdir consumes its directory and unwraps (R5).
setup_env_chdir_long() {
    track a_test.sh 'env --chdir /tmp command -v go >/dev/null'
}

# setup_nonliteral_eval: non-literal eval argument mentioning command fails closed.
setup_nonliteral_eval() {
    track a_test.sh 'eval "p=\$(command -v $tool)"'
}

# setup_builtin_command: builtin command -v capture is caught.
setup_builtin_command() {
    track a_test.sh 'p=$(builtin command -v go)'
}

# setup_combined_flag: combined -pv flag holding v is caught.
setup_combined_flag() {
    track a_test.sh 'p=$(command -pv go)'
}

# setup_upper_v: command -V is human description, not -v path lookup.
setup_upper_v() {
    track a_test.sh 'd=$(command -V go)'
}

# setup_pipeline: command -v piped into another command is a finding.
setup_pipeline() {
    track a_test.sh 'command -v go | head -n1'
}

# setup_pipeline_devnull: command -v redirected to /dev/null in a pipeline passes.
setup_pipeline_devnull() {
    track a_test.sh 'command -v go >/dev/null | head -n1'
}

# setup_error_node: syntax producing an ERROR node on line 2 fails closed with exit 2.
setup_error_node() {
    track a_test.sh 'true' 'command -v go <>/dev/null'
}

# setup_missing_node: unclosed compound statement producing a MISSING node fails closed with exit 2.
setup_missing_node() {
    track a_test.sh 'if command -v go >/dev/null; then'
}

# setup_depth_ok: nested shell at the exact depth bound 4 passes.
setup_depth_ok() {
    track a_test.sh 'eval eval eval eval command -v go >/dev/null'
}

# setup_depth_exceeded: nested shell past depth bound 4 exits 2 with path:line.
setup_depth_exceeded() {
    track a_test.sh 'eval eval eval eval eval command -v go >/dev/null'
}

# setup_prefix_devnull_suffix_stderr: prefix >/dev/null overridden by suffix >&2 is a finding (F1).
setup_prefix_devnull_suffix_stderr() {
    track a_test.sh '>/dev/null command -v go >&2'
}

# setup_prefix_stderr_suffix_devnull: prefix >&2 overridden by suffix >/dev/null passes (F1).
setup_prefix_stderr_suffix_devnull() {
    track a_test.sh '>&2 command -v go >/dev/null'
}

# setup_prefix_err_then_devnull: two prefix redirects ending with fd1 on /dev/null pass (F1).
setup_prefix_err_then_devnull() {
    track a_test.sh '2>/dev/null >/dev/null command -v go'
}

# setup_prefix_devnull_then_dup_err: prefix >/dev/null followed by prefix 2>&1 passes (F1).
setup_prefix_devnull_then_dup_err() {
    track a_test.sh '>/dev/null 2>&1 command -v go'
}

# setup_brace_group_devnull: brace compound redirected to /dev/null passes (F1).
setup_brace_group_devnull() {
    track a_test.sh '{ command -v go; } >/dev/null'
}

# setup_subshell_group_devnull: subshell compound redirected to /dev/null passes (F1).
setup_subshell_group_devnull() {
    track a_test.sh '( command -v go ) >/dev/null'
}

# setup_brace_group_inner_stderr: inner >&2 duplicates inherited fd2 despite outer >/dev/null (F1).
setup_brace_group_inner_stderr() {
    track a_test.sh '{ command -v go >&2; } >/dev/null'
}

# setup_brace_group_stderr_only: brace compound redirecting only fd2 leaves fd1 inherited (F1).
setup_brace_group_stderr_only() {
    track a_test.sh '{ command -v go; } 2>/dev/null'
}

# setup_exec_command: exec wrapper before command -v is stripped and caught (F2).
setup_exec_command() {
    track a_test.sh 'p=$(exec command -v go)'
}

# setup_time_command: time wrapper before command -v is stripped and caught (F2).
setup_time_command() {
    track a_test.sh 'p=$(time command -v go)'
}

# setup_time_p_command: time -p wrapper before command -v is stripped and caught (F2).
setup_time_p_command() {
    track a_test.sh 'p=$(time -p command -v go)'
}

# setup_nohup_command: nohup wrapper before command -v is stripped and caught (F2).
setup_nohup_command() {
    track a_test.sh 'p=$(nohup command -v go)'
}

# setup_env_command: env NAME=value wrapper before command -v is stripped and caught (F2).
setup_env_command() {
    track a_test.sh 'p=$(env LC_ALL=C command -v go)'
}

# setup_command_command: outer command wrapper before command -v is stripped and caught (F2).
setup_command_command() {
    track a_test.sh 'p=$(command command -v go)'
}

# setup_bin_sh_c: /bin/sh -c matches by basename sh and catches inner capture (F2).
setup_bin_sh_c() {
    track a_test.sh "/bin/sh -c 'p=\$(command -v go)'"
}

# setup_env_bash_c: env wrapper before bash -c catches inner capture (F2).
setup_env_bash_c() {
    track a_test.sh "env bash -c 'p=\$(command -v go)'"
}

# setup_usr_bin_env_dash_c: /usr/bin/env -i before dash -c catches inner capture (F2).
setup_usr_bin_env_dash_c() {
    track a_test.sh "/usr/bin/env -i dash -c 'p=\$(command -v go)'"
}

# setup_exec_bash_c_devnull: exec bash -c redirecting inner command -v to /dev/null passes (F2).
setup_exec_bash_c_devnull() {
    track a_test.sh "exec bash -c 'command -v go >/dev/null'"
}

# setup_bash_euo_pipefail_c: -euo takes pipefail as its argument, so -c is still found.
setup_bash_euo_pipefail_c() {
    track a_test.sh "bash -euo pipefail -c 'p=\$(command -v go)'"
}

# setup_bash_ceuo_pipefail: a cluster with both c and o reads the script after pipefail.
setup_bash_ceuo_pipefail() {
    track a_test.sh "bash -ceuo pipefail 'p=\$(command -v go)'"
}

# setup_bash_plus_euo_c: a + cluster with o takes its argument too.
setup_bash_plus_euo_c() {
    track a_test.sh "bash +euo pipefail -c 'p=\$(command -v go)'"
}

# setup_bash_euo_c_devnull: a discarded probe behind -euo pipefail -c passes.
setup_bash_euo_c_devnull() {
    track a_test.sh "bash -euo pipefail -c 'command -v go >/dev/null'"
}

# setup_timeout_command: timeout with its duration before command -v is stripped.
setup_timeout_command() {
    track a_test.sh 'p=$(timeout 5 command -v go)'
}

# setup_timeout_bash_c: timeout before bash -c is stripped and the script read.
setup_timeout_bash_c() {
    track a_test.sh "timeout 5 bash -c 'p=\$(command -v go)'"
}

# setup_timeout_options: timeout short, long and valued options are stripped.
setup_timeout_options() {
    track a_test.sh "timeout -v -k 2 -sKILL --signal=TERM --kill-after 3 --foreground -- 5 bash -c 'p=\$(command -v go)'"
}

# setup_timeout_dynamic: a dynamic duration and a dynamic option value are stripped.
setup_timeout_dynamic() {
    track a_test.sh "timeout --signal=\$sig \$secs bash -c 'p=\$(command -v go)'"
}

# setup_timeout_devnull: timeout before a discarded probe passes.
setup_timeout_devnull() {
    track a_test.sh 'timeout 5 command -v go >/dev/null'
}

# setup_timeout_bare: timeout with a duration and no command passes.
setup_timeout_bare() {
    track a_test.sh 'timeout 5'
}

# setup_run_bounded_command: run_bounded with its seconds before command -v is stripped.
setup_run_bounded_command() {
    track a_test.sh 'p=$(run_bounded 5 command -v go)'
}

# setup_run_bounded_bash_c: run_bounded before bash -c is stripped and the script read.
setup_run_bounded_bash_c() {
    track a_test.sh "run_bounded 5 bash -euo pipefail -c 'p=\$(command -v go)'"
}

# setup_run_bounded_devnull: run_bounded before a discarded probe passes.
setup_run_bounded_devnull() {
    track a_test.sh "run_bounded 5 bash -c 'command -v go >/dev/null'"
}

# setup_zsh_c: zsh -c re-parses and catches inner capture (F2).
setup_zsh_c() {
    track a_test.sh "zsh -c 'p=\$(command -v go)'"
}

# setup_wrapper_stop: an unsupported GNU time option fails closed naming path:line.
setup_wrapper_stop() {
    track a_test.sh "p=\$(time -v command -v go)"
}

# setup_wrapper_stop_exec: an unsupported exec option stops wrapper stripping without a finding.
setup_wrapper_stop_exec() {
    track a_test.sh "p=\$(exec -z command -v go)"
}

# setup_env_s_wrapper_stop: x is the command after splitting, so its arguments are not wrappers.
setup_env_s_wrapper_stop() {
    track a_test.sh "p=\$(env -S 'x' command -v go)"
}

# setup_wrapper_depth_ok: eight wrapper words in a row at the bound pass (F2).
setup_wrapper_depth_ok() {
    track a_test.sh 'nohup nohup nohup nohup nohup nohup nohup nohup command -v go >/dev/null'
}

# setup_wrapper_depth_exceeded: nine wrapper words in a row exit 2 naming path:line (F2).
setup_wrapper_depth_exceeded() {
    track a_test.sh 'nohup nohup nohup nohup nohup nohup nohup nohup nohup command -v go'
}

# setup_upper_v_not_wrapper: command -V is not a wrapper and does not unwrap trailing words (F2).
setup_upper_v_not_wrapper() {
    track a_test.sh 'd=$(command -V command -v go)'
}

# setup_wrapper_options: allowed exec, env and command -p flags strip through to command -v (F2).
setup_wrapper_options() {
    track a_test.sh 'p=$(exec -cl -a myenv env -i -0 -u FOO --unset=BAR --ignore-environment --null A=1 command -p command -v go)'
}

# setup_read_write_redirect: 1<>/dev/null is outside the parser grammar and fails closed (F3).
setup_read_write_redirect() {
    track a_test.sh 'command -v go 1<>/dev/null'
}

run_parser_case capture 1 setup_capture 'a_test.sh:2: command -v output used'
run_parser_case backtick 1 setup_backtick 'a_test.sh:1: command -v output used'
run_parser_case stderr-only 1 setup_stderr_only 'a_test.sh:1: command -v output used'
run_parser_case bare-capture 1 setup_bare_capture 'a_test.sh:1: command -v output used'
run_parser_case continued 1 setup_continued 'a_test.sh:1: command -v output used'
run_parser_case count 1 setup_count 'shell_test_paths_check: 2 command -v capture(s)'
run_parser_case presence 0 setup_presence 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case presence-spaced 0 setup_presence_spaced 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case presence-stderr-first 0 setup_presence_stderr_first 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case comment 0 setup_comment 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case single-quoted 0 setup_single_quoted 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case lookalike 0 setup_lookalike 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case not-test 0 setup_not_test 'shell_test_paths_check: ok (0 test scripts)'
run_parser_case testdata 0 setup_testdata 'shell_test_paths_check: ok (0 test scripts)'
run_parser_case untracked 0 setup_untracked 'shell_test_paths_check: ok (0 test scripts)'
run_parser_case read-error 2 setup_read_error 'shell_test_paths_check: cannot run:'

run_parser_case attached-redirect 0 setup_attached_redirect 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case double-quoted-text 0 setup_double_quoted_text 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case double-quoted-subst 1 setup_double_quoted_subst 'a_test.sh:1: command -v output used'
run_parser_case ansi-c-quote 1 setup_ansi_c_quote 'a_test.sh:1: command -v output used'
run_parser_case separate-redirect 1 setup_separate_redirect 'a_test.sh:1: command -v output used'
run_parser_case overridden-redirect 1 setup_overridden_redirect 'a_test.sh:1: command -v output used'
run_parser_case dup-self 0 setup_dup_self 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case dup-err-before-devnull 0 setup_dup_err_before_devnull 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case stdout-to-stderr 1 setup_stdout_to_stderr 'a_test.sh:1: command -v output used'
run_parser_case closed-stdout 0 setup_closed_stdout 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case quoted-name 1 setup_quoted_name 'a_test.sh:1: command -v output used'
run_parser_case eval-capture 1 setup_eval_capture 'a_test.sh:1: command -v output used'
run_parser_case sh-c-devnull 0 setup_sh_c_devnull 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case sh-c-double-dash 1 setup_sh_c_double_dash 'a_test.sh:1: command -v output used'
run_parser_case bash-c-double-dash-devnull 0 setup_bash_c_double_dash_devnull 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case sh-c-dash-script 0 setup_sh_c_dash_script 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case env-chdir-short 1 setup_env_chdir_short 'a_test.sh:1: command -v output used'
run_parser_case env-chdir-equals 1 setup_env_chdir_equals 'a_test.sh:1: command -v output used'
run_parser_case env-chdir-long-devnull 0 setup_env_chdir_long 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case nonliteral-eval 1 setup_nonliteral_eval '(cannot verify inside a non-literal eval or sh -c argument)'
run_parser_case builtin-command 1 setup_builtin_command 'a_test.sh:1: command -v output used'
run_parser_case combined-flag 1 setup_combined_flag 'a_test.sh:1: command -v output used'
run_parser_case upper-v 0 setup_upper_v 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case pipeline 1 setup_pipeline 'a_test.sh:1: command -v output used'
run_parser_case pipeline-devnull 0 setup_pipeline_devnull 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case error-node 2 setup_error_node 'shell_test_paths_check: cannot run: a_test.sh:2:'
run_parser_case missing-node 2 setup_missing_node 'shell_test_paths_check: cannot run: a_test.sh:1:'
run_parser_case depth-ok 0 setup_depth_ok 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case depth-exceeded 2 setup_depth_exceeded 'shell_test_paths_check: cannot run: a_test.sh:1:'

run_parser_case prefix-devnull-suffix-stderr 1 setup_prefix_devnull_suffix_stderr 'a_test.sh:1: command -v output used'
run_parser_case prefix-stderr-suffix-devnull 0 setup_prefix_stderr_suffix_devnull 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case prefix-err-then-devnull 0 setup_prefix_err_then_devnull 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case prefix-devnull-then-dup-err 0 setup_prefix_devnull_then_dup_err 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case brace-group-devnull 0 setup_brace_group_devnull 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case subshell-group-devnull 0 setup_subshell_group_devnull 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case brace-group-inner-stderr 1 setup_brace_group_inner_stderr 'a_test.sh:1: command -v output used'
run_parser_case brace-group-stderr-only 1 setup_brace_group_stderr_only 'a_test.sh:1: command -v output used'

run_parser_case exec-command 1 setup_exec_command 'a_test.sh:1: command -v output used'
run_parser_case time-command 1 setup_time_command 'a_test.sh:1: command -v output used'
run_parser_case time-p-command 1 setup_time_p_command 'a_test.sh:1: command -v output used'
run_parser_case nohup-command 1 setup_nohup_command 'a_test.sh:1: command -v output used'
run_parser_case env-command 1 setup_env_command 'a_test.sh:1: command -v output used'
run_parser_case command-command 1 setup_command_command 'a_test.sh:1: command -v output used'
run_parser_case bin-sh-c 1 setup_bin_sh_c 'a_test.sh:1: command -v output used'
run_parser_case env-bash-c 1 setup_env_bash_c 'a_test.sh:1: command -v output used'
run_parser_case usr-bin-env-dash-c 1 setup_usr_bin_env_dash_c 'a_test.sh:1: command -v output used'
run_parser_case exec-bash-c-devnull 0 setup_exec_bash_c_devnull 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case zsh-c 1 setup_zsh_c 'a_test.sh:1: command -v output used'
run_parser_case bash-euo-pipefail-c 1 setup_bash_euo_pipefail_c 'a_test.sh:1: command -v output used'
run_parser_case bash-ceuo-pipefail 1 setup_bash_ceuo_pipefail 'a_test.sh:1: command -v output used'
run_parser_case bash-plus-euo-c 1 setup_bash_plus_euo_c 'a_test.sh:1: command -v output used'
run_parser_case bash-euo-c-devnull 0 setup_bash_euo_c_devnull 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case timeout-command 1 setup_timeout_command 'a_test.sh:1: command -v output used'
run_parser_case timeout-bash-c 1 setup_timeout_bash_c 'a_test.sh:1: command -v output used'
run_parser_case timeout-options 1 setup_timeout_options 'a_test.sh:1: command -v output used'
run_parser_case timeout-dynamic 1 setup_timeout_dynamic 'a_test.sh:1: command -v output used'
run_parser_case timeout-devnull 0 setup_timeout_devnull 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case timeout-bare 0 setup_timeout_bare 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case run-bounded-command 1 setup_run_bounded_command 'a_test.sh:1: command -v output used'
run_parser_case run-bounded-bash-c 1 setup_run_bounded_bash_c 'a_test.sh:1: command -v output used'
run_parser_case run-bounded-devnull 0 setup_run_bounded_devnull 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case env-s-wrapper-stop 0 setup_env_s_wrapper_stop 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case wrapper-stop 2 setup_wrapper_stop 'shell_test_paths_check: cannot run: a_test.sh:1: time option was not inspected'
run_parser_case wrapper-stop-exec 0 setup_wrapper_stop_exec 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case wrapper-depth-ok 0 setup_wrapper_depth_ok 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case wrapper-depth-exceeded 2 setup_wrapper_depth_exceeded 'shell_test_paths_check: cannot run: a_test.sh:1:'
run_parser_case upper-v-not-wrapper 0 setup_upper_v_not_wrapper 'shell_test_paths_check: ok (1 test scripts)'
run_parser_case wrapper-options 1 setup_wrapper_options 'a_test.sh:1: command -v output used'

# check_wrapper_stop_counted: verify an unsupported exec option counts as a wrapper stop.
check_wrapper_stop_counted() {
    local stop_count
    stop_count=$(run_bounded 120 "$SHELL_PARSER_PYTHON_BIN" -I -c '
import importlib.util, pathlib, sys
check_path = pathlib.Path(sys.argv[1]).resolve()
sys.path.insert(0, str(check_path.parent))
spec = importlib.util.spec_from_file_location("stp_mod", check_path)
mod = importlib.util.module_from_spec(spec)
sys.modules[spec.name] = mod
spec.loader.exec_module(mod)
stats = mod.ScanStats()
mod.scan_repository(pathlib.Path(sys.argv[2]).resolve(), stats)
print(stats.wrapper_stops)
' "$check" "$work/wrapper-stop-exec")
    if [ "$stop_count" != "1" ]; then
        printf 'FAIL wrapper-stop: wrapper_stops=%s, want 1\n' "$stop_count" >&2
        exit 1
    fi
    echo "ok   wrapper-stop-counted"
}

check_wrapper_stop_counted

# setup_source: stage the literal source supplied by run_source_case.
setup_source() {
    track a_test.sh "$fixture_source"
}

# run_source_case NAME RC SOURCE [NEEDLE]: require both the status and the matching diagnostic;
# NEEDLE replaces the default diagnostic for RC.
run_source_case() {
    local fixture_source=$3 needle
    case "$2" in
        0) needle='shell_test_paths_check: ok (1 test scripts)' ;;
        1) needle='a_test.sh:1: command -v output used' ;;
        2) needle='a_test.sh:1: env -S string was not inspected' ;;
    esac
    needle=${4:-$needle}
    run_parser_case "$1" "$2" setup_source "$needle"
}

# env_s_nested_source DEPTH: print a capture of env with DEPTH nested -S strings around command -v go.
env_s_nested_source() {
    local split='command -v go' quoted level
    for ((level = 0; level < $1; level++)); do
        quoted=${split//\'/\'\"\'\"\'}
        split="-S '$quoted'"
    done
    printf 'p=$(env %s)' "$split"
}

# setup_surrogate_continuation: an earlier surrogate must not abort the later file's scan.
setup_surrogate_continuation() {
    track a_test.sh "eval printf '%s\\n' \$'\\uD800'"
    track b_test.sh 'p=$(command -v go)'
}

run_parser_case surrogate-continuation 1 setup_surrogate_continuation 'b_test.sh:1: command -v output used'
run_source_case surrogate-low 0 "eval \$'\\uDC80' 'command -v go >/dev/null'"
run_source_case unicode-above-max 0 "eval printf '%s\\n' \$'\\U110000'"
run_source_case function-definition-stdout 0 'probe() { command -v git; } >/dev/null; probe'
run_source_case function-caller-known-limit 1 'probe() { command -v git; }; probe >/dev/null'
run_source_case function-definition-stderr 1 'probe() { command -v git; } 2>/dev/null'
run_source_case function-keyword-stdout 0 'function probe { command -v git; } >/dev/null'
run_source_case pipe-both-shell-stderr 1 "bash -c 'command -v git >&2' 2>/dev/null |& cat"
run_source_case pipe-both-shell-stdout 0 "bash -c 'command -v git >&2' >/dev/null |& cat"
run_source_case pipe-both-direct-stderr 1 'command -v git 2>/dev/null |& cat'
run_source_case pipe-both-group-stderr 1 '{ command -v git >&2; } 2>/dev/null |& cat'
run_source_case pipe-both-group-stdout 0 '{ command -v git >&2; } >/dev/null |& cat'
run_source_case pipe-both-inner-redirect 0 '{ command -v git 2>/dev/null >&2; } 2>&1 |& cat'
run_source_case shell-fd3-null 0 "bash -c 'command -v git >&3' 3>/dev/null"
run_source_case eval-fd3-null 0 "eval 'command -v git >&3' 3>/dev/null"
run_source_case shell-fd3-inherited 1 "bash -c 'command -v git >&3'"
run_source_case shell-fd3-duplicate 1 "bash -c 'command -v git >&3' 3>&1"
run_source_case env-s-shell-capture 1 "env -S 'bash -c' 'p=\$(command -v go)'"
run_source_case env-s-shell-null 0 "env -S 'bash -c' 'command -v go >/dev/null'"
run_source_case env-s-equals 1 "p=\$(env --split-string='command -v' go)"
run_source_case env-s-backslash 2 "env -S 'bash -c \\\"x\\\"' 'p=\$(command -v go)'"
run_source_case env-s-attached 1 "env -S'bash -c' 'p=\$(command -v go)'"
run_source_case env-s-long 1 "env --split-string 'bash -c' 'p=\$(command -v go)'"
run_source_case env-s-quoted-words 1 "env -S '\"bash\" -c' 'p=\$(command -v go)'"
run_source_case env-s-wrapped 1 "exec env -S 'bash -c' 'p=\$(command -v go)'"
run_source_case env-s-options 1 "env -i -S 'bash -c' 'p=\$(command -v go)'"
run_source_case env-s-argument 0 "env printf -S 'bash -c' 'p=\$(command -v go)'"
run_source_case env-s-dynamic 2 'env -S "$split"'
run_source_case env-s-dynamic-attached 2 'env -S"$split"'
run_source_case env-s-dynamic-long 2 'env --split-string="$split"'
run_source_case env-s-dollar 2 "env -S '\$split'"
run_source_case env-s-comment 2 "env -S 'bash # comment'"
run_source_case env-s-empty 2 "env -S ''"
run_source_case env-s-unclosed-quote 2 "env -S '\"bash'"
run_source_case env-s-newline 2 $'env -S \'bash\n-c\''

time_refused='a_test.sh:1: time option was not inspected'
run_source_case time-option-wrapped 2 "env time -v bash -c 'p=\$(command -v go)'" "$time_refused"
run_source_case time-option-dynamic 2 'p=$(time -"$o" command -v go)' "$time_refused"
run_source_case time-option-dashdash 1 'p=$(time -- command -v go)'
run_source_case env-cluster-split 1 "p=\$(env -iS 'bash -c \"command -v git\"')"
run_source_case env-cluster-attached 1 "p=\$(env -iS'bash -c \"command -v git\"')"
run_source_case env-cluster-ivs 1 "p=\$(env -ivS 'bash -c \"command -v git\"')"
run_source_case env-cluster-null 1 "p=\$(env -0iS 'bash -c \"command -v git\"')"
run_source_case env-cluster-unset-devnull 0 "env -uS bash -c 'command -v git' >/dev/null"
run_source_case env-cluster-unset-capture 1 "p=\$(env -uS bash -c 'command -v git')"
run_source_case env-cluster-dynamic 2 'p=$(env -iS"$x" bash -c "command -v git")'
run_source_case env-s-restart-ignore 1 "p=\$(env -S '-i bash -c \"command -v git\"')"
run_source_case env-s-restart-unset 1 "p=\$(env -S '-u X bash -c \"command -v git\"')"
run_source_case env-s-nested 1 "p=\$(env -S '-S \"command -v go\"')"
run_source_case env-s-depth-4 1 "$(env_s_nested_source 4)"
run_source_case env-s-depth-5 2 "$(env_s_nested_source 5)" 'a_test.sh:1: nested shell depth exceeds 4'
run_source_case function-fd3-inherited 1 "p=\$(bash -c 'f() { command -v git >&3; }; f 3>&1' 3>/dev/null)"
run_source_case function-fd3-own-null 0 "p=\$(bash -c 'f() { command -v git >&3; } 3>/dev/null; f')"
run_source_case quoted-command-word 1 "p=\$('command' -v go)"
run_source_case split-command-word 1 "p=\$(comm''and -v go)"
run_source_case fd3-swap 1 'p=$(command -v go 3>&1 >/dev/null 1>&3)'
run_source_case dup-self-after-null 0 'p=$(command -v go >/dev/null 1>&1)'

# check_read_write_redirect: verify 1<>/dev/null exits 2 with path:line and no finding line (F3).
check_read_write_redirect() {
    local rw_dir="$work/read-write-redirect" rw_rc=0 rw_out
    new_repo "$rw_dir"
    (cd "$rw_dir" && setup_read_write_redirect)
    rw_out=$(run_bounded 120 "$SHELL_PARSER_PYTHON_BIN" -I "$check" --root "$rw_dir" 2>&1) || rw_rc=$?
    check_case read-write-redirect 2 "$rw_rc" 'shell_test_paths_check: cannot run: a_test.sh:1:' "$rw_out"
    case "$rw_out" in
        *"command -v output used"* | *"command -v capture(s)"*)
            printf 'FAIL read-write-redirect: unexpected finding line:\n%s\n' "$rw_out" >&2
            exit 1
            ;;
    esac
    echo "ok   read-write-redirect"
}

check_read_write_redirect

# check_import_fail_closed: verify exit 2 and no finding lines when tree_sitter is absent.
check_import_fail_closed() {
    local bare_rc=0 bare_out module_rc=0 module_out
    bare_out=$(run_bounded 120 "$SHELL_PARSER_PYTHON_BIN" -I -S "$check" --root "$work/capture" 2>&1) || bare_rc=$?
    check_case import-fail-closed 2 "$bare_rc" 'tree-sitter import failed' "$bare_out"
    case "$bare_out" in
        *"command -v output used"* | *"command -v capture(s)"*)
            printf 'FAIL import-fail-closed: unexpected finding line:\n%s\n' "$bare_out" >&2
            exit 1
            ;;
    esac
    module_out=$(cd "$REPO_ROOT" && run_bounded 120 "$SHELL_PARSER_PYTHON_BIN" -I -S -c \
        'import sys; sys.path.insert(0, "tools/ci"); import shell_test_paths_check as m; print(m.main.__name__)' \
        2>&1) || module_rc=$?
    check_case import-module-does-not-exit 0 "$module_rc" 'main' "$module_out"
    echo "ok   import-fail-closed"
}

check_import_fail_closed

mkdir -p "$work/abs/bin" "$work/abs-shadow" "$work/abs-path2" "$work/abs-empty3"
printf '%s\n' '#!/bin/sh' > "$work/abs/bin/tool"
printf '%s\n' '#!/bin/sh' > "$work/abs-shadow/tool"
printf '%s\n' '#!/bin/sh' > "$work/abs-shadow/cd"
printf '%s\n' '#!/bin/sh' > "$work/abs-path2/tool2"
printf '%s\n' '#!/bin/sh' > "$work/abs-empty3/tool3"
chmod +x "$work/abs/bin/tool" "$work/abs-shadow/tool" "$work/abs-shadow/cd" \
    "$work/abs-path2/tool2" "$work/abs-empty3/tool3"
abs_dir=$(cd "$work/abs" && pwd)
abs_shadow=$(cd "$work/abs-shadow" && pwd)
abs_path2=$(cd "$work/abs-path2" && pwd)
abs_empty3=$(cd "$work/abs-empty3" && pwd)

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

# A command that ran before is a file, not a builtin (bash 3.2 answered 1 here).
status=0
got=$(cat </dev/null && abs_command cat) || status=$?
abs_case abs-used-before 0 "/cat" "$got" "$status"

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

status=0
# shellcheck disable=SC2329 # Shadowing shell function probed by abs_command, never invoked.
got=$(cd "$abs_shadow" && tool() { :; } && PATH=":$PATH" abs_command tool) || status=$?
abs_case abs-func-shadow-local 1 "" "$got" "$status"

status=0
got=$(cd "$abs_shadow" && PATH=":$PATH" abs_command cd) || status=$?
abs_case abs-builtin-shadow-local 1 "" "$got" "$status"

status=0
got=$(cd "$abs_shadow" && abs_command ./tool) || status=$?
abs_case abs-slash-relative 1 "" "$got" "$status"

status=0
got=$(cd "$abs_shadow" && abs_command /bin/sh) || status=$?
abs_case abs-slash-absolute 1 "" "$got" "$status"

status=0
got=$(cd "$abs_shadow" && abs_command ./no-such-tool-shellcmdv) || status=$?
abs_case abs-slash-missing 1 "" "$got" "$status"

status=0
got=$(cd "$abs_dir" && PATH="$abs_path2:$PATH" abs_command tool2) || status=$?
abs_case abs-path-tool2 0 "$abs_path2/tool2" "$got" "$status"
if [ "$got" != "$abs_path2/tool2" ]; then
    printf 'FAIL abs-path-tool2: got %s, want %s\n' "$got" "$abs_path2/tool2" >&2
    exit 1
fi

status=0
got=$(cd "$abs_empty3" && PATH=":$PATH" abs_command tool3) || status=$?
abs_case abs-empty-entry-tool3 0 "$abs_empty3/tool3" "$got" "$status"
if [ "$got" != "$abs_empty3/tool3" ]; then
    printf 'FAIL abs-empty-entry-tool3: got %s, want %s\n' "$got" "$abs_empty3/tool3" >&2
    exit 1
fi

# assert_shell_parser_wired: verify ci.yml job workflows and Makefile workflows-verify run both scripts.
assert_shell_parser_wired() {
    local ci_file="$REPO_ROOT/.github/workflows/ci.yml"
    local mk_file="$REPO_ROOT/Makefile"
    local want_venv='bash tools/ci/shell_parser_venv.sh "$RUNNER_TEMP/shell-parser"'
    local want_env='SHELL_PARSER_PYTHON_BIN: ${{ runner.temp }}/shell-parser/bin/python'
    local want_test='bash tools/ci/shell_test_paths_check_test.sh'
    local want_ci_py='python3 -I tools/ci/run_bounded.py 300 "$SHELL_PARSER_PYTHON_BIN" -I tools/ci/shell_test_paths_check.py'
    local want_mk_py='python3 -I tools/ci/run_bounded.py 300 "$${SHELL_PARSER_PYTHON_BIN:-.cache/shell-parser-venv/bin/python}" -I tools/ci/shell_test_paths_check.py'

    awk -v venv="$want_venv" -v env_line="$want_env" -v tst="$want_test" -v py="$want_ci_py" '
        /^  workflows:/ { in_job = 1; next }
        in_job && /^  [A-Za-z0-9_-]+:/ { in_job = 0 }
        !in_job || /^[[:space:]]*#/ { next }
        /^      - / { step++ }
        index($0, venv) > 0 { venv_step = step }
        venv_step && step > venv_step && index($0, env_line) > 0 { env_step = step }
        venv_step && step > venv_step && index($0, tst) > 0 && index($0, py) > 0 { run_step = step }
        END {
            if (!venv_step) {
                printf "FAIL wiring: .github/workflows/ci.yml job workflows missing: %s\n", venv > "/dev/stderr"
                exit 1
            }
            if (!env_step) {
                printf "FAIL wiring: .github/workflows/ci.yml job workflows missing after venv step: %s\n", env_line > "/dev/stderr"
                exit 1
            }
            if (!run_step || run_step != env_step) {
                printf "FAIL wiring: .github/workflows/ci.yml job workflows missing in check step: %s && %s\n", tst, py > "/dev/stderr"
                exit 1
            }
        }
    ' "$ci_file"

    awk -v tst="$want_test" -v py="$want_mk_py" '
        /^workflows-verify:/ { in_target = 1; next }
        in_target && /^[A-Za-z0-9_.-]+:/ { in_target = 0 }
        !in_target || /^[[:space:]]*#/ { next }
        index($0, tst) > 0 { saw_test = 1 }
        index($0, py) > 0 { saw_py = 1 }
        END {
            if (!saw_test) {
                printf "FAIL wiring: Makefile workflows-verify missing: %s\n", tst > "/dev/stderr"
                exit 1
            }
            if (!saw_py) {
                printf "FAIL wiring: Makefile workflows-verify missing: %s\n", py > "/dev/stderr"
                exit 1
            }
        }
    ' "$mk_file"
    echo "ok   wiring"
}

assert_shell_parser_wired

# link_digest_tool BIN MODE: give the isolated PATH directory BIN the digest tool MODE names. host links
# the tool file_sha256 uses here (sha256sum, else shasum; neither needs another PATH entry); fake-shasum
# writes a shasum that accepts only -a 256 with the file on stdin and prints the real digest; short-sha256sum
# prints 63 hex digits; fail-sha256sum exits 3; stall-sha256sum and stall-shasum sleep 30 s; none links
# nothing.
link_digest_tool() {
    case "$2" in
        host)
            if abs_command sha256sum > /dev/null; then
                ln -s "$(abs_command sha256sum)" "$1/sha256sum"
            else
                ln -s "$(abs_command shasum)" "$1/shasum"
            fi
            ;;
        fake-shasum)
            cat > "$1/shasum" <<'SH'
#!/bin/bash
set -eu
if [ $# -ne 2 ] || [ "$1" != -a ] || [ "$2" != 256 ]; then
    echo "fake shasum: want -a 256 with the file on stdin, got: $*" >&2
    exit 2
fi
exec "$FIXTURE_REAL_PYTHON" -I -c 'import hashlib, sys; print(hashlib.sha256(sys.stdin.buffer.read()).hexdigest(), "-", sep="  ")'
SH
            ;;
        short-sha256sum)
            printf '%s\n' '#!/bin/sh' "printf '%063d  %s\\n' 0 \"\$1\"" > "$1/sha256sum"
            ;;
        fail-sha256sum)
            printf '%s\n' '#!/bin/sh' 'exit 3' > "$1/sha256sum"
            ;;
        stall-sha256sum | stall-shasum)
            printf '%s\n' '#!/bin/sh' "exec '$(abs_command sleep)' 30" > "$1/${2#stall-}"
            ;;
        none) return 0 ;;
        *)
            echo "FAIL link_digest_tool: unknown mode $2" >&2
            exit 1
            ;;
    esac
    if [ -f "$1/shasum" ] && [ ! -L "$1/shasum" ]; then chmod +x "$1/shasum"; fi
    if [ -f "$1/sha256sum" ] && [ ! -L "$1/sha256sum" ]; then chmod +x "$1/sha256sum"; fi
}

# link_bounded_python BIN: give the isolated PATH directory BIN a python3 that runs FIXTURE_REAL_PYTHON,
# so run_bounded in file_sha256 works there.
link_bounded_python() {
    printf '%s\n' '#!/bin/sh' 'exec "$FIXTURE_REAL_PYTHON" "$@"' > "$1/python3"
    chmod +x "$1/python3"
}

# prepare_interpreter_fixture DIR [DIGEST]: isolate PATH and fake only interpreter discovery and setup;
# DIGEST (default host) is the link_digest_tool mode for the requirements fingerprint. When
# FIXTURE_DIGEST_SECONDS_FILE is set, the fake python3 answers a bounded call of the isolated
# sha256sum or shasum itself: it appends the call's SECONDS to that file and exits 124, as
# run_bounded.py does at a deadline. Every other call behaves the same with or without the variable.
prepare_interpreter_fixture() {
    local dir=$1 tool
    mkdir -p "$dir/bin" "$dir/calls"
    for tool in dirname mkdir cp; do
        ln -s "$(abs_command "$tool")" "$dir/bin/$tool"
    done
    link_digest_tool "$dir/bin" "${2:-host}"
    cat > "$dir/bin/python3" <<'SH'
#!/bin/bash
set -eu
if [[ ${2:-} == */run_bounded.py ]]; then
    if [ -n "${FIXTURE_DIGEST_SECONDS_FILE:-}" ]; then
        case "${4:-}" in
            "${0%/*}"/sha256sum | "${0%/*}"/shasum)
                printf '%s\n' "$3" >> "$FIXTURE_DIGEST_SECONDS_FILE"
                exit 124
                ;;
        esac
    fi
    exec "$FIXTURE_REAL_PYTHON" "$@"
fi
if [ "${1:-}" = -m ] && [ "${2:-}" = venv ]; then
    printf '%s\n' "${0##*/}" > "$FIXTURE_CALLS/selected"
    mkdir -p "$3/bin"
    cp "$0" "$3/bin/python"
    cp "$FIXTURE_CALLS/pip-stub" "$3/bin/pip"
    exit 0
fi
if [[ ${3:-} == *sys.version_info* ]]; then
    version=$FIXTURE_VERSION
    if [ "${0##*/}" = python3.14 ]; then version=$FIXTURE_ALT_VERSION; fi
    if [[ $3 == *implementation* ]]; then printf '%s ' "$FIXTURE_IMPLEMENTATION"; fi
    printf '%s\n' "$version"
fi
SH
    cat > "$dir/calls/pip-stub" <<'SH'
#!/bin/sh
printf '%s\n' "$@" > "$FIXTURE_CALLS/pip-args"
SH
    chmod +x "$dir/bin/python3" "$dir/calls/pip-stub"
}

# check_interpreter_case NAME VERSION ALT IMPLEMENTATION WANT_RC SELECTED: no real venv writes.
check_interpreter_case() {
    local name=$1 dir="$work/$1" rc=0 out setup bash_bin
    setup="$(cd "$(dirname "$test_lib")" && pwd)/shell_parser_venv.sh"
    bash_bin=$(abs_command bash)
    prepare_interpreter_fixture "$dir"
    if [ -n "$3" ]; then cp "$dir/bin/python3" "$dir/bin/python3.14"; fi
    out=$(PATH="$dir/bin" FIXTURE_VERSION="$2" FIXTURE_ALT_VERSION="$3" \
        FIXTURE_IMPLEMENTATION="$4" FIXTURE_CALLS="$dir/calls" \
        FIXTURE_REAL_PYTHON="$SHELL_PARSER_PYTHON_BIN" \
        run_bounded 120 "$bash_bin" "$setup" "$dir/venv" 2>&1) || rc=$?
    check_case "$name" "$5" "$rc" '' "$out"
    if [ "$5" -eq 0 ]; then
        check_case "$name-selection" 0 0 "$6" "$(cat "$dir/calls/selected")"
        if ! grep -Fxq -- '--force-reinstall' "$dir/calls/pip-args"; then
            echo "FAIL $name: pip did not force reinstall" >&2
            exit 1
        fi
        if [ "$(cat "$dir/venv/.requirements.sha256")" != "$(file_sha256 "$(dirname "$setup")/shell-parser-requirements.txt")" ]; then
            echo "FAIL $name: installed requirements fingerprint differs" >&2
            exit 1
        fi
    else
        check_case "$name-message" 1 "$rc" \
            'error: tree-sitter setup needs CPython 3.11 to 3.14 with venv; none found on PATH' "$out"
        if [ -e "$dir/venv" ]; then
            echo "FAIL $name: rejected interpreter created a venv" >&2
            exit 1
        fi
    fi
    echo "ok   $name"
}

check_interpreter_case interpreter-skip-310 3.10 3.14 cpython 0 python3.14
check_interpreter_case interpreter-only-310 3.10 '' cpython 1 ''
check_interpreter_case interpreter-minimum 3.11 '' cpython 0 python3
check_interpreter_case interpreter-315 3.15 '' cpython 1 ''
check_interpreter_case interpreter-pypy 3.14 '' pypy 1 ''

# check_digest_case NAME DIGEST WANT_RC NEEDLE: run shell_parser_venv.sh with only the DIGEST tool of
# link_digest_tool on PATH; rc 0 must write the host digest as the stamp, any other rc no stamp.
check_digest_case() {
    local name=$1 dir="$work/$1" rc=0 out setup bash_bin stamp
    setup="$(cd "$(dirname "$test_lib")" && pwd)/shell_parser_venv.sh"
    bash_bin=$(abs_command bash)
    prepare_interpreter_fixture "$dir" "$2"
    out=$(PATH="$dir/bin" FIXTURE_VERSION=3.12 FIXTURE_ALT_VERSION='' \
        FIXTURE_IMPLEMENTATION=cpython FIXTURE_CALLS="$dir/calls" \
        FIXTURE_REAL_PYTHON="$SHELL_PARSER_PYTHON_BIN" \
        run_bounded 120 "$bash_bin" "$setup" "$dir/venv" 2>&1) || rc=$?
    check_case "$name" "$3" "$rc" "$4" "$out"
    stamp="$dir/venv/.requirements.sha256"
    if [ "$3" -eq 0 ]; then
        if [ "$(cat "$stamp")" != "$(file_sha256 "$(dirname "$setup")/shell-parser-requirements.txt")" ]; then
            echo "FAIL $name: stamp differs from the sha256sum digest" >&2
            exit 1
        fi
    elif [ -e "$stamp" ]; then
        echo "FAIL $name: failed fingerprint wrote a stamp" >&2
        exit 1
    fi
    echo "ok   $name"
}

check_digest_case venv-digest-shasum fake-shasum 0 ''
check_digest_case venv-digest-none none 1 'error: file_sha256 needs sha256sum or shasum'
check_digest_case venv-digest-short short-sha256sum 1 'error: file_sha256: unexpected digest for'
check_digest_case venv-digest-fail fail-sha256sum 1 'error: file_sha256: sha256sum failed on'

# check_venv_digest_budget_case NAME: shell_parser_venv.sh with a 900 s deadline, a pip stub that
# uses 2 s of real time and a fingerprint tool that ends on its deadline at once. The fake python3
# answers the digest tool's bounded call itself (FIXTURE_DIGEST_SECONDS_FILE), so no step waits on
# host speed. shell_parser_venv.sh must hand the fingerprint the seconds its setup steps left: from
# 31 to 898, so neither the 30 s file_sha256 default nor the full 900 s budget. It must record exactly
# one value, report the same number in the file_sha256 deadline message, exit 1 and write no stamp.
# The deadline of the fingerprint tool itself is check_digest_deadline_case.
check_venv_digest_budget_case() {
    local name=$1 dir="$work/$1" rc=0 out setup bash_bin seconds_file recorded left
    setup="$(cd "$(dirname "$test_lib")" && pwd)/shell_parser_venv.sh"
    bash_bin=$(abs_command bash)
    seconds_file="$dir/digest-seconds"
    prepare_interpreter_fixture "$dir"
    printf '%s\n' '#!/bin/sh' \
        "exec \"\$FIXTURE_REAL_PYTHON\" -I -c 'import time; time.sleep(2)'" > "$dir/calls/pip-stub"
    out=$(PATH="$dir/bin" FIXTURE_VERSION=3.12 FIXTURE_ALT_VERSION='' \
        FIXTURE_IMPLEMENTATION=cpython FIXTURE_CALLS="$dir/calls" \
        FIXTURE_REAL_PYTHON="$SHELL_PARSER_PYTHON_BIN" FIXTURE_DIGEST_SECONDS_FILE="$seconds_file" \
        SHELL_PARSER_VENV_DEADLINE_SECONDS=900 \
        run_bounded 1000 "$bash_bin" "$setup" "$dir/venv" 2>&1) || rc=$?
    recorded=none
    if [ -f "$seconds_file" ] && [ "$(grep -c . "$seconds_file")" -eq 1 ]; then
        recorded=$(cat "$seconds_file")
    fi
    case "$recorded" in
        '' | *[!0-9]*) recorded=none ;;
    esac
    if [ "$recorded" = none ] || [ "$recorded" -lt 31 ] || [ "$recorded" -gt 898 ]; then
        printf 'FAIL %s: digest tool got %s s, want one call with 31 to 898 s (setup used 2 s of 900 s)\n%s\n' \
            "$name" "$recorded" "$out" >&2
        exit 1
    fi
    left=$recorded
    check_case "$name" 1 "$rc" "error: file_sha256: sha256sum passed its $left s deadline on " "$out"
    if [ -e "$dir/venv/.requirements.sha256" ]; then
        echo "FAIL $name: failed fingerprint wrote a stamp" >&2
        exit 1
    fi
    echo "ok   $name"
}

check_venv_digest_budget_case venv-digest-budget

# prepare_cache_fixture DIR VERSION: private venv, real metadata reader, fake installed packages.
prepare_cache_fixture() {
    local dir=$1 version=$2 package pin
    mkdir -p "$dir/tools/ci" "$dir/.cache/shell-parser-venv/bin" "$dir/site"
    cp "$test_lib" "$dir/tools/ci/test_lib.sh"
    cp "$(dirname "$test_lib")/shell-parser-requirements.txt" "$(dirname "$test_lib")/run_bounded.py" "$dir/tools/ci/"
    for package in tree-sitter tree-sitter-bash; do
        pin=$(sed -n "s/^$package==\([^ ]*\).*/\1/p" "$dir/tools/ci/shell-parser-requirements.txt")
        if [ "$version" = mismatch ]; then pin=0.0.0; fi
        mkdir -p "$dir/site/${package//-/_}-$pin.dist-info"
        printf 'Name: %s\nVersion: %s\n' "$package" "$pin" > "$dir/site/${package//-/_}-$pin.dist-info/METADATA"
    done
    if [ "$version" = broken-import ]; then
        printf 'raise ImportError("fixture: broken parser import")\n' > "$dir/site/tree_sitter.py"
    fi
    cat > "$dir/.cache/shell-parser-venv/bin/python" <<'SH'
#!/bin/sh
set -eu
printf 'checked\n' >> "$FIXTURE_CALLS"
code=$3
shift 3
exec "$FIXTURE_REAL_PYTHON" -I -c "import sys; sys.path.insert(0, sys.argv.pop(1)); $code" "$FIXTURE_SITE" "$@"
SH
    cat > "$dir/tools/ci/shell_parser_venv.sh" <<'SH'
#!/bin/sh
printf 'rebuilt\n' >> "$FIXTURE_CALLS"
SH
    chmod +x "$dir/.cache/shell-parser-venv/bin/python"
    file_sha256 "$dir/tools/ci/shell-parser-requirements.txt" > "$dir/.cache/shell-parser-venv/.requirements.sha256"
}

# check_cache_case NAME FINGERPRINT VERSION REBUILDS: distinguish pins, fingerprint and explicit override.
check_cache_case() {
    local name=$1 dir="$work/$1" rc=0 out calls='' expected
    prepare_cache_fixture "$dir" "$3"
    case "$2" in
        stale) printf 'stale\n' > "$dir/.cache/shell-parser-venv/.requirements.sha256" ;;
        missing) rm "$dir/.cache/shell-parser-venv/.requirements.sha256" ;;
    esac
    expected="$dir/.cache/shell-parser-venv/bin/python"
    if [ "$2" = explicit ]; then expected="$dir/explicit-not-executable"; fi
    out=$(FIXTURE_CALLS="$dir/calls" FIXTURE_SITE="$dir/site" \
        FIXTURE_REAL_PYTHON="$SHELL_PARSER_PYTHON_BIN" \
        run_bounded 120 bash -c '
            HERE=$1/tools/ci
            . "$HERE/test_lib.sh"
            SHELL_PARSER_PYTHON_BIN=""
            if [ "$2" = explicit ]; then SHELL_PARSER_PYTHON_BIN=$1/explicit-not-executable; fi
            ensure_shell_parser_python
            printf "%s\n" "$SHELL_PARSER_PYTHON_BIN"
        ' bash "$dir" "$2" 2>&1) || rc=$?
    check_case "$name" 0 "$rc" "$expected" "$out"
    if [ -e "$dir/calls" ]; then calls=$(cat "$dir/calls"); fi
    if [ "$4" = yes ]; then
        check_case "$name-rebuild" 0 0 rebuilt "$calls"
    elif [[ $calls == *rebuilt* ]] || { [ "$2" = explicit ] && [ -n "$calls" ]; }; then
        echo "FAIL $name: unexpected cache check or rebuild: $calls" >&2
        exit 1
    elif [ "$2" != explicit ]; then
        check_case "$name-versions" 0 0 checked "$calls"
    fi
    echo "ok   $name"
}

check_cache_case cache-stale-fingerprint stale matching yes
check_cache_case cache-missing-fingerprint missing matching yes
check_cache_case cache-matching-fingerprint matching matching no
check_cache_case cache-wrong-version matching mismatch yes
check_cache_case cache-broken-import matching broken-import yes
check_cache_case cache-explicit-interpreter explicit mismatch no

# check_cache_stall_case NAME: a cached venv python that never returns ends on the 1 s deadline of the
# version check, and the venv is rebuilt, inside the 20 s outer bound.
check_cache_stall_case() {
    local name=$1 dir="$work/$1" rc=0 out
    prepare_cache_fixture "$dir" matching
    printf '#!/bin/sh\nprintf "checked\\n" >> "$FIXTURE_CALLS"\nexec sleep 60\n' \
        > "$dir/.cache/shell-parser-venv/bin/python"
    out=$(FIXTURE_CALLS="$dir/calls" run_bounded 20 bash -c '
        HERE=$1/tools/ci
        . "$HERE/test_lib.sh"
        SHELL_PARSER_PYTHON_BIN=""
        ensure_shell_parser_python 1
        printf "%s\n" "$SHELL_PARSER_PYTHON_BIN"
    ' bash "$dir" 2>&1) || rc=$?
    check_case "$name" 0 "$rc" "$dir/.cache/shell-parser-venv/bin/python" "$out"
    if [ "$(cat "$dir/calls")" != $'checked\nrebuilt' ]; then
        printf 'FAIL %s: want one check then one rebuild, got: %s\n' "$name" "$(cat "$dir/calls")" >&2
        exit 1
    fi
    echo "ok   $name"
}

check_cache_stall_case cache-check-deadline

# check_cache_digest_case NAME DIGEST WANT_RC NEEDLE: ensure_shell_parser_python on a matching cache with
# PATH holding only bash, cat, link_bounded_python and the DIGEST tool; rc 0 must check the pins
# without a rebuild, any other rc must stop before the venv check or a rebuild.
check_cache_digest_case() {
    local name=$1 dir="$work/$1" rc=0 out calls='' tool
    prepare_cache_fixture "$dir" matching
    mkdir -p "$dir/bin"
    for tool in bash cat; do
        ln -s "$(abs_command "$tool")" "$dir/bin/$tool"
    done
    link_bounded_python "$dir/bin"
    link_digest_tool "$dir/bin" "$2"
    out=$(FIXTURE_CALLS="$dir/calls" FIXTURE_SITE="$dir/site" \
        FIXTURE_REAL_PYTHON="$SHELL_PARSER_PYTHON_BIN" \
        run_bounded 120 "$(abs_command bash)" -c '
            HERE=$1/tools/ci
            . "$HERE/test_lib.sh"
            SHELL_PARSER_PYTHON_BIN=""
            PATH=$2
            ensure_shell_parser_python
            printf "%s\n" "$SHELL_PARSER_PYTHON_BIN"
        ' bash "$dir" "$dir/bin" 2>&1) || rc=$?
    check_case "$name" "$3" "$rc" "$4" "$out"
    if [ -e "$dir/calls" ]; then calls=$(cat "$dir/calls"); fi
    if [ "$3" -eq 0 ]; then
        check_case "$name-versions" 0 0 checked "$calls"
    fi
    if [[ $calls == *rebuilt* ]] || { [ "$3" -ne 0 ] && [ -n "$calls" ]; }; then
        echo "FAIL $name: unexpected cache check or rebuild: $calls" >&2
        exit 1
    fi
    echo "ok   $name"
}

check_cache_digest_case cache-digest-shasum fake-shasum 0 "/.cache/shell-parser-venv/bin/python"
check_cache_digest_case cache-digest-none none 1 'error: file_sha256 needs sha256sum or shasum'

# check_digest_escape_case NAME: file_sha256 with the host tool on a copy of the requirements under a
# directory whose name holds a backslash must print the hashlib digest; GNU sha256sum given such a file
# name escapes it and puts a backslash before the digest.
check_digest_escape_case() {
    local name=$1 dir="$work/$1/a\\b" rc=0 out want
    mkdir -p "$dir"
    cp "$REPO_ROOT/tools/ci/shell-parser-requirements.txt" "$dir/req.txt"
    want=$(run_bounded 120 python3 -I -c 'import hashlib, pathlib, sys; print(hashlib.sha256(pathlib.Path(sys.argv[1]).read_bytes()).hexdigest())' "$dir/req.txt") || {
        printf 'FAIL %s: reference digest exited %s\n' "$name" "$?" >&2
        exit 1
    }
    out=$(file_sha256 "$dir/req.txt" 2>&1) || rc=$?
    check_case "$name" 0 "$rc" "$want" "$out"
    if [ "$out" != "$want" ]; then
        printf 'FAIL %s: digest %s, want %s\n' "$name" "$out" "$want" >&2
        exit 1
    fi
    echo "ok   $name"
}

check_digest_escape_case digest-backslash-dir

# check_digest_deadline_case NAME DIGEST: file_sha256 FILE 1 with PATH holding only link_bounded_python
# and the stalling DIGEST tool must end with the deadline error inside the 20 s outer bound.
check_digest_deadline_case() {
    local name=$1 dir="$work/$1" rc=0 out
    mkdir -p "$dir/bin"
    link_bounded_python "$dir/bin"
    link_digest_tool "$dir/bin" "$2"
    out=$(FIXTURE_REAL_PYTHON="$SHELL_PARSER_PYTHON_BIN" run_bounded 20 "$(abs_command bash)" -c '
        HERE=$(cd "$(dirname "$1")" && pwd)
        . "$1"
        PATH=$2
        file_sha256 "$3" 1
    ' bash "$test_lib" "$dir/bin" "$REPO_ROOT/tools/ci/shell-parser-requirements.txt" 2>&1) || rc=$?
    check_case "$name" 1 "$rc" "error: file_sha256: ${2#stall-} passed its 1 s deadline on" "$out"
    echo "ok   $name"
}

check_digest_deadline_case digest-deadline-sha256sum stall-sha256sum
check_digest_deadline_case digest-deadline-shasum stall-shasum

# require_provenance_exception FILE TODAY: require the exact exception and enforce its expiry.
require_provenance_exception() {
    local line expires
    line=$(grep -E '^# exception HISS-11 category A \(90 days\) expires [0-9]{4}-[0-9]{2}-[0-9]{2}: tree-sitter and tree-sitter-bash publish no PyPI provenance; hashes pin the bytes; issue 1464$' "$1") || {
        echo 'provenance exception missing' >&2
        return 1
    }
    expires=${line#* expires }
    expires=${expires%%:*}
    if [[ $2 > $expires ]]; then
        echo "provenance exception expired: $expires" >&2
        return 1
    fi
}

# check_provenance_exception: live date plus missing, expired and exact-boundary planted cases.
check_provenance_exception() {
    local req rc=0 out
    req="$(dirname "$test_lib")/shell-parser-requirements.txt"
    local exception='# exception HISS-11 category A (90 days) expires 2027-03-04: tree-sitter and tree-sitter-bash publish no PyPI provenance; hashes pin the bytes; issue 1464'
    out=$(require_provenance_exception "$req" "$(date +%F)" 2>&1) || rc=$?
    check_case provenance-exception 0 "$rc" '' "$out"
    printf '%s\n' "$exception" > "$work/exception.txt"
    require_provenance_exception "$work/exception.txt" 2027-03-04
    rc=0
    out=$(require_provenance_exception "$work/exception.txt" 2027-03-05 2>&1) || rc=$?
    check_case provenance-expired 1 "$rc" 'provenance exception expired' "$out"
    sed '/^# exception /d' "$req" > "$work/no-exception.txt"
    rc=0
    out=$(require_provenance_exception "$work/no-exception.txt" "$(date +%F)" 2>&1) || rc=$?
    check_case provenance-missing 1 "$rc" 'provenance exception missing' "$out"
    echo "ok   provenance-exception"
    echo "ok   provenance-expiry-boundary"
    echo "ok   provenance-expired"
    echo "ok   provenance-missing"
}

check_provenance_exception

echo "shell_test_paths_check_test: all cases passed"
