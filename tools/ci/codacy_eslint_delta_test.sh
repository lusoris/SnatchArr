#!/bin/sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Replays the Codacy ESLint8 delta check offline and kills its mutants: a dropped base comparison,
# lost multiplicity, collapsed template-literal whitespace, an ignored tool error, a type-information
# notice accepted too widely, an unchecked ESLint version, a lax canary, a rename read as a new file,
# generated code linted, a path with "..", and an ESLint tool looked up by name instead of its uuid.
# Then it holds the Makefile, lefthook and CI to running the self-test, this file and the live check,
# with the Codacy token on the CI step that runs it. The live check itself needs the network and the
# pinned CLI: make web-codacy-eslint runs it.
set -eu

HERE="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=tools/ci/test_lib.sh
. "$HERE/test_lib.sh"
ROOT="$(cd "$HERE/../.." && pwd)"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

# expect WANT NAME NEEDLE COMMAND...: run COMMAND and match its result and diagnostic.
expect() {
  want=$1
  name=$2
  needle=$3
  shift 3
  got=0
  out="$("$@" 2>&1)" || got=$?
  check_case "$name" "$want" "$got" "$needle" "$out"
  case "$out" in
    *Traceback*)
      printf 'FAIL %s: the check raised instead of reporting\n%s\n' "$name" "$out" >&2
      exit 1
      ;;
  esac
  echo "ok   $name"
}

# make_root DIR: copy the delta check, the modules it imports, .codacy.yml and its config and fixtures into DIR.
make_root() {
  mkdir -p "$1/tools/ci/codacy_eslint/testdata"
  cp "$HERE/codacy_eslint_delta.py" "$HERE/codacy_opengrep_scan.py" "$HERE/codacy_config.py" "$HERE/exe_lookup.py" "$1/tools/ci/"
  cp "$ROOT/.codacy.yml" "$1/"
  cp "$HERE/codacy_eslint/eslint8.config.json" "$1/tools/ci/codacy_eslint/"
  cp "$HERE/codacy_eslint/testdata/"* "$1/tools/ci/codacy_eslint/testdata/"
}

# mutate DIR FROM TO: copy a root into DIR whose check has the literal line part FROM replaced by TO;
# fails when FROM is not in the check exactly once, so a renamed line cannot turn a mutant into the original.
mutate() {
  make_root "$1"
  python3 -I -c 'import sys
from pathlib import Path
path, old, new = Path(sys.argv[1]), sys.argv[2], sys.argv[3]
text = path.read_text(encoding="utf-8")
if text.count(old) != 1:
    sys.exit(f"mutant source not found exactly once: {old}")
path.write_text(text.replace(old, new), encoding="utf-8")' "$1/tools/ci/codacy_eslint_delta.py" "$2" "$3"
}

make_root "$WORK/clean"
expect 0 "self-test passes on the checked-in check" "ok   planted finding" python3 -I "$WORK/clean/tools/ci/codacy_eslint_delta.py" --self-test
expect 0 "checked-in listing matches the config" "listing matches the config" python3 -I "$WORK/clean/tools/ci/codacy_eslint_delta.py" --drift "$WORK/clean/tools/ci/codacy_eslint/testdata/enabled-eslint8-ids.txt"
sed '$d' "$HERE/codacy_eslint/testdata/enabled-eslint8-ids.txt" > "$WORK/short.txt"
expect 1 "listing with one ID less refused" "listing metadata hash or count differs" python3 -I "$WORK/clean/tools/ci/codacy_eslint_delta.py" --drift "$WORK/short.txt"
expect 1 "option-like base ref refused" "not a branch, tag or commit name" python3 -I "$WORK/clean/tools/ci/codacy_eslint_delta.py" --base-ref=--output=x

# run_mutant NAME NEEDLE FROM TO: the self-test of a check with FROM replaced by TO fails with NEEDLE.
run_mutant() {
  dir="$WORK/mutant-$(printf '%s' "$1" | tr -c 'a-z0-9' '-')"
  mutate "$dir" "$3" "$4"
  expect 1 "mutant $1" "$2" python3 -I "$dir/tools/ci/codacy_eslint_delta.py" --self-test
}

run_mutant "without the base comparison" "FAIL same key at base and HEAD" \
  "excess = key_counts(head) - key_counts(base)" "excess = key_counts(head)"
run_mutant "counting each key once" "FAIL second occurrence" \
  "return Counter(og.fingerprint(issue, JS_LITERAL_RE) for issue in issues)" "return Counter({og.fingerprint(issue, JS_LITERAL_RE) for issue in issues})"
run_mutant "without template literals" "FAIL whitespace inside a template literal" \
  're.compile(f"{TEMPLATE_LITERAL}|{QUOTED_LITERALS}"' 're.compile(f"{QUOTED_LITERALS}"'
run_mutant "ignoring tool errors" "FAIL tool error refused" \
  'problems += [f"tool error: {item}" for item in errors if not type_off_notice(item)]' "problems += []"
run_mutant "accepting any type-information notice" "FAIL type-off notice accepted, another TypeInfoUnavailable refused" \
  ' and TYPE_OFF in str(error.get("message", ""))' ""
run_mutant "without the version and config source check" "FAIL another ESLint version refused" \
  'og.capability_problems(report, version, (TOOL_ID, "ESLint"))' "[]"
run_mutant "accepting a canary with more findings" "FAIL canary with a second rule refused" \
  "if rules == [CANARY_RULE] else" "if CANARY_RULE in rules else"
run_mutant "reading a rename as a new file" "FAIL rename: the new path is linted against the old one" \
  "pairs.append((fields[index + 2], fields[index + 1]))" 'pairs.append((fields[index + 2], ""))'
run_mutant "linting excluded generated code" "FAIL generated schema excluded" \
  "return path.endswith(SUFFIXES) and not covered(path, excludes)" "return path.endswith(SUFFIXES)"
run_mutant "accepting a path with .." "FAIL path with .. refused" \
  ' or ".." in path.split("/")' ""
run_mutant "looking the ESLint tool up by name" "FAIL live listing finds the ESLint tool by the config's uuid" \
  'return ("codacy-eslint", CONFIG, tool_uuid(root))' 'return ("codacy-eslint", CONFIG, None)'

# Wiring: the Makefile and lefthook run the live check, workflows-verify and CI run the self-test and
# this file, and the CI step that runs the live check passes the Codacy token.
for wired in "Makefile:^verify-all:.* web-codacy-eslint" \
  "Makefile:^web-codacy-eslint:" \
  "Makefile:npm ci --ignore-scripts --no-audit[)]$" \
  "Makefile:python3 -I tools/ci/codacy_eslint_delta.py --base-ref \"[\$][(]CODACY_ESLINT_BASE_REF[)]\"$" \
  "Makefile:sh tools/ci/codacy_eslint_delta_test.sh$" \
  "Makefile:python3 -I tools/ci/codacy_eslint_delta.py --self-test$" \
  "lefthook.yml:make web-codacy-eslint$" \
  ".github/workflows/ci.yml:sh tools/ci/codacy_eslint_delta_test.sh$" \
  ".github/workflows/ci.yml:python3 -I tools/ci/codacy_eslint_delta.py --self-test$"; do
  pattern="${wired#*:}"
  case "$pattern" in
    ^*) pattern="${pattern#^}" ; anchor="^" ;;
    *) anchor="^[^#]*" ;;
  esac
  if ! grep -q -E "${anchor}${pattern}" "$ROOT/${wired%%:*}"; then
    printf "FAIL wiring: %s runs no '%s'\n" "${wired%%:*}" "${wired#*:}" >&2
    exit 1
  fi
done
ensure_pyyaml_python
"$PYTHON_BIN" -I - "$ROOT/.github/workflows/ci.yml" <<'PY'
import sys

import yaml

with open(sys.argv[1], encoding="utf-8") as handle:
    workflow = yaml.safe_load(handle)
steps = workflow["jobs"]["semgrep"]["steps"]
live = [step for step in steps if "codacy_eslint_delta.py --base-commit" in str(step.get("run", ""))]
if len(live) != 1:
    sys.exit(f"FAIL wiring: the semgrep job has {len(live)} steps running the live ESLint8 delta, want 1")
if live[0].get("env", {}).get("CODACY_PROJECT_TOKEN") != "${{ secrets.CODACY_PROJECT_TOKEN }}":
    sys.exit("FAIL wiring: the live ESLint8 delta step does not pass CODACY_PROJECT_TOKEN from the repository secret")
install = [index for index, step in enumerate(steps) if "npm ci --ignore-scripts" in str(step.get("run", ""))]
if not install or install[0] > steps.index(live[0]):
    sys.exit("FAIL wiring: the semgrep job installs the pinned CLI after the live ESLint8 delta, or not at all")
PY
echo "ok   Makefile, lefthook and CI run the self-test, this file and the live check; CI passes the Codacy token"

echo "codacy-eslint delta: fixtures, drift, renames, canary and mutants refused"
