#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Planted cases for pnpm_patch_keys_check.py.
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
check=$HERE/pnpm_patch_keys_check.py
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=tools/ci/test_lib.sh
. "$HERE/test_lib.sh"

# Read both bounds without running the checker CLI.
bounds=$(python3 -I -B -c 'import runpy, sys; g = runpy.run_path(sys.argv[1]); print(g["MAX_FILES"], g["MAX_BYTES"])' "$check")
read -r max_files max_bytes <<< "$bounds"

# workspace KEY VALUE: write one patched dependency to the workspace file.
workspace() {
    printf '%s\n' 'patchedDependencies:' "  '$1': ${2:-patches/test.patch}" > pnpm-workspace.yaml
}

# tracked_workspace KEY VALUE: write and stage one workspace file.
tracked_workspace() {
    workspace "$@"
    git add pnpm-workspace.yaml
}

# expect NAME WANT_RC NEEDLE SETUP [NEEDLE2]: check one repository case.
expect() {
    local name=$1 want=$2 needle=$3 setup=$4 repo out status=0
    repo="$work/$name"
    new_repo "$repo"
    (cd "$repo" && "$setup")
    out=$(python3 -I "$check" --root "$repo" 2>&1) || status=$?
    check_case "$name" "$want" "$status" "$needle" "$out"
    if [ "$#" -gt 4 ]; then
        check_case "$name" "$want" "$status" "$5" "$out"
    fi
    echo "ok   $name $status"
}

# setup_exact_scoped: track an exact scoped package key.
setup_exact_scoped() { tracked_workspace '@redocly/openapi-core@1.34.20'; }

# setup_exact_unscoped: track an exact unscoped package key.
setup_exact_unscoped() { tracked_workspace 'left-pad@1.3.0'; }

# setup_exact_eq: track an equals-prefixed exact key.
setup_exact_eq() { tracked_workspace 'a@=1.2.3'; }

# setup_exact_v: track a v-prefixed exact key.
setup_exact_v() { tracked_workspace 'a@v1.2.3'; }

# setup_exact_pre: track an exact prerelease key.
setup_exact_pre() { tracked_workspace 'a@1.2.3-rc.1'; }

# setup_exact_build: track an exact build-metadata key.
setup_exact_build() { tracked_workspace 'a@1.2.3+b1'; }

# setup_tag: track a tag selector.
setup_tag() { tracked_workspace 'a@latest'; }

# setup_nested_exact: track a clean root and an exact nested workspace.
setup_nested_exact() { tracked_workspace 'a'; mkdir -p sub; (cd sub && workspace 'a@1.2.3'); git add sub/pnpm-workspace.yaml; }

# setup_mixed: track one accepted and one exact key in one file.
setup_mixed() {
    printf '%s\n' 'patchedDependencies:' "  'a@^1.0.0': patches/a.patch" "  'b@1.2.3': patches/b.patch" > pnpm-workspace.yaml
    git add pnpm-workspace.yaml
}

# setup_mixed_exact_first: track an exact key before an accepted key.
setup_mixed_exact_first() {
    printf '%s\n' 'patchedDependencies:' "  'b@1.2.3': patches/b.patch" "  'a@^1.0.0': patches/a.patch" > pnpm-workspace.yaml
    git add pnpm-workspace.yaml
}

# setup_non_string_key ARGS: track an integer key.
setup_non_string_key() { printf '%s\n' 'patchedDependencies:' '  1: patches/test.patch' > pnpm-workspace.yaml; git add pnpm-workspace.yaml; }

# setup_non_string_key_then_exact ARGS: track an integer key before an exact key.
setup_non_string_key_then_exact() {
    printf '%s\n' 'patchedDependencies:' '  1: patches/test.patch' "  'a@1.2.3': patches/test.patch" > pnpm-workspace.yaml
    git add pnpm-workspace.yaml
}

# setup_exact_then_non_string_key ARGS: track an exact key before an integer key.
setup_exact_then_non_string_key() {
    printf '%s\n' 'patchedDependencies:' "  'a@1.2.3': patches/test.patch" '  1: patches/test.patch' > pnpm-workspace.yaml
    git add pnpm-workspace.yaml
}

# setup_exact_pre_hyphen ARGS: track an exact prerelease with a hyphen.
setup_exact_pre_hyphen() { tracked_workspace 'a@1.2.3-rc-1'; }

# setup_four_part ARGS: track a four-part selector.
setup_four_part() { tracked_workspace 'a@1.2.3.4'; }

# setup_caret_four_part ARGS: track a caret range with four core parts.
setup_caret_four_part() { tracked_workspace 'a@^1.2.3.4'; }

# setup_caret_pre_empty_ident ARGS: track a caret range with an empty prerelease identifier.
setup_caret_pre_empty_ident() { tracked_workspace 'a@^1.2.3-rc..1'; }

# setup_caret_pre_bad_char ARGS: track a caret range with an invalid prerelease character.
setup_caret_pre_bad_char() { tracked_workspace 'a@^1.2.3-r_c'; }

# setup_caret_build_empty ARGS: track a caret range with empty build metadata.
setup_caret_build_empty() { tracked_workspace 'a@^1.2.3+'; }

# setup_caret_build_bad_char ARGS: track a caret range with an invalid build character.
setup_caret_build_bad_char() { tracked_workspace 'a@^1.2.3+b_1'; }

# setup_comparator_x ARGS: track a comparator with an x-range.
setup_comparator_x() { tracked_workspace 'a@>=1.x'; }

# setup_exact_newline ARGS: track a selector ending in a YAML-decoded newline.
setup_exact_newline() {
    printf '%s\n' 'patchedDependencies:' '  "a@1.2.3\n": patches/test.patch' > pnpm-workspace.yaml
    git add pnpm-workspace.yaml
}

# setup_caret_pre ARGS: track a caret prerelease range.
setup_caret_pre() { tracked_workspace 'a@^1.2.3-rc.1'; }

# setup_caret_build ARGS: track a caret range with build metadata.
setup_caret_build() { tracked_workspace 'a@^1.2.3+b.1'; }

# setup_caret_pre_hyphen_ident ARGS: track a caret range with hyphens in prerelease identifiers.
setup_caret_pre_hyphen_ident() { tracked_workspace 'a@^1.2.3-rc-1.x-y'; }

# setup_tilde_pre_build ARGS: track a tilde range with prerelease and build metadata.
setup_tilde_pre_build() { tracked_workspace 'a@~1.2.3-rc.1+b.2'; }

# setup_comparator_pre ARGS: track comparators with a prerelease.
setup_comparator_pre() { tracked_workspace 'a@>=1.2.3-rc.1 <2.0.0'; }

# setup_exact_pre_empty_ident ARGS: track an exact version with an empty prerelease identifier.
setup_exact_pre_empty_ident() { tracked_workspace 'a@1.2.3-rc..1'; }

# setup_exact_build_empty ARGS: track an exact version with empty build metadata.
setup_exact_build_empty() { tracked_workspace 'a@1.2.3+'; }

# setup_dup_key: track duplicate YAML mapping keys.
setup_dup_key() {
    printf '%s\n' 'patchedDependencies:' "  'a@^1.0.0': patches/a.patch" "  'a@^1.0.0': patches/b.patch" > pnpm-workspace.yaml
    git add pnpm-workspace.yaml
}

# setup_not_mapping: track a sequence where a mapping is required.
setup_not_mapping() { printf '%s\n' 'patchedDependencies: [a]' > pnpm-workspace.yaml; git add pnpm-workspace.yaml; }

# setup_bad_yaml: track malformed YAML.
setup_bad_yaml() { printf '%s\n' 'patchedDependencies: [' > pnpm-workspace.yaml; git add pnpm-workspace.yaml; }

# setup_non_string_value: track a mapping value where a string is required.
setup_non_string_value() { printf '%s\n' 'patchedDependencies:' "  'a@^1.0.0': {path: test}" > pnpm-workspace.yaml; git add pnpm-workspace.yaml; }

# setup_caret: track the carried caret range key.
setup_caret() { tracked_workspace '@redocly/openapi-core@^1.34.20'; }

# setup_tilde: track a tilde range key.
setup_tilde() { tracked_workspace 'a@~1.2'; }

# setup_name_only_scoped: track a scoped name without a selector.
setup_name_only_scoped() { tracked_workspace '@redocly/openapi-core'; }

# setup_name_only_unscoped: track an unscoped name without a selector.
setup_name_only_unscoped() { tracked_workspace 'left-pad'; }

# setup_comparator: track a space-separated comparator set.
setup_comparator() { tracked_workspace 'a@>=1.0.0 <2.0.0'; }

# setup_or_range: track two caret ranges joined by OR.
setup_or_range() { tracked_workspace 'a@^1.0.0 || ^2.0.0'; }

# setup_x_range: track an x-range key.
setup_x_range() { tracked_workspace 'a@1.x'; }

# setup_no_patches: track a workspace with no patch section.
setup_no_patches() { printf '%s\n' 'packages:' '  - .' > pnpm-workspace.yaml; git add pnpm-workspace.yaml; }

# setup_null_patches: track a null patch section.
setup_null_patches() { printf '%s\n' 'patchedDependencies:' > pnpm-workspace.yaml; git add pnpm-workspace.yaml; }

# setup_no_file: leave the repository without a workspace file.
setup_no_file() { :; }

# setup_untracked_exact: write an exact key without tracking its file.
setup_untracked_exact() { workspace 'a@1.2.3'; }

# setup_partial_version: track a two-component x-range key.
setup_partial_version() { tracked_workspace 'a@1.2'; }

# setup_scoped_at_only: track a scoped name-only key.
setup_scoped_at_only() { tracked_workspace '@scope/name'; }

# setup_empty_selector: track a key with an empty selector.
setup_empty_selector() { tracked_workspace 'a@'; }

# tracked_workspace_bytes BYTES: stage one range key padded with a YAML comment.
tracked_workspace_bytes() {
    local want=$1 size
    workspace 'a@^1.0.0'
    size=$(wc -c < pnpm-workspace.yaml)
    if (( size + 2 > want )); then
        printf 'FAIL workspace fixture: no room for a YAML comment at %s bytes\n' "$want" >&2
        return 1
    fi
    printf '#%*s\n' "$((want - size - 2))" '' >> pnpm-workspace.yaml
    size=$(wc -c < pnpm-workspace.yaml)
    if (( size != want )); then
        printf 'FAIL workspace fixture: got %s bytes, want %s\n' "$size" "$want" >&2
        return 1
    fi
    git add pnpm-workspace.yaml
}

# setup_bytes_at_bound: track a workspace at the byte limit.
setup_bytes_at_bound() { tracked_workspace_bytes "$max_bytes"; }

# setup_bytes_over_bound: track a workspace one byte over the limit.
setup_bytes_over_bound() { tracked_workspace_bytes "$((max_bytes + 1))"; }

# tracked_workspace_files COUNT: stage COUNT workspaces without patched dependencies.
tracked_workspace_files() {
    local count=$1 number dir
    mkdir workspaces
    for ((number = 1; number <= count; number++)); do
        dir=workspaces/$number
        mkdir "$dir"
        printf '%s\n' 'packages:' '  - .' > "$dir/pnpm-workspace.yaml"
    done
    git add -- workspaces
}

# setup_files_at_bound: track workspaces up to the file limit.
setup_files_at_bound() { tracked_workspace_files "$max_files"; }

# setup_files_over_bound: track one workspace more than the file limit.
setup_files_over_bound() { tracked_workspace_files "$((max_files + 1))"; }

expect exact-scoped 3 "pnpm-workspace.yaml: patchedDependencies key '@redocly/openapi-core@1.34.20' pins exact version 1.34.20" setup_exact_scoped
expect exact-unscoped 3 "pnpm-workspace.yaml: patchedDependencies key 'left-pad@1.3.0' pins exact version 1.3.0" setup_exact_unscoped
expect exact-eq 3 "pins exact version 1.2.3" setup_exact_eq
expect exact-v 3 "pins exact version 1.2.3" setup_exact_v
expect exact-pre 3 "pins exact version 1.2.3-rc.1" setup_exact_pre
expect exact-build 3 "pins exact version 1.2.3+b1" setup_exact_build
expect tag 3 "key 'a@latest' has selector 'latest' outside the accepted forms" setup_tag
expect nested-exact 3 "sub/pnpm-workspace.yaml: patchedDependencies key 'a@1.2.3' pins exact version 1.2.3" setup_nested_exact
expect mixed 3 "key 'b@1.2.3' pins exact version 1.2.3" setup_mixed
expect mixed-exact-first 3 "key 'b@1.2.3' pins exact version 1.2.3" setup_mixed_exact_first
expect non-string-key 1 "patchedDependencies key 1 is not a string" setup_non_string_key
expect non-string-key-then-exact 1 "patchedDependencies key 1 is not a string" setup_non_string_key_then_exact "key 'a@1.2.3' pins exact version 1.2.3"
expect exact-then-non-string-key 1 "key 'a@1.2.3' pins exact version 1.2.3" setup_exact_then_non_string_key "patchedDependencies key 1 is not a string"
expect exact-pre-hyphen 3 "pins exact version 1.2.3-rc-1" setup_exact_pre_hyphen
expect four-part 3 "key 'a@1.2.3.4' has selector '1.2.3.4' outside the accepted forms" setup_four_part
expect caret-pre-empty-ident 3 "key 'a@^1.2.3-rc..1' has selector '^1.2.3-rc..1' outside the accepted forms" setup_caret_pre_empty_ident
expect caret-pre-bad-char 3 "key 'a@^1.2.3-r_c' has selector '^1.2.3-r_c' outside the accepted forms" setup_caret_pre_bad_char
expect caret-build-empty 3 "key 'a@^1.2.3+' has selector '^1.2.3+' outside the accepted forms" setup_caret_build_empty
expect caret-build-bad-char 3 "key 'a@^1.2.3+b_1' has selector '^1.2.3+b_1' outside the accepted forms" setup_caret_build_bad_char
expect caret-four-part 3 "key 'a@^1.2.3.4' has selector '^1.2.3.4' outside the accepted forms" setup_caret_four_part
expect exact-pre-empty-ident 3 "key 'a@1.2.3-rc..1' has selector '1.2.3-rc..1' outside the accepted forms" setup_exact_pre_empty_ident
expect exact-build-empty 3 "key 'a@1.2.3+' has selector '1.2.3+' outside the accepted forms" setup_exact_build_empty
expect comparator-x 3 "has selector '>=1.x' outside the accepted forms" setup_comparator_x
expect exact-newline 3 "outside the accepted forms" setup_exact_newline
expect caret-pre 0 "pnpm-patch-keys: ok, 1 keys in 1 files" setup_caret_pre
expect caret-build 0 "pnpm-patch-keys: ok, 1 keys in 1 files" setup_caret_build
expect caret-pre-hyphen-ident 0 "pnpm-patch-keys: ok, 1 keys in 1 files" setup_caret_pre_hyphen_ident
expect tilde-pre-build 0 "pnpm-patch-keys: ok, 1 keys in 1 files" setup_tilde_pre_build
expect comparator-pre 0 "pnpm-patch-keys: ok, 1 keys in 1 files" setup_comparator_pre
expect dup-key 1 "pnpm-workspace.yaml: duplicate key 'a@^1.0.0'" setup_dup_key
expect not-mapping 1 "pnpm-workspace.yaml: patchedDependencies must be a mapping" setup_not_mapping
expect bad-yaml 1 "pnpm-workspace.yaml: while parsing a flow node" setup_bad_yaml
expect non-string-value 1 "pnpm-workspace.yaml: patchedDependencies value for key 'a@^1.0.0' is not a string" setup_non_string_value
expect caret 0 "pnpm-patch-keys: ok, 1 keys in 1 files" setup_caret
expect tilde 0 "pnpm-patch-keys: ok, 1 keys in 1 files" setup_tilde
expect name-only-scoped 0 "pnpm-patch-keys: ok, 1 keys in 1 files" setup_name_only_scoped
expect name-only-unscoped 0 "pnpm-patch-keys: ok, 1 keys in 1 files" setup_name_only_unscoped
expect comparator 0 "pnpm-patch-keys: ok, 1 keys in 1 files" setup_comparator
expect or-range 0 "pnpm-patch-keys: ok, 1 keys in 1 files" setup_or_range
expect x-range 0 "pnpm-patch-keys: ok, 1 keys in 1 files" setup_x_range
expect no-patches 0 "pnpm-patch-keys: ok, 0 keys in 1 files" setup_no_patches
expect null-patches 0 "pnpm-patch-keys: ok, 0 keys in 1 files" setup_null_patches
expect no-file 0 "pnpm-patch-keys: ok, 0 keys in 0 files" setup_no_file
expect untracked-exact 0 "pnpm-patch-keys: ok, 0 keys in 0 files" setup_untracked_exact
expect partial-version 0 "pnpm-patch-keys: ok, 1 keys in 1 files" setup_partial_version
expect scoped-at-only 0 "pnpm-patch-keys: ok, 1 keys in 1 files" setup_scoped_at_only
expect empty-selector 3 "key 'a@' has selector '' outside the accepted forms" setup_empty_selector
expect bytes-at-bound 0 "pnpm-patch-keys: ok, 1 keys in 1 files" setup_bytes_at_bound
expect bytes-over-bound 1 "pnpm-workspace.yaml: file exceeds the bound of $max_bytes bytes" setup_bytes_over_bound
expect files-at-bound 0 "pnpm-patch-keys: ok, 0 keys in $max_files files" setup_files_at_bound
expect files-over-bound 1 "$((max_files + 1)) workspace files exceed the bound of $max_files" setup_files_over_bound
