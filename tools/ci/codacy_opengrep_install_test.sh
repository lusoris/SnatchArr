#!/bin/sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Offline planted cases for codacy_opengrep_install.sh: install outside tools/, propagate npm
# failure, replace stale manifests, make the scanner resolve the CLI and adapter registry from
# the cache, enforce the npm ci deadline and its CODACY_OPENGREP_NPM_DEADLINE_S bounds, and
# verify Go's ./tools/... walk skips the install directory while listing the pre-fix path,
# and race repeated real npm ci rounds against a bounded go test ./tools/... loop in which every
# go test run stops at P11_GO_DEADLINE seconds with its children.
# Control cases pin the status rules: a recorded npm 0 wins, an early KILL is not a deadline.
# Clock cases stub python3 and date on PATH: a KILL 0.2 s after start that crosses a whole-second
# boundary stays an early KILL, a KILL 0.9992 s after start stays an early KILL, and exactly
# DEADLINE seconds of monotonic time is the deadline.
# Keeping node_modules out of Go's ./tools/... walk prevents go test ./tools/... from racing a concurrent npm ci rebuild (#1325).
set -eu

LC_ALL=C
export LC_ALL

HERE=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
SOURCE_ROOT=$(CDPATH='' cd -- "$HERE/../.." && pwd)
INSTALLER="$HERE/codacy_opengrep_install.sh"
REAL_PYTHON3=$(command -v python3)
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT HUP INT TERM
# TMPDIR may be a symlink; Go reports physical directories, so every fixture uses the physical root.
WORK=$(CDPATH='' cd -- "$WORK" && pwd -P)

# fail CASE DETAIL: report one failed planted case and stop.
fail() {
  printf 'FAIL %s: %s\n' "$1" "$2" >&2
  exit 1
}

# pid_gone PID: poll PID up to 10 times, 1 s apart; return 0 once kill -0 fails or ps reports a
# zombie (a killed orphan may stay Z until its new parent reaps it). Otherwise print the last ps
# state, empty when ps gave none, and return 1: a ps failure alone proves nothing.
pid_gone() {
  pg_poll=0
  pg_state=
  while [ "$pg_poll" -lt 10 ]; do
    kill -0 "$1" 2>/dev/null || return 0
    pg_state=$(ps -o stat= -p "$1" 2>/dev/null) || pg_state=
    case "$pg_state" in
      Z*) return 0 ;;
    esac
    pg_poll=$((pg_poll + 1))
    sleep 1
  done
  printf '%s\n' "$pg_state"
  return 1
}

# make_root ROOT: copy the tracked npm manifests and scanner into a fixture repository.
make_root() {
  mkdir -p "$1/tools/ci/codacy_opengrep" "$1/tools/ci" "$1/bin"
  cp "$SOURCE_ROOT/tools/ci/codacy_opengrep/package.json" \
    "$SOURCE_ROOT/tools/ci/codacy_opengrep/package-lock.json" \
    "$1/tools/ci/codacy_opengrep/"
  cp "$SOURCE_ROOT/tools/ci/codacy_opengrep_scan.py" "$1/tools/ci/"
  cp "$SOURCE_ROOT/tools/ci/exe_lookup.py" "$1/tools/ci/"
  cp "$SOURCE_ROOT/tools/ci/codacy_opengrep_lock.py" "$1/tools/ci/"
}

# make_stub FILE: write an npm stub that records its cwd and arguments, optionally sleeps or fails, then creates node_modules.
make_stub() {
  cat >"$1" <<'EOF'
#!/bin/sh
set -eu
printf '%s\n' "$PWD" >"$STUB_PWD"
printf '%s\n' "$@" >"$STUB_ARGS"
if [ -n "${STUB_CHILD_PID:-}" ]; then
  (
    trap '' TERM
    : >"$STUB_CHILD_PID.ready"
    exec sleep 30
  ) &
  printf '%s\n' "$!" >"$STUB_CHILD_PID"
  exec sleep 30
fi
if [ -n "${STUB_SLEEP:-}" ]; then
  if [ "${STUB_IGNORE_TERM:-0}" -eq 1 ]; then trap '' TERM; fi
  if [ -n "${STUB_STAMPS:-}" ]; then
    printf 'start %s %s\n' "$$" "$(date +%s%N)" >>"$STUB_STAMPS"
    sleep "$STUB_SLEEP"
    printf 'end %s %s\n' "$$" "$(date +%s%N)" >>"$STUB_STAMPS"
    exit 0
  fi
  exec sleep "$STUB_SLEEP"
fi
if [ "${STUB_EXIT:-0}" -ne 0 ]; then
  exit "$STUB_EXIT"
fi
if [ "${STUB_LATE_TERM:-0}" -eq 1 ]; then
  kill -TERM "$PPID"
  exit "${STUB_LATE_TERM_EXIT:-0}"
fi
mkdir -p node_modules
EOF
  chmod +x "$1"
}

# run_install ROOT EXIT [ENV=VALUE...]: run the installer with the fixture npm first on PATH and optional env overrides.
run_install() {
  ri_root=$1
  ri_exit=$2
  shift 2
  ri_path=${INSTALLER_PATH:-$INSTALLER}
  if [ "${INSTALLER_SHELL:-sh}" = 'bash --posix' ]; then
    env STUB_PWD="$ri_root/npm.pwd" STUB_ARGS="$ri_root/npm.args" STUB_EXIT="$ri_exit" \
      REAL_PYTHON3="$REAL_PYTHON3" PATH="$ri_root/bin:$PATH" "$@" \
      bash --posix "$ri_path" "$ri_root"
  else
    env STUB_PWD="$ri_root/npm.pwd" STUB_ARGS="$ri_root/npm.args" STUB_EXIT="$ri_exit" \
      REAL_PYTHON3="$REAL_PYTHON3" PATH="$ri_root/bin:$PATH" "$@" \
      "${INSTALLER_SHELL:-sh}" "$ri_path" "$ri_root"
  fi
}

# go_with_deadline ROOT OUT DEADLINE CMD...: run one Go command under DEADLINE seconds and map a
# timeout or KILL escalation to 124 so callers can report one deadline diagnostic.
go_with_deadline() {
  gd_root=$1
  gd_out=$2
  gd_deadline=$3
  shift 3
  gd_rc=0
  (CDPATH='' cd -- "$gd_root" && timeout --kill-after=5s "$gd_deadline" "$@") >"$gd_out" 2>&1 || gd_rc=$?
  case "$gd_rc" in
    124 | 137) return 124 ;;
  esac
  return "$gd_rc"
}

# go_list_dirs ROOT ERR_FILE: run an isolated offline Go list under GO_LIST_DEADLINE and print package directories.
go_list_dirs() {
  gl_rc=0
  go_with_deadline "$1" "$2" "$GO_LIST_DEADLINE" env TMPDIR=. GOWORK=off GOFLAGS='' GOTOOLCHAIN=local \
    GOPROXY=off go list -f '{{.Dir}}' ./tools/... || gl_rc=$?
  [ "$gl_rc" -eq 0 ] || return "$gl_rc"
  cat "$2"
}

GO_LIST_DEADLINE=300

P1="$WORK/p1"
make_root "$P1"
make_stub "$P1/bin/npm"
run_install "$P1" 0
printf 'ci\n--ignore-scripts\n--no-audit\n' >"$P1/want.args"
cmp -s "$P1/want.args" "$P1/npm.args" || fail P1 "npm arguments differ"
[ "$(sed -n '1p' "$P1/npm.pwd")" = "$P1/.cache/codacy_opengrep" ] || fail P1 "npm cwd is not the cache directory"
[ -d "$P1/.cache/codacy_opengrep/node_modules" ] || fail P1 "cache node_modules missing"
TOOLS_MODULES=$(find "$P1/tools" -maxdepth 8 -type d -name node_modules -print)
[ -z "$TOOLS_MODULES" ] || fail P1 "node_modules created under tools: $TOOLS_MODULES"
printf 'ok   P1 installs with safe flags only under the root cache\n'

P2="$WORK/p2"
make_root "$P2"
make_stub "$P2/bin/npm"
P2_RC=0
if run_install "$P2" 7 >"$P2/out" 2>"$P2/err"; then
  fail P2 "npm failure was accepted"
else
  P2_RC=$?
fi
[ "$P2_RC" -eq 7 ] || fail P2 "exit $P2_RC, want 7"
grep -Fq 'codacy-opengrep install: npm ci failed' "$P2/err" || fail P2 "stderr does not name the npm step"
printf 'ok   P2 propagates npm failure and names the step\n'

P3="$WORK/p3"
make_root "$P3"
make_stub "$P3/bin/npm"
mkdir -p "$P3/.cache/codacy_opengrep"
printf '%s\n' stale >"$P3/.cache/codacy_opengrep/package.json"
printf '%s\n' stale >"$P3/.cache/codacy_opengrep/package-lock.json"
run_install "$P3" 0
cmp -s "$P3/tools/ci/codacy_opengrep/package.json" "$P3/.cache/codacy_opengrep/package.json" || fail P3 "package.json stayed stale"
cmp -s "$P3/tools/ci/codacy_opengrep/package-lock.json" "$P3/.cache/codacy_opengrep/package-lock.json" || fail P3 "package-lock.json stayed stale"
printf 'ok   P3 replaces both stale cache manifests\n'

mkdir -p "$P1/.cache/codacy_opengrep/node_modules/@codacy/analysis-cli" "$P1/.cache/codacy_opengrep/node_modules/.bin"
python3 -I -B - "$P1" <<'PY'
import importlib.util
import json
import sys
from pathlib import Path

root = Path(sys.argv[1])
tracked = json.loads((root / "tools/ci/codacy_opengrep/package.json").read_text(encoding="utf-8"))
installed = root / ".cache/codacy_opengrep/node_modules/@codacy/analysis-cli/package.json"
installed.write_text(json.dumps({"version": tracked["dependencies"]["@codacy/analysis-cli"]}), encoding="utf-8")
(root / ".cache/codacy_opengrep/node_modules/.bin/codacy-analysis").touch()
spec = importlib.util.spec_from_file_location("codacy_opengrep_scan", root / "tools/ci/codacy_opengrep_scan.py")
if spec is None or spec.loader is None:
    raise SystemExit("cannot load scanner fixture")
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
want = root / ".cache/codacy_opengrep/node_modules/.bin/codacy-analysis"
if module.cli_path(root) != want:
    raise SystemExit(f"cli_path did not resolve cache CLI: {module.cli_path(root)}")
PY
printf 'ok   P4 scanner resolves the CLI under the root cache\n'

command -v node >/dev/null 2>&1 || fail P5 "node not on PATH"
python3 -I -B - "$P1" <<'PY'
import importlib.util
import json
import sys
from pathlib import Path

root = Path(sys.argv[1])
tracked = json.loads((root / "tools/ci/codacy_opengrep/package.json").read_text(encoding="utf-8"))
version = tracked["dependencies"]["@codacy/analysis-cli"]
adapter = root / ".cache/codacy_opengrep/node_modules/@codacy/analysis-adapters"
adapter.mkdir(parents=True)
(adapter / "package.json").write_text(
    json.dumps({"name": "@codacy/analysis-adapters", "main": "index.js"}), encoding="utf-8"
)
entries = [{"descriptor": {"id": "Semgrep", "preferredVersion": version}}]
(adapter / "index.js").write_text(
    f"exports.builtinAdapterEntries = {json.dumps(entries)};", encoding="utf-8"
)
spec = importlib.util.spec_from_file_location("codacy_opengrep_scan", root / "tools/ci/codacy_opengrep_scan.py")
if spec is None or spec.loader is None:
    raise SystemExit("FAIL P5: cannot load scanner fixture")
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
try:
    module.check_cli_opengrep(root, version)
except module.ScanError as err:
    raise SystemExit(f"FAIL P5: {err}") from err
entries[0]["descriptor"]["preferredVersion"] = "0.0.0"
(adapter / "index.js").write_text(
    f"exports.builtinAdapterEntries = {json.dumps(entries)};", encoding="utf-8"
)
try:
    module.check_cli_opengrep(root, version)
except module.ScanError as err:
    if "0.0.0" not in str(err) or version not in str(err):
        raise SystemExit(f"FAIL P5: mismatch did not name both versions: {err}") from err
else:
    raise SystemExit("FAIL P5: mismatched adapter registry was accepted")
PY
printf 'ok   P5 scanner reads the adapter registry under the root cache and refuses a mismatched pin\n'

P6="$WORK/p6"
make_root "$P6"
make_stub "$P6/bin/npm"
P6_START=$(date +%s)
P6_RC=0
if run_install "$P6" 0 STUB_SLEEP=30 CODACY_OPENGREP_NPM_DEADLINE_S=1 >"$P6/out" 2>"$P6/err"; then
  fail P6 "timed-out npm install was accepted"
else
  P6_RC=$?
fi
P6_ELAPSED=$(( $(date +%s) - P6_START ))
[ "$P6_RC" -eq 124 ] || fail P6 "exit $P6_RC, want 124"
[ "$P6_ELAPSED" -le 10 ] || fail P6 "elapsed ${P6_ELAPSED}s exceeds 10s"
grep -Fq '1 s' "$P6/err" || fail P6 "stderr does not name the deadline in seconds: $(cat "$P6/err")"
printf 'ok   P6 enforces the npm ci deadline and exits 124\n'

P6_START=$(date +%s)
P6_RC=0
run_install "$P6" 0 STUB_IGNORE_TERM=1 STUB_SLEEP=8 CODACY_OPENGREP_NPM_DEADLINE_S=1 >"$P6/out" 2>"$P6/err" || P6_RC=$?
[ "$P6_RC" -eq 124 ] || fail P6-KILL "exit $P6_RC, want 124"
[ "$(( $(date +%s) - P6_START ))" -le 5 ] || fail P6-KILL "TERM-resistant npm was not stopped promptly"
grep -Fq 'timed out after 1 s' "$P6/err" || fail P6-KILL "missing deadline diagnostic"
printf 'ok   P6-KILL escalates when npm ignores TERM\n'

P6_RC=0
run_install "$P6" 0 STUB_LATE_TERM=1 CODACY_OPENGREP_NPM_DEADLINE_S=1 >"$P6/out" 2>"$P6/err" || P6_RC=$?
[ "$P6_RC" -eq 0 ] || fail P6-LATE-TERM "npm success interrupted after return: got $P6_RC, want 0 ($(cat "$P6/err"))"
if grep -Fq 'timed out' "$P6/err"; then fail P6-LATE-TERM "npm success was reported as a timeout: $(cat "$P6/err")"; fi
printf 'ok   P6-LATE-TERM records npm success when TERM arrives after it returns\n'

P6_RC=0
run_install "$P6" 0 STUB_LATE_TERM=1 STUB_LATE_TERM_EXIT=3 CODACY_OPENGREP_NPM_DEADLINE_S=1 >"$P6/out" 2>"$P6/err" || P6_RC=$?
[ "$P6_RC" -eq 124 ] || fail P6-LATE-TERM-FAIL "exit $P6_RC, want 124 ($(cat "$P6/err"))"
grep -Fq 'timed out after 1 s' "$P6/err" || fail P6-LATE-TERM-FAIL "missing deadline diagnostic: $(cat "$P6/err")"
printf 'ok   P6-LATE-TERM-FAIL reports a failed npm as a timeout when TERM arrives as it returns\n'

P6_RC=0
# The child sh expands the arguments and exit status.
# shellcheck disable=SC2016
run_install "$P6" 0 STUB_CHILD_PID="$P6/child.pid" CODACY_OPENGREP_NPM_DEADLINE_S=1 \
  timeout --kill-after=1s 8s sh -c '"$@"; rc=$?; [ "$rc" -ne 124 ] || exit 42; exit "$rc"' sh \
  >"$P6/out" 2>"$P6/err" || P6_RC=$?
# The outer watchdog must not be mistaken for the installer's deadline.
[ "$P6_RC" -eq 42 ] || fail P6-GROUP "expected installer exit 124 (mapped to 42), got $P6_RC"
[ -f "$P6/child.pid.ready" ] || fail P6-GROUP "TERM-resistant child did not start"
P6_CHILD=$(cat "$P6/child.pid")
if ! P6_STATE=$(pid_gone "$P6_CHILD"); then
  if ! kill -KILL "$P6_CHILD" 2>/dev/null && kill -0 "$P6_CHILD" 2>/dev/null; then
    fail P6-GROUP "cleanup failed: could not kill TERM-resistant child (PID $P6_CHILD)"
  fi
  [ -n "$P6_STATE" ] || fail P6-GROUP "inconclusive: PID $P6_CHILD still answers kill -0 and ps gave no state"
  fail P6-GROUP "TERM-resistant child survived the deadline (state $P6_STATE)"
fi
printf 'ok   P6-GROUP kills a TERM-resistant child after npm exits\n'

for P6_EXIT in 124 137; do
  P6_RC=0
  run_install "$P6" "$P6_EXIT" >"$P6/out" 2>"$P6/err" || P6_RC=$?
  [ "$P6_RC" -eq "$P6_EXIT" ] || fail P6-EXIT "exit $P6_RC, want $P6_EXIT"
  grep -Fxq "codacy-opengrep install: npm ci failed with exit $P6_EXIT" "$P6/err" || fail P6-EXIT "missing ordinary exit diagnostic for $P6_EXIT"
  if grep -Fq 'timed out' "$P6/err"; then
    fail P6-EXIT "ordinary exit $P6_EXIT was reported as a timeout"
  fi
  printf 'ok   P6-EXIT preserves ordinary npm exit %s\n' "$P6_EXIT"
done

# Plant control results only after the inner command has written its marker.
# STUB_TIMEOUT_SLEEP delays the control result; STUB_TIMEOUT_RUN=0 skips the inner command.
cat >"$P6/bin/timeout" <<'EOF'
#!/bin/sh
set -eu
shift 2
if [ "${STUB_TIMEOUT_RUN:-1}" -eq 1 ] && [ "$STUB_TIMEOUT_RC" -ne 0 ]; then
  "$@" || exit 99
fi
sleep "${STUB_TIMEOUT_SLEEP:-0}"
exit "$STUB_TIMEOUT_RC"
EOF
chmod +x "$P6/bin/timeout"
# control NPM_EXIT CONTROL_RC WANT_RC [ENV=VALUE...]: run the installer under the stub timeout.
control() {
  ct_rc=0
  ct_npm=$1
  ct_control=$2
  ct_want=$3
  shift 3
  run_install "$P6" "$ct_npm" STUB_TIMEOUT_RC="$ct_control" CODACY_OPENGREP_NPM_DEADLINE_S=1 "$@" \
    >"$P6/out" 2>"$P6/err" || ct_rc=$?
  [ "$ct_rc" -eq "$ct_want" ] ||
    fail P6-CONTROL "npm $ct_npm, control $ct_control, $*: got $ct_rc, want $ct_want ($(cat "$P6/err"))"
}
control 17 124 124
grep -Fq 'timed out after 1 s' "$P6/err" || fail P6-CONTROL "124 with npm 17: missing deadline diagnostic"
control 17 137 124 STUB_TIMEOUT_SLEEP=1
grep -Fq 'timed out after 1 s' "$P6/err" || fail P6-CONTROL "137 after the deadline: missing deadline diagnostic"
control 17 137 137 CODACY_OPENGREP_NPM_DEADLINE_S=30
grep -Fq 'killed (exit 137) before the 30 s deadline' "$P6/err" || fail P6-CONTROL "early 137: missing kill diagnostic"
if grep -Fq 'timed out' "$P6/err"; then fail P6-CONTROL "early 137 was reported as a timeout"; fi
control 0 124 0
if grep -Fq 'timed out' "$P6/err"; then fail P6-CONTROL "124 with npm 0 was reported as a timeout"; fi
control 0 137 0 STUB_TIMEOUT_SLEEP=1
if grep -Fq 'timed out' "$P6/err"; then fail P6-CONTROL "137 with npm 0 was reported as a timeout"; fi
control 0 137 124 STUB_TIMEOUT_RUN=0 STUB_TIMEOUT_SLEEP=1
grep -Fq 'timed out after 1 s' "$P6/err" || fail P6-CONTROL "137 without npm status: missing deadline diagnostic"
P6_RC=0
run_install "$P6" 0 STUB_TIMEOUT_RC=0 >"$P6/out" 2>"$P6/err" || P6_RC=$?
[ "$P6_RC" -eq 1 ] || fail P6-MARKER "missing marker: got $P6_RC, want 1"
grep -Fq 'missing or invalid npm ci exit status' "$P6/err" || fail P6-MARKER "missing protocol diagnostic"
printf 'ok   P6-CONTROL lets npm 0 win, splits 137 by elapsed time and rejects a missing marker\n'

# Clock stub: each call prints the next value of STUB_CLOCK_PY (as python3) or STUB_CLOCK_DATE (as
# date), space-separated, records the call count in STUB_CLOCK_STATE.<name> and appends its
# arguments to STUB_CLOCK_STATE.<name>.argv. The python3 values are ns and the date values
# whole seconds of the same two instants, so only the clock the installer reads differs.
cat >"$P6/bin/clock-stub" <<'EOF'
#!/bin/sh
set -eu
cs_name=$(basename -- "$0")
case "$*" in *codacy_opengrep_lock.py*) exec "$REAL_PYTHON3" "$@" ;; esac
cs_state="$STUB_CLOCK_STATE.$cs_name"
cs_n=$(cat "$cs_state" 2>/dev/null || printf '0')
cs_n=$((cs_n + 1))
printf '%s\n' "$cs_n" >"$cs_state"
printf '%s\n' "$*" >>"$cs_state.argv"
case "$cs_name" in
  python3) cs_values=$STUB_CLOCK_PY ;;
  *) cs_values=$STUB_CLOCK_DATE ;;
esac
printf '%s\n' "$cs_values" | tr ' ' '\n' | sed -n "${cs_n}p"
EOF
chmod +x "$P6/bin/clock-stub"
ln -s clock-stub "$P6/bin/python3"
ln -s clock-stub "$P6/bin/date"
# clock PY_VALUES WANT_RC: run an early 137 without an npm status under the stubbed clocks.
clock() {
  rm -f "$P6"/clock.state.*
  control 17 137 "$2" STUB_TIMEOUT_RUN=0 STUB_CLOCK_STATE="$P6/clock.state" \
    STUB_CLOCK_PY="$1" STUB_CLOCK_DATE='100 101'
}
clock '100900000000 101100000000' 137
grep -Fq 'killed (exit 137) before the 1 s deadline' "$P6/err" ||
  fail P6-CLOCK "0.2 s across a second boundary: missing kill diagnostic ($(cat "$P6/err"))"
[ "$(cat "$P6/clock.state.python3")" -eq 2 ] || fail P6-CLOCK "monotonic clock not read twice"
[ ! -e "$P6/clock.state.date" ] || fail P6-CLOCK "the installer read the wall clock"
# The installer must print the full ns reading; a // 1000000 rounds 0.9992 s up to 1 s.
grep -Fqx -- '-I -B -c import time; print(time.monotonic_ns())' "$P6/clock.state.python3.argv" ||
  fail P6-CLOCK "the installer does not print the full ns reading: $(cat "$P6/clock.state.python3.argv")"
clock '100000000000 100999999999' 137
grep -Fq 'killed (exit 137)' "$P6/err" || fail P6-CLOCK "1 ns short of 1 s: missing kill diagnostic"
clock '100000900000 101000100000' 137
grep -Fq 'killed (exit 137)' "$P6/err" || fail P6-CLOCK "0.9992 s: missing kill diagnostic"
if grep -Fq 'timed out' "$P6/err"; then fail P6-CLOCK "0.9992 s was reported as a timeout"; fi
clock '100000000000 101000000000' 124
grep -Fq 'timed out after 1 s' "$P6/err" || fail P6-CLOCK "exactly 1 s: missing deadline diagnostic"
clock 'x 101000000000' 1
grep -Fq 'cannot read the monotonic clock' "$P6/err" || fail P6-CLOCK "bad clock value: missing diagnostic"
rm -f "$P6/bin/timeout" "$P6/bin/python3" "$P6/bin/date" "$P6/bin/clock-stub" "$P6"/clock.state.*
printf 'ok   P6-CLOCK splits 137 by monotonic ns: 0.2 s across a second boundary and 0.9992 s are kills\n'

P7_IDX=0
for P7_BAD in 0 3601 abc ''; do
  P7_IDX=$((P7_IDX + 1))
  P7_DIR="$WORK/p7-bad-$P7_IDX"
  make_root "$P7_DIR"
  make_stub "$P7_DIR/bin/npm"
  P7_RC=0
  if run_install "$P7_DIR" 0 "CODACY_OPENGREP_NPM_DEADLINE_S=$P7_BAD" >"$P7_DIR/out" 2>"$P7_DIR/err"; then
    fail P7 "invalid deadline '$P7_BAD' was accepted"
  else
    P7_RC=$?
  fi
  [ "$P7_RC" -eq 2 ] || fail P7 "deadline '$P7_BAD': exit $P7_RC, want 2"
  grep -Fq 'CODACY_OPENGREP_NPM_DEADLINE_S' "$P7_DIR/err" || fail P7 "deadline '$P7_BAD': stderr does not name CODACY_OPENGREP_NPM_DEADLINE_S"
  [ ! -e "$P7_DIR/npm.args" ] || fail P7 "deadline '$P7_BAD': npm ran before validation"
done
for P7_GOOD in 1 3600; do
  P7_DIR="$WORK/p7-good-$P7_GOOD"
  make_root "$P7_DIR"
  make_stub "$P7_DIR/bin/npm"
  if ! run_install "$P7_DIR" 0 "CODACY_OPENGREP_NPM_DEADLINE_S=$P7_GOOD" >"$P7_DIR/out" 2>"$P7_DIR/err"; then
    fail P7 "valid deadline '$P7_GOOD' failed: $(cat "$P7_DIR/err")"
  fi
  [ -f "$P7_DIR/npm.args" ] || fail P7 "valid deadline '$P7_GOOD': npm did not run"
done
P7_NOTIMEOUT="$WORK/p7-notimeout"
make_root "$P7_NOTIMEOUT"
make_stub "$P7_NOTIMEOUT/bin/npm"
P7_SH=$(command -v sh)
P7_RC=0
if env STUB_PWD="$P7_NOTIMEOUT/npm.pwd" STUB_ARGS="$P7_NOTIMEOUT/npm.args" STUB_EXIT=0 \
  PATH="$P7_NOTIMEOUT/bin" "$P7_SH" "$INSTALLER" "$P7_NOTIMEOUT" >"$P7_NOTIMEOUT/out" 2>"$P7_NOTIMEOUT/err"; then
  fail P7 "missing timeout on PATH was accepted"
else
  P7_RC=$?
fi
[ "$P7_RC" -eq 2 ] || fail P7 "missing timeout: exit $P7_RC, want 2"
grep -Fq 'timeout' "$P7_NOTIMEOUT/err" || fail P7 "missing timeout: stderr does not name timeout"
[ ! -e "$P7_NOTIMEOUT/npm.args" ] || fail P7 "missing timeout: npm ran"
P7_NOPY="$WORK/p7-nopython"
make_root "$P7_NOPY"
make_stub "$P7_NOPY/bin/npm"
ln -s "$(command -v timeout)" "$P7_NOPY/bin/timeout"
P7_RC=0
if env STUB_PWD="$P7_NOPY/npm.pwd" STUB_ARGS="$P7_NOPY/npm.args" STUB_EXIT=0 \
  PATH="$P7_NOPY/bin" "$P7_SH" "$INSTALLER" "$P7_NOPY" >"$P7_NOPY/out" 2>"$P7_NOPY/err"; then
  fail P7 "missing python3 on PATH was accepted"
else
  P7_RC=$?
fi
[ "$P7_RC" -eq 2 ] || fail P7 "missing python3: exit $P7_RC, want 2"
grep -Fq 'python3 not found' "$P7_NOPY/err" || fail P7 "missing python3: stderr does not name python3"
[ ! -e "$P7_NOPY/npm.args" ] || fail P7 "missing python3: npm ran"
printf 'ok   P7 validates CODACY_OPENGREP_NPM_DEADLINE_S bounds, timeout and python3 presence\n'

command -v go >/dev/null 2>&1 || fail P8 "go not on PATH"
P8="$WORK/p8"
make_root "$P8"
make_stub "$P8/bin/npm"
run_install "$P8" 0
P8_NPM_CWD=$(sed -n '1p' "$P8/npm.pwd")
[ -n "$P8_NPM_CWD" ] || fail P8 "npm.pwd is empty"
printf 'module example.com/plant\n\ngo 1.21\n' >"$P8/go.mod"
mkdir -p "$P8/tools/ci/sentinel" "$P8_NPM_CWD/node_modules/plant"
printf 'package sentinel\n' >"$P8/tools/ci/sentinel/s.go"
printf 'package plant\n' >"$P8_NPM_CWD/node_modules/plant/p.go"
P8_RC=0
P8_DIRS=$(go_list_dirs "$P8" "$P8/go.err") || P8_RC=$?
[ "$P8_RC" -ne 124 ] || fail P8 "go list did not finish within $GO_LIST_DEADLINE s"
[ "$P8_RC" -eq 0 ] || fail P8 "go list exited $P8_RC: $(cat "$P8/go.err")"
NL='
'
case "${NL}${P8_DIRS}${NL}" in
  *"${NL}${P8}/tools/ci/sentinel${NL}"*) ;;
  *) fail P8 "sentinel directory missing from go list: $P8_DIRS" ;;
esac
case "${NL}${P8_DIRS}${NL}" in
  *"${NL}${P8_NPM_CWD}${NL}"* | *"${NL}${P8_NPM_CWD}/"*)
    fail P8 "go list walked npm cwd $P8_NPM_CWD: $P8_DIRS"
    ;;
esac
printf 'ok   P8 Go ./tools/... walk lists the sentinel and skips the npm install directory\n'

command -v go >/dev/null 2>&1 || fail P9 "go not on PATH"
P9_PLANT="$P8/tools/ci/codacy_opengrep/node_modules/plant"
mkdir -p "$P9_PLANT"
printf 'package plant\n' >"$P9_PLANT/p.go"
P9_RC=0
P9_DIRS=$(go_list_dirs "$P8" "$P8/p9-go.err") || P9_RC=$?
[ "$P9_RC" -ne 124 ] || fail P9 "go list did not finish within $GO_LIST_DEADLINE s"
[ "$P9_RC" -eq 0 ] || fail P9 "go list exited $P9_RC: $(cat "$P8/p9-go.err")"
case "${NL}${P9_DIRS}${NL}" in
  *"${NL}${P9_PLANT}${NL}"*) ;;
  *) fail P9 "pre-fix node_modules package $P9_PLANT missing from go list: $P9_DIRS" ;;
esac
printf 'ok   P9 Go ./tools/... walk lists a package planted at the pre-fix path\n'

# P10: pause real npm ci at local tarball extraction until the Go walk finishes.
command -v npm >/dev/null 2>&1 || fail P10 "npm not on PATH"
P10="$WORK/p10"
make_root "$P10"
mkdir -p "$P10/package" "$P10/tools/ci/sentinel" "$P10/home"
printf 'module example.com/overlap\n\ngo 1.21\n' >"$P10/go.mod"
printf 'package sentinel\n' >"$P10/tools/ci/sentinel/s.go"
printf '{"name":"plant","version":"1.0.0"}\n' >"$P10/package/package.json"
printf 'package plant\n' >"$P10/package/p.go"
tar -cf "$P10/plant.tar" -C "$P10" package
# Both fixture tarballs serve file:../../plant.tar: root/plant.tar is reached from the cache
# install directory, while tools/plant.tar is reached from the pre-fix tools/ci install directory.
cp "$P10/plant.tar" "$P10/tools/plant.tar"
printf '{"name":"overlap","dependencies":{"plant":"file:../../plant.tar"}}\n' \
  >"$P10/tools/ci/codacy_opengrep/package.json"
printf '{"name":"overlap","lockfileVersion":3,"packages":{"":{"dependencies":{"plant":"file:../../plant.tar"}},"node_modules/plant":{"version":"1.0.0","resolved":"file:../../plant.tar"}}}\n' \
  >"$P10/tools/ci/codacy_opengrep/package-lock.json"
cat >"$P10/barrier.cjs" <<'EOF'
const {execFileSync} = require('node:child_process');
const fs = require('node:fs');
const path = require('node:path');
const Module = require('node:module');
const load = Module._load;
const root = process.env.P10_ROOT;
Module._load = function (id, ...args) {
  const pkg = load.call(this, id, ...args);
  if (id === 'pacote' && !pkg.extract.p10) {
    const extract = pkg.extract;
    pkg.extract = async function (spec, dest, ...opts) {
      const tarball = 'file:../../plant.tar';
      // Check the same relative tarball from the actual npm install directory.
      fs.accessSync(path.resolve(process.cwd(), tarball.slice('file:'.length)), fs.constants.R_OK);
      fs.writeFileSync(path.join(root, 'barrier'), dest + '\n');
      fs.mkdirSync(dest, {recursive: true});
      const planted = path.join(dest, 'p.go');
      fs.copyFileSync(path.join(root, 'package/p.go'), planted, fs.constants.COPYFILE_EXCL);
      let dirs;
      try {
        dirs = execFileSync('go', ['list', '-f', '{{.Dir}}', './tools/...'],
          {cwd: root, encoding: 'utf8', timeout: 10000, killSignal: 'SIGKILL'});
      } finally {
        fs.unlinkSync(planted);
      }
      if (dirs !== path.join(root, 'tools/ci/sentinel') + '\n') {
        throw new Error('unexpected Go walk: ' + dirs);
      }
      fs.writeFileSync(path.join(root, 'walk.ok'), dirs);
      return extract.call(this, spec, dest, ...opts);
    };
    pkg.extract.p10 = true;
  }
  return pkg;
};
EOF
: >"$P10/user.npmrc"
: >"$P10/global.npmrc"
# Node splits NODE_OPTIONS at spaces: quote the preload path and escape \ and " inside it.
P10_PRELOAD=$(printf '%s' "$P10/barrier.cjs" | sed 's/[\\"]/\\&/g')
if ! env -i PATH="$PATH" LC_ALL=C HOME="$P10/home" P10_ROOT="$P10" \
  NODE_OPTIONS="--require \"$P10_PRELOAD\"" npm_config_offline=true \
  npm_config_cache="$P10/npm-cache" npm_config_userconfig="$P10/user.npmrc" npm_config_globalconfig="$P10/global.npmrc" \
  GOENV=off GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOCACHE="$P10/go-cache" \
  sh "$INSTALLER" "$P10" >"$P10/out" 2>"$P10/err"; then
  fail P10 "concurrent install failed: $(cat "$P10/err")"
fi
P10_DEST="$P10/.cache/codacy_opengrep/node_modules/plant"
[ -f "$P10/barrier" ] && [ "$(cat "$P10/barrier")" = "$P10_DEST" ] || fail P10 "extraction barrier missing or at the wrong destination"
[ -s "$P10/walk.ok" ] || fail P10 "Go walk did not reach the sentinel"
[ -f "$P10_DEST/p.go" ] || fail P10 "npm did not extract the planted package"
printf 'ok   P10 Go ./tools/... walk completes while real npm ci is in progress\n'

# P11: bounded race, as issue #1325 asks: P11_ROUNDS real offline npm ci rounds rebuild the
# cache tree while go test ./tools/... runs in three bounded rounds. npm stays paused inside
# extraction from before go test starts until after it exits, so the planted package sits in the
# walked tree for the whole go run; its Go file does not compile, so any walk into it fails.
P11="$WORK/p11"
P11_ROUNDS=3
P11_GO_DEADLINE=300
P11_BARRIER_SECONDS=$((P11_GO_DEADLINE + 30))
make_root "$P11"
mkdir -p "$P11/package" "$P11/tools/ci/sentinel" "$P11/home"
printf 'module example.com/race\n\ngo 1.21\n' >"$P11/go.mod"
printf 'package sentinel\n' >"$P11/tools/ci/sentinel/s.go"
printf 'package sentinel\n\nimport "testing"\n\nfunc TestSentinel(t *testing.T) {}\n' \
  >"$P11/tools/ci/sentinel/s_test.go"
printf '{"name":"plant","version":"1.0.0"}\n' >"$P11/package/package.json"
printf 'package plant\n\nfunc broken( {\n' >"$P11/package/p.go"
tar -cf "$P11/plant.tar" -C "$P11" package
# Both fixture tarballs serve file:../../plant.tar: root/plant.tar is reached from the cache
# install directory, while tools/plant.tar is reached from the pre-fix tools/ci install directory.
cp "$P11/plant.tar" "$P11/tools/plant.tar"
printf '{"name":"race","dependencies":{"plant":"file:../../plant.tar"}}\n' \
  >"$P11/tools/ci/codacy_opengrep/package.json"
printf '{"name":"race","lockfileVersion":3,"packages":{"":{"dependencies":{"plant":"file:../../plant.tar"}},"node_modules/plant":{"version":"1.0.0","resolved":"file:../../plant.tar"}}}\n' \
  >"$P11/tools/ci/codacy_opengrep/package-lock.json"
: >"$P11/user.npmrc"
: >"$P11/global.npmrc"

cat >"$P11/barrier.cjs" <<'EOF'
const fs = require('node:fs');
const path = require('node:path');
const Module = require('node:module');
const load = Module._load;
const root = process.env.P11_ROOT;
const round = process.env.P11_ROUND;
if (!round || !/^[0-9]+$/.test(round) || /^0+$/.test(round)) {
  throw new Error('P11_ROUND must be a positive decimal integer');
}
const barrierRaw = process.env.P11_BARRIER_SECONDS;
if (!barrierRaw || !/^[0-9]+$/.test(barrierRaw) || /^0+$/.test(barrierRaw)) {
  throw new Error('P11_BARRIER_SECONDS must be a positive decimal integer');
}
const barrierSeconds = Number(barrierRaw);
if (!Number.isSafeInteger(barrierSeconds * 1000)) {
  throw new Error('P11_BARRIER_SECONDS must be a positive decimal integer');
}
async function waitFor(file, seconds, what) {
  const end = Date.now() + seconds * 1000;
  while (!fs.existsSync(file)) {
    if (Date.now() >= end) {
      throw new Error(`P11 round ${round} waited ${seconds} s for ${what}`);
    }
    await new Promise((resolve) => setTimeout(resolve, 50));
  }
}
Module._load = function (id, ...args) {
  const pkg = load.call(this, id, ...args);
  if (id === 'pacote' && !pkg.extract.p11) {
    const extract = pkg.extract;
    pkg.extract = async function (spec, dest, ...opts) {
      fs.mkdirSync(dest, {recursive: true});
      fs.copyFileSync(path.join(root, 'package/p.go'), path.join(dest, 'p.go'));
      fs.writeFileSync(path.join(root, `paused.${round}`), dest + '\n');
      await waitFor(path.join(root, `go.started.${round}`), 60, 'go test');
      await waitFor(path.join(root, `go.done.${round}`), barrierSeconds, `go.done.${round}`);
      fs.writeFileSync(path.join(root, `overlapped.${round}`), 'yes\n');
      return extract.call(this, spec, dest, ...opts);
    };
    pkg.extract.p11 = true;
  }
  return pkg;
};
EOF
P11_PRELOAD=$(printf '%s' "$P11/barrier.cjs" | sed 's/[\\"]/\\&/g')
P11_NODE_OPTIONS="--require \"$P11_PRELOAD\""

# P11-BARRIER: missing, zero or non-decimal P11_BARRIER_SECONDS is refused; once go.started.N
# exists, extraction stays paused until go.done.N or fails at P11_BARRIER_SECONDS naming round
# and bound.
P11_BCHK="$P11/barrier-check"
mkdir -p "$P11_BCHK/node_modules/pacote" "$P11_BCHK/package"
cp "$P11/package/p.go" "$P11_BCHK/package/p.go"
cat >"$P11_BCHK/node_modules/pacote/index.js" <<'EOF'
const fs = require('node:fs');
const path = require('node:path');
exports.extract = async function (_spec, dest) {
  fs.writeFileSync(path.join(dest, 'extracted'), 'yes\n');
};
EOF

# p11_barrier_run OUT [ENV=VALUE...]: run a stub pacote.extract in P11_BCHK under the P11 barrier preload.
p11_barrier_run() {
  pbr_out=$1
  shift
  (
    CDPATH='' cd -- "$P11_BCHK" &&
      env -i PATH="$PATH" LC_ALL=C P11_ROOT="$P11_BCHK" NODE_OPTIONS="$P11_NODE_OPTIONS" "$@" \
        node -e 'require("pacote").extract("spec", "./dest").catch((e) => { console.error(e.message); process.exit(1); })'
  ) >"$pbr_out" 2>&1
}

if p11_barrier_run "$P11_BCHK/missing.out" P11_ROUND=1; then
  fail P11-BARRIER "missing P11_BARRIER_SECONDS was accepted"
fi
grep -Fq 'P11_BARRIER_SECONDS' "$P11_BCHK/missing.out" ||
  fail P11-BARRIER "missing P11_BARRIER_SECONDS error omitted variable name: $(cat "$P11_BCHK/missing.out")"
for P11_BBAD in '' 0 00 abc -1 1.5; do
  if p11_barrier_run "$P11_BCHK/bad.out" P11_ROUND=1 P11_BARRIER_SECONDS="$P11_BBAD"; then
    fail P11-BARRIER "invalid P11_BARRIER_SECONDS '$P11_BBAD' was accepted"
  fi
  grep -Fq 'P11_BARRIER_SECONDS' "$P11_BCHK/bad.out" ||
    fail P11-BARRIER "invalid '$P11_BBAD' error omitted P11_BARRIER_SECONDS: $(cat "$P11_BCHK/bad.out")"
  [ ! -e "$P11_BCHK/dest" ] || fail P11-BARRIER "invalid '$P11_BBAD' ran extraction"
done
printf '7\n' >"$P11_BCHK/go.started.7"
if p11_barrier_run "$P11_BCHK/timeout.out" P11_ROUND=7 P11_BARRIER_SECONDS=1; then
  fail P11-BARRIER "missing go.done.7 passed the barrier"
fi
grep -Fq 'round 7' "$P11_BCHK/timeout.out" ||
  fail P11-BARRIER "timeout omitted round: $(cat "$P11_BCHK/timeout.out")"
grep -Fq '1 s' "$P11_BCHK/timeout.out" ||
  fail P11-BARRIER "timeout omitted bound: $(cat "$P11_BCHK/timeout.out")"
[ ! -e "$P11_BCHK/overlapped.7" ] || fail P11-BARRIER "overlapped.7 written without go.done.7"
[ ! -e "$P11_BCHK/dest/extracted" ] || fail P11-BARRIER "real extract ran without go.done.7"
printf '8\n' >"$P11_BCHK/go.started.8"
printf '8\n' >"$P11_BCHK/go.done.8"
p11_barrier_run "$P11_BCHK/ok.out" P11_ROUND=8 P11_BARRIER_SECONDS=5 ||
  fail P11-BARRIER "barrier with go.done.8 failed: $(cat "$P11_BCHK/ok.out")"
[ -f "$P11_BCHK/overlapped.8" ] || fail P11-BARRIER "barrier with go.done.8 did not write overlapped.8"
[ -f "$P11_BCHK/dest/extracted" ] || fail P11-BARRIER "barrier with go.done.8 did not run extract"
rm -rf "$P11_BCHK"
printf 'ok   P11-BARRIER validates P11_BARRIER_SECONDS and holds extraction until go.done\n'

# p11_env ROUND CMD...: run CMD with an empty environment and round-scoped offline caches.
p11_env() {
  p11_round=$1
  shift
  env -i PATH="$PATH" LC_ALL=C HOME="$P11/home" npm_config_offline=true \
    npm_config_cache="$P11/npm-cache" npm_config_userconfig="$P11/user.npmrc" \
    npm_config_globalconfig="$P11/global.npmrc" GOENV=off GOWORK=off GOFLAGS='' \
    GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOCACHE="$P11/go-cache" TMPDIR=../../.. \
    P11_ROOT="$P11" P11_ROUND="$p11_round" P11_BARRIER_SECONDS="$P11_BARRIER_SECONDS" \
    NODE_OPTIONS="$P11_NODE_OPTIONS" "$@"
}

# p11_go_test OUT: run go test over ./tools/... in the P11 root, output to OUT, under a
# P11_GO_DEADLINE s timeout. GNU timeout without --foreground signals its whole process group, so
# go's compile and test children stop too. Return the go status, or 124 when the deadline hit.
p11_go_test() {
  go_with_deadline "$P11" "$1" "$P11_GO_DEADLINE" env PATH="$PATH" LC_ALL=C HOME="$P11/home" \
    GOENV=off GOWORK=off GOFLAGS='' GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off \
    GOCACHE="$P11/go-cache" TMPDIR=. go test -count=1 ./tools/...
}

# p11_deadline RC WHAT: fail P11 when RC is 124 (WHAT hit P11_GO_DEADLINE); otherwise return 0.
p11_deadline() {
  [ "$1" -ne 124 ] || fail P11 "$2: go test did not finish within $P11_GO_DEADLINE s"
}

# P11-DEADLINE: a stub go on PATH starts a 30 s sleep child, records its PID in its working
# directory and waits; with a 1 s deadline p11_go_test must return 124 well before the sleep ends
# and leave no child behind.
P11_STUB="$P11/stub-bin"
mkdir -p "$P11_STUB"
cat >"$P11_STUB/go" <<'EOF'
#!/bin/sh
sleep 30 &
printf '%s\n' "$!" >stall.pid
wait
EOF
chmod +x "$P11_STUB/go"
P11_PATH=$PATH
PATH="$P11_STUB:$PATH"
P11_GO_DEADLINE=1
P11_RC=0
P11_T0=$(date +%s)
p11_go_test "$P11/stall.out" || P11_RC=$?
P11_T1=$(date +%s)
[ "$P11_RC" -eq 124 ] || fail P11-DEADLINE "stalled go test: got $P11_RC, want 124 ($(cat "$P11/stall.out"))"
[ $((P11_T1 - P11_T0)) -lt 10 ] || fail P11-DEADLINE "stalled go test took $((P11_T1 - P11_T0)) s, want under 10 s"
[ -s "$P11/stall.pid" ] || fail P11-DEADLINE "the stub go did not record its child"
P11_CHILD=$(cat "$P11/stall.pid")
if ! P11_STATE=$(pid_gone "$P11_CHILD"); then
  if ! kill -KILL "$P11_CHILD" 2>/dev/null && kill -0 "$P11_CHILD" 2>/dev/null; then
    fail P11-DEADLINE "cleanup failed: could not kill the stub go child (PID $P11_CHILD)"
  fi
  fail P11-DEADLINE "the stub go child outlived the deadline (state ${P11_STATE:-none})"
fi
GO_LIST_DEADLINE=1
P11_LIST_RC=0
go_list_dirs "$P11" "$P11/list-stall.out" || P11_LIST_RC=$?
GO_LIST_DEADLINE=300
[ "$P11_LIST_RC" -eq 124 ] || fail P11-DEADLINE "stalled go list: got $P11_LIST_RC, want 124 ($(cat "$P11/list-stall.out"))"
PATH=$P11_PATH
P11_GO_DEADLINE=300
rm -rf "$P11_STUB" "$P11/stall.pid" "$P11/stall.out"
printf 'ok   P11-DEADLINE a stalled go test stops at the deadline with its children\n'

# p11_wait_overlap PID ROUND: wait at most 30 s in 1 s steps while PID is alive for overlapped.ROUND.
p11_wait_overlap() {
  pwo_pid=$1
  pwo_round=$2
  pwo_wait=0
  while [ ! -f "$P11/overlapped.$pwo_round" ] && [ "$pwo_wait" -lt 30 ]; do
    kill -0 "$pwo_pid" 2>/dev/null || break
    sleep 1
    pwo_wait=$((pwo_wait + 1))
  done
  [ -f "$P11/overlapped.$pwo_round" ]
}

# p11_race INSTALLER LABEL: keep npm paused inside extraction from before go test starts until
# after it exits, so the planted package sits in the walked tree for the whole go run.
p11_race() {
  pr_installer=$1
  pr_label=$2
  rm -f "$P11"/paused.* "$P11"/go.started.* "$P11"/go.done.* "$P11"/overlapped.* "$P11"/install.failed
  (
    pr_round=0
    while [ "$pr_round" -lt "$P11_ROUNDS" ]; do
      pr_round=$((pr_round + 1))
      p11_env "$pr_round" sh "$pr_installer" "$P11" >"$P11/$pr_label.install.$pr_round" 2>&1 || {
        printf '%s\n' "$pr_round" >"$P11/install.failed"
        exit 1
      }
    done
  ) &
  pr_install=$!
  P11_RACE_RUNS=0
  P11_RACE_OVERLAPS=0
  pr_round=1
  pr_rc=0
  while [ "$pr_round" -le "$P11_ROUNDS" ]; do
    pr_wait=0
    while [ ! -f "$P11/paused.$pr_round" ] && [ "$pr_wait" -lt 60 ]; do
      kill -0 "$pr_install" 2>/dev/null || break
      sleep 1
      pr_wait=$((pr_wait + 1))
    done
    [ -f "$P11/paused.$pr_round" ] || { pr_rc=1; break; }
    printf '%s\n' "$pr_round" >"$P11/go.started.$pr_round"
    P11_RACE_RUNS=$((P11_RACE_RUNS + 1))
    P11_GO_RC=0
    p11_go_test "$P11/$pr_label.go.$pr_round" || P11_GO_RC=$?
    printf '%s\n' "$pr_round" >"$P11/go.done.$pr_round"
    if [ "$P11_GO_RC" -ne 0 ]; then
      pr_rc=$P11_GO_RC
      break
    fi
    p11_wait_overlap "$pr_install" "$pr_round" || { pr_rc=1; break; }
    P11_RACE_OVERLAPS=$((P11_RACE_OVERLAPS + 1))
    pr_round=$((pr_round + 1))
  done
  P11_INSTALL_RC=0
  wait "$pr_install" || P11_INSTALL_RC=$?
  [ "$P11_INSTALL_RC" -eq 0 ] || return "$P11_INSTALL_RC"
  [ "$pr_rc" -eq 0 ] || return "$pr_rc"
  [ "$P11_RACE_OVERLAPS" -gt 0 ] || return 1
  return 0
}

P11_PREFX="$P11/tools/ci/codacy_opengrep_install.sh"
cp "$INSTALLER" "$P11_PREFX"
cp "$HERE/exe_lookup.py" "$P11/tools/ci/exe_lookup.py"
cp "$HERE/codacy_opengrep_lock.py" "$P11/tools/ci/codacy_opengrep_lock.py"
python3 -I -B - "$P11_PREFX" <<'PY'
import sys
from pathlib import Path

path = Path(sys.argv[1])
text = path.read_text(encoding="utf-8")
old = 'CACHE="$ROOT/.cache/codacy_opengrep"'
if text.count(old) != 1:
    raise SystemExit(f"P11 pre-fix CACHE replacement count is {text.count(old)}, want 1")
path.write_text(text.replace(old, 'CACHE="$SOURCE"'), encoding="utf-8")
PY
chmod +x "$P11_PREFX"
if p11_race "$P11_PREFX" control; then
  fail P11 "control: pre-fix installer passed the bounded overlap loop"
fi
grep -Fq 'node_modules/plant' "$P11/control.go.1" ||
  fail P11 "control: go test failed for another reason: $(cat "$P11/control.go.1" "$P11/control.install.1")"
rm -rf "$P11/tools/ci/codacy_opengrep/node_modules"
if ! p11_race "$INSTALLER" real; then
  fail P11 "real installer failed the bounded overlap loop: $(cat "$P11"/real.install.* "$P11"/real.go.*)"
fi
[ "$P11_RACE_OVERLAPS" -gt 0 ] || fail P11 "no go test run overlapped an npm ci round"
[ -f "$P11/.cache/codacy_opengrep/node_modules/plant/p.go" ] || fail P11 "npm did not extract the planted package"
printf 'ok   P11 %s go test ./tools/... runs pass during %s real npm ci rounds; the pre-fix path fails\n' \
  "$P11_RACE_RUNS" "$P11_ROUNDS"

# P12a: two exclusive installers use one root. The npm stub records only after each lock holder
# starts npm, so its paired timestamps must not overlap.
P12="$WORK/p12"
make_root "$P12"
make_stub "$P12/bin/npm"
run_install "$P12" 0 STUB_SLEEP=2 STUB_STAMPS="$P12/stamps" >"$P12/one.out" 2>"$P12/one.err" &
P12_ONE=$!
run_install "$P12" 0 STUB_SLEEP=2 STUB_STAMPS="$P12/stamps" >"$P12/two.out" 2>"$P12/two.err" &
P12_TWO=$!
wait "$P12_ONE" || fail P12a "first installer failed: $(cat "$P12/one.err")"
wait "$P12_TWO" || fail P12a "second installer failed: $(cat "$P12/two.err")"
[ "$(wc -l <"$P12/stamps")" -eq 4 ] || fail P12a "want four npm timestamps: $(cat "$P12/stamps")"
P12_FIRST_END=$(sed -n '2s/.* //p' "$P12/stamps")
P12_SECOND_START=$(sed -n '3s/.* //p' "$P12/stamps")
[ "$(sed -n '2s/ .*//p' "$P12/stamps")" = end ] &&
  [ "$(sed -n '3s/ .*//p' "$P12/stamps")" = start ] ||
  fail P12a "npm runs overlapped: $(cat "$P12/stamps")"
[ "$P12_SECOND_START" -ge "$P12_FIRST_END" ] || fail P12a "npm runs overlapped: $(cat "$P12/stamps")"
printf 'ok   P12a exclusive installers do not overlap npm ci\n'

# p12_holder ROOT STAMPS: keep a shared cache lock until the caller's bounded sleep ends.
p12_holder() {
  python3 -I -B - "$1" "$HERE/codacy_opengrep_lock.py" "$2" <<'PY'
import importlib.util
import sys
import time
from pathlib import Path

root, module_path, stamps = map(Path, sys.argv[1:])
spec = importlib.util.spec_from_file_location("codacy_opengrep_lock", module_path)
if spec is None or spec.loader is None:
    raise SystemExit("cannot load lock module")
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
with module.locked(root, False):
    stamps.write_text(f"start {time.monotonic_ns()}\n", encoding="utf-8")
    (root / "holder.ready").touch()
    time.sleep(5)
    stamps.write_text(stamps.read_text(encoding="utf-8") + f"end {time.monotonic_ns()}\n", encoding="utf-8")
PY
}

# P12b: a shared scanner-style lock delays the exclusive installer.
P12B="$WORK/p12b"
make_root "$P12B"
make_stub "$P12B/bin/npm"
p12_holder "$P12B" "$P12B/holder.stamps" &
P12_HOLDER=$!
P12_WAIT=0
while [ ! -f "$P12B/holder.ready" ] && [ "$P12_WAIT" -lt 10 ]; do sleep 1; P12_WAIT=$((P12_WAIT + 1)); done
[ -f "$P12B/holder.ready" ] || fail P12b "shared lock holder did not start"
run_install "$P12B" 0 STUB_SLEEP=1 STUB_STAMPS="$P12B/stamps" >"$P12B/out" 2>"$P12B/err"
wait "$P12_HOLDER" || fail P12b "shared lock holder failed"
P12B_HOLDER_END=$(sed -n '2s/.* //p' "$P12B/holder.stamps")
P12B_NPM_START=$(sed -n '1s/.* //p' "$P12B/stamps")
[ "$P12B_NPM_START" -ge "$P12B_HOLDER_END" ] || fail P12b "installer began before shared lock released"
printf 'ok   P12b a shared lock delays an installer\n'

# P12c: a one-second bounded exclusive wait reports the path of the lock that held it.
P12C="$WORK/p12c"
make_root "$P12C"
make_stub "$P12C/bin/npm"
p12_holder "$P12C" "$P12C/holder.stamps" &
P12C_HOLDER=$!
P12_WAIT=0
while [ ! -f "$P12C/holder.ready" ] && [ "$P12_WAIT" -lt 10 ]; do sleep 1; P12_WAIT=$((P12_WAIT + 1)); done
[ -f "$P12C/holder.ready" ] || fail P12c "shared lock holder did not start"
P12C_RC=0
run_install "$P12C" 0 CODACY_OPENGREP_LOCK_DEADLINE_S=1 >"$P12C/out" 2>"$P12C/err" || P12C_RC=$?
wait "$P12C_HOLDER" || fail P12c "shared lock holder failed"
[ "$P12C_RC" -ne 0 ] || fail P12c "lock wait expiry was accepted"
grep -Fq "$P12C/.cache/codacy_opengrep.lock" "$P12C/err" || fail P12c "lock expiry omitted its path: $(cat "$P12C/err")"
printf 'ok   P12c lock wait expiry names the lock path\n'

# make_lock_stub FILE: write a stand-in installer for the lock CLI; it records the lock-held flag
# and its ROOT argument beside itself as FILE.ran, sleeps STUB_SLEEP seconds if set, then exits
# with STUB_EXIT.
make_lock_stub() {
  cat >"$1" <<'EOF'
#!/bin/sh
set -eu
printf '%s|%s\n' "${CODACY_OPENGREP_LOCK_HELD-unset}" "$1" >"$0.ran"
if [ -n "${STUB_SLEEP:-}" ]; then sleep "$STUB_SLEEP"; fi
exit "${STUB_EXIT:-0}"
EOF
}

# P12 CLI fixture: the lock script runs the installer beside it, so this tree holds a stub there.
P12CLI="$WORK/p12cli"
make_root "$P12CLI"
make_lock_stub "$P12CLI/tools/ci/codacy_opengrep_install.sh"
P12CLI_RAN="$P12CLI/tools/ci/codacy_opengrep_install.sh.ran"

# P12d: the CLI needs exactly one root argument; none is a usage error and nothing runs.
P12D_RC=0
(CDPATH='' cd -- "$P12CLI" && python3 -I -B tools/ci/codacy_opengrep_lock.py install >p12d.out 2>&1) || P12D_RC=$?
[ "$P12D_RC" -eq 2 ] || fail P12d "missing root: exit $P12D_RC, want 2: $(cat "$P12CLI/p12d.out")"
grep -Fq 'usage:' "$P12CLI/p12d.out" || fail P12d "missing root: no usage message: $(cat "$P12CLI/p12d.out")"
[ ! -e "$P12CLI_RAN" ] || fail P12d "installer ran without a root argument"
printf 'ok   P12d the CLI refuses a missing root with a usage error\n'

# P12e: an installer that exceeds its configured deadline exits with timeout(1)'s status.
P12E_RC=0
(CDPATH='' cd -- "$P12CLI" && STUB_SLEEP=5 CODACY_OPENGREP_LOCK_COMMAND_DEADLINE_S=1 \
  python3 -I -B tools/ci/codacy_opengrep_lock.py install "$P12CLI") \
  >"$P12CLI/p12e.out" 2>&1 || P12E_RC=$?
[ "$P12E_RC" -eq 124 ] || fail P12e "exit $P12E_RC, want 124: $(cat "$P12CLI/p12e.out")"
grep -Fq 'did not finish within 1 s' "$P12CLI/p12e.out" ||
  fail P12e "missing deadline diagnostic, want 'did not finish within 1 s': $(cat "$P12CLI/p12e.out")"
printf 'ok   P12e an installer past its deadline exits 124 and names the deadline\n'

# P12f: zero and non-numeric command deadlines are rejected before the installer runs.
for P12F_BAD in 0 abc; do
  rm -f "$P12CLI_RAN"
  P12F_RC=0
  (CDPATH='' cd -- "$P12CLI" && CODACY_OPENGREP_LOCK_COMMAND_DEADLINE_S="$P12F_BAD" \
    python3 -I -B tools/ci/codacy_opengrep_lock.py install "$P12CLI") \
    >"$P12CLI/p12f.out" 2>&1 || P12F_RC=$?
  [ "$P12F_RC" -ne 0 ] || fail P12f "deadline $P12F_BAD: got $P12F_RC, want non-zero: $(cat "$P12CLI/p12f.out")"
  grep -Fq 'CODACY_OPENGREP_LOCK_COMMAND_DEADLINE_S must be positive' "$P12CLI/p12f.out" ||
    fail P12f "deadline $P12F_BAD: missing named validation error: $(cat "$P12CLI/p12f.out")"
  [ ! -e "$P12CLI_RAN" ] || fail P12f "deadline $P12F_BAD: installer ran despite the invalid deadline"
done
printf 'ok   P12f an invalid command deadline is refused by name\n'

# P12g: an installer that finishes within its deadline keeps its own exit status (7).
rm -f "$P12CLI_RAN"
P12G_RC=0
(CDPATH='' cd -- "$P12CLI" && STUB_EXIT=7 CODACY_OPENGREP_LOCK_COMMAND_DEADLINE_S=5 \
  python3 -I -B tools/ci/codacy_opengrep_lock.py install "$P12CLI") \
  >"$P12CLI/p12g.out" 2>&1 || P12G_RC=$?
[ "$P12G_RC" -eq 7 ] || fail P12g "exit $P12G_RC, want 7: $(cat "$P12CLI/p12g.out")"
printf 'ok   P12g an installer inside its deadline keeps its status\n'

# P12h: exit status 0 passes through; the installer got ROOT and the lock-held flag.
rm -f "$P12CLI_RAN"
P12H_RC=0
(CDPATH='' cd -- "$P12CLI" && python3 -I -B tools/ci/codacy_opengrep_lock.py install "$P12CLI") \
  >"$P12CLI/p12h.out" 2>&1 || P12H_RC=$?
[ "$P12H_RC" -eq 0 ] || fail P12h "exit $P12H_RC, want 0: $(cat "$P12CLI/p12h.out")"
[ "$(cat "$P12CLI_RAN")" = "1|$P12CLI" ] || fail P12h "installer saw '$(cat "$P12CLI_RAN")', want '1|$P12CLI'"
printf 'ok   P12h an installer exiting 0 passes through with ROOT and the lock-held flag\n'

# P12i: negative case. An extra argument, or the old argument-vector form, is a usage error (exit 2)
# and runs nothing, so no caller-supplied argument tail reaches a subprocess.
# p12i_refuse ARG...: run the CLI with ARG... in the CLI fixture; it must exit 2 with a usage message
# and run no program.
p12i_refuse() {
  rm -f "$P12CLI_RAN" "$P12CLI/p12i.ran"
  p12i_rc=0
  (CDPATH='' cd -- "$P12CLI" && python3 -I -B tools/ci/codacy_opengrep_lock.py "$@") \
    >"$P12CLI/p12i.out" 2>&1 || p12i_rc=$?
  [ "$p12i_rc" -eq 2 ] || fail P12i "'$*': exit $p12i_rc, want 2: $(cat "$P12CLI/p12i.out")"
  grep -Fq 'usage:' "$P12CLI/p12i.out" || fail P12i "'$*': no usage message: $(cat "$P12CLI/p12i.out")"
  [ ! -e "$P12CLI_RAN" ] && [ ! -e "$P12CLI/p12i.ran" ] || fail P12i "'$*': a program ran"
}
p12i_refuse install "$P12CLI" extra
p12i_refuse exclusive -- touch p12i.ran
printf 'ok   P12i an extra argument exits 2 with usage and runs no argument tail\n'

# P12j: lock contention past the lock deadline exits 1 and runs nothing.
rm -f "$P12CLI_RAN"
p12_holder "$P12CLI" "$P12CLI/holder.stamps" &
P12J_HOLDER=$!
P12_WAIT=0
while [ ! -f "$P12CLI/holder.ready" ] && [ "$P12_WAIT" -lt 10 ]; do sleep 1; P12_WAIT=$((P12_WAIT + 1)); done
[ -f "$P12CLI/holder.ready" ] || fail P12j "shared lock holder did not start"
P12J_RC=0
(CDPATH='' cd -- "$P12CLI" && CODACY_OPENGREP_LOCK_DEADLINE_S=1 \
  python3 -I -B tools/ci/codacy_opengrep_lock.py install "$P12CLI") \
  >"$P12CLI/p12j.out" 2>&1 || P12J_RC=$?
wait "$P12J_HOLDER" || fail P12j "shared lock holder failed"
[ "$P12J_RC" -eq 1 ] || fail P12j "exit $P12J_RC, want 1: $(cat "$P12CLI/p12j.out")"
grep -Fq "$P12CLI/.cache/codacy_opengrep.lock" "$P12CLI/p12j.out" ||
  fail P12j "lock expiry omitted its path: $(cat "$P12CLI/p12j.out")"
[ ! -e "$P12CLI_RAN" ] || fail P12j "installer ran without the lock"
printf 'ok   P12j lock contention past the lock deadline exits 1 and runs nothing\n'

printf 'codacy-opengrep install: all planted cases passed\n'
