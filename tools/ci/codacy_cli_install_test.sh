#!/bin/sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Platform (HISS-21): Linux and macOS; requires POSIX sh and python3 with fcntl.flock. The no-fcntl
# case stands in for a host without fcntl by a file_lock.sh copy that imports a missing module.
#
# Cases for tools/ci/codacy_cli_install.sh, run against a copy of it in a scratch root with a stub
# npm on PATH that empties node_modules, waits, then fills it, as npm ci does:
#
#   concurrent       two calls at once: npm runs once, both succeed, the stamp holds the lock file's sha256
#   up to date       a later call installs nothing
#   changed          a changed package-lock.json installs again
#   failed           a failed npm ci keeps its exit status and leaves no stamp; the next call installs
#   install timeout  npm ci hits its deadline and leaves no stamp; the next call installs
#   invalid bound    a zero npm deadline exits 125 and leaves no stamp
#   lock bound       a call waiting past CODACY_CLI_LOCK_SECONDS fails and names the holder
#   no lock file     a DIR without package-lock.json fails before it takes the lock
#   no fcntl         a python3 without fcntl exits 2 with file_lock's reason, runs no npm, writes no stamp
#   recursive make   make -j2 reaching the install from the parent make and a $(MAKE) child runs npm once
#
# Then it kills five mutants (no lock, no stamp check, a stamp after a failed install, a stamp that
# ignores the lock file, and an ignored npm deadline). It checks that tools-opengrep installs after
# its platform guard, web-codacy-eslint and codacy-cli install through this script, and workflows-verify
# and the CI semgrep job run this file. Planted cases put the install before the platform guard
# or after the live ESLint delta step.
set -eu

HERE="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=tools/ci/test_lib.sh
. "$HERE/test_lib.sh"
ROOT="$(cd "$HERE/../.." && pwd)"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

mkdir -p "$WORK/bin"
cat >"$WORK/bin/npm" <<'EOF'
#!/bin/sh
# Stub npm: logs its arguments, empties PREFIX/node_modules, waits NPM_STUB_SLEEP seconds, fills it, exits NPM_STUB_RC.
prefix=""
args="$*"
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--prefix" ]; then
    prefix=$2
  fi
  shift
done
echo "start $args" >>"$NPM_STUB_LOG"
rm -rf "$prefix/node_modules"
sleep "${NPM_STUB_SLEEP:-0}"
mkdir -p "$prefix/node_modules/@codacy/analysis-cli"
echo "end" >>"$NPM_STUB_LOG"
exit "${NPM_STUB_RC:-0}"
EOF
chmod +x "$WORK/bin/npm"
PATH="$WORK/bin:$PATH"
export PATH

# make_root DIR: copy the install script and its helpers into DIR/tools/ci, with a package-lock.json in DIR/tools/ci/codacy_opengrep.
make_root() {
  mkdir -p "$1/tools/ci/codacy_opengrep"
  cp "$HERE/codacy_cli_install.sh" "$HERE/file_lock.sh" "$HERE/run_bounded.py" "$1/tools/ci/"
  printf '{"lockfileVersion": 3}\n' >"$1/tools/ci/codacy_opengrep/package-lock.json"
}

# starts LOG: print how many npm runs LOG records.
starts() {
  if [ -f "$1" ]; then
    awk '/^start / { n++ } END { print n + 0 }' "$1"
  else
    echo 0
  fi
}

# want_starts NAME LOG WANT: fail NAME unless LOG records WANT npm runs.
want_starts() {
  got_starts="$(starts "$2")"
  if [ "$got_starts" != "$3" ]; then
    printf 'FAIL %s: npm ran %s times, want %s\n' "$1" "$got_starts" "$3" >&2
    exit 1
  fi
}

# want_stamp NAME DIR: fail NAME unless DIR/node_modules/.package-lock.sha256 holds the sha256 of DIR/package-lock.json.
want_stamp() {
  if ! python3 -I -c 'import hashlib, sys
with open(sys.argv[1] + "/package-lock.json", "rb") as handle:
    want = hashlib.sha256(handle.read()).hexdigest()
with open(sys.argv[1] + "/node_modules/.package-lock.sha256", encoding="utf-8") as handle:
    sys.exit(0 if handle.read() == want + "\n" else 1)' "$2" 2>/dev/null; then
    printf 'FAIL %s: no stamp of the current package-lock.json in %s/node_modules\n' "$1" "$2" >&2
    exit 1
  fi
}

# install_case NAME WANT NEEDLE ROOTDIR [ARG...]: run ROOTDIR's install script with ARG... and match its result and diagnostic.
install_case() {
  case_name=$1
  case_want=$2
  case_needle=$3
  case_root=$4
  shift 4
  case_rc=0
  case_out="$(run_bounded 60 sh "$case_root/tools/ci/codacy_cli_install.sh" "$@" 2>&1)" || case_rc=$?
  check_case "$case_name" "$case_want" "$case_rc" "$case_needle" "$case_out"
}

# install_timeout_case ROOTDIR: exercise the installer's configurable npm deadline.
install_timeout_case() {
  timeout_dir="$1/tools/ci/codacy_opengrep"
  NPM_STUB_LOG="$1/npm.log"
  export NPM_STUB_LOG
  CODACY_CLI_NPM_SECONDS=3
  export CODACY_CLI_NPM_SECONDS
  NPM_STUB_SLEEP=6 NPM_STUB_RC=0 install_case "install timeout: exit status kept" 124 "" "$1"
  want_starts "install timeout: npm ran" "$NPM_STUB_LOG" 1
  if [ -e "$timeout_dir/node_modules/.package-lock.sha256" ]; then
    echo "FAIL install timeout: the timed-out install left a stamp" >&2
    exit 1
  fi
  NPM_STUB_SLEEP=0 NPM_STUB_RC=0
  export NPM_STUB_SLEEP NPM_STUB_RC
  install_case "install timeout: next call installs" 0 "installed into" "$1"
  want_starts "install timeout: npm after the timeout" "$NPM_STUB_LOG" 2
  want_stamp "install timeout: stamp after the retry" "$timeout_dir"
  unset CODACY_CLI_NPM_SECONDS
}

# concurrent_case ROOTDIR: two calls at once against ROOTDIR's install script run npm once and both succeed.
concurrent_case() {
  dir="$1/tools/ci/codacy_opengrep"
  NPM_STUB_SLEEP=2 NPM_STUB_RC=0
  export NPM_STUB_SLEEP NPM_STUB_RC
  rc_a=0 rc_b=0
  run_bounded 60 sh "$1/tools/ci/codacy_cli_install.sh" >"$1/a.out" 2>&1 &
  pid_a=$!
  run_bounded 60 sh "$1/tools/ci/codacy_cli_install.sh" >"$1/b.out" 2>&1 &
  pid_b=$!
  wait "$pid_a" || rc_a=$?
  wait "$pid_b" || rc_b=$?
  check_case "concurrent: first call" 0 "$rc_a" "codacy-cli:" "$(cat "$1/a.out")"
  check_case "concurrent: second call" 0 "$rc_b" "codacy-cli:" "$(cat "$1/b.out")"
  want_starts "concurrent: npm once" "$NPM_STUB_LOG" 1
  check_case "concurrent: npm arguments" 0 0 "start ci --ignore-scripts --no-audit --prefix $dir" "$(cat "$NPM_STUB_LOG")"
  want_stamp "concurrent: stamp" "$dir"
}

# lock_case ROOTDIR: a call waiting past CODACY_CLI_LOCK_SECONDS for another holder of the lock fails and names it.
lock_case() {
  # shellcheck disable=SC2016 # $1 expands in the holder's own sh
  sh -c '. "$1/tools/ci/file_lock.sh"; file_lock "$1/.cache/codacy-cli.lock" 5 || exit 2; touch "$1/held"; sleep 4' sh "$1" &
  holder=$!
  i=0
  while [ ! -e "$1/held" ] && [ "$i" -lt 50 ]; do
    i=$((i + 1))
    sleep 0.1
  done
  CODACY_CLI_LOCK_SECONDS=1
  export CODACY_CLI_LOCK_SECONDS
  install_case "lock bound" 1 "held for 1s by process $holder" "$1"
  unset CODACY_CLI_LOCK_SECONDS
  holder_rc=0
  wait "$holder" || holder_rc=$?
  check_case "lock bound: holder" 0 "$holder_rc" "" ""
}

# no_fcntl_case ROOTDIR: a file_lock.sh whose python3 has no fcntl makes the install exit 2 with the reason.
no_fcntl_case() {
  nf_dir="$1/tools/ci/codacy_opengrep"
  NPM_STUB_LOG="$1/npm.log"
  export NPM_STUB_LOG
  python3 -I -c 'import pathlib, sys
path = pathlib.Path(sys.argv[1])
text = path.read_text(encoding="utf-8")
old = "    import fcntl\n"
if text.count(old) != 1:
    sys.exit("FAIL no fcntl: the fcntl import of file_lock.sh moved")
path.write_text(text.replace(old, "    import fcntl_absent_in_this_case as fcntl\n"), encoding="utf-8")' "$1/tools/ci/file_lock.sh"
  install_case "no fcntl: exit 2 with the reason" 2 "needs fcntl.flock" "$1"
  want_starts "no fcntl: no npm run" "$NPM_STUB_LOG" 0
  if [ -e "$nf_dir/node_modules/.package-lock.sha256" ]; then
    echo "FAIL no fcntl: the refused install left a stamp" >&2
    exit 1
  fi
}

# run_cases ROOTDIR: every case against the install script copied into ROOTDIR; exits 1 at the first failure.
run_cases() {
  dir="$1/tools/ci/codacy_opengrep"
  NPM_STUB_LOG="$1/npm.log"
  export NPM_STUB_LOG
  concurrent_case "$1"

  NPM_STUB_SLEEP=0
  install_case "up to date" 0 "nothing to install" "$1"
  want_starts "up to date: no npm run" "$NPM_STUB_LOG" 1

  printf '{"lockfileVersion": 3, "changed": true}\n' >"$dir/package-lock.json"
  install_case "changed" 0 "installed into" "$1"
  want_starts "changed: npm again" "$NPM_STUB_LOG" 2
  want_stamp "changed: stamp" "$dir"

  printf '{"lockfileVersion": 3, "failed": true}\n' >"$dir/package-lock.json"
  NPM_STUB_RC=3
  install_case "failed: exit status kept" 3 "" "$1"
  if [ -e "$dir/node_modules/.package-lock.sha256" ]; then
    echo "FAIL failed: a failed install left a stamp" >&2
    exit 1
  fi
  NPM_STUB_RC=0
  install_case "failed: next call installs" 0 "installed into" "$1"
  want_starts "failed: npm after the failure" "$NPM_STUB_LOG" 4
  want_stamp "failed: stamp after the retry" "$dir"

  lock_case "$1"
  want_starts "lock bound: no npm run" "$NPM_STUB_LOG" 4

  mkdir -p "$1/empty"
  install_case "no lock file" 1 "lock file missing" "$1" "$1/empty"

  invalid_bound_dir="$1/invalid-npm-bound"
  mkdir -p "$invalid_bound_dir"
  cp "$dir/package-lock.json" "$invalid_bound_dir/"
  CODACY_CLI_NPM_SECONDS=0 install_case "invalid npm bound" 125 "SECONDS above 0" "$1" "$invalid_bound_dir"
  if [ -e "$invalid_bound_dir/node_modules/.package-lock.sha256" ]; then
    echo "FAIL invalid npm bound: the rejected install left a stamp" >&2
    exit 1
  fi
}

# make_case ROOTDIR: make -j2 reaches the install twice, from the parent make and from a $(MAKE) child; npm runs once.
make_case() {
  NPM_STUB_LOG="$1/make-npm.log" NPM_STUB_SLEEP=2 NPM_STUB_RC=0
  export NPM_STUB_LOG NPM_STUB_SLEEP NPM_STUB_RC
  # shellcheck disable=SC2016 # $(MAKE) is make syntax in recursive.mk, not a shell expansion
  printf '%s\n' 'all: parent child' \
    'parent:' '	sh tools/ci/codacy_cli_install.sh' \
    'child:' '	$(MAKE) -f recursive.mk again' \
    'again:' '	sh tools/ci/codacy_cli_install.sh' >"$1/recursive.mk"
  make_rc=0
  make_out="$(cd "$1" && env -u MAKEFLAGS -u MFLAGS -u MAKELEVEL python3 -I "$HERE/run_bounded.py" 60 make -j2 -f recursive.mk all 2>&1)" || make_rc=$?
  check_case "recursive make" 0 "$make_rc" "nothing to install" "$make_out"
  want_starts "recursive make: npm once" "$NPM_STUB_LOG" 1
}

# mutant NAME NEEDLE FROM TO: the cases fail with NEEDLE against an install script with the literal FROM replaced by TO.
mutant() {
  mutant_dir="$WORK/mutant-$(printf '%s' "$1" | tr -c 'a-z0-9' '-')"
  make_root "$mutant_dir"
  python3 -I -c 'import sys
from pathlib import Path
path, old, new = Path(sys.argv[1]), sys.argv[2], sys.argv[3]
text = path.read_text(encoding="utf-8")
if text.count(old) != 1:
    sys.exit(f"mutant source not found exactly once: {old}")
path.write_text(text.replace(old, new), encoding="utf-8")' "$mutant_dir/tools/ci/codacy_cli_install.sh" "$3" "$4"
  mutant_rc=0
  mutant_out="$( (run_cases "$mutant_dir") 2>&1)" || mutant_rc=$?
  check_case "mutant $1" 1 "$mutant_rc" "$2" "$mutant_out"
  echo "ok   mutant $1"
}

# wiring MAKEFILE: fail unless MAKEFILE installs the CLI through the script, tools-opengrep only after its platform guard.
wiring() {
  python3 -I - "$1" <<'PY'
import re
import sys

text = open(sys.argv[1], encoding="utf-8").read()
recipes = {}
for match in re.finditer(r"^([a-z-]+):([^=\n]*)\n((?:\t[^\n]*\n)*)", text, re.MULTILINE):
    recipes[match.group(1)] = (match.group(2).split("##")[0].split(), match.group(3).splitlines())
install = "sh tools/ci/codacy_cli_install.sh"
for target in ("codacy-cli", "tools-opengrep", "web-codacy-eslint"):
    if target not in recipes:
        sys.exit(f"FAIL wiring: no {target} target")
if recipes["codacy-cli"][1] != ["\t" + install]:
    sys.exit(f"FAIL wiring: codacy-cli does not run '{install}' alone")
if recipes["web-codacy-eslint"][0] != ["codacy-cli"]:
    sys.exit("FAIL wiring: web-codacy-eslint does not depend on codacy-cli")
prereqs, lines = recipes["tools-opengrep"]
if "codacy-cli" in prereqs:
    sys.exit("FAIL wiring: tools-opengrep installs the CLI before its platform guard (codacy-cli prerequisite)")
steps = [line.strip() for line in lines]
if install not in steps or "esac" not in steps or steps.index("esac") > steps.index(install):
    sys.exit("FAIL wiring: tools-opengrep does not install the CLI after its platform guard")
PY
}

make_root "$WORK/root"
run_cases "$WORK/root"
echo "ok   concurrent, up to date, changed, failed, lock bound, no lock file, invalid npm bound"
make_root "$WORK/make"
make_case "$WORK/make"
echo "ok   recursive make"
make_root "$WORK/nofcntl"
no_fcntl_case "$WORK/nofcntl"
echo "ok   no fcntl: exit 2 with the reason, no npm, no stamp"

# shellcheck disable=SC2016 # FROM and TO are literal script text
mutant "without the lock" "FAIL concurrent: npm once" \
  'file_lock "$lock" "${CODACY_CLI_LOCK_SECONDS:-900}" || exit $?' ':'
# shellcheck disable=SC2016 # FROM and TO are literal script text
mutant "without the stamp check" "FAIL concurrent: npm once" \
  'if [ "$have" = "$want" ]; then' 'if false; then'
# shellcheck disable=SC2016 # FROM and TO are literal script text
mutant "stamping a failed install" "FAIL failed: exit status kept" \
  'npm ci --ignore-scripts --no-audit --prefix "$dir"' 'npm ci --ignore-scripts --no-audit --prefix "$dir" || :'
mutant "a stamp that ignores the lock file" "FAIL concurrent: stamp" \
  'print(hashlib.sha256(handle.read()).hexdigest())' 'print("same")'
# shellcheck disable=SC2016 # FROM is literal script text
mutant "ignoring the npm deadline" "FAIL invalid npm bound" \
  '"${CODACY_CLI_NPM_SECONDS:-600}"' '600'

wiring "$ROOT/Makefile"
sed 's/^tools-opengrep:/tools-opengrep: codacy-cli/' "$ROOT/Makefile" >"$WORK/planted.mk"
planted_rc=0
planted_out="$(wiring "$WORK/planted.mk" 2>&1)" || planted_rc=$?
check_case "planted: install before the platform guard" 1 "$planted_rc" "before its platform guard" "$planted_out"
for wired in "Makefile:sh tools/ci/codacy_cli_install_test.sh$" \
  ".github/workflows/ci.yml:sh tools/ci/codacy_cli_install_test.sh$"; do
  if ! grep -q -E "^[^#]*${wired#*:}" "$ROOT/${wired%%:*}"; then
    printf "FAIL wiring: %s runs no '%s'\n" "${wired%%:*}" "${wired#*:}" >&2
    exit 1
  fi
done
echo "ok   Makefile and CI install through the script, after the platform guard; planted Makefile refused"

ensure_pyyaml_python
"$PYTHON_BIN" -I - "$ROOT/.github/workflows/ci.yml" <<'PY'
import sys

import yaml

INSTALL = "sh tools/ci/codacy_cli_install.sh"
LIVE_DELTA = "python3 -I tools/ci/codacy_eslint_delta.py --base-commit "


def installs_before_live_delta(commands):
    install = next((index for index, command in enumerate(commands) if command == INSTALL), len(commands))
    live = next(
        (index for index, command in enumerate(commands)
         if any(line.lstrip().startswith(LIVE_DELTA) for line in command.splitlines())),
        -1,
    )
    return install < live


with open(sys.argv[1], encoding="utf-8") as handle:
    workflow = yaml.safe_load(handle)
commands = [step.get("run", "").strip() for step in workflow["jobs"]["semgrep"]["steps"]]
if not installs_before_live_delta(commands):
    sys.exit("FAIL wiring: the semgrep job must install the Codacy CLI before the live ESLint8 delta")
late_install = [command for command in commands if command != INSTALL] + [INSTALL]
if installs_before_live_delta(late_install):
    sys.exit("FAIL planted: the semgrep job accepted a Codacy CLI install after the live ESLint8 delta")
PY
echo "ok   semgrep installs the CLI before the live ESLint8 delta; planted late install refused"

make_root "$WORK/timeout"
install_timeout_case "$WORK/timeout"
echo "ok   npm deadline, no stamp, retry installs"


echo "codacy-cli install: one npm ci per lock file across processes, mutants refused"
