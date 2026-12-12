# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Planted cases for release_version_check.py --self-test.

The check loads this module from its own directory and registers itself as
release_version_check first, so the import below resolves to the running check.
"""

from __future__ import annotations

import contextlib
import io
import json
import re
from pathlib import Path
from tempfile import TemporaryDirectory

from release_version_check import (
    BARE_HEADING,
    COMPARE_LINK,
    CONFIG,
    END,
    HEADING,
    HEADING_LINK,
    MANIFEST,
    MAX_CASES,
    SINGLE,
    START,
    VALUE_LINE,
    changelog_headings,
    heading_version,
    parse_arguments,
    read,
    release_files,
    release_version,
    run_check,
)

Case = tuple[str, dict[str, str], int, str, tuple[str, ...]]


def case(
    label: str,
    changes: dict[str, str],
    expected: int,
    substring: str,
    arguments: tuple[str, ...] = (),
) -> Case:
    """Create one self-test case with optional extra CLI arguments."""
    return label, changes, expected, substring, arguments


def replace_line(text: str, number: int, old: str, new: str) -> str:
    """Replace one occurrence on a specific fixture line without altering other lines."""
    rows = text.splitlines(keepends=True)
    if old not in rows[number - 1]:
        raise ValueError(f"line {number}: fixture lacks {old!r}")
    rows[number - 1] = rows[number - 1].replace(old, new, 1)
    return "".join(rows)


def stale_line(name: str, text: str, prefix: str, version: str, old: str) -> Case:
    """Plant a stale value and require the diagnostic at its original line."""
    needle = prefix + version
    before, sep, after = text.partition(needle)
    if not sep:
        raise ValueError(f"{name}: fixture lacks {needle!r}")
    line = (before + prefix).count("\n") + 1
    expected = f"{name}:{line}: {old} != {version}"
    return case(
        f"{name} {prefix.strip()}", {name: before + prefix + old + after}, 1, expected
    )


def chart_field(original: list[str], key: str) -> tuple[int, re.Match[str]]:
    """Locate a top-level chart field and its complete scalar."""
    for i, line in enumerate(original):
        if line.startswith(f"{key}:") and (match := VALUE_LINE.match(line.rstrip())):
            return i, match
    raise ValueError(f"chart fixture lacks a {key} scalar")


def stale_chart_fields(chart: str, text: str, version: str, old: str) -> list[Case]:
    """Change the version token without changing its quotes or marker."""
    original = text.splitlines(keepends=True)
    cases = []
    for key in ("version", "appVersion"):
        i, field = chart_field(original, key)
        start = field.end("field_quote")
        stale = original.copy()
        stale[i] = stale[i][:start] + old + stale[i][start + len(version) :]
        cases.append(
            case(
                f"{chart} {key}",
                {chart: "".join(stale)},
                1,
                f"{chart}:{i + 1}: {old} != {version}",
            )
        )
    return cases


def planted_cases(
    files: dict[str, str], names: list[str], changelog: str, version: str
) -> list[Case]:
    """Build independent mutations of the real release inputs."""
    chart = next(
        name
        for name in names
        if re.search(r"^appVersion:[ \t]", files[name], re.MULTILINE)
    )
    badge = next(name for name in names if "&message=v" in files[name])
    history = files[changelog]
    headings = changelog_headings(history, changelog)
    if not headings:
        raise ValueError(f"{changelog}: no level-two heading")
    first_number, first_heading = headings[0]
    first_link = HEADING_LINK.match(first_heading)
    first_prefix = history.splitlines()[first_number - 1].partition(version)[0]
    previous = heading_version(headings[1][1]) if len(headings) > 1 else ""
    fallback = "0.0.0" if version != "0.0.0" else "0.0.1"
    old = previous if previous and previous != version else fallback
    compare = COMPARE_LINK.match(first_link[2]) if first_link else None
    base = compare[1] if compare else "https://example.com/owner/repo"
    cases = [
        case("real copy", {}, 0, f"release {version},"),
        *stale_chart_fields(chart, files[chart], version, old),
        stale_line(chart, files[chart], "snatcharr-api:", version, old),
        stale_line(badge, files[badge], "&message=v", version, old),
        case(
            "stale current changelog heading",
            {
                changelog: replace_line(
                    history, first_number, first_prefix + version, first_prefix + old
                )
            },
            1,
            f"{changelog}:{first_number}: {old} != {version}",
        ),
    ]
    return (
        cases
        + marker_cases(files, chart, badge, version, old)
        + input_cases(files, chart, badge, changelog, version, previous, base)
    )


def marker_cases(
    files: dict[str, str], chart: str, badge: str, version: str, old: str
) -> list[Case]:
    """Exercise missing and malformed markers and multiple versions on one line."""
    two_versions = files[badge].replace(
        f"message=v{version}&", f"message=v{version}&old=v{old}&", 1
    )
    malformed = files[badge].replace(
        f"message=v{version}&", f"message=unknown&other=v{version}&", 1
    )
    return [
        case(
            "malformed badge",
            {badge: malformed},
            1,
            "expected a chart version, image tag or release badge",
        ),
        case("two versions", {badge: two_versions}, 1, f"{old} != {version}"),
        case(
            "README marker removed",
            {badge: files[badge].replace(SINGLE, "")},
            1,
            "no marked line",
        ),
        case(
            "unclosed block",
            {chart: files[chart].replace(END, "")},
            1,
            "unterminated version block",
        ),
        case(
            "nested block",
            {chart: files[chart].replace(START, f"{START}\n  # {START}")},
            1,
            "nested version block",
        ),
    ]


def input_cases(
    files: dict[str, str],
    chart: str,
    badge: str,
    changelog: str,
    version: str,
    previous: str,
    base: str,
) -> list[Case]:
    """Exercise configuration, manifest, changelog and multi-digit boundaries."""
    config = json.loads(files[CONFIG])
    config["packages"]["."]["extra-files"].append(
        {"type": "generic", "path": "missing-extra-file"}
    )
    no_headings = HEADING.sub("### ", files[changelog])
    return [
        *base_input_cases(files, changelog, version, no_headings, config),
        *tag_cases(version),
        *unmarked_value_cases(files, chart, version),
        *quoted_scalar_cases(files, chart, version),
        *changelog_cases(files[changelog], changelog, version, previous, base),
        *predecessor_cases(changelog, version, base),
        *extra_file_cases(files, chart, badge, version),
    ]


def base_input_cases(
    files: dict[str, str], changelog: str, version: str, no_headings: str, config: dict
) -> list[Case]:
    """Cover malformed release inputs and a multi-digit version boundary."""
    boundary = "10.20.30"
    return [
        case(
            "CHANGELOG without heading",
            {changelog: no_headings},
            1,
            "no level-two heading",
        ),
        case(
            "duplicate key", {MANIFEST: '{".":"1.2.3",".":"1.2.3"}'}, 2, "duplicate key"
        ),
        case("invalid version", {MANIFEST: '{".":"0.9"}'}, 2, "major.minor.patch"),
        case(
            "missing extra file", {CONFIG: json.dumps(config)}, 2, "missing-extra-file"
        ),
        case(
            "multi-digit version",
            {key: value.replace(version, boundary) for key, value in files.items()},
            0,
            f"release {boundary},",
        ),
    ]


def wrong_version(*exclude: str) -> str:
    """Pick a sentinel version guaranteed distinct from every excluded value."""
    for candidate in ("9.9.9", "10.0.0", "0.0.0", "1.2.3"):
        if candidate not in exclude:
            return candidate
    raise ValueError(f"no wrong version available for {exclude}")


def tag_cases(version: str) -> list[Case]:
    """Cover a release tag matching and differing from the manifest version."""
    other = wrong_version(version)
    return [
        case("tag matches", {}, 0, f"release {version},", ("--tag-version", version)),
        case(
            "tag differs",
            {},
            1,
            f"manifest {version} != tag {other}",
            ("--tag-version", other),
        ),
    ]


def unmarked_value_cases(files: dict[str, str], chart: str, version: str) -> list[Case]:
    """Cover top-level marker removal and an exempt nested dependency version."""
    original = files[chart].splitlines(keepends=True)
    stale = "1.2.3" if version != "1.2.3" else "1.2.4"
    cases = []
    for key in ("version", "appVersion"):
        i, field = chart_field(original, key)
        removed = original.copy()
        removed[i] = removed[i].replace(f"# {SINGLE}", "", 1)
        missing = (
            f"{chart}:{i + 1}: release version field without a release-please marker"
        )
        cases.append(
            case(
                f"Chart.yaml {key} marker removed",
                {chart: "".join(removed)},
                1,
                missing,
            )
        )
        if key == "version":
            start, end = field.start("field_quote"), field.end()
            for quote in ('"', "'"):
                quoted = removed.copy()
                quoted[i] = (
                    removed[i][:start] + quote + stale + quote + removed[i][end:]
                )
                cases.append(
                    case(
                        f"unmarked Chart.yaml version quoted with {quote}",
                        {chart: "".join(quoted)},
                        1,
                        missing,
                    )
                )
    nested = files[chart] + '\ndependencies:\n  - name: x\n    version: "1.2.3"\n'
    cases.append(
        case(
            "unmarked quoted nested dependency version",
            {chart: nested},
            0,
            f"release {version},",
        )
    )
    return cases


def _quote_chart_fields(
    original: list[str],
    fields: dict[str, tuple[int, re.Match[str]]],
    version: str,
    quote: str,
) -> tuple[list[str], dict[int, int]]:
    """Quote chart version fields and record each closing quote column."""
    quoted = original.copy()
    closing = {}
    for i, field in fields.values():
        start = field.start("field_quote")
        quoted[i] = (
            f"{original[i][:start]}{quote}{version}{quote}{original[i][field.end() :]}"
        )
        closing[i] = start + len(version) + 1
    return quoted, closing


def _quote_chart_images(
    original: list[str],
    chart: str,
    images: list[int],
    quote: str,
    quoted: list[str],
    closing: dict[int, int],
) -> None:
    """Quote Artifact Hub image references and record their closing columns."""
    for position, i in enumerate(images):
        text = original[i].lstrip()
        indent = len(original[i]) - len(text)
        image = VALUE_LINE.match(text.rstrip())
        if not image or image["image_quote"] is None:
            raise ValueError(f"{chart}:{i + 1}: expected an image scalar")
        start = indent + image.start("image_quote")
        end = indent + image.end()
        reference = text[
            image.end("image_quote") : image.end() - len(image["image_quote"])
        ]
        if position == 1:
            reference = reference.partition("@")[0]
        quoted[i] = f"{original[i][:start]}{quote}{reference}{quote}{original[i][end:]}"
        closing[i] = start + len(reference) + 1


def _quoted_scalar_mismatch_cases(
    chart: str,
    fields: dict[str, tuple[int, re.Match[str]]],
    images: list[int],
    quoted: list[str],
    closing: dict[int, int],
    quote: str,
    other: str,
    malformed: str,
) -> list[Case]:
    """Build mismatched closing quote cases for fields and the first image."""
    cases = []
    for i in (*(index for index, _ in fields.values()), images[0]):
        mismatch = quoted.copy()
        end = closing[i]
        mismatch[i] = mismatch[i][:end] + other + mismatch[i][end + 1 :]
        cases.append(
            case(
                f"mismatched {quote} at line {i + 1}",
                {chart: "".join(mismatch)},
                1,
                f"{chart}:{i + 1}: {malformed}",
            )
        )
    return cases


def _quoted_scalar_unmarked_cases(
    chart: str,
    fields: dict[str, tuple[int, re.Match[str]]],
    images: list[int],
    quoted: list[str],
    quote: str,
    missing: str,
) -> list[Case]:
    """Build marker-removal cases for a quoted appVersion and image."""
    i, _ = fields["appVersion"]
    unmarked = quoted.copy()
    unmarked[i] = unmarked[i].replace(f"# {SINGLE}", "", 1)
    cases = [
        case(
            f"unmarked appVersion quoted with {quote}",
            {chart: "".join(unmarked)},
            1,
            f"{chart}:{i + 1}: {missing}",
        )
    ]
    image = quoted[images[0 if quote == "'" else 1]].lstrip()
    # Trailing blank lines are trimmed, so the image line number comes from
    # the built prefix, not from the length of the quoted chart.
    prefix = "".join(quoted).rstrip() + "\n"
    image_line = prefix.count("\n") + 1
    cases.append(
        case(
            f"unmarked image quoted with {quote}",
            {chart: prefix + image},
            1,
            f"{chart}:{image_line}: {missing}",
        )
    )
    return cases


def quoted_scalar_cases(files: dict[str, str], chart: str, version: str) -> list[Case]:
    """Quote the real Chart.yaml fields and Artifact Hub image references."""
    original = files[chart].splitlines(keepends=True)
    fields = {key: chart_field(original, key) for key in ("version", "appVersion")}
    images = [
        i for i, line in enumerate(original) if line.lstrip().startswith("image:")
    ]
    if len(images) < 2:
        raise ValueError(f"{chart}: expected both Artifact Hub image references")
    malformed = "expected a chart version, image tag or release badge"
    missing = "release version field without a release-please marker"
    cases = []
    for quote, other in (("'", '"'), ('"', "'")):
        quoted, closing = _quote_chart_fields(original, fields, version, quote)
        _quote_chart_images(original, chart, images, quote, quoted, closing)
        cases.append(
            case(
                f"marked scalars quoted with {quote}",
                {chart: "".join(quoted)},
                0,
                f"release {version},",
            )
        )
        cases.extend(
            _quoted_scalar_mismatch_cases(
                chart, fields, images, quoted, closing, quote, other, malformed
            )
        )
        cases.extend(
            _quoted_scalar_unmarked_cases(chart, fields, images, quoted, quote, missing)
        )
    return cases


def _predecessor_history_cases(
    changelog: str, version: str, previous: str, base: str
) -> list[Case]:
    """Build dated and linked predecessor history cases."""
    date = "2026-01-01"
    compare = f"{base}/compare/v0.0.0...v{previous}"
    tag = f"{base}/releases/tag/v{previous}"
    cases = []
    for label, predecessor, heading, status in (
        ("bare historic first release", previous, f"{previous} ({date})", 0),
        (
            "tag-linked historic first release",
            previous,
            f"[{previous}]({tag}) ({date})",
            1,
        ),
        ("invalid predecessor version", "00.1.0", f"00.1.0 ({date})", 1),
        ("malformed bare predecessor date", previous, f"{previous} (2026-1-01)", 1),
        (
            "malformed linked predecessor date",
            previous,
            f"[{previous}]({compare}) (2026-01)",
            1,
        ),
        (
            "predecessor compare ends at the wrong version",
            previous,
            f"[{previous}]({base}/compare/v0.0.0...v9.9.9) ({date})",
            1,
        ),
        (
            "predecessor compare has a malformed target",
            previous,
            f"[{previous}]({base}/compare/v0.0.0...not-a-tag) ({date})",
            1,
        ),
        (
            "dated compare-linked predecessor",
            previous,
            f"[{previous}]({compare}) ({date})",
            0,
        ),
    ):
        first = f"[{version}]({base}/compare/v{predecessor}...v{version}) ({date})"
        history = f"## {first}\n\nRelease notes.\n   ## {heading}\n"
        expected = (
            f"{changelog}:4: expected ## [P](...) or ## P (YYYY-MM-DD) "
            "for the previous release"
            if status
            else f"release {version},"
        )
        cases.append(case(label, {changelog: history}, status, expected))
    return cases


def predecessor_cases(changelog: str, version: str, base: str) -> list[Case]:
    """Check predecessor syntax at its own line without relying on older history."""
    previous = "0.1.0" if version != "0.1.0" else "0.0.1"
    date = "2026-01-01"
    cases = [
        case(
            "first release links to its tag",
            {changelog: f"## [{version}]({base}/releases/tag/v{version}) ({date})\n"},
            1,
            f"{changelog}:1: expected ## {version} (YYYY-MM-DD)",
        ),
        *_predecessor_history_cases(changelog, version, previous, base),
    ]
    return cases


def changelog_cases(
    history: str, changelog: str, version: str, previous: str, base: str
) -> list[Case]:
    """Plant release link and CommonMark heading mutations from real changelog text."""
    cases = [
        case(
            "first release without a predecessor",
            {changelog: f"## {version} (2026-01-01)\n"},
            0,
            f"release {version},",
        ),
        case(
            "first release without a date",
            {changelog: f"## {version}\n"},
            1,
            f"{changelog}:1: expected ## {version} (YYYY-MM-DD)",
        ),
        *changelog_indent_cases(history, changelog, version, previous, base),
    ]
    if previous:
        first = f"{base}/compare/v{previous}...v{version}"
        second_number, second = changelog_headings(history, changelog)[1]
        without_version = history.splitlines(keepends=True)
        without_version[second_number - 1] = without_version[second_number - 1].replace(
            second, "Unreleased", 1
        )
        cases.extend(
            changelog_link_cases(history, changelog, version, previous, base, first)
        )
        cases.append(
            case(
                "second changelog heading without a version",
                {changelog: "".join(without_version)},
                1,
                "expected ## [P](...) or ## P (YYYY-MM-DD)",
            )
        )
    return cases


def _different_base_changelog(
    history: str, second_number: int, second: str, previous: str, base: str
) -> str:
    """Return changelog text with the predecessor compare base malformed."""
    different_base = history.splitlines(keepends=True)
    i = second_number - 1
    if BARE_HEADING.fullmatch(second):
        # Give a bare historic release a valid comparison on the current base
        # so that changing only the base actually exercises the base check.
        date = second[len(previous) :]
        linked = f"[{previous}]({base}/compare/v0.0.0...v{previous}){date}"
        different_base[i] = different_base[i].replace(second, linked, 1)
    different_base[i] = different_base[i].replace(
        f"({base}/compare/", f"({base}//compare/", 1
    )
    return "".join(different_base)


def _wrong_changelog_link_cases(
    history: str,
    changelog: str,
    version: str,
    previous: str,
    base: str,
    first: str,
    first_number: int,
    wrong: str,
) -> list[Case]:
    """Build changelog cases with a wrong release or compare source."""
    return [
        case(
            "changelog link to the wrong release",
            {
                changelog: replace_line(
                    history,
                    first_number,
                    first,
                    f"{base}/compare/v{previous}...v{wrong}",
                )
            },
            1,
            "expected ## [",
        ),
        case(
            "changelog link from the wrong release",
            {
                changelog: replace_line(
                    history,
                    first_number,
                    first,
                    f"{base}/compare/v{wrong}...v{version}",
                )
            },
            1,
            "compare link from",
        ),
    ]


def changelog_link_cases(
    history: str, changelog: str, version: str, previous: str, base: str, first: str
) -> list[Case]:
    """Cover malformed and mismatched release-please compare links."""
    (first_number, _), (second_number, second) = changelog_headings(history, changelog)[
        :2
    ]
    wrong = wrong_version(version, previous)
    return [
        *_wrong_changelog_link_cases(
            history, changelog, version, previous, base, first, first_number, wrong
        ),
        case(
            "changelog link base differs",
            {
                changelog: _different_base_changelog(
                    history, second_number, second, previous, base
                )
            },
            1,
            "compare link base",
        ),
        case(
            "changelog heading truncated",
            {
                changelog: replace_line(
                    history, first_number, first, f"{base}/compare/v{previous}"
                )
            },
            1,
            "expected ## [",
        ),
    ]


def changelog_indent_cases(
    history: str, changelog: str, version: str, previous: str, base: str
) -> list[Case]:
    """Cover CommonMark's three-space heading indentation boundary."""
    headings = changelog_headings(history, changelog)
    first_number = headings[0][0]
    first_line = history.splitlines()[first_number - 1]
    prefix = HEADING.match(first_line)[0]
    hidden_first = f"{changelog}:1: no level-two heading"
    if previous:
        number, heading = headings[1]
        if len(headings) == 2:
            if BARE_HEADING.fullmatch(heading):
                problem = f"{previous} != {version}"
            else:
                problem = f"expected ## {version} (YYYY-MM-DD)"
        elif HEADING_LINK.match(heading):
            problem = f"{previous} != {version}"
        else:
            problem = f"expected heading starting with ## [{version}]("
        hidden_first = f"{changelog}:{number}: {problem}"
    other = wrong_version(version, previous)
    return [
        case(
            "indented first changelog heading",
            {
                changelog: f"   ## [{other}]({base}/compare/v{version}...v{other}) (2026-01-01)\n{history}"
            },
            1,
            f"{other} != {version}",
        ),
        case(
            "real first heading indented three spaces",
            {changelog: replace_line(history, first_number, prefix, "   ## ")},
            0,
            f"release {version},",
        ),
        case(
            "real first heading indented four spaces",
            {changelog: replace_line(history, first_number, prefix, "    ## ")},
            1,
            hidden_first,
        ),
    ]


def extra_file_cases(
    files: dict[str, str], chart: str, badge: str, version: str
) -> list[Case]:
    """Cover release-please string extra-file updater selection."""
    mixed = string_config(files[CONFIG], badge)
    converted = string_config(mixed, chart)
    before = json.loads(mixed)["packages"]["."]["extra-files"]
    after = json.loads(converted)["packages"]["."]["extra-files"]
    expected = before.copy()
    expected[expected.index({"type": "generic", "path": chart})] = chart
    if badge not in before or after != expected:
        raise ValueError(
            "string_config must preserve existing entries and replace the chart object"
        )
    return [
        case(
            "README as a string extra file",
            {CONFIG: mixed},
            0,
            f"release {version},",
        ),
        case(
            "Chart.yaml as a string extra file with an existing README string",
            {CONFIG: converted},
            2,
            "YAML updater",
        ),
    ]


def string_config(text: str, path: str) -> str:
    """Replace one generic updater object with its release-please string shorthand."""
    config = json.loads(text)
    extra = config["packages"]["."]["extra-files"]
    config["packages"]["."]["extra-files"] = [
        path if isinstance(item, dict) and item.get("path") == path else item
        for item in extra
    ]
    return json.dumps(config)


def self_test(root: Path) -> tuple[int, str]:
    """Replay each planted case in an isolated copy and report every mismatch."""
    version = release_version(root)
    names, changelog = release_files(root)
    files = {name: read(root, name) for name in (MANIFEST, CONFIG, *names, changelog)}
    try:
        cases = planted_cases(files, names, changelog, version)
    except (StopIteration, ValueError) as exc:
        return 1, f"self-test: real release fixture lacks an expected value: {exc}"
    if len(cases) > MAX_CASES:
        return 1, f"self-test exceeds {MAX_CASES} cases"
    failures = []
    with TemporaryDirectory() as tmp:
        for index, (label, changes, expected, substring, arguments) in enumerate(cases):
            fixture = Path(tmp) / str(index)
            for name, content in (files | changes).items():
                path = fixture / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text(content, encoding="utf-8")
            stdout = io.StringIO()
            stderr = io.StringIO()
            with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
                status = run_check(
                    parse_arguments(["--root", str(fixture), *arguments])
                )
            output = stdout.getvalue() if expected == 0 else stderr.getvalue()
            if status != expected or substring not in output:
                failures.append(
                    f"{label.strip()} (expected {expected}, {substring!r}): got {status}, {output}"
                )
    if failures:
        return 1, "\n".join(failures)
    return 0, f"self-test ok {len(cases)} cases"
