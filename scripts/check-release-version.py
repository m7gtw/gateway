#!/usr/bin/env python3
"""One release version everywhere: what a tag publishes is what the tree pins.

`release/next-version` is the version the pull request's release build stamps
and the one a tag must name (release.yml refuses another). This check holds
every other place that states the release to it, so a release cannot be cut
with the repository still pointing at an older one (0.1.1 to 0.1.4 were: the
hosted-platform templates kept deploying 0.1.0).

Default mode, in the pull request's CI and in the tag's version step:

  declared    the npx package, the executable's default, the OpenAPI
              document's info.version and the chart's version and appVersion
              equal release/next-version
  pin         every pin of a released image, chart or executable in the README,
              the docs and the deploy files (image tags, chart versions,
              Terraform defaults, the example version) names it too

`--recorded`, in the daily run on main: once the tag v<next-version> exists,
RELEASED.md has its section and its release post is published, so the
release's record (steps 11 to 14 of skills/release/SKILL.md) is never left
undone.

Standard library only.
"""

from pathlib import Path
import json
import re
import subprocess
import sys

ROOT = Path(__file__).resolve().parent.parent
NEXT = "release/next-version"
SEMVER = r"\d+\.\d+\.\d+(?:-rc\.\d+)?"

# The files that state the development version (the Go test
# TestDevelopmentVersionMatchesTheNPXPackage holds them equal to each other).
DECLARED = [
    ("deploy/npx/package.json", None),
    ("cmd/gateway/command.go", re.compile(r'^\s*version\s*=\s*"(' + SEMVER + r')"', re.M)),
    ("api/openapi.yaml", re.compile(r"^  version: (" + SEMVER + r")$", re.M)),
    ("deploy/helm/gateway/Chart.yaml", re.compile(r"^version: (" + SEMVER + r")$", re.M)),
    ("deploy/helm/gateway/Chart.yaml", re.compile(r"^appVersion: (" + SEMVER + r")$", re.M)),
]

# Where a released version is pinned for a reader or a deploy to use.
PIN_FILES = ["README.md", "docs/*.md", "deploy/*", ".do/*"]  # git pathspec: * also crosses /
PIN_PATTERNS = [
    re.compile(r"ghcr\.io/m7gtw/gateway:(" + SEMVER + r")\b"),
    re.compile(r"charts/gateway`? (?:--version )?(" + SEMVER + r")\b"),
    re.compile(r"git checkout v(" + SEMVER + r")\b"),
    re.compile(r"\bVERSION=(" + SEMVER + r")\b"),
    re.compile(r"`(?:gateway_version|image_tag|chart_version)` \| `(" + SEMVER + r")`"),
    re.compile(r'"product":"m7gtw","version":"(' + SEMVER + r')"'),
    re.compile(r"^\s*tag: (" + SEMVER + r")$", re.M),
]
# A Terraform variable whose default is the released version.
TF_VARIABLE = re.compile(r'variable "(?:gateway_version|image_tag|chart_version)" \{[^}]*?default\s*=\s*"(' + SEMVER + r')"', re.S)
# Files that name versions on purpose: the per-release record and history.
SKIP = ("CHANGELOG.md", "RELEASED.md", "release/notes/", "docs-site/", "site/")


def next_version(root):
    path = root / NEXT
    if not path.is_file():
        raise SystemExit(f"{NEXT} is missing")
    version = path.read_text(encoding="utf-8").strip()
    if not re.fullmatch(SEMVER, version):
        raise SystemExit(f"{NEXT} holds {version!r}, not a version")
    return version


def tracked(root, patterns):
    out = subprocess.run(["git", "ls-files", "-z", "--", *patterns], cwd=root,
                         capture_output=True, check=True).stdout.decode()
    return sorted(p for p in out.split("\0") if p and not p.startswith(SKIP))


def declared_problems(root, version):
    problems = []
    for path, pattern in DECLARED:
        file = root / path
        if not file.is_file():
            problems.append(f"declared: {path} is missing")
            continue
        text = file.read_text(encoding="utf-8")
        if pattern is None:
            found = json.loads(text).get("version")
        else:
            match = pattern.search(text)
            found = match.group(1) if match else None
        if found != version:
            problems.append(f"declared: {path} states {found or 'no version'}, {NEXT} declares {version}")
    return problems


def pin_problems(root, version, files=None):
    problems = []
    for path in files if files is not None else tracked(root, PIN_FILES):
        file = root / path
        try:
            text = file.read_text(encoding="utf-8")
        except (UnicodeDecodeError, IsADirectoryError, FileNotFoundError):
            continue
        hits = [m for pattern in PIN_PATTERNS for m in pattern.finditer(text)]
        if path.endswith(".tf"):
            hits += list(TF_VARIABLE.finditer(text))
        for match in hits:
            if match.group(1) != version:
                line = text.count("\n", 0, match.start()) + 1
                problems.append(f"pin: {path}:{line} names {match.group(1)}, {NEXT} declares {version}")
    return problems


def tag_exists(root, version):
    done = subprocess.run(["git", "rev-parse", "-q", "--verify", f"refs/tags/v{version}"], cwd=root, capture_output=True)
    return done.returncode == 0


def recorded_problems(root, version):
    if not tag_exists(root, version):
        return []
    problems = []
    released = (root / "RELEASED.md").read_text(encoding="utf-8")
    if not re.search(r"^## " + re.escape(version) + r" \(", released, re.M):
        problems.append(f"recorded: v{version} is tagged but RELEASED.md has no section for {version} (skills/release/SKILL.md, step 11)")
    post = root / "site/landing/src/content/blog/en" / ("m7gtw-" + version.replace(".", "-") + ".md")
    if not post.is_file():
        problems.append(f"recorded: v{version} is tagged but its release post {post.relative_to(root)} is missing (step 12)")
    elif re.search(r"^draft: true$", post.read_text(encoding="utf-8"), re.M):
        problems.append(f"recorded: the release post of {version} is still a draft (step 12)")
    return problems


def main(argv=None, root=ROOT):
    argv = sys.argv[1:] if argv is None else argv
    if argv not in ([], ["--recorded"]):
        print("usage: scripts/check-release-version.py [--recorded]", file=sys.stderr)
        return 2
    version = next_version(root)
    if argv == ["--recorded"]:
        problems = recorded_problems(root, version)
        ok = f"release version: {version} recorded" if tag_exists(root, version) else f"release version: {version} not tagged yet"
    else:
        problems = declared_problems(root, version) + pin_problems(root, version)
        ok = f"release version: {version} declared and pinned everywhere"
    for problem in problems:
        print(problem, file=sys.stderr)
    if problems:
        print(f"release version: {len(problems)} problem(s); a release bumps every place at once (skills/release/SKILL.md, step 1)", file=sys.stderr)
        return 1
    print(ok)
    return 0


if __name__ == "__main__":
    sys.exit(main())
