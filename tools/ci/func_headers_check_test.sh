#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Cases for func_headers_check.py: each builds a throwaway repository with a base commit, applies
# one change in the working tree and checks the exit status and the named function.
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
check=${FUNC_HEADERS_CHECK:-$HERE/func_headers_check.py}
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

# replace_once FILE OLD NEW: change one fixture fragment without sed dialect differences.
replace_once() {
    python3 -c 'from pathlib import Path; import sys; p = Path(sys.argv[1]); s = p.read_text(); old = sys.argv[2]; assert s.count(old) == 1; p.write_text(s.replace(old, sys.argv[3]))' "$1" "$2" "$3"
}

# expect NAME WANT_STATUS WANT_TEXT EDIT [BASE]: the function EDIT changes the repository in $repo, then the check runs.
expect() {
    local name=$1 want=$2 text=$3 edit=$4 base=${5:-main} forbidden=${6:-} out status bad=0
    repo="$work/$(printf '%s' "$name" | tr -c 'a-z0-9' '-')"
    seed_repo "$repo"
    (cd "$repo" && "$edit")
    set +e
    out=$(python3 -I "$check" --root "$repo" "--base=$base" 2>&1)
    status=$?
    set -e
    if [ "$status" -ne "$want" ] || ! grep -qF -- "$text" <<<"$out"; then
        bad=1
    fi
    if [ -n "$forbidden" ] && grep -qF -- "$forbidden" <<<"$out"; then
        bad=1
    fi
    if [ "$bad" -ne 0 ]; then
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
    sed_edit "s/return 1$/return 11/" lib.go
}

# edit_28: edit inside a bare Go function refused.
edit_28() {
    sed_edit "s/return 2$/return 22/" lib.go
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
    sed_edit "s/return a$/return a + 1/" lib.go
}

# edit_37: deletion inside a bare Go function refused.
edit_37() {
    printf '%s\n' '' 'func bare2() int {' '    _ = 1' '    return 2' '}' >>lib.go
    git add lib.go && git commit -q -m bare2
    sed_edit '/    _ = 1/d' lib.go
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
    sed_edit "s/^    1$/    11/" lib.rs
}

# edit_41: edit inside a bare Rust function refused.
edit_41() {
    sed_edit "s/^    2$/    22/" lib.rs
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
    sed_edit "s/^    v$/    v.clone()/" lib.rs
}

# edit_52: Rust doc attribute passes.
edit_52() {
    printf '%s\n' '' '#[doc = "Docs."]' 'fn doc_attr() {}' >>lib.rs
}

# edit_53: deletion inside a bare Rust function refused.
edit_53() {
    printf '%s\n' '' 'fn bare2() -> u8 {' '    let _unused = 1;' '    2' '}' >>lib.rs
    git add lib.rs && git commit -q -m bare2
    sed_edit '/    let _unused = 1;/d' lib.rs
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

# edit_59: a brace in a Go raw string does not end a bodyless declaration.
edit_59() {
    printf '%s\n' '' 'func raw() string {' '    s := `text' '}' '    more`' '    return s' '}' >>lib.go
    git add lib.go && git commit -q -m raw
    sed_edit 's/return s/return s + "!"/' lib.go;
}
# edit_60: Go opening brace with trailing comment starts the body.
edit_60() {
    printf '%s\n' '' 'func Open() { // body' '    x := 1' '    _ = x' '}' >>lib.go
    git add lib.go && git commit -q -m open
    sed_edit 's/x := 1/x := 2/' lib.go;
}
# edit_61: Unicode Go function names are reported as written.
edit_61() {
    printf '%s\n' '' 'func Grüße() {}' >>lib.go;
}
# edit_62: bodyless Go declaration does not absorb the following documented function.
edit_62() {
    printf '%s\n' '' 'func declaration()' '// Good is documented.' 'func Good() {}' >>lib.go
    git add lib.go && git commit -q -m declaration
    sed_edit 's/func Good() {}/func Good() { _ = 1 }/' lib.go;
}
# edit_63: Go function-like text inside a block comment is not source.
edit_63() {
    printf '%s\n' '' '/*' 'func Hidden() {' 'return 1' '}' '*/' >>lib.go
    sed_edit 's/func Hidden/func Touched/' lib.go;
}
# edit_64: Go function-like text inside a raw string is not source.
edit_64() {
    printf '%s\n' '' 'var text = `' 'func Hidden() {' '}' '`' >>lib.go
    sed_edit 's/func Hidden/func Touched/' lib.go;
}
# edit_65: bare Go nolint directive is not documentation.
edit_65() {
    printf '%s\n' '' '//nolint' 'func NoLint() {}' >>lib.go;
}
# edit_66: Go nolint directive with reason is not documentation.
edit_66() {
    printf '%s\n' '' '//nolint:gosec // reason' 'func NoLintReason() {}' >>lib.go;
}
# edit_67: Go documentation above a nolint directive passes.
edit_67() {
    printf '%s\n' '' '// Good is documented.' '//nolint:gosec' 'func Good() {}' >>lib.go
    git add lib.go && git commit -q -m good
    sed_edit 's/func Good() {}/func Good() { _ = 1 }/' lib.go;
}
# edit_68: deleting Go documentation touches the documented function.
edit_68() {
    sed_edit '3d' lib.go;
}
# edit_69: deleting a Go separator blank line does not touch the next function.
edit_69() {
    sed_edit '6{/^$/d;}' lib.go;
}
# edit_70: brace inside a Rust raw string does not end a bodyless declaration.
edit_70() {
    printf '%s\n' '' 'trait Broken {' '    fn broken();' '}' 'fn raw() {' '    let s = r#"text' '    }' '    more"#;' '}' >>lib.rs
    git add lib.rs && git commit -q -m raw
    sed_edit 's/more/much/' lib.rs;
}
# edit_71: Rust raw identifier is reported as written.
edit_71() {
    printf '%s\n' '' 'pub fn r#match() {}' >>lib.rs;
}
# edit_72: Unicode Rust function name is reported.
edit_72() {
    printf '%s\n' '' 'pub fn grüße() {}' >>lib.rs;
}
# edit_73: four-slash Rust comment is not a doc comment.
edit_73() {
    printf '%s\n' '' '//// no doc' 'fn four_slash() {}' >>lib.rs;
}
# edit_74: triple-star Rust block is not a doc comment.
edit_74() {
    printf '%s\n' '' '/*** no doc */' 'fn triple_star() {}' >>lib.rs;
}
# edit_75: Rust doc hidden metadata is not text documentation.
edit_75() {
    printf '%s\n' '' '#[doc(hidden)]' 'fn hidden() {}' >>lib.rs;
}
# edit_76: Rust doc alias metadata is not text documentation.
edit_76() {
    printf '%s\n' '' '#[doc(alias = "x")]' 'fn alias() {}' >>lib.rs;
}
# edit_77: blank line after Rust line doc remains attached.
edit_77() {
    printf '%s\n' '' '/// documented' '' 'fn blank_doc() {}' >>lib.rs;
}
# edit_78: plain comment after Rust line doc remains attached.
edit_78() {
    printf '%s\n' '' '/// documented' '// note' 'fn plain_after_doc() {}' >>lib.rs;
}
# edit_79: plain Rust line comment alone remains undocumented.
edit_79() {
    printf '%s\n' '' '// only plain' 'fn only_plain() {}' >>lib.rs;
}
# edit_80: trailing comment after Rust block doc is ignored.
edit_80() {
    printf '%s\n' '' '/** documented */ // trailing' 'fn block_trailing() {}' >>lib.rs;
}
# edit_81: trailing comment after Rust attribute is ignored.
edit_81() {
    printf '%s\n' '' '/// documented' '#[inline] // trailing' 'fn attr_trailing() {}' >>lib.rs;
}
# edit_82: Rust block docs are scanned beyond twenty lines.
edit_82() {
    { printf '%s\n' '' '/**'
    for _ in $(seq 1 25)
    do printf '%s\n' ' * line'
    done
    printf '%s\n' ' */' 'fn long_doc() {}'
    } >>lib.rs;
}
# edit_83: nested Rust block comment retains the outer doc opener.
edit_83() {
    printf '%s\n' '' '/** outer /* nested */ still doc */' 'fn nested_doc() {}' >>lib.rs;
}
# edit_84: nested doc inside plain Rust block does not make it documentation.
edit_84() {
    printf '%s\n' '/* plain /* nested doc /** */ */ */' 'fn nested_plain() {}' >new.rs;
}
# edit_85: unrelated Rust doc attribute above a bracket-ending comment is not attached.
edit_85() {
    printf '%s\n' '' '#[doc = "Unrelated."]' 'pub struct S;' '// see [S]' 'fn unrelated() {}' >>lib.rs;
}
# edit_86: function-like Rust text inside macro_rules is not source.
edit_86() {
    printf '%s\n' '' 'macro_rules! hidden {' '    () => {' '        fn Hidden() {}' '    };' '}' >>lib.rs
    sed_edit 's/fn Hidden/fn Touched/' lib.rs;
}
# edit_87: function inside proptest invocation remains visible.
edit_87() {
    printf '%s\n' '' 'proptest! {' '    fn property() {' '        prop_assert!(true);' '    }' '}' >>lib.rs
    git add lib.rs && git commit -q -m property
    sed_edit 's/prop_assert!(true)/prop_assert!(1 == 1)/' lib.rs;
}
# edit_88: bodyless extern Rust function without ABI is recognized.
edit_88() {
    printf '%s\n' '' 'pub extern fn no_abi();' >>lib.rs;
}
# edit_89: deleting Rust line docs touches the function.
edit_89() {
    sed_edit '1d' lib.rs;
}
# edit_90: deleting Rust doc attribute touches the function.
edit_90() {
    printf '%s\n' '#[doc = "Old docs."]' 'fn old() -> u8 {' '    1' '}' '' 'fn bare() -> u8 {' '    2' '}' >lib.rs
    git add lib.rs && git commit -q -m docattr
    sed_edit '1d' lib.rs;
}
# edit_91: deleting Rust separator blank line does not touch the next function.
edit_91() {
    sed_edit '5{/^$/d;}' lib.rs;
}
# edit_92: inserted documented function and blank separator leave bare function untouched.
edit_92() {
    replace_once lib.rs $'\nfn bare()' $'\n/// New.\npub fn new_fn() {}\n\nfn bare()'
}
# edit_93: added plain comment in bare Rust header touches the function.
edit_93() {
    replace_once lib.rs $'}\n\nfn bare()' $'}\n// note\nfn bare()'
}
# edit_94: @generated inside a Rust string does not skip the file.
edit_94() {
    printf '%s\n' 'fn string_marker() {' '    let s = "@generated";' '    let _ = s;' '}' >>lib.rs;
}
# edit_95: exact Rust generated marker skips the file.
edit_95() {
    printf '%s\n' '// @generated by tool' '' 'pub fn gen_new() {}' >gen.rs;
}
# edit_96: deleting shell documentation touches the function.
edit_96() {
    sed_edit '2d' lib.sh;
}

# edit_97: a brace inside an escaped, multiline Rust string stays inside the function.
edit_97() {
    printf '%s\n' '' 'fn normal_multiline() {' '    let s = "a \" b' '}' '";' '    let value = 1;' '}' >>lib.rs
    git add lib.rs && git commit -q -m normal-multiline
    sed_edit 's/value = 1/value = 2/' lib.rs
}

# edit_98: function text inside a multiline Rust string is not a function.
edit_98() {
    printf '%s\n' '' 'const TEXT: &str = "prefix' 'fn fake() {}' 'suffix";' >>lib.rs
    sed_edit 's/fn fake/fn edited/' lib.rs
}

# edit_99: function text inside a multiline Rust byte string is not a function.
edit_99() {
    printf '%s\n' '' 'const BYTES: &[u8] = b"prefix' 'fn fake_byte() {}' 'suffix";' >>lib.rs
    sed_edit 's/fn fake_byte/fn edited_byte/' lib.rs
}

# edit_100: Rust char literals hide braces and escaped quotes while lifetimes remain code.
edit_100() {
    printf '%s\n' '' "fn chars<'a>(value: &'a str) {" "    let brace = '{';" "    let quote = '\\'';" '    let changed = value.len();' '}' >>lib.rs
    git add lib.rs && git commit -q -m chars
    sed_edit 's/changed = value.len()/changed = value.len() + 1/' lib.rs
}

# edit_101: same-line Rust attributes do not hide an undocumented function.
edit_101() {
    printf '%s\n' '' '#[inline] fn inline_bare() {}' >>lib.rs
}

# edit_102: same-line text doc attributes document the function.
edit_102() {
    printf '%s\n' '' '#[doc = "Runs."] fn inline_doc() {}' >>lib.rs
}

# edit_103: patch payload +++ count is not a file header.
edit_103() {
    printf '%s\n' '' '// Raw is documented.' 'func Raw() string {' '    return `text' '    more`' '}' '' 'func later() int {' '    return 2' '}' >>lib.go
    git add lib.go && git commit -q -m payload
    replace_once lib.go '    more`' $'++ count\n    more`'
    replace_once lib.go $'func later() int {\n    return 2' $'func later() int {\n    return 3'
}

# edit_104: replacing Rust docs with an empty row still touches the function.
edit_104() {
    replace_once lib.rs '/// Says hi.' ' '
}

# edit_105: a Rust string continuation escapes its newline, not its next quote.
edit_105() {
    printf '%s\n' '' $'const TEXT: &str = "text \\' '";' 'fn continued() {' '    let _value = 1;' '}' >>lib.rs
    git add lib.rs && git commit -q -m continued
    replace_once lib.rs 'let _value = 1' 'let _value = 2'
}

# edit_106: a lifetime apostrophe does not consume a later string quote.
edit_106() {
    printf '%s\n' '' "fn lifetime<'a>() {" "    let _: &'a str = \"' }\";" '    let _value = 1;' '}' >>lib.rs
    git add lib.rs && git commit -q -m lifetime
    replace_once lib.rs 'let _value = 1' 'let _value = 2'
}

# edit_107: a deleted multiline doc attribute touches its Rust function.
edit_107() {
    printf '%s\n' '#[doc = concat!(' '    "Old docs"' ')]' 'fn old() {}' >new.rs
    git add new.rs && git commit -q -m multi-doc
    sed_edit '1,3d' new.rs
}

# edit_108: a Go line directive in a block is not documentation.
edit_108() {
    printf '%s\n' '' '/*line old.go:10*/' 'func Directed() {}' >>lib.go
}

# edit_109: generated text inside a Go block does not skip the file.
edit_109() {
    printf '%s\n' '/*' '// Code generated example. DO NOT EDIT.' '*/' 'package lib' '' 'func BlockGenerated() {}' >new.go
}

# edit_110: a Rust doc-like row inside a plain block is not documentation.
edit_110() {
    printf '%s\n' '' '/* ordinary' '/// not docs */' 'fn block_line() {}' >>lib.rs
}

# edit_111: const-generic braces are part of the Rust signature.
edit_111() {
    printf '%s\n' '' 'trait Bound<const N: usize> {}' 'fn const_generic<T: Bound<{ 1 }>>() {' '    let _value = 1;' '}' >>lib.rs
    git add lib.rs && git commit -q -m const-generic
    replace_once lib.rs 'let _value = 1' 'let _value = 2'
}

# edit_112: macro_rules body can begin after the name row.
edit_112() {
    printf '%s\n' '' 'macro_rules! make' '{' '    () => {' '        fn made() {}' '    };' '}' >>lib.rs
}

# edit_113: Rust generated text in a raw string does not skip the file.
edit_113() {
    printf '%s\n' 'const TEXT: &str = r#"' '// @generated by tool' '"#;' 'fn raw_generated() {}' >new.rs
}

# edit_114: oversized Go source fails closed instead of reporting success.
edit_114() {
    printf '%s\n' 'package lib' >large.go
    for ((i = 0; i < 20000; i++)); do printf '\n'; done >>large.go
    printf '%s\n' 'func AfterLimit() {}' >>large.go
}

# edit_115: an actual Go block comment remains documentation.
edit_115() {
    printf '%s\n' '' '/* Docs. */' 'func BlockDocs() {}' >>lib.go
}

# edit_116: Rust docs after a separate attribute remain attached.
edit_116() {
    printf '%s\n' '' '#[inline]' '/// Documented.' 'fn after_attribute() {}' >>lib.rs
}

# edit_117: replacing a Go doc line with a blank still touches the function.
edit_117() {
    replace_once lib.go '// Old says hi.' ' '
}

# edit_119: a Rust same-line metadata attribute does not document the function.
edit_119() {
    printf '%s\n' '' '#[doc(hidden)] fn metadata() {}' >>lib.rs
}

# edit_120: const-expression comparison does not close Rust generic arguments.
edit_120() {
    printf '%s\n' '' 'trait Bound<const N: bool> {}' 'fn compare<T: Bound<{ 2 > 1 }>>() {' '    let _value = 1;' '}' >>lib.rs
    git add lib.rs && git commit -q -m generic-compare
    replace_once lib.rs 'let _value = 1' 'let _value = 2'
}

# edit_121: a parenthesized macro_rules body can begin on the next line.
edit_121() {
    printf '%s\n' '' 'macro_rules! paren' '(' '    () => {' '        fn made_paren() {}' '    };' ');' >>lib.rs
}

# edit_122: Rust generated text in a normal multiline string is not a marker.
edit_122() {
    printf '%s\n' 'const TEXT: &str = "' '// @generated by tool' '";' 'fn normal_generated() {}' >new.rs
}

# edit_123: oversized Rust source fails closed.
edit_123() {
    printf '%s\n' '// source' >large.rs
    for ((i = 0; i < 20000; i++)); do printf '\n'; done >>large.rs
    printf '%s\n' 'fn after_limit() {}' >>large.rs
}

# edit_124: a less-than comparison inside a const generic stays in that argument.
edit_124() {
    printf '%s\n' '' 'trait Bound<const N: bool> {}' 'fn before<T: Bound<{ 1 < 2 }>>() {}' '/// Documented.' 'fn after() {}' >>lib.rs
    git add lib.rs && git commit -q -m generic-less
    replace_once lib.rs 'fn after() {}' 'fn after() { let _x = 1; }'
}

# edit_125: a bracketed macro_rules body can begin on the next line.
edit_125() {
    printf '%s\n' '' 'macro_rules! brackets' '[' '    () => {' '        fn made_bracket() {}' '    };' '];' >>lib.rs
}

# edit_126: exactly twenty thousand Go lines still receive a complete scan.
edit_126() {
    printf '%s\n' 'package lib' >large.go
    for ((i = 0; i < 19998; i++)); do printf '\n'; done >>large.go
    printf '%s\n' 'func AtLimit() {}' >>large.go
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
expect "Go raw string brace does not end bodyless declaration" 1 "lib.go:12: Go function raw has no doc comment" edit_59 main 'Go function declaration'
expect "Go opening brace with trailing comment starts body" 1 "lib.go:12: Go function Open has no doc comment" edit_60
expect "Unicode Go function name reported" 1 "lib.go:12: Go function Grüße has no doc comment" edit_61
expect "bodyless Go declaration followed by documented function" 0 "ok (" edit_62
expect "Go function text in block comment ignored" 0 "ok (" edit_63
expect "Go function text in raw string ignored" 0 "ok (" edit_64
expect "bare Go nolint directive refused" 1 "lib.go:13: Go function NoLint has no doc comment" edit_65
expect "Go nolint directive with reason refused" 1 "lib.go:13: Go function NoLintReason has no doc comment" edit_66
expect "Go doc above nolint passes" 0 "ok (" edit_67
expect "deleting Go doc comment touches function" 1 "lib.go:3: Go function Old has no doc comment" edit_68
expect "deleting Go separator blank passes" 0 "ok (" edit_69
expect "Rust raw string brace does not end bodyless declaration" 1 "Rust function raw has no doc comment" edit_70 main 'Rust function broken'
expect "Rust raw identifier reported" 1 "lib.rs:10: Rust function r#match has no doc comment" edit_71
expect "Unicode Rust name reported" 1 "lib.rs:10: Rust function grüße has no doc comment" edit_72
expect "four slash Rust comment refused" 1 "lib.rs:11: Rust function four_slash has no doc comment" edit_73
expect "triple star Rust block refused" 1 "lib.rs:11: Rust function triple_star has no doc comment" edit_74
expect "Rust doc hidden metadata refused" 1 "lib.rs:11: Rust function hidden has no doc comment" edit_75
expect "Rust doc alias metadata refused" 1 "lib.rs:11: Rust function alias has no doc comment" edit_76
expect "Rust doc followed by blank line passes" 0 "ok (" edit_77
expect "Rust doc followed by plain comment passes" 0 "ok (" edit_78
expect "plain Rust comment alone refused" 1 "lib.rs:11: Rust function only_plain has no doc comment" edit_79
expect "Rust block doc trailing comment passes" 0 "ok (" edit_80
expect "Rust attribute trailing comment passes" 0 "ok (" edit_81
expect "long Rust block doc passes" 0 "ok (" edit_82
expect "nested Rust doc block passes" 0 "ok (" edit_83
expect "nested doc in plain Rust block refused" 1 "new.rs:2: Rust function nested_plain has no doc comment" edit_84
expect "unrelated Rust doc attribute refused" 1 "lib.rs:13: Rust function unrelated has no doc comment" edit_85
expect "Rust macro_rules function text ignored" 0 "ok (" edit_86
expect "Rust proptest function remains visible" 1 "lib.rs:11: Rust function property has no doc comment" edit_87
expect "Rust extern without ABI recognized" 1 "lib.rs:10: Rust function no_abi has no doc comment" edit_88
expect "deleting Rust line docs touches function" 1 "lib.rs:1: Rust function old has no doc comment" edit_89
expect "deleting Rust doc attribute touches function" 1 "lib.rs:1: Rust function old has no doc comment" edit_90
expect "deleting Rust separator blank passes" 0 "ok (" edit_91
expect "insert documented Rust function before bare passes" 0 "ok (" edit_92
expect "adding Rust plain header comment touches function" 1 "lib.rs:6: Rust function bare has no doc comment" edit_93
expect "Rust generated string marker still checked" 1 "lib.rs:9: Rust function string_marker has no doc comment" edit_94
expect "Rust generated marker skips file" 0 "ok (" edit_95
expect "deleting shell doc touches function" 1 "lib.sh:2: shell function old_fn has no header comment" edit_96

expect "Rust multiline normal string brace preserves function span" 1 "lib.rs:10: Rust function normal_multiline has no doc comment" edit_97
expect "Rust multiline normal string hides function text" 0 "ok (" edit_98
expect "Rust multiline byte string hides function text" 0 "ok (" edit_99
expect "Rust char literal braces and quotes preserve function span" 1 "lib.rs:10: Rust function chars has no doc comment" edit_100
expect "same-line Rust plain attribute leaves function bare" 1 "Rust function inline_bare has no doc comment" edit_101
expect "same-line Rust doc attribute counts" 0 "ok (" edit_102
expect "diff payload resembling target header keeps active path" 1 "Go function later has no doc comment" edit_103
expect "replacing Rust docs with blank touches function" 1 "Rust function old has no doc comment" edit_104
expect "Rust string continuation preserves next function body" 1 "Rust function continued has no doc comment" edit_105
expect "Rust lifetime before quote preserves body" 1 "Rust function lifetime has no doc comment" edit_106
expect "deleted multiline Rust doc attribute touches function" 1 "Rust function old has no doc comment" edit_107
expect "Go block line directive is not documentation" 1 "Go function Directed has no doc comment" edit_108
expect "Go generated marker inside block is ignored" 1 "Go function BlockGenerated has no doc comment" edit_109
expect "Rust line doc inside plain block is ignored" 1 "Rust function block_line has no doc comment" edit_110
expect "Rust const-generic braces stay in signature" 1 "Rust function const_generic has no doc comment" edit_111
expect "Rust macro_rules next-line body is ignored" 0 "ok (" edit_112
expect "Rust raw string generated marker is ignored" 1 "Rust function raw_generated has no doc comment" edit_113
expect "oversized Go source fails closed" 2 "cannot run" edit_114
expect "ordinary Go block doc passes" 0 "ok (" edit_115
expect "Rust docs after another attribute pass" 0 "ok (" edit_116
expect "replacing Go docs with blank touches function" 1 "Go function Old has no doc comment" edit_117
expect "same-line Rust metadata remains bare" 1 "Rust function metadata has no doc comment" edit_119
expect "Rust const comparison stays in signature" 1 "Rust function compare has no doc comment" edit_120
expect "Rust parenthesized macro next-line body ignored" 0 "ok (" edit_121
expect "Rust normal string generated marker ignored" 1 "Rust function normal_generated has no doc comment" edit_122
expect "oversized Rust source fails closed" 2 "cannot run" edit_123
expect "Rust less-than const expression does not absorb next function" 0 "ok (" edit_124
expect "Rust bracketed macro next-line body ignored" 0 "ok (" edit_125
expect "Go function at scan limit is checked" 1 "Go function AtLimit has no doc comment" edit_126

if [ "$failed" -ne 0 ]; then
    exit 1
fi
echo "func_headers_check: all cases passed"
