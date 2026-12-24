# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Check that every checklist item pr_body_check.py accepts shows a rendered first-line reason.

Each generated checklist item is checked by the target module and rendered independently with
markdown-it-py's CommonMark HTML renderer; html.parser reads the character data of the first
rendered list item under an allow-list of inline elements. Any item the check accepts without an
alphanumeric reason on its first rendered line fails the run.
Crossing items open an image, link, code span, comment or quoted attribute at the end of the first
line and close it on the second line, which ends plain, in a backslash or in two spaces (a hard
break), with an optional third line holding the reason.

Usage: pr_body_check_oracle_test.py [CHECK_PY]
Default CHECK_PY is pr_body_check.py beside this file; passing another path lets a reviewer run
the oracle against an older copy. Run with the markdown venv Python.
Exit 0 = no counterexample, 1 = counterexample or dead oracle, 2 = cannot run.
"""

from __future__ import annotations

import argparse
import importlib.util
import itertools
import sys
from collections.abc import Iterator
from dataclasses import dataclass
from html.parser import HTMLParser
from pathlib import Path
from typing import TYPE_CHECKING

if TYPE_CHECKING:
    from types import ModuleType

    from markdown_it import MarkdownIt

HERE = Path(__file__).resolve().parent
LABEL = "Docs updated in `docs/`"
RENDERED_PREFIX = "[ ] Docs updated in docs/"
TEMPLATE = ["## Checklist", "", f"- [ ] {LABEL}"]
SHOWN = frozenset({"li", "p", "code", "em", "strong", "a"})
PIECES: tuple[str, ...] = (
    "",
    " not applicable",
    " <!--",
    " -->",
    " <!-- not applicable",
    " not applicable -->",
    " <!-- x -->",
    " `",
    " `not applicable",
    " not applicable`",
    " \\",
    "  ",
    " ![not applicable](x.png)",
    ' <span title="not',
    ' applicable">',
    " <details>not applicable</details>",
    " <br>",
    " <!-- x --> not applicable",
)
CROSS_OPEN: tuple[str, ...] = (
    " ![x",
    " ![not applicable",
    " [x",
    " `x",
    " <!-- x",
    ' <span title="x',
)
CROSS_CLOSE: tuple[str, ...] = ("](x.png)", "](u)", "`", "-->", '">', "y")
CROSS_END: tuple[str, ...] = ("", "\\", "  ")
CROSS_INDENT: tuple[str, ...] = ("  ", "")
CROSS_THIRD: tuple[str | None, ...] = (None, "  not applicable", "not applicable")


class _OracleSetupError(Exception):
    """Raised when the target checker or markdown-it-py cannot be loaded or run."""


class _FirstItemHTML(HTMLParser):
    """Collect visible character data from the first top-level <li> element."""

    def __init__(self) -> None:
        """Initialise the element stack, text buffer and completion flag."""
        super().__init__()
        self.stack: list[str] = []
        self.parts: list[str] = []
        self.done = False

    def handle_starttag(self, tag: str, attrs: list[tuple[str, str | None]]) -> None:
        """Track open elements inside the first <li>, turning <br> into a newline."""
        del attrs
        if self.done:
            return
        if not self.stack:
            if tag == "li":
                self.stack.append("li")
            return
        if tag == "br":
            if SHOWN.issuperset(self.stack):
                self.parts.append("\n")
            return
        if tag != "img":
            self.stack.append(tag)

    def handle_endtag(self, tag: str) -> None:
        """Pop back to a matching open tag on the stack and stop when the first <li> closes."""
        if self.done or tag not in self.stack:
            return
        for _ in range(len(self.stack)):
            if self.stack.pop() == tag:
                break
        if not self.stack:
            self.done = True

    def handle_data(self, data: str) -> None:
        """Append character data when inside the first <li> and every open tag is allow-listed."""
        if not self.done and self.stack and SHOWN.issuperset(self.stack):
            self.parts.append(data)


@dataclass(frozen=True)
class _Counts:
    """Summary counts from running the generated item corpus through checker and renderer."""

    cases: int
    passes: int
    violations: int
    reverse: int


def _load_checker(path: Path) -> ModuleType:
    """Load the target pr_body_check module by file path with its directory first on sys.path."""
    resolved = path.resolve()
    if resolved.parent != HERE and str(HERE) not in sys.path:
        sys.path.insert(0, str(HERE))
    sys.path.insert(0, str(resolved.parent))
    try:
        spec = importlib.util.spec_from_file_location("pr_body_check_target", resolved)
        if spec is None or spec.loader is None:
            raise _OracleSetupError(f"cannot load {path}")
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
    except (ImportError, OSError, SyntaxError, UnicodeDecodeError) as exc:
        raise _OracleSetupError(str(exc)) from exc
    if not callable(getattr(module, "findings", None)):
        raise _OracleSetupError(f"{path} defines no callable findings()")
    return module


def _load_renderer() -> MarkdownIt:
    """Instantiate the CommonMark renderer from markdown-it-py."""
    try:
        from markdown_it import MarkdownIt
    except ImportError as exc:
        raise _OracleSetupError(str(exc)) from exc
    return MarkdownIt("commonmark")


def _second_lines() -> list[str | None]:
    """Build the second-line choices: None, then each distinct non-empty piece indented and bare."""
    out: list[str | None] = [None]
    seen: set[str] = set()
    for piece in PIECES:
        stripped = piece.strip()
        if stripped and stripped not in seen:
            seen.add(stripped)
            out.append(f"  {stripped}")
            out.append(stripped)
    return out


def _first_rendered_line(renderer: MarkdownIt, body: list[str]) -> str:
    """Render BODY as CommonMark HTML and return the first visible line of the first <li>."""
    reader = _FirstItemHTML()
    reader.feed(renderer.render("\n".join(body) + "\n"))
    reader.close()
    return "".join(reader.parts).lstrip("\n").partition("\n")[0]


def _shows_reason(rendered_line: str) -> bool:
    """Report whether RENDERED_LINE carries the label prefix followed by an alphanumeric reason."""
    if not rendered_line.startswith(RENDERED_PREFIX):
        return False
    rest = rendered_line[len(RENDERED_PREFIX) :].strip(" \t-:—")
    return any(ch.isalnum() for ch in rest)


def _check_body(module: ModuleType, body: list[str]) -> bool:
    """Run MODULE.findings on BODY against TEMPLATE, mapping CheckError to _OracleSetupError."""
    raw_err = getattr(module, "CheckError", None)
    check_err = (
        raw_err
        if isinstance(raw_err, type) and issubclass(raw_err, BaseException)
        else ()
    )
    try:
        return bool(module.findings(body, TEMPLATE) == [])
    except check_err as exc:
        raise _OracleSetupError(str(exc)) from exc


def _item_lines(first_a: str, first_b: str, second: str | None) -> list[str]:
    """Build the checklist item lines for suffix pair (FIRST_A, FIRST_B) and optional SECOND line."""
    first = f"- [ ] {LABEL}{first_a}{first_b}"
    return [first] if second is None else [first, second]


def _cross_items() -> Iterator[list[str]]:
    """Yield items whose inline construct crosses the first line break."""
    choices = itertools.product(
        CROSS_OPEN, CROSS_CLOSE, CROSS_END, CROSS_INDENT, CROSS_THIRD
    )
    for opener, closer, end, indent, third in choices:
        item = [f"- [ ] {LABEL}{opener}", f"{indent}{closer}{end}"]
        yield item if third is None else [*item, third]


def _all_items() -> Iterator[list[str]]:
    """Yield the original generated items in order, followed by every crossing item."""
    seconds = _second_lines()
    for first_a, first_b, second in itertools.product(PIECES, PIECES, seconds):
        yield _item_lines(first_a, first_b, second)
    yield from _cross_items()


def _expected_cases() -> int:
    """Return the number of generated base and crossing items."""
    return len(PIECES) ** 2 * len(_second_lines()) + (
        len(CROSS_OPEN)
        * len(CROSS_CLOSE)
        * len(CROSS_END)
        * len(CROSS_INDENT)
        * len(CROSS_THIRD)
    )


def _run_corpus(module: ModuleType, renderer: MarkdownIt) -> _Counts:
    """Evaluate all generated checklist items and print up to 10 checker-vs-renderer violations."""
    cases = passes = violations = reverse = 0
    for item in _all_items():
        body = ["## Checklist", "", *item]
        cases += 1
        passed = _check_body(module, body)
        rendered_line = _first_rendered_line(renderer, body)
        rendered_ok = _shows_reason(rendered_line)
        passes += int(passed)
        if passed and not rendered_ok:
            violations += 1
            if violations <= 10:
                print(f"violation: {item!r} | rendered: {rendered_line!r}")
        elif rendered_ok and not passed:
            reverse += 1
    return _Counts(cases=cases, passes=passes, violations=violations, reverse=reverse)


def main() -> int:
    """Parse arguments, verify oracle liveness, run the differential corpus and report."""
    argp = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    argp.add_argument(
        "check_py",
        nargs="?",
        default=str(HERE / "pr_body_check.py"),
        help="path to pr_body_check.py (default: beside this file)",
    )
    args = argp.parse_args()
    try:
        renderer = _load_renderer()
        module = _load_checker(Path(args.check_py))
        live_body = ["## Checklist", "", *_item_lines(" not applicable", "", None)]
        live_ok = _check_body(module, live_body) and _shows_reason(
            _first_rendered_line(renderer, live_body)
        )
        if not live_ok:
            print("pr_body_check_oracle_test: oracle dead")
            return 1
        counts = _run_corpus(module, renderer)
    except _OracleSetupError as exc:
        print(f"pr_body_check_oracle_test: cannot run: {exc}", file=sys.stderr)
        return 2
    expected = _expected_cases()
    if counts.cases != expected:
        print(
            f"pr_body_check_oracle_test: corpus ran {counts.cases} of {expected} cases"
        )
        return 1
    if counts.violations:
        print(
            f"pr_body_check_oracle_test: {counts.violations} violation(s) in {counts.cases} cases"
        )
        return 1
    print(
        f"oracle ok: {counts.cases} cases, {counts.passes} passed by the check, "
        f"{counts.reverse} refused with a rendered reason"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
