#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Planted cases for makefile_phony_check.py: each case writes a throwaway Makefile, then
# checks exit status and output. A refused case states the finding it must produce.
# shellcheck disable=SC2016 # Make variables in the fixtures must stay literal.
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
check=$HERE/makefile_phony_check.py
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# expect NAME STATUS TEXT MAKEFILE: check MAKEFILE (printf %b form) and compare status and output.
expect() {
    local name=$1 want=$2 text=$3 got=0
    printf '%b' "$4" > "$work/Makefile"
    python3 -I "$check" "$work/Makefile" > "$work/out" 2>&1 || got=$?
    if [ "$got" -ne "$want" ] || ! grep -qF -- "$text" "$work/out"; then
        echo "makefile_phony_check_test: FAIL $name: exit $got, want $want with '$text'; output:" >&2
        cat "$work/out" >&2
        exit 1
    fi
}

expect 'declared targets' 0 'ok:' '.PHONY: build test\nbuild: test ## Build\n\techo b\ntest:\n\techo t\n'
expect 'undeclared target' 3 'target test is not in .PHONY' '.PHONY: build\nbuild: test\n\techo b\ntest:\n\techo t\n'
expect 'dangling name' 3 '.PHONY names gone, which has no rule' '.PHONY: build gone\nbuild:\n\techo b\n'

# A continued .PHONY line counts as a whole: its names are declared, and checked for a rule.
expect 'continued line' 0 'ok:' '.PHONY: build \\\n\ttest \\\n  lint\nbuild:\n\techo b\ntest:\n\techo t\nlint:\n\techo l\n'
expect 'dangling name on a continued line' 3 '.PHONY names gone' '.PHONY: build \\\n\tgone\nbuild:\n\techo b\n'
expect 'undeclared target after a continued line' 3 'line 5: target test' '.PHONY: build \\\n\tlint\nbuild lint:\n\techo b\ntest:\n\techo t\n'

# Two .PHONY lines add up, and each target of a shared rule counts.
expect 'second .PHONY line' 0 'ok:' '.PHONY: build\nbuild:\n\techo b\n.PHONY: test\ntest:\n\techo t\n'
expect 'shared rule' 3 'target test is not in .PHONY' '.PHONY: build\nbuild test:\n\techo b\n'

# No command target: file and pattern rules, assignments, recipe lines, define bodies.
expect 'near misses' 0 'ok:' \
    '.PHONY: build\nA := x\nB ::= y\nC ?= a:b\nbuild: D := 1\nbuild: out/app\n\techo note: text\nout/app:\n\ttouch $@\n%.o: %.c\n\tcc\ndefine BODY\nrun: x\nendef\n'

expect 'target from a variable' 3 'built from a variable' '.PHONY: build\nbuild:\n\techo b\n$(NAME):\n\techo n\n'
expect 'no .PHONY' 1 'no .PHONY names found' 'build:\n\techo b\n'

got=0
python3 -I "$check" "$work/absent" > "$work/out" 2>&1 || got=$?
[ "$got" -eq 1 ] || { echo "makefile_phony_check_test: FAIL missing file: exit $got, want 1" >&2; exit 1; }

echo 'makefile_phony_check_test: ok'
