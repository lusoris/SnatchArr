#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Refuse a Codacy ESLint8 finding that a change adds: lint the changed files at their base and at HEAD.

Modes (one at a time):
  --base-ref REF     base = the merge base of REF and HEAD (make web-codacy-eslint, the pre-push hook)
  --base-commit SHA  base = SHA itself (CI: the pull request base of the checked-out merge commit)
  --self-test        replay the recorded report and the planted cases; offline
  --drift LISTING    compare a Codacy pattern listing (one ID per line) with the checked-in config; offline

The live modes resolve HEAD once and take the JavaScript and TypeScript files changed between base and
HEAD (git diff -M, so a renamed file is compared with its old content), plus the files a changed
.codacy.yml newly brings into scope. Each side applies the exclude_paths of its own commit's .codacy.yml:
the HEAD blobs Codacy lints at HEAD go into one scratch repository at their HEAD paths, the base blobs
Codacy linted at the base into another at their base paths, so a rename keeps its old extension and
exclusions. Each copy is linted with the ESLint8 tool of the pinned @codacy/analysis-cli
(tools/ci/codacy_opengrep/package.json) and the checked-in Codacy pattern list
(tools/ci/codacy_eslint/eslint8.config.json). A key is (pattern, HEAD path, source line with only its
indentation dropped); every key whose HEAD count exceeds its base count fails, so a finding already on the
base line passes and the recorded debt never grows. No baseline file is kept. HEAD means the committed
tree: commit first.

The HEAD copy also holds a planted canary (testdata/object-injection-canary.ts.txt, the shape Codacy
reported on pull request 1525 line 168), which must draw exactly one ESLint8_security_detect-object-injection
finding, so a scan whose rules stopped firing fails; every live run lints it, also when no linted file
changed. With CODACY_PROJECT_TOKEN or CODACY_API_TOKEN set the live modes also compare the config with the
patterns Codacy enables live (tool uuid in the config metadata).

Type information is off (CODACY_ESLINT_TYPE_INFO=off): web/tsconfig.json extends the generated
$app/tsconfig, and a type-aware run over web exhausted a 6 GB node heap (measured 2026-12-10), so the 25
type-aware rules Codacy runs in the cloud do not run here. A follow-up unit measures them on changed files.
"""

from __future__ import annotations

import argparse
import copy
import os
import re
import sys
import tempfile
from collections import Counter
from collections.abc import Callable, Mapping
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

import codacy_opengrep_scan as og
from codacy_config import covered, load_unique
from codacy_opengrep_scan import ScanError

ROOT = Path(__file__).resolve().parents[2]
CONFIG = "tools/ci/codacy_eslint/eslint8.config.json"
FIXTURES = "tools/ci/codacy_eslint/testdata"
LISTING = f"{FIXTURES}/enabled-eslint8-ids.txt"
SAMPLE_REPORT = f"{FIXTURES}/report-sample.json"
CANARY_SOURCE = f"{FIXTURES}/object-injection-canary.ts.txt"
CANARY_PATH = "web/e2e/codacy-eslint-canary.ts"  # where the HEAD scan copy holds CANARY_SOURCE
CANARY_RULE = "ESLint8_security_detect-object-injection"
TOOL_ID = "ESLint8"
PAYLOAD = "tools/ci/codacy_opengrep/node_modules/@codacy/tools-eslint-8/payload/package.json"
HOME_DIR = ".cache/codacy-eslint"  # CODACY_GLOBAL_DIR: the installed ESLint8 payload, kept between runs
# The JavaScript and TypeScript patterns of the pinned ESLint8 adapter (@codacy/tools-eslint-8
# dist/metadata.js filePatterns); its .vue, YAML and JSON patterns are outside the config's languages.
SUFFIXES = (".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx")
TYPE_OFF = "CODACY_ESLINT_TYPE_INFO=off"
CODACY_YML = ".codacy.yml"
PATH_RE = re.compile(r"[A-Za-z0-9_@+][A-Za-z0-9_.@+/-]{0,250}")
STATUS_RE = re.compile(r"[AMT]|R[0-9]{1,3}")
# The key keeps each source line verbatim from its first to its last visible character; og.fingerprint
# collapses only what lies between these spans (indentation, line ends). Whitespace inside a line, in
# code, a string, a template or a regular expression literal alike, keeps two lines apart.
LINE_SPAN_RE = re.compile(r"\S(?:[^\n]*\S)?")
MAX_FILES = 512
MAX_TREE_PATHS = 100_000
MAX_ISSUES = 20_000
NODE_HEAP_MB = 4096
# Measured 2026-12-10: install 12 s on an empty home, analyze 1 to 4 s; three bounded calls stay within 15 min.
INSTALL_TIMEOUT_SECONDS = 300
CLI_TIMEOUT_SECONDS = 300
TOOL_TIMEOUT_MS = 270_000


def merge_base(root: Path, ref: str, head: str) -> str:
    """Return the merge base of REF and the commit HEAD; REF reaches git only through og.resolve_commit's stdin."""
    other = og.resolve_commit(root, ref)
    result = og.git(root, "merge-base", other, head)
    sha = result.stdout.strip()
    if result.returncode != 0 or og.COMMIT_RE.fullmatch(sha) is None:
        raise ScanError(f"no merge base of {ref} and {head[:12]}: {result.stderr.strip()}")
    return sha


def parse_excludes(text: str | None) -> list[str]:
    """Return the top-level exclude_paths of one .codacy.yml TEXT (None: the commit has none, so nothing is excluded)."""
    if text is None:
        return []
    try:
        data = load_unique(text)
    except ValueError as err:
        raise ScanError(f"cannot read {CODACY_YML}: {err}") from err
    paths = data.get("exclude_paths") if isinstance(data, dict) else None
    if not isinstance(paths, list) or not all(isinstance(item, str) for item in paths):
        raise ScanError(f"{CODACY_YML}: exclude_paths must be a list of strings")
    return paths


def exclude_paths(root: Path, commit: str) -> list[str]:
    """Return the exclude_paths of .codacy.yml as committed at COMMIT: the working tree never narrows a scan."""
    return parse_excludes(blob(root, commit, CODACY_YML, missing_ok=True))


def checked_path(path: str) -> str:
    """Return PATH when it is a plain relative path (allow-list); refuse anything else."""
    if PATH_RE.fullmatch(path) is None or ".." in path.split("/"):
        raise ScanError(f"refusing path {path!r}: not a plain relative path")
    return path


def parse_changes(output: str) -> list[tuple[str, str]]:
    """Return (HEAD path, base path) pairs from `git diff --name-status -z -M`; the base path of an added file is ""."""
    fields = output.split("\0")
    if fields and not fields[-1]:
        fields.pop()
    pairs: list[tuple[str, str]] = []
    index = 0
    for _ in range(len(fields)):
        if index >= len(fields):
            break
        status = fields[index]
        width = 3 if status.startswith("R") else 2
        if STATUS_RE.fullmatch(status) is None or index + width > len(fields):
            raise ScanError(f"unexpected git diff record at field {index}: {status!r}")
        if width == 3:
            pairs.append((fields[index + 2], fields[index + 1]))
        else:
            pairs.append((fields[index + 1], "" if status == "A" else fields[index + 1]))
        index += width
    return pairs


def wanted(path: str, excludes: list[str]) -> bool:
    """Report whether Codacy's ESLint8 lints PATH: a JavaScript or TypeScript file outside exclude_paths."""
    return path.endswith(SUFFIXES) and not covered(path, excludes)


def plan(changed: list[tuple[str, str]], tree: list[str], head_excludes: list[str], base_excludes: list[str]) -> list[tuple[str, str]]:
    """Return the (HEAD path, base path) pairs to lint, sorted; the base path is "" where Codacy linted no base file.

    CHANGED are the diff's pairs; TREE are the HEAD paths, read for the files a changed exclude list newly
    brings into scope (Codacy lints them as wholly new). Each side keeps only what its own exclusions let Codacy lint.
    """
    selected = dict(changed)
    if head_excludes != base_excludes:
        for path in tree:
            if path not in selected and wanted(path, head_excludes) and not wanted(path, base_excludes):
                selected[path] = ""
    return sorted((head, old if old and wanted(old, base_excludes) else "") for head, old in selected.items() if wanted(head, head_excludes))


def tree_paths(root: Path, commit: str) -> list[str]:
    """Return every file path of COMMIT's tree."""
    result = og.git(root, "ls-tree", "-r", "-z", "--name-only", commit)
    if result.returncode != 0:
        raise ScanError(f"git ls-tree {commit[:12]} failed: {result.stderr.strip()}")
    paths = [path for path in result.stdout.split("\0") if path]
    if len(paths) > MAX_TREE_PATHS:
        raise ScanError(f"{len(paths)} paths in {commit[:12]}, at most {MAX_TREE_PATHS}")
    return paths


def changes(root: Path, base: str, head: str) -> list[tuple[str, str]]:
    """Return the linted (HEAD path, base path) pairs between the commits BASE and HEAD, renames followed."""
    result = og.git(root, "diff", "--no-ext-diff", "--name-status", "-z", "-M", "--diff-filter=AMRT", base, head, "--")
    if result.returncode != 0:
        raise ScanError(f"git diff {base[:12]} {head[:12]} failed: {result.stderr.strip()}")
    head_excludes, base_excludes = exclude_paths(root, head), exclude_paths(root, base)
    tree = tree_paths(root, head) if head_excludes != base_excludes else []
    pairs = [(checked_path(path), checked_path(old) if old else "") for path, old in plan(parse_changes(result.stdout), tree, head_excludes, base_excludes)]
    if len(pairs) > MAX_FILES:
        raise ScanError(f"{len(pairs)} changed JavaScript or TypeScript files, at most {MAX_FILES}")
    if any(path == CANARY_PATH for path, _old in pairs):
        raise ScanError(f"{CANARY_PATH} is the canary's place in the scan copy; rename that file")
    return pairs


def fits(text: str, size: int) -> bool:
    """Return whether TEXT can be the text-mode reading of a blob of SIZE bytes.

    Text mode reads CRLF as LF (one byte less) and a lone CR as LF (no change), and a CR that ends the blob
    merges with the batch's closing newline (one byte less): SIZE lies from the UTF-8 length up to that
    length plus one per LF plus one.
    """
    length = len(text.encode("utf-8"))
    return length <= size <= length + text.count("\n") + 1


def blob(root: Path, commit: str, path: str, missing_ok: bool = False) -> str | None:
    """Return the text of PATH at COMMIT; None when MISSING_OK and COMMIT has no PATH.

    The object name reaches git on stdin, never as an argument. Git's output is read as text, so CRLF and a
    lone CR arrive as LF. ESLint 8.57.1 counts CRLF, CR and LF as one line break (lib/shared/ast-utils.js);
    of the enabled rules only security/detect-bidi-characters splits lines itself, on CRLF and LF alike, and
    no-irregular-whitespace leaves CR out, so a CRLF file keeps its findings and their lines.
    """
    try:
        found = og.git(root, "cat-file", "--batch", stdin=f"{commit}:{path}\n")
    except UnicodeDecodeError as err:
        raise ScanError(f"{path} at {commit[:12]} is not UTF-8 text: {err}") from err
    fields, text = og.batch_header(found.stdout)
    if missing_ok and found.returncode == 0 and fields[1:] == ["missing"]:
        return None
    if found.returncode != 0 or len(fields) != 3 or fields[1] != "blob" or not fields[2].isdigit() or not found.stdout.endswith("\n") or not fits(text, int(fields[2])):
        raise ScanError(f"cannot read {path} at {commit[:12]} as one blob")
    return text


def text_blob(root: Path, commit: str, path: str) -> str:
    """Return the text of PATH at COMMIT; refuse a missing file."""
    text = blob(root, commit, path)
    if text is None:
        raise ScanError(f"{path} missing at {commit[:12]}")
    return text


def write_copy(directory: Path, files: Mapping[str, str]) -> None:
    """Write FILES (path -> text) into a new git repository at DIRECTORY and commit them; the CLI lints tracked files.

    Line ends are written as found and every file is force-added, so neither newline translation nor a
    global excludes file changes what the CLI lints.
    """
    directory.mkdir(parents=True)
    for path, text in files.items():
        target = directory / path
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(text, encoding="utf-8", newline="")
    quiet = ("-c", "commit.gpgsign=false", "-c", "core.autocrlf=false", "-c", "user.name=codacy-eslint", "-c", "user.email=codacy-eslint@example.invalid")
    for args in (("init", "--quiet", "-b", "main"), ("-c", "core.autocrlf=false", "add", "--all", "--force"), (*quiet, "commit", "--quiet", "-m", "scan copy")):
        result = og.git(directory, *args)
        if result.returncode != 0:
            raise ScanError(f"scan copy: git {' '.join(args[-4:])} failed: {result.stderr.strip()}")


def eslint_pin(root: Path) -> str:
    """Return the ESLint version the pinned CLI's ESLint8 payload installs."""
    data = og.load_json(root / PAYLOAD)
    dependencies = data.get("dependencies") if isinstance(data, dict) else None
    version = dependencies.get("eslint") if isinstance(dependencies, dict) else None
    if not isinstance(version, str) or og.VERSION_RE.fullmatch(version) is None:
        raise ScanError(f"{PAYLOAD}: no exact eslint version (run npm ci --ignore-scripts in tools/ci/codacy_opengrep)")
    return version


def cli_environment(home: Path) -> dict[str, str]:
    """Return the CLI environment: no caller CODACY_* variable, the cached home, type information off, a larger heap."""
    return {**og.cli_env(os.environ, home), "CODACY_ESLINT_TYPE_INFO": "off", "NODE_OPTIONS": f"--max-old-space-size={NODE_HEAP_MB}"}


def install(root: Path, home: Path) -> None:
    """Install the pinned ESLint8 payload into HOME; the CLI leaves an existing install as is."""
    result = og.run_capture([str(og.cli_path(root)), "install", "--tool", TOOL_ID, "--no-update-notifier"], root, INSTALL_TIMEOUT_SECONDS, cli_environment(home))
    if result.returncode != 0:
        raise ScanError(f"{TOOL_ID} install failed (rc {result.returncode}): {(result.stderr or result.stdout).strip()[-400:]}")


def lint(root: Path, home: Path, directory: Path) -> object:
    """Run the pinned CLI's ESLint8 tool over the scan copy DIRECTORY and return its JSON report."""
    report = directory.parent / f"{directory.name}-report.json"
    argv = [str(og.cli_path(root)), "analyze", ".", "--tool", TOOL_ID, "--config-file", str(root / CONFIG), "--output-format", "json", "--output", str(report)]
    argv += ["--fail-if-missing", "--parallel-tools", "1", "--tool-timeout", str(TOOL_TIMEOUT_MS), "--no-log", "--no-update-notifier"]
    result = og.run_capture(argv, directory, CLI_TIMEOUT_SECONDS, cli_environment(home))
    if result.returncode not in (0, 1) or not report.is_file():
        raise ScanError(f"{TOOL_ID} analysis failed (rc {result.returncode}): {(result.stderr or result.stdout).strip()[-400:]}")
    return og.load_json(report)


def type_off_notice(error: object) -> bool:
    """Report whether ERROR is the info notice that type-aware rules did not run because this scan turns type information off."""
    return isinstance(error, dict) and error.get("kind") == "TypeInfoUnavailable" and error.get("level") == "info" and TYPE_OFF in str(error.get("message", ""))


def report_problems(report: object, version: str) -> tuple[list[object], list[str]]:
    """Return the issues of REPORT and why it cannot be trusted: another tool or config, a tool error, too many issues."""
    errors, issues, _result = og.report_lists(report, TOOL_ID)
    problems = og.capability_problems(report, version, (TOOL_ID, "ESLint")) if isinstance(report, dict) else ["report is not a JSON object"]
    problems += [f"tool error: {item}" for item in errors if not type_off_notice(item)]
    if len(issues) > MAX_ISSUES:
        problems.append(f"{len(issues)} issues, at most {MAX_ISSUES}")
    return issues, problems


def key_counts(issues: list[object]) -> Counter[str]:
    """Count the line-number-independent keys of ISSUES."""
    return Counter(og.fingerprint(issue, LINE_SPAN_RE) for issue in issues)


def at_head_paths(issues: list[object], renamed: Mapping[str, str]) -> list[object]:
    """Return the base ISSUES with each base path RENAMED to its HEAD path, so both sides key on HEAD paths."""
    return [{**issue, "filePath": renamed.get(str(issue.get("filePath")), issue.get("filePath"))} if isinstance(issue, dict) else issue for issue in issues]


def describe(issue: object) -> str:
    """Render one finding as path:line pattern: message."""
    item = issue if isinstance(issue, dict) else {}
    return f"{item.get('filePath')}:{item.get('line')} {item.get('patternId')}: {item.get('message')}"


def new_findings(base: list[object], head: list[object]) -> list[str]:
    """Return one line per HEAD finding whose key is new at HEAD or more frequent there than at BASE."""
    excess = key_counts(head) - key_counts(base)
    lines = []
    for issue in head:
        key = og.fingerprint(issue, LINE_SPAN_RE)
        if excess[key] > 0:
            excess[key] -= 1
            lines.append(describe(issue))
    return sorted(lines)


def split_canary(head: list[object]) -> tuple[list[object], list[str]]:
    """Split the canary's findings off HEAD; refuse unless the canary drew exactly one CANARY_RULE finding."""
    planted = [issue for issue in head if isinstance(issue, dict) and issue.get("filePath") == CANARY_PATH]
    rest = [issue for issue in head if not (isinstance(issue, dict) and issue.get("filePath") == CANARY_PATH)]
    rules = sorted(str(issue.get("patternId")) for issue in planted if isinstance(issue, dict))
    problems = [] if rules == [CANARY_RULE] else [f"canary: want exactly one {CANARY_RULE} finding on {CANARY_PATH}, got {rules}"]
    return rest, problems


def lint_copy(root: Path, home: Path, directory: Path, files: Mapping[str, str]) -> tuple[list[object], list[str]]:
    """Write FILES as a scan copy at DIRECTORY, lint it and return its issues and report problems."""
    write_copy(directory, files)
    return report_problems(lint(root, home, directory), eslint_pin(root))


def scan_files(root: Path, base: str, head: str, pairs: list[tuple[str, str]]) -> tuple[dict[str, str], dict[str, str], dict[str, str]]:
    """Return the HEAD copy (HEAD paths plus the canary), the base copy (base paths) and the base -> HEAD path map."""
    renamed = {old: path for path, old in pairs if old}
    if len(renamed) != len([old for _path, old in pairs if old]):
        raise ScanError("two HEAD files share one base file")
    head_files = {path: text_blob(root, head, path) for path, _old in pairs}
    head_files[CANARY_PATH] = (root / CANARY_SOURCE).read_text(encoding="utf-8")
    return head_files, {old: text_blob(root, base, old) for old in renamed}, renamed


def scan(root: Path, base: str, head: str) -> list[str]:
    """Lint the files changed between the commits BASE and HEAD on both sides; return every new finding and every untrusted report.

    The canary is linted on every run, also when no linted file changed.
    """
    pairs = changes(root, base, head)
    head_files, base_files, renamed = scan_files(root, base, head, pairs)
    home = root / HOME_DIR
    home.mkdir(parents=True, exist_ok=True)
    install(root, home)
    with tempfile.TemporaryDirectory(prefix="snatcharr-codacy-eslint-") as temporary:
        head_issues, problems = lint_copy(root, home, Path(temporary) / "head", head_files)
        base_issues, base_problems = lint_copy(root, home, Path(temporary) / "base", base_files) if base_files else ([], [])
    head_issues, canary = split_canary(head_issues)
    found = new_findings(at_head_paths(base_issues, renamed), head_issues)
    print(f"codacy-eslint: {len(pairs)} linted file(s) changed between {base[:12]} and {head[:12]}: {len(head_issues)} finding(s) at HEAD, {len(base_issues)} at base, {len(found)} new; canary {'refused' if canary else 'ok'}", flush=True)
    return problems + [f"base copy: {item}" for item in base_problems] + canary + [f"new finding: {line}" for line in found]


def sample_issue(**fields: object) -> dict[str, object]:
    """Return a finding shaped like the recorded report's, with FIELDS replaced."""
    issue: dict[str, object] = {"filePath": "web/e2e/a.test.ts", "patternId": CANARY_RULE, "toolId": TOOL_ID, "line": 10, "column": 1, "endColumn": 9}
    issue.update({"message": "Generic Object Injection Sink", "lineContent": "\tconst x = data[i];", "category": "Security", "severity": "High"})
    issue.update(fields)
    return issue


def delta_cases() -> list[tuple[str, bool]]:
    """Return the comparison cases: new, moved, raised, renamed, and whitespace keys."""
    one = sample_issue()

    def apart(before: str, after: str) -> bool:
        """Report whether a finding on line BEFORE at base and on line AFTER at HEAD counts as new."""
        return len(new_findings([sample_issue(lineContent=before)], [sample_issue(lineContent=after)])) == 1

    return [
        ("planted finding: a key only at HEAD is new", len(new_findings([], [one])) == 1),
        ("same key at base and HEAD on another line is not new", new_findings([sample_issue(line=99)], [one]) == []),
        ("second occurrence: a raised count is new", len(new_findings([one], [one, sample_issue(line=20)])) == 1),
        ("indentation alone keeps the key", not apart("\t\tconst x = data[i];  ", "const x = data[i];")),
        ("whitespace inside a regular expression literal keeps keys apart", apart("s.replace(/a b/, x[k])", "s.replace(/a  b/, x[k])")),
        ("whitespace between tokens keeps keys apart", apart("const x = data[i];", "const  x = data[i];")),
        ("whitespace inside a string literal keeps keys apart", apart("f('a b')", "f('a  b')")),
        ("whitespace inside a template literal keeps keys apart", apart("f(`a b`)", "f(`a  b`)")),
        ("another path is another key", len(new_findings([one], [sample_issue(filePath="web/e2e/b.test.ts")])) == 1),
        ("rename: a base finding at the old path is keyed on the HEAD path", new_findings(at_head_paths([sample_issue(filePath="web/e2e/old.test.js")], {"web/e2e/old.test.js": "web/e2e/a.test.ts"}), [one]) == []),
    ]


def report_cases(root: Path) -> list[tuple[str, bool]]:
    """Return the cases on the recorded pull request 1525 report: trusted as recorded, refused when altered."""
    sample = og.load_json(root / SAMPLE_REPORT)
    version = "8.57.1"

    def altered(change: Callable[[dict[str, object]], None]) -> list[str]:
        """Return the problems of a deep copy of the sample with CHANGE applied."""
        report = copy.deepcopy(sample)
        change(report)
        return report_problems(report, version)[1]

    issues, problems = report_problems(sample, version)
    warning = {"toolId": TOOL_ID, "phase": "toolConfig", "kind": "InvalidRuleConfig", "message": "rule skipped", "level": "warning"}
    return [
        ("recorded report trusted with its one line-168 finding", problems == [] and [(item.get("patternId"), item.get("line")) for item in issues if isinstance(item, dict)] == [(CANARY_RULE, 168)]),
        ("tool error refused", altered(lambda r: r["errors"].append(warning)) != []),
        ("type-off notice accepted, another TypeInfoUnavailable refused", altered(lambda r: r["errors"][0].update(message="tsconfig not found")) != []),
        ("another ESLint version refused", report_problems(sample, "8.57.0")[1] != []),
        ("a local rule file refused", altered(lambda r: r["capability"]["ready"][0].update(configSource="local")) != []),
        ("a failed tool result refused", og.raises(lambda: report_problems({**sample, "toolResults": []}, version))),
    ]


def canary_cases() -> list[tuple[str, bool]]:
    """Return the canary cases: exactly one planted finding passes, a missing or extra one fails."""
    planted = sample_issue(filePath=CANARY_PATH)
    rest, problems = split_canary([planted, sample_issue()])
    return [
        ("canary: exactly one planted finding accepted and split off", problems == [] and len(rest) == 1),
        ("canary missing refused", split_canary([sample_issue()])[1] != []),
        ("canary with a second rule refused", split_canary([planted, sample_issue(filePath=CANARY_PATH, patternId="ESLint8_no-undef")])[1] != []),
    ]


def path_cases(root: Path) -> list[tuple[str, bool]]:
    """Return the git diff parsing, rename, path allow-list and exclude cases."""
    parsed = parse_changes("R087\0web/a.ts\0web/b.ts\0M\0web/c.ts\0A\0web/d.ts\0")
    excludes = parse_excludes((root / CODACY_YML).read_text(encoding="utf-8"))
    return [
        ("rename: the new path is linted against the old one", parsed == [("web/b.ts", "web/a.ts"), ("web/c.ts", "web/c.ts"), ("web/d.ts", "")]),
        ("unexpected git diff status refused", og.raises(lambda: parse_changes("D\0web/a.ts\0"))),
        ("truncated rename record refused", og.raises(lambda: parse_changes("R100\0web/a.ts\0"))),
        ("path with .. refused", og.raises(lambda: checked_path("web/../etc/x.ts"))),
        ("absolute path refused", og.raises(lambda: checked_path("/etc/x.ts"))),
        ("generated schema excluded, e2e test linted, Svelte file not linted", not wanted("web/src/lib/api/schema.d.ts", excludes) and wanted("web/e2e/a.test.ts", excludes) and not wanted("web/src/App.svelte", excludes)),
        ("ES module and CommonJS files linted like the adapter's patterns", wanted("tools/ci/renovate_presets_dump.mjs", excludes) and wanted("tools/x.cjs", excludes)),
        ("a commit without .codacy.yml excludes nothing", parse_excludes(None) == []),
    ]


def plan_cases() -> list[tuple[str, bool]]:
    """Return the cases on which files each side lints when the commits' exclude lists differ."""
    tree = ["web/a.ts", "web/b.ts", "vendor/c.ts", "vendor/d.ts", "web/e.svelte"]
    base_excludes, head_excludes = ["vendor/**"], ["web/b.ts"]
    planned = plan([("web/a.ts", "web/a.ts"), ("web/b.ts", "web/b.ts"), ("web/n.ts", "vendor/old.ts")], tree, head_excludes, base_excludes)
    return [
        ("changed file linted on both sides", ("web/a.ts", "web/a.ts") in planned),
        ("file HEAD's exclusions drop is not linted", all(path != "web/b.ts" for path, _old in planned)),
        ("unchanged file a changed exclude list brings into scope is wholly new", ("vendor/c.ts", "") in planned and ("vendor/d.ts", "") in planned),
        ("rename from a path the base excluded has no base file", ("web/n.ts", "") in planned),
        ("unchanged files join only when the exclude lists differ", plan([("web/a.ts", "web/a.ts")], tree, [], []) == [("web/a.ts", "web/a.ts")]),
    ]


def copy_cases(root: Path, scratch: Path) -> list[tuple[str, bool]]:
    """Return the scan-copy cases: CRLF and CR read as LF, ignored files force-added, the canary planted without changes."""
    repo = scratch / "copy"
    write_copy(repo, {".gitignore": "*.ts\n", "web/crlf.ts": "const a = 1;\r\nconst b = 2;\r\n", "web/cr.ts": "const a = 1;\rconst b = 2;\r"})
    tracked = og.git(repo, "ls-files", "-z").stdout.split("\0")
    head_files, base_files, _renamed = scan_files(root, "", "", [])
    return [
        ("CRLF blob read with LF line ends", holds(lambda: blob(repo, "HEAD", "web/crlf.ts") == "const a = 1;\nconst b = 2;\n")),
        ("lone CR read as LF, a final one merged with the closing newline", holds(lambda: blob(repo, "HEAD", "web/cr.ts") == "const a = 1;\nconst b = 2;")),
        ("blob size bound: LF, CRLF and a final CR fit; a smaller or larger size is refused", fits("a\nb\n", 4) and fits("a\nb\n", 6) and fits("a", 2) and not fits("a\nb\n", 3) and not fits("a\nb\n", 8)),
        ("missing file is None only when allowed", holds(lambda: blob(repo, "HEAD", "web/none.ts", missing_ok=True) is None) and og.raises(lambda: text_blob(repo, "HEAD", "web/none.ts"))),
        ("file an ignore rule matches still tracked in the scan copy", "web/crlf.ts" in tracked),
        ("no linted file changed: the HEAD copy holds the canary alone", list(head_files) == [CANARY_PATH] and base_files == {}),
        ("two HEAD files from one base file refused", refused_with(lambda: scan_files(root, "", "", [("web/a.ts", "web/x.ts"), ("web/b.ts", "web/x.ts")]), "share one base file")),
    ]


def refused_with(call: Callable[[], object], text: str) -> bool:
    """Return whether CALL raises a scanner error whose message names TEXT."""
    try:
        call()
    except ScanError as err:
        return text in str(err)
    return False


def drift_cases(root: Path, scratch: Path) -> list[tuple[str, bool]]:
    """Return the config cases: the recorded listing matches, a dropped ID and live drift are refused."""
    ids = og.config_ids(root, CONFIG)
    short = scratch / "listing.txt"
    short.write_text("".join(f"{item}\n" for item in ids[:-1]), encoding="utf-8")
    return [
        ("checked-in listing matches the config", not og.raises(lambda: og.check_drift(root, root / LISTING, CONFIG))),
        ("listing missing a configured ID refused", og.raises(lambda: og.check_drift(root, short, CONFIG))),
        ("live listing missing a configured ID refused", og.listing_problems(ids[:-1], ids, "gh/o/r") != []),
        ("config names the ESLint8 tool and its Codacy uuid", og.config_tool(root, CONFIG).get("toolId") == TOOL_ID and bool(tool_uuid(root))),
        ("live listing finds the ESLint tool by the config's uuid", holds(lambda: live_lookup(root, ids) == ids)),
        ("live listing refuses the ESLint tool disabled", og.raises(lambda: live_lookup(root, ids, enabled=False))),
    ]


def holds(call: Callable[[], object]) -> bool:
    """Return whether CALL returns a true value; a scanner error counts as not holding."""
    try:
        return bool(call())
    except ScanError:
        return False


def live_lookup(root: Path, ids: list[str], enabled: bool = True) -> list[str]:
    """Run the real tool lookup and listing of live_tool against a stand-in Codacy listing Opengrep first, then ESLint with IDS."""
    uuid = tool_uuid(root)
    tools = {"data": [{"name": og.CODACY_TOOL, "uuid": "6792c561-236d-41b7-ba5e-9d6bee0d548b", "settings": {"isEnabled": True}},
                      {"name": "ESLint", "uuid": uuid, "settings": {"isEnabled": enabled}}]}

    def get(path: str, _query: dict[str, str]) -> object:
        """Serve the tool list, or one page of IDS for the ESLint uuid only."""
        if path == "/tools":
            return tools
        page = ids if path == f"/tools/{uuid}/patterns" else []
        return {"data": [{"enabled": True, "patternDefinition": {"id": item}} for item in page], "pagination": {}}

    _prefix, config, want = live_tool(root)
    return og.enabled_ids(get, og.tool_uuid(get, str(og.config_tool(root, config).get("toolId")), want), og.config_languages(root, config))


def run_self_test(root: Path) -> int:
    """Replay the recorded report and the planted cases; return 1 when any case does not hold."""
    with tempfile.TemporaryDirectory(prefix="snatcharr-codacy-eslint-selftest-") as temporary:
        cases = delta_cases() + report_cases(root) + canary_cases() + path_cases(root) + plan_cases() + copy_cases(root, Path(temporary)) + drift_cases(root, Path(temporary))
    for name, held in cases:
        print(f"{'ok  ' if held else 'FAIL'} {name}", file=sys.stdout if held else sys.stderr)
    return 1 if any(not held for _name, held in cases) else 0


def tool_uuid(root: Path) -> str:
    """Return the Codacy uuid of the ESLint8 tool from the config metadata."""
    data = og.load_json(root / CONFIG)
    metadata = data.get("metadata") if isinstance(data, dict) else None
    uuid = metadata.get("toolUuid") if isinstance(metadata, dict) else None
    if not isinstance(uuid, str) or og.UUID_RE.fullmatch(uuid) is None:
        raise ScanError(f"{CONFIG}: metadata.toolUuid must be the Codacy uuid of the ESLint8 tool")
    return uuid


def parse_args(argv: list[str]) -> argparse.Namespace:
    """Parse exactly one mode."""
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--base-ref", metavar="REF", help="lint against the merge base of REF and HEAD")
    mode.add_argument("--base-commit", metavar="SHA", help="lint against commit SHA itself")
    mode.add_argument("--self-test", action="store_true", help="replay the recorded report and the planted cases")
    mode.add_argument("--drift", type=Path, metavar="LISTING", help="compare a pattern listing with the config")
    return parser.parse_args(argv)


def run_mode(args: argparse.Namespace) -> list[str]:
    """Run the live or drift mode ARGS selects and return its failures."""
    if args.drift:
        og.check_drift(ROOT, args.drift, CONFIG)
        print("codacy-eslint: listing matches the config")
        return []
    problem = og.ref_problem(args.base_ref or args.base_commit)
    if problem is not None:
        raise ScanError(problem)
    head = og.resolve_commit(ROOT, "HEAD")  # once: a commit made during the run never mixes into it
    base = merge_base(ROOT, args.base_ref, head) if args.base_ref else og.resolve_commit(ROOT, args.base_commit)
    problems = scan(ROOT, base, head)
    return problems + og.live_drift(ROOT, os.environ, og.codacy_open, live_tool(ROOT))


def live_tool(root: Path) -> tuple[str, str, str | None]:
    """Return the live listing's (message prefix, config, tool uuid): the ESLint tool is found by its uuid."""
    return ("codacy-eslint", CONFIG, tool_uuid(root))


def main(argv: list[str]) -> int:
    """Run the selected mode and print every failure."""
    args = parse_args(argv)
    if args.self_test:
        return run_self_test(ROOT)
    try:
        problems = run_mode(args)
    except (ScanError, OSError) as err:
        problems = [str(err)]
    for problem in problems:
        print(f"codacy-eslint: {problem}", file=sys.stderr)
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
