#!/usr/bin/env python3
"""Merge Go coverage profiles and report statement coverage per package.

The Go tests job of CI runs with GATEWAY_GO_COVERAGE_DIR (scripts/ci/go.sh
unit --coverage DIR), so scripts/go-test-shards.py writes one profile per
`go test` invocation: one for
every package but the gateway, and one per gateway group. A group's profile
covers only that group's tests, so the gateway package is merged block by
block here: a block counts as covered when any group covered it. The report
is informational (no floor); packages whose tests need PostgreSQL show those
paths as uncovered, because that job runs without a database.

Usage: go-coverage.py PROFILE_DIR --merged FILE --markdown FILE [--json FILE]
Standard library only.
"""
import argparse
import json
import re
import sys
from pathlib import Path

BLOCK = re.compile(r"^(?P<file>.+):(?P<range>\d+\.\d+,\d+\.\d+) (?P<stmts>\d+) (?P<count>\d+)$")
MODES = ("set", "count", "atomic")


class ProfileError(Exception):
    pass


def read_profiles(paths):
    """Merged blocks {(file, range): [statements, count]} and the mode."""
    mode, blocks = None, {}
    for path in paths:
        lines = path.read_text(encoding="utf-8").splitlines()
        if not lines or not lines[0].startswith("mode: "):
            raise ProfileError(f"{path.name}: not a Go coverage profile")
        this = lines[0][len("mode: "):].strip()
        if this not in MODES or (mode and this != mode):
            raise ProfileError(f"{path.name}: mode {this!r} differs or is unknown")
        mode = this
        for number, line in enumerate(lines[1:], 2):
            if not line.strip():
                continue
            match = BLOCK.match(line)
            if not match:
                raise ProfileError(f"{path.name}:{number}: malformed block")
            key = (match["file"], match["range"])
            stmts, count = int(match["stmts"]), int(match["count"])
            if key in blocks:
                if blocks[key][0] != stmts:
                    raise ProfileError(f"{path.name}:{number}: block statements differ between profiles")
                # Set mode records 0/1; count and atomic add the runs up.
                blocks[key][1] = max(blocks[key][1], count) if mode == "set" else blocks[key][1] + count
            else:
                blocks[key] = [stmts, count]
    if mode is None:
        raise ProfileError("no coverage profile found")
    return mode, blocks


def per_package(blocks):
    packages = {}
    for (file, _), (stmts, count) in blocks.items():
        package = file.rpartition("/")[0] or file
        total = packages.setdefault(package, [0, 0])
        total[0] += stmts
        if count:
            total[1] += stmts
    return dict(sorted(packages.items()))


def percent(covered, statements):
    return 100.0 * covered / statements if statements else 0.0


def markdown(packages, profiles):
    statements = sum(s for s, _ in packages.values())
    covered = sum(c for _, c in packages.values())
    lines = ["## Go coverage per package", "",
             f"Informational, no floor. {len(packages)} packages from {profiles} profiles; "
             f"total **{percent(covered, statements):.1f}%** of {statements:,} statements. "
             "The fast gate runs without PostgreSQL, so database paths count as uncovered.", "",
             "| Package | Statements | Covered | Coverage |", "| --- | ---: | ---: | ---: |"]
    for package, (stmts, cov) in packages.items():
        lines.append(f"| `{package}` | {stmts:,} | {cov:,} | {percent(cov, stmts):.1f}% |")
    return "\n".join(lines) + "\n"


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("profiles", type=Path)
    parser.add_argument("--merged", type=Path, required=True, help="merged profile, readable by go tool cover")
    parser.add_argument("--markdown", type=Path, required=True)
    parser.add_argument("--json", type=Path)
    args = parser.parse_args(argv)
    paths = sorted(args.profiles.glob("*.out"))
    try:
        mode, blocks = read_profiles(paths)
    except (OSError, UnicodeDecodeError, ProfileError) as error:
        print(f"go coverage: {error}", file=sys.stderr)
        return 1
    with args.merged.open("w", encoding="utf-8") as out:
        out.write(f"mode: {mode}\n")
        for (file, span), (stmts, count) in sorted(blocks.items()):
            out.write(f"{file}:{span} {stmts} {count}\n")
    packages = per_package(blocks)
    args.markdown.write_text(markdown(packages, len(paths)), encoding="utf-8")
    if args.json:
        args.json.write_text(json.dumps({p: {"statements": s, "covered": c, "percent": round(percent(c, s), 2)}
                                         for p, (s, c) in packages.items()}, indent=2) + "\n", encoding="utf-8")
    statements = sum(s for s, _ in packages.values())
    covered = sum(c for _, c in packages.values())
    print(f"go coverage: {len(packages)} packages, {percent(covered, statements):.1f}% of {statements} statements")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
