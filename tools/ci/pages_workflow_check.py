# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Validate .github/workflows/pages.yml against the allow-listed Pages workflow shape."""

from __future__ import annotations

import argparse
import re
import sys
from collections.abc import Callable
from pathlib import Path
from types import ModuleType
from typing import Any

DEFAULT_WORKFLOW = Path(".github/workflows/pages.yml")
YAML_TAG = "tag:yaml.org,2002:"
BOOL_TAG, INT_TAG, NULL_TAG = f"{YAML_TAG}bool", f"{YAML_TAG}int", f"{YAML_TAG}null"
ON_KEY, PUSH_PATHS_KEY, DROP = (BOOL_TAG, "on"), "on.push.paths", object()
EXPECTED_GROUP = (
    "${{ github.event_name == 'push' && 'pages' || 'pages-preview' }}-${{ github.ref }}"
)
PUSH_MAIN_IF = "github.event_name == 'push' && github.ref == 'refs/heads/main'"
PIP_INSTALL_RUN = "python -m pip install -r tools/docs/requirements.txt"
PAGE_URL = "${{ steps.deployment.outputs.page_url }}"
HEX40_RE = re.compile(r"[0-9a-f]{40}")
CHECKOUT_RE = re.compile(
    r"['\"]?(?i:actions/checkout)@[0-9a-f]{40}['\"]?[ \t]*(?:#[^\n]*)?"
)
PYTHON_VER_RE = re.compile(
    r"python-version:[ \t]*(?:'[^'\n]+'|\"[^\"\n]+\"|[^\s#'\",}\]]+)"
)
RUNS_ON_RE = re.compile(r"runs-on:[ \t]*(?:'[^'\n]+'|\"[^\"\n]+\"|[^\s#'\",}\]]+)")
PATHS_RE = re.compile(
    r"(\n[ \t]*paths:[ \t]*(?:#[^\n]*)?\n(?:[ \t]*#[^\n]*\n)*)([ \t]*-[ \t]+)"
)
DEPLOY_PAGES_RE = re.compile(r"(?i:actions/deploy-pages)@")
DEPLOY_STEPS_RE = re.compile(r"(?m)^  deploy:\n(?:(?!  \w).*\n)*?    steps:.*\n")
MAX_DIFFS, MAX_WALK_STEPS, CASE_FLOOR = 20, 4096, 195
MISSING_PYYAML = (
    "pages workflow: PyYAML is required; run bash tools/ci/pyyaml_venv.sh DIR "
    "and set PYTHON_BIN=DIR/bin/python"
)
BOT_SCALAR_PATHS = (
    *(f"jobs.{j}.runs-on" for j in ("build", "deploy")),
    *(f"jobs.{j}.timeout-minutes" for j in ("build", "deploy")),
    "jobs.build.steps[1].with.python-version",
)
USES_PATHS = (
    *(f"jobs.build.steps[{i}].uses" for i in (0, 1, 4, 5)),
    "jobs.deploy.steps[0].uses",
)
NAME_PATHS = (
    *(f"jobs.{j}.name" for j in ("build", "deploy")),
    *(f"jobs.build.steps[{i}].name" for i in range(2, 6)),
    "jobs.deploy.steps[0].name",
)
DEFAULT_WHY = "update EXPECTED in this file together with the workflow"
PUSH_MAIN_WHY = "only a push on main may upload or deploy the Pages site"
WHY = {
    "concurrency.group": "a waiting publish must not be replaced by a preview, and an older run must share the queue",
    "jobs.build.steps[4].if": PUSH_MAIN_WHY,
    "jobs.deploy.if": PUSH_MAIN_WHY,
    "jobs.build.steps[5]": "workflow_dispatch must upload a plain preview artifact after the Pages upload step",
}

EXPECTED: dict[str, object] = {
    "name": "Docs",
    "on": {
        "push": {"branches": ["main"], "paths": ["docs/**"]},
        "workflow_dispatch": (NULL_TAG, ""),
    },
    "permissions": {"contents": "read"},
    "concurrency": {"group": EXPECTED_GROUP, "cancel-in-progress": (BOOL_TAG, "false")},
    "jobs": {
        "build": {
            "name": "Build docs (mkdocs --strict)",
            "runs-on": "ubuntu-26.04",
            "timeout-minutes": (INT_TAG, "15"),
            "steps": [
                {"uses": "actions/checkout"},
                {"uses": "actions/setup-python", "with": {"python-version": "3.15"}},
                {"name": "", "run": PIP_INSTALL_RUN},
                {"name": "Build site", "run": "mkdocs build --strict"},
                {
                    "name": "Upload Pages artifact",
                    "if": PUSH_MAIN_IF,
                    "uses": "actions/upload-pages-artifact",
                    "with": {"path": "site"},
                },
                {
                    "name": "Upload preview artifact",
                    "if": "github.event_name == 'workflow_dispatch'",
                    "uses": "actions/upload-artifact",
                    "with": {
                        "name": "docs-preview",
                        "path": "site",
                        "if-no-files-found": "error",
                        "retention-days": (INT_TAG, "7"),
                    },
                },
            ],
        },
        "deploy": {
            "name": "Deploy to GitHub Pages",
            "needs": "build",
            "if": PUSH_MAIN_IF,
            "runs-on": "ubuntu-26.04",
            "timeout-minutes": (INT_TAG, "10"),
            "permissions": {"contents": "read", "pages": "write", "id-token": "write"},
            "environment": {"name": "github-pages", "url": PAGE_URL},
            "steps": [{"name": "", "id": "deployment", "uses": "actions/deploy-pages"}],
        },
    },
}


def desc(v: object) -> str:
    """Return a short human-readable summary of a loaded YAML value."""
    if isinstance(v, (dict, list)):
        return "mapping" if isinstance(v, dict) else "list"
    return f"{v[0].rsplit(':', 1)[-1]} {v[1]!r}" if isinstance(v, tuple) else repr(v)


def diff(label: str, dot_path: str, expected: str, found: str) -> str:
    """Format one single-line difference naming file, dotted path and WHY reason."""
    at = dot_path or "<root>"
    for pre, msg in WHY.items():
        if at == pre or at.startswith((f"{pre}.", f"{pre}[")):
            return f"{label}: {at}: expected {expected}, found {found} ({msg})"
    return f"{label}: {at}: expected {expected}, found {found} ({DEFAULT_WHY})"


def compare_leaf(dot: str, want: object, got: object, label: str) -> str | None:
    """Compare one leaf value according to its exact path category."""
    if dot in BOT_SCALAR_PATHS or dot in NAME_PATHS:
        is_str = isinstance(got, str) and bool(got)
        ok = is_str or (isinstance(got, tuple) and got[0] != NULL_TAG)
        return None if ok else diff(label, dot, "scalar", desc(got))
    if dot in USES_PATHS and isinstance(want, str):
        repo = want.partition("@")[0]
        r, s, h = (got if isinstance(got, str) and got.isascii() else "").partition("@")
        if s == "@" and r.casefold() == repo.casefold() and HEX40_RE.fullmatch(h):
            return None
        return diff(label, dot, f"'{repo}@<40 lowercase hex>'", desc(got))
    return None if got == want else diff(label, dot, desc(want), desc(got))


def compare_map(dot: str, want: dict, got: object, label: str, out: list[str]) -> list:
    """Compare mapping keys and return shared child triples in reversed order."""
    if not isinstance(got, dict):
        out.append(diff(label, dot, "mapping", desc(got)))
        return []
    p = f"{dot}." if dot else ""
    for k, wv in want.items():
        if k not in got:
            out.append(diff(label, p + k, desc(wv), "missing key"))
    for k, gv in got.items():
        if k not in want:
            ks = k if isinstance(k, str) else f"{k[0].rsplit(':', 1)[-1]}({k[1]})"
            out.append(diff(label, p + ks, "absent", f"unexpected key ({desc(gv)})"))
    return [(p + k, want[k], got[k]) for k in reversed(want) if k in got]


def compare_seq(dot: str, want: list, got: object, label: str, out: list[str]) -> list:
    """Compare sequence length and return child triples in reversed order."""
    if not isinstance(got, list):
        out.append(diff(label, dot, "list", desc(got)))
    elif dot == PUSH_PATHS_KEY:
        if not got or not all(isinstance(x, str) and x for x in got):
            out.append(diff(label, dot, "non-empty path list", "invalid paths"))
    elif len(got) != len(want):
        out.append(diff(label, dot, f"length {len(want)}", f"length {len(got)}"))
    else:
        return [(f"{dot}[{i}]", want[i], got[i]) for i in range(len(want) - 1, -1, -1)]
    return []


def compare_doc(doc: object, label: str) -> list[str]:
    """Compare loaded workflow doc iteratively against EXPECTED with a bounded stack."""
    if isinstance(doc, dict) and ON_KEY in doc and "on" not in doc:
        doc = {"on" if k == ON_KEY else k: v for k, v in doc.items()}
    diffs: list[str] = []
    stack: list[tuple[str, object, object]] = [("", EXPECTED, doc)]
    for _ in range(MAX_WALK_STEPS):
        if not stack or len(diffs) >= MAX_DIFFS:
            break
        dot, want, got = stack.pop()
        if isinstance(want, dict):
            stack.extend(compare_map(dot, want, got, label, diffs))
        elif isinstance(want, list):
            stack.extend(compare_seq(dot, want, got, label, diffs))
        elif (hit := compare_leaf(dot, want, got, label)) is not None:
            diffs.append(hit)
    return diffs[:MAX_DIFFS]


def evaluate_text(yml: ModuleType, guard: ModuleType, text: str, label: str) -> tuple:
    """Load YAML text with guard_definition_check.load() and compare with EXPECTED."""
    try:
        doc = guard.load(yml, text, label)
    except (guard.GuardError, OSError, UnicodeDecodeError) as err:
        return 2, f"pages workflow: {err}"
    if doc is None:
        return 2, f"pages workflow: {label}: empty or unparsable YAML document"
    diffs = compare_doc(doc, label)
    return (1, "\n".join(diffs)) if diffs else (0, f"pages workflow: {label} verified")


def try_mut(
    mk: Callable[[], Any], trail: tuple, val: object, want: str, ok: bool = False
) -> int:
    """Load a fresh doc, set or delete trail, and verify compare_doc outcome."""
    doc = mk()
    cur: Any = doc
    for s in trail[:-1]:
        k = ON_KEY if s == "on" and isinstance(cur, dict) and ON_KEY in cur else s
        cur = cur[k]
    s = trail[-1]
    slot = ON_KEY if s == "on" and isinstance(cur, dict) and ON_KEY in cur else s
    if val is DROP:
        del cur[slot]
    else:
        cur[slot] = val
    diffs = compare_doc(doc, "planted")
    if (not diffs) if ok else any(f": {want}: " in d for d in diffs):
        return 1
    raise ValueError(f"{want}: unexpected {diffs!r}")


def leaf_edits(dot: str, v: object) -> list[tuple[object, bool]]:
    """Return (replacement_value, allow_pass) pairs for one EXPECTED leaf."""
    if dot in BOT_SCALAR_PATHS or dot in NAME_PATHS:
        return [("other", True), (["bad"], False)]
    if dot in USES_PATHS and isinstance(v, str):
        return [(f"other/x@{'0' * 40}", False), (f"{v}@v1", False)]
    alt = (BOOL_TAG, "true") if v == (BOOL_TAG, "false") else f"{v}-x"
    return [((INT_TAG, "8") if v == (INT_TAG, "7") else alt, False)]


def walk_dict_node(
    mk: Callable[[], Any], trail: tuple, dot: str, node: dict, stack: list
) -> int:
    """Run type, extra-key and key-removal mutations on one EXPECTED mapping."""
    cases = try_mut(mk, trail, "bad", dot) if trail else 0
    ex = f"{dot}.__extra__" if dot else "__extra__"
    cases += try_mut(mk, (*trail, "__extra__"), "1", ex)
    for k, child in reversed(list(node.items())):
        ct, cd = (*trail, k), (f"{dot}.{k}" if dot else k)
        cases += try_mut(mk, ct, DROP, cd)
        stack.append((ct, cd, child))
    return cases


def walk_seq_or_leaf(
    mk: Callable[[], Any], trail: tuple, dot: str, node: object, stack: list
) -> int:
    """Run push.paths, list, or leaf mutations for a non-mapping EXPECTED node."""
    if dot == PUSH_PATHS_KEY:
        seq_ops = ((True, ["docs/**", "x"]), (False, []), (False, "x"))
        return sum(try_mut(mk, trail, v, dot, ok=ok) for ok, v in seq_ops)
    if isinstance(node, list):
        n = sum(try_mut(mk, trail, v, dot) for v in ("bad", [*node, node[0]], node[:-1]))
        for i in range(len(node) - 1, -1, -1):
            stack.append(((*trail, i), f"{dot}[{i}]", node[i]))
        return n
    return sum(try_mut(mk, trail, v, dot, ok=ok) for v, ok in leaf_edits(dot, node))


def walk_expected(mk: Callable[[], Any]) -> int:
    """Walk EXPECTED iteratively, running every derived structural mutation."""
    cases, leaves = 0, set()
    stack: list[tuple[tuple, str, object]] = [((), "", EXPECTED)]
    for _ in range(MAX_WALK_STEPS):
        if not stack:
            break
        trail, dot, node = stack.pop()
        if isinstance(node, dict):
            cases += walk_dict_node(mk, trail, dot, node, stack)
        else:
            if not isinstance(node, list):
                leaves.add(dot)
            cases += walk_seq_or_leaf(mk, trail, dot, node, stack)
    if not frozenset((*BOT_SCALAR_PATHS, *USES_PATHS, *NAME_PATHS)).issubset(leaves):
        raise ValueError("path constants miss EXPECTED leaves")
    return cases


def sub_once(name: str, pat: re.Pattern[str] | str, repl: str, text: str) -> str:
    """Replace first match of pat in text, failing if absent or unchanged."""
    if isinstance(pat, str):
        out, count = text.replace(pat, repl, 1), int(pat in text)
    else:
        out, count = pat.subn(repl, text, count=1)
    if count < 1 or out == text:
        raise ValueError(f"missing anchor in pages.yml: {name}")
    return out


def bump_workflow(text: str) -> str:
    """Apply synthetic update-bot bumps across all variable workflow anchors."""
    a40, b40 = "a" * 40, "b" * 40
    swaps = (
        (
            "checkout",
            CHECKOUT_RE,
            a40,
            f"actions/checkout@{a40} # v99.0.0",
            f"actions/checkout@{b40} # v98.0.0",
        ),
        (
            "python-version",
            PYTHON_VER_RE,
            "9.99",
            "python-version: '9.99'",
            "python-version: '9.98'",
        ),
        (
            "runs-on",
            RUNS_ON_RE,
            "ubuntu-99.04",
            "runs-on: ubuntu-99.04",
            "runs-on: ubuntu-98.04",
        ),
        (
            "deploy-pages",
            DEPLOY_PAGES_RE,
            "Actions/Deploy-Pages@",
            "Actions/Deploy-Pages@",
            "actions/Deploy-Pages@",
        ),
    )
    out = sub_once("paths", PATHS_RE, r"\1\2'README.md'\n\2", text)
    for name, pat, needle, primary, alt in swaps:
        hit = pat.search(out)
        repl = alt if hit is not None and needle in hit.group(0) else primary
        out = sub_once(name, pat, repl, out)
    return out


def text_cases(base: str) -> tuple[tuple[str, int, str], ...]:
    """Build positive and negative raw-YAML test cases from base workflow text."""
    nl = "" if base.endswith("\n") else "\n"
    c_step = sub_once(
        "deploy steps",
        DEPLOY_STEPS_RE,
        rf"\g<0>      - uses: Actions/Deploy-Pages@{'b' * 40}\n",
        base,
    )
    c_conc = sub_once(
        "deploy", "\n  deploy:\n", "\n  deploy:\n    concurrency: x\n", base
    )
    c_tag = sub_once("checkout-tag", CHECKOUT_RE, "actions/checkout@v99.0.0", base)
    c_dup = sub_once(
        "contents", "  contents: read", "  contents: read\n  contents: write", base
    )
    return (
        (c_step, 1, "length 2"),
        (f"{base}{nl}\n  x:\n    uses: ./.github/workflows/x.yml\n", 1, "jobs.x"),
        (f"{base}{nl}\n  x:\n    permissions:\n      pages: write\n", 1, "jobs.x"),
        (c_conc, 1, "jobs.deploy.concurrency"),
        (c_tag, 1, "40 lowercase hex"),
        (c_dup, 2, "duplicate key"),
        ("", 2, "unparsable"),
        ("- item\n", 1, "expected mapping"),
        (f"{base}{nl}jobs: [\n", 2, "unparsable"),
        (bump_workflow(base), 0, "verified"),
    )


def check_sub_once(src: str) -> None:
    """Verify sub_once rejects missing regex or literal anchors and no-op edits."""
    noop_py = "python-version: '9.99'"
    bad_edits: tuple[tuple[str, re.Pattern[str] | str, str, str], ...] = (
        ("checkout", CHECKOUT_RE, "x", "name: Docs\n"),
        ("python-version", PYTHON_VER_RE, noop_py, f"{noop_py}\n"),
        ("deploy", "\n  deploy:\n", "\n  deploy:\n", src),
        ("missing-lit", "\n  absent:\n", "\n  absent: 1\n", src),
    )
    for name, pat, repl, sample in bad_edits:
        try:
            sub_once(name, pat, repl, sample)
        except ValueError as err:
            if "missing anchor" in str(err) and name in str(err):
                continue
            raise ValueError(f"bad anchor error for {name}: {err}") from err
        raise ValueError(f"sub_once accepted invalid edit {name}")


def reverse_jobs(src: str) -> str:
    """Swap the two job blocks, keeping a line break between them even at EOF."""
    prefix, first, second = re.split(r"(?m)(?=^  (?:build|deploy):[ \t]*(?:#.*)?\n)", src)
    return prefix + second.removesuffix("\n") + "\n" + first


def self_test(yml: ModuleType, guard: ModuleType, src: str, label: str) -> int:
    """Run real-workflow, data-derived EXPECTED walk, and named text self-tests."""
    rc, msg = evaluate_text(yml, guard, src, label)
    if rc != 0:
        raise ValueError(f"real workflow failed ({rc}): {msg}")
    check_sub_once(src)
    ok = bump_workflow(src)
    swapped = reverse_jobs(src)
    cases = (
        *text_cases(src),
        *text_cases(ok),
        (swapped, 0, "verified"),
        *text_cases(swapped),
    )
    for idx, (text, want_rc, word) in enumerate(cases):
        got_rc, out = evaluate_text(yml, guard, text, f"planted-{idx}")
        if got_rc != want_rc or word not in out:
            raise ValueError(f"case-{idx}: rc={got_rc} (want {want_rc}), out={out!r}")
    n = 1 + walk_expected(lambda: guard.load(yml, src, "p")) + len(cases)
    if n < CASE_FLOOR:
        raise ValueError(f"case count {n} below floor {CASE_FLOOR}")
    print(f"pages workflow self-test: {n} cases passed")
    return 0


def main(argv: list[str] | None = None) -> int:
    """Validate the Pages workflow or run the self-test suite."""
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--self-test", action="store_true")
    p.add_argument("--workflow", type=Path, default=DEFAULT_WORKFLOW, metavar="PATH")
    args, here = p.parse_args(argv), str(Path(__file__).resolve().parent)
    try:
        import yaml as yml
    except ImportError:
        print(MISSING_PYYAML, file=sys.stderr)
        return 2
    if here not in sys.path:
        sys.path.insert(0, here)
    import guard_definition_check as guard

    label, reader = str(args.workflow), guard.node_reader()
    try:
        source = reader.read_workflow_text(args.workflow, label)
        if args.self_test:
            return self_test(yml, guard, source, label)
    except (OSError, UnicodeDecodeError, reader.UsesError) as err:
        print(f"pages workflow: {err}", file=sys.stderr)
        return 2
    except ValueError as err:
        print(f"pages workflow self-test: {err}", file=sys.stderr)
        return 1
    rc, out = evaluate_text(yml, guard, source, label)
    print(out, file=sys.stdout if rc == 0 else sys.stderr)
    return rc


if __name__ == "__main__":
    sys.exit(main())
