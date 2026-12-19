#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Planted cases for renovate_group_check.py. Writes synthetic renovate.json fixtures into a
# scratch directory and checks exit status and diagnostic output on each case, plus the live
# repository renovate.json.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
check="$HERE/renovate_group_check.py"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

failures=0

# check_case NAME WANT_RC GOT_RC NEEDLE OUTPUT [NEEDLE2]: record ok/FAIL for one test case.
check_case() {
  local name="$1" want="$2" got="$3" needle="$4" out="$5" needle2="${6:-}"
  if [ "$got" -ne "$want" ]; then
    printf 'FAIL %s: exit %s, want %s\n%s\n' "$name" "$got" "$want" "$out" >&2
    failures=$((failures + 1))
    return 0
  fi
  case "$out" in
    *"$needle"*) ;;
    *)
      printf 'FAIL %s: output did not contain "%s"\n%s\n' "$name" "$needle" "$out" >&2
      failures=$((failures + 1))
      return 0
      ;;
  esac
  if [ -n "$needle2" ]; then
    case "$out" in
      *"$needle2"*) ;;
      *)
        printf 'FAIL %s: output did not contain "%s"\n%s\n' "$name" "$needle2" "$out" >&2
        failures=$((failures + 1))
        return 0
        ;;
    esac
  fi
  printf 'ok %s\n' "$name"
}

# run_fixture_case NAME WANT_RC NEEDLE JSON_PAYLOAD [NEEDLE2]: write fixture and run checker.
run_fixture_case() {
  local name="$1" want="$2" needle="$3" payload="$4" needle2="${5:-}"
  local file="$work/$name.json" rc=0 out
  printf '%s\n' "$payload" > "$file"
  out="$(python3 -I "$check" "$file" 2>&1)" || rc=$?
  check_case "$name" "$want" "$rc" "$needle" "$out" "$needle2"
}

# run_path_case NAME WANT_RC NEEDLE TARGET_PATH [NEEDLE2]: run checker on an existing path.
run_path_case() {
  local name="$1" want="$2" needle="$3" target="$4" needle2="${5:-}"
  local rc=0 out
  out="$(python3 -I "$check" "$target" 2>&1)" || rc=$?
  check_case "$name" "$want" "$rc" "$needle" "$out" "$needle2"
}

# 1. F1 shape: custom.regex catch-all after rust group rule steals Cargo.toml rust-version -> exit 3.
run_fixture_case "f1-shape-refused" 3 \
  'refused: packageRules[1] (groupName "upstream specs") covers packageRules[0] (groupName "rust")' \
  '{
  "customManagers": [
    {
      "customType": "regex",
      "managerFilePatterns": ["/^Cargo\\.toml$/"],
      "matchStrings": ["rust-version = \"(?<currentValue>[0-9.]+)\""],
      "depNameTemplate": "rust",
      "datasourceTemplate": "rust-version"
    }
  ],
  "packageRules": [
    {
      "matchDepNames": ["rust"],
      "matchDatasources": ["rust-version"],
      "groupName": "rust"
    },
    {
      "matchManagers": ["custom.regex"],
      "groupName": "upstream specs",
      "automerge": false
    }
  ]
}'

# 2. Same F1 rules reordered so rust comes after upstream specs -> exit 0.
run_fixture_case "f1-reordered-accepted" 0 \
  "ok:" \
  '{
  "customManagers": [
    {
      "customType": "regex",
      "managerFilePatterns": ["/^Cargo\\.toml$/"],
      "matchStrings": ["rust-version = \"(?<currentValue>[0-9.]+)\""],
      "depNameTemplate": "rust",
      "datasourceTemplate": "rust-version"
    }
  ],
  "packageRules": [
    {
      "matchManagers": ["custom.regex"],
      "groupName": "upstream specs",
      "automerge": false
    },
    {
      "matchDepNames": ["rust"],
      "matchDatasources": ["rust-version"],
      "groupName": "rust"
    }
  ]
}'

# 3. Two covering rules with the same groupName -> exit 0.
run_fixture_case "same-groupname-accepted" 0 \
  "ok:" \
  '{
  "packageRules": [
    {
      "matchManagers": ["cargo"],
      "matchDepNames": ["serde"],
      "groupName": "cargo-shared"
    },
    {
      "matchManagers": ["cargo"],
      "groupName": "cargo-shared"
    }
  ]
}'

# 4. Disjoint matchDepNames -> exit 0.
run_fixture_case "disjoint-depnames-accepted" 0 \
  "ok:" \
  '{
  "packageRules": [
    {
      "matchDepNames": ["rust"],
      "groupName": "rust"
    },
    {
      "matchDepNames": ["cargo-zigbuild"],
      "groupName": "zigbuild"
    }
  ]
}'

# 5. Direct list superset on a later rule with a different groupName -> exit 3.
run_fixture_case "list-superset-refused" 3 \
  'refused: packageRules[1] (groupName "tonic-all") covers packageRules[0] (groupName "tonic-core")' \
  '{
  "packageRules": [
    {
      "matchPackageNames": ["tonic", "prost"],
      "groupName": "tonic-core"
    },
    {
      "matchPackageNames": ["tonic", "tonic-build", "prost", "prost-types"],
      "groupName": "tonic-all"
    }
  ]
}'

# 6. Narrower later rule carving out one file from custom.regex -> exit 0.
run_fixture_case "narrower-later-rule-accepted" 0 \
  "ok:" \
  '{
  "packageRules": [
    {
      "matchManagers": ["custom.regex"],
      "groupName": "upstream specs"
    },
    {
      "matchManagers": ["custom.regex"],
      "matchFileNames": ["tools/ci/tool-versions.env"],
      "groupName": "workflow gate tools"
    }
  ]
}'

# 7. Shadowing a groupName: null opt-out rule with a later broader rule -> exit 3.
run_fixture_case "null-groupname-shadowed-refused" 3 \
  'refused: packageRules[1] (groupName "gha") covers packageRules[0] (groupName null)' \
  '{
  "packageRules": [
    {
      "matchManagers": ["github-actions"],
      "matchPackageNames": ["plurano/horistes"],
      "groupName": null
    },
    {
      "matchManagers": ["github-actions"],
      "groupName": "gha"
    }
  ]
}'

# 8. Multiple shadowed pairs in one config are all reported -> exit 3.
run_fixture_case "multiple-refusals-reported" 3 \
  'packageRules[1] (groupName "broad-npm") covers packageRules[0] (groupName "narrow-npm")' \
  '{
  "packageRules": [
    {
      "matchManagers": ["npm"],
      "matchDepNames": ["vite"],
      "groupName": "narrow-npm"
    },
    {
      "matchManagers": ["npm"],
      "groupName": "broad-npm"
    },
    {
      "matchManagers": ["gomod"],
      "matchDepNames": ["foo"],
      "groupName": "narrow-go"
    },
    {
      "matchManagers": ["gomod"],
      "groupName": "broad-go"
    }
  ]
}' \
  'packageRules[3] (groupName "broad-go") covers packageRules[2] (groupName "narrow-go")'

# 9. Unsupported match* key on a group rule -> exit 1 (input error).
run_fixture_case "unsupported-match-key" 1 \
  "packageRules[0]: unsupported matcher key 'matchDepTypes'" \
  '{
  "packageRules": [
    {
      "matchDepTypes": ["devDependencies"],
      "groupName": "dev"
    }
  ]
}'

# 10. Duplicate JSON key refused -> exit 1 (input error).
run_fixture_case "duplicate-json-key" 1 \
  "duplicate JSON key 'groupName'" \
  '{
  "packageRules": [
    {
      "matchManagers": ["npm"],
      "groupName": "a",
      "groupName": "b"
    }
  ]
}'

# 11. Boundary: exact 1 MiB accepted (0), 1 MiB + 1 byte refused as input error (1).
at_cap_file="$work/at-cap.json"
oversize_file="$work/oversize.json"
python3 -I -c '
import pathlib, sys
cap = 1 << 20
body = b"{\"packageRules\":[]}"
pathlib.Path(sys.argv[1]).write_bytes(body + b" " * (cap - len(body)))
pathlib.Path(sys.argv[2]).write_bytes(b" " * (cap + 1))
' "$at_cap_file" "$oversize_file"
run_path_case "at-cap-accepted" 0 "ok:" "$at_cap_file"
run_path_case "oversize-input-error" 1 "byte limit" "$oversize_file"

# 11b. List matching as Renovate does it: `*`, equal patterns without case, `!` patterns.
run_fixture_case "star-after-literal-depnames-refused" 3 \
  'refused: packageRules[1] (groupName "b") covers packageRules[0] (groupName "a")' \
  '{
  "packageRules": [
    {
      "matchDepNames": ["tonic"],
      "groupName": "a"
    },
    {
      "matchDepNames": ["*"],
      "groupName": "b"
    }
  ]
}'

run_fixture_case "star-after-cargo-managers-refused" 3 \
  'refused: packageRules[1] (groupName "b") covers packageRules[0] (groupName "a")' \
  '{
  "packageRules": [
    {
      "matchManagers": ["cargo"],
      "groupName": "a"
    },
    {
      "matchManagers": ["*"],
      "groupName": "b"
    }
  ]
}'

run_fixture_case "star-after-missing-matcher-refused" 3 \
  'refused: packageRules[1] (groupName "b") covers packageRules[0] (groupName "a")' \
  '{
  "packageRules": [
    {
      "matchManagers": ["cargo"],
      "groupName": "a"
    },
    {
      "matchManagers": ["cargo"],
      "matchDepNames": ["*"],
      "groupName": "b"
    }
  ]
}'

run_fixture_case "identical-regex-lists-refused" 3 \
  'refused: packageRules[1] (groupName "b") covers packageRules[0] (groupName "a")' \
  '{
  "packageRules": [
    {
      "matchPackageNames": ["/^tonic(-.*)?$/"],
      "groupName": "a"
    },
    {
      "matchPackageNames": ["/^tonic(-.*)?$/"],
      "groupName": "b"
    }
  ]
}'

run_fixture_case "identical-glob-lists-refused" 3 \
  'refused: packageRules[1] (groupName "b") covers packageRules[0] (groupName "a")' \
  '{
  "packageRules": [
    {
      "matchPackageNames": ["tonic-*"],
      "groupName": "a"
    },
    {
      "matchPackageNames": ["tonic-*"],
      "groupName": "b"
    }
  ]
}'

run_fixture_case "same-name-other-case-refused" 3 \
  'refused: packageRules[1] (groupName "b") covers packageRules[0] (groupName "a")' \
  '{
  "packageRules": [
    {
      "matchPackageNames": ["Tonic"],
      "groupName": "a"
    },
    {
      "matchPackageNames": ["tonic"],
      "groupName": "b"
    }
  ]
}'

run_fixture_case "negation-only-later-list-refused" 3 \
  'refused: packageRules[1] (groupName "b") covers packageRules[0] (groupName "a")' \
  '{
  "packageRules": [
    {
      "matchPackageNames": ["serde", "!tonic"],
      "groupName": "a"
    },
    {
      "matchPackageNames": ["!tonic"],
      "groupName": "b"
    }
  ]
}'

run_fixture_case "star-with-negation-accepted" 0 \
  'ok:' \
  '{
  "packageRules": [
    {
      "matchPackageNames": ["tonic"],
      "groupName": "a"
    },
    {
      "matchPackageNames": ["*", "!tonic"],
      "groupName": "b"
    }
  ]
}'

run_fixture_case "narrower-later-literal-list-accepted" 0 \
  'ok:' \
  '{
  "packageRules": [
    {
      "matchPackageNames": ["tonic", "prost"],
      "groupName": "a"
    },
    {
      "matchPackageNames": ["tonic"],
      "groupName": "b"
    }
  ]
}'

run_fixture_case "regex-case-differs-accepted" 0 \
  'ok:' \
  '{
  "packageRules": [
    {
      "matchPackageNames": ["/^tonic/"],
      "groupName": "a"
    },
    {
      "matchPackageNames": ["/^Tonic/"],
      "groupName": "b"
    }
  ]
}'

run_fixture_case "literal-after-star-accepted" 0 \
  'ok:' \
  '{
  "packageRules": [
    {
      "matchPackageNames": ["*"],
      "groupName": "a"
    },
    {
      "matchPackageNames": ["tonic"],
      "groupName": "b"
    }
  ]
}'

# 11c. custom.regex mapping compares manager and template names without case.
run_fixture_case "custom-regex-case-refused" 3 \
  'refused: packageRules[1] (groupName "upstream specs") covers packageRules[0] (groupName "rust")' \
  '{
  "customManagers": [
    {
      "customType": "regex",
      "managerFilePatterns": ["/^Cargo\\.toml$/"],
      "matchStrings": ["rust-version = \"(?<currentValue>[0-9.]+)\""],
      "depNameTemplate": "rust",
      "datasourceTemplate": "rust-version"
    }
  ],
  "packageRules": [
    {
      "matchDepNames": ["Rust"],
      "matchDatasources": ["Rust-Version"],
      "groupName": "rust"
    },
    {
      "matchManagers": ["Custom.Regex"],
      "groupName": "upstream specs"
    }
  ]
}'

# 11c2. Non-ASCII text is compared as written; casefold-style expansion (sharp s = ss) is undecided.
run_fixture_case "sharp-s-not-equated-accepted" 0 \
  'ok:' \
  '{
  "packageRules": [
    {
      "matchFileNames": ["straße/Cargo.toml"],
      "groupName": "a"
    },
    {
      "matchFileNames": ["strasse/Cargo.toml"],
      "groupName": "b"
    }
  ]
}'

run_fixture_case "ascii-case-with-non-ascii-refused" 3 \
  'refused: packageRules[1] (groupName "b") covers packageRules[0] (groupName "a")' \
  '{
  "packageRules": [
    {
      "matchFileNames": ["Straße/Cargo.toml"],
      "groupName": "a"
    },
    {
      "matchFileNames": ["Straße/CARGO.toml", "Straße/Cargo.toml"],
      "groupName": "b"
    }
  ]
}'

run_fixture_case "custom-regex-non-ascii-template-accepted" 0 \
  'ok:' \
  '{
  "customManagers": [
    {
      "customType": "regex",
      "managerFilePatterns": ["/^Cargo\\.toml$/"],
      "matchStrings": ["rust-version = \"(?<currentValue>[0-9.]+)\""],
      "depNameTemplate": "straße",
      "datasourceTemplate": "rust-version"
    }
  ],
  "packageRules": [
    {
      "matchDepNames": ["strasse"],
      "groupName": "rust"
    },
    {
      "matchManagers": ["custom.regex"],
      "groupName": "upstream specs"
    }
  ]
}'

run_fixture_case "custom-regex-non-ascii-literal-accepted" 0 \
  'ok:' \
  '{
  "customManagers": [
    {
      "customType": "regex",
      "managerFilePatterns": ["/^Cargo\\.toml$/"],
      "matchStrings": ["rust-version = \"(?<currentValue>[0-9.]+)\""],
      "depNameTemplate": "strasse",
      "datasourceTemplate": "rust-version"
    }
  ],
  "packageRules": [
    {
      "matchDepNames": ["straße"],
      "groupName": "rust"
    },
    {
      "matchManagers": ["custom.regex"],
      "groupName": "upstream specs"
    }
  ]
}'

# 11e. Exclusions in matchDatasources/matchDepNames are honoured when a custom manager is named.
run_fixture_case "custom-regex-datasource-regex-exclusion-accepted" 0 \
  'ok:' \
  '{
  "customManagers": [
    {
      "customType": "regex",
      "managerFilePatterns": ["/^Cargo\\.toml$/"],
      "matchStrings": ["rust-version = \"(?<currentValue>[0-9.]+)\""],
      "depNameTemplate": "rust",
      "datasourceTemplate": "rust-version"
    }
  ],
  "packageRules": [
    {
      "matchDepNames": ["rust"],
      "matchDatasources": ["!/^rust-version$/"],
      "groupName": "rust"
    },
    {
      "matchManagers": ["custom.regex"],
      "groupName": "upstream specs"
    }
  ]
}'

run_fixture_case "custom-regex-datasource-literal-exclusion-accepted" 0 \
  'ok:' \
  '{
  "customManagers": [
    {
      "customType": "regex",
      "managerFilePatterns": ["/^Cargo\\.toml$/"],
      "matchStrings": ["rust-version = \"(?<currentValue>[0-9.]+)\""],
      "depNameTemplate": "rust",
      "datasourceTemplate": "rust-version"
    }
  ],
  "packageRules": [
    {
      "matchDepNames": ["rust"],
      "matchDatasources": ["*", "!Rust-Version"],
      "groupName": "rust"
    },
    {
      "matchManagers": ["custom.regex"],
      "groupName": "upstream specs"
    }
  ]
}'

run_fixture_case "custom-regex-depname-literal-exclusion-accepted" 0 \
  'ok:' \
  '{
  "customManagers": [
    {
      "customType": "regex",
      "managerFilePatterns": ["/^Cargo\\.toml$/"],
      "matchStrings": ["rust-version = \"(?<currentValue>[0-9.]+)\""],
      "depNameTemplate": "rust",
      "datasourceTemplate": "rust-version"
    }
  ],
  "packageRules": [
    {
      "matchDatasources": ["rust-version"],
      "matchDepNames": ["*", "!rust"],
      "groupName": "rust"
    },
    {
      "matchManagers": ["custom.regex"],
      "groupName": "upstream specs"
    }
  ]
}'

run_fixture_case "custom-regex-depname-glob-exclusion-accepted" 0 \
  'ok:' \
  '{
  "customManagers": [
    {
      "customType": "regex",
      "managerFilePatterns": ["/^Cargo\\.toml$/"],
      "matchStrings": ["rust-version = \"(?<currentValue>[0-9.]+)\""],
      "depNameTemplate": "rust",
      "datasourceTemplate": "rust-version"
    }
  ],
  "packageRules": [
    {
      "matchDatasources": ["rust-version"],
      "matchDepNames": ["*", "!ru*"],
      "groupName": "rust"
    },
    {
      "matchManagers": ["custom.regex"],
      "groupName": "upstream specs"
    }
  ]
}'

run_fixture_case "custom-regex-other-exclusion-refused" 3 \
  'refused: packageRules[1] (groupName "upstream specs") covers packageRules[0] (groupName "rust")' \
  '{
  "customManagers": [
    {
      "customType": "regex",
      "managerFilePatterns": ["/^Cargo\\.toml$/"],
      "matchStrings": ["rust-version = \"(?<currentValue>[0-9.]+)\""],
      "depNameTemplate": "rust",
      "datasourceTemplate": "rust-version"
    }
  ],
  "packageRules": [
    {
      "matchDatasources": ["rust-version"],
      "matchDepNames": ["*", "!tonic"],
      "groupName": "rust"
    },
    {
      "matchManagers": ["custom.regex"],
      "groupName": "upstream specs"
    }
  ]
}'

run_fixture_case "custom-regex-wildcard-refused" 3 \
  'refused: packageRules[1] (groupName "upstream specs") covers packageRules[0] (groupName "rust")' \
  '{
  "customManagers": [
    {
      "customType": "regex",
      "managerFilePatterns": ["/^Cargo\\.toml$/"],
      "matchStrings": ["rust-version = \"(?<currentValue>[0-9.]+)\""],
      "depNameTemplate": "rust",
      "datasourceTemplate": "rust-version"
    }
  ],
  "packageRules": [
    {
      "matchDatasources": ["rust-version"],
      "matchDepNames": ["*"],
      "groupName": "rust"
    },
    {
      "matchManagers": ["custom.regex"],
      "groupName": "upstream specs"
    }
  ]
}'

# 11d. A FIFO is an input error, and the checker must not block on it: run under a deadline.
if command -v mkfifo >/dev/null 2>&1 && mkfifo "$work/pipe.json"; then
  rc=0
  out="$(python3 -I "$HERE/run_bounded.py" 20 python3 -I "$check" "$work/pipe.json" 2>&1)" || rc=$?
  check_case "fifo-input-error" 1 "$rc" "expected a regular file" "$out"
else
  printf 'skip fifo-input-error: mkfifo is missing\n'
fi

# 11e. A later `!` literal that equals no literal of the earlier list still covers it -> exit 3.
run_fixture_case "star-with-other-negation-refused" 3 \
  'refused: packageRules[1] (groupName "everything") covers packageRules[0] (groupName "tonic")' \
  '{
  "packageRules": [
    { "matchDepNames": ["tonic"], "groupName": "tonic" },
    { "matchDepNames": ["*", "!prost"], "groupName": "everything" }
  ]
}'

# 11f. A later `!` glob stays undecided against an earlier literal -> exit 0.
run_fixture_case "star-with-glob-negation-accepted" 0 "ok:" \
  '{
  "packageRules": [
    { "matchDepNames": ["tonic"], "groupName": "tonic" },
    { "matchDepNames": ["*", "!ton*"], "groupName": "everything" }
  ]
}'

# 11g. matchPackageNames naming a custom manager through packageNameTemplate -> exit 3.
run_fixture_case "custom-regex-package-name-template-refused" 3 \
  'refused: packageRules[1] (groupName "upstream specs") covers packageRules[0] (groupName "rust")' \
  '{
  "customManagers": [
    {
      "customType": "regex",
      "managerFilePatterns": ["/^Cargo\\.toml$/"],
      "matchStrings": ["rust-version = \"(?<currentValue>[0-9.]+)\""],
      "depNameTemplate": "msrv",
      "packageNameTemplate": "rust-lang/rust",
      "datasourceTemplate": "github-releases"
    }
  ],
  "packageRules": [
    { "matchPackageNames": ["rust-lang/rust"], "groupName": "rust" },
    { "matchManagers": ["custom.regex"], "groupName": "upstream specs" }
  ]
}'

# 11h. Without packageNameTemplate the package name is the depName -> exit 3.
run_fixture_case "custom-regex-package-name-from-depname-refused" 3 \
  'refused: packageRules[1] (groupName "upstream specs") covers packageRules[0] (groupName "rust")' \
  '{
  "customManagers": [
    {
      "customType": "regex",
      "managerFilePatterns": ["/^Cargo\\.toml$/"],
      "matchStrings": ["rust-version = \"(?<currentValue>[0-9.]+)\""],
      "depNameTemplate": "rust",
      "datasourceTemplate": "rust-version"
    }
  ],
  "packageRules": [
    { "matchPackageNames": ["rust"], "groupName": "rust" },
    { "matchManagers": ["custom.regex"], "groupName": "upstream specs" }
  ]
}'

# 11i. matchPackageNames naming no template of any custom manager -> exit 0.
run_fixture_case "custom-regex-package-name-other-accepted" 0 "ok:" \
  '{
  "customManagers": [
    {
      "customType": "regex",
      "managerFilePatterns": ["/^Cargo\\.toml$/"],
      "matchStrings": ["rust-version = \"(?<currentValue>[0-9.]+)\""],
      "depNameTemplate": "rust",
      "packageNameTemplate": "rust-lang/rust",
      "datasourceTemplate": "rust-version"
    }
  ],
  "packageRules": [
    { "matchPackageNames": ["tonic"], "groupName": "tonic" },
    { "matchManagers": ["custom.regex"], "groupName": "upstream specs" }
  ]
}'

# 11i2. A captured packageName decides the package name, so the depName fallback is not used -> exit 0.
run_fixture_case "custom-regex-captured-package-name-accepted" 0 "ok:" \
  '{
  "customManagers": [
    {
      "customType": "regex",
      "managerFilePatterns": ["/^Cargo\\.toml$/"],
      "matchStrings": ["rust-version = \"(?<currentValue>[0-9.]+)\" # (?<packageName>\\S+)"],
      "depNameTemplate": "rust",
      "datasourceTemplate": "rust-version"
    }
  ],
  "packageRules": [
    { "matchPackageNames": ["rust"], "groupName": "rust" },
    { "matchManagers": ["custom.regex"], "groupName": "upstream specs" }
  ]
}'

# 11i3. An exclusion literal with a repeated slash stays undecided: minimatch collapses it -> exit 0.
run_fixture_case "repeated-slash-negation-accepted" 0 "ok:" \
  '{
  "packageRules": [
    { "matchFileNames": ["src/Cargo.toml"], "groupName": "src" },
    { "matchFileNames": ["*", "!src//Cargo.toml"], "groupName": "everything" }
  ]
}'

# 11i4. An exclusion literal with a parent reference stays undecided: minimatch reduces it -> exit 0.
run_fixture_case "parent-reference-negation-accepted" 0 "ok:" \
  '{
  "packageRules": [
    { "matchFileNames": ["src/Cargo.toml"], "groupName": "src" },
    { "matchFileNames": ["*", "!src/tmp/../Cargo.toml"], "groupName": "everything" }
  ]
}'

# 11i5. A sibling path exclusion is still decided disjoint -> exit 3.
run_fixture_case "sibling-path-negation-refused" 3 \
  'refused: packageRules[1] (groupName "everything") covers packageRules[0] (groupName "src")' \
  '{
  "packageRules": [
    { "matchFileNames": ["src/Cargo.toml"], "groupName": "src" },
    { "matchFileNames": ["*", "!src/other/Cargo.toml"], "groupName": "everything" }
  ]
}'

# 11i6. A repeated-slash exclusion does not decide a custom manager name -> exit 0.
run_fixture_case "custom-regex-repeated-slash-exclusion-accepted" 0 "ok:" \
  '{
  "customManagers": [
    {
      "customType": "regex",
      "managerFilePatterns": ["/^Cargo\\.toml$/"],
      "matchStrings": ["rust-version = \"(?<currentValue>[0-9.]+)\""],
      "depNameTemplate": "rust-lang/rust",
      "datasourceTemplate": "rust-version"
    }
  ],
  "packageRules": [
    { "matchDatasources": ["rust-version"], "matchDepNames": ["*", "!rust-lang//rust"], "groupName": "rust" },
    { "matchManagers": ["custom.regex"], "groupName": "upstream specs" }
  ]
}'

# run_patched_case NAME NEEDLE PATCH: run main() with PATCH applied to module m (os imported);
# want exit 1, NEEDLE on stderr and no traceback, all under a deadline.
run_patched_case() {
  local name="$1" needle="$2" patch="$3" rc=0 out
  printf '{ "packageRules": [] }\n' > "$work/$name.json"
  out="$(python3 -I "$HERE/run_bounded.py" 20 python3 -I -c "
import os, sys, time
sys.path.insert(0, sys.argv[1])
import renovate_group_check as m
$patch
sys.argv = ['renovate_group_check.py', sys.argv[2]]
sys.exit(m.main())
" "$HERE" "$work/$name.json" 2>&1)" || rc=$?
  case "$out" in
    *Traceback*) check_case "$name" 1 99 "$needle" "$out" ;;
    *) check_case "$name" 1 "$rc" "$needle" "$out" ;;
  esac
}

# 11j. A failing close is an input error, not a traceback.
run_patched_case "close-error-input-error" "cannot close" '
def failing_close(fd):
    raise OSError(5, "planted close failure")
os.close = failing_close'

# 11k. A read that outlasts the deadline is an input error instead of a hang.
run_patched_case "read-deadline-input-error" "did not finish within" '
m.READ_DEADLINE_SECONDS = 0.05
real_fstat = os.fstat
def slow_fstat(fd):
    time.sleep(1)
    return real_fstat(fd)
os.fstat = slow_fstat'

# 12. Live repository renovate.json -> exit 0.
run_path_case "live-renovate-json" 0 "ok:" "$ROOT/renovate.json"

if [ "$failures" -ne 0 ]; then
  exit 1
fi
