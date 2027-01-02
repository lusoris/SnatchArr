#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Cases for func_headers_check.py: each builds a throwaway repository with a base commit, applies
# one change in the working tree and checks the exit status and the named function.
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
check=$HERE/func_headers_check.py
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
failed=0
# The last character of a line that continues on the next one.
backslash="\\"

# shellcheck source=tools/ci/test_lib.sh
. "$HERE/test_lib.sh"

# seed_repo DIR: a repository whose base commit holds lib.sh and lib.py, both with headers.
seed_repo() {
    local dir=$1
    new_repo "$dir"
    printf '%s\n' '#!/usr/bin/env bash' '# old_fn says hi.' 'old_fn() {' '    echo hi' '}' \
        '' 'bare_fn() {' '    echo bare' '}' >"$dir/lib.sh"
    printf '%s\n' 'def old():' '    """Say hi."""' '    return 1' '' 'def bare():' '    return 2' >"$dir/lib.py"
    git -C "$dir" add -A
    git -C "$dir" commit -q -m base
}

# sed_edit EXPR FILE: apply the sed expression EXPR to FILE through a temporary file. BSD sed takes the word after -i
# as the backup suffix, so `sed -i EXPR FILE` works with GNU sed only.
sed_edit() {
    sed "$1" "$2" >"$2.tmp" && mv "$2.tmp" "$2"
}

# expect NAME WANT_STATUS WANT_TEXT EDIT [BASE]: the function EDIT changes the repository in $repo, then the check runs.
expect() {
    local name=$1 want=$2 text=$3 edit=$4 base=${5:-main} out status
    repo="$work/$(printf '%s' "$name" | tr -c 'a-z0-9' '-')"
    seed_repo "$repo"
    (cd "$repo" && "$edit")
    set +e
    out=$(python3 -I "$check" --root "$repo" "--base=$base" 2>&1)
    status=$?
    set -e
    if [ "$status" -ne "$want" ] || ! [[ "$out" == *"$text"* ]]; then
        echo "FAIL $name: status $status (want $want), output: $out"
        failed=1
    else
        echo "ok   $name"
    fi
}

# edit_1: untouched bare function passes.
edit_1() {
    printf "%s\n" "# new_fn is documented." "new_fn() {" "    :" "}" >>lib.sh
}

# edit_2: new shell function without header refused.
edit_2() {
    printf "%s\n" "" "new_fn() {" "    :" "}" >>lib.sh
}

# edit_3: edit inside a bare shell function refused.
edit_3() {
    sed_edit "s/echo bare/echo changed/" lib.sh
}

# edit_4: deletion inside a bare shell function refused.
edit_4() {
    sed_edit "/echo bare/d" lib.sh
}

# edit_5: shellcheck directive is no header.
edit_5() {
    printf "%s\n" "" "# shellcheck disable=SC2034" "new_fn() {" "    :" "}" >>lib.sh
}

# edit_6: header above a directive passes.
edit_6() {
    printf "%s\n" "" "# new_fn is documented." "# shellcheck disable=SC2034" "new_fn() {" "    :" "}" >>lib.sh
}

# edit_7: function keyword form refused.
edit_7() {
    printf "%s\n" "" "function kw_fn {" "    :" "}" >>lib.sh
}

# edit_8: edit inside a documented shell function passes.
edit_8() {
    sed_edit "s/echo hi/echo hello/" lib.sh
}

# edit_9: python function without docstring refused.
edit_9() {
    sed_edit "s/return 2/return 3/" lib.py
}

# edit_10: python function with docstring passes.
edit_10() {
    sed_edit "s/return 1/return 4/" lib.py
}

# edit_11: unknown base cannot run.
edit_11() {
    git branch -q -m main other
}

# edit_12: one-line shell function without header refused.
edit_12() {
    printf "%s\n" "" "new_fn() { :; }" >>lib.sh
}

# edit_13: one-line shell function with header passes.
edit_13() {
    printf "%s\n" "" "# new_fn is documented." "new_fn() { :; }" >>lib.sh
}

# edit_14: deleting blank line before bare function passes.
edit_14() {
    sed_edit "6{/^$/d;}" lib.sh
}

# edit_15: untracked shell file with bare function refused.
edit_15() {
    printf "%s\n" "#!/usr/bin/env bash" "bare_untracked() {" "    :" "}" >new.sh
}

# edit_16: untracked shell file with header passes.
edit_16() {
    printf "%s\n" "#!/usr/bin/env bash" "# documented." "good_untracked() {" "    :" "}" >new.sh
}

# edit_17: shell function closed with semicolon does not run on into next function.
edit_17() {
    printf "%s\n" "" "undoc() {" "    :" "};" "" "# doc_fn is documented." "doc_fn() {" "    echo doc_hi" "}" >>lib.sh
    git add -A && git commit -q -m base2
    sed_edit "s/echo doc_hi/echo doc_hello/" lib.sh
}

# edit_18: option-like base ref refused.
edit_18() {
    :
}

# edit_19: shell function with comment after opening brace recognized.
edit_19() {
    printf "%s\n" "" "new_fn() { # why" "    :" "}" >>lib.sh
}

# edit_20: committed file with quoted non-ASCII name in diff checked.
edit_20() {
    printf '%s\n' '#!/usr/bin/env bash' 'bare_naive() {' '    echo naive' '}' >"naïve.sh"
    git add "naïve.sh" && git commit -q -m naive
    sed_edit "s/echo naive/echo changed/" "naïve.sh"
}

# edit_21: untracked file with quoted non-ASCII name checked.
edit_21() {
    printf '%s\n' '#!/usr/bin/env bash' 'bare_uber() {' '    echo uber' '}' >"über.sh"
}

# edit_22: closing brace inside heredoc body does not end function early.
edit_22() {
    printf '%s\n' '' 'undoc() {' "    cat <<'EOF'" '}' 'EOF' '    echo changed' '}' >>lib.sh
    git add lib.sh && git commit -q -m undoc
    sed_edit "s/echo changed/echo touched/" lib.sh
}

# edit_23: arithmetic left shift is no heredoc, so the function end is still found.
# shellcheck disable=SC2016 # literal $((...)) is the fixture text
edit_23() {
    printf '%s\n' '' 'undoc_shift() {' '    echo $((1 << 2))' '    echo a' '}' >>lib.sh
    git add lib.sh && git commit -q -m shift
    sed_edit "s/echo a$/echo b/" lib.sh
}

# edit_24: untracked file whose name starts with a space keeps its name.
edit_24() {
    printf '%s\n' '#!/usr/bin/env bash' 'bare_space() {' '    echo space' '}' >" lead.sh"
}

# edit_25: committed file with space in name checked when undocumented function touched.
edit_25() {
    printf '%s\n' '#!/usr/bin/env bash' \
        '# doc_fn is documented.' 'doc_fn() {' '    echo doc' '}' \
        '' 'bare_fn() {' '    echo bare' '}' >"my script.sh"
    git add "my script.sh" && git commit -q -m "space"
    sed_edit "s/echo bare/echo changed/" "my script.sh"
}

# edit_26: an edit to the decorator line alone of a bare Python function is refused (decorators open the function span).
edit_26() {
    printf '%s\n' '' '@functools.cache' 'def deco():' '    return 3' >>lib.py
    git add lib.py && git commit -q -m deco
    sed_edit "s/@functools.cache/@functools.lru_cache/" lib.py
}

# edit_27: the same decorator-only edit of a documented Python function passes.
edit_27() {
    printf '%s\n' '' '@functools.cache' 'def deco_doc():' '    """Return three."""' '    return 3' >>lib.py
    git add lib.py && git commit -q -m deco-doc
    sed_edit "s/@functools.cache/@functools.lru_cache/" lib.py
}

# edit_28: a Python call followed by another statement in a touched heredoc passes.
edit_28() {
    printf '%s\n' '' "python3 <<'PY'" 'proc.kill()' 'proc.wait(timeout=5)' 'PY' >>lib.sh
}

# edit_29: a bare call at the end of the file passes.
edit_29() {
    printf '%s\n' '' 'name()' >>lib.sh
}

# edit_30: a function with its opening brace on the next line needs a header.
edit_30() {
    printf '%s\n' '' 'next_brace()' '{' '    :' '}' >>lib.sh
}

# edit_31: blank and comment lines before the opening brace do not supply a header.
edit_31() {
    printf '%s\n' '' 'spaced_brace()' '' '# The body starts below.' '    {' '    :' '}' >>lib.sh
}

# edit_32: a function with a subshell body on the next line needs a header.
edit_32() {
    printf '%s\n' '' 'next_subshell()' '(' '    :' ')' >>lib.sh
}

# edit_33: a header before a function with its opening brace on the next line passes.
edit_33() {
    printf '%s\n' '' '# Documented brace function.' 'next_brace()' '{' '    :' '}' >>lib.sh
}

# edit_34: an if compound body on the next line needs a header.
edit_34() {
    printf '%s\n' '' 'next_if()' 'if true; then' '    :' 'fi' >>lib.sh
}

# edit_35: a double-bracket compound body on the next line needs a header.
edit_35() {
    printf '%s\n' '' 'next_test()' '[[ -n x ]]' >>lib.sh
}

# edit_36: a bare call followed by format is not a function definition.
edit_36() {
    printf '%s\n' '' 'name()' 'format x' >>lib.sh
}

# edit_37: a bare call followed by an if-like name is not a function definition.
edit_37() {
    printf '%s\n' '' 'name()' 'iffy_call' >>lib.sh
}

# edit_38: an escaped newline before the opening brace does not hide the function.
edit_38() {
    printf '%s\n' '' 'escaped_brace()' "$backslash" '{ :; }' >>lib.sh
}

# edit_39: a definition line that ends in an escaped newline is still a definition.
edit_39() {
    printf '%s\n' '' "escaped_def() $backslash" '{' '    :' '}' >>lib.sh
}

# edit_40: an escaped newline inside the keyword does not hide the function.
edit_40() {
    printf '%s\n' '' 'split_if()' "i$backslash" 'f true; then :; fi' >>lib.sh
}

# edit_41: if followed directly by a parenthesis is a compound body.
edit_41() {
    printf '%s\n' '' 'tight_if()' 'if(true); then :; fi' >>lib.sh
}

# edit_42: an arithmetic for without a blank is a compound body.
edit_42() {
    printf '%s\n' '' 'tight_for()' 'for((i = 0; i < 1; i++)); do :; done' >>lib.sh
}

# edit_43: a redirection directly after while is a compound body.
edit_43() {
    printf '%s\n' '' 'tight_while()' 'while</dev/null false; do :; done' >>lib.sh
}

# edit_44: a comment that ends in a backslash does not swallow the body.
edit_44() {
    printf '%s\n' '' 'after_comment()' "# not continued $backslash" '{' '    :' '}' >>lib.sh
}

# edit_45: two backslashes are no continuation, so the call before them is no definition.
edit_45() {
    printf '%s\n' '' 'name()' "$backslash$backslash" '{ :; }' >>lib.sh
}

# edit_47: an even number of backslashes does not join a keyword to the next line.
edit_47() {
    printf '%s\n' '' 'name()' "if$backslash$backslash" '(true); then :; fi' >>lib.sh
}

# edit_46: a call joined to an if-like name is not a function definition.
edit_46() {
    printf '%s\n' '' 'name()' "$backslash" 'iffy(1)' >>lib.sh
}

# edit_48: a Python call in a heredoc that continues with a conditional expression is not a function definition.
edit_48() {
    printf '%s\n' '' "python3 <<'PY'" "proc.kill() $backslash" '    if proc.returncode is None else None' 'PY' >>lib.sh
}

# edit_49: a program in a tab-indented heredoc is no shell code either.
edit_49() {
    printf '%s\n' '' 'python3 <<-EOF' 'inner()' 'if ready:' $'\tEOF' >>lib.sh
}

# edit_50: a function after a heredoc needs a header.
edit_50() {
    printf '%s\n' '' "cat <<'EOF'" 'text' 'EOF' 'after_doc()' '{' '    :' '}' >>lib.sh
}

# edit_51: a shift by a variable opens no heredoc, so the function after it needs a header.
edit_51() {
    printf '%s\n' '' '((mask = 1 << bits))' 'after_shift()' '{' '    :' '}' >>lib.sh
}

# edit_52: the programs of two heredocs opened on one line are both skipped.
edit_52() {
    printf '%s\n' '' 'python3 - 3<<A <<B' 'one' 'A' 'inner()' 'if ready:' 'B' >>lib.sh
}

# edit_53: a heredoc start in a comment opens nothing, even when its word is on a later line.
edit_53() {
    printf '%s\n' '' '# like cat <<EOF' '' 'after_note()' '{' '    :' '}' 'EOF' >>lib.sh
}

# edit_54: a function of a shell script written through a heredoc still needs a header.
edit_54() {
    printf '%s\n' '' "cat >helper.sh <<'EOF'" 'inner() {' '    :' '}' 'EOF' >>lib.sh
}

# edit_55: two heredocs opened on one line with the same word end at two different lines.
edit_55() {
    printf '%s\n' '' 'python3 - 3<<A <<A' 'one' 'A' 'inner()' 'if ready:' 'A' >>lib.sh
}

# edit_56: a heredoc ends at the first line with its word, not at the end of a later heredoc.
edit_56() {
    printf '%s\n' '' 'cat <<EOF' 'one' 'EOF' 'between()' '{' '    :' '}' 'cat <<EOF' 'two' 'EOF' >>lib.sh
}

# edit_57: a heredoc start in the text of another heredoc opens nothing.
edit_57() {
    printf '%s\n' '' 'cat <<OUT' 'cat <<IN' 'OUT' 'after_nested()' '{' '    :' '}' 'IN' >>lib.sh
}

# edit_58: arithmetic shift punctuation cannot hide a later function before a matching word.
edit_58() {
    printf '%s\n' '' '((mask = 1 << bits))' 'after_shift()' '{' '    :' '}' 'bits' >>lib.sh
}

# edit_59: an explicit function declaration in a heredoc accepts a brace on the next line.
edit_59() {
    printf '%s\n' '' "cat <<'EOF'" 'function inner' '{' '    :' '}' 'EOF' >>lib.sh
}

# edit_60: a shell script heredoc recognizes a multiline name declaration.
edit_60() {
    printf '%s\n' '' "cat >helper.sh <<'EOF'" 'inner()' '{' '    :' '}' 'EOF' >>lib.sh
}

# edit_61: a Python call before a conditional statement in a heredoc is ignored.
edit_61() {
    printf '%s\n' '' "python3 <<'PY'" 'inner()' 'if ready:' '    pass' 'PY' >>lib.sh
}

# edit_62: editing an undocumented subshell body is refused without spanning its next function.
edit_62() {
    printf '%s\n' '' 'undoc_subshell()' '(' '    echo old_subshell' ')' '' '# next documented.' 'next_doc() {' '    echo steady' '}' >>lib.sh
    git add lib.sh && git commit -q -m subshell
    sed_edit 's/old_subshell/changed_subshell/' lib.sh
}

# edit_63: editing the documented function after a subshell does not blame its predecessor.
edit_63() {
    printf '%s\n' '' 'undoc_subshell()' '(' '    :' ')' '' '# next documented.' 'next_doc() {' '    echo steady' '}' >>lib.sh
    git add lib.sh && git commit -q -m subshell-next
    sed_edit 's/echo steady/echo changed/' lib.sh
}

# edit_64: editing an undocumented keyword body ends at fi, not at a later brace.
edit_64() {
    printf '%s\n' '' 'undoc_if()' 'if true; then' '    echo old_if' 'fi' '' '# next documented.' 'next_doc() {' '    :' '}' >>lib.sh
    git add lib.sh && git commit -q -m keyword
    sed_edit 's/old_if/changed_if/' lib.sh
}

# edit_65: editing the documented function after a keyword body does not blame its predecessor.
edit_65() {
    printf '%s\n' '' 'undoc_if()' 'if true; then' '    :' 'fi' '' '# next documented.' 'next_doc() {' '    echo steady' '}' >>lib.sh
    git add lib.sh && git commit -q -m keyword-next
    sed_edit 's/echo steady/echo changed/' lib.sh
}

# edit_66: an arithmetic command body ends at its doubled closing parenthesis.
edit_66() {
    printf '%s\n' '' 'undoc_math()' '(( mask = 1 ))' >>lib.sh
    git add lib.sh && git commit -q -m arithmetic-body
    sed_edit 's/mask = 1/mask = 2/' lib.sh
}

# edit_67: a double-bracket body ends on its inline closing token.
edit_67() {
    printf '%s\n' '' 'undoc_test()' '[[ -n old_test ]]' >>lib.sh
    git add lib.sh && git commit -q -m bracket-body
    sed_edit 's/old_test/new_test/' lib.sh
}

# edit_68: a case body ends at its esac token before later documented code.
edit_68() {
    printf '%s\n' '' 'undoc_case()' 'case x in' 'x) echo old_case ;;' 'esac' >>lib.sh
    git add lib.sh && git commit -q -m case-body
    sed_edit 's/old_case/new_case/' lib.sh
}

# edit_69: a loop body ends at done before later documented code.
edit_69() {
    printf '%s\n' '' 'undoc_loop()' 'for x in a; do' '    echo old_loop' 'done' >>lib.sh
    git add lib.sh && git commit -q -m loop-body
    sed_edit 's/old_loop/new_loop/' lib.sh
}

# edit_70: a program in a heredoc beside arithmetic expansion is still no shell code.
edit_70() {
    printf '%s\n' '' "python3 - <<EOF \$((1 << 2))" 'inner()' 'if ready:' '    pass' 'EOF' >>lib.sh
}

# edit_71: a quoted let arithmetic shift cannot hide a following function.
edit_71() {
    printf '%s\n' '' 'let "mask = 1 << bits"' 'after_let()' '{' '    :' '}' 'bits' >>lib.sh
}

# edit_72: a same-line brace is a shell function in the program of another language too.
edit_72() {
    printf '%s\n' '' 'python3 <<EOF' 'inner() {' '    :' '}' 'EOF' >>lib.sh
}

# edit_73: a body-only edit before a pipe-closed function is refused.
edit_73() {
    printf '%s\n' '' 'undoc_pipe() {' '    echo old_pipe' '} | cat' '' '# next documented.' 'next_doc() {' '    echo steady' '}' >>lib.sh
    git add lib.sh && git commit -q -m pipe-close
    sed_edit 's/old_pipe/changed_pipe/' lib.sh
}

# edit_74: a documented function after a pipe-closed function is not blamed.
edit_74() {
    printf '%s\n' '' 'undoc_pipe() {' '    :' '} | cat' '' '# next documented.' 'next_doc() {' '    echo steady' '}' >>lib.sh
    git add lib.sh && git commit -q -m pipe-close-next
    sed_edit 's/echo steady/echo changed/' lib.sh
}

# edit_75: a body-only edit before an and-closed function is refused.
edit_75() {
    printf '%s\n' '' 'undoc_and() {' '    echo old_and' '} && true' '' '# next documented.' 'next_doc() {' '    echo steady' '}' >>lib.sh
    git add lib.sh && git commit -q -m and-close
    sed_edit 's/old_and/changed_and/' lib.sh
}

# edit_76: a documented function after an and-closed function is not blamed.
edit_76() {
    printf '%s\n' '' 'undoc_and() {' '    :' '} && true' '' '# next documented.' 'next_doc() {' '    echo steady' '}' >>lib.sh
    git add lib.sh && git commit -q -m and-close-next
    sed_edit 's/echo steady/echo changed/' lib.sh
}

# edit_77: a body-only edit before a file-descriptor redirect is refused.
edit_77() {
    printf '%s\n' '' 'undoc_fd() {' '    echo old_fd' '} 2>&1' '' '# next documented.' 'next_doc() {' '    echo steady' '}' >>lib.sh
    git add lib.sh && git commit -q -m fd-close
    sed_edit 's/old_fd/changed_fd/' lib.sh
}

# edit_78: a documented function after an fd-redirected function is not blamed.
edit_78() {
    printf '%s\n' '' 'undoc_fd() {' '    :' '} 2>&1' '' '# next documented.' 'next_doc() {' '    echo steady' '}' >>lib.sh
    git add lib.sh && git commit -q -m fd-close-next
    sed_edit 's/echo steady/echo changed/' lib.sh
}

# edit_79: a body-only edit before a file-numbered output redirect is refused.
edit_79() {
    printf '%s\n' '' 'undoc_fd_file() {' '    echo old_fd_file' '} 2>/dev/null' '' '# next documented.' 'next_doc() {' '    echo steady' '}' >>lib.sh
    git add lib.sh && git commit -q -m fd-file-close
    sed_edit 's/old_fd_file/changed_fd_file/' lib.sh
}

# edit_80: a documented function after a file-numbered redirect is not blamed.
edit_80() {
    printf '%s\n' '' 'undoc_fd_file() {' '    :' '} 2>/dev/null' '' '# next documented.' 'next_doc() {' '    echo steady' '}' >>lib.sh
    git add lib.sh && git commit -q -m fd-file-close-next
    sed_edit 's/echo steady/echo changed/' lib.sh
}

# edit_81: a body-only edit before a redirection to a named descriptor is refused.
edit_81() {
    printf '%s\n' '' 'undoc_named() {' '    echo old_named' '} {fd}>out' '' '# next documented.' 'next_doc() {' '    :' '}' >>lib.sh
    git add lib.sh && git commit -q -m named-close
    sed_edit 's/old_named/changed_named/' lib.sh
}

# edit_82: a documented function after a redirection to a named descriptor is not blamed.
edit_82() {
    printf '%s\n' '' 'undoc_named() {' '    :' '} {fd}>out' '' '# next documented.' 'next_doc() {' '    echo steady' '}' >>lib.sh
    git add lib.sh && git commit -q -m named-close-next
    sed_edit 's/echo steady/echo changed/' lib.sh
}

# edit_83: the command of a heredoc is joined from continued lines.
edit_83() {
    printf '%s\n' '' "ssh h $backslash" "  bash -s $backslash" '  <<EOF' 'inner()' '{' '    :' '}' 'EOF' >>lib.sh
}

# edit_84: a body-only edit before a closing brace followed by a parenthesis is refused.
edit_84() {
    printf '%s\n' '' '(' 'undoc_paren() {' '    echo old_paren' '} )' >>lib.sh
    git add lib.sh && git commit -q -m paren-close
    sed_edit 's/old_paren/changed_paren/' lib.sh
}

# edit_85: one of two heredocs on a line read by something else than an interpreter is shell text.
edit_85() {
    printf '%s\n' '' 'python3 - <<A; ssh host <<B' 'pass' 'A' 'inner()' '{' '    :' '}' 'B' >>lib.sh
}

# edit_86: a shift by a variable in a function does not hide its closing brace, though a line is only that variable.
edit_86() {
    printf '%s\n' '' 'undoc_mask() {' '    ((mask = 1 << bits))' '    echo old_mask' '}' 'bits' >>lib.sh
    git add lib.sh && git commit -q -m mask
    sed_edit 's/old_mask/new_mask/' lib.sh
}

# edit_87: an interpreter on the line before a continued heredoc start reads a program.
edit_87() {
    printf '%s\n' '' "python3 $backslash" '    - <<EOF' 'main()' 'if ready:' '    pass' 'EOF' >>lib.sh
}

# edit_88: a heredoc on another descriptor than standard input is shell text beside the program of an interpreter.
edit_88() {
    printf '%s\n' '' 'python3 - 3<<A <<B' 'inner()' '{' '    :' '}' 'A' 'main()' 'if ready:' 'B' >>lib.sh
}

# edit_89: a documented function on another descriptor leaves the stdin heredoc classified as a program.
edit_89() {
    printf '%s\n' '' 'python3 - 3<<A <<B' '# inner is documented.' 'inner()' '{' '    :' '}' 'A' 'main()' 'if ready:' '    pass' 'B' >>lib.sh
}

# edit_90: a heredoc start in a comment does not hide the end of the function around it.
edit_90() {
    printf '%s\n' '' 'undoc_note()' '{' '    # like cat <<n' '    echo old' '}' 'n' >>lib.sh
    git add lib.sh && git commit -q -m note-body
    sed_edit 's/echo old/echo new/' lib.sh
}

# edit_91: a shift in the old bracket arithmetic does not hide the end of the function around it.
edit_91() {
    printf '%s\n' '' 'undoc_bracket()' '{' '    echo $[1<<n]' '    echo old' '}' 'n' >>lib.sh
    git add lib.sh && git commit -q -m bracket-body
    sed_edit 's/echo old/echo new/' lib.sh
}

# edit_92: a subscript inside bracket arithmetic does not stop before a shift.
edit_92() {
    printf '%s\n' '' 'undoc_subscript()' '{' '    echo $[a[0]<<n]' '    echo old' '}' 'n' >>lib.sh
    git add lib.sh && git commit -q -m subscript-body
    sed_edit 's/echo old/echo new/' lib.sh
}

# edit_program: $heredoc_command opens a heredoc whose text is a Python call before a conditional statement.
edit_program() {
    printf '%s\n' '' "$heredoc_command" 'main()' 'if ready:' '    pass' 'EOF' >>lib.sh
}

# edit_program_name: like edit_program, and the heredoc ends with the name that $heredoc_command gives.
edit_program_name() {
    printf '%s\n' '' "$heredoc_command" 'main()' 'if ready:' '    pass' "${heredoc_command##*<<}" >>lib.sh
}

# edit_heredoc: $heredoc_command opens a heredoc whose text defines inner with the brace on the next line.
edit_heredoc() {
    printf '%s\n' '' "$heredoc_command" 'inner()' '{' '    :' '}' 'EOF' >>lib.sh
}

# expect_heredocs KIND WANT_STATUS WANT_TEXT EDIT COMMAND...: check the heredoc text of EDIT behind each COMMAND.
expect_heredocs() {
    local kind=$1 want=$2 text=$3 edit=$4 number=0
    shift 4
    for heredoc_command in "$@"; do
        number=$((number + 1))
        expect "$kind heredoc $number: $heredoc_command" "$want" "$text" "$edit"
    done
}

expect "untouched bare function passes" 0 "ok (" edit_1
expect "new shell function without header refused" 1 "shell function new_fn has no header comment" edit_2
expect "edit inside a bare shell function refused" 1 "shell function bare_fn has no header comment" edit_3
expect "deletion inside a bare shell function refused" 1 "shell function bare_fn has no header comment" edit_4
expect "shellcheck directive is no header" 1 "shell function new_fn has no header comment" edit_5
expect "header above a directive passes" 0 "ok (" edit_6
expect "function keyword form refused" 1 "shell function kw_fn has no header comment" edit_7
expect "edit inside a documented shell function passes" 0 "ok (" edit_8
expect "python function without docstring refused" 1 "Python function bare has no docstring" edit_9
expect "python function with docstring passes" 0 "ok (" edit_10
expect "unknown base cannot run" 2 "cannot run" edit_11
expect "one-line shell function without header refused" 1 "shell function new_fn has no header comment" edit_12
expect "one-line shell function with header passes" 0 "ok (" edit_13
expect "deleting blank line before bare function passes" 0 "ok (" edit_14
expect "untracked shell file with bare function refused" 1 "new.sh:2: shell function bare_untracked has no header comment" edit_15
expect "untracked shell file with header passes" 0 "ok (" edit_16
expect "shell function closed with semicolon does not run on" 0 "ok (" edit_17
expect "option-like base ref refused" 2 "starts with '-'" edit_18 "--output=/dev/null"
expect "comment after opening brace recognized as shell function" 1 "shell function new_fn has no header comment" edit_19
expect "committed file with quoted non-ASCII name in diff checked" 1 "shell function bare_naive has no header comment" edit_20
expect "untracked file with quoted non-ASCII name checked" 1 "shell function bare_uber has no header comment" edit_21
expect "closing brace inside heredoc body does not end function early" 1 "shell function undoc has no header comment" edit_22
expect "arithmetic shift is not a heredoc" 1 "shell function undoc_shift has no header comment" edit_23
expect "untracked name with leading space checked" 1 "shell function bare_space has no header comment" edit_24
expect "committed file with space in name in diff checked" 1 "my script.sh" edit_25
expect "decorator-only edit of a bare Python function refused" 1 "lib.py:9: Python function deco has no docstring" edit_26
expect "decorator-only edit of a documented Python function passes" 0 "ok (" edit_27
expect "Python call in touched heredoc passes" 0 "func_headers_check: ok (" edit_28
expect "bare call at end of file passes" 0 "func_headers_check: ok (" edit_29
expect "brace on next line without header refused" 1 "shell function next_brace has no header comment" edit_30
expect "blank and comment before brace without header refused" 1 "shell function spaced_brace has no header comment" edit_31
expect "subshell on next line without header refused" 1 "shell function next_subshell has no header comment" edit_32
expect "brace on next line with header passes" 0 "func_headers_check: ok (" edit_33
expect "if on next line without header refused" 1 "shell function next_if has no header comment" edit_34
expect "double bracket on next line without header refused" 1 "shell function next_test has no header comment" edit_35
expect "bare call followed by format is not a function" 0 "func_headers_check: ok (" edit_36
expect "bare call followed by iffy_call is not a function" 0 "func_headers_check: ok (" edit_37
expect "escaped newline before brace without header refused" 1 "shell function escaped_brace has no header comment" edit_38
expect "escaped newline after the parentheses without header refused" 1 "shell function escaped_def has no header comment" edit_39
expect "keyword split by an escaped newline without header refused" 1 "shell function split_if has no header comment" edit_40
expect "if with a parenthesis without header refused" 1 "shell function tight_if has no header comment" edit_41
expect "arithmetic for without header refused" 1 "shell function tight_for has no header comment" edit_42
expect "while with a redirection without header refused" 1 "shell function tight_while has no header comment" edit_43
expect "comment with a final backslash before brace refused" 1 "shell function after_comment has no header comment" edit_44
expect "bare call before two backslashes is not a function" 0 "func_headers_check: ok (" edit_45
expect "bare call before if and two backslashes is not a function" 0 "func_headers_check: ok (" edit_47
expect "bare call before an escaped newline and iffy is not a function" 0 "func_headers_check: ok (" edit_46
expect "continued Python call in a heredoc is not a function" 0 "func_headers_check: ok (" edit_48
expect "text of a tab-indented heredoc is not a function" 0 "func_headers_check: ok (" edit_49
expect "function after a heredoc without header refused" 1 "shell function after_doc has no header comment" edit_50
expect "function after a shift without header refused" 1 "shell function after_shift has no header comment" edit_51
expect "text of a second heredoc is not a function" 0 "func_headers_check: ok (" edit_52
expect "function after a heredoc start in a comment refused" 1 "shell function after_note has no header comment" edit_53
expect "function of an embedded shell script without header refused" 1 "shell function inner has no header comment" edit_54
expect "text of a second heredoc with the same word is not a function" 0 "func_headers_check: ok (" edit_55
expect "function between two heredocs without header refused" 1 "shell function between has no header comment" edit_56
expect "function after a nested heredoc start refused" 1 "shell function after_nested has no header comment" edit_57
expect "arithmetic shift followed by its word does not hide a function" 1 "shell function after_shift has no header comment" edit_58
expect "explicit function in heredoc with next-line brace refused" 1 "shell function inner has no header comment" edit_59
expect "multiline function in shell script heredoc refused" 1 "shell function inner has no header comment" edit_60
expect "Python conditional in non-script heredoc remains ignored" 0 "func_headers_check: ok (" edit_61
expect "body-only edit of undocumented subshell refused" 1 "shell function undoc_subshell has no header comment" edit_62
expect "documented function after subshell is not blamed" 0 "func_headers_check: ok (" edit_63
expect "body-only edit of undocumented if refused" 1 "shell function undoc_if has no header comment" edit_64
expect "documented function after keyword body is not blamed" 0 "func_headers_check: ok (" edit_65
expect "body-only edit of undocumented arithmetic body refused" 1 "shell function undoc_math has no header comment" edit_66
expect "body-only edit of undocumented bracket body refused" 1 "shell function undoc_test has no header comment" edit_67
expect "body-only edit of undocumented case body refused" 1 "shell function undoc_case has no header comment" edit_68
expect "body-only edit of undocumented loop body refused" 1 "shell function undoc_loop has no header comment" edit_69
expect "heredoc beside arithmetic expansion still hides body text" 0 "func_headers_check: ok (" edit_70
expect "let arithmetic shift cannot hide a function" 1 "shell function after_let has no header comment" edit_71
expect "same-line function in non-script heredoc is found" 1 "shell function inner has no header comment" edit_72
expect "body-only edit before pipe-closed function refused" 1 "shell function undoc_pipe has no header comment" edit_73
expect "documented function after pipe-closed function passes" 0 "func_headers_check: ok (" edit_74
expect "body-only edit before and-closed function refused" 1 "shell function undoc_and has no header comment" edit_75
expect "documented function after and-closed function passes" 0 "func_headers_check: ok (" edit_76
expect "body-only edit before fd-redirected function refused" 1 "shell function undoc_fd has no header comment" edit_77
expect "documented function after fd-redirected function passes" 0 "func_headers_check: ok (" edit_78
expect "body-only edit before fd-file-redirected function refused" 1 "shell function undoc_fd_file has no header comment" edit_79
expect "documented function after fd-file-redirected function passes" 0 "func_headers_check: ok (" edit_80
expect "body-only edit before named-descriptor redirect refused" 1 "shell function undoc_named has no header comment" edit_81
expect "documented function after named-descriptor redirect passes" 0 "func_headers_check: ok (" edit_82
expect "heredoc command on continued lines refused" 1 "shell function inner has no header comment" edit_83
expect "body-only edit before a brace closed by a parenthesis refused" 1 "shell function undoc_paren has no header comment" edit_84
expect "second heredoc read by another command refused" 1 "shell function inner has no header comment" edit_85
expect "body-only edit after a shift by a variable refused" 1 "shell function undoc_mask has no header comment" edit_86
expect "program of an interpreter on continued lines is not a function" 0 "func_headers_check: ok (" edit_87
expect "heredoc on another descriptor refused" 1 "shell function inner has no header comment" edit_88
expect "stdin program beside another descriptor is not a function" 0 "func_headers_check: ok (" edit_89
expect "body-only edit after a heredoc start in a comment refused" 1 "shell function undoc_note has no header comment" edit_90
expect "body-only edit after a shift in brackets refused" 1 "shell function undoc_bracket has no header comment" edit_91
expect "body-only edit after a subscript and shift in brackets refused" 1 "shell function undoc_subscript has no header comment" edit_92

# shellcheck disable=SC2016 # the commands are text of the checked file
expect_heredocs shell 1 "shell function inner has no header comment" edit_heredoc \
    '/bin/bash <<EOF' '/usr/bin/env bash <<EOF' '"$BASH" <<EOF' 'fish <<EOF' 'sudo bash <<EOF' 'sudo -s <<EOF' 'su - user <<EOF' \
    'timeout 5 bash <<EOF' 'PLANT=1 bash <<EOF' 'if ! bash <<EOF' '(bash <<EOF' 'x=$(bash <<EOF' '"$SHELL" -s <<EOF' \
    'ssh h <<EOF' 'ssh node <<EOF' "ssh h 'bash -s' <<EOF" 'ssh "$(jq -r .host c)" <<EOF' 'ssh "$(python3 -)" <<EOF' 'ssh "$(python3 <f $(id))" <<EOF' \
    'docker exec -i c sh <<EOF' 'docker run --rm -i python <<EOF' 'chroot /mnt <<EOF' '. /dev/stdin <<EOF' 'source /dev/stdin <<EOF' \
    'cat <<EOF' 'cat <<EOF | bash' 'cat >&2 <<EOF' 'tee x.sh <<EOF' 'cat >"$work/x y.sh" <<EOF' 'cat > ~/.bashrc <<EOF' \
    'install -m755 /dev/stdin "$d/run" <<EOF' 'echo python3 - <<EOF' 'python3 gen.py | ssh h <<EOF' 'python3 gen.py && bash <<EOF' \
    'python3 - 3<<EOF' 'python3 - {fd}<<EOF' 'python3 - <in 03<<EOF' 'python3 gen.py & bash <<EOF' 'python3 gen.py; bash <<EOF' 'python3 filter.py <<EOF >run' 'perl -pe "s/a/b/" <<EOF >run' \
    'python3 -cpass <<EOF' 'python3 -mfoo <<EOF' 'perl -e1 <<EOF' 'ruby -eexit <<EOF' 'node --eval=0 <<EOF' \
    'env bash <<EOF' 'dash <<EOF' 'tcsh <<EOF' 'ssh h bash <<EOF' 'docker exec -i node sh <<EOF' \
    'tee -a "$work/ps" <<EOF' 'cat >"$(dirname "$0")/run.sh" <<EOF' 'cat >"$work/stub-bin/ps" <<EOF' \
    "cat >'pre push' <<EOF" 'cat >"$hook" <<EOF' 'cat <<EOF >helper.bash' 'cat <<EOF >>helper' \
    'cat <<EOF >&2' 'cat 2>/dev/null <<EOF' 'cat >notes.txt <<EOF' 'cat >"$work/x y.json" <<EOF' \
    'cat >"$work/a.py" <<EOF' 'awk -f- x <<EOF >out' 'psql "$dsn" <<EOF' \
    'python3 2>&1 gen.py <<EOF >run' 'python3 >run gen.py <<EOF' 'python3 >"run 1" gen.py <<EOF' 'python3 -u 2>log gen.py <<EOF' \
    'python3 2>/dev/null -c x <<EOF' 'python3 >run -mfoo <<EOF' 'python3 <in gen.py <<EOF' 'perl >run -pe "s/a/b/" <<EOF' 'node >run gen.js <<EOF' \
    'python3 <<EOF gen.py' 'python3 <<EOF >run gen.py' 'python3 <<EOF -c x' 'perl <<EOF -pe "s/a/b/" >run' 'python3 3<&0 <<EOF gen.py' \
    '(python3 gen.py) <<EOF' 'python3 -- gen.py <<EOF' 'python3 >run "gen.py" <<EOF' 'python3 <<EOF "a;b"' 'perl3>run <<EOF' \
    'cat >$(dirname $(realpath "$0"))/python3 <<EOF' 'python3 <<EOF >$(dirname $(realpath "$0"))/log gen.py' \
    'cat >+(dir)/python3 <<EOF' 'python3 <<EOF >+(out) gen.py' '(cat >x.sh; python3 - x) <<EOF' 'python3 $(echo gen.py) <<EOF' \
    'grep "; $python" <<EOF' 'grep "; python3 - x" <<EOF' 'python3 0 <<EOF' 'python3 v0<<EOF' 'python3 2&>out <<EOF' \
    'python3 <<EOF <gen.py' 'python3 <<EOF 3<&0 <gen.py' 'python3 <<EOF >"$work/a #b" gen.py' "python3 '\$[' gen.py ']' <<EOF" \
    'python3 <<EOF 0</dev/null' 'python3 00<in <<EOF' 'perl0<<EOF' \
    "python3 >'\$[' gen.py ']' <<EOF" 'python3 - | bash <<EOF' 'python3 - && bash <<EOF' 'python3 - & bash <<EOF' 'python3 <<EOF >out#1 gen.py' \
    'python3 - <<EOF <gen.py' 'python3 - x<gen.py <<EOF' 'python3 - <<EOF 0<gen.py' 'python3 - 3<&0 <<EOF <gen.py' \
    'python3 - <<EOF <<<"$x"' 'python3 - <<EOF 3<&0 0>&4' 'python3 - 00>x <<EOF' \
    'python3 {0}>out <<EOF' 'python3 - <<EOF {0}<gen.py' 'python3 - {a[0]}<<EOF' 'Aä=1 python3 <<EOF' \
    'python3 - # <<EOF' 'echo hi # ; python3 <<EOF' 'python3 $((0)) <<EOF' 'python3 - <<EOF 3$((0))<gen.py' \
    'python3 - <<EOF \" <gen.py \"' 'python3 - <<EOF "a\" # " <gen.py' 'python3 - <<EOF \ # <gen.py' \
    "python3 <<EOF >\$'\\'' gen.py # '" "python3 - <<'EOF\" ' <gen.py # '" 'python3 - "cat <<EOF "' \
    "grep '\"; python3 - \"' \\\" <<EOF" 'grep "; python3 - <<EOF' \
    "python3 >\$'\\'' gen.py \\' <<EOF" "python3 - <<EOF \\' <gen.py \\'" 'echo \; python3 <<EOF' \
    'echo \" # "" ; python3 <<EOF' 'python3 - <<EOF"x"' \
    "echo \$'\\'' # '; python3 <<EOF" "grep \$'\\'; python3 - <<EOF" "grep '; python3 - <<EOF" \
    "python3 - <<EOF \$'\\'' <gen.py \\'" "python3 - {a[']']}<<EOF" 'python3 - {a["]"]}<<EOF' \
    "python3 - 'cat <<EOF '" 'python3 >"a <<EOF "' "python3 >'a <<EOF '" 'X="a <<EOF " python3' "X='a <<EOF ' python3" 'python3 <<EOF &>out gen.py' \
    'python3 >"a(b)" <<EOF' 'python3 >"`id`" <<EOF' 'python3 >"a\\" <<EOF' \
    'true ;# ; python3 <<EOF' 'true |# ; python3 <<EOF' 'true &# ; python3 <<EOF' '(true)# ; python3 <<EOF' '(# ; python3 <<EOF' \
    'echo "`date` #1" # ; python3 <<EOF' 'x=${y#a} # ; python3 <<EOF' \
    '"$python" - # - "$1" <<EOF' '(bash <<EOF))' '0X=1 python3 <<EOF' 'X="a"b" python3 <<EOF' \
    'X="a\" python3 <<EOF' 'X="a`b" python3 <<EOF' "X='a'b' python3 <<EOF" 'apython3 <<EOF' 'bash <<"EOF"' \
    'bash <<EOF&' 'bash <<EOF<in' 'bash <<EOF>out' 'bash <<EOF|cat' "echo \$'\\'' #\$''; python3 <<EOF" 'echo $[ <<EOF' \
    'echo `echo "a" #`";$( python3 <<EOF' 'grep "; $python <<EOF' 'jruby <<EOF' 'outlet "a << EOF "; python3 <<EOF' \
    'perl3<in <<EOF' 'python3 - "a"<in"b" <<EOF' 'python3 - "a(b" <<EOF' 'python3 - "a)b" <<EOF' \
    'python3 - "a\b" <<EOF' 'python3 - "a`b" <<EOF' 'python3 - $["1" << 2] <<EOF' 'python3 - $[1 << `echo 2`] <<EOF' \
    'python3 - $[] << 2] <<EOF' 'python3 - $[a["1"] << 2] <<EOF' "python3 - \$[a['1'] << 2] <<EOF" \
    'python3 - $[a[`echo 1`] << 2] <<EOF' "python3 - 'a' <in 'b' <<EOF" "python3 - 'a(b' <<EOF" "python3 - 'a)b' <<EOF" \
    'python3 - <<EOF a(b' 'python3 - >3<<EOF' 'python3 - `cat` <<EOF' 'python3 - a3<in <<EOF' 'python3 - {Fd_1}<<EOF' \
    'python3 - {_fD}<<EOF' 'python3 - {a[""]}<<EOF' "python3 - {a['']}<<EOF" 'python3 - {a[]}<<EOF' 'python3 0>x <<EOF' \
    'python3 <<<<EOF' 'python3 >"a"b" <<EOF' 'python3 >"a(b" <<EOF' 'python3 >"a)b" <<EOF' "python3 >'a(b' <<EOF" \
    "python3 >'a)b' <<EOF" 'python3 >0<<EOF' 'python3 {}<in <<EOF' 'sshnode <<EOF' \
    "x=\"it's \`date \$( (true); python3 <<EOF" 'x=${y#a # ; python3 <<EOF' 'x=${y#{ # } ; python3 <<EOF' \
    'echo `echo.a" #`";$( python3 <<EOF' 'python3 - $[a[12]] << 2] <<EOF' 'x=${y#basha } # } 1 << 2; python3 <<EOF'
# shellcheck disable=SC2016 # the commands are text of the checked file
expect_heredocs program 0 "func_headers_check: ok (" edit_program \
    'python3 <<EOF' 'python3 - <<EOF' 'python3 -I - "$0" <<EOF' 'python3 - "$work/x.sh" 2>&1 <<EOF' 'python3 >out 2>&1 <<EOF' \
    'python3 - &>out <<EOF' 'python3 - 0<<EOF' 'python3 - v3<<EOF' '/usr/bin/python3.14 - <<EOF' '"$python" -I - "$1" <<EOF' 'if ! python3 - <<EOF' 'x=$(python3 - <<EOF' \
    'out="$(run_bounded 30 env PATH="$work/bin:$PATH" python3 -I - "$1" 2>&1 <<EOF' 'timeout 5 python3 - "$(pwd)" <<EOF' \
    'perl <<EOF' 'ruby - <<EOF' 'node --input-type=module - <<EOF' 'python3 - <<EOF | bash' \
    'python3 >|out <<EOF' 'python3 - "$work/x.sh" <<EOF' \
    'python3 <<EOF >out' 'python3 <<EOF >"$work/x y" 2>&1' 'python3 >out - <<EOF' 'python3 <<EOF - "$0"' 'python3 - <<EOF "$1" >out' \
    'python3 <<EOF || exit 1' 'python3 <<EOF # note' 'perl 2>/dev/null <<EOF' 'python3 3<&0 <<EOF' 'python3 <<EOF; echo x' \
    '(python3 <<EOF >out)' 'python3 <<EOF 3<<EOF' 'python3 &>out <<EOF' \
    'python3 0<<EOF' 'python3 >out 0<<EOF' 'python3 >"$(dirname $(realpath "$0"))/out" <<EOF' \
    'python3 <<EOF >"$work/a #b"' 'python3 - <<EOF "arg #1" # note' \
    "python3 <<EOF >'a #b'" 'python3 <<EOF && true' 'python3 <<EOF &' 'python3 <<EOF >|out' \
    'python3 02>/dev/null <<EOF' 'python3 {fd}>out <<EOF' '0<<EOF python3' \
    'python3 - "a<b" <<EOF' 'python3 - 3<in x <<EOF' 'python3 - <<EOF {fd}<&0 x' 'python3 - x0>y <<EOF' 'python3 - 10>y <<EOF' \
    'python3 {_0}>out <<EOF' 'python3 - "a;b" <<EOF' 'X=$((1 << 2)) python3 <<EOF' "python3 - \"\$1\"'x' <<EOF" \
    'python3 - $[1 << 2] <<EOF' 'echo "a\" # b"; python3 <<EOF' "echo '\"'; python3 <<EOF" \
    "echo \$'\\' # '; python3 <<EOF" 'echo "`echo '\''"'\''`"; python3 <<EOF' \
    'echo "`date` #1"; python3 <<EOF' 'echo "`echo "a" #`"; python3 <<EOF' 'x=${y% #*}; python3 <<EOF' 'x=a#b; python3 <<EOF' \
    "x=\"it's \$( (true); python3 <<EOF" \
    '"$node" <<EOF' '"$perl" <<EOF' '"$ruby" <<EOF' '"${node}" <<EOF' '"${perl}" <<EOF' '"${python}" <<EOF' \
    '"${ruby}" <<EOF' '$node <<EOF' '$perl <<EOF' '$python <<EOF' '$ruby <<EOF' '${node} <<EOF' '${perl} <<EOF' \
    '${python} <<EOF' '${ruby} <<EOF' './python3 <<EOF' '/opt/a-b.c/node <<EOF' '/opt/a-b.c/ruby <<EOF' \
    '/opt/a-b/python3 <<EOF' 'X0=1 python3 <<EOF' "X='a b' python3 <<EOF" 'X=1  python3 <<EOF' \
    'X=a/b.c:$d+e-f python3 <<EOF' 'X_Y=1 python3 <<EOF' 'Xx=1 python3 <<EOF' '_X=1 python3 <<EOF' \
    'do exec python3 <<EOF' 'echo "`echo a" #`"; python3 <<EOF' "echo '\\'' # '; python3 <<EOF" \
    'elif command python3 <<EOF' 'else while python3 <<EOF' 'let  "x = a << EOF "; python3 <<EOF' \
    "let 'x = a << EOF '; python3 <<EOF" 'node  --input-type=module <<EOF' 'nohup python3 <<EOF' 'python3  -I <<EOF' \
    'python3 &>>-e1 <<EOF' 'python3 - $[a[12] << 2] <<EOF' "python3 - '' <<EOF" 'python3 - 0 <<EOF' "python3 - <<'EOF'" \
    'python3 - <<EOF 3<<X' 'python3 - {Fd_1}<in <<EOF' 'python3 - {_fD}<in <<EOF' 'python3 - {a[[]}<<EOF' \
    'python3 - {a[b]c]}<<EOF' 'python3 - {}<<EOF' 'python3 -bBdEiIOPqsSuvx <<EOF' 'python3 00<<EOF' \
    'python3 3<>in <<EOF' 'python3 <<EOF -' "python3 <<EOF >'a' #b'" 'python3 > a.b <<EOF' 'python3 >${out} <<EOF' \
    'python3 >a+b <<EOF' 'python3 >a:b <<EOF' 'python3 >out~ <<EOF' 'python3 {FD}>y <<EOF' 'python3 {Fd_1}<in <<EOF' \
    'python3 {Fd_1}>y <<EOF' 'python3 {_fd}<in <<EOF' 'python3 {fD2}<in <<EOF' 'python3>>out <<EOF' \
    'sudo python3 <<EOF' 'then until python3 <<EOF' 'time  python3 <<EOF' 'timeout  5 python3 - <<EOF' \
    'timeout 1.5 python3 <<EOF' 'timeout 1d python3 <<EOF' 'timeout 5  python3 - <<EOF' 'timeout 5h python3 <<EOF' \
    'timeout 5m python3 <<EOF' 'timeout 5s python3 <<EOF' 'x=${y#"a } # "} ; python3 <<EOF' \
    "x=\${y#'a } # '} ; python3 <<EOF" 'x=1 python3 <<EOF' '{ python3 <<EOF' \
   

# Every kind of character that a heredoc name can start with or hold.
expect_heredocs name 0 "func_headers_check: ok (" edit_program_name \
    'python3 <<Name' 'python3 <<name' 'python3 <<_name' 'python3 <<NaME' 'python3 <<n_m' 'python3 <<n09'

if [ "$failed" -ne 0 ]; then
    exit 1
fi
echo "func_headers_check: all cases passed"
