# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Require the Pages workflow to preserve main's publish queue and isolate previews.

Checks .github/workflows/pages.yml (--workflow) through tools/ci/workflow_yaml.py:
- Top-level concurrency must set cancel-in-progress: false and group equal to
  ${{ github.event_name == 'push' && 'pages' || 'pages-preview' }}-${{ github.ref }},
  keeping push runs on pages-<ref> while giving manual runs pages-preview-<ref>.
- No job may override workflow concurrency.
- jobs.build must carry no job-level if, upload the Pages artifact only on
  github.event_name == 'push' && github.ref == 'refs/heads/main', and upload a plain
  docs-preview artifact after it for github.event_name == 'workflow_dispatch' via
  actions/upload-artifact (never actions/upload-pages-artifact).
- jobs.deploy must need build and run only on the exact push-on-main if, and no other
  job may invoke actions/deploy-pages or actions/upload-pages-artifact.
Exit 0 = workflow valid (or --self-test passed), 1 = workflow refused or self-test
failed, 2 = input file unreadable, bad CLI arguments, or PyYAML unavailable.
"""

from __future__ import annotations

import argparse
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

from workflow_yaml import (
    MAX_FILE_LINES,
    MAX_JOBS,
    MAX_STEPS,
    STR_TAG,
    DocWalk,
    UsesError,
    check_steps_sequence,
    compose_top_mapping,
    mapping_uses_scalar,
    node_line,
    parse_uses_value,
    read_workflow_text,
    yaml,
)

DEFAULT_WORKFLOW = Path(".github/workflows/pages.yml")
BOOL_TAG = "tag:yaml.org,2002:bool"
INT_TAG = "tag:yaml.org,2002:int"

EXPECTED_GROUP = (
    "${{ github.event_name == 'push' && 'pages' || 'pages-preview' }}-${{ github.ref }}"
)
PUSH_MAIN_IF = "github.event_name == 'push' && github.ref == 'refs/heads/main'"
DISPATCH_IF = "github.event_name == 'workflow_dispatch'"

PAGES_UPLOAD_ACTION = "actions/upload-pages-artifact"
PREVIEW_UPLOAD_ACTION = "actions/upload-artifact"
DEPLOY_PAGES_ACTION = "actions/deploy-pages"
PREVIEW_ARTIFACT_NAME = "docs-preview"
SITE_PATH = "site"
PREVIEW_RETENTION_DAYS = "7"
MAX_NEEDS = 64
MAX_CASES = 32

NodePair = tuple[object, object]
FieldMap = dict[str, NodePair]
PlantedCase = tuple[str, str, tuple[str, ...]]


class ReadError(Exception):
    """Raised when the workflow file cannot be read as a regular UTF-8 file."""

    def __init__(self, path: Path, error: Exception | str) -> None:
        """Record the unreadable workflow path and underlying error."""
        super().__init__(f"{path}: {error}")
        self.path = path
        self.error = error


class PagesCheckError(Exception):
    """Raised when the Pages workflow violates a queue, guard, or preview rule."""


def read_source(path: Path) -> str:
    """Read regular UTF-8 workflow text via workflow_yaml or raise ReadError."""
    try:
        return read_workflow_text(path, str(path))
    except UsesError as error:
        cause = error.__cause__
        if isinstance(cause, (OSError, UnicodeError)):
            raise ReadError(path, cause) from error
        if "not a regular file" in str(error):
            raise ReadError(path, "not a regular file") from error
        raise PagesCheckError(str(error)) from error


def mapping_fields(
    node: object,
    label: str,
    line: int,
    name: str,
    walk: DocWalk,
    *,
    any_key: bool = False,
) -> FieldMap:
    """Require node to be a YAML mapping and resolve its fields through walk."""
    if not isinstance(node, yaml.MappingNode):
        raise PagesCheckError(f"{label}:{line}: {name} must be a mapping")
    return walk.resolve(node, label, any_scalar_key=any_key)


def optional_str(
    fields: FieldMap,
    key: str,
    label: str,
    owner: str,
) -> tuple[str, int] | None:
    """Return optional string field (value, line) or fail if non-string."""
    if key not in fields:
        return None
    key_node, val_node = fields[key]
    line = node_line(key_node, val_node)
    if not isinstance(val_node, yaml.ScalarNode) or val_node.tag != STR_TAG:
        raise PagesCheckError(f"{label}:{line}: {owner}.{key} must be a string")
    return val_node.value, line


def optional_str_val(
    fields: FieldMap | None,
    key: str,
    label: str,
    owner: str,
) -> str | None:
    """Return optional string field value or None when fields or key is absent."""
    if fields is None:
        return None
    hit = optional_str(fields, key, label, owner)
    return hit[0] if hit is not None else None


def is_yaml_false(node: object) -> bool:
    """Report whether node is an unquoted YAML boolean literal false."""
    return (
        isinstance(node, yaml.ScalarNode)
        and node.tag == BOOL_TAG
        and node.value == "false"
    )


def node_summary(node: object) -> str:
    """Return a readable scalar value or node type name for diagnostics."""
    return node.value if isinstance(node, yaml.ScalarNode) else type(node).__name__


def check_concurrency(top: FieldMap, label: str, walk: DocWalk) -> None:
    """Require top-level concurrency with EXPECTED_GROUP and cancel false."""
    if "concurrency" not in top:
        raise PagesCheckError(f"{label}: missing top-level concurrency mapping")
    conc_key, conc_val = top["concurrency"]
    conc_line = node_line(conc_key, conc_val)
    fields = mapping_fields(conc_val, label, conc_line, "concurrency", walk)
    group = optional_str(fields, "group", label, "concurrency")
    if group is None:
        raise PagesCheckError(f"{label}:{conc_line}: missing concurrency.group")
    if group[0] != EXPECTED_GROUP:
        msg = (
            f"{label}:{group[1]}: concurrency.group is {group[0]!r}, "
            f"want {EXPECTED_GROUP!r}"
        )
        raise PagesCheckError(msg)
    if "cancel-in-progress" not in fields:
        msg = f"{label}:{conc_line}: missing concurrency.cancel-in-progress"
        raise PagesCheckError(msg)
    c_key, c_val = fields["cancel-in-progress"]
    c_line = node_line(c_key, c_val)
    if not is_yaml_false(c_val):
        got = node_summary(c_val)
        msg = (
            f"{label}:{c_line}: concurrency.cancel-in-progress is {got!r}, "
            "must be false"
        )
        raise PagesCheckError(msg)


def mentions_dispatch(step_if: str | None) -> bool:
    """Report whether an if expression selects workflow_dispatch runs."""
    if step_if is None or "workflow_dispatch" not in step_if:
        return False
    return (
        "!= 'workflow_dispatch'" not in step_if
        and '!= "workflow_dispatch"' not in step_if
    )


def has_preview_marker(
    step_name: str | None,
    step_if: str | None,
    with_name: str | None,
) -> bool:
    """Report whether a step carries a workflow_dispatch or preview marker."""
    if mentions_dispatch(step_if):
        return True
    if step_name is not None and "preview" in step_name.lower():
        return True
    return with_name is not None and "preview" in with_name.lower()


def step_with_fields(
    step_fields: FieldMap,
    label: str,
    walk: DocWalk,
) -> FieldMap | None:
    """Resolve optional step.with mapping when present."""
    if "with" not in step_fields:
        return None
    w_key, w_val = step_fields["with"]
    w_line = node_line(w_key, w_val)
    return mapping_fields(w_val, label, w_line, "step.with", walk)


def uses_action_slug(repo: str | None, target: str, action: str, slug: str) -> bool:
    """Report whether a uses reference points to action or carries slug."""
    return repo == action or slug in target.split("/")


def require_str_value(
    fields: FieldMap | None,
    key: str,
    want: str,
    label: str,
    line: int,
    owner: str,
) -> None:
    """Require fields[key] to exist as a string scalar equal to want."""
    if fields is None:
        raise PagesCheckError(f"{label}:{line}: {owner} is missing {key}")
    got = optional_str(fields, key, label, owner)
    if got is None or got[0] != want:
        actual = got[0] if got is not None else "<missing>"
        at = got[1] if got is not None else line
        msg = f"{label}:{at}: {owner} {key} is {actual!r}, want {want!r}"
        raise PagesCheckError(msg)


def check_retention_days(
    with_fields: FieldMap | None,
    label: str,
    step_line: int,
) -> None:
    """Require preview upload with.retention-days to equal 7."""
    if with_fields is None or "retention-days" not in with_fields:
        msg = f"{label}:{step_line}: preview upload step must set retention-days to 7"
        raise PagesCheckError(msg)
    r_key, r_val = with_fields["retention-days"]
    r_line = node_line(r_key, r_val)
    if (
        not isinstance(r_val, yaml.ScalarNode)
        or r_val.tag not in (INT_TAG, STR_TAG)
        or r_val.value != PREVIEW_RETENTION_DAYS
    ):
        msg = f"{label}:{r_line}: preview upload retention-days must be 7"
        raise PagesCheckError(msg)


def check_pages_upload_step(
    step_fields: FieldMap,
    with_fields: FieldMap | None,
    raw_uses: str,
    repo: str | None,
    label: str,
    step_line: int,
) -> None:
    """Validate the Pages artifact upload step in jobs.build."""
    target = raw_uses.partition("@")[0]
    if repo != PAGES_UPLOAD_ACTION or target != PAGES_UPLOAD_ACTION:
        msg = f"{label}:{step_line}: Pages upload step must use {PAGES_UPLOAD_ACTION}"
        raise PagesCheckError(msg)
    require_str_value(
        step_fields,
        "if",
        PUSH_MAIN_IF,
        label,
        step_line,
        "Pages upload step",
    )
    require_str_value(
        with_fields,
        "path",
        SITE_PATH,
        label,
        step_line,
        "Pages upload step with",
    )


def check_preview_upload_step(
    step_fields: FieldMap,
    with_fields: FieldMap | None,
    label: str,
    step_line: int,
) -> None:
    """Validate the workflow_dispatch preview artifact upload step in jobs.build."""
    owner = "preview upload step for workflow_dispatch"
    require_str_value(step_fields, "if", DISPATCH_IF, label, step_line, owner)
    w_owner = "preview upload step with"
    require_str_value(
        with_fields,
        "name",
        PREVIEW_ARTIFACT_NAME,
        label,
        step_line,
        w_owner,
    )
    require_str_value(with_fields, "path", SITE_PATH, label, step_line, w_owner)
    require_str_value(
        with_fields,
        "if-no-files-found",
        "error",
        label,
        step_line,
        w_owner,
    )
    check_retention_days(with_fields, label, step_line)


def inspect_build_step(step_node: object, label: str, walk: DocWalk) -> str | None:
    """Validate one jobs.build step and return 'pages', 'preview', or None."""
    step_line = step_node.start_mark.line + 1
    walk.visit(label, step_line)
    if not isinstance(step_node, yaml.MappingNode):
        raise PagesCheckError(f"{label}:{step_line}: jobs.build step must be a mapping")
    step_fields, uses_hit = mapping_uses_scalar(step_node, label, walk=walk)
    if uses_hit is None:
        return None
    raw_uses, uses_line = uses_hit
    repo = parse_uses_value(raw_uses, label, uses_line)
    target = raw_uses.partition("@")[0]
    if uses_action_slug(repo, target, DEPLOY_PAGES_ACTION, "deploy-pages"):
        raise PagesCheckError(f"{label}:{uses_line}: jobs.build must not deploy Pages")
    with_fields = step_with_fields(step_fields, label, walk)
    preview_marked = has_preview_marker(
        optional_str_val(step_fields, "name", label, "step"),
        optional_str_val(step_fields, "if", label, "step"),
        optional_str_val(with_fields, "name", label, "step.with"),
    )
    if uses_action_slug(repo, target, PAGES_UPLOAD_ACTION, "upload-pages-artifact"):
        if preview_marked:
            msg = (
                f"{label}:{uses_line}: preview step must use "
                f"{PREVIEW_UPLOAD_ACTION}, never upload-pages-artifact"
            )
            raise PagesCheckError(msg)
        check_pages_upload_step(
            step_fields,
            with_fields,
            raw_uses,
            repo,
            label,
            step_line,
        )
        return "pages"
    if repo == PREVIEW_UPLOAD_ACTION and target == PREVIEW_UPLOAD_ACTION:
        check_preview_upload_step(step_fields, with_fields, label, step_line)
        return "preview"
    return None


def check_build_job(build_pair: NodePair, label: str, walk: DocWalk) -> None:
    """Validate jobs.build has no job-level if, one Pages upload, and one preview."""
    b_key, b_val = build_pair
    b_line = node_line(b_key, b_val)
    fields = mapping_fields(b_val, label, b_line, "jobs.build", walk)
    if "if" in fields:
        if_line = node_line(*fields["if"])
        msg = f"{label}:{if_line}: jobs.build must not set a job-level if"
        raise PagesCheckError(msg)
    if "steps" not in fields:
        raise PagesCheckError(f"{label}:{b_line}: jobs.build is missing steps")
    steps = check_steps_sequence(fields["steps"][1], label)
    pages_steps: list[int] = []
    preview_steps: list[int] = []
    for idx, step_node in enumerate(steps[:MAX_STEPS]):
        kind = inspect_build_step(step_node, label, walk)
        if kind == "pages":
            pages_steps.append(idx)
        elif kind == "preview":
            preview_steps.append(idx)
    if len(pages_steps) != 1:
        msg = (
            f"{label}:{b_line}: jobs.build must have exactly one Pages upload step "
            f"with if {PUSH_MAIN_IF!r}"
        )
        raise PagesCheckError(msg)
    if len(preview_steps) != 1:
        msg = (
            f"{label}:{b_line}: jobs.build has no preview upload step for "
            "workflow_dispatch (or more than one)"
        )
        raise PagesCheckError(msg)
    if preview_steps[0] <= pages_steps[0]:
        msg = (
            f"{label}:{b_line}: preview upload step must come after "
            "the Pages upload step"
        )
        raise PagesCheckError(msg)


def job_needs(fields: FieldMap, label: str) -> set[str]:
    """Return job names named by a job's scalar or sequence needs field."""
    if "needs" not in fields:
        return set()
    n_key, n_val = fields["needs"]
    n_line = node_line(n_key, n_val)
    if isinstance(n_val, yaml.ScalarNode) and n_val.tag == STR_TAG:
        return {n_val.value}
    if isinstance(n_val, yaml.SequenceNode) and len(n_val.value) <= MAX_NEEDS:
        out: set[str] = set()
        for item in n_val.value[:MAX_NEEDS]:
            if not isinstance(item, yaml.ScalarNode) or item.tag != STR_TAG:
                msg = f"{label}:{n_line}: jobs.deploy needs entries must be strings"
                raise PagesCheckError(msg)
            out.add(item.value)
        return out
    raise PagesCheckError(f"{label}:{n_line}: invalid jobs.deploy needs value")


def check_deploy_steps(steps_node: object, label: str, walk: DocWalk) -> None:
    """Require jobs.deploy to invoke actions/deploy-pages and never upload Pages."""
    deploy_count = 0
    for step_node in check_steps_sequence(steps_node, label)[:MAX_STEPS]:
        step_line = step_node.start_mark.line + 1
        walk.visit(label, step_line)
        if not isinstance(step_node, yaml.MappingNode):
            raise PagesCheckError(f"{label}:{step_line}: deploy step must be a mapping")
        _, uses_hit = mapping_uses_scalar(step_node, label, walk=walk)
        if uses_hit is None:
            continue
        raw_uses, uses_line = uses_hit
        repo = parse_uses_value(raw_uses, label, uses_line)
        target = raw_uses.partition("@")[0]
        if uses_action_slug(repo, target, PAGES_UPLOAD_ACTION, "upload-pages-artifact"):
            msg = f"{label}:{uses_line}: jobs.deploy must not upload Pages artifacts"
            raise PagesCheckError(msg)
        if repo == DEPLOY_PAGES_ACTION and target == DEPLOY_PAGES_ACTION:
            deploy_count += 1
    if deploy_count != 1:
        raise PagesCheckError(f"{label}: jobs.deploy must run {DEPLOY_PAGES_ACTION}")


def check_deploy_job(deploy_pair: NodePair, label: str, walk: DocWalk) -> None:
    """Require jobs.deploy to need build, use PUSH_MAIN_IF, and run deploy-pages."""
    d_key, d_val = deploy_pair
    d_line = node_line(d_key, d_val)
    fields = mapping_fields(d_val, label, d_line, "jobs.deploy", walk)
    require_str_value(fields, "if", PUSH_MAIN_IF, label, d_line, "jobs.deploy")
    if "build" not in job_needs(fields, label):
        raise PagesCheckError(f"{label}:{d_line}: jobs.deploy must need 'build'")
    if "steps" not in fields:
        raise PagesCheckError(f"{label}:{d_line}: jobs.deploy is missing steps")
    check_deploy_steps(fields["steps"][1], label, walk)


def forbid_extra_job_pages_actions(
    job_name: str,
    fields: FieldMap,
    label: str,
    walk: DocWalk,
) -> None:
    """Forbid actions/upload-pages-artifact and actions/deploy-pages in extra jobs."""
    if "steps" not in fields:
        return
    for step_node in check_steps_sequence(fields["steps"][1], label)[:MAX_STEPS]:
        step_line = step_node.start_mark.line + 1
        walk.visit(label, step_line)
        if not isinstance(step_node, yaml.MappingNode):
            raise PagesCheckError(f"{label}:{step_line}: step must be a mapping")
        _, uses_hit = mapping_uses_scalar(step_node, label, walk=walk)
        if uses_hit is None:
            continue
        raw_uses, uses_line = uses_hit
        repo = parse_uses_value(raw_uses, label, uses_line)
        target = raw_uses.partition("@")[0]
        if uses_action_slug(
            repo,
            target,
            PAGES_UPLOAD_ACTION,
            "upload-pages-artifact",
        ) or uses_action_slug(repo, target, DEPLOY_PAGES_ACTION, "deploy-pages"):
            msg = f"{label}:{uses_line}: extra job {job_name} touches Pages"
            raise PagesCheckError(msg)


def check_jobs(top: FieldMap, label: str, walk: DocWalk) -> None:
    """Validate jobs mapping, concurrency isolation, jobs.build, and jobs.deploy."""
    if "jobs" not in top:
        raise PagesCheckError(f"{label}: missing top-level jobs mapping")
    jobs_key, jobs_val = top["jobs"]
    jobs_line = node_line(jobs_key, jobs_val)
    jobs = mapping_fields(jobs_val, label, jobs_line, "jobs", walk, any_key=True)
    if len(jobs) > MAX_JOBS:
        raise PagesCheckError(f"{label}:{jobs_line}: jobs exceeds {MAX_JOBS} entries")
    for job_name, (j_key, j_val) in list(jobs.items())[:MAX_JOBS]:
        j_line = node_line(j_key, j_val)
        j_fields = mapping_fields(j_val, label, j_line, f"jobs.{job_name}", walk)
        if "concurrency" in j_fields:
            c_line = node_line(*j_fields["concurrency"])
            msg = f"{label}:{c_line}: jobs.{job_name} must not override concurrency"
            raise PagesCheckError(msg)
        if job_name not in ("build", "deploy"):
            forbid_extra_job_pages_actions(job_name, j_fields, label, walk)
    if "build" not in jobs:
        raise PagesCheckError(f"{label}:{jobs_line}: missing jobs.build")
    if "deploy" not in jobs:
        raise PagesCheckError(f"{label}:{jobs_line}: missing jobs.deploy")
    check_build_job(jobs["build"], label, walk)
    check_deploy_job(jobs["deploy"], label, walk)


def check_pages_workflow(source: str, label: str = str(DEFAULT_WORKFLOW)) -> None:
    """Parse and validate the Pages workflow YAML source through workflow_yaml."""
    walk = DocWalk()
    try:
        top = compose_top_mapping(source, label, walk=walk)
        check_concurrency(top, label, walk)
        check_jobs(top, label, walk)
    except UsesError as error:
        raise PagesCheckError(str(error)) from error


def replace_once(source: str, old: str, new: str, case_name: str) -> str:
    """Replace the first occurrence of old with new, failing if old is absent."""
    if old not in source or old == new:
        raise PagesCheckError(f"self-test {case_name}: anchor {old!r} not found")
    return source.replace(old, new, 1)


def replace_in_deploy(source: str, old: str, new: str, case_name: str) -> str:
    """Replace old with new inside the jobs.deploy section of source."""
    marker = "\n  deploy:\n"
    head, sep, tail = source.partition(marker)
    if not sep or old not in tail:
        raise PagesCheckError(f"self-test {case_name}: deploy anchor {old!r} missing")
    return f"{head}{sep}{tail.replace(old, new, 1)}"


def drop_indented_block(source: str, header: str, indent: int, case_name: str) -> str:
    """Remove one YAML block starting at header and deeper-indented body lines."""
    lines = source.splitlines()
    if len(lines) > MAX_FILE_LINES:
        raise PagesCheckError(f"self-test {case_name}: exceeds {MAX_FILE_LINES} lines")
    kept: list[str] = []
    found = False
    skipping = False
    for line in lines[:MAX_FILE_LINES]:
        stripped = line.lstrip(" ")
        if not skipping and line == header:
            found = True
            skipping = True
            continue
        if skipping:
            if not stripped or len(line) - len(stripped) > indent:
                continue
            skipping = False
        kept.append(line)
    if not found:
        raise PagesCheckError(f"self-test {case_name}: block {header!r} not found")
    return "\n".join(kept) + "\n"


def queue_and_guard_plants(source: str) -> list[PlantedCase]:
    """Build planted negative cases for concurrency queue and push-on-main guards."""
    return [
        (
            "wrong-group",
            replace_once(
                source,
                f"group: {EXPECTED_GROUP}",
                "group: pages-${{ github.event_name }}-${{ github.ref }}",
                "wrong-group",
            ),
            ("concurrency.group",),
        ),
        (
            "cancel-in-progress-not-false",
            replace_once(
                source,
                "cancel-in-progress: false",
                "cancel-in-progress: true",
                "cancel-in-progress-not-false",
            ),
            ("concurrency.cancel-in-progress", "false"),
        ),
        (
            "pages-upload-wrong-if",
            replace_once(
                source,
                f"if: {PUSH_MAIN_IF}",
                "if: github.ref == 'refs/heads/main'",
                "pages-upload-wrong-if",
            ),
            ("Pages upload step", PUSH_MAIN_IF),
        ),
        (
            "deploy-job-wrong-if",
            replace_in_deploy(
                source,
                f"if: {PUSH_MAIN_IF}",
                "if: github.ref == 'refs/heads/main'",
                "deploy-job-wrong-if",
            ),
            ("jobs.deploy", PUSH_MAIN_IF),
        ),
    ]


def preview_and_structure_plants(source: str) -> list[PlantedCase]:
    """Build planted negative cases for preview upload and missing workflow blocks."""
    return [
        (
            "no-preview-upload",
            drop_indented_block(
                source,
                "      - name: Upload preview artifact",
                6,
                "no-preview-upload",
            ),
            ("preview", "workflow_dispatch"),
        ),
        (
            "preview-uses-upload-pages-artifact",
            replace_once(
                source,
                f"uses: {PREVIEW_UPLOAD_ACTION}@",
                f"uses: {PAGES_UPLOAD_ACTION}@",
                "preview-uses-upload-pages-artifact",
            ),
            ("preview", "upload-pages-artifact"),
        ),
        (
            "no-concurrency",
            drop_indented_block(source, "concurrency:", 0, "no-concurrency"),
            ("concurrency",),
        ),
        (
            "no-build-job",
            drop_indented_block(source, "  build:", 2, "no-build-job"),
            ("jobs.build",),
        ),
    ]


def expect_refusal(case_name: str, text: str, needles: tuple[str, ...]) -> bool:
    """Verify check_pages_workflow refuses text with PagesCheckError naming needles."""
    try:
        check_pages_workflow(text, f"planted-{case_name}")
    except PagesCheckError as error:
        reason = str(error)
        missing = [needle for needle in needles[:MAX_CASES] if needle not in reason]
        if missing:
            print(
                f"pages workflow self-test: {case_name} reason {reason!r} "
                f"missed {missing!r}",
                file=sys.stderr,
            )
            return False
        print(f"pages workflow self-test: {case_name} refused: {reason}")
        return True
    print(f"pages workflow self-test: {case_name} was not refused", file=sys.stderr)
    return False


def self_test(workflow_source: str, label: str = str(DEFAULT_WORKFLOW)) -> bool:
    """Verify the real Pages workflow passes and every planted defect is refused."""
    try:
        check_pages_workflow(workflow_source, label)
    except PagesCheckError as error:
        print(f"pages workflow self-test: {label} failed: {error}", file=sys.stderr)
        return False
    try:
        cases = [
            *queue_and_guard_plants(workflow_source),
            *preview_and_structure_plants(workflow_source),
        ]
    except PagesCheckError as error:
        print(f"pages workflow self-test: {error}", file=sys.stderr)
        return False
    for case_name, planted_text, needles in cases[:MAX_CASES]:
        if not expect_refusal(case_name, planted_text, needles):
            return False
    return True


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    """Parse command-line options for pages_workflow_check.py."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--self-test", action="store_true")
    parser.add_argument(
        "--workflow",
        type=Path,
        default=DEFAULT_WORKFLOW,
        metavar="PATH",
        help="Pages workflow YAML file to validate",
    )
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    """Check the Pages workflow or run its planted self-test cases."""
    if yaml is None:
        print(
            "pages workflow: PyYAML is required; run tools/ci/pyyaml_venv.sh DIR "
            "and set PYTHON_BIN=DIR/bin/python",
            file=sys.stderr,
        )
        return 2
    args = parse_args(argv)
    try:
        workflow_source = read_source(args.workflow)
        if args.self_test:
            return 0 if self_test(workflow_source, str(args.workflow)) else 1
        check_pages_workflow(workflow_source, str(args.workflow))
    except ReadError as err:
        print(f"pages workflow: read {err.path}: {err.error}", file=sys.stderr)
        return 2
    except (PagesCheckError, UsesError) as err:
        print(f"pages workflow: {err}", file=sys.stderr)
        return 1
    print(f"pages workflow: {args.workflow} verified")
    return 0


if __name__ == "__main__":
    sys.exit(main())
