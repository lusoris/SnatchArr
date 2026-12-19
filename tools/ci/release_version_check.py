# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
"""Compare release-please's marked versions and first changelog entry to its manifest.

Exit 0 = versions agree, 1 = release refused, 2 = unreadable or malformed input.
"""

from __future__ import annotations

import argparse
import importlib.util
import json
import re
import sys
from collections.abc import Iterator
from pathlib import Path
from tempfile import TemporaryDirectory

MANIFEST = ".release-please-manifest.json"
CONFIG = "release-please-config.json"
MAX_BYTES = 4 * 1024 * 1024
MAX_LINES = 50_000
MAX_FILES = 64
MAX_CASES = 56
CORE = r"[0-9]+\.[0-9]+\.[0-9]+"
RELEASE_SUFFIX = r"(?:-[0-9A-Za-z.-]+)?"
VERSION = re.compile(rf"(?<!\w)v?({CORE}(?:[-+][0-9A-Za-z.+-]+)?)(?!\w|\.[0-9])")
# Match plain or quoted chart scalars. The optional image digest stays opaque
# and, for a quoted image, must be inside the same quotes as the tag.
VALUE_LINE = re.compile(
    rf"(?:(?:version|appVersion):[ \t]+(?P<field_quote>['\"]?){CORE}{RELEASE_SUFFIX}(?P=field_quote)"
    rf"|image:[ \t]+(?P<image_quote>['\"]?)[^\s@'\"]+:{CORE}{RELEASE_SUFFIX}"
    rf"(?:@[^\s'\"]+)?(?P=image_quote))(?=$|[ \t]+#)"
    rf"|\[!\[Release\]\(\S*?[?&]message=v{CORE}{RELEASE_SUFFIX}(?=[&)])"
)
FENCE_OPEN = re.compile(r"^ {0,3}(`{3,}|~{3,})(.*)$")
FENCE_CLOSE = re.compile(r"^ {0,3}(`{3,}|~{3,})[ \t]*$")
HEADING = re.compile(r"^ {0,3}##(?:[ \t]+|(?=\r?$))", re.MULTILINE)
HEADING_LINK = re.compile(r"^\[([^\]]+)\]\(([^)]*)\)")
COMPARE_LINK = re.compile(
    rf"^(.+)/compare/v({CORE}{RELEASE_SUFFIX})\.\.\.v({CORE}{RELEASE_SUFFIX})$"
)
RELEASE_NUMBER = re.compile(r"(?:0|[1-9][0-9]*)(?:\.(?:0|[1-9][0-9]*)){2}")
HEADING_DATE = r"[0-9]{4}-[0-9]{2}-[0-9]{2}"
DATED_SUFFIX = re.compile(rf" \({HEADING_DATE}\)")
BARE_HEADING = re.compile(rf"({CORE}{RELEASE_SUFFIX}){DATED_SUFFIX.pattern}")
BLOCK_METADATA = re.compile(r"artifacthub\.io/images: \||- name: \S+")
SINGLE = "x-release-please-version"
START = "x-release-please-start-version"
END = "x-release-please-end"


def read(root: Path, name: str) -> str:
    """Read one bounded UTF-8 input within the release root."""
    path = root / name
    if not path.resolve().is_relative_to(root.resolve()) or not path.is_file():
        raise ValueError(f"{name}:1: expected a regular file inside the release root")
    with path.open("rb") as stream:
        raw = stream.read(MAX_BYTES + 1)
    if len(raw) > MAX_BYTES:
        raise ValueError(f"{name}:1: exceeds {MAX_BYTES} bytes")
    try:
        return raw.decode("utf-8")
    except UnicodeDecodeError as exc:
        raise ValueError(f"{name}:1: {exc}") from exc


def unique_keys(pairs: list[tuple[str, object]]) -> dict[str, object]:
    """Reject repeated JSON keys at every nesting level."""
    result = dict(pairs)
    if len(result) != len(pairs):
        raise ValueError("duplicate key")
    return result


def load_object(root: Path, name: str) -> dict:
    """Load a JSON object and identify input errors by file."""
    raw = read(root, name)
    try:
        obj = json.loads(raw, object_pairs_hook=unique_keys)
    except (ValueError, RecursionError) as exc:
        raise ValueError(f"{name}:{getattr(exc, 'lineno', 1)}: {exc}") from exc
    if not isinstance(obj, dict):
        raise TypeError(f"{name}:1: expected a JSON object")
    return obj


def valid_release_version(value: str) -> bool:
    """Accept canonical release versions and validate each prerelease identifier."""
    core, sep, pre = value.partition("-")
    if not RELEASE_NUMBER.fullmatch(core):
        return False
    if not sep:
        return True
    for ident in pre.split("."):
        if not ident or not ident.isascii():
            return False
        if not all(c.isalnum() or c == "-" for c in ident):
            return False
        if ident.isdigit() and len(ident) > 1 and ident.startswith("0"):
            return False
    return True


def release_version(root: Path) -> str:
    """Require one release version for the root package, including prereleases."""
    obj = load_object(root, MANIFEST)
    version = obj.get(".")
    if (
        obj.keys() != {"."}
        or not isinstance(version, str)
        or not valid_release_version(version)
    ):
        raise ValueError(
            f"{MANIFEST}:1: expected exactly one '.' key with a major.minor.patch version"
        )
    return version


def relative_name(value: object) -> str:
    """Accept repository-relative input names from release-please configuration."""
    if (
        not isinstance(value, str)
        or not value
        or Path(value).is_absolute()
        or ".." in Path(value).parts
    ):
        raise ValueError(f"{CONFIG}:1: expected a repository-relative file path")
    return value


def release_files(root: Path) -> tuple[list[str], str]:
    """Read the root package's generic updater paths and changelog path."""
    packages = load_object(root, CONFIG).get("packages")
    if not isinstance(packages, dict) or not isinstance(packages.get("."), dict):
        raise TypeError(f"{CONFIG}:1: expected configuration for package '.'")
    package = packages["."]
    extra = package.get("extra-files")
    if not isinstance(extra, list) or not 1 <= len(extra) <= MAX_FILES:
        raise ValueError(f"{CONFIG}:1: expected 1..{MAX_FILES} extra-files")
    names = []
    for entry in extra:
        if isinstance(entry, str):
            names.append(string_extra_file(entry))
        elif (
            not isinstance(entry, dict)
            or entry.keys() != {"type", "path"}
            or entry["type"] != "generic"
        ):
            raise ValueError(f"{CONFIG}:1: expected a generic updater with a path")
        else:
            names.append(relative_name(entry["path"]))
    return names, relative_name(package.get("changelog-path", "CHANGELOG.md"))


def string_extra_file(entry: str) -> str:
    """Accept Generic-only string paths and reject composite updater suffixes."""
    path = relative_name(entry)
    formats = {
        ".json": "JSON",
        ".yaml": "YAML",
        ".yml": "YAML",
        ".toml": "TOML",
        ".xml": "XML",
    }
    suffix = next((item for item in formats if path.endswith(item)), "")
    if suffix:
        raise ValueError(
            f"{CONFIG}:1: {path}: a string path ending {suffix} also runs the "
            f"{formats[suffix]} updater in addition to Generic; use explicit "
            '{"type": "generic", "path": ...}'
        )
    return path


def lines(text: str, name: str) -> list[str]:
    """Reject oversized files instead of silently ignoring trailing markers."""
    result = text.splitlines()
    if len(result) > MAX_LINES:
        raise ValueError(f"{name}:1: exceeds {MAX_LINES} lines")
    return result


def marker(line: str) -> str:
    """Recognize the two inline comment forms and the two block delimiters."""
    if "x-release-please-" not in line:
        return ""
    text = line.strip()
    if text == f"# {START}":
        return START
    if text == f"# {END}":
        return END
    if text.count("x-release-please-") == 1 and text.endswith(
        (f"# {SINGLE}", f"<!-- {SINGLE} -->")
    ):
        return SINGLE
    return "invalid"


def skippable_block_line(line: str) -> bool:
    """Allow blank lines and unversioned standalone comments inside a block."""
    text = line.strip()
    return (not text or text.startswith("#")) and not VERSION.search(line)


def check_block(
    numbered: Iterator[tuple[int, str]],
    name: str,
    start: int,
    version: str,
    findings: list[str],
) -> int:
    """Consume the current block from the bounded file iterator, through its end."""
    count = 0
    for number, line in numbered:
        kind = marker(line)
        where = f"{name}:{number}"
        if kind == END:
            if not count:
                findings.append(f"{name}:{start}: block contains no version")
            return count
        if kind in (START, "invalid"):
            problem = (
                "nested version block" if kind == START else "invalid release marker"
            )
            findings.append(f"{where}: {problem}")
        elif kind or not skippable_block_line(line):
            count += compare_line(line, where, version, findings)
    findings.append(f"{name}:{start}: unterminated version block")
    return count


def check_marked(text: str, name: str, version: str, findings: list[str]) -> int:
    """Compare every version on inline-marked lines and within paired blocks."""
    count = 0
    rows = lines(text, name)
    root_indent = min(
        (
            len(line) - len(line.lstrip(" "))
            for line in rows
            if re.match(r"^ *[A-Za-z_][A-Za-z0-9_.-]*:", line)
        ),
        default=0,
    )
    numbered = enumerate(rows, 1)
    for number, line in numbered:
        kind = marker(line)
        where = f"{name}:{number}"
        if kind == START:
            count += check_block(numbered, name, number, version, findings)
        elif kind == SINGLE:
            count += compare_line(line, where, version, findings)
        elif kind:
            findings.append(f"{where}: invalid or unmatched release marker")
        elif unmarked_value(line, root_indent):
            findings.append(
                f"{where}: release version field without a release-please marker"
            )
    if not count:
        findings.append(f"{name}:1: no marked line with a version")
    return count


def unmarked_value(line: str, root_indent: int) -> bool:
    """Identify an unmarked release field at the root mapping indentation."""
    text = line.strip()
    if not VALUE_LINE.match(text):
        return False
    indent = len(line) - len(line.lstrip(" "))
    return not (indent > root_indent and text.startswith(("version:", "appVersion:")))


def compare_line(line: str, where: str, version: str, findings: list[str]) -> int:
    """Compare all version tokens, allowing the chart block's unversioned metadata."""
    found = VERSION.findall(line)
    text = line.strip()
    if not (VALUE_LINE.match(text) or BLOCK_METADATA.fullmatch(text)):
        findings.append(
            f"{where}: expected a chart version, image tag or release badge"
        )
    findings.extend(
        f"{where}: {item} != {version}" for item in found if item != version
    )
    return int(bool(found))


def check_changelog(text: str, name: str, version: str) -> list[str]:
    """Check a bare first release or a release linked to its predecessor."""
    headings = changelog_headings(text, name)
    if not headings:
        return [f"{name}:1: no level-two heading"]
    number, first = headings[0]
    if len(headings) == 1:
        bare = BARE_HEADING.fullmatch(first)
        if not bare or not valid_release_version(bare[1]):
            return [f"{name}:{number}: expected ## {version} (YYYY-MM-DD)"]
        if bare[1] != version:
            return [f"{name}:{number}: {bare[1]} != {version}"]
        return []
    link = HEADING_LINK.match(first)
    if not link:
        return [f"{name}:{number}: expected heading starting with ## [{version}]("]
    if link[1] != version:
        return [f"{name}:{number}: {link[1]} != {version}"]
    previous_number, previous_heading = headings[1]
    previous = heading_version(previous_heading)
    if not previous:
        return [
            (
                f"{name}:{previous_number}: expected ## [P](...) or ## P (YYYY-MM-DD) "
                "for the previous release"
            )
        ]
    return compare_changelog_link(
        number, first, previous_heading, version, previous, name
    )


def fence_open(line: str) -> str:
    """Return the opening fence run, or an empty string if the line is not one."""
    match = FENCE_OPEN.match(line)
    if not match:
        return ""
    run, info = match.groups()
    if run[0] == "`" and "`" in info:
        return ""
    return run


def fence_closes(line: str, opener: str) -> bool:
    """Return whether line closes a fence opened with the given run."""
    match = FENCE_CLOSE.match(line)
    return bool(match and match[1][0] == opener[0] and len(match[1]) >= len(opener))


def changelog_headings(text: str, name: str) -> list[tuple[int, str]]:
    """Return CommonMark level-two ATX headings outside fenced code."""
    result: list[tuple[int, str]] = []
    opener = ""
    for number, line in enumerate(lines(text, name), 1):
        if opener:
            if fence_closes(line, opener):
                opener = ""
            continue
        opener = fence_open(line)
        if opener:
            continue
        if match := HEADING.match(line):
            result.append((number, line[match.end() :].rstrip()))
    return result


def heading_version(text: str) -> str:
    """Validate a dated predecessor heading and return its release number."""
    bare = BARE_HEADING.fullmatch(text)
    if bare:
        return bare[1] if valid_release_version(bare[1]) else ""
    link = HEADING_LINK.match(text)
    if not link or not DATED_SUFFIX.fullmatch(text, link.end()):
        return ""
    label, target = link.groups()
    if not valid_release_version(label) or re.search(r"\s", target):
        return ""
    compare = COMPARE_LINK.fullmatch(target)
    if compare and compare[3] == label and valid_release_version(compare[2]):
        return label
    return ""


def compare_changelog_link(
    number: int, first: str, second: str, version: str, previous: str, name: str
) -> list[str]:
    """Compare the first changelog link with the preceding release's link base."""
    link = HEADING_LINK.match(first)
    second_link = HEADING_LINK.match(second)
    first_parts = COMPARE_LINK.match(link[2]) if link else None
    if not first_parts or first_parts[3] != version:
        return [f"{name}:{number}: {expected_message('<base>', previous, version)}"]
    if first_parts[2] != previous:
        return [f"{name}:{number}: compare link from v{first_parts[2]} != v{previous}"]
    if not matches_expected_heading(first, first_parts[1], previous, version):
        return [
            f"{name}:{number}: {expected_message(first_parts[1], previous, version)}"
        ]
    if second_link and "/compare/" in second_link[2]:
        second_base = second_link[2].split("/compare/", 1)[0]
        if first_parts[1] != second_base:
            return [
                f"{name}:{number}: compare link base {first_parts[1]} != {second_base}"
            ]
    return []


def expected_heading(base: str, previous: str, version: str) -> str:
    """Build the exact release-please changelog heading grammar."""
    return f"[{version}]({base}/compare/v{previous}...v{version}) (YYYY-MM-DD)"


def matches_expected_heading(
    first: str, base: str, previous: str, version: str
) -> bool:
    """Match the exact release heading grammar while allowing a calendar date."""
    link = f"{base}/compare/v{previous}...v{version}"
    pattern = rf"\[{re.escape(version)}\]\({re.escape(link)}\){DATED_SUFFIX.pattern}"
    return re.fullmatch(pattern, first) is not None


def expected_message(base: str, previous: str, version: str) -> str:
    """Describe the exact heading expected for the manifest release version."""
    return f"expected ## {expected_heading(base, previous, version)}"


def evaluate(root: Path, tag_version: str | None = None) -> tuple[int, str]:
    """Return the CLI status and diagnostics for a release tree."""
    try:
        version = release_version(root)
        names, changelog = release_files(root)
        findings: list[str] = []
        if tag_version is not None and version != tag_version:
            findings.append(f"{MANIFEST}:1: manifest {version} != tag {tag_version}")
        counts = []
        for name in names:
            count = check_marked(read(root, name), name, version, findings)
            counts.append(f"{name}={count}")
        findings.extend(check_changelog(read(root, changelog), changelog, version))
    except (OSError, TypeError, ValueError) as exc:
        return 2, str(exc)
    if findings:
        return 1, "\n".join(findings)
    counts.append(f"{changelog}=1")
    return 0, f"release {version}, checked lines: {', '.join(counts)}"


SELF_TEST_MODULE = "release_version_selftest"


def write_fixture(root: Path, files: dict[str, str]) -> None:
    """Write a bounded release input copy for the planted self-test."""
    for name, content in files.items():
        path = root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(content, encoding="utf-8")


def badge_mutation_failure(
    copy: Path, files: dict[str, str], badge: str, version: str
) -> str:
    """Check three negative cases against the badge's original query layout."""
    original = files[badge]
    old = "0.0.0" if version != "0.0.0" else "0.0.1"
    needle = f"message=v{version}"
    line = original.partition(needle)[0].count("\n") + 1
    cases = (
        ("stale", f"message=v{old}", f"{badge}:{line}: {old} != {version}"),
        (
            "malformed",
            f"message=unknown&other=v{version}",
            "expected a chart version, image tag or release badge",
        ),
        ("two versions", f"{needle}&old=v{old}", f"{old} != {version}"),
    )
    for label, replacement, expected in cases:
        write_fixture(copy, files | {badge: original.replace(needle, replacement, 1)})
        rejected, diagnostic = evaluate(copy)
        if rejected != 1 or expected not in diagnostic:
            return f"self-test: {label} badge mutation missed: {diagnostic}"
    return ""


def badge_self_test(root: Path, module: object) -> tuple[int, str]:
    """Replay the existing cases and a stale value for accepted badge layouts."""
    status, message = evaluate(root)
    if status:
        return status, message
    version = release_version(root)
    names, changelog = release_files(root)
    files = {name: read(root, name) for name in (MANIFEST, CONFIG, *names, changelog)}
    badge = next(
        (
            name
            for name in names
            if re.search(rf"[?&]message=v{re.escape(version)}(?=[&)])", files[name])
        ),
        None,
    )
    if badge is None:
        return module.self_test(root)
    original = files[badge]
    canonical = re.sub(
        rf"\?message=v{re.escape(version)}(?=[&)])",
        f"?label=release&message=v{version}",
        original,
        count=1,
    )
    canonical = re.sub(
        rf"(&message=v{re.escape(version)})(?=\))",
        r"\1&color=blue",
        canonical,
        count=1,
    )
    if canonical == original:
        return module.self_test(root)
    with TemporaryDirectory() as tmp:
        copy = Path(tmp)
        if failure := badge_mutation_failure(copy, files, badge, version):
            return 1, failure
        write_fixture(copy, files | {badge: canonical})
        result, details = module.self_test(copy)
        return result, details if result else f"{details}, 3 badge mutations"


def run_self_test(root: Path) -> tuple[int, str]:
    """Load the sibling self-test module and run its planted cases."""
    sys.modules.setdefault("release_version_check", sys.modules[__name__])
    path = Path(__file__).with_name(f"{SELF_TEST_MODULE}.py")
    spec = importlib.util.spec_from_file_location(SELF_TEST_MODULE, path)
    if not path.is_file() or spec is None or spec.loader is None:
        raise ValueError(f"cannot load self-test cases from {path}")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return badge_self_test(root, module)


def parse_arguments(argv: list[str] | None) -> argparse.Namespace:
    """Parse release-version checker command-line options."""
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--root", type=Path, default=Path("."), help="repository root")
    parser.add_argument(
        "--self-test", action="store_true", help="run the planted cases"
    )
    parser.add_argument(
        "--tag-version", help="require this tag version to match the manifest"
    )
    return parser.parse_args(argv)


def run_check(args: argparse.Namespace) -> int:
    """Evaluate release inputs and stream diagnostics to their status channel."""
    try:
        status, message = evaluate(args.root, args.tag_version)
    except (OSError, TypeError, ValueError) as exc:
        status, message = 2, str(exc)
    print(message, file=sys.stderr if status else sys.stdout)
    return status


def main(argv: list[str] | None = None) -> int:
    """Run the release checker or its isolated planted cases."""
    args = parse_arguments(argv)
    if not args.self_test:
        return run_check(args)
    try:
        status, message = run_self_test(args.root)
    except (OSError, TypeError, ValueError) as exc:
        status, message = 2, str(exc)
    print(message, file=sys.stderr if status else sys.stdout)
    return status


if __name__ == "__main__":
    sys.exit(main())
