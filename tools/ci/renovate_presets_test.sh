#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Offline planted cases for renovate_presets.py and renovate_presets_dump.mjs.
# Builds stub dump, horistes and repository fixtures in a scratch directory (no Docker, no
# network, no .cache reads) and checks both exit code and diagnostic substring on each case.
# Platforms: bash, runs in CI on the ubuntu workflows job and on Linux maintainer hosts; macOS and Windows skipped: the repository's CI and landing run on Linux only.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
check="$HERE/renovate_presets.py"
dump_mjs="$HERE/renovate_presets_dump.mjs"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

# shellcheck source=/dev/null
. "$HERE/test_lib.sh"

DIGEST="$(printf '%064d' 0 | tr 0 a)"
BASE_REPO="$work/base-repo"

# write_base_repo DIR [EXTRA_JSON]: create a stub git repository with standard enabledManagers.
write_base_repo() {
  local dir="$1" extra="${2:-}"
  new_repo "$dir"
  python3 -I -c '
import json, pathlib, sys
cfg = {
    "extends": ["github>plurano/horistes", ":semanticCommits"],
    "enabledManagers": ["npm", "dockerfile", "github-actions", "custom.regex"],
    "customManagers": [
        {
            "customType": "regex",
            "managerFilePatterns": ["tools/ci/tool-versions.env"],
            "matchStrings": ["IMG=(?<depName>renovate/renovate):(?<currentValue>[^@\\s]+)@(?<currentDigest>sha256:[a-f0-9]{64})\\n"],
            "datasourceTemplate": "docker",
        }
    ],
}
if sys.argv[2]:
    cfg.update(json.loads(sys.argv[2]))
pathlib.Path(sys.argv[1], "renovate.json").write_text(json.dumps(cfg), encoding="utf-8")
' "$dir" "$extra"
  (cd "$dir" && git add renovate.json)
}

# The disabling rules of the shared preset that pass when their listed names are complete.
declare -A accepted_rules=(
  [engine]='{"matchPackageNames":["github.com/cordanaLLM/praetor","github.com/cordanaLLM/praetor/**","github.com/cordanaLLM/praetor/cmd/standardsctl","cordanaLLM/praetor","cordanaLLM/praetor/**","github.com/tekmora/praetor","github.com/tekmora/praetor/**","github.com/tekmora/praetor/cmd/standardsctl","tekmora/praetor","tekmora/praetor/**"]}'
  [files]='{"matchFileNames":[".devcontainer/devcontainer.json",".devcontainer/Dockerfile.praetor"]}'
  [managed]='{"matchRepositories":["!tekmora/praetor"],"matchFileNames":[".devcontainer/Dockerfile.praetor",".devcontainer/devcontainer.json",".github/workflows/praetor-api.yml",".github/workflows/praetor-docs.yml","tools/apicompat/gate/main.go","tools/figures/player.lock.json","tools/markdownlint/package-lock.json","tools/markdownlint/package.json"]}'
  [reuse]='{"matchRepositories":["!plurano/*","!tekmora/praetor"],"matchFileNames":[".github/workflows/reuse.yml"]}'
  [reserved]='{"matchDatasources":["docker"],"matchPackageNames":["/^[^\\/]+\\.(example|invalid|test|localhost)(:[0-9]+)?\\//i","/^localhost(:[0-9]+)?\\//i","/^([^\\/]+\\.)?example\\.(com|net|org)(:[0-9]+)?\\//i"]}'
)
# required_rules [KEY...]: print a JSON list of the disabling rules named by KEY of accepted_rules.
required_rules() {
  local key sep=''
  printf '['
  for key in "$@"; do
    printf '%s%s,"enabled":false}' "$sep" "${accepted_rules[$key]%\}}"
    sep=,
  done
  printf ']'
}
# Disabling rules that write_stub_fixtures adds after the planted ones, as the live preset holds them.
STUB_REQUIRED="$(required_rules engine files reserved)"

# write_stub_fixtures DUMP_PATH HORISTES_PATH [GROUPS_PATCH_JSON] [HORISTES_JSON]
# [EMITTERS_JSON] [RENAMES_JSON]:
# emit a valid stub dump JSON and horistes JSON with optional overrides; STUB_REQUIRED is appended to
# the horistes packageRules unless a case plants something other than a list there.
write_stub_fixtures() {
  local dump_path="$1" horistes_path="$2"
  local groups_patch="${3:-"{}"}" horistes_json="${4:-}" emitters_json="${5:-}"
  local renames_json="${6:-}"
  python3 -I -c '
import json, pathlib, sys
dump_p, hor_p, g_patch, h_raw, e_raw, r_raw, required = sys.argv[1:8]
groups = {
    "default": {
        "semanticCommits": {"semanticCommits": "enabled"},
    },
    "config": {
        "recommended": {"description": "base"},
    },
    "monorepo": {
        "clean": {"description": "mono", "matchPackageNames": ["foo"]},
    },
}
for grp, entries in json.loads(g_patch).items():
    groups.setdefault(grp, {}).update(entries)
emitters = json.loads(e_raw) if e_raw else {
    "github-runner": [
        "modules/manager/github-actions/dep-types.js",
        "modules/manager/github-actions/extract.js",
    ],
    "php2shell-runtime": [
        "config/presets/internal/security.preset.js",
    ],
}
renames = json.loads(r_raw) if r_raw else {
    "matchManagers": {
        "regex": "custom.regex",
        "renovate-config-presets": "renovate-config",
    },
    "enabledManagers": {
        "yarn": "npm",
        "regex": "custom.regex",
        "renovate-config-presets": "renovate-config",
    },
}
dump = {
    "renovateVersion": "44.234.0",
    "node": "v24.22.2",
    "groups": groups,
    "dockerManagers": ["dockerfile", "github-actions", "maven", "nuget"],
    "depTypeEmitters": emitters,
    "managerRenames": renames,
}
horistes = json.loads(h_raw) if h_raw else {"extends": ["config:recommended"]}
if isinstance(horistes, dict) and isinstance(horistes.get("packageRules", []), list):
    horistes["packageRules"] = [*horistes.get("packageRules", []), *json.loads(required)]
pathlib.Path(dump_p).write_text(json.dumps(dump), encoding="utf-8")
pathlib.Path(hor_p).write_text(json.dumps(horistes), encoding="utf-8")
' "$dump_path" "$horistes_path" "$groups_patch" "$horistes_json" "$emitters_json" "$renames_json" \
    "$STUB_REQUIRED"
}

# expect_preset_case NAME WANT_RC NEEDLE HORISTES_JSON [GROUPS_PATCH_JSON] [REPO_DIR]
# [EMITTERS_JSON] [RENAMES_JSON]:
# run renovate_presets.py against stub dump + horistes under a 10s bound and assert verdict.
expect_preset_case() {
  local name="$1" want="$2" needle="$3" hor_json="$4"
  local g_patch="${5:-"{}"}" repo_dir="${6:-$BASE_REPO}" e_json="${7:-}" r_json="${8:-}"
  local dir="$work/case-$name" rc=0 out
  mkdir -p "$dir"
  write_stub_fixtures \
    "$dir/dump.json" "$dir/horistes.json" "$g_patch" "$hor_json" "$e_json" "$r_json"
  out="$(run_bounded 10 python3 -I "$check" \
    --dump "$dir/dump.json" \
    --horistes "$dir/horistes.json" \
    --repo-root "$repo_dir" 2>&1)" || rc=$?
  check_case "$name" "$want" "$rc" "$needle" "$out"
  echo "ok   $name"
}

# write_fake_dist ROOT: synthetic Renovate dist tree with a Docker-datasource manager,
# an import-only Docker manager (github-actions), dep-type emitters and both manager migrations.
write_fake_dist() {
  local root="$1"
  mkdir -p "$root/dist/config/presets/internal" \
    "$root/dist/config/migrations/custom" \
    "$root/dist/modules/manager/dockerfile" \
    "$root/dist/modules/manager/github-actions" \
    "$root/dist/modules/manager/npm"
  printf '%s\n' '{"version":"44.234.0","type":"module"}' > "$root/package.json"
  cat > "$root/dist/config/presets/internal/index.js" <<'EOF'
export const groups = { default: { semanticCommits: { semanticCommits: "enabled" } } };
EOF
  cat > "$root/dist/config/presets/internal/security.preset.js" <<'EOF'
export const sec = "php2shell-runtime";
EOF
  cat > "$root/dist/modules/manager/api.js" <<'EOF'
export default new Map([
  ["dockerfile", { supportedDatasources: ["docker"] }],
  ["github-actions", { supportedDatasources: ["github-tags"] }],
  ["npm", { supportedDatasources: ["npm"] }],
]);
EOF
  cat > "$root/dist/modules/manager/github-actions/dep-types.js" <<'EOF'
export const RUNNER = "github-runner";
EOF
  cat > "$root/dist/modules/manager/github-actions/extract.js" <<'EOF'
import { x } from '../../datasource/docker/common.js';
export const kind = "github-runner";
EOF
  cat > "$root/dist/modules/manager/npm/extract.js" <<'EOF'
export const n = 1;
EOF
  cat > "$root/dist/config/migrations/custom/match-managers-migration.js" <<'EOF'
export function migrate(value) {
  switch (value) {
    case "regex": return "custom.regex";
    case "renovate-config-presets": return "renovate-config";
  }
}
EOF
  cat > "$root/dist/config/migrations/custom/enabled-managers-migration.js" <<'EOF'
export function migrate(value) {
  switch (value) {
    case "yarn": return "npm";
    case "regex": return "custom.regex";
    case "renovate-config-presets": return "renovate-config";
  }
}
EOF
}

# check_dump_positive ROOT [PRELOAD]: intact fake dist emits byte-identical payload, even on short reads.
check_dump_positive() {
  local root="$1" out
  if [ -n "${2:-}" ]; then
    out="$(RENOVATE_ROOT="$root" node --import "$2" "$dump_mjs")"
  else
    out="$(RENOVATE_ROOT="$root" node "$dump_mjs")"
  fi
  python3 -I -c '
import json, sys
d = json.loads(sys.argv[1])
if d["renovateVersion"] != "44.234.0" or d["dockerManagers"] != ["dockerfile", "github-actions"]:
    raise SystemExit(f"unexpected dump: {d}")
if d["depTypeEmitters"]["github-runner"] != [
    "modules/manager/github-actions/dep-types.js",
    "modules/manager/github-actions/extract.js",
]:
    raise SystemExit(f"unexpected emitters: {d}")
if d["managerRenames"]["matchManagers"]["regex"] != "custom.regex":
    raise SystemExit(f"missing matchManagers rename: {d}")
if d["managerRenames"]["enabledManagers"]["yarn"] != "npm":
    raise SystemExit(f"missing enabledManagers rename: {d}")
expected = {
    "renovateVersion": "44.234.0", "node": d["node"],
    "groups": {"default": {"semanticCommits": {"semanticCommits": "enabled"}}},
    "dockerManagers": ["dockerfile", "github-actions"],
    "depTypeEmitters": {
        "github-runner": ["modules/manager/github-actions/dep-types.js", "modules/manager/github-actions/extract.js"],
        "php2shell-runtime": ["config/presets/internal/security.preset.js"],
    },
    "managerRenames": {
        "matchManagers": {"regex": "custom.regex", "renovate-config-presets": "renovate-config"},
        "enabledManagers": {"yarn": "npm", "regex": "custom.regex", "renovate-config-presets": "renovate-config"},
    },
}
if sys.argv[1] != json.dumps(expected, separators=(",", ":")):
    raise SystemExit("dump payload bytes or key order changed")
' "$out"
  echo "ok   dump-mjs-positive"
}

# expect_dump_failure NAME ROOT NEEDLE: dump.mjs over ROOT must exit 1 and print NEEDLE.
expect_dump_failure() {
  local name="$1" root="$2" needle="$3" out rc=0
  out="$(RENOVATE_ROOT="$root" node "$dump_mjs" 2>&1)" || rc=$?
  check_case "$name" 1 "$rc" "$needle" "$out"
  echo "ok   $name"
}

# test_dump_proto ROOT: preserve prototype-like migration names until Python validation.
test_dump_proto() {
  local root="$work/proto-renovate" out
  cp -R "$1" "$root"
  printf '%s\n' 'case "__proto__": return "dockerfile";' \
    >> "$root/dist/config/migrations/custom/match-managers-migration.js"
  out="$(RENOVATE_ROOT="$root" node "$dump_mjs")"
  python3 -I -c '
import json, sys
if json.loads(sys.argv[1])["managerRenames"]["matchManagers"].get("__proto__") != "dockerfile":
    raise SystemExit("prototype-like manager rename was silently dropped")
' "$out"
  echo "ok   dump-mjs-proto-preserved"
}

# test_dump_reads ROOT: refuse symlinks, non-files, oversized files and growth after fstat.
test_dump_reads() {
  local root="$1" out rc=0
  cp -R "$root" "$work/symlink-renovate"
  mv "$work/symlink-renovate/package.json" "$work/symlink-renovate/real.json"
  ln -s real.json "$work/symlink-renovate/package.json"
  expect_dump_failure "dump-mjs-symlink" "$work/symlink-renovate" "renovate_presets_dump: error:"
  cp -R "$root" "$work/nonfile-renovate"
  rm "$work/nonfile-renovate/package.json"
  mkdir "$work/nonfile-renovate/package.json"
  expect_dump_failure "dump-mjs-nonfile" "$work/nonfile-renovate" "expected regular file"
  cp -R "$root" "$work/oversize-renovate"
  python3 -I -c 'import pathlib, sys; pathlib.Path(sys.argv[1]).write_bytes(b" " * (8 * 1024 * 1024 + 1))' \
    "$work/oversize-renovate/package.json"
  expect_dump_failure "dump-mjs-oversize" "$work/oversize-renovate" "exceeds cap"
  cp -R "$root" "$work/growing-renovate"
  cat > "$work/grow.mjs" <<'JS'
import fs from 'node:fs';
import path from 'node:path';
const original = fs.fstatSync;
let first = true;
fs.fstatSync = (...args) => {
  const stat = original(...args);
  if (first) {
    first = false;
    fs.appendFileSync(path.join(process.env.RENOVATE_ROOT, 'package.json'), ' ');
  }
  return stat;
};
JS
  out="$(RENOVATE_ROOT="$work/growing-renovate" node --import "$work/grow.mjs" "$dump_mjs" 2>&1)" || rc=$?
  check_case "dump-mjs-growth" 1 "$rc" "grew while reading" "$out"
  echo "ok   dump-mjs-growth"
}

# test_dump_read_boundaries ROOT: accept the exact size cap and accumulate partial descriptor reads.
test_dump_read_boundaries() {
  local root="$1"
  cp -R "$root" "$work/at-cap-renovate"
  python3 -I - "$work/at-cap-renovate/package.json" <<'PY'
import pathlib
import sys

package = pathlib.Path(sys.argv[1])
package.write_bytes(package.read_bytes().ljust(8 * 1024 * 1024, b" "))
PY
  check_dump_positive "$work/at-cap-renovate"
  echo "ok   dump-mjs-at-cap"
  cat > "$work/short-reads.mjs" <<'JS'
import fs from 'node:fs';
const original = fs.readSync;
fs.readSync = (fd, buffer, offset, length, position) =>
  original(fd, buffer, offset, Math.min(length, 7), position);
JS
  check_dump_positive "$root" "$work/short-reads.mjs"
  echo "ok   dump-mjs-short-reads"
}

# test_dump_mjs: verify renovate_presets_dump.mjs against positive and broken synthetic dist trees.
test_dump_mjs() {
  local root="$work/fake-renovate" mig="dist/config/migrations/custom"
  write_fake_dist "$root"
  check_dump_positive "$root"
  test_dump_proto "$root"
  test_dump_reads "$root"
  test_dump_read_boundaries "$root"

  cp -R "$root" "$work/no-import-renovate"
  printf '%s\n' 'export const kind = "github-runner";' \
    > "$work/no-import-renovate/dist/modules/manager/github-actions/extract.js"
  expect_dump_failure "dump-mjs-stale-import-regex" "$work/no-import-renovate" \
    "DOCKER_IMPORT_RE may be stale"

  cp -R "$root" "$work/no-migration-renovate"
  rm "$work/no-migration-renovate/$mig/match-managers-migration.js"
  expect_dump_failure "dump-mjs-missing-migration" "$work/no-migration-renovate" \
    "match-managers-migration.js"

  cp -R "$root" "$work/zero-migration-renovate"
  printf '%s\n' 'export const unchanged = true;' \
    > "$work/zero-migration-renovate/$mig/enabled-managers-migration.js"
  expect_dump_failure "dump-mjs-zero-case-migration" "$work/zero-migration-renovate" \
    "yielded no manager renames"

  cp -R "$root" "$work/many-migrations"
  python3 -I - "$work/many-migrations/$mig/match-managers-migration.js" <<'PY'
import pathlib
import sys

pathlib.Path(sys.argv[1]).write_text(
    "\n".join(f'case "m{i}": return "n{i}";' for i in range(65)),
    encoding="utf-8",
)
PY
  expect_dump_failure "dump-mjs-over-max-renames" "$work/many-migrations" \
    "exceeds 64 manager renames"

  mkdir -p "$work/bad-renovate"
  expect_dump_failure "dump-mjs-missing-pkg" "$work/bad-renovate" "renovate_presets_dump: error:"
}

# 0. Horistes fetch self-test (no network) + dump.mjs unit test.
self_out="$(python3 -I "$check" --self-test 2>&1)"
check_case "horistes-self-test" 0 0 "renovate_presets: self-test ok" "$self_out"
echo "ok   horistes-self-test"
test_dump_mjs

write_base_repo "$BASE_REPO"

# 1. Baseline clean closure.
expect_preset_case "baseline-pass" 0 "renovate_presets: ok (renovate=44.234.0, horistes=offline" \
  '{"extends":["config:recommended"]}'
expect_preset_case "malformed-manager-renames" 1 "managerRenames must be an object" \
  '{"description":"ok"}' "{}" "$BASE_REPO" "" '[]'
expect_preset_case "missing-manager-rename-map" 1 "managerRenames must contain" \
  '{"description":"ok"}' "{}" "$BASE_REPO" "" '{"matchManagers":{}}'
expect_preset_case "malformed-manager-rename-map" 1 \
  "managerRenames['matchManagers'] must be an object" \
  '{"description":"ok"}' "{}" "$BASE_REPO" "" \
  '{"matchManagers":[],"enabledManagers":{}}'
expect_preset_case "invalid-manager-rename-name" 1 "has an invalid manager name" \
  '{"description":"ok"}' "{}" "$BASE_REPO" "" \
  '{"matchManagers":{"bad name":"npm"},"enabledManagers":{}}'
expect_preset_case "proto-manager-rename-source" 1 "has an invalid manager name" \
  '{"description":"ok"}' "{}" "$BASE_REPO" "" \
  '{"matchManagers":{"__proto__":"dockerfile"},"enabledManagers":{}}'
expect_preset_case "proto-manager-rename-target" 1 "has an invalid manager name" \
  '{"description":"ok"}' "{}" "$BASE_REPO" "" \
  '{"matchManagers":{},"enabledManagers":{"npm":"__proto__"}}'
RENAMES_64="$(python3 -I -c '
import json
print(json.dumps({
    "matchManagers": {f"m{i}": f"n{i}" for i in range(64)},
    "enabledManagers": {"regex": "custom.regex"},
}))
')"
expect_preset_case "manager-renames-at-cap" 0 "renovate_presets: ok" \
  '{"description":"ok"}' "{}" "$BASE_REPO" "" "$RENAMES_64"
RENAMES_65="$(python3 -I -c '
import json
print(json.dumps({
    "matchManagers": {f"m{i}": f"n{i}" for i in range(65)},
    "enabledManagers": {"regex": "custom.regex"},
}))
')"
expect_preset_case "manager-renames-over-cap" 1 "exceeds 64 entries" \
  '{"description":"ok"}' "{}" "$BASE_REPO" "" "$RENAMES_65"

# 2. Override & redirect keys (all exit 3).
expect_preset_case "override-datasource" 3 "packageRules[0]: key 'overrideDatasource' is not allowed on a Docker-reachable rule" \
  '{"packageRules":[{"matchDatasources":["docker"],"overrideDatasource":"npm"}]}'
expect_preset_case "override-package-name-unscoped" 3 "packageRules[0]: key 'overridePackageName' is not allowed on a Docker-reachable rule" \
  '{"packageRules":[{"overridePackageName":"x"}]}'
expect_preset_case "rule-registry-urls" 3 "packageRules[0]: key 'registryUrls' is not allowed on a Docker-reachable rule" \
  '{"packageRules":[{"registryUrls":["https://ghcr.io"]}]}'
expect_preset_case "top-registry-aliases" 3 "top-level key 'registryAliases' is not allowed" \
  '{"registryAliases":{"a":"b"}}'

# gomod block: only the range strategy of Go vulnerability fixes (horistes PR 275) passes.
expect_preset_case "gomod-vulnerability-range" 0 "renovate_presets: ok" \
  '{"gomod":{"vulnerabilityAlerts":{"rangeStrategy":"auto"}}}'
expect_preset_case "gomod-package-rules" 3 "key 'gomod' has unmodeled subkeys" \
  '{"gomod":{"packageRules":[{"enabled":false}]}}'
expect_preset_case "gomod-vulnerability-enabled" 3 "key 'vulnerabilityAlerts' has unmodeled subkeys" \
  '{"gomod":{"vulnerabilityAlerts":{"enabled":false}}}'

# 3. enabled: false refusals (all exit 3).
expect_preset_case "disable-docker-datasource" 3 "packageRules[0]: key 'enabled' is false on a Docker-reachable rule" \
  '{"packageRules":[{"matchDatasources":["docker"],"enabled":false}]}'
expect_preset_case "disable-nonliteral-datasource" 3 "packageRules[0]: key 'enabled' is false on a Docker-reachable rule" \
  '{"packageRules":[{"matchDatasources":["!npm"],"enabled":false}]}'
expect_preset_case "disable-dockerfile-manager" 3 "packageRules[0]: key 'enabled' is false on a Docker-reachable rule" \
  '{"packageRules":[{"matchManagers":["dockerfile"],"enabled":false}]}'
expect_preset_case "disable-stage-deptype" 3 "packageRules[0]: key 'enabled' is false on a Docker-reachable rule" \
  '{"packageRules":[{"matchDepTypes":["stage"],"enabled":false}]}'
expect_preset_case "disable-mixed-datasource" 3 "packageRules[0]: key 'enabled' is false on a Docker-reachable rule" \
  '{"packageRules":[{"matchDatasources":["npm","docker"],"enabled":false}]}'
expect_preset_case "disable-mixed-manager" 3 "packageRules[0]: key 'enabled' is false on a Docker-reachable rule" \
  '{"packageRules":[{"matchManagers":["npm","dockerfile"],"enabled":false}]}'
expect_preset_case "disable-mixed-deptype" 3 "packageRules[0]: key 'enabled' is false on a Docker-reachable rule" \
  '{"packageRules":[{"matchDepTypes":["github-runner","stage"],"enabled":false}]}'
expect_preset_case "top-enabled-false" 3 "top-level key 'enabled' is false" \
  '{"enabled":false}'

REPO_DEPTYPE="$work/repo-deptype"
write_base_repo "$REPO_DEPTYPE" '{
  "customManagers": [{
    "customType": "regex",
    "managerFilePatterns": ["tools/ci/tool-versions.env"],
    "matchStrings": ["IMG=(?<depName>renovate/renovate):(?<currentValue>[^@\\s]+)\\n"],
    "datasourceTemplate": "docker",
    "depTypeTemplate": "github-runner"
  }]
}'
expect_preset_case "disable-deptype-used-by-repo-docker-mgr" 3 \
  "packageRules[0]: key 'enabled' is false on a Docker-reachable rule" \
  '{"packageRules":[{"matchDepTypes":["github-runner"],"enabled":false}]}' \
  "{}" "$REPO_DEPTYPE"

REPO_DYN_DEPTYPE="$work/repo-dyn-deptype"
write_base_repo "$REPO_DYN_DEPTYPE" '{
  "customManagers": [{
    "customType": "regex",
    "managerFilePatterns": ["tools/ci/tool-versions.env"],
    "matchStrings": ["IMG=(?<depName>renovate/renovate):(?<currentValue>[^@\\s]+)\\n"],
    "datasourceTemplate": "docker",
    "depTypeTemplate": "{{depType}}"
  }]
}'
expect_preset_case "disable-deptype-with-templated-repo-mgr" 3 \
  "packageRules[0]: key 'enabled' is false on a Docker-reachable rule" \
  '{"packageRules":[{"matchDepTypes":["github-runner"],"enabled":false}]}' \
  "{}" "$REPO_DYN_DEPTYPE"

# 4. Exit 0 exclusion boundaries.
expect_preset_case "exclude-disabled-maven-manager" 0 "excluded=4 (accepted=3, manager=1)" \
  '{"packageRules":[{"matchManagers":["maven"],"enabled":false}]}'
expect_preset_case "exclude-github-runner-deptype" 0 "excluded=4 (accepted=3, depType=1)" \
  '{"packageRules":[{"matchDepTypes":["github-runner"],"matchManagers":["github-actions"],"enabled":false}]}'
expect_preset_case "exclude-maven-datasource" 0 "excluded=4 (accepted=3, datasource=1)" \
  '{"packageRules":[{"matchDatasources":["maven"],"enabled":false}]}'
expect_preset_case "renamed-regex-manager-refused" 3 \
  "key 'enabled' is false on a Docker-reachable rule" \
  '{"packageRules":[{"matchManagers":["regex"],"enabled":false}]}'
expect_preset_case "unrenamed-npm-manager-excluded" 0 "excluded=4 (accepted=3, manager=1)" \
  '{"packageRules":[{"matchManagers":["npm"],"enabled":false}]}'

REPO_RENAMED_ENABLED="$work/repo-renamed-enabled"
write_base_repo "$REPO_RENAMED_ENABLED" '{"enabledManagers":["regex"]}'
expect_preset_case "renamed-enabled-manager-refused" 3 \
  "key 'enabled' is false on a Docker-reachable rule" \
  '{"packageRules":[{"matchManagers":["custom.regex"],"enabled":false}]}' \
  "{}" "$REPO_RENAMED_ENABLED"

# 5. Preset customManagers.
expect_preset_case "preset-cm-docker" 3 "customManagers[0]: key 'datasourceTemplate' ('docker')" \
  '{"customManagers":[{"customType":"regex","managerFilePatterns":["a"],"matchStrings":["(?<depName>x)"],"datasourceTemplate":"docker"}]}'
expect_preset_case "preset-cm-absent-ds" 3 "customManagers[0]: key 'datasourceTemplate' (None)" \
  '{"customManagers":[{"customType":"regex","managerFilePatterns":["a"],"matchStrings":["(?<depName>x)"]}]}'
expect_preset_case "preset-cm-templated-ds" 3 "customManagers[0]: key 'datasourceTemplate' ('{{datasource}}')" \
  '{"customManagers":[{"customType":"regex","managerFilePatterns":["a"],"matchStrings":["(?<depName>x)"],"datasourceTemplate":"{{datasource}}"}]}'
expect_preset_case "preset-cm-github-tags-pass" 0 "renovate_presets: ok" \
  '{"customManagers":[{"customType":"regex","managerFilePatterns":["a"],"matchStrings":["(?<depName>x)"],"datasourceTemplate":"github-tags"}]}'

# 6. Disallowed preset forms & ignorePresets.
expect_preset_case "preset-form-other-github" 3 "non-built-in preset 'github>someone/else' is refused" \
  '{"extends":["github>someone/else"]}'
expect_preset_case "preset-form-local" 3 "non-built-in preset 'local>x/y' is refused" \
  '{"extends":["local>x/y"]}'
expect_preset_case "preset-form-parameterized" 3 "templated or parameterized preset 'config:recommended(a)' is refused" \
  '{"extends":["config:recommended(a)"]}'
expect_preset_case "preset-form-template" 3 "templated or parameterized preset '{{x}}' is refused" \
  '{"extends":["{{x}}"]}'
expect_preset_case "preset-form-missing" 3 "unresolved preset 'group:missing'" \
  '{"extends":["group:missing"]}'

REPO_IGNORE_PRESETS="$work/repo-ignore-presets"
write_base_repo "$REPO_IGNORE_PRESETS" '{"ignorePresets":[":prHourlyLimit2"]}'
expect_preset_case "repo-ignore-presets" 3 "renovate.json: key 'ignorePresets' at ignorePresets is refused" \
  '{"description":"ok"}' "{}" "$REPO_IGNORE_PRESETS"

expect_preset_case "preset-ignore-presets" 3 "key 'ignorePresets' at ignorePresets is refused" \
  '{"ignorePresets":[":prHourlyLimit2"]}'

# 7. Unknown keys & top-level manager blocks.
expect_preset_case "unknown-top-key" 3 "unknown top-level key 'mysteryTopOption'" \
  '{"mysteryTopOption":true}'
expect_preset_case "unknown-rule-key" 3 "packageRules[0]: unknown rule key 'mysteryRuleOption'" \
  '{"packageRules":[{"mysteryRuleOption":1}]}'
# updateNotScheduled (Renovate 44.234.0: boolean, branch stage) only decides whether branches
# update outside the schedule: accepted, and it never makes a forbidden Docker key pass.
expect_preset_case "rule-key-update-not-scheduled" 0 "renovate_presets: ok" \
  '{"packageRules":[{"matchManagers":["npm"],"updateNotScheduled":false}]}'
# replacementVersionTemplate (Renovate 45.53.0: string, compiled into the replacement version only when
# replacementVersion is unset) names no image: accepted, and it never makes a forbidden Docker key pass.
expect_preset_case "rule-key-replacement-version-template" 0 "renovate_presets: ok" \
  '{"packageRules":[{"matchDatasources":["docker"],"matchPackageNames":["a/b"],"replacementName":"c/d","replacementVersionTemplate":"{{{currentValue}}}"}]}'
expect_preset_case "rule-key-replacement-version-template-misspelt" 3 "unknown rule key 'replacementVersionTemplates'" \
  '{"packageRules":[{"matchManagers":["npm"],"replacementVersionTemplates":"x"}]}'
expect_preset_case "replacement-version-template-forbidden-docker-key" 3 "packageRules[0]: key 'overridePackageName' is not allowed on a Docker-reachable rule" \
  '{"packageRules":[{"replacementVersionTemplate":"x","overridePackageName":"x"}]}'
expect_preset_case "rule-enabled-not-boolean" 1 "packageRules[0]: key 'enabled' must be a boolean" \
  '{"packageRules":[{"matchManagers":["npm"],"enabled":"false"}]}'
expect_preset_case "update-not-scheduled-not-boolean" 1 "packageRules[0]: key 'updateNotScheduled' must be a boolean" \
  '{"packageRules":[{"matchManagers":["npm"],"updateNotScheduled":"false"}]}'
expect_preset_case "update-not-scheduled-forbidden-docker-key" 3 "packageRules[0]: key 'overridePackageName' is not allowed on a Docker-reachable rule" \
  '{"packageRules":[{"updateNotScheduled":false,"overridePackageName":"x"}]}'
# Keys of the shared automerge preset. A file name is no proof that a rule spares Docker images, and
# only the strict filter keeps a release that still waits out of the proposals.
expect_preset_case "top-key-platform-automerge" 0 "renovate_presets: ok" \
  '{"platformAutomerge":false}'
expect_preset_case "top-key-internal-checks-filter" 0 "renovate_presets: ok" \
  '{"internalChecksFilter":"strict"}'
for filter in '"none"' '"flexible"' 'null'; do
  expect_preset_case "internal-checks-filter-${filter//\"/}" 3 "github>plurano/horistes: key 'internalChecksFilter' at internalChecksFilter must be 'strict'" \
    "{\"internalChecksFilter\":$filter}"
done
# renovate.json and its rules merge after the presets, so a looser filter there would win.
i=0
for extra in '{"internalChecksFilter":"none"}' '{"packageRules":[{"matchManagers":["npm"],"internalChecksFilter":"flexible"}]}' \
  '{"npm":{"internalChecksFilter":null}}'; do
  i=$((i + 1))
  write_base_repo "$work/repo-filter-$i" "$extra"
  expect_preset_case "repo-internal-checks-filter-$i" 3 "renovate.json: key 'internalChecksFilter' at" \
    '{"internalChecksFilter":"strict"}' '{}' "$work/repo-filter-$i"
done
write_base_repo "$work/repo-filter-strict" '{"internalChecksFilter":"strict"}'
expect_preset_case "repo-internal-checks-filter-strict" 0 "renovate_presets: ok" '{}' '{}' "$work/repo-filter-strict"
for key in automerge platformAutomerge; do
  expect_preset_case "top-$key-not-boolean" 1 "key '$key' must be a boolean" "{\"$key\":\"false\"}"
done
# Majors stay manual: a preset may grant automerge only to listed non-major update types.
expect_preset_case "top-automerge-false" 0 "renovate_presets: ok" '{"automerge":false}'
expect_preset_case "top-automerge-true" 3 "top-level key 'automerge' is true for major updates too" '{"automerge":true}'
beyond="packageRules[0]: key 'automerge' is true beyond the non-major update types"
expect_preset_case "rule-automerge-major" 3 "$beyond" \
  '{"packageRules":[{"matchUpdateTypes":["minor","major"],"automerge":true}]}'
for update_type in replacement rollback bump lockFileMaintenance; do
  expect_preset_case "rule-automerge-$update_type" 3 "$beyond" \
    "{\"packageRules\":[{\"matchUpdateTypes\":[\"minor\",\"$update_type\"],\"automerge\":true}]}"
done
expect_preset_case "rule-automerge-every-type" 3 "$beyond" \
  '{"packageRules":[{"matchManagers":["npm"],"automerge":true}]}'
expect_preset_case "rule-automerge-inherited-major" 3 "$beyond" \
  '{"packageRules":[{"extends":["monorepo:major"],"matchUpdateTypes":["minor"],"automerge":true}]}' \
  '{"monorepo":{"major":{"matchUpdateTypes":["major"]}}}'
expect_preset_case "rule-automerge-inherited-grant" 3 "$beyond" \
  '{"packageRules":[{"extends":["monorepo:merge"],"matchManagers":["npm"]}]}' \
  '{"monorepo":{"merge":{"automerge":true}}}'
expect_preset_case "rule-automerge-major-false" 0 "renovate_presets: ok" \
  '{"packageRules":[{"matchUpdateTypes":["major"],"automerge":false}]}'
expect_preset_case "rule-automerge-non-major" 0 "renovate_presets: ok" \
  '{"packageRules":[{"matchUpdateTypes":["minor","patch","digest","pin","pinDigest"],"automerge":true}]}'
expect_preset_case "rule-key-automerge" 0 "renovate_presets: ok" \
  '{"packageRules":[{"matchUpdateTypes":["minor"],"automerge":true}]}'
expect_preset_case "rule-automerge-not-boolean" 1 "packageRules[0]: key 'automerge' must be a boolean" \
  '{"packageRules":[{"matchUpdateTypes":["minor"],"automerge":"true"}]}'
expect_preset_case "rule-key-match-file-names" 0 "renovate_presets: ok" \
  '{"packageRules":[{"matchFileNames":["docs/x.json"],"automerge":false}]}'
expect_preset_case "match-file-names-disable" 3 "packageRules[0]: key 'enabled' is false on a Docker-reachable rule" \
  '{"packageRules":[{"matchFileNames":["docs/x.json"],"enabled":false}]}'
# A disabling rule of the shared preset passes with every listed name and the exact scope. The preset
# may add plain names and reorder the list; a removed or changed name, a pattern as added name,
# another scope, another matcher or another key is refused.
# disable_variants MATCHERS_JSON: print VERDICT, NAME and packageRules JSON per line, the listed rule first.
disable_variants() {
  python3 -I -c '
import json, sys
base = json.loads(sys.argv[1])
def emit(verdict, name, matchers, **extra):
    rule = {"description": "x", **matchers, **{"enabled": False, **extra}}
    print(verdict, name, json.dumps({"packageRules": [rule]}, separators=(",", ":")))
emit("pass", "exact", base)
emit("enabled", "enabled", base, enabled=True)
names_key = "matchPackageNames" if "matchPackageNames" in base else "matchFileNames"
added = {
    "matchPackageNames": ["renovate", "@scope/name", "mirror.gcr.io/library/postgres", "quay.io/owner/repo/**",
                          "postgres", "Docker.io/owner/repo/**", "owner/repo/**"],
    "matchFileNames": ["Dockerfile", "deploy/other/Dockerfile"],
}
wide = {
    "matchPackageNames": ["", "*", "**", "/**", "/./", "/x/i", "!postgres", "postgres*", "library/*",
                          "library/**", "a/**/b", "a/b/***", "a/b/", "a/b\n", "ghcr.io/owner/**",
                          "docker.io/library/**", "Localhost/app/**", "a/b/../**", "a/b/../../**", "a/./b",
                          "x/../postgres", "a/b/..", "a/b/."],
    "matchFileNames": ["", "*", "**", "**/Dockerfile", "deploy/**", "/x/", "!Dockerfile", "deploy/", "Dockerfile\n",
                       "x/../Dockerfile", "./Dockerfile", "deploy/./Dockerfile", ".", "..", "deploy/.."],
}
names = base[names_key]
for index, entry in enumerate(added[names_key]):
    emit("pass", f"plus-{index}", {**base, names_key: [*names, entry]})
emit("pass", "plus-all", {**base, names_key: [*added[names_key], *names]})
emit("pass", "reordered", {**base, names_key: names[::-1]})
# The grammar of added names depends on the key alone: the two rules without a scope cover both keys.
for index, entry in enumerate(wide[names_key] if len(base) == 1 else []):
    emit("refused", f"wide-{index}", {**base, names_key: [*names, entry]})
emit("refused", "not-text", {**base, names_key: [*names, 3]})
for index in range(len(names)):
    rest = [*names[:index], *names[index + 1 :]]
    emit("refused", f"lacks-{index}", {**base, names_key: rest})
emit("refused", "swapped", {**base, names_key: [*names[1:], added[names_key][0]]})
two_files = {".devcontainer/devcontainer.json", ".devcontainer/Dockerfile.praetor"}
for key in base:
    # Without its scope the longer file list is the two-file rule with added names.
    verdict = "pass" if key == "matchRepositories" and two_files.issubset(names) else "refused"
    emit(verdict, "without-" + key, {k: v for k, v in base.items() if k != key})
    if key != names_key:
        emit("refused", "scope-added-" + key, {**base, key: [*base[key], "npm"]})
        emit("refused", "scope-removed-" + key, {**base, key: base[key][:-1]})
        emit("refused", "scope-changed-" + key, {**base, key: ["*", *base[key][1:]]})
emit("refused", "scope-repositories", {**base, "matchRepositories": ["!x/y"]})
emit("refused", "other-matcher", {**base, "matchDepNames": ["postgres"]})
emit("refused", "redirect", base, overridePackageName="x")
emit("refused", "extends", base, extends=["monorepo:clean"])
' "$1"
}
# The planted rule stands in for the live rule of its kind; the other required rules stay in place.
# The scoped file list replaces the two-file rule, and the reuse rule is not required.
declare -A other_rules=(
  [engine]='files reserved' [files]='engine reserved' [managed]='engine reserved'
  [reuse]='engine files reserved' [reserved]='engine files'
)
declare -A provides=([engine]='engine packages' [files]='engine files' [reserved]='reserved registries')
for accepted in engine files managed reuse reserved; do
  read -r -a others <<<"${other_rules[$accepted]}"
  count=$((${#others[@]} + 1))
  variants=$(disable_variants "${accepted_rules[$accepted]}")
  while read -r verdict variant rules <&3; do
    want=3 needle="packageRules[0]: key 'enabled' is false on a Docker-reachable rule"
    if [ "$verdict" = pass ]; then
      want=0 needle="rules=$count, excluded=$count (accepted=$count)"
    elif [[ "$rules" == *'"matchRepositories"'* ]]; then
      # matchRepositories passes only inside an accepted scope: any other rule with it has an unknown key.
      needle="packageRules[0]: unknown rule key 'matchRepositories'"
    elif [ "$verdict" = enabled ]; then
      needle="required disabling rule for ${provides[$accepted]} is missing"
    fi
    STUB_REQUIRED="$(required_rules "${others[@]}")" \
      expect_preset_case "accepted-disable-$accepted-$variant" "$want" "$needle" "$rules"
  done 3<<<"$variants"
done
# Each required rule has to be there. The message names the first one that is missing.
while IFS='|' read -r name missing present; do
  read -r -a others <<<"$present"
  STUB_REQUIRED="$(required_rules "${others[@]}")" expect_preset_case "required-$name" 3 \
    "refused: github>plurano/horistes: required disabling rule for $missing is missing" '{}'
done <<'EOF'
no-engine|engine packages|files managed reuse reserved
no-files|engine files|engine reuse reserved
no-reserved|reserved registries|engine files managed reuse
none|engine packages|
EOF
STUB_REQUIRED="$(required_rules engine files managed reuse reserved)" expect_preset_case "required-all" 0 \
  "rules=5, excluded=5 (accepted=5)" '{}'
# An accepted set is refused while the repository pins an image it would disable: a package list by the
# image name, a set without one by the file that holds the pin, never as an empty list that passes.
# expect_pinned_case NAME WANT_RC NEEDLE ACCEPTED_KEY IMAGE_NAME [MARKER [FILE [VARIANT]]]: judge that rule,
# or its passing VARIANT of disable_variants instead of the exact one, with IMAGE_NAME
# pinned in FILE between two images no accepted list names, so every pin has to be read.
expect_pinned_case() {
  local repo="$work/repo-pinned-$1" rule file="${7:-Dockerfile}"
  write_base_repo "$repo"
  mkdir -p "$repo/$(dirname "$file")"
  {
    printf '%s' "${6:-}"
    printf "FROM %s:1@sha256:$DIGEST\n" quay.io/first/app "$5" quay.io/last/app
  } > "$repo/$file"
  (cd "$repo" && git add -- "$file")
  rule="$(disable_variants "${accepted_rules[$4]}" | sed -n "s/^pass ${8:-exact} //p")"
  expect_preset_case "pinned-$1" "$2" "$3" "$rule" '{}' "$repo"
}
while read -r name accepted image; do
  expect_pinned_case "$name" 3 "packageRules[0]: key 'enabled' is false for image pin" "$accepted" "$image"
done <<'EOF'
engine-name engine tekmora/praetor
engine-hub-host engine docker.io/tekmora/praetor
engine-mixed-case-hub-host engine Docker.io/tekmora/praetor
engine-path engine tekmora/praetor/cli
engine-old-owner engine cordanallm/praetor
engine-module-path engine github.com/tekmora/praetor
reserved-localhost reserved localhost:5000/team/app
reserved-localhost-no-port reserved localhost/app
reserved-suffix reserved registry.test:5000/app
reserved-upper-case reserved Registry.INVALID/app
reserved-example reserved registry.example.com/app
EOF
while read -r name accepted image; do
  expect_pinned_case "$name" 0 "excluded=4 (accepted=4)" "$accepted" "$image"
done <<'EOF'
engine-longer-name engine tekmora/praetor-tools
engine-other-host engine ghcr.io/tekmora/praetor
reserved-real-host reserved ghcr.io/example.com/app
reserved-similar-host reserved localhost.lan:5000/app
files-other-path files quay.io/middle/app
managed-other-path managed quay.io/middle/app
reuse-other-path reuse quay.io/middle/app
EOF
while read -r name accepted file; do
  expect_pinned_case "$name" 3 "for image pin 'quay.io/first/app' in '$file'" "$accepted" quay.io/middle/app '' "$file"
done <<'EOF'
files-dockerfile files .devcontainer/Dockerfile.praetor
files-upper-case files .devcontainer/DOCKERFILE.praetor
managed-dockerfile managed .devcontainer/Dockerfile.praetor
managed-workflow managed .github/workflows/praetor-docs.yml
managed-last-name managed tools/markdownlint/package.json
reuse-workflow reuse .github/workflows/reuse.yml
EOF
while read -r name accepted file; do
  expect_pinned_case "$name" 0 "excluded=4 (accepted=4)" "$accepted" quay.io/middle/app '' "$file"
done <<'EOF'
managed-longer-path managed sub/.devcontainer/Dockerfile.praetor
reuse-similar-name reuse .github/workflows/reuse.yaml
EOF
# A name the preset adds is judged against the pins as well.
# Plain names count in every spelling of a Docker Hub image.
while read -r name image variant; do
  expect_pinned_case "added-$name" 3 "packageRules[0]: key 'enabled' is false for image pin" \
    engine "$image" '' Dockerfile "$variant"
done <<'EOF'
mirror-name mirror.gcr.io/library/postgres plus-2
mirror-name-bare-pin postgres plus-2
bare-name postgres plus-4
bare-name-hub-pin docker.io/library/postgres plus-4
subtree quay.io/owner/repo/app plus-3
hub-subtree owner/repo/app plus-5
mixed-case-hub-host Docker.io/library/postgres plus-4
mixed-case-mirror-host Mirror.GCR.io/library/postgres plus-2
mixed-case-hub-subtree DOCKER.IO/owner/repo/app plus-5
EOF
while read -r name image variant; do
  expect_pinned_case "added-$name" 0 "excluded=4 (accepted=4)" engine "$image" '' Dockerfile "$variant"
done <<'EOF'
longer-name quay.io/owner/repository plus-3
other-owner bitnami/repo/app plus-5
EOF
expect_pinned_case "added-file" 3 "for image pin 'quay.io/first/app' in 'deploy/other/Dockerfile'" \
  files quay.io/middle/app '' deploy/other/Dockerfile plus-1
expect_pinned_case "record-file" 0 "excluded=4 (accepted=4)" reserved localhost:5000/app $'# image-pin-check: record\n'
expect_preset_case "top-docker-manager-block" 3 "top-level Docker-capable manager block 'dockerfile' is not allowed" \
  '{"dockerfile":{"enabled":false}}'
expect_preset_case "top-enabled-managers" 3 "top-level key 'enabledManagers' is not allowed" \
  '{"enabledManagers":["npm"]}'

# 7a. A preset cannot disable the top-level release wait unless the repository overrides it.
expect_preset_case "top-age-null" 3 "top-level minimumReleaseAge None disables the release wait" \
  '{"minimumReleaseAge":null}'
expect_preset_case "top-age-zero" 3 "top-level minimumReleaseAge '0 days' disables the release wait" \
  '{"minimumReleaseAge":"0 days"}'
expect_preset_case "top-age-positive" 0 "renovate_presets: ok" \
  '{"minimumReleaseAge":"3 days"}'
REPO_TOP_AGE="$work/repo-top-age"
write_base_repo "$REPO_TOP_AGE" '{"minimumReleaseAge":"3 days"}'
expect_preset_case "top-age-repo-override" 0 "renovate_presets: ok" \
  '{"minimumReleaseAge":null}' "{}" "$REPO_TOP_AGE"
expect_preset_case "top-age-invalid-type" 1 "minimumReleaseAge must be string or null" \
  '{"minimumReleaseAge":3}'

# 7b. The shared preset may delegate the wait to npm. Keep the wait itself mandatory.
expect_preset_case "top-age-sync" 0 "renovate_presets: ok" \
  '{"minimumReleaseAge":"3 days","minimumReleaseAgePackageManagerSync":true}'
expect_preset_case "top-age-sync-disabled" 3 "minimumReleaseAgePackageManagerSync must be true" \
  '{"minimumReleaseAgePackageManagerSync":false}'
expect_preset_case "top-age-sync-number" 3 "minimumReleaseAgePackageManagerSync must be true" \
  '{"minimumReleaseAgePackageManagerSync":1}'
expect_preset_case "top-age-sync-zero" 3 "disables the release wait" \
  '{"minimumReleaseAge":"0 days","minimumReleaseAgePackageManagerSync":true}'
expect_preset_case "rule-age-sync" 3 "unknown rule key 'minimumReleaseAgePackageManagerSync'" \
  '{"packageRules":[{"matchManagers":["dockerfile"],"minimumReleaseAgePackageManagerSync":true}]}'

# Check after walking all top-level presets. Only the repository can override their wait.
sync_only='{"minimumReleaseAgePackageManagerSync":true}'
sync_error="sync requires a positive top-level minimumReleaseAge"
expect_preset_case "sync-missing-age" 3 "$sync_error" "$sync_only"
expect_preset_case "sync-inherited-age" 0 "renovate_presets: ok" \
  '{"extends":["config:recommended"],"minimumReleaseAgePackageManagerSync":true}' \
  '{"config":{"recommended":{"minimumReleaseAge":"3 days"}}}'
expect_preset_case "sync-repo-age" 0 "renovate_presets: ok" "$sync_only" "{}" "$REPO_TOP_AGE"
expect_preset_case "sync-rule-only-age" 3 "$sync_error" \
  '{"minimumReleaseAgePackageManagerSync":true,"packageRules":[{"matchManagers":["npm"],"minimumReleaseAge":"3 days"}]}'
expect_preset_case "sync-negative-age" 3 "$sync_error" \
  '{"minimumReleaseAgePackageManagerSync":true,"minimumReleaseAge":"-1 day"}'
expect_preset_case "sync-malformed-age" 3 "$sync_error" \
  '{"minimumReleaseAgePackageManagerSync":true,"minimumReleaseAge":"later"}'
# Renovate trims each spec before ms applies its 100-character limit.
printf -v limit_wait '1%95sdays' ''
expect_preset_case "sync-limit-age" 0 "renovate_presets: ok" \
  "{\"minimumReleaseAgePackageManagerSync\":true,\"minimumReleaseAge\":\" $limit_wait \"}"
expect_preset_case "sync-over-limit-age" 3 "$sync_error" \
  "{\"minimumReleaseAgePackageManagerSync\":true,\"minimumReleaseAge\":\"1 ${limit_wait:1}\"}"

# Renovate turns whole months into days before applying the ms length limit.
printf -v month_wait '1%95smonth' ''
expect_preset_case "sync-long-month" 0 "renovate_presets: ok" \
  "{\"minimumReleaseAgePackageManagerSync\":true,\"minimumReleaseAge\":\"$month_wait\"}"
expect_preset_case "sync-long-months" 0 "renovate_presets: ok" \
  "{\"minimumReleaseAgePackageManagerSync\":true,\"minimumReleaseAge\":\"${month_wait}s\"}"
expect_preset_case "sync-zero-months" 3 "disables the release wait" \
  '{"minimumReleaseAgePackageManagerSync":true,"minimumReleaseAge":"0 months"}'

# Keep JSON quotes out of directory names on Windows.
for disabled in 'null:null' 'zero:"0 days"' 'empty:""'; do
  label=${disabled%%:*}
  override=${disabled#*:}
  repo="$work/repo-disabled-$label"
  write_base_repo "$repo" "{\"minimumReleaseAge\":$override}"
  expect_preset_case "sync-disabled-$label" 3 "$sync_error" \
    '{"minimumReleaseAgePackageManagerSync":true,"minimumReleaseAge":"3 days"}' "{}" "$repo"
done

# 8. Nested extends inside packageRules and disallowed nested extends.
expect_preset_case "nested-rule-extends-refused" 3 "packageRules[0]: key 'enabled' is false on a Docker-reachable rule" \
  '{"packageRules":[{"extends":["monorepo:x"]}]}' \
  '{"monorepo":{"x":{"matchDatasources":["docker"],"enabled":false}}}'
expect_preset_case "chained-rule-preset-extends-refused" 3 \
  "packageRules[0]: key 'enabled' is false on a Docker-reachable rule" \
  '{"packageRules":[{"extends":["grp:a"]}]}' \
  '{"grp":{"a":{"extends":["grp:b"]},"b":{"matchDatasources":["docker"],"enabled":false}}}'
expect_preset_case "chained-rule-preset-extends-pass" 0 \
  "excluded=4 (accepted=3, datasource=1)" \
  '{"packageRules":[{"extends":["grp:a"]}]}' \
  '{"grp":{"a":{"extends":["grp:b"]},"b":{"matchDatasources":["maven"],"enabled":false}}}'
expect_preset_case "rule-union-keeps-docker" 3 \
  "packageRules[0]: key 'enabled' is false on a Docker-reachable rule" \
  '{"packageRules":[{"extends":["grp:d"],"matchDatasources":["npm"],"enabled":false}]}' \
  '{"grp":{"d":{"matchDatasources":["docker"]}}}'
expect_preset_case "rule-union-non-docker-pass" 0 \
  "excluded=4 (accepted=3, datasource=1)" \
  '{"packageRules":[{"extends":["grp:n"],"matchDatasources":["npm"],"enabled":false}]}' \
  '{"grp":{"n":{"matchDatasources":["maven"]}}}'
expect_preset_case "nested-extends-outside-rules" 3 "key 'extends' at vulnerabilityAlerts.extends is outside allowed contexts" \
  '{"vulnerabilityAlerts":{"extends":["config:recommended"]}}'

REPO_RULE_EXTENDS="$work/repo-rule-extends"
write_base_repo "$REPO_RULE_EXTENDS" '{"packageRules":[{"matchPackageNames":["x"],"extends":["monorepo:bad"]}]}'
expect_preset_case "repo-rule-extends-refused" 3 \
  "renovate.json packageRules[0]: key 'enabled' is false on a Docker-reachable rule" \
  '{"extends":["config:recommended"]}' \
  '{"monorepo":{"bad":{"matchDatasources":["docker"],"enabled":false}}}' \
  "$REPO_RULE_EXTENDS"

REPO_RULE_EXTENDS_CLEAN="$work/repo-rule-extends-clean"
write_base_repo "$REPO_RULE_EXTENDS_CLEAN" '{"packageRules":[{"matchPackageNames":["x"],"extends":["monorepo:clean"]}]}'
expect_preset_case "repo-rule-extends-pass" 0 \
  "renovate_presets: ok" \
  '{"extends":["config:recommended"]}' \
  "{}" \
  "$REPO_RULE_EXTENDS_CLEAN"

REPO_RULE_EXTENDS_EXCLUDED="$work/repo-rule-extends-excluded"
write_base_repo "$REPO_RULE_EXTENDS_EXCLUDED" '{"packageRules":[{"matchPackageNames":["x"],"extends":["grp:non-docker"]}]}'
expect_preset_case "repo-rule-extends-excluded" 0 \
  "excluded=4 (accepted=3, datasource=1)" \
  '{"extends":["config:recommended"]}' \
  '{"grp":{"non-docker":{"matchDatasources":["maven"],"enabled":false}}}' \
  "$REPO_RULE_EXTENDS_EXCLUDED"

# 9. Cycle safety & MAX_PRESETS cap.
expect_preset_case "cycle-clean" 0 "renovate_presets: ok" \
  '{"extends":["cyc:a"]}' \
  '{"cyc":{"a":{"extends":["cyc:b"]},"b":{"extends":["cyc:a"]}}}'
expect_preset_case "cycle-refused" 3 "cyc:b packageRules[0]: key 'enabled' is false on a Docker-reachable rule" \
  '{"extends":["cyc:a"]}' \
  '{"cyc":{"a":{"extends":["cyc:b"]},"b":{"extends":["cyc:a"],"packageRules":[{"matchDatasources":["docker"],"enabled":false}]}}}'

OVER_DIR="$work/case-over-max-presets"
mkdir -p "$OVER_DIR"
python3 -I -c '
import json, pathlib, sys
d = pathlib.Path(sys.argv[1])
chain = {f"p{i}": ({"extends": [f"big:p{i+1}"]} if i < 4096 else {"description": "end"}) for i in range(4097)}
dump = {
    "renovateVersion": "44.234.0",
    "node": "v24.22.2",
    "groups": {"default": {"semanticCommits": {"semanticCommits": "enabled"}}, "big": chain},
    "dockerManagers": ["dockerfile"],
    "depTypeEmitters": {
        "github-runner": [
            "modules/manager/github-actions/dep-types.js",
            "modules/manager/github-actions/extract.js",
        ],
        "php2shell-runtime": ["config/presets/internal/security.preset.js"],
    },
    "managerRenames": {
        "matchManagers": {"regex": "custom.regex"},
        "enabledManagers": {"regex": "custom.regex", "yarn": "npm"},
    },
}
(d / "dump.json").write_text(json.dumps(dump), encoding="utf-8")
(d / "horistes.json").write_text(json.dumps({"extends": ["big:p0"]}), encoding="utf-8")
' "$OVER_DIR"
over_rc=0
over_out="$(run_bounded 15 python3 -I "$check" \
  --dump "$OVER_DIR/dump.json" \
  --horistes "$OVER_DIR/horistes.json" \
  --repo-root "$BASE_REPO" 2>&1)" || over_rc=$?
check_case "over-max-presets" 1 "$over_rc" "exceeds MAX_PRESETS (4096)" "$over_out"
echo "ok   over-max-presets"

# 10. ignorePaths shape & segment collision with tracked pins / Docker customManagers.
expect_preset_case "ignorepaths-bad-shape" 3 "ignorePaths[0]: key 'ignorePaths' entry 'src/**'" \
  '{"ignorePaths":["src/**"]}'
n=0
for shape in '**/a/../**' '**/./a/**' '**/a//b/**' '**/a/*/**' '**/a/**/b/**' '**/a/b' '**//**' '**/**'; do
  n=$((n + 1))
  expect_preset_case "ignorepaths-bad-shape-$n" 3 "ignorePaths[0]: key 'ignorePaths' entry '$shape' is not" \
    "{\"ignorePaths\":[\"$shape\"]}"
done

REPO_TEST_PIN="$work/repo-test-pin"
write_base_repo "$REPO_TEST_PIN"
(
  cd "$REPO_TEST_PIN"
  track "tests/image.yaml" "image: alpine:3.20@sha256:${DIGEST}"
)
expect_preset_case "ignorepaths-hides-pin" 3 "matches image pin path 'tests/image.yaml'" \
  '{"ignorePaths":["**/tests/**"]}' "{}" "$REPO_TEST_PIN"

REPO_TEST_MGR="$work/repo-test-mgr"
write_base_repo "$REPO_TEST_MGR" '{
  "customManagers": [{
    "customType": "regex",
    "managerFilePatterns": ["tests/versions.env"],
    "matchStrings": ["IMG=(?<depName>renovate/renovate):(?<currentValue>[^@\\s]+)\\n"],
    "datasourceTemplate": "docker"
  }]
}'
expect_preset_case "ignorepaths-hides-manager-file" 3 "matches manager path 'tests/versions.env'" \
  '{"ignorePaths":["**/tests/**"]}' "{}" "$REPO_TEST_MGR"

# Several segments count only as one consecutive run, compared without case.
REPO_LOCKS_PIN="$work/repo-locks-pin"
write_base_repo "$REPO_LOCKS_PIN"
(
  cd "$REPO_LOCKS_PIN"
  track "sub/.mise/Locks/image.yaml" "image: alpine:3.20@sha256:${DIGEST}"
)
n=0
for hidden in '**/.mise/locks/**' '**/.MISE/Locks/**' '**/sub/.mise/**' '**/sub/.mise/locks/**' \
  '**/locks/image.yaml/**'; do
  n=$((n + 1))
  expect_preset_case "ignorepaths-segments-hide-pin-$n" 3 \
    "matches image pin path 'sub/.mise/Locks/image.yaml'" \
    "{\"ignorePaths\":[\"$hidden\"]}" "{}" "$REPO_LOCKS_PIN"
done
n=0
for clear in '**/locks/.mise/**' '**/sub/locks/**' '**/.mise/lock/**' '**/.mise/locks/image.yaml/deeper/than/the/path/**'; do
  n=$((n + 1))
  expect_preset_case "ignorepaths-segments-clear-$n" 0 "" \
    "{\"ignorePaths\":[\"$clear\"]}" "{}" "$REPO_LOCKS_PIN"
done

REPO_LOCKS_MGR="$work/repo-locks-mgr"
write_base_repo "$REPO_LOCKS_MGR" '{
  "customManagers": [{
    "customType": "regex",
    "managerFilePatterns": [".mise/locks/versions.env"],
    "matchStrings": ["IMG=(?<depName>renovate/renovate):(?<currentValue>[^@\\s]+)\\n"],
    "datasourceTemplate": "docker"
  }]
}'
expect_preset_case "ignorepaths-segments-hide-manager-file" 3 \
  "matches manager path '.mise/locks/versions.env'" \
  '{"ignorePaths":["**/.mise/locks/**"]}' "{}" "$REPO_LOCKS_MGR"

# 11. depTypeEmitters mismatch & unpinned RENOVATE_IMAGE.
expect_preset_case "deptype-emitters-mismatch" 3 "depTypeEmitters['github-runner'] mismatch" \
  '{"description":"ok"}' "{}" "$BASE_REPO" \
  '{"github-runner":["modules/manager/github-actions/extract.js","modules/manager/other/new.js"],"php2shell-runtime":["config/presets/internal/security.preset.js"]}'

BAD_TV="$work/bad-tool-versions.env"
printf '%s\n' 'RENOVATE_IMAGE=mirror.gcr.io/renovate/renovate:44.234.0' > "$BAD_TV"
tv_rc=0
tv_out="$(python3 -I "$check" --tool-versions "$BAD_TV" --repo-root "$BASE_REPO" 2>&1)" || tv_rc=$?
check_case "unpinned-renovate-image" 3 "$tv_rc" "is not pinned by version and sha256 digest" "$tv_out"
echo "ok   unpinned-renovate-image"

IMG_DIR="$work/case-image-override"
mkdir -p "$IMG_DIR"
write_stub_fixtures "$IMG_DIR/dump.json" "$IMG_DIR/horistes.json"
PINNED_TV="$IMG_DIR/tool-versions.env"
printf '%s\n' "RENOVATE_IMAGE=mirror.gcr.io/renovate/renovate:44.234.0@sha256:${DIGEST}" > "$PINNED_TV"
OTHER_DIGEST="$(printf '%064d' 0 | tr 0 b)"

for same_ref in \
  "ghcr.io/renovatebot/renovate@sha256:${DIGEST}" \
  "mirror.gcr.io/renovate/renovate:44.234.0@sha256:${DIGEST}"; do
  img_ok_rc=0
  img_ok_out="$(run_bounded 10 python3 -I "$check" \
    --dump "$IMG_DIR/dump.json" \
    --horistes "$IMG_DIR/horistes.json" \
    --repo-root "$BASE_REPO" \
    --tool-versions "$PINNED_TV" \
    --image "$same_ref" 2>&1)" || img_ok_rc=$?
  check_case "image-override-same-digest" 0 "$img_ok_rc" \
    "renovate_presets: ok (renovate=44.234.0, horistes=offline" "$img_ok_out"
done
echo "ok   image-override-same-digest"

img_diff_rc=0
img_diff_out="$(run_bounded 10 python3 -I "$check" \
  --dump "$IMG_DIR/dump.json" \
  --horistes "$IMG_DIR/horistes.json" \
  --repo-root "$BASE_REPO" \
  --tool-versions "$PINNED_TV" \
  --image "ghcr.io/renovatebot/renovate@sha256:${OTHER_DIGEST}" 2>&1)" || img_diff_rc=$?
check_case "image-override-different-digest" 3 "$img_diff_rc" "sha256:${OTHER_DIGEST}" "$img_diff_out"
check_case "image-override-different-digest" 3 "$img_diff_rc" "sha256:${DIGEST}" "$img_diff_out"
echo "ok   image-override-different-digest"

img_unpinned_rc=0
img_unpinned_out="$(run_bounded 10 python3 -I "$check" \
  --dump "$IMG_DIR/dump.json" \
  --horistes "$IMG_DIR/horistes.json" \
  --repo-root "$BASE_REPO" \
  --tool-versions "$PINNED_TV" \
  --image "ghcr.io/renovatebot/renovate:latest" 2>&1)" || img_unpinned_rc=$?
check_case "image-override-unpinned" 3 "$img_unpinned_rc" "sha256:${DIGEST}" "$img_unpinned_out"
check_case "image-override-unpinned" 3 "$img_unpinned_rc" "<missing digest>" "$img_unpinned_out"
echo "ok   image-override-unpinned"

# extract_pinned_prefix_re PULL_SCRIPT: print the single readonly PINNED_PREFIX_RE literal or fail.
extract_pinned_prefix_re() {
  python3 -I - "$1" <<'PY'
import pathlib, re, sys

with pathlib.Path(sys.argv[1]).open("rb") as fh:
    raw = fh.read(65537)
if len(raw) > 65536:
    raise SystemExit(f"{sys.argv[1]}: exceeds 65536 bytes")
lines = raw.decode("utf-8").split("\n")
if len(lines) > 512:
    raise SystemExit(f"{sys.argv[1]}: exceeds 512 lines")
pattern = re.compile(r"^readonly PINNED_PREFIX_RE='([^']+)'$")
found: list[str] = []
assignments = 0
for idx in range(len(lines)):
    line = lines[idx]
    m = pattern.fullmatch(line)
    if m is not None:
        found.append(m.group(1))
    if "PINNED_PREFIX_RE=" in line and not line.lstrip().startswith("#"):
        assignments += 1
if len(found) != 1 or assignments != 1:
    raise SystemExit(
        f"{sys.argv[1]}: expected 1 readonly PINNED_PREFIX_RE= literal, got {len(found)} valid ({assignments} total)"
    )
print(found[0])
PY
}

# assert_image_grammar_parity PULL_SCRIPT CHECK_PY TOOL_VERSIONS: check bash and Python image regex parity.
assert_image_grammar_parity() {
  local pull_file="$1" py_file="$2" tv_file="$3" prefix_re pinned_img
  prefix_re="$(extract_pinned_prefix_re "$pull_file")"
  pinned_img="$(python3 -I -c '
import pathlib, sys
with pathlib.Path(sys.argv[1]).open("rb") as fh:
    raw = fh.read(65537)
assert len(raw) <= 65536
print(next(ln.split("=", 1)[1].strip() for ln in raw.decode("utf-8").splitlines()[:256] if ln.startswith("RENOVATE_IMAGE=")))
' "$tv_file")"
  local -a rows=(
    "port-repo|1|registry.example.com:5000/owner/repo@sha256:${DIGEST}"
    "localhost-port-tag|1|localhost:5000/a/b:1.2@sha256:${DIGEST}"
    "ghcr-repo|1|ghcr.io/renovatebot/renovate@sha256:${DIGEST}"
    "tool-versions-pin|1|${pinned_img}"
    "bare-image|0|alpine@sha256:${DIGEST}"
    "uppercase-host|0|Registry.example.com/owner/repo@sha256:${DIGEST}"
    "leading-dash|0|-ghcr.io/owner/repo@sha256:${DIGEST}"
    "double-slash|0|ghcr.io/a//b@sha256:${DIGEST}"
    "trailing-slash|0|ghcr.io/owner/repo/@sha256:${DIGEST}"
    "empty-port|0|registry.example.com:/a@sha256:${DIGEST}"
    "six-digit-port|0|registry.example.com:100000/owner/repo@sha256:${DIGEST}"
    "short-63-digest|0|ghcr.io/renovatebot/renovate@sha256:${DIGEST%?}"
    "uppercase-digest|0|ghcr.io/renovatebot/renovate@sha256:${DIGEST%?}A"
    "no-digest|0|ghcr.io/renovatebot/renovate:44.234.0"
    "embedded-space|0|ghcr.io/renovatebot/renovate @sha256:${DIGEST}"
  )
  local -a evaluated=()
  local idx row label rest want ref bash_ok
  for ((idx = 0; idx < ${#rows[@]}; idx++)); do
    row="${rows[$idx]}"; label="${row%%|*}"; rest="${row#*|}"; want="${rest%%|*}"; ref="${rest#*|}"
    bash_ok=0
    [[ "$ref" =~ ^(${prefix_re})@sha256:[0-9a-f]{64}$ ]] && bash_ok=1
    evaluated+=("${label}|${want}|${bash_ok}|${ref}")
  done
  run_bounded 10 python3 -I - "$py_file" "${evaluated[@]}" <<'PY'
import importlib.util, sys
spec = importlib.util.spec_from_file_location("renovate_presets", sys.argv[1])
assert spec is not None and spec.loader is not None
mod = importlib.util.module_from_spec(spec)
sys.modules[spec.name] = mod
spec.loader.exec_module(mod)
for entry in sys.argv[2:32]:
    label, want_s, bash_s, ref = entry.split("|", 3)
    want, bash_ok = int(want_s), int(bash_s)
    py_ok = 1 if mod.IMAGE_OVERRIDE_RE.fullmatch(ref) is not None else 0
    if bash_ok != py_ok:
        raise SystemExit(f"grammar disagreement on {label} ({ref!r}): bash={bash_ok} python={py_ok}")
    if bash_ok != want:
        raise SystemExit(f"unexpected verdict on {label} ({ref!r}): got {bash_ok}, want {want}")
PY
}

# test_image_grammar_parity: verify PINNED_PREFIX_RE / IMAGE_OVERRIDE_RE parity and planted drift refusals.
test_image_grammar_parity() {
  local pull_sh="$HERE/renovate_image_pull.sh" tv="$HERE/tool-versions.env" rc out
  rc=0
  out="$(assert_image_grammar_parity "$pull_sh" "$check" "$tv" 2>&1)" || rc=$?
  check_case "image-grammar-parity" 0 "$rc" "" "$out"

  sed '/^readonly PINNED_PREFIX_RE=/d' "$pull_sh" > "$work/pull-no-prefix-re.sh"
  rc=0
  out="$(assert_image_grammar_parity "$work/pull-no-prefix-re.sh" "$check" "$tv" 2>&1)" || rc=$?
  check_case "image-grammar-missing-const" 1 "$rc" "expected 1 readonly PINNED_PREFIX_RE= literal" "$out"

  printf "%s\nreadonly PINNED_PREFIX_RE='[a-z]+'\n" "$(cat "$pull_sh")" > "$work/pull-dup-prefix-re.sh"
  rc=0
  out="$(assert_image_grammar_parity "$work/pull-dup-prefix-re.sh" "$check" "$tv" 2>&1)" || rc=$?
  check_case "image-grammar-dup-const" 1 "$rc" "expected 1 readonly PINNED_PREFIX_RE= literal" "$out"

  python3 -I -c '
import pathlib, sys
src, dst = pathlib.Path(sys.argv[1]), pathlib.Path(sys.argv[2])
txt = src.read_text(encoding="utf-8")
assert "(:[0-9]{1,5})?" in txt
dst.write_text(txt.replace("(:[0-9]{1,5})?", "", 1), encoding="utf-8")
' "$pull_sh" "$work/pull-drifted-prefix-re.sh"
  rc=0
  out="$(assert_image_grammar_parity "$work/pull-drifted-prefix-re.sh" "$check" "$tv" 2>&1)" || rc=$?
  check_case "image-grammar-drift" 1 "$rc" "grammar disagreement on port-repo" "$out"
  echo "ok   image-grammar-parity"
}

# test_image_override_port: verify resolve_renovate_image and --image accept a registry port and refuse a 6-digit port.
test_image_override_port() {
  local port_ref="registry.example.com:5000/owner/repo@sha256:${DIGEST}" rc=0 out
  out="$(run_bounded 10 python3 -I - "$check" "$PINNED_TV" "$port_ref" 2>&1 <<'PY'
import importlib.util, pathlib, sys
spec = importlib.util.spec_from_file_location("renovate_presets", sys.argv[1])
assert spec is not None and spec.loader is not None
mod = importlib.util.module_from_spec(spec)
sys.modules[spec.name] = mod
spec.loader.exec_module(mod)
got = mod.resolve_renovate_image(pathlib.Path(sys.argv[2]), sys.argv[3])
if got != sys.argv[3]:
    raise SystemExit(f"unexpected resolved image: {got!r}")
print("resolved-ok")
PY
)" || rc=$?
  check_case "image-override-port" 0 "$rc" "resolved-ok" "$out"

  rc=0
  out="$(run_bounded 10 python3 -I "$check" \
    --dump "$IMG_DIR/dump.json" \
    --horistes "$IMG_DIR/horistes.json" \
    --repo-root "$BASE_REPO" \
    --tool-versions "$PINNED_TV" \
    --image "$port_ref" 2>&1)" || rc=$?
  check_case "image-override-port" 0 "$rc" "renovate_presets: ok (renovate=44.234.0, horistes=offline" "$out"

  rc=0
  out="$(run_bounded 10 python3 -I "$check" \
    --dump "$IMG_DIR/dump.json" \
    --horistes "$IMG_DIR/horistes.json" \
    --repo-root "$BASE_REPO" \
    --tool-versions "$PINNED_TV" \
    --image "registry.example.com:100000/owner/repo@sha256:${DIGEST}" 2>&1)" || rc=$?
  check_case "image-override-bad-port" 3 "$rc" "is not a valid @sha256-pinned reference" "$out"
  echo "ok   image-override-port"
}

q_status=0
( test_image_grammar_parity ) || q_status=1
( test_image_override_port ) || q_status=1
if [ "$q_status" -ne 0 ]; then
  exit 1
fi

# 12. Local reads stay bounded, and a large stderr stream cannot block the Docker dump child.
FAKE_BIN="$work/fake-bin"
mkdir -p "$FAKE_BIN"
cat > "$FAKE_BIN/docker" <<'PY'
#!/usr/bin/env python3
import sys

sys.stderr.write("x" * (1 << 20))
sys.stdout.write('{"dump":"ok"}')
PY
chmod +x "$FAKE_BIN/docker"
run_bounded 10 python3 -I - "$check" "$FAKE_BIN" "$work" <<'PY'
import importlib.util
import os
import pathlib
import sys

spec = importlib.util.spec_from_file_location("renovate_presets", sys.argv[1])
if spec is None or spec.loader is None:
    raise SystemExit("cannot load renovate_presets module")
module = importlib.util.module_from_spec(spec)
sys.modules[spec.name] = module
spec.loader.exec_module(module)
module.DOCKER_TIMEOUT_SECONDS = 5
os.environ["PATH"] = f"{sys.argv[2]}:{os.environ['PATH']}"
if module.run_docker_dump("example.invalid/x:1@sha256:" + "a" * 64, pathlib.Path(sys.argv[1])) != b'{"dump":"ok"}':
    raise SystemExit("large-stderr dump output mismatch")
module.MAX_STDERR_READS = 1
try:
    module.run_docker_dump("example.invalid/x:1@sha256:" + "a" * 64, pathlib.Path(sys.argv[1]))
except module.ConfigError as exc:
    if "stderr exceeded bounded drain" not in str(exc):
        raise
else:
    raise SystemExit("stderr drain read bound was not enforced")
bounded = pathlib.Path(sys.argv[3], "bounded.txt")
bounded.write_bytes(b"x" * 5)
if module.read_bounded_file(bounded, 5, "bounded") != b"x" * 5:
    raise SystemExit("cap boundary was not accepted")
bounded.write_bytes(b"x" * 6)
try:
    module.read_bounded_file(bounded, 5, "bounded")
except module.ConfigError as exc:
    if "exceeds cap of 5" not in str(exc):
        raise
else:
    raise SystemExit("oversized local file was accepted")
PY
echo "ok   bounded-file-and-docker-stderr"

# 13. Both CI entry points invoke this check; planted copies prove every assertion fails closed.
# assert_wiring FILE KIND NEEDLE [MODE]: require NEEDLE in uncommented code (present) or nowhere (absent) in the Renovate CI steps or workflows-lint.
assert_wiring() {
  python3 -I - "$1" "$2" "$3" "${4:-present}" <<'PY'
import pathlib
import re
import sys

with pathlib.Path(sys.argv[1]).open("rb") as fh:
    raw = fh.read(524289)
if len(raw) > 524288:
    raise SystemExit(f"{sys.argv[1]}: exceeds 524288 bytes")
text = raw.decode("utf-8")
if sys.argv[2] in ("workflow", "workflow-planted"):
    job_m = re.search(r"^  workflows:\n(?P<body>.*?)(?=^  [a-z][a-z0-9_-]*:\n|\Z)", text, re.M | re.S)
    if job_m is None:
        raise SystemExit("workflows job is missing")
    marker = (
        "      - name: Renovate presets reachable from renovate.json keep Docker release-age coverage, after their planted cases\n"
        if sys.argv[2] == "workflow"
        else "      - name: The Renovate pull helper and preset check refuse their planted cases\n"
    )
    if marker not in job_m.group("body"):
        raise SystemExit(f"{sys.argv[2]} step is missing")
    section = re.split(r"\n      - ", job_m.group("body").split(marker, 1)[1], maxsplit=1)[0]
elif sys.argv[2] == "makefile":
    marker = "workflows-lint:"
    if marker not in text:
        raise SystemExit("workflows-lint target is missing")
    section = text.split(marker, 1)[1].split("\n\n", 1)[0]
else:
    raise SystemExit(f"unknown wiring target: {sys.argv[2]}")
if sys.argv[4] == "present":
    comment_re = re.compile(r"(?:^|(?<=\s))#")
    found = False
    for line in section.splitlines()[:256]:
        match = comment_re.search(line)
        code = line if match is None else line[: match.start()]
        if sys.argv[3] in code:
            found = True
            break
    if not found:
        raise SystemExit(f"missing wiring: {sys.argv[3]}")
elif sys.argv[4] == "absent":
    if sys.argv[3] in section:
        raise SystemExit(f"unexpected literal in {sys.argv[2]}: {sys.argv[3]}")
else:
    raise SystemExit(f"unknown assert_wiring mode: {sys.argv[4]}")
PY
}

# assert_signed_repo_env ENV_FILE: require one valid RENOVATE_SIGNED_REPO line in tool-versions.env.
assert_signed_repo_env() {
  python3 -I - "$1" <<'PY'
import pathlib
import re
import sys

with pathlib.Path(sys.argv[1]).open("rb") as fh:
    raw = fh.read(65537)
if len(raw) > 65536:
    raise SystemExit(f"{sys.argv[1]}: exceeds 65536 bytes")
lines = raw.decode("utf-8").split("\n")
if len(lines) > 256:
    raise SystemExit(f"{sys.argv[1]}: exceeds 256 lines")
pattern = re.compile(
    r"^RENOVATE_SIGNED_REPO=[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+(:[0-9]{1,5})?(/[a-z0-9]+([._-][a-z0-9]+)*){2,}$"
)
matches = 0
assignments = 0
for idx in range(len(lines)):
    line = lines[idx]
    if pattern.fullmatch(line) is not None:
        matches += 1
    if "RENOVATE_SIGNED_REPO=" in line and not line.lstrip().startswith("#"):
        assignments += 1
if matches != 1 or assignments != 1:
    raise SystemExit(
        f"{sys.argv[1]}: expected 1 RENOVATE_SIGNED_REPO=<host>/<owner>/<repo> line, got {matches} valid ({assignments} total)"
    )
PY
}

# expect_named_pass NAME CMD...: run CMD and exit 1 with FAIL NAME on non-zero exit.
expect_named_pass() {
  local name="$1" out rc=0
  shift
  out="$("$@" 2>&1)" || rc=$?
  if [ "$rc" -ne 0 ]; then
    printf 'FAIL %s: %s\n' "$name" "$out" >&2
    exit 1
  fi
}

# expect_named_fail NAME DETAIL CMD...: require CMD to exit non-zero or fail with FAIL NAME.
expect_named_fail() {
  local name="$1" detail="$2"
  shift 2
  if "$@" >/dev/null 2>&1; then
    printf 'FAIL %s: %s\n' "$name" "$detail" >&2
    exit 1
  fi
}

# plant_replacement SOURCE DEST OLD NEW: replace OLD once in SOURCE, write DEST, or fail closed.
plant_replacement() {
  python3 -I - "$1" "$2" "$3" "$4" <<'PY'
import pathlib
import sys

src, dst, old, new = sys.argv[1:5]
text = pathlib.Path(src).read_text(encoding="utf-8")
if old not in text:
    raise SystemExit(f"cannot plant fixture in {src}: missing {old!r}")
pathlib.Path(dst).write_text(text.replace(old, new, 1), encoding="utf-8")
PY
}

# test_signed_repo_wiring: require one RENOVATE_SIGNED_REPO source in tool-versions.env and no duplicate literal.
test_signed_repo_wiring() {
  local tv="$HERE/tool-versions.env"
  local ci="$HERE/../../.github/workflows/ci.yml"
  local mk="$HERE/../../Makefile"
  local lit="ghcr.io/renovatebot/renovate"
  local exp="export RENOVATE_IMAGE RENOVATE_SIGNED_REPO RENOVATE_SIGNER_ISSUER RENOVATE_SIGNER"

  expect_named_pass "tool-versions-signed-repo" assert_signed_repo_env "$tv"
  plant_replacement "$tv" "$work/tv-no-signed.env" "RENOVATE_SIGNED_REPO=" "# removed "
  expect_named_fail "tool-versions-signed-repo" "missing key passed" \
    assert_signed_repo_env "$work/tv-no-signed.env"
  printf '%s\nRENOVATE_SIGNED_REPO=%s\n' "$(cat "$tv")" "$lit" > "$work/tv-dup-signed.env"
  expect_named_fail "tool-versions-signed-repo" "duplicate key passed" \
    assert_signed_repo_env "$work/tv-dup-signed.env"
  plant_replacement "$tv" "$work/tv-tagged-signed.env" \
    "RENOVATE_SIGNED_REPO=" "RENOVATE_SIGNED_REPO=bad:tag/"
  expect_named_fail "tool-versions-signed-repo" "tagged repo passed" \
    assert_signed_repo_env "$work/tv-tagged-signed.env"
  plant_replacement "$tv" "$work/tv-one-seg-signed.env" \
    "RENOVATE_SIGNED_REPO=$lit" "RENOVATE_SIGNED_REPO=ghcr.io/renovate"
  expect_named_fail "tool-versions-signed-repo" "single-segment repo passed" \
    assert_signed_repo_env "$work/tv-one-seg-signed.env"
  printf '%s\nRENOVATE_SIGNED_REPO=BAD\n' "$(cat "$tv")" > "$work/tv-shadow-signed.env"
  expect_named_fail "tool-versions-signed-repo" "shadowed invalid key passed" \
    assert_signed_repo_env "$work/tv-shadow-signed.env"
  echo "ok   tool-versions-signed-repo"

  expect_named_pass "workflow-no-signed-repo-literal" assert_wiring "$ci" workflow "$lit" absent
  expect_named_pass "workflow-no-signed-repo-literal" \
    assert_wiring "$ci" workflow ". tools/ci/tool-versions.env"
  expect_named_pass "workflow-no-signed-repo-literal" assert_wiring "$ci" workflow "$exp"
  plant_replacement "$ci" "$work/ci-signed-literal.yml" "$exp" "RENOVATE_SIGNED_REPO=$lit
          $exp"
  expect_named_fail "workflow-no-signed-repo-literal" "workflow literal passed" \
    assert_wiring "$work/ci-signed-literal.yml" workflow "$lit" absent
  plant_replacement "$ci" "$work/ci-no-signed-export.yml" "$exp" "export RENOVATE_IMAGE"
  expect_named_fail "workflow-no-signed-repo-literal" "workflow missing export passed" \
    assert_wiring "$work/ci-no-signed-export.yml" workflow "$exp"
  echo "ok   workflow-no-signed-repo-literal"

  expect_named_pass "makefile-no-signed-repo-literal" assert_wiring "$mk" makefile "$lit" absent
  expect_named_pass "makefile-no-signed-repo-literal" \
    assert_wiring "$mk" makefile ". tools/ci/tool-versions.env"
  expect_named_pass "makefile-no-signed-repo-literal" assert_wiring "$mk" makefile "$exp"
  plant_replacement "$mk" "$work/make-signed-literal" "$exp" "RENOVATE_SIGNED_REPO=$lit
	$exp"
  expect_named_fail "makefile-no-signed-repo-literal" "Makefile literal passed" \
    assert_wiring "$work/make-signed-literal" makefile "$lit" absent
  plant_replacement "$mk" "$work/make-no-signed-export" "$exp" "export RENOVATE_IMAGE"
  expect_named_fail "makefile-no-signed-repo-literal" "Makefile missing export passed" \
    assert_wiring "$work/make-no-signed-export" makefile "$exp"
  echo "ok   makefile-no-signed-repo-literal"
}

# test_wiring_ignores_comments: refuse commented-out or trailing-comment wiring in ci.yml and Makefile.
test_wiring_ignores_comments() {
  local ci="$HERE/../../.github/workflows/ci.yml"
  local mk="$HERE/../../Makefile"
  local needle="tools/ci/renovate_image_pull.sh"

  expect_named_pass "wiring-ignores-comments" assert_wiring "$ci" workflow "$needle"
  expect_named_pass "wiring-ignores-comments" assert_wiring "$mk" makefile "$needle"

  plant_replacement "$ci" "$work/ci-commented-pull.yml" \
    "          ref=\"\$(bash tools/ci/renovate_image_pull.sh)\"" \
    "          # ref=\"\$(bash tools/ci/renovate_image_pull.sh)\""
  expect_named_fail "wiring-ignores-comments" "commented-out workflow pull passed" \
    assert_wiring "$work/ci-commented-pull.yml" workflow "$needle"

  plant_replacement "$mk" "$work/make-commented-pull" \
    "	ref=\"\$\$(bash tools/ci/renovate_image_pull.sh)\"" \
    "	# ref=\"\$\$(bash tools/ci/renovate_image_pull.sh)\""
  expect_named_fail "wiring-ignores-comments" "commented-out Makefile pull passed" \
    assert_wiring "$work/make-commented-pull" makefile "$needle"

  plant_replacement "$ci" "$work/ci-trailing-comment-pull.yml" \
    "ref=\"\$(bash tools/ci/renovate_image_pull.sh)\"" \
    "echo skipped # tools/ci/renovate_image_pull.sh"
  expect_named_fail "wiring-ignores-comments" "trailing-comment workflow pull passed" \
    assert_wiring "$work/ci-trailing-comment-pull.yml" workflow "$needle"

  echo "ok   wiring-ignores-comments"
}

assert_wiring "$HERE/../../.github/workflows/ci.yml" workflow \
  "python3 -I tools/ci/renovate_presets.py"
assert_wiring "$HERE/../../.github/workflows/ci.yml" workflow \
  "python3 -I tools/ci/renovate_presets.py --image \"\$ref\""
assert_wiring "$HERE/../../.github/workflows/ci.yml" workflow \
  "renovatebot/renovate/.github/workflows/build.yml" absent
assert_wiring "$HERE/../../.github/workflows/ci.yml" workflow "renovate_presets_test.sh" absent
assert_wiring "$HERE/../../.github/workflows/ci.yml" workflow "renovate_image_pull_test.sh" absent
assert_wiring "$HERE/../../Makefile" makefile \
  "renovatebot/renovate/.github/workflows/build.yml" absent
assert_wiring "$HERE/../../.github/workflows/ci.yml" workflow "tools/ci/renovate_image_pull.sh"
assert_wiring "$HERE/../../.github/workflows/ci.yml" workflow-planted \
  "bash tools/ci/renovate_presets_test.sh"
assert_wiring "$HERE/../../.github/workflows/ci.yml" workflow-planted \
  "bash tools/ci/renovate_image_pull_test.sh"
assert_wiring "$HERE/../../.github/workflows/ci.yml" workflow-planted \
  "BASH_ENV=tools/ci/bash3_builtins.sh bash tools/ci/renovate_image_pull_test.sh"
assert_wiring "$HERE/../../Makefile" makefile "python3 -I tools/ci/renovate_presets.py"
assert_wiring "$HERE/../../Makefile" makefile \
  "python3 -I tools/ci/renovate_presets.py --image \"\$\$ref\""
assert_wiring "$HERE/../../Makefile" makefile "tools/ci/renovate_image_pull.sh"
assert_wiring "$HERE/../../Makefile" makefile "tools/ci/renovate_image_pull_test.sh"
assert_wiring "$HERE/../../Makefile" makefile \
  "BASH_ENV=tools/ci/bash3_builtins.sh bash tools/ci/renovate_image_pull_test.sh"
test_signed_repo_wiring
test_wiring_ignores_comments

# test_bash3_builtins_wiring: refuse ci.yml or Makefile copies missing the BASH_ENV pull-test run.
test_bash3_builtins_wiring() {
  local ci="$HERE/../../.github/workflows/ci.yml" mk="$HERE/../../Makefile"
  local line="BASH_ENV=tools/ci/bash3_builtins.sh bash tools/ci/renovate_image_pull_test.sh"
  local rc=0 out
  sed '/bash3_builtins\.sh/d' "$ci" > "$work/ci-no-bash3.yml"
  out="$(assert_wiring "$work/ci-no-bash3.yml" workflow-planted "$line" 2>&1)" || rc=$?
  check_case "bash3-builtins-workflow-wiring" 1 "$rc" "missing wiring: $line" "$out"

  rc=0
  sed '/bash3_builtins\.sh/d' "$mk" > "$work/make-no-bash3"
  out="$(assert_wiring "$work/make-no-bash3" makefile "$line" 2>&1)" || rc=$?
  check_case "bash3-builtins-makefile-wiring" 1 "$rc" "missing wiring: $line" "$out"
  echo "ok   bash3-builtins-wiring"
}

test_bash3_builtins_wiring

# workflow_timeout_source: emit the Python setup for Workflows timeout checks and the job failure fixture.
workflow_timeout_source() {
  cat <<'PY'
import pathlib
import re
import sys

BASE_JOB_MINUTES = 25  # Budget of the steps without a step timeout.

def read_cap(path: str) -> str:
    with pathlib.Path(path).open("rb") as fh:
        raw = fh.read(524289)
    if len(raw) > 524288:
        raise SystemExit(f"{path}: exceeds 524288 bytes")
    return raw.decode("utf-8")

text, mode = read_cap(sys.argv[1]), sys.argv[2]
job_m = re.search(r"^  workflows:\n(?P<body>.*?)(?=^  [a-z][a-z0-9_-]*:\n|\Z)", text, re.M | re.S)
steps_m = re.search(r"^    steps:\n(?P<body>.*)\Z", job_m.group("body"), re.M | re.S) if job_m else None
if job_m is None or steps_m is None:
    raise SystemExit("workflows job or steps block is missing")
job_timeouts = list(re.finditer(r"^    timeout-minutes: ([0-9]+)$", job_m.group("body"), re.M))
if len(job_timeouts) != 1:
    raise SystemExit("workflows job timeout-minutes must appear once")
job_timeout = job_timeouts[0]
job_minutes = int(job_timeout[1])
if mode == "plant-job-continue":
    end = job_m.start("body") + job_timeout.end()
    sys.stdout.write(text[:end] + "\n    continue-on-error: true" + text[end:])
    sys.exit(0)
blocks = re.findall(r"^      - .*?(?=^      - |\Z)", steps_m.group("body"), re.M | re.S)
PY
}

# workflow_timeout_checks: emit the Python assertions and minimum calculation.
workflow_timeout_checks() {
  cat <<'PY'
# The cosign installer step is recognised by its action, so an update of its pin stays green;
# only a full commit pin with its version comment counts as that step.
COSIGN_STEP = "      - uses: sigstore/cosign-installer"
COSIGN_PIN = re.compile(re.escape(COSIGN_STEP) + r"@[0-9a-f]{40} # v[0-9]+(?:\.[0-9]+)*")
markers = {
    COSIGN_STEP: "cosign-installer",
    "      - name: The Renovate pull helper and preset check refuse their planted cases": "planted-cases",
    "      - name: Renovate presets reachable from renovate.json keep Docker release-age coverage, after their planted cases": "presets",
    "      - name: The full workflows-verify target passes every check and its planted cases": "workflows-verify",
}
step_sum, presets_step, presets_min, seen = 0, None, 0, set()
for block in blocks:
    code = "\n".join(ln for ln in block.splitlines() if not ln.lstrip().startswith("#"))
    first = code.splitlines()[0]
    if COSIGN_PIN.fullmatch(first):
        first = COSIGN_STEP
    elif first.partition("@")[0].strip() == COSIGN_STEP.strip():
        raise SystemExit(f"cosign installer must be pinned to a full commit with its version: {first.strip()}")
    timeouts = re.findall(r"^        timeout-minutes: ([0-9]+)$", code, re.M)
    if first in markers:
        if len(timeouts) != 1:
            raise SystemExit(f"workflows step must carry exactly one timeout-minutes: {first.strip()}")
        seen.add(markers[first])
        step_sum += int(timeouts[0])
        if markers[first] == "presets":
            presets_step, presets_min = code, int(timeouts[0])
    elif timeouts:
        raise SystemExit(f"workflows step has an unexpected timeout-minutes: {first.strip()}")
if seen != set(markers.values()) or presets_step is None:
    raise SystemExit("presets workflow step is missing")
cfg = {m.group(1): int(m.group(2)) for m in re.finditer(r"^readonly ([A-Z_]+)=([0-9]+)$", read_cap(sys.argv[3]), re.M)}
dk_m = re.findall(r"^DOCKER_TIMEOUT_SECONDS\s*=\s*([0-9]+)$", read_cap(sys.argv[4]), re.M)
req_keys = ("PULL_SOURCES", "PULL_MAX_ATTEMPTS", "PULL_TIMEOUT_SECONDS", "PULL_BASE_WAIT_SECONDS", "COSIGN_TIMEOUT_SECONDS")
if any(k not in cfg for k in req_keys) or len(dk_m) != 1:
    raise SystemExit("missing timeout constant in renovate_image_pull.sh or renovate_presets.py")
sleeps = sum((cfg["PULL_BASE_WAIT_SECONDS"] << i) + ((cfg["PULL_BASE_WAIT_SECONDS"] << i) // 2) for i in range(cfg["PULL_MAX_ATTEMPTS"] - 1))
pull_budget = cfg["PULL_SOURCES"] * (cfg["PULL_MAX_ATTEMPTS"] * cfg["PULL_TIMEOUT_SECONDS"] + sleeps)
base_req = sum(int(v) for v in re.findall(r"^\s*timeout ([0-9]+)\b", presets_step, re.M)) + pull_budget + cfg["COSIGN_TIMEOUT_SECONDS"]
required = base_req + int(dk_m[0])
if mode in ("minimum", "minimum-without-dump"):
    print(((required if mode == "minimum" else base_req) + 59) // 60)
elif presets_min * 60 < required:
    raise SystemExit(f"workflows step timeout {presets_min * 60}s is below required {required}s")
elif job_minutes < BASE_JOB_MINUTES + step_sum:
    raise SystemExit(
        f"workflows job timeout {job_minutes}m is below base job budget + step sum "
        f"({BASE_JOB_MINUTES + step_sum}m)"
    )
PY
}

# assert_workflow_timeout CI_YML [MODE] [PULL_SH] [PRESETS_PY]: check Workflows timeouts or print minimum.
assert_workflow_timeout() {
  { workflow_timeout_source; workflow_timeout_checks; } |
    python3 -I - "$1" "${2:-assert}" "${3:-$HERE/renovate_image_pull.sh}" "${4:-$HERE/renovate_presets.py}"
}

# plant_workflow_job_continue CI_YML TARGET: add continue-on-error after the Workflows job timeout.
plant_workflow_job_continue() {
  workflow_timeout_source | python3 -I - "$1" plant-job-continue > "$2"
}

# write_workflow_timeout SOURCE TARGET MINUTES: rewrite exactly one timeout in the Workflows presets step.
write_workflow_timeout() {
  python3 -I - "$1" "$2" "$3" <<'PY'
import pathlib
import re
import sys

with pathlib.Path(sys.argv[1]).open("rb") as fh:
    raw = fh.read(524289)
if len(raw) > 524288:
    raise SystemExit(f"{sys.argv[1]}: exceeds 524288 bytes")
text = raw.decode("utf-8")
job_m = re.search(r"^  workflows:\n(?P<body>.*?)(?=^  [a-z][a-z0-9_-]*:\n|\Z)", text, re.M | re.S)
if job_m is None:
    raise SystemExit("workflows job is missing")
job = job_m.group("body")
step_m = re.search(
    r"^      - name: Renovate presets reachable from renovate\.json keep Docker release-age coverage, after their planted cases\n(?P<body>.*?)(?=^      - |\Z)",
    job,
    re.M | re.S,
)
if step_m is None:
    raise SystemExit("presets workflow step is missing")
body, changed = re.subn(
    r"^        timeout-minutes: [0-9]+$",
    f"        timeout-minutes: {int(sys.argv[3])}",
    step_m.group("body"),
    flags=re.M,
)
if changed != 1 or body == step_m.group("body"):
    raise SystemExit(f"timeout mutation must change exactly one line (matched {changed})")
new_job = job[: step_m.start("body")] + body + job[step_m.end("body") :]
pathlib.Path(sys.argv[2]).write_text(
    text[: job_m.start("body")] + new_job + text[job_m.end("body") :], encoding="utf-8"
)
PY
}

# seed_workflow_timeout_fixtures CI_YML WORK_DIR MINIMUM: build mutated Workflows fixtures.
seed_workflow_timeout_fixtures() {
  python3 -I - "$1" "$2" "$3" <<'PY'
import pathlib
import re
import sys

with pathlib.Path(sys.argv[1]).open("rb") as fh:
    raw = fh.read(524289)
assert len(raw) <= 524288
text = raw.decode("utf-8")
out_dir, minimum = pathlib.Path(sys.argv[2]), int(sys.argv[3])
job_re = re.compile(r"^  workflows:\n(?P<body>.*?)(?=^  [a-z][a-z0-9_-]*:\n|\Z)", re.M | re.S)
job_m = job_re.search(text)
assert job_m is not None
job = job_m.group("body")
step_sum = sum(int(v) for v in re.findall(r"^        timeout-minutes: ([0-9]+)$", job, re.M))
step_re = re.compile(
    r"(^      - name: Renovate presets reachable from renovate\.json keep Docker release-age coverage, after their planted cases\n.*?)"
    r"^        timeout-minutes: [0-9]+$",
    re.M | re.S,
)
high_job, n = re.subn(r"^    timeout-minutes: [0-9]+$", f"    timeout-minutes: {25 + step_sum + 10}", job, flags=re.M)
assert n == 1
for name, repl in (
    ("26", "        timeout-minutes: 26"),
    ("boundary-source", f"        timeout-minutes: {minimum + 2}"),
    ("missing", ""),
    ("duplicate", "        timeout-minutes: 18\n        timeout-minutes: 19"),
):
    mut, c = step_re.subn(lambda m, r=repl: m.group(1) + r, high_job, count=1)
    assert c == 1
    (out_dir / f"ci-{name}.yml").write_text(text[: job_m.start("body")] + mut + text[job_m.end("body") :], encoding="utf-8")
for tag, mins in (("job-at-bound", 25 + step_sum), ("job-below-bound", 24 + step_sum), ("job-below-that", 23 + step_sum)):
    mut, c = re.subn(r"^    timeout-minutes: [0-9]+$", f"    timeout-minutes: {mins}", job, flags=re.M)
    assert c == 1
    (out_dir / f"ci-{tag}.yml").write_text(text[: job_m.start("body")] + mut + text[job_m.end("body") :], encoding="utf-8")
for tag, marker in (
    ("planted", "name: The Renovate pull helper and preset check refuse their planted cases"),
    ("cosign", r"uses: sigstore/cosign-installer@[^\n]+"),
    ("workflows-verify", "name: The full workflows-verify target passes every check and its planted cases"),
):
    mut, count = re.subn(
        rf"(^      - {marker}\n)        timeout-minutes: [0-9]+\n", r"\1", job, flags=re.M
    )
    assert count == 1
    (out_dir / f"ci-{tag}-step-no-timeout.yml").write_text(
        text[: job_m.start("body")] + mut + text[job_m.end("body") :], encoding="utf-8"
    )
PY
}

# seed_workflow_cosign_pin CI_YML TARGET USES: write CI_YML with USES as every cosign installer reference.
seed_workflow_cosign_pin() {
  sed -E "s|^(      - uses: )sigstore/cosign-installer@.*$|\1$3|" "$1" > "$2"
  grep -qxF -- "      - uses: $3" "$2"
}

# test_workflow_cosign_step CI_YML: any full commit pin of the cosign installer passes; no timeout,
# any other reference to it and another action fail.
test_workflow_cosign_step() {
  local sha name uses rc out
  sha="$(printf 'a1%.0s' {1..20})"
  rc=0; out="$(assert_workflow_timeout "$work/ci-cosign-step-no-timeout.yml" 2>&1)" || rc=$?
  check_case "workflow-cosign-step-missing-timeout" 1 "$rc" \
    "workflows step must carry exactly one timeout-minutes: - uses: sigstore/cosign-installer" "$out"

  seed_workflow_cosign_pin "$1" "$work/ci-cosign-other-pin.yml" "sigstore/cosign-installer@$sha # v9.9.9"
  expect_named_pass "workflow-cosign-other-pin" assert_workflow_timeout "$work/ci-cosign-other-pin.yml"
  while IFS='|' read -r name uses; do
    seed_workflow_cosign_pin "$1" "$work/ci-cosign-$name.yml" "$uses"
    rc=0; out="$(assert_workflow_timeout "$work/ci-cosign-$name.yml" 2>&1)" || rc=$?
    check_case "workflow-cosign-$name" 1 "$rc" \
      "cosign installer must be pinned to a full commit with its version: - uses: $uses" "$out"
  done <<EOF
no-pin|sigstore/cosign-installer
tag-pin|sigstore/cosign-installer@v4
short-pin|sigstore/cosign-installer@${sha:0:12} # v9.9.9
no-version|sigstore/cosign-installer@$sha
EOF
  seed_workflow_cosign_pin "$1" "$work/ci-cosign-other-action.yml" "sigstore/cosign-installer-fork@$sha # v9.9.9"
  rc=0; out="$(assert_workflow_timeout "$work/ci-cosign-other-action.yml" 2>&1)" || rc=$?
  check_case "workflow-cosign-other-action" 1 "$rc" \
    "workflows step has an unexpected timeout-minutes: - uses: sigstore/cosign-installer-fork" "$out"
}

# test_workflow_timeout: prove step/job timeout bounds, missing-timeout refusal and Docker dump deadline coverage.
test_workflow_timeout() {
  local ci="$HERE/../../.github/workflows/ci.yml" minimum no_dump_min rc out
  minimum="$(assert_workflow_timeout "$ci" minimum)"
  no_dump_min="$(assert_workflow_timeout "$ci" minimum-without-dump)"
  seed_workflow_timeout_fixtures "$ci" "$work" "$minimum"

  write_workflow_timeout "$work/ci-26.yml" "$work/ci-short-timeout.yml" 10
  rc=0; out="$(assert_workflow_timeout "$work/ci-short-timeout.yml" 2>&1)" || rc=$?
  check_case "workflow-step-short-timeout" 1 "$rc" "workflows step timeout 600s is below required" "$out"

  write_workflow_timeout "$work/ci-boundary-source.yml" "$work/ci-boundary.yml" "$minimum"
  expect_named_pass "workflow-step-boundary" assert_workflow_timeout "$work/ci-boundary.yml"

  write_workflow_timeout "$work/ci-boundary-source.yml" "$work/ci-below-boundary.yml" "$((minimum - 1))"
  rc=0; out="$(assert_workflow_timeout "$work/ci-below-boundary.yml" 2>&1)" || rc=$?
  check_case "workflow-step-below-boundary" 1 "$rc" "is below required" "$out"

  local name
  for name in missing duplicate; do
    rc=0; out="$(write_workflow_timeout "$work/ci-$name.yml" "$work/ci-bad-mutation.yml" 10 2>&1)" || rc=$?
    check_case "workflow-mutation-$name" 1 "$rc" "timeout mutation must change exactly one line" "$out"
    rc=0; out="$(assert_workflow_timeout "$work/ci-$name.yml" 2>&1)" || rc=$?
    check_case "workflow-assert-$name" 1 "$rc" "workflows step must carry exactly one timeout-minutes" "$out"
  done

  expect_named_pass "workflow-job-at-bound" assert_workflow_timeout "$work/ci-job-at-bound.yml"
  rc=0; out="$(assert_workflow_timeout "$work/ci-job-below-bound.yml" 2>&1)" || rc=$?
  check_case "workflow-job-below-bound" 1 "$rc" "workflows job timeout" "$out"
  rc=0; out="$(assert_workflow_timeout "$work/ci-job-below-that.yml" 2>&1)" || rc=$?
  check_case "workflow-job-below-that" 1 "$rc" "workflows job timeout" "$out"

  rc=0; out="$(assert_workflow_timeout "$work/ci-planted-step-no-timeout.yml" 2>&1)" || rc=$?
  check_case "workflow-planted-step-missing-timeout" 1 "$rc" \
    "workflows step must carry exactly one timeout-minutes: - name: The Renovate pull helper and preset check refuse their planted cases" "$out"

  test_workflow_cosign_step "$ci"

  rc=0; out="$(assert_workflow_timeout "$work/ci-workflows-verify-step-no-timeout.yml" 2>&1)" || rc=$?
  check_case "workflows-verify-step-missing-timeout" 1 "$rc" \
    "workflows step must carry exactly one timeout-minutes: - name: The full workflows-verify target" "$out"
  echo "ok   workflows-verify-step-missing-timeout"

  sed '/^readonly COSIGN_TIMEOUT_SECONDS=/d' "$HERE/renovate_image_pull.sh" > "$work/pull-no-cosign-timeout.sh"
  rc=0; out="$(assert_workflow_timeout "$ci" assert "$work/pull-no-cosign-timeout.sh" 2>&1)" || rc=$?
  check_case "workflow-missing-cosign-const" 1 "$rc" "missing timeout constant" "$out"

  sed '/^DOCKER_TIMEOUT_SECONDS =/d' "$check" > "$work/presets-no-docker-timeout.py"
  rc=0; out="$(assert_workflow_timeout "$ci" assert "$HERE/renovate_image_pull.sh" "$work/presets-no-docker-timeout.py" 2>&1)" || rc=$?
  check_case "workflow-missing-docker-const" 1 "$rc" "missing timeout constant" "$out"

  write_workflow_timeout "$work/ci-boundary-source.yml" "$work/ci-no-dump-timeout.yml" "$no_dump_min"
  rc=0; out="$(assert_workflow_timeout "$work/ci-no-dump-timeout.yml" 2>&1)" || rc=$?
  check_case "workflow-timeout-without-docker-dump" 1 "$rc" "is below required" "$out"

  echo "ok   workflow-timeout-26-and-boundaries (minimum=${minimum}m)"
}

# assert_workflow_failure_wiring CI_YML: require the Workflows job and checked steps to fail closed.
assert_workflow_failure_wiring() {
  python3 -I - "$1" <<'PY'
import pathlib
import re
import sys

text = pathlib.Path(sys.argv[1]).read_text(encoding="utf-8")
job_m = re.search(r"^  workflows:\n(?P<body>.*?)(?=^  [a-z][a-z0-9_-]*:\n|\Z)", text, re.M | re.S)
if job_m is None:
    raise SystemExit("workflows job is missing")
job = job_m.group("body")
if re.search(r"^    (?:if|continue-on-error):", job, re.M):
    raise SystemExit("workflows job has conditional or non-failing execution")
blocks = re.findall(r"^      - .*?(?=^      - |\Z)", job, re.M | re.S)
verify_step = "      - name: The full workflows-verify target passes every check and its planted cases"
markers = (
    "      - name: The Renovate pull helper and preset check refuse their planted cases",
    "      - name: Renovate presets reachable from renovate.json keep Docker release-age coverage, after their planted cases",
    verify_step,
)
for marker in markers:
    block = next((candidate for candidate in blocks if candidate.splitlines()[0] == marker), None)
    if block is None:
        raise SystemExit(f"workflows step is missing: {marker.strip()}")
    if re.search(r"^        (?:if|continue-on-error):", block, re.M):
        raise SystemExit(f"workflows step is conditional or non-failing: {marker.strip()}")
    if marker == verify_step and re.findall(r"^        run: (.*)$", block, re.M) != ["make workflows-verify"]:
        raise SystemExit("workflows-verify step must run the whole target")
PY
}

# test_workflow_verify_failure_wiring CI_YML: reject conditional, non-failing and no-op target steps.
test_workflow_verify_failure_wiring() {
  local ci="$1" key value rc out
  local step=$'      - name: The full workflows-verify target passes every check and its planted cases\n'
  local run=$'        run: make workflows-verify\n'
  local fixture="$work/ci-workflows-verify-wiring.yml"
  for key in continue-on-error if; do
    value=true
    if [ "$key" = if ]; then
      value=false
    fi
    plant_replacement "$ci" "$fixture" "$step" "$step        $key: $value"$'\n'
    rc=0; out="$(assert_workflow_failure_wiring "$fixture" 2>&1)" || rc=$?
    check_case "workflows-verify-step-$key" 1 "$rc" "is conditional or non-failing" "$out"
    echo "ok   workflows-verify-step-$key"
  done
  plant_replacement "$ci" "$fixture" "$run" $'        run: true\n'
  rc=0; out="$(assert_workflow_failure_wiring "$fixture" 2>&1)" || rc=$?
  check_case "workflows-verify-step-no-op" 1 "$rc" "must run the whole target" "$out"
  echo "ok   workflows-verify-step-no-op"
}

expect_named_pass "real-ci-workflow-timeout" assert_workflow_timeout "$HERE/../../.github/workflows/ci.yml"
echo "ok   real-ci-workflow-timeout"
expect_named_pass "real-workflow-failure-wiring" assert_workflow_failure_wiring "$HERE/../../.github/workflows/ci.yml"
echo "ok   real-workflow-failure-wiring"

presets_step=$'      - name: Renovate presets reachable from renovate.json keep Docker release-age coverage, after their planted cases\n        timeout-minutes: 18\n'
plant_replacement "$HERE/../../.github/workflows/ci.yml" "$work/ci-presets-continue.yml" \
  "$presets_step" "$presets_step        continue-on-error: true\n"
expect_named_fail "workflow-presets-continue-on-error" "presets continue-on-error passed" \
  assert_workflow_failure_wiring "$work/ci-presets-continue.yml"
plant_replacement "$HERE/../../.github/workflows/ci.yml" "$work/ci-presets-if.yml" \
  "$presets_step" "$presets_step        if: true\n"
expect_named_fail "workflow-presets-if" "presets if passed" \
  assert_workflow_failure_wiring "$work/ci-presets-if.yml"
plant_workflow_job_continue "$HERE/../../.github/workflows/ci.yml" "$work/ci-job-continue.yml"
expect_named_fail "workflow-job-continue-on-error" "job continue-on-error passed" \
  assert_workflow_failure_wiring "$work/ci-job-continue.yml"
echo "ok   workflow-job-continue-on-error"
test_workflow_verify_failure_wiring "$HERE/../../.github/workflows/ci.yml"

sed '/python3 -I tools\/ci\/renovate_presets.py/d' "$HERE/../../.github/workflows/ci.yml" \
  > "$work/ci-no-check.yml"
if assert_wiring "$work/ci-no-check.yml" workflow "python3 -I tools/ci/renovate_presets.py"; then
  echo "FAIL wiring: workflow copy without checker passed" >&2
  exit 1
fi
plant_replacement "$HERE/../../.github/workflows/ci.yml" "$work/ci-signer-literal.yml" \
  "export RENOVATE_IMAGE RENOVATE_SIGNED_REPO RENOVATE_SIGNER_ISSUER RENOVATE_SIGNER" \
  "RENOVATE_SIGNER=https://github.com/renovatebot/renovate/.github/workflows/build.yml@refs/heads/main
          export RENOVATE_IMAGE RENOVATE_SIGNED_REPO RENOVATE_SIGNER_ISSUER RENOVATE_SIGNER"
expect_named_fail "workflow-no-signer-literal" "workflow signer literal passed" \
  assert_wiring "$work/ci-signer-literal.yml" workflow \
  "renovatebot/renovate/.github/workflows/build.yml" absent
plant_replacement "$HERE/../../Makefile" "$work/make-signer-literal" \
  "export RENOVATE_IMAGE RENOVATE_SIGNED_REPO RENOVATE_SIGNER_ISSUER RENOVATE_SIGNER" \
  "RENOVATE_SIGNER=https://github.com/renovatebot/renovate/.github/workflows/build.yml@refs/heads/main
	export RENOVATE_IMAGE RENOVATE_SIGNED_REPO RENOVATE_SIGNER_ISSUER RENOVATE_SIGNER"
expect_named_fail "makefile-no-signer-literal" "Makefile signer literal passed" \
  assert_wiring "$work/make-signer-literal" makefile \
  "renovatebot/renovate/.github/workflows/build.yml" absent
sed '/renovate_image_pull\.sh/d' "$HERE/../../.github/workflows/ci.yml" > "$work/ci-no-pull.yml"
if assert_wiring "$work/ci-no-pull.yml" workflow "tools/ci/renovate_image_pull.sh"; then
  echo "FAIL wiring: workflow copy without renovate_image_pull.sh passed" >&2
  exit 1
fi
sed '/python3 -I tools\/ci\/renovate_presets.py/d' "$HERE/../../Makefile" \
  > "$work/make-no-check"
if assert_wiring "$work/make-no-check" makefile "python3 -I tools/ci/renovate_presets.py"; then
  echo "FAIL wiring: Makefile copy without checker passed" >&2
  exit 1
fi
test_workflow_timeout
echo "ok   checker-wiring"
