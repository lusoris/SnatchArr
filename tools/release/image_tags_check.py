# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Refuse release image tags other than the version and, for a stable release, major.minor.

Releases up to 0.8.1 also pushed `latest`; later releases must not move it again (PR 1360,
docs/deployment.md "Image tags"). Two checks:

1. Tags, at release time: `--tag vX.Y.Z[-pre] --prefix REGISTRY/IMAGE:` with the
   docker/metadata-action output in the environment variable TAGS, one tag per line. The lines
   must be exactly `<prefix>X.Y.Z` then `<prefix>X.Y` for a stable release, or
   `<prefix>X.Y.Z-pre` alone for a prerelease. `latest`, a missing alias, a duplicate or any
   other tag is refused before the build pushes anything.
2. Workflows, on every pull request: `--workflows-dir DIR` (default .github/workflows). Every
   docker/metadata-action step has an id, sets `flavor: latest=false`, lists only the semver
   patterns `{{version}}` and `{{major}}.{{minor}}` of `inputs.tag`, and is followed by a step
   that runs this check on its tags before any step that consumes them. That step must run
   exactly `python3 -I <this script> --tag V --prefix V` (no second command, no substitution),
   with no `if:`, no `continue-on-error` and the default or bash shell; a later step that
   reads the tags must not run under `always()`, `failure()` or `cancelled()`. A tree with no
   metadata-action step is refused, so a renamed workflow cannot pass by having none.

`--self-test` replays the tag sets measured from the pinned metadata-action
(testdata/image_tags/metadata-action-v6.2.0.jsonl: the default flavor adds `latest` to every
stable tag, `latest=false` does not) and planted tag and workflow cases in both directions.
Exit 0 = ok, 1 = input or parse error, 3 = refused.
"""

from __future__ import annotations

import argparse
import importlib.util
import json
import os
import re
import shlex
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
DEFAULT_WORKFLOWS_DIR = Path(".github/workflows")
MEASURED = Path(__file__).resolve().parent / "testdata" / "image_tags" / "metadata-action-v6.2.0.jsonl"
SCRIPT = "tools/release/image_tags_check.py"
METADATA_ACTION = "docker/metadata-action@"
ALLOWED_TAG_LINES = (
    "type=semver,pattern={{version}},value=${{ inputs.tag }}",
    "type=semver,pattern={{major}}.{{minor}},value=${{ inputs.tag }}",
)
# A SemVer 2.0.0 numeric identifier. The release tag is split with str methods, not one regex
# with nested quantifiers (Codacy Opengrep regex_dos, CWE-1333).
NUMERIC = re.compile(r"0|[1-9][0-9]*")
DOCKER_TAG = re.compile(r"^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$")
MAX_TAG_LINES = 16
MAX_FILES = 64
MAX_JOBS = 64
MAX_STEPS = 128
MAX_MEASURED_ROWS = 64
# One value of the check invocation: plain words and $VAR references, no substitution,
# quoting trick or second command.
CHECK_VALUE = re.compile(r"[A-Za-z0-9_.:/$-]+")
CHECK_FLAGS = frozenset({"--tag", "--prefix"})
FUNCTION_CALL = re.compile(r"([A-Za-z_][A-Za-z0-9_]*)\s*\(")
# Expression functions that keep the implicit success() of a step condition. Anything else
# (always, failure, cancelled) lets the step run after the check failed.
SUCCESS_KEEPING_FUNCTIONS = frozenset(
    {"success", "contains", "startsWith", "endsWith", "format", "join", "toJSON", "fromJSON", "hashFiles"}
)


class CheckError(Exception):
    """Input or parse error that prevents the check from running."""


class SelfTestError(Exception):
    """A planted or measured self-test case did not behave as required."""


def pre_release_identifier(ident: str) -> bool:
    """Return whether ident is a SemVer pre-release identifier: [0-9A-Za-z-]+, numeric without a leading zero."""
    if not ident or not all(c.isascii() and (c.isalnum() or c == "-") for c in ident):
        return False
    return not ident.isdigit() or NUMERIC.fullmatch(ident) is not None


def release_parts(tag: str) -> tuple[str, str, str] | None:
    """Split vMAJOR.MINOR.PATCH[-PRERELEASE] (SemVer 2.0.0, no build metadata: a Docker tag has no "+").

    Returns (major, minor, pre-release or ""), or None when the tag is not such a release tag.
    """
    if not tag.startswith("v"):
        return None
    core, dash, pre = tag[1:].partition("-")
    numbers = core.split(".")
    if len(numbers) != 3 or any(NUMERIC.fullmatch(n) is None for n in numbers):
        return None
    if dash and not all(pre_release_identifier(i) for i in pre.split(".")):
        return None
    return numbers[0], numbers[1], pre


def expected_tags(tag: str, prefix: str) -> list[str]:
    """Return the tags a release tag may publish, in metadata-action order."""
    parts = release_parts(tag)
    if parts is None:
        raise CheckError(f"--tag {tag!r} is not a vMAJOR.MINOR.PATCH[-PRERELEASE] release tag")
    if not prefix.endswith(":") or prefix.count(":") > 2 or "@" in prefix:
        raise CheckError(f"--prefix {prefix!r} must be REGISTRY/IMAGE: ending in one colon")
    version = tag[1:]
    major, minor, pre = parts
    names = [version] if pre else [version, f"{major}.{minor}"]
    for name in names:
        if DOCKER_TAG.fullmatch(name) is None:
            raise CheckError(f"{name!r} is not a valid Docker tag")
    return [prefix + name for name in names]


def check_tags(tags: str, tag: str, prefix: str) -> list[str]:
    """Compare the metadata-action tag lines with the tags the release may publish."""
    want = expected_tags(tag, prefix)
    lines = tags.splitlines()
    if len(lines) > MAX_TAG_LINES:
        return [f"{len(lines)} tag lines exceed {MAX_TAG_LINES}"]
    if lines == want:
        return []
    reasons = [f"unexpected tag {line!r}" for line in lines if line not in want]
    reasons += [f"missing tag {name!r}" for name in want if name not in lines]
    if not reasons:
        reasons.append(f"tags {lines!r} are not exactly {want!r}")
    return reasons


def yaml_reader():
    """Load the duplicate-key-refusing YAML reader of the release publish order check."""
    path = ROOT / "tools" / "ci" / "release_publish_order_check.py"
    spec = importlib.util.spec_from_file_location("release_publish_order_check", path)
    if spec is None or spec.loader is None:
        raise CheckError(f"cannot load the YAML reader from {path}")
    module = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = module
    spec.loader.exec_module(module)
    return module.load_unique


def metadata_reasons(step: dict, where: str) -> list[str]:
    """Check one metadata-action step's id, flavor and tag patterns."""
    reasons = []
    with_cfg = step.get("with")
    with_cfg = with_cfg if isinstance(with_cfg, dict) else {}
    if not isinstance(step.get("id"), str):
        reasons.append(f"{where}: metadata-action step has no id")
    if str(with_cfg.get("flavor", "")).strip() != "latest=false":
        reasons.append(f"{where}: metadata-action must set flavor: latest=false")
    lines = [line.strip() for line in str(with_cfg.get("tags", "")).splitlines() if line.strip()]
    if sorted(lines) != sorted(ALLOWED_TAG_LINES):
        reasons.append(f"{where}: metadata-action tags {lines!r} are not exactly {list(ALLOWED_TAG_LINES)!r}")
    return reasons


def names_check(step: dict, ref: str) -> bool:
    """Return whether a step names this check and passes it the tags output ref as TAGS."""
    env = step.get("env")
    env = env if isinstance(env, dict) else {}
    return SCRIPT in str(step.get("run", "")) and str(env.get("TAGS", "")).strip() == ref


def invokes_check(run: str) -> bool:
    """Return whether run is exactly one isolated call of this check with --tag and --prefix."""
    lexer = shlex.shlex(run.strip(), posix=True, punctuation_chars=True)
    lexer.whitespace_split = True
    lexer.commenters = ""
    try:
        words = list(lexer)
    except ValueError:
        return False
    if len(words) != 7 or tuple(words[:3]) != ("python3", "-I", SCRIPT):
        return False
    return {words[3], words[5]} == CHECK_FLAGS and all(
        CHECK_VALUE.fullmatch(value) for value in (words[4], words[6])
    )


def check_step_reasons(step: dict, where: str, shell: object) -> list[str]:
    """Require the check step to run the check alone, unconditionally, in bash."""
    reasons = []
    if "if" in step:
        reasons.append(f"{where}: the check step has an if: condition")
    if step.get("continue-on-error", False) is not False:
        reasons.append(f"{where}: the check step sets continue-on-error")
    step_shell = step.get("shell", shell)
    if step_shell not in (None, "bash"):
        reasons.append(f"{where}: the check step runs in shell {step_shell!r}, not bash")
    if not invokes_check(str(step.get("run", ""))):
        reasons.append(f"{where}: the check step must run only python3 -I {SCRIPT} --tag V --prefix V")
    return reasons


def consumer_reasons(steps: list, where: str, ref: str) -> list[str]:
    """Refuse a step that reads the tags after the check and can run when the check failed."""
    reasons = []
    for later in steps:
        if not isinstance(later, dict) or ref not in json.dumps(later):
            continue
        calls = set(FUNCTION_CALL.findall(str(later.get("if", ""))))
        unsafe = sorted(calls - SUCCESS_KEEPING_FUNCTIONS)
        if unsafe:
            reasons.append(f"{where}: a step reads {ref} under if: {', '.join(unsafe)}(), after a failed check")
    return reasons


def order_reasons(steps: list, index: int, step_id: str, where: str, shell: object) -> list[str]:
    """Require an enforcing check step after the metadata step and before any reader of its tags."""
    ref = "${{ steps." + step_id + ".outputs.tags }}"
    for offset, later in enumerate(steps[index + 1 :], index + 1):
        if not isinstance(later, dict):
            continue
        if names_check(later, ref):
            at = f"{where}, check step {offset}"
            return check_step_reasons(later, at, shell) + consumer_reasons(steps[offset + 1 :], at, ref)
        if ref in json.dumps(later):
            return [f"{where}: a step reads {ref} before {SCRIPT} checks it"]
    return [f"{where}: no step runs {SCRIPT} with TAGS: {ref}"]


def run_shell(container: dict, inherited: object) -> object:
    """Return the defaults.run.shell of a workflow or job, else the inherited one."""
    defaults = container.get("defaults")
    run = defaults.get("run") if isinstance(defaults, dict) else None
    return run.get("shell", inherited) if isinstance(run, dict) else inherited


def job_reasons(job: dict, where: str, shell: object) -> tuple[int, list[str]]:
    """Check every metadata-action step of one job; return the step count and reasons."""
    steps = job.get("steps")
    steps = steps if isinstance(steps, list) else []
    if len(steps) > MAX_STEPS:
        raise CheckError(f"{where}: {len(steps)} steps exceed {MAX_STEPS}")
    found, reasons = 0, []
    for index, step in enumerate(steps):
        if not isinstance(step, dict) or not str(step.get("uses", "")).startswith(METADATA_ACTION):
            continue
        found += 1
        at = f"{where} step {index}"
        reasons += metadata_reasons(step, at)
        if isinstance(step.get("id"), str):
            reasons += order_reasons(steps, index, step["id"], at, run_shell(job, shell))
    return found, reasons


def check_documents(documents: dict[str, object]) -> list[str]:
    """Check parsed workflow documents, keyed by file name."""
    found, reasons = 0, []
    for name, doc in sorted(documents.items()):
        jobs = doc.get("jobs") if isinstance(doc, dict) else None
        jobs = jobs if isinstance(jobs, dict) else {}
        if len(jobs) > MAX_JOBS:
            raise CheckError(f"{name}: {len(jobs)} jobs exceed {MAX_JOBS}")
        shell = run_shell(doc, None) if isinstance(doc, dict) else None
        for job_id, job in jobs.items():
            if isinstance(job, dict):
                count, job_found = job_reasons(job, f"{name} job {job_id}", shell)
                found += count
                reasons += job_found
    if found == 0:
        reasons.append("no docker/metadata-action step found: the release image tags are unchecked")
    return reasons


def check_workflows(directory: Path) -> list[str]:
    """Parse every workflow file in a directory and check its metadata-action steps."""
    files = sorted([*directory.glob("*.yml"), *directory.glob("*.yaml")])
    if not files:
        raise CheckError(f"no workflow files in {directory}")
    if len(files) > MAX_FILES:
        raise CheckError(f"{len(files)} workflow files exceed {MAX_FILES}")
    load = yaml_reader()
    documents = {}
    for path in files:
        try:
            documents[path.name] = load(path.read_text(encoding="utf-8"))
        except Exception as err:  # any parse failure is an input error
            raise CheckError(f"{path}: {err}") from err
    return check_documents(documents)


def measured_rows() -> list[dict]:
    """Read the tag sets measured from the pinned metadata-action."""
    rows = [json.loads(line) for line in MEASURED.read_text(encoding="utf-8").splitlines() if line]
    if not rows or len(rows) > MAX_MEASURED_ROWS:
        raise SelfTestError(f"{MEASURED}: {len(rows)} rows, want 1..{MAX_MEASURED_ROWS}")
    return rows


def expect(name: str, got: list[str], refused: bool) -> None:
    """Fail the self-test when a case was refused or accepted against its expectation."""
    if bool(got) != refused:
        raise SelfTestError(f"{name}: want {'refused' if refused else 'accepted'}, got {got!r}")


def expect_input_error(name: str, tag: str, prefix: str) -> None:
    """Fail the self-test unless a release tag or prefix is an input error."""
    try:
        expected_tags(tag, prefix)
    except CheckError:
        return
    raise SelfTestError(f"{name}: {tag!r} {prefix!r} was accepted as input")


def self_test_measured() -> int:
    """Replay the measured tag sets: the default flavor is refused, latest=false accepted."""
    prefix = "ghcr.io/lusoris/snatcharr-api:"
    rows = measured_rows()
    for row in rows:
        has_latest = any(name.endswith(":latest") for name in row["tags"])
        if row["flavor"] == "latest=false" and has_latest:
            raise SelfTestError(f"measured {row['tag']}: latest=false still published latest")
        if row["flavor"] != "latest=false" and "-" not in row["tag"] and not has_latest:
            raise SelfTestError(f"measured {row['tag']}: the default flavor no longer adds latest")
        got = check_tags("\n".join(row["tags"]), row["tag"], prefix)
        expect(f"measured {row['tag']} {row['flavor']}", got, has_latest)
    if not any(row["flavor"] == "latest=false" and "-" in row["tag"] for row in rows):
        raise SelfTestError("measured rows hold no prerelease with latest=false")
    return len(rows)


def self_test_tags() -> int:
    """Run planted tag cases: positive, negative and boundary."""
    p = "ghcr.io/lusoris/snatcharr-worker:"
    long_pre = "v1.2.3-" + "a" * 122
    cases = [
        ("stable", f"{p}0.9.0\n{p}0.9", "v0.9.0", False),
        ("stable with trailing newline", f"{p}0.9.0\n{p}0.9\n", "v0.9.0", False),
        ("prerelease", f"{p}0.9.0-rc.1", "v0.9.0-rc.1", False),
        ("prerelease hyphens and 0", f"{p}0.9.0-rc-1.0.x-y", "v0.9.0-rc-1.0.x-y", False),
        ("prerelease alphanumeric 0a", f"{p}0.9.0-0a.1", "v0.9.0-0a.1", False),
        ("boundary 0.0.0", f"{p}0.0.0\n{p}0.0", "v0.0.0", False),
        ("boundary 128-char tag", f"{p}{long_pre[1:]}", long_pre, False),
        ("latest added", f"{p}0.9.0\n{p}0.9\n{p}latest", "v0.9.0", True),
        ("upper-case LATEST", f"{p}0.9.0\n{p}0.9\n{p}LATEST", "v0.9.0", True),
        ("alias missing", f"{p}0.9.0", "v0.9.0", True),
        ("prerelease alias", f"{p}0.9.0-rc.1\n{p}0.9", "v0.9.0-rc.1", True),
        ("other image", "ghcr.io/lusoris/snatcharr-api:0.9.0\nghcr.io/lusoris/snatcharr-api:0.9", "v0.9.0", True),
        ("duplicate", f"{p}0.9.0\n{p}0.9\n{p}0.9", "v0.9.0", True),
        ("order swapped", f"{p}0.9\n{p}0.9.0", "v0.9.0", True),
        ("empty", "", "v0.9.0", True),
        ("blank line", f"{p}0.9.0\n\n{p}0.9", "v0.9.0", True),
        ("over line limit", "\n".join([f"{p}0.9.0"] * (MAX_TAG_LINES + 1)), "v0.9.0", True),
    ]
    for name, tags, tag, refused in cases:
        expect(name, check_tags(tags, tag, p), refused)
    bad_inputs = [
        ("no v", "0.9.0", p), ("major.minor", "v0.9", p), ("build metadata", "v0.9.0+b.1", p),
        ("leading zero", "v01.2.3", p), ("latest", "latest", p), ("empty pre-release", "v1.2.3-", p),
        ("129-char tag", long_pre + "a", p), ("prefix without colon", "v0.9.0", p[:-1]),
        ("pre-release leading zero", "v1.2.3-rc.01", p), ("empty identifier", "v1.2.3-rc..1", p),
        ("non-ASCII pre-release", "v1.2.3-rc\u00e9", p), ("non-ASCII digit", "v1.2.\u0663", p),
        ("four numbers", "v1.2.3.4", p), ("underscore pre-release", "v1.2.3-rc_1", p),
        ("prefix with digest", "v0.9.0", "ghcr.io/x@sha256:0:"),
    ]
    for name, tag, prefix in bad_inputs:
        expect_input_error(name, tag, prefix)
    return len(cases) + len(bad_inputs)


def self_test_parts() -> int:
    """Check release_parts alone, where the Docker tag check behind it cannot mask a parse."""
    cases = [
        ("stable", "v0.9.0", ("0", "9", "")),
        ("prerelease", "v0.9.0-rc.1", ("0", "9", "rc.1")),
        ("non-ASCII letter", "v1.2.3-rc\u00e9", None),
        ("superscript digit", "v1.2.3-\u00b2", None),
        ("Arabic-Indic digit", "v1.2.\u0663", None),
    ]
    for name, tag, want in cases:
        got = release_parts(tag)
        if got != want:
            raise SelfTestError(f"release_parts {name}: {tag!r} gave {got!r}, want {want!r}")
    return len(cases)


GOOD_WORKFLOW = """\
jobs:
  build:
    steps:
      - id: tags
        uses: docker/metadata-action@dc802804100637a589fabce1cb79ff13a1411302
        with:
          flavor: latest=false
          tags: |
            type=semver,pattern={{version}},value=${{ inputs.tag }}
            type=semver,pattern={{major}}.{{minor}},value=${{ inputs.tag }}
      - name: Check release image tags
        env:
          TAGS: ${{ steps.tags.outputs.tags }}
        run: python3 -I tools/release/image_tags_check.py --tag "$TAG" --prefix "$P"
      - uses: docker/build-push-action@c3c9e263c25d99ce0380d002d59b67737d91b0dc
        with:
          tags: ${{ steps.tags.outputs.tags }}
"""

CHECK_STEP = """\
      - name: Check release image tags
        env:
          TAGS: ${{ steps.tags.outputs.tags }}
        run: python3 -I tools/release/image_tags_check.py --tag "$TAG" --prefix "$P"
"""

CHECK_RUN = 'python3 -I tools/release/image_tags_check.py --tag "$TAG" --prefix "$P"'
CHECK_ENV = "        env:\n          TAGS:"
BUILD_STEP = "      - uses: docker/build-push-action@"

WORKFLOW_CASES = (
    ("good", GOOD_WORKFLOW, False),
    ("no flavor", GOOD_WORKFLOW.replace("          flavor: latest=false\n", ""), True),
    ("flavor latest=auto", GOOD_WORKFLOW.replace("latest=false", "latest=auto"), True),
    ("flavor latest=true", GOOD_WORKFLOW.replace("latest=false", "latest=true"), True),
    (
        "raw latest tag",
        GOOD_WORKFLOW.replace("            type=semver,pattern={{major}}", "            type=raw,value=latest\n            type=semver,pattern={{major}}"),
        True,
    ),
    ("major-only alias", GOOD_WORKFLOW.replace("pattern={{major}}.{{minor}}", "pattern={{major}}"), True),
    ("no id", GOOD_WORKFLOW.replace("      - id: tags\n        uses", "      - uses"), True),
    ("no check step", GOOD_WORKFLOW.replace(CHECK_STEP, ""), True),
    ("check after build", GOOD_WORKFLOW.replace(CHECK_STEP, "") + CHECK_STEP, True),
    ("check on other output", GOOD_WORKFLOW.replace("TAGS: ${{ steps.tags.outputs.tags }}", "TAGS: ${{ steps.x.outputs.tags }}"), True),
    ("no metadata step", "jobs:\n  build:\n    steps:\n      - run: echo\n", True),
    ("check only echoes the script", GOOD_WORKFLOW.replace(CHECK_RUN, "echo tools/release/image_tags_check.py"), True),
    ("check echoed with its arguments", GOOD_WORKFLOW.replace("python3 -I", "echo -n"), True),
    ("check result ignored", GOOD_WORKFLOW.replace(CHECK_RUN, CHECK_RUN + " || true"), True),
    ("check after another command", GOOD_WORKFLOW.replace(CHECK_RUN, "exit 0; " + CHECK_RUN), True),
    ("check in a script", GOOD_WORKFLOW.replace("run: " + CHECK_RUN, "run: |\n          exit 0\n          " + CHECK_RUN), True),
    ("check without isolation", GOOD_WORKFLOW.replace(CHECK_RUN, CHECK_RUN.replace(" -I", "")), True),
    ("check value substituted", GOOD_WORKFLOW.replace('"$P"', '"$(cat p)"'), True),
    ("check disabled", GOOD_WORKFLOW.replace(CHECK_ENV, "        if: false\n" + CHECK_ENV), True),
    ("check continues on error", GOOD_WORKFLOW.replace(CHECK_ENV, "        continue-on-error: true\n" + CHECK_ENV), True),
    ("check in another shell", GOOD_WORKFLOW.replace(CHECK_ENV, "        shell: cat {0}\n" + CHECK_ENV), True),
    ("job default shell", GOOD_WORKFLOW.replace("    steps:", "    defaults:\n      run:\n        shell: cat {0}\n    steps:"), True),
    ("workflow default shell", "defaults:\n  run:\n    shell: cat {0}\n" + GOOD_WORKFLOW, True),
    ("build after a failed check", GOOD_WORKFLOW.replace(BUILD_STEP, "      - if: always()\n" + BUILD_STEP.replace("      - ", "        ")), True),
    ("build unless cancelled", GOOD_WORKFLOW.replace(BUILD_STEP, "      - if: ${{ !cancelled() }}\n" + BUILD_STEP.replace("      - ", "        ")), True),
    ("check flags swapped", GOOD_WORKFLOW.replace(CHECK_RUN, 'python3 -I tools/release/image_tags_check.py --prefix "$P" --tag "$TAG"'), False),
    ("check step shell bash", GOOD_WORKFLOW.replace(CHECK_ENV, "        shell: bash\n" + CHECK_ENV), False),
    ("build on success and input", GOOD_WORKFLOW.replace(BUILD_STEP, "      - if: success() && inputs.push\n" + BUILD_STEP.replace("      - ", "        ")), False),
)


def self_test_workflows() -> int:
    """Run planted workflow cases through the duplicate-key-refusing reader."""
    load = yaml_reader()
    for name, text, refused in WORKFLOW_CASES:
        expect(f"workflow {name}", check_documents({"release-build.yml": load(text)}), refused)
    try:
        load(GOOD_WORKFLOW + "jobs: {}\n")
    except Exception:  # noqa: BLE001 -- the duplicate key must fail to parse
        return len(WORKFLOW_CASES) + 1
    raise SelfTestError("workflow with a duplicate jobs key parsed")


def parse_args(argv: list[str]) -> argparse.Namespace:
    """Parse the command line."""
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--self-test", action="store_true", help="replay measured and planted cases")
    parser.add_argument("--tag", help="release tag vX.Y.Z[-pre]; the tags come from env TAGS")
    parser.add_argument("--prefix", help="REGISTRY/IMAGE: that every tag must start with")
    parser.add_argument("--workflows-dir", type=Path, default=DEFAULT_WORKFLOWS_DIR)
    args = parser.parse_args(argv)
    if (args.tag is None) != (args.prefix is None):
        parser.error("--tag and --prefix go together")
    return args


def run(args: argparse.Namespace) -> list[str]:
    """Run the self-test, the tag check or the workflow check; return refusal reasons."""
    if args.self_test:
        count = self_test_measured() + self_test_tags() + self_test_parts() + self_test_workflows()
        print(f"image tags check: {count} measured and planted cases behaved")
        return []
    if args.tag is not None:
        if "TAGS" not in os.environ:
            raise CheckError("environment variable TAGS is not set")
        return check_tags(os.environ["TAGS"], args.tag, args.prefix)
    return check_workflows(args.workflows_dir)


def main(argv: list[str]) -> int:
    """Entry point."""
    args = parse_args(argv)
    try:
        reasons = run(args)
    except (CheckError, SelfTestError, OSError, ValueError) as err:
        print(f"image tags check: {err}", file=sys.stderr)
        return 1
    for reason in reasons:
        print(f"image tags check: {reason}", file=sys.stderr)
    return 3 if reasons else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
