#!/usr/bin/env python3
"""Which jobs a pull request runs: the areas its changed paths can affect.

The first job of .github/workflows/ci.yml runs this and the other jobs read
its outputs (docs/ci.md, "What a pull request runs"):

    ci-changes.py --base SHA [--head SHA]   a pull request: the paths that
                                            differ between the merge base
                                            and the head
    ci-changes.py --all                     a push to main or a manual run:
                                            everything

It prints one `name=value` line per output (the workflow appends them to
GITHUB_OUTPUT):

    go       true when the Go tests, the dynamic scan and the guards run
    console  true when the console's browser suite runs
    site     true when the site is built and its browser specs run
    build    true when the release build runs (the image, the executables,
             their scan and SBOMs)
    race     a JSON list for the race job's matrix: every part of the whole
             round ("1/12" ...), or ["changed"] for the packages of
             race_packages only, or [] for none
    race_packages  the import paths "changed" stands for, space separated
    fuzz     true when the fuzz targets run

A path is matched against RULES, first match wins; a path no rule names
selects everything, so a new kind of file is never skipped by accident. The
jobs that never depend on the change (static, unit, the scanners, the
secret scan, the private lists) are not listed here: they always run.

Standard library only.
"""
import argparse
import json
import posixpath
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
MODULE = "github.com/m7gtw/gateway"
AREAS = ("go", "console", "site", "build")
ALL = AREAS
# The race round in parts: twelve keep each part near ten minutes (the whole
# round measured 107 to 115 job-minutes in seven parts of 8 to 23 minutes).
RACE_PARTS = 12
# More changed packages than this run the whole round instead.
RACE_PACKAGE_LIMIT = 5
# The package every fuzz target lives in and most of the race round's time.
GATEWAY = "internal/gateway"
# Where a changed Go file names a package of the root module that the race
# job can run alone; a Go file anywhere else runs the whole round.
PACKAGE_ROOTS = ("internal/", "cmd/", "ee/", "api/", "config/")

# (glob, areas). "*" stays inside one directory, "**" crosses them.
RULES = (
    # Shared inputs: a change here can break anything.
    ("release/next-version", ALL),
    ("go.mod", ALL),
    ("go.sum", ALL),
    ("**/package-lock.json", ALL),
    ("scripts/*.lock", ALL),
    ("scripts/*.lock.json", ALL),
    (".github/readme/**", ()),
    (".github/**", ALL),
    # Guides: only the always-run checks read them.
    ("**/AGENTS.md", ()),
    ("AGENTS.md", ()),
    ("skills/**", ()),
    ("README.md", ("go",)),
    ("CODE_OF_CONDUCT.md", ()),
    ("CLA.md", ()),
    ("SECURITY.md", ()),
    ("RELEASED.md", ("go",)),
    ("CHANGELOG.md", ("go", "site")),
    ("LICENSE", ("build",)),
    # The console. Its Go package files are Go; the site's specs run against
    # the built site; the m7 engine and the layout audit serve both suites.
    ("web/*.go", ("go", "build")),
    ("web/tests/docs-site/**", ("site",)),
    ("web/playwright.docs.config.mjs", ("site",)),
    ("web/tests/browser/audited.mjs", ("console", "site")),
    ("web/tests/browser/layout-probe.mjs", ("console", "site")),
    ("web/scripts/check-browser.mjs", ("console", "site")),
    ("web/src/m7/**", ("console", "site", "build")),
    ("web/tests/**", ("console",)),
    ("web/**", ("console", "build")),
    ("design-tokens/**", ("console", "site", "build")),
    # The Go product and what its tests and its build read.
    ("internal/**", ("go", "build")),
    ("cmd/**", ("go", "build")),
    ("ee/**", ("go", "build")),
    ("extensions/**", ("go", "build")),
    ("config/**", ("go", "build")),
    ("api/**", ("go", "build", "site")),
    # The clients' own tests always run (unit); the official SDKs run against
    # a gateway in the guards.
    ("clients/**", ("go",)),
    # Documentation and the site.
    ("docs/**", ("go", "site")),
    ("docs-site/**", ("site",)),
    ("site/**", ("site",)),
    ("scripts/build-site.sh", ("site",)),
    ("scripts/build-hosted-docs.sh", ("site",)),
    # Deployment files: the dynamic scan and the packages read them.
    ("deploy/terraform/local/**", ("go", "site")),
    ("deploy/**", ("go", "build")),
    (".do/**", ("go", "build")),
    ("kustomization.yaml", ("go", "build")),
    ("Dockerfile", ("build",)),
    (".dockerignore", ("build",)),
    ("release/notes/**", ()),
    ("release/**", ("build",)),
    # The scanners' exceptions: the scanners always run.
    (".compose-exceptions.yaml", ()),
    (".gitleaks.toml", ()),
    (".semgrepignore", ()),
    (".semgrep-exceptions.yaml", ()),
    (".npm-audit-exceptions.yaml", ()),
    (".trivyignore.yaml", ()),
    (".zizmor-exceptions.yaml", ()),
    # A script's own test always runs (unit); the scripts themselves drive
    # the jobs, so any other change under scripts/ selects everything.
    ("scripts/test_*.py", ()),
    ("scripts/**", ALL),
)


def matches(glob, path):
    """A glob whose "*" stays inside one directory and whose "**" crosses them."""
    pattern = "".join(".*" if part == "**" else "[^/]*" if part == "*" else re.escape(part)
                      for part in re.split(r"(\*\*|\*)", glob))
    return re.fullmatch(pattern, path) is not None


def areas_of(path):
    for glob, areas in RULES:
        if matches(glob, path):
            return set(areas), True
    return set(ALL), False


def package_of(path, is_dir=None):
    """The directory of the root module's package a changed Go path belongs
    to, or None when the race job cannot run it alone: a file outside
    PACKAGE_ROOTS, or one whose package directory no longer exists. A file
    under testdata belongs to the package above it."""
    is_dir = is_dir or (lambda directory: (ROOT / directory).is_dir())
    if not path.startswith(PACKAGE_ROOTS):
        return None
    directory = posixpath.dirname(path)
    if "/testdata" in "/" + directory + "/":
        directory = directory.split("/testdata")[0]
    return directory if directory and is_dir(directory) else None


def editorial_only(paths):
    """Only article sources qualify. A mixed change follows its full plan."""
    return bool(paths) and all(re.fullmatch(r"site/landing/src/content/blog/en/[a-z0-9-]+\.md", path) for path in paths)


def select(paths, is_dir=None):
    """The outputs for a pull request that changed these paths."""
    areas, unknown, packages, whole_round = set(), [], set(), False
    for path in paths:
        found, known = areas_of(path)
        areas |= found
        if not known:
            unknown.append(path)
        if not known or found == set(ALL):
            # A shared input (go.mod, a workflow, a script): every package.
            whole_round = True
        elif "go" in found and path.startswith(PACKAGE_ROOTS) and not path.endswith(".go") and "/testdata/" not in path:
            # Embedded data changes the compiled behavior even with unchanged Go sources.
            whole_round = True
        elif "go" in found and (path.endswith(".go") or "/testdata/" in path):
            package = package_of(path, is_dir)
            if package is None or package == GATEWAY or package.startswith(GATEWAY + "/"):
                whole_round = True
            else:
                packages.add(package)
    if len(packages) > RACE_PACKAGE_LIMIT:
        whole_round = True
    if whole_round:
        race, race_packages = [f"{k}/{RACE_PARTS}" for k in range(1, RACE_PARTS + 1)], []
    elif packages:
        race, race_packages = ["changed"], sorted(MODULE + "/" + p for p in packages)
    else:
        race, race_packages = [], []
    outputs = {area: area in areas for area in AREAS}
    outputs.update(race=race, race_packages=race_packages, fuzz=whole_round and "go" in areas)
    return outputs, unknown


def everything():
    outputs = {area: True for area in AREAS}
    outputs.update(race=[f"{k}/{RACE_PARTS}" for k in range(1, RACE_PARTS + 1)], race_packages=[], fuzz=True)
    return outputs


def race_dependents(lines, changed):
    graph = {}
    for line in lines:
        package, *imports = line.split()
        graph[package] = set(imports)
    affected = set(changed)
    if not affected or not affected.issubset(graph):
        raise ValueError("changed packages missing from the Go race inventory")
    while True:
        users = {package for package, imports in graph.items() if imports & affected}
        if users.issubset(affected):
            return sorted(affected)
        affected.update(users)


def render(outputs):
    lines = []
    for name, value in outputs.items():
        if name == "race":
            value = json.dumps(value, separators=(",", ":"))
        elif name == "race_packages":
            value = " ".join(value)
        else:
            value = "true" if value else "false"
        lines.append(f"{name}={value}")
    return "\n".join(lines) + "\n"


def changed_paths(base, head):
    """Every path that differs between the merge base and the head; a rename
    counts as both of its names."""
    result = subprocess.run(["git", "diff", "--name-only", "--no-renames", "-z", f"{base}...{head}"],
                            cwd=ROOT, capture_output=True, text=True)
    if result.returncode:
        raise SystemExit(f"ci-changes: git diff {base}...{head} failed: {result.stderr.strip()}")
    return [path for path in result.stdout.split("\0") if path]


def delivery_plan(outputs, paths, extended):
    """Keep time-boxed fuzzing and the exhaustive browser/race matrices in the extended profile.
    A standalone technical document can still feed Go tests and generated docs.
    All regular code changes continue through the live security scanners."""
    prose = bool(paths) and outputs["site"] and all(re.fullmatch(
        r"(?:site/landing/src/content/blog/en/|docs-site/src/content/docs/(?:[^/]+/)*|docs/(?:[^/]+/)*)[A-Za-z0-9_.-]+\.md", path)
        for path in paths)
    full = extended or not paths or any(areas_of(path)[0] == set(ALL) for path in paths)
    if not extended and outputs["race"]:
        outputs["race"] = ["critical"]
        outputs["race_packages"] = []
    if not extended:
        outputs["fuzz"] = False
    static = [] if prose and not any(p.startswith("docs/") for p in paths) else ["checks"]
    if not prose and (outputs["go"] or full):
        static += ["go", "deprecated"]
    unit = []
    contracts = any(p.startswith("design-tokens/") for p in paths)
    if not prose:
        if full or outputs["go"] or not outputs["console"] or any(p.startswith(("clients/", "scripts/")) for p in paths):
            unit.append("scripts")
            contracts = True
        if full or outputs["site"]:
            unit.append("web")
        elif outputs["console"]:
            unit.append("console")
    specs = sorted({p for p in paths if p.startswith("web/tests/browser/") and p.endswith(".spec.mjs")
                    and (ROOT / p).is_file()})
    return {"prose": prose, "has_blog": any(editorial_only([p]) for p in paths), "extended": extended, "static_parts": static, "unit_parts": unit, "contracts": contracts,
            "browser_count": 12 if extended else 3, "changed_specs": specs,
            "site_specs": sorted({p for p in paths if p.startswith("web/tests/docs-site/")
                                  and p.endswith(".spec.mjs") and (ROOT / p).is_file()})}


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("--race-graph", type=Path, help="Go packages and their imports under -race")
    parser.add_argument("--packages", nargs="+", help="packages changed in the diff")
    parser.add_argument("--profile", choices=("delivery", "extended"))
    parser.add_argument("--all", action="store_true", help="select every surface (nightly, manual, or no comparable base)")
    parser.add_argument("--base", help="the pull request's base commit")
    parser.add_argument("--head", default="HEAD")
    args = parser.parse_args(argv)
    if args.race_graph or args.packages:
        if not (args.race_graph and args.packages) or args.all or args.base:
            parser.error("the race graph requires --packages alone")
        print(json.dumps({"go_unit": race_dependents(args.race_graph.read_text().splitlines(), args.packages)}))
        return 0
    if args.all == bool(args.base):
        parser.error("give --all or --base SHA")
    paths = []
    if args.all:
        outputs = everything()
        print("ci-changes: everything runs (not a pull request)", file=sys.stderr)
    else:
        paths = changed_paths(args.base, args.head)
        outputs, unknown = select(paths)
        print(f"ci-changes: {len(paths)} changed path(s)", file=sys.stderr)
        for path in unknown:
            print(f"ci-changes: {path} matches no rule of scripts/ci-changes.py: everything runs", file=sys.stderr)
    candidate = not args.all and "release/next-version" in paths
    editorial = not args.all and editorial_only(paths)
    if args.profile:
        policy = delivery_plan(outputs, paths, args.profile == "extended")
        print("policy=" + json.dumps(policy, separators=(",", ":")))
    sys.stdout.write(render(outputs))
    print("editorial=" + str(editorial).lower())
    print("candidate=" + str(candidate).lower())
    return 0


if __name__ == "__main__":
    sys.exit(main())
