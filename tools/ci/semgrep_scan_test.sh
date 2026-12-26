#!/bin/sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Planted cases for semgrep_scan.py: a minimal repository with one rule, one fixture and one
# Go file, unchanged and with one defect planted at a time. A stub stands in for docker, so no
# image is pulled; it logs every call, and a defect in the rules, the fixtures or the image
# reference must be refused before the stub runs. Invalid --docker and --root values are refused
# before the stub runs too. The same stub stands in for a local Semgrep binary (--semgrep). Last:
# the pinned image comes from tools/ci/tool-versions.env and the scan is wired into Makefile,
# lefthook, CI, Renovate and the lane brief requirements.
#
#   tools/ci/semgrep_scan_test.sh
#
# Exit status: 0 every case behaved as recorded, 1 otherwise. Needs python3, git and jq.
# Wiring cases need a PyYAML-capable python. ensure_pyyaml_python (test_lib.sh) takes an explicit
# PYTHON_BIN, then host python3 if it imports yaml, else .cache/pyyaml-venv built by
# tools/ci/pyyaml_venv.sh (needs the package index).
set -eu

HERE="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=tools/ci/test_lib.sh
# shellcheck disable=SC1091 # shellcheck without -x does not follow this local helper.
. "$HERE/test_lib.sh"
PY3="$(abs_command python3)" || PY3=""
if [ -z "$PY3" ]; then
  printf 'semgrep_scan_test: python3 not on PATH\n' >&2
  exit 1
fi
PY3="$("$PY3" -I -c 'import sys; print(sys.executable)')"
export PY3
ensure_pyyaml_python
SCAN="$HERE/semgrep_scan.py"
ROOT="${SEMGREP_WIRING_ROOT:-$(cd "$HERE/../.." && pwd)}"
unset SEMGREP_WIRING_ROOT
WORK="$(mktemp -d)"
# The physical path: the temporary directory of macOS is behind a symlink, and the scan prints
# resolved paths. A separate step, so a failed mktemp ends the test before the trap is set.
WORK="$(cd "$WORK" && pwd -P)"
trap 'rm -rf "$WORK"' EXIT
# Refuse accidental host Docker execution while cases select their own stubs.
export WORK
# The caller's Git-local variables (git rev-parse --local-env-vars: GIT_DIR, GIT_INDEX_FILE,
# which a pre-commit hook sets, and the rest) would send git init and git add of the fixture
# repositories to the caller's repository. They are dropped for the whole test; the
# inherited-variable case sets its own for its run only. GIT_INDEX_FILE names a decoy first:
# the case "test setup ignores the caller's Git index" fails if a fixture writes to it.
export GIT_INDEX_FILE="$WORK/caller-index"
git_local_vars="$(env -i PATH="$PATH" git rev-parse --local-env-vars)"
while IFS= read -r git_local_var; do
  if [ -n "$git_local_var" ]; then
    unset "$git_local_var"
  fi
done <<EOF
$git_local_vars
EOF
mkdir -p "$WORK/refuse-docker"
cat > "$WORK/refuse-docker/docker" <<'EOF'
#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$WORK/refused-docker.log"
exit 97
EOF
chmod +x "$WORK/refuse-docker/docker"
PATH="$WORK/refuse-docker:$PATH"
export PATH
mkdir -p "$WORK/xdg-empty"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 XDG_CONFIG_HOME="$WORK/xdg-empty"
mkdir -p "$WORK/python-bin"
ln -s "$PY3" "$WORK/python-bin/python3"
PATH="$WORK/python-bin:$PATH"
export PATH
PATH="$WORK/refuse-docker:$PATH"
export PATH
REAL_GIT="$(abs_command git)"
export REAL_GIT
SED_HELPER="$WORK/sed-file"
cat > "$SED_HELPER" <<'EOF'
#!/bin/sh
set -eu
# Apply a portable sed expression through a same-directory temporary file.
sed_file() {
  sed "$1" "$2" > "$2.lane-tmp"
  mv "$2.lane-tmp" "$2"
}
sed_file "$@"
EOF
chmod +x "$SED_HELPER"
export SED_HELPER

# read_semgrep_image FILE: print the SEMGREP_IMAGE value from FILE without sourcing shell text.
read_semgrep_image() {
  if [ ! -f "$1" ] || [ ! -r "$1" ]; then
    printf 'FAIL %s: not readable\n' "$1" >&2
    exit 1
  fi
  grep_rc=0
  pin_line="$(grep '^SEMGREP_IMAGE=' "$1")" || grep_rc=$?
  case "$grep_rc" in
    0) ;;
    1)
      printf 'FAIL %s: missing unique SEMGREP_IMAGE= line\n' "$1" >&2
      exit 1
      ;;
    *)
      printf 'FAIL %s: grep exited %s\n' "$1" "$grep_rc" >&2
      exit 1
      ;;
  esac
  case "$pin_line" in
    ''|*'
'*)
      printf 'FAIL %s: missing unique SEMGREP_IMAGE= line\n' "$1" >&2
      exit 1
      ;;
  esac
  pin_value="${pin_line#SEMGREP_IMAGE=}"
  if [ -z "$pin_value" ]; then
    printf 'FAIL %s: empty SEMGREP_IMAGE= line\n' "$1" >&2
    exit 1
  fi
  printf '%s\n' "$pin_value"
}

IMAGE="$(read_semgrep_image "$ROOT/tools/ci/tool-versions.env")"

grep -v '^SEMGREP_IMAGE=' "$ROOT/tools/ci/tool-versions.env" > "$WORK/no-semgrep-image.env"
missing_rc=0
missing_out="$(read_semgrep_image "$WORK/no-semgrep-image.env" 2>&1)" || missing_rc=$?
check_case "missing SEMGREP_IMAGE in tool-versions.env" 1 "$missing_rc" "FAIL " "$missing_out" "output lacks"
echo "ok   missing SEMGREP_IMAGE in tool-versions.env"

nonexistent_rc=0
nonexistent_out="$(read_semgrep_image "$WORK/does-not-exist.env" 2>&1)" || nonexistent_rc=$?
check_case "nonexistent tool-versions.env" 1 "$nonexistent_rc" "not readable" "$nonexistent_out" "output lacks"
echo "ok   nonexistent tool-versions.env"

sed '/^SEMGREP_IMAGE=/p' "$ROOT/tools/ci/tool-versions.env" > "$WORK/dup-semgrep-image.env"
dup_rc=0
dup_out="$(read_semgrep_image "$WORK/dup-semgrep-image.env" 2>&1)" || dup_rc=$?
check_case "duplicate SEMGREP_IMAGE in tool-versions.env" 1 "$dup_rc" "missing unique" "$dup_out" "output lacks"
echo "ok   duplicate SEMGREP_IMAGE in tool-versions.env"

sed 's/^SEMGREP_IMAGE=.*/SEMGREP_IMAGE=/' "$ROOT/tools/ci/tool-versions.env" > "$WORK/empty-semgrep-image.env"
empty_rc=0
empty_out="$(read_semgrep_image "$WORK/empty-semgrep-image.env" 2>&1)" || empty_rc=$?
check_case "empty SEMGREP_IMAGE in tool-versions.env" 1 "$empty_rc" "empty" "$empty_out" "output lacks"
echo "ok   empty SEMGREP_IMAGE in tool-versions.env"

# The stub answers like Semgrep: STUB_MODE picks the answer, STUB_LOG records each call.
STUB="$WORK/docker"
cat > "$STUB" <<'EOF'
#!/bin/sh
set -eu
echo "$*" >> "$STUB_LOG"
if [ -n "${STUB_PWD_LOG:-}" ]; then
  pwd -P >> "$STUB_PWD_LOG"
fi
# Called as a native binary (no docker "run"): Semgrep state must sit in the scan's temporary
# directory, as it would fail on a read-only home.
if [ "$1" != run ]; then
  # check_state_var NAME VALUE: check that VALUE matches */semgrep-state-*, or print an error and exit 3.
  check_state_var() {
    case "$2" in
      */semgrep-state-*) ;;
      *) echo "$1 is outside semgrep-state directory"; exit 3 ;;
    esac
  }
  check_state_var XDG_CONFIG_HOME "${XDG_CONFIG_HOME:-}"
  check_state_var SEMGREP_SETTINGS_FILE "${SEMGREP_SETTINGS_FILE:-}"
  check_state_var SEMGREP_LOG_FILE "${SEMGREP_LOG_FILE:-}"
  check_state_var SEMGREP_VERSION_CACHE_PATH "${SEMGREP_VERSION_CACHE_PATH:-}"
  python3 -I -c 'import os, sys
allowed = {"SEMGREP_SETTINGS_FILE", "SEMGREP_LOG_FILE", "SEMGREP_VERSION_CACHE_PATH"}
extra = sorted(k for k in os.environ if k.startswith("SEMGREP_") and k not in allowed)
if extra:
    sys.stderr.write("unexpected SEMGREP_ variables: " + ", ".join(extra) + "\n")
    sys.exit(3)
'
fi
if [ "$1" = --version ]; then echo "semgrep stub"; echo "9.9.9"; exit 0; fi
for arg in "$@"; do
  if [ "$arg" = "--test" ]; then
    case "$STUB_MODE" in
      fixture-fails) echo "1 test failed"; exit 1 ;;
      edits-rules-in-test) printf '# edited\n' >> "$STUB_LIVE_ROOT/.semgrep.yml" ;;
      edits-fixture-in-test) printf '# edited\n' >> "$STUB_LIVE_ROOT/tools/ci/semgrep/testdata/demo-rule.go" ;;
      adds-fixture-in-test) printf '%s\n' '//go:build semgrep_fixture' > "$STUB_LIVE_ROOT/tools/ci/semgrep/testdata/late-rule.go" ;;
    esac
    echo "All tests passed"
    exit 0
  fi
done
# Drop every argument up to "--"; what is left are the files to scan.
stub_snapshot="."
while [ "$#" -gt 0 ] && [ "$1" != "--" ]; do
  if [ "$1" = "--volume" ] && [ "$#" -ge 2 ]; then
    stub_snapshot="${2%:/src:ro}"
  fi
  shift
done
shift
case "$STUB_MODE" in
  clean | edits-rules-in-test | edits-fixture-in-test | adds-fixture-in-test)
    jq -n '{results: [], errors: [], paths: {scanned: $ARGS.positional}}' --args "$@"
    ;;
  adds-file)
    printf 'package main\n' > "$STUB_LIVE_ROOT/added.go"
    jq -n '{results: [], errors: [], paths: {scanned: $ARGS.positional}}' --args "$@"
    ;;
  rewrites-file)
    printf 'package main\n\nfunc main() { println("mutated") }\n' > "$STUB_LIVE_ROOT/main.go"
    jq -n '{results: [], errors: [], paths: {scanned: $ARGS.positional}}' --args "$@"
    ;;
  swap-restore)
    original="$STUB_LOG.original"
    cp "$STUB_LIVE_ROOT/main.go" "$original"
    printf 'package main\n\nfunc main() { println("mutated") }\n' > "$STUB_LIVE_ROOT/main.go"
    same=0
    cmp -s main.go "$original" || same=$?
    cp "$original" "$STUB_LIVE_ROOT/main.go"
    if [ "$same" -ne 0 ]; then
      echo 'scan saw the temporary live rewrite' >&2
      exit 3
    fi
    jq -n '{results: [], errors: [], paths: {scanned: $ARGS.positional}}' --args "$@"
    ;;
  finding) jq -n '{results: [{path: "main.go", start: {line: 1}, check_id: "demo-rule",
                   extra: {message: "planted"}}], errors: [], paths: {scanned: $ARGS.positional}}' --args "$@" ;;
  finding-py-which)
    has_py_target=no
    for scanned_arg in "$@"; do
      if [ "$scanned_arg" = script.py ]; then has_py_target=yes; fi
    done
    if [ "$has_py_target" != yes ] || [ ! -f "$stub_snapshot/script.py" ] || ! grep -q 'shutil\.which' "$stub_snapshot/script.py"; then
      echo "expected script.py with shutil.which in snapshot" >&2
      exit 3
    fi
    jq -n '{results: [{path: "script.py", start: {line: 1}, check_id: "py-rule",
      extra: {message: "planted python"}}], errors: [], paths: {scanned: $ARGS.positional}}' --args "$@"
    ;;
  finding-ansi-long)
    long_msg="$(python3 -I -c 'import sys; sys.stdout.write("\x1b[31m" + "x" * 995)')"
    jq -n --arg msg "$long_msg" '{results: [{path: "main.go", start: {line: 1}, check_id: "demo-rule",
      extra: {message: $msg}}], errors: [], paths: {scanned: $ARGS.positional}}' --args "$@"
    ;;
  skipped) jq -n '{results: [], errors: [], paths: {scanned: []}}' ;;
  no-json) echo "not a report" ;;
  exit-2) jq -n '{results: [], errors: [], paths: {scanned: $ARGS.positional}}' --args "$@"; exit 2 ;;
  results-false) jq -n '{results: false, errors: [], paths: {scanned: $ARGS.positional}}' --args "$@" ;;
  errors-object) jq -n '{results: [], errors: {}, paths: {scanned: $ARGS.positional}}' --args "$@" ;;
esac
EOF
chmod +x "$STUB"

RULES='rules:
  - id: demo-rule
    languages: [go]
    severity: ERROR
    message: planted
    pattern: panic(...)
'
FIXTURE='//go:build semgrep_fixture

package fixture

func f() {
	// ruleid: demo-rule
	panic("x")
	// ok: demo-rule
	println("x")
}
'

PY_RULE='  - id: py-rule
    languages: [python]
    severity: ERROR
    message: planted python
    pattern: eval(...)
'
PY_FIXTURE='# semgrep_fixture: parsed by Semgrep only, never imported or run
"""Fixture for py-rule."""

def sample(code):
    # ruleid: py-rule
    eval(code)
    # ok: py-rule
    len(code)
'

# fresh DIR: a clean repository the scan accepts.
fresh() {
  rm -rf "$1"
  mkdir -p "$1/tools/ci/semgrep/testdata"
  printf '%s' "$RULES" > "$1/.semgrep.yml"
  printf '%s' "$FIXTURE" > "$1/tools/ci/semgrep/testdata/demo-rule.go"
  printf 'package main\n\nfunc main() {}\n' > "$1/main.go"
  mkdir -p "$1/tools/ci"
  printf 'SEMGREP_IMAGE=%s\n' "$IMAGE" > "$1/tools/ci/tool-versions.env"
  git -C "$1" init --quiet
  git -C "$1" add -A
}

# fresh_go_and_py DIR: add the Python rule, fixture and target to a fresh Go repository.
fresh_go_and_py() {
  fresh "$1"
  printf '%s' "$PY_RULE" >> "$1/.semgrep.yml"
  printf '%s' "$PY_FIXTURE" > "$1/tools/ci/semgrep/testdata/py-rule.py"
  printf '"""Tracked Python target."""\n' > "$1/script.py"
  git -C "$1" add -A
}

fresh "$WORK/git-setup"
if [ -e "$WORK/caller-index" ] || [ ! -f "$WORK/git-setup/.git/index" ]; then
  echo "FAIL test setup ignores the caller's Git index: git add used GIT_INDEX_FILE" >&2
  exit 1
fi
echo "ok   test setup ignores the caller's Git index"

accepted=0
refused=0

# assert_scanned_set CASE_NAME TARGET...: check that $WORK/calls holds exactly one scan call and
# that its targets after "--" equal the sorted TARGET arguments (nothing else, fixture absent).
assert_scanned_set() {
  set_case="$1"
  shift
  want_set="$(printf '%s\n' "$@" | LC_ALL=C sort)"
  got_set="$(awk '
    index($0, " -- ") {
      scans++
      rest = substr($0, index($0, " -- ") + 4)
      n = split(rest, items, " ")
      for (i = 1; i <= n; i++) {
        if (items[i] != "") print items[i]
      }
    }
    END {
      if (scans != 1) {
        printf "SCAN_CALL_COUNT=%d\n", scans + 0
      }
    }
  ' "$WORK/calls" | LC_ALL=C sort)"
  if [ "$got_set" != "$want_set" ]; then
    printf 'FAIL %s: scanned set %s, want %s\n' "$set_case" "$got_set" "$want_set" >&2
    exit 1
  fi
}

# expect WANT NAME MODE CALLED NEEDLE [SH EDIT]: after EDIT runs in a fresh repository, the scan
# must exit WANT, print NEEDLE, and call the stub (CALLED yes) or never call it (CALLED no).
# Settings such as NATIVE are written before the call (NATIVE=x expect ...). bash 3.2 as sh (macOS)
# keeps them set after a function returns, so expect ends them itself and no case inherits them.
expect() {
  want="$1" name="$2" mode="$3" called="$4" needle="$5" edit="${6:-:}"
  image="${IMAGE_OVERRIDE:-$IMAGE}" docker_arg="${DOCKER_OVERRIDE-$STUB}"
  root="$WORK/root"
  scan_root="${ROOT_OVERRIDE:-$root}"
  "${FRESH_FN:-fresh}" "$root"
  (cd "$root" && sh -c "$edit")
  : > "$WORK/calls"
  got=0
  if [ -n "${NATIVE:-}" ]; then
    out="$(cd "${CALLER_DIR:-${NATIVE_CWD:-$PWD}}" && run_bounded 30 env \
      PATH="${EXPECT_PATH:-$PATH}" XDG_CONFIG_HOME="$XDG_CONFIG_HOME" \
      STUB_MODE="$mode" STUB_LOG="$WORK/calls" STUB_LIVE_ROOT="$root" \
      "$PY3" -I "$SCAN" --root "$scan_root" --semgrep "$NATIVE" 2>&1)" || got=$?
  else
    out="$(cd "${CALLER_DIR:-$PWD}" && run_bounded 30 env \
      PATH="${EXPECT_PATH:-$PATH}" XDG_CONFIG_HOME="$XDG_CONFIG_HOME" \
      STUB_MODE="$mode" STUB_LOG="$WORK/calls" STUB_LIVE_ROOT="$root" \
      "$PY3" -I "$SCAN" --root "$scan_root" --docker "$docker_arg" --image "$image" 2>&1)" || got=$?
  fi
  check_case "$name" "$want" "$got" "$needle" "$out" "output lacks"
  if [ "$called" = no ] && [ -s "$WORK/calls" ]; then
    printf 'FAIL %s: refused only after running docker\n' "$name" >&2
    exit 1
  fi
  if [ "$called" = yes ] && [ ! -s "$WORK/calls" ]; then
    printf 'FAIL %s: docker never ran\n' "$name" >&2
    exit 1
  fi
  if [ "$want" -eq 0 ]; then accepted=$((accepted + 1)); else refused=$((refused + 1)); fi
  unset CALLER_DIR DOCKER_OVERRIDE EXPECT_PATH FRESH_FN IMAGE_OVERRIDE NATIVE NATIVE_CWD ROOT_OVERRIDE
  XDG_CONFIG_HOME="$WORK/xdg-empty"
  echo "ok   $name"
}

FX=tools/ci/semgrep/testdata

regression_failed=0
# Report every planted regression even when replayed against the old scanner.
check_regression() {
  if (check_case "$@"); then
    if [ "$2" -eq 0 ]; then accepted=$((accepted + 1)); else refused=$((refused + 1)); fi
    echo "ok   $1"
  else
    regression_failed=1
  fi
}

root="$WORK/regressions"
fresh "$root"
fingerprint="$(python3 -I - "$root" <<'PY'
import hashlib
from pathlib import Path
import sys

root = Path(sys.argv[1])
manifest = b"".join(
    name.encode() + b"\0" + hashlib.sha256((root / name).read_bytes()).digest()  # Binary manifest.
    for name in (".semgrep.yml", "main.go", "tools/ci/semgrep/testdata/demo-rule.go")
)
print(hashlib.sha256(manifest).hexdigest()[:12])
PY
)"
got=0
out="$(run_bounded 30 env STUB_MODE=swap-restore STUB_LOG="$WORK/swap" STUB_LIVE_ROOT="$root" \
  python3 -I "$SCAN" --root "$root" --semgrep "$STUB" 2>&1)" || got=$?
check_regression "snapshot survives a temporary rewrite of the live target" 0 "$got" \
  "Semgrep: 1 files scanned (snapshot sha256:$fingerprint), 0 findings" "$out"

got=0
out="$(run_bounded 30 env STUB_MODE=clean STUB_LOG="$WORK/late" python3 -I - "$SCAN" "$root" "$STUB" 2>&1 <<'PY'
from pathlib import Path
import runpy
import sys

scanner, root, stub = sys.argv[1:]
module = runpy.run_path(scanner)
original = module["changed_targets"]

def add_target(root, before):
    (Path(root) / "late.go").write_text("package main\n", encoding="utf-8")
    return original(root, before)

original.__globals__["changed_targets"] = add_target
sys.argv = [scanner, "--root", root, "--semgrep", stub]
sys.exit(module["main"]())
PY
)" || got=$?
check_regression "target added during the final content check" 1 "$got" \
  "target set changed during the scan: 1 added, 0 removed: ['late.go']" "$out"

ln -s main.go "$root/symlink"
mkfifo "$root/fifo"
got=0
out="$(run_bounded 30 python3 -I - "$SCAN" "$root" 2>&1 <<'PY'
import os
from pathlib import Path
import runpy
import sys
from unittest.mock import patch

module = runpy.run_path(sys.argv[1])
root = Path(sys.argv[2])
del os.O_NONBLOCK, os.O_NOFOLLOW
read_bytes = module["read_bounded_bytes"]
if read_bytes(root / "main.go", 1024) != (root / "main.go").read_bytes():
    raise AssertionError("regular file bytes differ")
for name in ("symlink", "fifo", "tools"):
    try:
        read_bytes(root / name, 1024)
    except module["BoundedReadError"] as err:
        if "not a regular file" not in str(err):
            raise
    else:
        raise AssertionError(f"{name} was accepted")

original_open = os.open
replacement = root / "replacement"
replacement.write_bytes(b"replacement")

def replace_then_open(path, flags):
    replacement.replace(path)
    return original_open(path, flags)

with patch.object(os, "open", replace_then_open):
    try:
        read_bytes(root / "main.go", 1024)
    except module["BoundedReadError"] as err:
        if "file changed before open" not in str(err):
            raise
    else:
        raise AssertionError("a swapped file was accepted")
print("regular file read; symlink, FIFO, directory and replacement refused")
PY
)" || got=$?
check_regression "bounded open without O_NONBLOCK and O_NOFOLLOW" 0 "$got" \
  "regular file read; symlink, FIFO, directory and replacement refused" "$out"

# Without O_NOFOLLOW the lstat check runs before the open; a FIFO swapped in between must
# be refused by fstat after a non-blocking open, not block the open for want of a writer.
got=0
out="$(run_bounded 20 python3 -I - "$SCAN" "$root" 2>&1 <<'PY'
import os
from pathlib import Path
import runpy
import sys
from unittest.mock import patch

module = runpy.run_path(sys.argv[1])
if not hasattr(os, "O_NONBLOCK"):
    print("skip: no O_NONBLOCK here")
    print("FIFO swapped in after lstat refused without blocking")
    sys.exit(0)
del os.O_NOFOLLOW
target = Path(sys.argv[2], "swap.txt")
target.write_bytes(b"regular\n")
original_open = os.open


def fifo_then_open(path, flags):
    os.unlink(target)
    os.mkfifo(target)
    return original_open(path, flags)


with patch.object(os, "open", fifo_then_open):
    try:
        module["read_bounded_bytes"](target, 1024)
    except module["BoundedReadError"] as err:
        if "not a regular file" not in str(err):
            raise
    else:
        raise AssertionError("a FIFO swapped in after lstat was accepted")
os.unlink(target)
print("FIFO swapped in after lstat refused without blocking")
PY
)" || got=$?
check_regression "bounded open without O_NOFOLLOW keeps O_NONBLOCK for a swapped-in FIFO" 0 "$got" \
  "FIFO swapped in after lstat refused without blocking" "$out"

mkdir "$WORK/git-stub"
cat > "$WORK/git-stub/git" <<'EOF'
#!/bin/sh
exec "$PY3" -I - "$@" <<'PY'
import os
import sys

mode = os.environ["GIT_STUB_MODE"]
if sys.argv[1:] == ["rev-parse", "--local-env-vars"]:
    os.execv(os.environ["REAL_GIT"], [os.environ["REAL_GIT"], *sys.argv[1:]])
if mode == "raw-records":
    sys.stdout.buffer.write(b"main.go\0" * 16641)
else:
    warning = {
        "warning": b"warning: unreadable directory\x1b[31m\n",
        "loud": b"warning: large stderr " + b"x" * (1024 * 1024 - 22),
        "stderr-cap": b"x" * (2 * 1024 * 1024 + 1),
    }
    sys.stderr.buffer.write(warning[mode]); sys.stderr.buffer.flush()  # Flush before stdout.
    sys.stdout.buffer.write(b"main.go\0")
PY
EOF
chmod +x "$WORK/git-stub/git"
for git_mode in warning loud stderr-cap raw-records; do
  got=0
  out="$(run_bounded 30 env PATH="$WORK/git-stub:$PATH" GIT_STUB_MODE="$git_mode" \
    STUB_MODE=clean STUB_LOG="$WORK/git-calls" \
    python3 -I "$SCAN" --root "$root" --semgrep "$STUB" 2>&1)" || got=$?
  case "$git_mode" in
    warning)
      check_regression "Git warning with exit zero" 1 "$got" \
        'git ls-files failed (exit 0): warning: unreadable directory\x1b[31m\n' "$out" ;;
    loud)
      check_regression "Git writes 1 MiB to stderr before stdout" 1 "$got" \
        "git ls-files failed (exit 0): warning: large stderr " "$out"
      check_regression "Git stderr excerpt truncated" 1 "$got" '... [truncated]' "$out" ;;
    stderr-cap)
      check_regression "Git stderr above the byte cap" 1 "$got" \
        'git ls-files failed: stderr exceeds 2097152 bytes' "$out" ;;
    raw-records)
      check_regression "Git listing above the raw record bound" 1 "$got" \
        'git ls-files exceeded the raw listing bound of 16640 records' "$out" ;;
  esac
done

mkdir "$WORK/git-hang-stub"
cat > "$WORK/git-hang-stub/git" <<'EOF'
#!/bin/sh
if [ "$1" = rev-parse ]; then exec "$REAL_GIT" "$@"; fi
printf 'main.go\0'
sleep 25 &
exit 0
EOF
chmod +x "$WORK/git-hang-stub/git"
got=0
out="$(run_bounded 60 env PATH="$WORK/git-hang-stub:$PATH" python3 -I - "$SCAN" "$root" 2>&1 <<'PY'
from pathlib import Path
import runpy
import sys
import time

scanner, root = sys.argv[1:]
module = runpy.run_path(scanner)
targets_fn = module["targets"]
targets_fn.__globals__["TIMEOUT_SECONDS"] = 2
started = time.monotonic()  # Measure wall-clock deadline.
try:
    targets_fn(Path(root))
except module["ScanError"] as err:
    elapsed = time.monotonic() - started
    if elapsed >= 10:
        print(f"targets took {elapsed:.2f}s, expected under 10s", file=sys.stderr)
        sys.exit(3)
    sys.exit(str(err))
sys.exit(2)
PY
)" || got=$?
check_regression "Git child holding stdout is killed at the deadline" 1 "$got" \
  "timed out" "$out"

# finish_git_listing alone (no listing timer): the leader has exited, a descendant keeps
# stderr open, and the deadline is 1 s away; the group must be stopped before the timeout.
got=0
out="$(run_bounded 30 python3 -I - "$SCAN" 2>&1 <<'PY'
import os
import runpy
import subprocess
import sys
import threading
import time

module = runpy.run_path(sys.argv[1])
proc = subprocess.Popen(  # noqa: S603 -- fixed argv, no shell input
    ["sh", "-c", 'sleep 25 >/dev/null & echo "$!"'],
    stdout=subprocess.PIPE,
    stderr=subprocess.PIPE,
    start_new_session=True,
)
holder = int(proc.stdout.readline())
proc.wait(timeout=5)
excerpt, failures = bytearray(), []
# One expression: func_headers_check.py reads a bare call such as name() at the start of a line
# as a shell function definition, heredoc bodies included.
(reader := threading.Thread(
    target=module["drain_git_stderr"], args=(proc, excerpt, failures), daemon=True
)).start()


def gone(pid):
    """Report whether pid has exited (a zombie waiting for its reaper counts)."""
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return True
    try:
        with open(f"/proc/{pid}/stat", encoding="ascii") as stat:
            return stat.read().rsplit(") ", 1)[1].startswith("Z")
    except OSError:
        return False


try:
    module["finish_git_listing"](proc, reader, time.monotonic() + 1)
except module["ScanError"] as err:
    print(err)
else:
    os.kill(holder, 9)
    sys.exit("finish_git_listing returned while a descendant held stderr")
for _ in range(50):
    if gone(holder):
        print("stderr holder stopped")
        sys.exit(0)
    time.sleep(0.1)
os.kill(holder, 9)
sys.exit(f"descendant {holder} holding stderr outlived the listing timeout")
PY
)" || got=$?
check_regression "Git descendant holding stderr is stopped at the deadline" 0 "$got" \
  "stderr holder stopped" "$out"

# macOS answers EPERM, not ESRCH, for a process group of exited, unreaped processes. The planted
# os.killpg does the same on every host: such a group counts as stopped, while a refusal for a
# running process is raised.
got=0
out="$(run_bounded 30 python3 -I - "$HERE" 2>&1 <<'PY'
import os
import subprocess
import sys

sys.path.insert(0, sys.argv[1])
import run_bounded

real_killpg = os.killpg


def killpg(pgid, signum):
    """Refuse a group whose leader has exited and still waits for its reaper, as macOS does."""
    try:
        exited = os.waitid(os.P_PID, pgid, os.WEXITED | os.WNOWAIT | os.WNOHANG)
    except ChildProcessError:
        exited = None
    if exited is not None:
        raise PermissionError(1, "Operation not permitted")
    real_killpg(pgid, signum)


def refuse(_pgid, _signum):
    """Refuse every signal, as for a process of another user."""
    raise PermissionError(1, "Operation not permitted")


ended = subprocess.Popen(["true"], start_new_session=True)  # noqa: S603, S607 -- fixed argv
os.waitid(os.P_PID, ended.pid, os.WEXITED | os.WNOWAIT)
os.killpg = killpg
run_bounded.stop(ended, 9)
if ended.returncode != 0:
    sys.exit(f"exited leader not reaped: {ended.returncode}")
print("exited group counts as stopped")
running = subprocess.Popen(["sleep", "25"], start_new_session=True)  # noqa: S603, S607 -- fixed argv
os.killpg = refuse
try:
    run_bounded.stop(running, 9)
except PermissionError:
    print("refusal for a running process raised")
else:
    sys.exit("a refused signal to a running process was hidden")
finally:
    real_killpg(running.pid, 9)
    running.wait(timeout=5)
PY
)" || got=$?
check_regression "exited process group that refuses the signal counts as stopped" 0 "$got" \
  "exited group counts as stopped" "$out"
check_regression "refused signal to a running process group is raised" 0 "$got" \
  "refusal for a running process raised" "$out"

# A batch the host refuses with E2BIG is split in two and retried, within the batch cap.
got=0
out="$(run_bounded 60 python3 -I - "$SCAN" 2>&1 <<'PY'
import json
import os
import runpy
import sys
import types

module = runpy.run_path(sys.argv[1])
argv_too_long, scan_error = module["ArgvTooLong"], module["ScanError"]
prefix_len = len(module["SCAN_PREFIX_ARGS"])
if os.uname().sysname == "Linux":
    true = module["which_absolute"]("true")
    try:
        module["run_semgrep"](true, ["x" * 200000], "/", dict(os.environ), timeout=10)
    except argv_too_long as err:
        print(f"one 200000-byte argument: {err}")
    else:
        sys.exit("a 200000-byte argument started")
else:
    print(f"skip the E2BIG launch: {os.uname().sysname} has other argv limits")


def fake(limit, ran):
    """Return a Semgrep stand-in that refuses batches over limit targets with ArgvTooLong."""

    def call(args, timeout):
        batch = args[prefix_len:]
        if timeout <= 0:
            raise AssertionError("launch without time left")
        if len(batch) > limit:
            raise argv_too_long("fake E2BIG")
        ran.append(batch)
        report = {"results": [], "errors": [], "paths": {"scanned": batch}}
        return types.SimpleNamespace(stdout=json.dumps(report), stderr="", returncode=0)

    call.prefix = ["semgrep"]
    return call


names = [f"t{i}.go" for i in range(7)]
ran = []
merged, rc = module["run_scan_batches"](fake(2, ran), names)
if merged["paths"]["scanned"] != names or rc != 0 or max(len(b) for b in ran) > 2:
    raise AssertionError(f"split scan: {merged['paths']['scanned']} rc {rc} batches {ran}")
print(f"7 targets in {len(ran)} batches of at most 2")
for limit, count, needle in ((0, 7, "E2BIG"), (1, 17, "targets exceed 16 scan batches")):
    ran = []
    try:
        module["run_scan_batches"](fake(limit, ran), [f"t{i}.go" for i in range(count)])
    except argv_too_long as err:
        sys.exit(f"limit {limit}: ArgvTooLong escaped: {err}")
    except scan_error as err:
        if needle not in str(err):
            sys.exit(f"limit {limit}: {err}")
        print(f"limit {limit}, {count} targets: {err}")
    else:
        sys.exit(f"limit {limit}: scan passed")
print("argv split cases passed")
PY
)" || got=$?
check_regression "batch refused with E2BIG is split within the batch cap" 0 "$got" \
  "argv split cases passed" "$out"

# Snapshot reads walk below the root and follow no symlink in any component.
got=0
out="$(run_bounded 30 python3 -I - "$SCAN" 2>&1 <<'PY'
import runpy
import sys
import tempfile
from pathlib import Path

module = runpy.run_path(sys.argv[1])
if not module.get("beneath_supported", lambda: True)():
    print("skip: os.open takes no dir_fd here")
    print("snapshot reads stay below the root")
    sys.exit(0)
with tempfile.TemporaryDirectory() as base:
    root, outside = Path(base, "root"), Path(base, "outside")
    (root / "real").mkdir(parents=True)
    outside.mkdir(parents=True)
    (outside / "a.go").write_bytes(b"outside")
    (root / "real" / "b.go").write_bytes(b"inside")
    (root / "sub").symlink_to(outside, target_is_directory=True)
    read = module["read_scan_input"]
    if read(root, "real/b.go") != b"inside":
        raise AssertionError("real/b.go bytes differ")
    for name in ("sub/a.go", "../outside/a.go", str(outside / "a.go"), "real//b.go", "./real/b.go"):
        try:
            got = read(root, name)
        except module["BoundedReadError"]:
            continue
        sys.exit(f"{name} read {got!r}")
print("snapshot reads stay below the root")
PY
)" || got=$?
check_regression "snapshot read refuses a parent symlink, .. and an absolute name" 0 "$got" \
  "snapshot reads stay below the root" "$out"

# A host whose os.open takes no dir_fd (or lacks O_DIRECTORY / O_NOFOLLOW) is refused before
# the first snapshot read, even with process groups: no read falls back to following a parent
# symlink.
beneath_root="$WORK/beneath-false-root"
fresh "$beneath_root"
got=0
out="$(run_bounded 30 python3 -I - "$HERE" "$beneath_root" 2>&1 <<'PY'
from pathlib import Path
import sys
import tempfile

sys.path.insert(0, sys.argv[1])
import run_bounded
import semgrep_scan

run_bounded.GROUP = True
semgrep_scan.beneath_supported = lambda: False
reads = []
semgrep_scan.read_bounded_bytes = lambda path, limit: reads.append(str(path)) or b""
semgrep_scan.read_beneath = lambda root, name, limit: reads.append(name) or b""
with tempfile.TemporaryDirectory() as snapshot:
    try:
        semgrep_scan.prepare_snapshot(Path(sys.argv[2]), Path(snapshot), None, None)
    except semgrep_scan.ScanError as err:
        if reads:
            sys.exit(f"read {reads[:3]} before the refusal")
        print(err)
        sys.exit(1)
sys.exit(f"snapshot prepared without dir_fd, reads {reads[:3]}")
PY
)" || got=$?
check_regression "a host without dir_fd is refused before any snapshot read" 1 "$got" \
  "dir_fd" "$out"

group_root="$WORK/group-false-root"
fresh "$group_root"
mkdir -p "$WORK/git-group-stub"
: > "$WORK/git-group-calls"
cat > "$WORK/git-group-stub/git" <<'EOF'
#!/bin/sh
printf '%s\n' "$*" >> "$GIT_GROUP_LOG"
exec "$REAL_GIT" "$@"
EOF
chmod +x "$WORK/git-group-stub/git"
got=0
out="$(run_bounded 30 env PATH="$WORK/git-group-stub:$PATH" \
  GIT_GROUP_LOG="$WORK/git-group-calls" \
  python3 -I - "$HERE" "$group_root" "$WORK/git-group-calls" 2>&1 <<'PY'
from pathlib import Path
import sys

sys.path.insert(0, sys.argv[1])
import run_bounded
import semgrep_scan

run_bounded.GROUP = False
try:
    semgrep_scan.list_git_targets(Path(sys.argv[2]))
except semgrep_scan.ScanError as err:
    if Path(sys.argv[3]).stat().st_size > 0:
        sys.exit("git stub ran despite run_bounded.GROUP=False")
    print(err)
    sys.exit(1)
sys.exit(0)
PY
)" || got=$?
check_regression "list_git_targets refuses run_bounded.GROUP=False before git starts" 1 "$got" \
  "run_bounded.GROUP" "$out"
check_case "list_git_targets GROUP=False states process groups" 1 "$got" \
  "process groups" "$out"

batch_root="$WORK/multi-batch-root"
fresh "$batch_root"
python3 -I - "$batch_root" <<'PY'
from pathlib import Path
import sys

root = Path(sys.argv[1])
nested = root / ("a" * 120) / ("b" * 120) / ("c" * 120) / ("d" * 120)
nested.mkdir(parents=True, exist_ok=True)
pad = "x" * 110
for idx in range(450):
    (nested / f"target-{idx:04d}-{pad}.go").write_text("package p\n", encoding="utf-8")
PY
: > "$WORK/batch-calls"
got=0
out="$(run_bounded 60 env STUB_MODE=clean STUB_LOG="$WORK/batch-calls" \
  STUB_LIVE_ROOT="$batch_root" \
  "$PY3" -I "$SCAN" --root "$batch_root" --semgrep "$STUB" 2>&1)" || got=$?
batch_verify_rc=0
batch_verify_out="$(run_bounded 30 python3 -I - "$batch_root" "$WORK/batch-calls" 2>&1 <<'PY'
import os
from pathlib import Path
import sys

root = Path(sys.argv[1])
calls = Path(sys.argv[2]).read_text(encoding="utf-8").splitlines()[:64]
budget = 30000 if os.name == "nt" else 262144
scan_lines = [line for line in calls if " -- " in line]
if len(scan_lines) < 2:
    sys.exit(f"expected at least 2 scan batches, got {len(scan_lines)}")
seen = []
for idx, line in enumerate(scan_lines):
    line_bytes = len(("semgrep " + line).encode("utf-8")) + 1
    if line_bytes > budget:
        sys.exit(f"batch {idx} used {line_bytes} argv bytes, above {budget}")
    _, _, rest = line.partition(" -- ")
    seen.extend(item for item in rest.split(" ") if item)
all_go = [p.relative_to(root).as_posix() for p in root.rglob("*.go")]
want = sorted(rel for rel in all_go if not rel.startswith("tools/ci/semgrep/testdata/"))
if len(seen) != len(set(seen)) or sorted(seen) != want:
    sys.exit(f"scanned targets mismatch: got {len(seen)} ({len(set(seen))} unique), want {len(want)}")
print(f"batched scan verified: {len(scan_lines)} batches, {len(seen)} targets")
PY
)" || batch_verify_rc=$?
if [ "$got" -eq 0 ] && [ "$batch_verify_rc" -ne 0 ]; then
  got="$batch_verify_rc"
fi
out="$out
$batch_verify_out"
check_regression "long nested targets split across bounded scan batches" 0 "$got" \
  "Semgrep: 451 files scanned (snapshot sha256:" "$out"
check_case "long nested targets batch verification" 0 "$got" \
  "batched scan verified:" "$out"

got=0
out="$(run_bounded 30 python3 -I - "$HERE" 2>&1 <<'PY'
import sys

sys.path.insert(0, sys.argv[1])
import semgrep_scan

semgrep_scan.ARGV_BUDGET_BYTES = 200
names = [f"pkg/file_{idx:02d}_{'x' * 40}.go" for idx in range(17)]
try:
    semgrep_scan.plan_scan_batches(names, ["semgrep"])
except semgrep_scan.ScanError as err:
    text = str(err)
    if "16" not in text or "200" not in text:
        sys.exit(f"missing bounds in error: {text}")
    print(text)
    sys.exit(1)
sys.exit(0)
PY
)" || got=$?
check_regression "more than 16 scan batches refused naming both bounds" 1 "$got" \
  "16 scan batches at 200 argv bytes" "$out"

got=0
out="$(run_bounded 30 python3 -I - "$HERE" 2>&1 <<'PY'
import json
import subprocess
import sys

sys.path.insert(0, sys.argv[1])
import semgrep_scan

semgrep_scan.ARGV_BUDGET_BYTES = 220
targets = [f"pkg/one_{'a' * 50}.go", f"pkg/two_{'b' * 50}.go"]

def fake_semgrep(args, timeout=0):
    batch = args[args.index("--") + 1 :]
    results = []
    errors = []
    if batch == [targets[1]]:
        results.append({"path": batch[0], "start": {"line": 3}, "check_id": "demo-rule", "extra": {"message": "late"}})
        errors.append({"type": "SyntaxError", "message": "bad token"})
    body = json.dumps({"results": results, "errors": errors, "paths": {"scanned": batch}})
    return subprocess.CompletedProcess(args, 1 if results else 0, stdout=body, stderr="")

try:
    merged, rc = semgrep_scan.run_scan_batches(fake_semgrep, targets)
    semgrep_scan.check_scan_report(merged, targets, rc)
except semgrep_scan.ScanError as err:
    print(err)
    sys.exit(1)
sys.exit(0)
PY
)" || got=$?
check_regression "later scan batch findings and errors merge into one report" 1 "$got" \
  "1 finding(s), 1 error(s)" "$out"

checkout_root="$WORK/image-cwd-root"
fresh "$checkout_root"
checkout_pwd="$(cd "$checkout_root" && pwd -P)"
mkdir -p "$WORK/rel-bin"
cp "$STUB" "$WORK/rel-bin/docker"
: > "$WORK/image-calls"
: > "$WORK/image-pwds"
got=0
out="$(cd "$WORK" && run_bounded 30 env \
  PATH="rel-bin:$PATH" STUB_MODE=clean STUB_LOG="$WORK/image-calls" \
  STUB_PWD_LOG="$WORK/image-pwds" STUB_LIVE_ROOT="$checkout_root" \
  "$PY3" -I "$SCAN" --root "$checkout_root" --docker docker --image "$IMAGE" 2>&1)" || got=$?
verify_rc=0
verify_out="$(run_bounded 30 python3 -I - "$checkout_pwd" "$WORK/image-calls" "$WORK/image-pwds" 2>&1 <<'PY'
from pathlib import Path
import sys

checkout, calls_path, pwds_path = sys.argv[1:]
calls = Path(calls_path).read_text(encoding="utf-8").splitlines()[:10]
pwds = Path(pwds_path).read_text(encoding="utf-8").splitlines()[:10]
if len(calls) != 2 or len(pwds) != 2:
    sys.exit(f"expected 2 image calls and 2 pwds, got {len(calls)} and {len(pwds)}")
if "--test" not in calls[0] or "--json" not in calls[1]:
    sys.exit(f"unexpected call sequence: {calls}")
if any(pwd != checkout for pwd in pwds):
    sys.exit(f"image cwd mismatch: want {checkout}, got {pwds}")
volumes = []
for line in calls:
    if "--volume " not in line or " --workdir " not in line:
        sys.exit(f"missing volume or workdir in call: {line}")
    spec = line.split("--volume ", 1)[1].split(" --workdir ", 1)[0]
    source, sep, tail = spec.partition(":/src:ro")
    if not sep or tail:
        sys.exit(f"unexpected volume spec: {spec}")
    if source == checkout or not Path(source).name.startswith("semgrep-snapshot-"):
        sys.exit(f"bad volume source: {source}")
    volumes.append(source)
if len(set(volumes)) != 1:
    sys.exit(f"replay and scan used different snapshots: {volumes}")
print("image cwd and snapshot volume verified")
PY
)" || verify_rc=$?
if [ "$got" -eq 0 ] && [ "$verify_rc" -ne 0 ]; then
  got="$verify_rc"
fi
out="$out
$verify_out"
check_regression "image calls run in the checkout with the snapshot mounted" 0 "$got" \
  "image cwd and snapshot volume verified" "$out"

# Print the live Go target count or report a discovery error.
list_target_count() {
  run_bounded 30 python3 -I - "$SCAN" "$1" <<'PY'
from pathlib import Path
import runpy
import sys

module = runpy.run_path(sys.argv[1])
try:
    print(len(module["targets"](Path(sys.argv[2]))), "live Go targets")
except module["ScanError"] as err:
    sys.exit(str(err))
PY
}

root="$WORK/target-boundary"
fresh "$root"
mkdir "$root/deleted"
for i in $(seq 1 64); do printf 'package main\n' > "$root/deleted/$i.go"; done
git -C "$root" add -- deleted
rm -rf "$root/deleted"
for i in $(seq 1 4095); do printf 'package main\n' > "$root/u-$i.go"; done
got=0
out="$(list_target_count "$root" 2>&1)" || got=$?
check_regression "4096 live Go files despite 64 deleted indexed paths and a fixture" 0 "$got" \
  '4096 live Go targets' "$out"
printf 'package main\n' > "$root/over.go"
got=0
out="$(list_target_count "$root" 2>&1)" || got=$?
check_regression "4097 live Go files refused at the target cap" 1 "$got" \
  '4097 files to scan, expected 1 to 4096' "$out"
[ "$regression_failed" -eq 0 ] || exit 1

expect 0 "clean repository" clean yes "Semgrep: 1 files scanned (snapshot sha256:"
assert_scanned_set "clean repository" main.go
FRESH_FN=fresh_go_and_py expect 0 "clean Go plus Python repository" clean yes \
  "Semgrep: 2 files scanned (snapshot sha256:"
assert_scanned_set "clean Go plus Python repository" main.go script.py
NATIVE="$STUB" FRESH_FN=fresh_go_and_py expect 0 "native binary, clean Go plus Python repository" \
  clean yes "Semgrep: 2 files scanned (snapshot sha256:"

# Defects refused before any docker call.
# Plain assignments stand in for a shell that keeps `VAR=x expect` set after the call.
CALLER_DIR="$WORK" DOCKER_OVERRIDE="$STUB" EXPECT_PATH="$PATH" FRESH_FN=fresh_go_and_py
IMAGE_OVERRIDE="$IMAGE" NATIVE="$STUB" NATIVE_CWD="$WORK" ROOT_OVERRIDE="$WORK/root"
XDG_CONFIG_HOME="$WORK/xdg-kept"
expect 0 "settings of one case end with it" clean yes "Semgrep: 2 files scanned (snapshot sha256:"
kept="${CALLER_DIR-}${DOCKER_OVERRIDE-}${EXPECT_PATH-}${FRESH_FN-}${IMAGE_OVERRIDE-}${NATIVE-}"
kept="$kept${NATIVE_CWD-}${ROOT_OVERRIDE-}"
if [ -n "$kept" ] || [ "$XDG_CONFIG_HOME" != "$WORK/xdg-empty" ]; then
  printf "FAIL settings of one case end with it: still set: %s, XDG_CONFIG_HOME=%s\n" "$kept" "$XDG_CONFIG_HOME" >&2
  exit 1
fi
IMAGE_OVERRIDE="${IMAGE%@*}" expect 1 "image pinned by tag only" clean no "is not pinned"
IMAGE_OVERRIDE="${IMAGE%%:*}@${IMAGE#*@}" \
  expect 1 "image pinned by digest without a tag" clean no "is not pinned"
cp "$STUB" "$WORK/evil"
DOCKER_OVERRIDE="$WORK/evil" expect 1 "docker with another basename" clean no "--docker"
DOCKER_OVERRIDE=bin/docker expect 1 "relative docker path" clean no "--docker"
mkdir -p "$WORK/dir/docker"
DOCKER_OVERRIDE="$WORK/dir/docker" expect 1 "directory named docker" clean no "--docker"
mkdir -p "$WORK/noexec"
cp "$STUB" "$WORK/noexec/docker"
chmod 644 "$WORK/noexec/docker"
DOCKER_OVERRIDE="$WORK/noexec/docker" \
  expect 1 "docker without the executable bit" clean no "--docker"
DOCKER_OVERRIDE="" expect 1 "empty docker" clean no "--docker"
mkdir -p "$WORK/empty"
DOCKER_OVERRIDE=docker EXPECT_PATH="$WORK/empty" \
  expect 1 "bare docker not on PATH" clean no "not found on PATH"
mkdir -p "$WORK/bin"
cp "$STUB" "$WORK/bin/docker"
DOCKER_OVERRIDE=docker EXPECT_PATH="$WORK/bin:$PATH" \
  expect 0 "bare docker on PATH" clean yes "Semgrep: 1 files scanned (snapshot sha256:"

BAD_DOCKER="must be the name docker or an absolute path to an executable file named docker"
DOCKER_OVERRIDE="$WORK/evil" expect 1 "--docker names another executable" clean no "$BAD_DOCKER"
DOCKER_OVERRIDE="bin/docker" expect 1 "--docker is a relative path" clean no "$BAD_DOCKER"
DOCKER_OVERRIDE="$WORK/dir/docker" expect 1 "--docker is a directory" clean no "$BAD_DOCKER"
DOCKER_OVERRIDE="$WORK/noexec/docker" expect 1 "--docker is not executable" clean no "$BAD_DOCKER"
DOCKER_OVERRIDE="" expect 1 "--docker is empty" clean no "--docker '' $BAD_DOCKER"
DOCKER_OVERRIDE=docker EXPECT_PATH="$WORK/empty" \
  expect 1 "--docker docker missing from PATH" clean no "--docker 'docker' not found on PATH"
DOCKER_OVERRIDE=docker EXPECT_PATH="$WORK/bin:$PATH" \
  expect 0 "--docker docker found on PATH" clean yes "Semgrep: 1 files scanned (snapshot sha256:"
mkdir -p "$WORK/sdk/sub" "$WORK/sdk/bin" "$WORK/via"
cp "$STUB" "$WORK/sdk/bin/docker"
ln -s "$WORK/sdk/sub" "$WORK/via/link"
DOCKER_OVERRIDE=docker CALLER_DIR="$WORK" EXPECT_PATH="via/link/../bin:$PATH" \
  expect 0 "--docker docker found through a relative PATH entry" clean yes \
  "Semgrep: 1 files scanned (snapshot sha256:"
DOCKER_OVERRIDE=docker EXPECT_PATH="$WORK/via/link/../bin:$PATH" \
  expect 0 "--docker docker found through a symlink and .. PATH entry" clean yes \
  "Semgrep: 1 files scanned (snapshot sha256:"

GIT="$(abs_command git)"
mkdir -p "$WORK/bin"
ln -s "$GIT" "$WORK/bin/git"
CALLER_DIR="$WORK" EXPECT_PATH="bin:$PATH" \
  expect 0 "git found through a relative PATH entry runs from the caller's directory" clean yes \
  "Semgrep: 1 files scanned (snapshot sha256:" \
  'mkdir -p bin && printf "#!/bin/sh\\nexit 9\\n" > bin/git && chmod +x bin/git'
mkdir -p "$WORK/gsdk/sub" "$WORK/gsdk/bin" "$WORK/gvia"
ln -s "$GIT" "$WORK/gsdk/bin/git"
ln -s "$WORK/gsdk/sub" "$WORK/gvia/link"
EXPECT_PATH="$WORK/gvia/link/../bin:$PATH" \
  expect 0 "git found through a symlink and .. PATH entry" clean yes \
  "Semgrep: 1 files scanned (snapshot sha256:"
EXPECT_PATH="$WORK/empty" expect 1 "git missing from PATH" clean no "git not found on PATH"
ROOT_OVERRIDE="$WORK/root/main.go" expect 1 "root is a file" clean no "is not a directory"
ROOT_OVERRIDE="$WORK/no-such-root" expect 1 "root does not exist" clean no "is not a directory"
ROOT_OVERRIDE="$WORK/root/main.go" expect 1 "--root is a file" clean no "is not a directory"
ROOT_OVERRIDE="$WORK/missing" expect 1 "--root is missing" clean no "--root '$WORK/missing' is not a directory"
NATIVE="$STUB" ROOT_OVERRIDE="$WORK/no-such-root" \
  expect 1 "native binary, root does not exist" clean no "is not a directory"
expect 1 "no rule declared" clean no "declares no rule" 'printf "rules: []\n" > .semgrep.yml'
expect 1 "rule id declared twice" clean no "declares a rule id twice" \
  'printf "  - id: demo-rule\n    pattern: x\n" >> .semgrep.yml'
expect 1 "no fixture" clean no "0 fixtures, expected 1 to 64" "rm $FX/demo-rule.go"
expect 1 "65 fixtures" clean no "65 fixtures, expected 1 to 64" \
  "i=0; while [ \$i -lt 64 ]; do cp $FX/demo-rule.go $FX/copy-\$i.go; i=\$((i + 1)); done"
expect 1 "fixture without the build constraint" clean no "does not start with '//go:build semgrep_fixture'" \
  "\"\$SED_HELPER\" '1d' $FX/demo-rule.go"
expect 1 "constraint not on the first line" clean no "does not start with" \
  "\"\$SED_HELPER\" '1i\\
// leading comment' $FX/demo-rule.go"
expect 1 "annotation names an unknown rule" clean no "annotation names unknown rule 'other-rule'" \
  "printf '// ok: other-rule\n' >> $FX/demo-rule.go"
# shellcheck disable=SC2016 # literal backticks in semgrep_scan.py's diagnostic
expect 1 "rule without a ruleid line" clean no 'no `ruleid:` fixture line for rule(s): demo-rule' \
  "\"\$SED_HELPER\" '/ruleid:/d' $FX/demo-rule.go"
# shellcheck disable=SC2016 # same: literal backticks in semgrep_scan.py's diagnostic
expect 1 "rule without an ok line" clean no 'no `ok:` fixture line for rule(s): demo-rule' \
  "\"\$SED_HELPER\" '/ok:/d' $FX/demo-rule.go"
expect 1 "second rule without a fixture" clean no "fixture line for rule(s): second-rule" \
  'printf "  - id: second-rule\n    pattern: x\n" >> .semgrep.yml'
FRESH_FN=fresh_go_and_py expect 1 "Python fixture without its first line" clean no \
  "py-rule.py: does not start with '# semgrep_fixture: parsed by Semgrep only, never imported or run'" \
  "\"\$SED_HELPER\" '1d' $FX/py-rule.py"
NATIVE="$STUB" FRESH_FN=fresh_go_and_py expect 1 \
  "native binary, Python fixture without its first line" clean no \
  "py-rule.py: does not start with '# semgrep_fixture: parsed by Semgrep only, never imported or run'" \
  "\"\$SED_HELPER\" '1d' $FX/py-rule.py"
FRESH_FN=fresh_go_and_py expect 1 "Python fixture with the Go build constraint" clean no \
  "py-rule.py: does not start with '# semgrep_fixture: parsed by Semgrep only, never imported or run'" \
  "\"\$SED_HELPER\" '1s|.*|//go:build semgrep_fixture|' $FX/py-rule.py"
NATIVE="$STUB" FRESH_FN=fresh_go_and_py expect 1 \
  "native binary, Python fixture with the Go build constraint" clean no \
  "py-rule.py: does not start with '# semgrep_fixture: parsed by Semgrep only, never imported or run'" \
  "\"\$SED_HELPER\" '1s|.*|//go:build semgrep_fixture|' $FX/py-rule.py"
FRESH_FN=fresh_go_and_py expect 1 "# annotation in a Go fixture does not count" clean no \
  "no \`ruleid:\` fixture line for rule(s): demo-rule" \
  "\"\$SED_HELPER\" 's|// ruleid:|# ruleid:|' $FX/demo-rule.go"
NATIVE="$STUB" FRESH_FN=fresh_go_and_py expect 1 \
  "native binary, # annotation in a Go fixture does not count" clean no \
  "no \`ruleid:\` fixture line for rule(s): demo-rule" \
  "\"\$SED_HELPER\" 's|// ruleid:|# ruleid:|' $FX/demo-rule.go"
FRESH_FN=fresh_go_and_py expect 1 "// annotation in a Python fixture does not count" clean no \
  "no \`ruleid:\` fixture line for rule(s): py-rule" \
  "\"\$SED_HELPER\" 's|# ruleid:|// ruleid:|' $FX/py-rule.py"
NATIVE="$STUB" FRESH_FN=fresh_go_and_py expect 1 \
  "native binary, // annotation in a Python fixture does not count" clean no \
  "no \`ruleid:\` fixture line for rule(s): py-rule" \
  "\"\$SED_HELPER\" 's|# ruleid:|// ruleid:|' $FX/py-rule.py"
expect 1 "no Go file to scan" clean no "0 files to scan, expected 1 to 4096" \
  'git rm --quiet --cached main.go && rm main.go'
FRESH_FN=fresh_go_and_py expect 1 ".py fixture is not scanned as a target" clean no \
  "0 files to scan, expected 1 to 4096" \
  'git rm --quiet --cached main.go script.py && rm main.go script.py'
printf 'package outside\n' > "$WORK/outside.go"
expect 1 "untracked symlink outside repository root" clean no \
  "refused 1 symlink or outside-root target(s): ['link.go']" 'ln -s ../outside.go link.go'
expect 1 "FIFO rules file" clean no "not a regular file" \
  'rm .semgrep.yml && mkfifo .semgrep.yml'
expect 1 "FIFO fixture" clean no "not a regular file" \
  "rm $FX/demo-rule.go && mkfifo $FX/demo-rule.go"
mkdir -p "$WORK/outside-testdata"
printf '%s' "$FIXTURE" > "$WORK/outside-testdata/demo-rule.go"
expect 1 "fixtures directory is a symlink outside repository root" clean no "$FX" \
  "rm -rf $FX && ln -s \"\$WORK/outside-testdata\" $FX"
printf '%s' "$FIXTURE" > "$WORK/outside-demo-rule.go"
expect 1 "fixture file is a symlink" clean no "fixture must not be a symlink" \
  "rm $FX/demo-rule.go && ln -s \"\$WORK/outside-demo-rule.go\" $FX/demo-rule.go"
expect 1 "fixtures directory with 257 .txt entries plus demo-rule.go" clean no "256" \
  "i=0; while [ \$i -lt 257 ]; do : > $FX/extra-\$i.txt; i=\$((i + 1)); done"
expect 0 "rules file at the 65536-byte limit" clean yes \
  "Semgrep: 1 files scanned (snapshot sha256:" \
  'python3 -I -c '\''from pathlib import Path; p = Path(".semgrep.yml"); b = p.read_bytes(); p.write_bytes(b + b"#" * (65536 - len(b) - 1) + b"\n")'\'''
expect 1 "rules file above the 65536-byte limit" clean no "exceeds 65536 bytes" \
  'python3 -I -c '\''from pathlib import Path; p = Path(".semgrep.yml"); b = p.read_bytes(); p.write_bytes(b + b"#" * (65537 - len(b) - 1) + b"\n")'\'''
expect 1 "fixture above the 65536-byte limit" clean no "exceeds 65536 bytes" \
  'python3 -I -c '\''from pathlib import Path; p = Path("tools/ci/semgrep/testdata/demo-rule.go"); b = p.read_bytes(); p.write_bytes(b + b"/" * (65537 - len(b) - 1) + b"\n")'\'''

# Defects only Semgrep's own answer reveals.
expect 1 "fixture replay fails" fixture-fails yes "fixture tools/ci/semgrep/testdata/demo-rule.go did not pass (exit 1)"
expect 1 "scan reports a finding" finding yes "1 finding(s), 0 error(s)"
expect 1 "finding message with ANSI escape and 1000 chars" finding-ansi-long yes 'demo-rule: \x1b[31m'
check_case "finding message cut marker" 0 0 "... [truncated]" "$out"
esc_char="$(printf '\033')"
case "$out" in
  *"$esc_char"*)
    echo "FAIL finding message with ANSI escape and 1000 chars: raw ESC in output" >&2
    exit 1
    ;;
esac
echo "ok   finding message cut marker and escaped control bytes"
expect 1 "scan skips a file" skipped yes "report scanned 0 of 1 files; not scanned: ['main.go']"
expect 1 "scan prints no report" no-json yes "no JSON report"
expect 1 "clean report, failing exit" exit-2 yes "semgrep exited 2 with a clean report"
expect 1 "report results field is false" results-false yes \
  "batch report field results is bool, expected a list"
expect 1 "report errors field is an object" errors-object yes \
  "batch report field errors is dict, expected a list"

# Targets: what a working tree holds, not only what the index lists.
expect 0 "untracked Go file is scanned" clean yes "Semgrep: 2 files scanned (snapshot sha256:" \
  'printf "package main\n" > extra.go'
assert_scanned_set "untracked Go file is scanned" extra.go main.go
expect 0 "ignored Go file is left out" clean yes "Semgrep: 1 files scanned (snapshot sha256:" \
  'printf "ignored.go\n" > .gitignore && printf "package main\n" > ignored.go'
assert_scanned_set "ignored Go file is left out" main.go
expect 0 "deleted tracked file is left out" clean yes "Semgrep: 1 files scanned (snapshot sha256:" \
  'printf "package main\n" > gone.go && git add gone.go && rm gone.go'
assert_scanned_set "deleted tracked file is left out" main.go
expect 1 "target added during scan" adds-file yes \
  "target set changed during the scan: 1 added, 0 removed: ['added.go']"
expect 1 "target rewritten during scan" rewrites-file yes \
  "target contents changed during the scan (1): ['main.go']"
expect 1 "live rules edited during the fixture replay" edits-rules-in-test yes \
  "target contents changed during the scan (1): ['.semgrep.yml']"
expect 1 "live fixture edited during the fixture replay" edits-fixture-in-test yes \
  "target contents changed during the scan (1): ['tools/ci/semgrep/testdata/demo-rule.go']"
expect 1 "fixture added during the fixture replay" adds-fixture-in-test yes \
  "fixture set changed during the scan: 1 added, 0 removed: ['tools/ci/semgrep/testdata/late-rule.go']"
NATIVE="$STUB" expect 1 "native binary, fixture added during the fixture replay" \
  adds-fixture-in-test yes \
  "fixture set changed during the scan: 1 added, 0 removed: ['tools/ci/semgrep/testdata/late-rule.go']"

expect 0 "CRLF rules file" clean yes "Semgrep: 1 files scanned (snapshot sha256:" \
  'python3 -I -c "from pathlib import Path; p=Path(\".semgrep.yml\"); p.write_bytes(p.read_bytes().replace(bytes([10]), bytes([13, 10])))"'
NATIVE="$STUB" expect 0 "native binary, CRLF rules file" clean yes \
  "Semgrep: 1 files scanned (snapshot sha256:" \
  'python3 -I -c "from pathlib import Path; p=Path(\".semgrep.yml\"); p.write_bytes(p.read_bytes().replace(bytes([10]), bytes([13, 10])))"'
expect 0 "CRLF fixture" clean yes "Semgrep: 1 files scanned (snapshot sha256:" \
  'python3 -I -c "from pathlib import Path; p=Path(\"tools/ci/semgrep/testdata/demo-rule.go\"); p.write_bytes(p.read_bytes().replace(bytes([10]), bytes([13, 10])))"'
NATIVE="$STUB" expect 0 "native binary, CRLF fixture" clean yes \
  "Semgrep: 1 files scanned (snapshot sha256:" \
  'python3 -I -c "from pathlib import Path; p=Path(\"tools/ci/semgrep/testdata/demo-rule.go\"); p.write_bytes(p.read_bytes().replace(bytes([10]), bytes([13, 10])))"'

FRESH_FN=fresh_go_and_py expect 1 "Python target with a shutil.which call is a finding" \
  finding-py-which yes "script.py:1: py-rule:" \
  'printf "import shutil\nshutil.which(chr(120))\n" > script.py'
check_case "Python target finding summary" 1 "$got" "1 finding(s), 0 error(s)" "$out"
NATIVE="$STUB" FRESH_FN=fresh_go_and_py expect 1 \
  "native binary, Python target with a shutil.which call is a finding" \
  finding-py-which yes "script.py:1: py-rule:" \
  'printf "import shutil\nshutil.which(chr(120))\n" > script.py'
check_case "native Python target finding summary" 1 "$got" "1 finding(s), 0 error(s)" "$out"

root="$WORK/git-env-first"
second="$WORK/git-env-second"
fresh "$root"
printf 'ignored.go\n' > "$root/.gitignore"
printf 'package main\n' > "$root/ignored.go"
mkdir -p "$second"
printf 'package main\n' > "$second/other.go"
printf 'package main\n' > "$second/ignored.go"
git -C "$second" init --quiet
git -C "$second" add ignored.go other.go
: > "$WORK/calls"
got=0
out="$(run_bounded 30 env GIT_DIR="$second/.git" GIT_INDEX_FILE="$second/.git/index" \
  STUB_MODE=clean STUB_LOG="$WORK/calls" STUB_LIVE_ROOT="$root" \
  "$PY3" -I "$SCAN" --root "$root" --docker "$STUB" --image "$IMAGE" 2>&1)" || got=$?
check_case "inherited GIT_DIR and GIT_INDEX_FILE from another checkout" 0 "$got" \
  "Semgrep: 1 files scanned (snapshot sha256:" "$out"
last_call="$(tail -n 1 "$WORK/calls")"
case "$last_call" in *" -- main.go")
  if [ "${last_call#* -- }" = main.go ]; then
    echo "ok   inherited GIT_DIR and GIT_INDEX_FILE from another checkout"
  else
    printf 'FAIL inherited GIT_DIR and GIT_INDEX_FILE: unexpected targets: %s\n' "$last_call" >&2
    exit 1
  fi ;;
  *) printf 'FAIL inherited GIT_DIR and GIT_INDEX_FILE: unexpected targets: %s\n' "$(cat "$WORK/calls")" >&2; exit 1 ;;
esac
accepted=$((accepted + 1))

got=0
out="$(run_bounded 60 python3 -I - "$SCAN" <<'PY'
import runpy
import signal
import sys

scanner = sys.argv[1]
delattr(signal, "SIGKILL")
module = runpy.run_path(scanner)
if module["KILL_SIGNAL"] != signal.SIGTERM:
    raise AssertionError("kill fallback is not SIGTERM")
print("kill fallback uses SIGTERM")
PY
)" || got=$?
kill_case="kill constant without signal.SIG""KILL"
check_regression "$kill_case" 0 "$got" \
  "kill fallback uses SIGTERM" "$out"

# Native binary (--semgrep): same replay and scanned-file check, state outside the home directory.
NATIVE="$STUB" expect 0 "native binary, clean repository" clean yes \
  "Semgrep native: $STUB version 9.9.9; CI runs the pinned image"
CI_TAG="${IMAGE%@*}"
CI_TAG="${CI_TAG##*:}"
check_case "native version differs from CI pin" 0 0 \
  "Semgrep native version 9.9.9 differs from the CI pin $CI_TAG; the CI scan decides" "$out"
echo "ok   native version differs from CI pin"
NATIVE=./docker NATIVE_CWD="$WORK" expect 0 "relative native binary with separate root" clean yes \
  "Semgrep native: $STUB version 9.9.9; CI runs the pinned image"
mkdir -p "$WORK/xdg/git"
printf 'ignored.go\n' > "$WORK/xdg/git/ignore"
XDG_CONFIG_HOME="$WORK/xdg" NATIVE="$STUB" expect 0 \
  "native preserves caller Git excludes" clean yes "Semgrep: 1 files scanned (snapshot sha256:" \
  'printf "package main\n" > ignored.go'
if grep -q 'ignored.go' "$WORK/calls"; then
  echo 'FAIL native preserves caller Git excludes: ignored.go reached stub' >&2
  exit 1
fi
NATIVE="$STUB" expect 0 "native without CI pin" clean yes "CI pin unknown" \
  'rm tools/ci/tool-versions.env'
NATIVE="$STUB" expect 0 "native with missing CI tag" clean yes "CI pin unknown" \
  "\"\$SED_HELPER\" 's/:[^:@]*@/@/' tools/ci/tool-versions.env"
SEMGREP_BASELINE_COMMIT=deadbeef SEMGREP_RULES=planted NATIVE="$STUB" expect 0 \
  "native binary strips inherited SEMGREP_ variables" clean yes \
  "Semgrep: 1 files scanned (snapshot sha256:"
unset SEMGREP_BASELINE_COMMIT SEMGREP_RULES
check_case "native binary clean success line" 0 "$got" ", 0 findings" "$out"
NATIVE="$STUB" expect 0 "native with FIFO tool-versions.env" clean yes "CI pin unknown" \
  'rm tools/ci/tool-versions.env && mkfifo tools/ci/tool-versions.env'
NATIVE="$STUB" expect 0 "native version differs from a CRLF CI pin" clean yes \
  "differs from the CI pin" \
  "printf 'SEMGREP_IMAGE=%s\\r\\n' '$IMAGE' > tools/ci/tool-versions.env"
NATIVE="$STUB" expect 1 "native binary, live rules edited during the fixture replay" \
  edits-rules-in-test yes \
  "target contents changed during the scan (1): ['.semgrep.yml']"
NATIVE="$STUB" expect 1 "native binary, scan skips a file" skipped yes \
  "report scanned 0 of 1 files; not scanned: ['main.go']"
NATIVE="$STUB" expect 1 "native binary, scan reports a finding" finding yes "1 finding(s), 0 error(s)"
# shellcheck disable=SC2016 # literal backticks in semgrep_scan.py's diagnostic
NATIVE="$STUB" expect 1 "native binary, rule without an ok line" clean no 'no `ok:` fixture line for rule(s): demo-rule' \
  "\"\$SED_HELPER\" '/ok:/d' $FX/demo-rule.go"
NATIVE="$WORK/no-such-semgrep" expect 1 "native binary missing" clean no "is not an executable file"

SEMGREP_JOB="$WORK/ci-semgrep-job.yml"
if [ ! -f "$ROOT/.github/workflows/ci.yml" ]; then
  printf "FAIL wiring: .github/workflows/ci.yml is missing\n" >&2
  exit 1
fi
awk '
  /^  semgrep:[[:space:]]*(#.*)?$/ { in_job = 1; next }
  in_job && /^  [A-Za-z0-9_-]+:/ { exit }
  in_job && /^[A-Za-z0-9_-]+:/ { exit }
  in_job { print }
' "$ROOT/.github/workflows/ci.yml" > "$SEMGREP_JOB"

for wired in \
  "Makefile:^verify-all:.* semgrep-scan" \
  "Makefile:python3 -I tools/ci/semgrep_scan.py --image" \
  "lefthook.yml:make semgrep-scan" \
  ".github/workflows/ci.yml#semgrep:tools/ci/tool-versions.env" \
  ".github/workflows/ci.yml#semgrep:python3 -I tools/ci/semgrep_scan.py --image" \
  "renovate.json:SEMGREP_IMAGE="; do
  label="${wired%%:*}"
  pattern="${wired#*:}"
  case "$label" in
    .github/workflows/ci.yml#semgrep) target="$SEMGREP_JOB" ;;
    *) target="$ROOT/$label" ;;
  esac
  case "$pattern" in
    ^*) pattern="${pattern#^}" ; anchor="^" ;;
    *) anchor="^[^#]*" ;;
  esac
  if [ ! -f "$target" ]; then
    printf 'FAIL wiring: %s is missing\n' "$label" >&2
    exit 1
  fi
  if ! grep -q -E "${anchor}${pattern}" "$target"; then
    printf "FAIL wiring: %s runs no '%s'\n" "$label" "${wired#*:}" >&2
    exit 1
  fi
done
WIRING="$HERE/lane_brief_wiring.py"
wiring_rc=0
wiring_out="$("$PYTHON_BIN" -I "$WIRING" "$ROOT/.config/lane-brief.yaml" 2>&1)" || wiring_rc=$?
check_case "lane brief impl and fix wiring" 0 "$wiring_rc" "" "$wiring_out"
reordered_brief="$WORK/preceding-command.yaml"
"$PYTHON_BIN" -I - "$ROOT/.config/lane-brief.yaml" "$reordered_brief" <<'PY'
import pathlib
import sys

import yaml

source = yaml.safe_load(pathlib.Path(sys.argv[1]).read_text(encoding="utf-8"))
for stage in ("impl", "fix"):
    # Neither entry is the scan command; the second ends in " semgrep" like it does.
    source["required_by_stage"][stage][0:0] = ["ruff check tools/ci", "command -v semgrep"]
pathlib.Path(sys.argv[2]).write_text(yaml.safe_dump(source), encoding="utf-8")
PY
wiring_rc=0
wiring_out="$("$PYTHON_BIN" -I "$WIRING" "$reordered_brief" 2>&1)" || wiring_rc=$?
check_case "lane brief with a preceding command in impl and fix" 0 "$wiring_rc" "" "$wiring_out"
"$PYTHON_BIN" -I - "$reordered_brief" "$WORK" "$HERE" <<'PY'
import pathlib
import sys

import yaml

sys.path.insert(0, sys.argv[3])
from lane_brief_wiring import COMMAND

source = yaml.safe_load(pathlib.Path(sys.argv[1]).read_text(encoding="utf-8"))
destination = pathlib.Path(sys.argv[2])
impl = source["required_by_stage"]["impl"]
if COMMAND not in impl:
    raise AssertionError(f"impl lacks the required command {COMMAND!r}")
if "command -v semgrep" not in impl[: impl.index(COMMAND)]:
    raise AssertionError("no command ending in ' semgrep' precedes the required one")
line = COMMAND
prefix = line.removesuffix(" semgrep")
review_only = {"required_by_stage": {"impl": [], "fix": [], "review": [line]}}
missing_fix = {"required_by_stage": {"impl": [line], "fix": []}}
prefix_only = {"required_by_stage": {"impl": [prefix], "fix": [prefix]}}
(destination / "review-only.yaml").write_text(yaml.safe_dump(review_only), encoding="utf-8")
(destination / "missing-fix.yaml").write_text(yaml.safe_dump(missing_fix), encoding="utf-8")
(destination / "prefix-only.yaml").write_text(yaml.safe_dump(prefix_only), encoding="utf-8")
PY
for case_name in review-only missing-fix prefix-only; do
  wiring_rc=0
  wiring_out="$("$PYTHON_BIN" -I "$WIRING" "$WORK/$case_name.yaml" 2>&1)" || wiring_rc=$?
  case "$case_name" in
    review-only) missing_stage=impl ;;
    missing-fix) missing_stage=fix ;;
    prefix-only) missing_stage=impl ;;
  esac
  check_case "lane brief $case_name" 1 "$wiring_rc" "missing $missing_stage:" "$wiring_out"
  echo "ok   lane brief $case_name"
done
echo "ok   lane brief with a preceding command in impl and fix generates three negative briefs"
mkfifo "$WORK/fifo-brief.yaml"
wiring_rc=0
wiring_out="$(run_bounded 30 "$PYTHON_BIN" -I "$WIRING" "$WORK/fifo-brief.yaml" 2>&1)" || wiring_rc=$?
check_case "lane brief FIFO" 1 "$wiring_rc" "lane brief unreadable" "$wiring_out"
echo "ok   lane brief FIFO"
wiring_rc=0
wiring_out="$(run_bounded 30 python3 -I -S "$WIRING" "$ROOT/.config/lane-brief.yaml" 2>&1)" || wiring_rc=$?
check_case "lane brief without PyYAML" 2 "$wiring_rc" "PyYAML not importable" "$wiring_out"
echo "ok   lane brief without PyYAML"
echo "ok   Makefile (verify-all, semgrep-scan), lefthook pre-push, CI semgrep job, Renovate and lane briefs wire semgrep_scan.py and SEMGREP_IMAGE"

if [ -s "$WORK/refused-docker.log" ]; then
  printf 'FAIL host docker reached: %s\n' "$(head -n 1 "$WORK/refused-docker.log")" >&2
  exit 1
fi
[ "$regression_failed" -eq 0 ] || exit 1
echo "semgrep scan: $accepted accepted, $refused refused"
