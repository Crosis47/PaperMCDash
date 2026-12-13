"""Prepare a Keep a Changelog entry and matching GitHub release notes."""

import argparse
from datetime import datetime, timezone
from pathlib import Path
import re


CATEGORIES = ("Added", "Changed", "Deprecated", "Removed", "Fixed", "Security")
NUMBER = r"(?:0|[1-9][0-9]*)"
VERSION = re.compile(
    rf"({NUMBER})\.({NUMBER})\.({NUMBER})(?:-(alpha|beta|rc)(?:\.({NUMBER}))?)?"
)


def precedence(version):
    match = VERSION.fullmatch(version)
    if not match:
        raise ValueError("Use a version like 1.2.3, 1.2.3-beta or 1.2.3-rc.1, without a leading v")
    major, minor, patch, stage, number = match.groups()
    return (int(major), int(minor), int(patch),
            ("alpha", "beta", "rc", None).index(stage), int(number) if number else -1)


def collect_changes(body, changes):
    category = None
    for line in body.strip().splitlines():
        if not line.strip():
            continue
        if line.startswith("### ") and line[4:] in CATEGORIES:
            category = line[4:]
        elif category and line.startswith("- ") and line[2:].strip():
            if line not in changes[category]:
                changes[category].append(line)
        else:
            raise ValueError(f"Expected a change category or a single-line bullet: {line}")


def prepare(text, version, repository, date):
    requested = precedence(version)
    header, marker, rest = text.partition("## [Unreleased]\n")
    entries, link, references = rest.partition("[Unreleased]: ")
    if not marker or not link or not references.startswith("https://"):
        raise ValueError("Missing Unreleased heading or comparison link")
    sections = re.split(r"(?m)^## ", entries)
    changes = {category: [] for category in CATEGORIES}
    collect_changes(sections[0], changes)
    previous = None
    for section in sections[1:]:
        heading, _, body = section.partition("\n")
        match = re.fullmatch(r"\[(.+?)\] - (\d{4}-\d{2}-\d{2})", heading)
        if not match:
            raise ValueError(f"Invalid version heading: {heading}")
        old = match[1]
        old_key = precedence(old)
        if previous is None:
            previous = old
            if requested <= old_key:
                raise ValueError(f"Version must be newer than {old}")
        # A stable release includes the changes from its preview series.
        if "-" in version or requested[:3] != old_key[:3]:
            break
        collect_changes(body, changes)

    notes = "\n\n".join(
        f"### {category}\n\n" + "\n".join(bullets)
        for category, bullets in changes.items() if bullets
    )
    if not notes:
        raise ValueError("Add changes under Unreleased before cutting this version")
    base = f"https://github.com/{repository}"
    target = f"compare/v{previous}...v{version}" if previous else f"releases/tag/v{version}"
    history = "".join("## " + section for section in sections[1:])
    _, _, older_links = references.partition("\n")
    updated = (
        f"{header}{marker}\n## [{version}] - {date}\n\n{notes}\n\n{history}"
        f"[Unreleased]: {base}/compare/v{version}...HEAD\n"
        f"[{version}]: {base}/{target}\n{older_links}"
    )
    return updated, notes + "\n"


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("version")
    parser.add_argument("repository")
    args = parser.parse_args()
    output = Path("dist")
    output.mkdir(exist_ok=True)
    try:
        changelog, notes = prepare(
            Path("CHANGELOG.md").read_text(encoding="utf-8"), args.version,
            args.repository, datetime.now(timezone.utc).date(),
        )
    except ValueError as error:
        parser.error(str(error))
    (output / "CHANGELOG.md").write_text(changelog, encoding="utf-8")
    (output / "notes.md").write_text(notes, encoding="utf-8")
