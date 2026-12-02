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

# shellcheck source=tools/ci/test_lib.sh
. "$HERE/test_lib.sh"

# seed_repo DIR: a repository whose base commit holds lib.sh and lib.py, both with headers.
seed_repo() {
    local dir=$1
    new_repo "$dir"
    printf '%s\n' '#!/usr/bin/env bash' '# old_fn says hi.' 'old_fn() {' '    echo hi' '}' \
        '' 'bare_fn() {' '    echo bare' '}' >"$dir/lib.sh"
    printf '%s\n' 'def old():' '    """Say hi."""' '    return 1' '' 'def bare():' '    return 2' >"$dir/lib.py"
    printf '%s\n' 'package lib' '' '// Old says hi.' 'func Old() int {' '    return 1' '}' \
        '' 'func bare() int {' '    return 2' '}' >"$dir/lib.go"
    printf '%s\n' '/// Says hi.' 'pub fn old() -> u8 {' '    1' '}' \
        '' 'fn bare() -> u8 {' '    2' '}' >"$dir/lib.rs"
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
    if [ "$status" -ne "$want" ] || ! printf '%s' "$out" | grep -qF -- "$text"; then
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

# edit_26: new Go function without doc comment refused.
edit_26() {
    printf '%s\n' '' 'func NewFn() int {' '    return 3' '}' >>lib.go
}

# edit_27: edit inside a documented Go function passes.
edit_27() {
    sed -i "s/return 1$/return 11/" lib.go
}

# edit_28: edit inside a bare Go function refused.
edit_28() {
    sed -i "s/return 2$/return 22/" lib.go
}

# edit_29: Go method without doc comment refused.
edit_29() {
    printf '%s\n' '' '// S runs.' 'type S struct{}' '' 'func (s *S) Run() {' '}' >>lib.go
}

# edit_30: Go directive alone is no doc comment.
edit_30() {
    printf '%s\n' '' '//go:noinline' 'func Inl() int {' '    return 4' '}' >>lib.go
}

# edit_31: doc comment above a Go directive passes.
edit_31() {
    printf '%s\n' '' '// Inl is not inlined.' '//go:noinline' 'func Inl() int {' '    return 4' '}' >>lib.go
}

# edit_32: untracked generated Go file skipped.
edit_32() {
    printf '%s\n' '// Code generated by tool; DO NOT EDIT.' '' 'package lib' '' 'func Gen() int {' \
        '    return 5' '}' >gen.go
}

# edit_33: untracked Go file with bare function refused.
edit_33() {
    printf '%s\n' 'package lib' '' 'func Untracked() int {' '    return 6' '}' >new.go
}

# edit_34: one-line Go function without doc comment refused.
edit_34() {
    printf '%s\n' '' 'func One() int { return 1 }' >>lib.go
}

# edit_35: generic Go function without doc comment refused.
edit_35() {
    printf '%s\n' '' 'func Map[T any](v T) T {' '    return v' '}' >>lib.go
}

# edit_36: body edit below a multi-line Go signature refused.
edit_36() {
    printf '%s\n' '' 'func Multi(' '    a int,' ') int {' '    return a' '}' >>lib.go
    git add lib.go && git commit -q -m multi
    sed -i "s/return a$/return a + 1/" lib.go
}

# edit_37: deletion inside a bare Go function refused.
edit_37() {
    printf '%s\n' '' 'func bare2() int {' '    x := 1' '    return x' '}' >>lib.go
    git add lib.go && git commit -q -m bare2
    sed -i "/x := 1/d; s/return x$/return 1/" lib.go
}

# edit_38: generated marker after the package clause does not skip the file.
edit_38() {
    printf '%s\n' 'package lib' '' '// Code generated by tool; DO NOT EDIT.' '' 'func Late() int {' \
        '    return 7' '}' >late.go
}

# edit_39: new Rust function without doc comment refused.
edit_39() {
    printf '%s\n' '' 'pub fn new_fn() -> u8 {' '    3' '}' >>lib.rs
}

# edit_40: edit inside a documented Rust function passes.
edit_40() {
    sed -i "s/^    1$/    11/" lib.rs
}

# edit_41: edit inside a bare Rust function refused.
edit_41() {
    sed -i "s/^    2$/    22/" lib.rs
}

# edit_42: plain // comment is no Rust doc comment.
edit_42() {
    printf '%s\n' '' '// not a doc.' 'fn plain() {' '}' >>lib.rs
}

# edit_43: doc comment above Rust attributes passes.
edit_43() {
    printf '%s\n' '' '/// Runs.' '#[inline]' '#[must_use]' 'pub fn attr() -> u8 {' '    4' '}' >>lib.rs
}

# edit_44: doc comment above a multi-line Rust attribute passes.
edit_44() {
    printf '%s\n' '' '/// Runs.' '#[cfg(any(' '    test,' '    feature = "x"' '))]' 'fn multi_attr() {' '}' >>lib.rs
}

# edit_45: indented Rust method without doc comment refused; its end is found by indent.
edit_45() {
    printf '%s\n' '' '/// S runs.' 'pub struct S;' '' 'impl S {' '    pub async fn run(&self) {' '    }' '}' >>lib.rs
}

# edit_46: Rust trait method declaration without doc comment refused.
edit_46() {
    printf '%s\n' '' '/// T.' 'pub trait T {' '    fn decl(&self) -> u8;' '}' >>lib.rs
}

# edit_47: Rust block doc comment passes.
edit_47() {
    printf '%s\n' '' '/** Block doc. */' 'fn block() {}' >>lib.rs
}

# edit_48: plain Rust block comment is no doc comment.
edit_48() {
    printf '%s\n' '' '/* plain */' 'fn plain_block() {}' >>lib.rs
}

# edit_49: untracked Rust file marked @generated skipped.
edit_49() {
    printf '%s\n' '// @generated by tool' '' 'pub fn gen() {}' >gen.rs
}

# edit_50: one-line Rust function without doc comment refused.
edit_50() {
    printf '%s\n' '' 'fn one() -> u8 { 1 }' >>lib.rs
}

# edit_51: body edit below a Rust where clause refused.
edit_51() {
    printf '%s\n' '' 'fn wh<T>(v: T) -> T' 'where' '    T: Clone,' '{' '    v' '}' >>lib.rs
    git add lib.rs && git commit -q -m where
    sed -i "s/^    v$/    v.clone()/" lib.rs
}

# edit_52: Rust doc attribute passes.
edit_52() {
    printf '%s\n' '' '#[doc = "Docs."]' 'fn doc_attr() {}' >>lib.rs
}

# edit_53: deletion inside a bare Rust function refused.
edit_53() {
    printf '%s\n' '' 'fn bare2() -> u8 {' '    let x = 1;' '    x' '}' >>lib.rs
    git add lib.rs && git commit -q -m bare2
    sed -i "/let x = 1;/d; s/^    x$/    1/" lib.rs
}

# edit_54: Rust visibility and const qualifiers still name the function.
edit_54() {
    printf '%s\n' '' 'pub(crate) const fn qualified() -> u8 { 5 }' >>lib.rs
}

# edit_55: Rust doc comment ending in a link bracket is no attribute.
edit_55() {
    printf '%s\n' '' '/// Uses [S]' 'fn link_doc() {}' >>lib.rs
}

# edit_56: attribute with trailing comment above a Rust doc comment passes.
edit_56() {
    printf '%s\n' '' '/// Allowed.' '#[allow(dead_code)] // kept for tests' 'fn trailing() {}' >>lib.rs
}

# edit_57: an edit to the decorator line alone of a bare Python function is refused (decorators open the function span).
edit_57() {
    printf '%s\n' '' '@functools.cache' 'def deco():' '    return 3' >>lib.py
    git add lib.py && git commit -q -m deco
    sed_edit "s/@functools.cache/@functools.lru_cache/" lib.py
}

# edit_58: the same decorator-only edit of a documented Python function passes.
edit_58() {
    printf '%s\n' '' '@functools.cache' 'def deco_doc():' '    """Return three."""' '    return 3' >>lib.py
    git add lib.py && git commit -q -m deco-doc
    sed_edit "s/@functools.cache/@functools.lru_cache/" lib.py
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
expect "new Go function without doc comment refused" 1 "Go function NewFn has no doc comment" edit_26
expect "edit inside a documented Go function passes" 0 "ok (" edit_27
expect "edit inside a bare Go function refused" 1 "lib.go:8: Go function bare has no doc comment" edit_28
expect "Go method without doc comment refused" 1 "Go function Run has no doc comment" edit_29
expect "Go directive alone is no doc comment" 1 "Go function Inl has no doc comment" edit_30
expect "doc comment above a Go directive passes" 0 "ok (" edit_31
expect "untracked generated Go file skipped" 0 "ok (" edit_32
expect "untracked Go file with bare function refused" 1 "new.go:3: Go function Untracked has no doc comment" edit_33
expect "one-line Go function without doc comment refused" 1 "Go function One has no doc comment" edit_34
expect "generic Go function without doc comment refused" 1 "Go function Map has no doc comment" edit_35
expect "body edit below a multi-line Go signature refused" 1 "Go function Multi has no doc comment" edit_36
expect "deletion inside a bare Go function refused" 1 "Go function bare2 has no doc comment" edit_37
expect "generated marker after package does not skip" 1 "late.go:5: Go function Late has no doc comment" edit_38
expect "new Rust function without doc comment refused" 1 "Rust function new_fn has no doc comment" edit_39
expect "edit inside a documented Rust function passes" 0 "ok (" edit_40
expect "edit inside a bare Rust function refused" 1 "lib.rs:6: Rust function bare has no doc comment" edit_41
expect "plain // comment is no Rust doc comment" 1 "Rust function plain has no doc comment" edit_42
expect "doc comment above Rust attributes passes" 0 "ok (" edit_43
expect "doc comment above multi-line Rust attribute passes" 0 "ok (" edit_44
expect "indented Rust method without doc comment refused" 1 "Rust function run has no doc comment" edit_45
expect "Rust trait declaration without doc comment refused" 1 "Rust function decl has no doc comment" edit_46
expect "Rust block doc comment passes" 0 "ok (" edit_47
expect "plain Rust block comment is no doc comment" 1 "Rust function plain_block has no doc comment" edit_48
expect "untracked generated Rust file skipped" 0 "ok (" edit_49
expect "one-line Rust function without doc comment refused" 1 "Rust function one has no doc comment" edit_50
expect "body edit below a Rust where clause refused" 1 "Rust function wh has no doc comment" edit_51
expect "Rust doc attribute passes" 0 "ok (" edit_52
expect "deletion inside a bare Rust function refused" 1 "Rust function bare2 has no doc comment" edit_53
expect "Rust qualifiers still name the function" 1 "Rust function qualified has no doc comment" edit_54
expect "Rust doc comment ending in a bracket passes" 0 "ok (" edit_55
expect "attribute with trailing comment above doc passes" 0 "ok (" edit_56
expect "decorator-only edit of a bare Python function refused" 1 "lib.py:9: Python function deco has no docstring" edit_57
expect "decorator-only edit of a documented Python function passes" 0 "ok (" edit_58

if [ "$failed" -ne 0 ]; then
    exit 1
fi
echo "func_headers_check: all cases passed"
