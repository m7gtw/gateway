#!/usr/bin/env python3
"""Select the gate sections a change can affect.

A selection plan names only the sections the
change can break. This script decides them from the diff between the working
tree (committed, staged, unstaged and untracked files) and a base: the
merge-base of HEAD with GATEWAY_GATE_BASE, or with origin/main when that is
unset.

Every changed path is classified by RULES, the first matching rule deciding,
into areas. Each section of scripts/quality-gate-checks.sh names the areas
that select it (`section NAME AREA...`); a section runs when one of its areas
is selected. Two areas are always selected (the cheap whole-tree invariants)
and one selects everything:

- `always` belongs to every selection: the checks over the whole tree
  (personal data, names, tracked artifacts, pins) run on every change.
- `all` comes from a shared input (go.mod and go.sum, a lock file, the gate's
  own scripts, the workflows and hooks, a test-support package) or from a
  path no rule classifies: the whole fast gate runs.

Two narrowings keep a small change small. This script itself selects only
the selection map (always run) and its own tests: what a change here can
break is the selection, which those prove, not the gateway. And a Markdown
file under docs/ that the documentation site does not publish (a record: the
task details, the delivery report, this gate's own page) selects only the
always-run checks, which read every Markdown file, and the Go packages whose
tests read it; the site's build, link check and browser specs run for the
pages the site's navigation lists.

Go packages are selected by the import graph (`go list -e -json ./...`): a
changed file belongs to the nearest package directory above it, so embedded
data and testdata count, and a package is affected when it, one of its
dependencies or one of its tests' imports changed. A package whose source
names a repository path outside itself (`"../../docs/x.md"`,
`filepath.Join("..", "..", "deploy")`) is affected when that path changes;
such a test reads the file at run time, which no import shows. The console's
sources (web/ without its Go files) select the console sections and the `web`
package itself, not the packages that embed its build: they reach it only
through package web's API, which its own tests cover.

The affected packages give two lists: `go_unit`, the packages the Go round
runs (Go's test cache still skips any whose inputs did not change), and
`go_postgres`, the PostgreSQL step's packages (scripts/gateway-postgres-tests.py)
the import graph reaches. A file read alone does not select that step: its
tests start a database, and a test that only reads a document is a unit test. The full and release gates never read this plan: they run
everything, whatever the diff. A section too slow for the fast gate's budget
may run in full, release and changed (when its areas are selected) but not in
plain fast; scripts/quality-gate-checks.sh says which, beside the section.

`--check` proves the map complete and fails closed: every tracked path
matches a rule, every area a rule names selects at least one section of the
gate and every area a section names is known, every package that reads the
repository root declares what it reads, and every Go package's source selects
the Go sections. scripts/test_gate_select.py plants each gap.
"""

import argparse
import functools
import json
import os
from pathlib import Path
import posixpath
import re
import subprocess
import sys

ROOT = Path(__file__).resolve().parent.parent
MODULE = "github.com/m7gtw/gateway"
CHECKS = Path("scripts/quality-gate-checks.sh")
SUPPORT = Path("scripts/test-support-packages.txt")
# The export to the public repository: only the development repository has it.
EXPORT = MANIFEST = None
# The list of what the documentation site publishes. Without it every page
# under docs/ counts as published.
NAVIGATION = None
NAVIGATION = Path("docs-site/navigation.mjs")
POSTGRES = Path("scripts/gateway-postgres-tests.py")
BASE_ENV = "GATEWAY_GATE_BASE"

ALL = ("all",)
# The areas the sections of scripts/quality-gate-checks.sh name. `go-unit`,
# `go-postgres` and `export` are derived (from the Go plan and the export
# manifest), never named by a rule; `always` is in every selection.
AREAS = {
    "always": "whole-tree invariants: every change",
    "go": "Go source or package data: formatting, vet, static analyses, dead code",
    "go-unit": "the Go round over the affected packages",
    "go-postgres": "the PostgreSQL step over the affected packages",
    "console": "the console's sources: format, build, unit tests, browser suite",
    "docs": "the reader documentation and what renders or checks it",
    "docs-site": "the documentation site's build and link check",
    "site": "the landing pages, the blog, the site's Functions",
    "design": "the design tokens shared by the console and the site",
    "deploy": "Helm, Kustomize, Compose, Terraform, images and the offline bundle",
    "api": "the OpenAPI contract",
    "clients": "the published Python, TypeScript and Go clients",
    "security": "the security tools' inputs, rules and exceptions",
    "guides": "the contributor guides and skills",
    "release": "the change logs and the release-content baseline",
    "workflows": "the CI workflows and their security lint's exceptions",
    "tooling": "the scripts and their unit tests",
    "selection": "the selection, the evidence records and the fixers of the gate itself",
    "export": "a path the public export includes",
}
DERIVED = {"go-unit", "go-postgres", "export"}
# Areas that only private-only sections of the gate name (the public tree's
# gate has none of them); --check in the development repository proves it.
PRIVATE_ONLY_AREAS = {"export"}

# First match wins. A glob's "*" stays inside one directory, "**" crosses
# them. An empty tuple is a deliberate mapping to the always-run checks only.
RULES = (
    # Shared inputs: a change here can break anything.
    ("go.mod", ALL),
    ("go.sum", ALL),
    ("**package-lock.json", ALL),
    ("scripts/*.lock", ALL),
    ("scripts/*.lock.json", ALL),
    # The README's images: read by nothing but the README.
    (".github/readme/**", ("guides", "docs")),
    (".github/**", ALL),
    ("scripts/quality-gate.sh", ALL),
    ("scripts/quality-gate-checks.sh", ALL),
    # The selection's own script: its map is checked on every change and its
    # tests prove what a diff selects; nothing of the gateway depends on it.
    ("scripts/gate_select.py", ("selection",)),
    ("scripts/test_gate_select.py", ("selection",)),
    ("scripts/gate_records.py", ALL),
    ("scripts/go-test-shards.py", ALL),
    ("scripts/gateway-postgres-tests.py", ALL),
    # How the PostgreSQL step splits its shards and parts.
    ("scripts/gateway-postgres-times.json", ALL),
    # The public CI's file times for Go's test cache, run by the gate.
    ("scripts/normalize-mtimes.py", ALL),
    ("scripts/with-test-services.py", ALL),
    ("scripts/test_services.py", ALL),
    ("scripts/test_process.py", ALL),
    ("scripts/deny_network.py", ALL),
    ("scripts/test-support-packages.txt", ALL),
    ("deploy/validation/test-services/**", ALL),
    # Guides anywhere: the public tree's lint of them and the docs checks.
    ("**AGENTS.md", ("guides", "docs")),
    ("skills/**", ("guides",)),
    ("README.md", ("guides", "docs")),
    ("CODE_OF_CONDUCT.md", ("guides",)),
    ("CLA.md", ("guides",)),
    ("LICENSE", ("guides", "deploy")),
    # The console: web/ without its Go package files.
    ("web/*.go", ("go",)),
    # The site's browser specs and their configuration run against the built
    # site (site/dist/): the site's section, not the console's suite.
    ("web/tests/docs-site/**", ("site",)),
    ("web/playwright.docs.config.mjs", ("site",)),
    # Shared by the console and the site: the layout audit both browser
    # suites end on, the m7 engine the landing imports, and the check that
    # a suite's browsers launch.
    ("web/tests/browser/audited.mjs", ("console", "site")),
    ("web/tests/browser/layout-probe.mjs", ("console", "site")),
    ("web/src/m7/**", ("console", "site")),
    ("web/scripts/check-browser.mjs", ("console", "site")),
    ("web/**", ("console",)),
    ("design-tokens/**", ("design", "console", "site", "docs-site")),
    # Go source and package data. The console's branding defaults are also
    # an input of the design-token check.
    ("internal/config/branding.go", ("go", "design")),
    ("internal/**", ("go",)),
    ("cmd/**", ("go",)),
    ("ee/**", ("go",)),
    ("api/**", ("go", "api")),
    ("config/**", ("go", "deploy")),
    ("extensions/**", ("go",)),
    ("scripts/*.go", ("go",)),
    ("clients/**", ("clients",)),
    # Documentation, site, deployment. The design system's pages and the
    # brand images are also inputs of the design-token check.
    ("docs/design-system/**", ("docs", "design")),
    ("docs/images/brand/**", ("docs", "design")),
    # The Python client's test reads this page (test_observability_docs.py).
    ("docs/public-trace-api.md", ("docs", "clients")),
    ("docs/**", ("docs",)),
    ("docs-site/**", ("docs-site",)),
    ("site/**", ("site",)),
    ("deploy/**", ("deploy",)),
    # The DigitalOcean button reads its template from .do/ at the root.
    (".do/**", ("deploy",)),
    ("kustomization.yaml", ("deploy",)),
    ("Dockerfile", ("deploy",)),
    (".dockerignore", ("deploy",)),
    ("release/**", ("deploy", "tooling")),
    (".compose-exceptions.yaml", ("deploy", "security")),
    (".gitleaks.toml", ("security",)),
    (".semgrepignore", ("security",)),
    (".semgrep-exceptions.yaml", ("security",)),
    (".npm-audit-exceptions.yaml", ("security",)),
    (".trivyignore.yaml", ("security",)),
    (".zizmor-exceptions.yaml", ("security", "workflows")),
    ("SECURITY.md", ("guides",)),
    ("scripts/release-content-baseline.json", ("tooling", "release")),
    # The site's build, which its browser specs run on.
    ("scripts/build-site.sh", ("tooling", "site")),
    ("scripts/build-hosted-docs.sh", ("tooling", "docs-site", "site")),
    ("scripts/security*", ("security", "tooling")),
    ("scripts/test_security*", ("security", "tooling")),
    ("scripts/**", ("tooling",)),
    # Records: read by the whole-tree checks and by the Go tests that open
    # them (the read scan below), nothing else.
    ("CHANGELOG.md", ("release",)),
    ("RELEASED.md", ("release",)),
    # Marketing media and ignore rules: only the whole-tree checks read them.
    ("media/**", ()),
    (".gitignore", ()),
)

# A package whose source names the repository root ("../.." as a working
# directory) reads paths no literal shows: it declares them here, and
# --check fails on an undeclared one.
GO_CODE = ("api/", "cmd/", "config/", "ee/", "extensions/", "internal/", "scripts/", "web/")
ROOT_READERS = {
    # kubernetes_configmap_regression_test.go renders kubectl kustomize .,
    # helm template deploy/helm/gateway and render-quota-development.py
    # from the root.
    "internal/gateway": ("kustomization.yaml", "deploy/", "config/", "scripts/render-quota-development.py"),
    # The edition generator's test reads the shipped profiles.
    "cmd/edition": ("config/", "deploy/"),
    # The Enterprise import fence scans every Go file of the module.
    "ee": GO_CODE,
    # The project's Compose files under its exceptions file.
    "internal/composecheck": ("deploy/", ".compose-exceptions.yaml"),
    # The hosted-platform templates test reads the templates (.do/, deploy/),
    # the shipped config and the hosted platforms page.
    "internal/platformtemplates": (".do/", "config/", "deploy/", "docs/hosted-platforms.md"),
    # Shipped profiles (config/, the chart's copy).
    "internal/config": ("config/", "deploy/"),
    # Host-execution scan of the Go code; the HA overlay renders config/,
    # api/ and deploy/.
    "internal/deploytest": GO_CODE + ("deploy/",),
    # No package-level eager regexp anywhere in the module's code.
    "internal/lazyregexp": GO_CODE,
    # Only tests import a test-support package: scans every Go file.
    "internal/testdatabase": GO_CODE,
    # ui.go refuses a name containing "..": a string check, no path read.
    "web": (),
    # The paid-call guard finds the root by its go.mod and scans every Go
    # file for provider calls outside the session.
    "internal/realcall": GO_CODE,
    # The dead-key test scans every Go file for what reads a documented
    # timeout key (config/ and docs/ it names as literals).
    "internal/timeoutcheck": GO_CODE,
}

LITERAL = re.compile(r'"((?:\.\./)+[^"\n]*|\.\.)"')
JOIN = re.compile(r'filepath\.Join\(\s*((?:"[^"\n]*"\s*,\s*)*"[^"\n]*")')
STRING = re.compile(r'"([^"\n]*)"')
ROOT_MARKER = re.compile(r'"go\.mod"')
SECTION = re.compile(r"^\s*(?:if|elif)\s.*?\bsection\s+'([^']+)'((?:\s+[a-z-]+)*)\s*;\s*then", re.M)


class SelectError(Exception):
    pass


def glob_regex(glob):
    out, i = "", 0
    while i < len(glob):
        if glob.startswith("**", i):
            out += ".*"
            i += 2
        elif glob[i] == "*":
            out += "[^/]*"
            i += 1
        else:
            out += re.escape(glob[i])
            i += 1
    return re.compile(out + r"\Z")


COMPILED = tuple((glob, glob_regex(glob), areas) for glob, areas in RULES)


@functools.lru_cache(maxsize=None)
def published_pages(root=ROOT):
    """The docs/ pages the documentation site publishes, or None when its
    navigation cannot be read (then every page counts as published)."""
    if NAVIGATION is None:
        return None
    try:
        nav = (Path(root) / NAVIGATION).read_text(encoding="utf-8")
    except OSError:
        return None
    nav = re.sub(r"(?m)^\s*//.*$", "", nav.split("export function", 1)[0])
    pages = set()
    for items in re.findall(r"items:\s*\[([^\]]*)\]", nav):
        pages.update(f"docs/{name}.md" for name in re.findall(r'"([^"]+)"', items))
    return frozenset(pages) or None


@functools.lru_cache(maxsize=None)
def classify(path):
    """The areas of one path, or None when no rule matches it."""
    for _glob, rx, areas in COMPILED:
        if rx.match(path):
            if areas == ("docs",) and path.endswith(".md"):
                published = published_pages()
                if published is not None and path not in published:
                    # A record: nothing builds or publishes it. The checks
                    # that read every Markdown file always run.
                    return ()
            return areas
    return None


def git(*args, root=ROOT):
    result = subprocess.run(["git", *args], cwd=root, text=True, capture_output=True)
    if result.returncode:
        raise SelectError(f"git {' '.join(args)} failed: {result.stderr.strip()[-200:]}")
    return result.stdout


def changed_paths(base, root=ROOT):
    """Paths that differ between the merge-base and the working tree, both
    sides of a rename included, plus untracked files."""
    merge_base = git("merge-base", "HEAD", base, root=root).strip()
    names = git("diff", "--name-only", "--no-renames", merge_base, root=root).splitlines()
    names += git("ls-files", "--others", "--exclude-standard", root=root).splitlines()
    return merge_base, sorted(set(n for n in names if n))


def default_base(root=ROOT):
    base = os.environ.get(BASE_ENV, "").strip()
    if base:
        return base
    for candidate in ("origin/main", "main"):
        if subprocess.run(["git", "rev-parse", "--verify", "-q", candidate + "^{commit}"], cwd=root,
                          capture_output=True).returncode == 0:
            return candidate
    raise SelectError(f"no base: set {BASE_ENV} or fetch origin/main")


def go_packages(root=ROOT):
    result = subprocess.run(["go", "list", "-e", "-json", "./..."], cwd=root, text=True, capture_output=True)
    if result.returncode:
        raise SelectError("go list failed: " + result.stderr.strip()[-200:])
    decoder, text, index, packages = json.JSONDecoder(), result.stdout, 0, []
    while True:
        while index < len(text) and text[index].isspace():
            index += 1
        if index >= len(text):
            break
        package, index = decoder.raw_decode(text, index)
        packages.append(package)
    if not packages:
        raise SelectError("go list returned no package")
    for package in packages:
        error = (package.get("Error") or {}).get("Err", "")
        # The console's embedded build is absent before npm run build; any
        # other listing error leaves the import graph unknown.
        if error and not re.fullmatch(r"pattern [^:]+: no matching files found", error):
            raise SelectError(f"go list: {package.get('ImportPath')}: {error}")
    return packages


def relative_dir(package, root=ROOT):
    return Path(package["Dir"]).resolve().relative_to(Path(root).resolve()).as_posix()


def reads(source, package_dir):
    """Repository paths a package's source names outside its own directory;
    "" stands for the repository root."""
    found, literals = set(), []
    for match in JOIN.finditer(source):
        parts = STRING.findall(match.group(1))
        if parts and parts[0] == "..":
            literals.append("/".join(parts))
    # A join's ".." arguments are read above as one path, not alone.
    literals += [m.group(1) for m in LITERAL.finditer(JOIN.sub("", source))]
    # Finding the root by its go.mod reads the root too.
    if ROOT_MARKER.search(source):
        found.add("")
    for literal in literals:
        path = posixpath.normpath(posixpath.join(package_dir, literal))
        if path == ".":
            found.add("")
        elif not (path == ".." or path.startswith("../") or path == package_dir
                  or path.startswith(package_dir + "/")):
            found.add(path)
    return found


def read_hits(read, path):
    """Whether a path a package reads (a file, a directory or a glob such
    as docs/*.md, whose matches may be directories) covers a changed path."""
    if any(c in read for c in "*?["):
        rx = glob_regex(read)
        while path:
            if rx.match(path):
                return True
            path = posixpath.dirname(path)
        return False
    return path == read or path.startswith(read + "/")


def package_reads(packages, root=ROOT):
    """{package dir: set of repository paths its source reads}."""
    result = {}
    for package in packages:
        directory = relative_dir(package, root)
        names = set()
        for key in ("GoFiles", "CgoFiles", "TestGoFiles", "XTestGoFiles", "IgnoredGoFiles"):
            names.update(package.get(key) or [])
        paths = set()
        for name in sorted(names):
            paths |= reads((Path(package["Dir"]) / name).read_text(encoding="utf-8", errors="replace"), directory)
        if paths:
            result[directory] = paths
    return result


def owning_package(path, directories):
    """The nearest package directory at or above a path's directory."""
    current = posixpath.dirname(path)
    while True:
        if current in directories:
            return directories[current]
        if not current:
            return None
        current = posixpath.dirname(current)


def affected_packages(packages, changed_imports):
    """Packages that are, import, or whose tests import, a changed package."""
    by_path = {p["ImportPath"]: p for p in packages}
    affected = set()
    for package in packages:
        reach = {package["ImportPath"], *(package.get("Deps") or [])}
        for imported in (package.get("TestImports") or []) + (package.get("XTestImports") or []):
            reach.add(imported)
            reach.update((by_path.get(imported) or {}).get("Deps") or [])
        if reach & changed_imports:
            affected.add(package["ImportPath"])
    return affected


def support_directories(root=ROOT):
    path = Path(root) / SUPPORT
    if not path.is_file():
        return set()
    return {line.strip() for line in path.read_text(encoding="utf-8").splitlines()
            if line.strip() and not line.lstrip().startswith("#")}


def exported(paths, root=ROOT):
    """The changed paths the public export includes; empty outside the
    private repository, where the export tooling does not exist."""
    if EXPORT is None:
        return []
    script, manifest = Path(root) / EXPORT, Path(root) / MANIFEST
    if not script.is_file() or not manifest.is_file():
        return []
    import importlib.util
    spec = importlib.util.spec_from_file_location("export_public", script)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    rules, maps = module.parse_manifest(manifest.read_text(encoding="utf-8"))
    chosen = []
    for path in paths:
        decision = path in maps
        for kind, _glob, rx in rules:
            if rx.match(path):
                decision = kind == "include"
        if decision:
            chosen.append(path)
    return chosen


def postgres_packages(root=ROOT):
    """Import paths of the PostgreSQL step's packages
    (scripts/gateway-postgres-tests.py, STEP_PACKAGES)."""
    import importlib.util
    spec = importlib.util.spec_from_file_location("gateway_postgres_tests", Path(root) / POSTGRES)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return {MODULE + p[1:] for p in module.STEP_PACKAGES}


def plan(paths, packages, root=ROOT, support=None):
    """The selection for a list of changed paths."""
    support = support_directories(root) if support is None else support
    areas, reasons, unknown = {"always"}, {}, []
    for path in paths:
        found = classify(path)
        if found is None:
            unknown.append(path)
            continue
        if any(path == d or path.startswith(d + "/") for d in support):
            found = ALL
        for area in found:
            areas.add(area)
            reasons.setdefault(area, path)
    if unknown:
        areas.add("all")
        reasons.setdefault("all", unknown[0])
    directories = {relative_dir(p, root): p["ImportPath"] for p in packages}
    every = sorted(directories.values())
    changed_imports, unit_extra, whole_go = set(), set(), False
    for path in paths:
        found = classify(path) or ALL
        if "console" in found and path.startswith("web/"):
            unit_extra.add(MODULE + "/web")
            continue
        if "go" not in found:
            continue
        owner = owning_package(path, directories)
        if owner is None:
            # A Go path outside every package (a deleted package, a new
            # directory): its importers are unknown, so all of them.
            whole_go = True
        else:
            changed_imports.add(owner)
    readers = package_reads(packages, root)
    for directory, read in readers.items():
        for prefix in read:
            if prefix == "":
                declared = ROOT_READERS.get(directory, ())
                hit = any(p == d or p.startswith(d) for p in paths for d in declared)
            else:
                hit = any(read_hits(prefix, p) for p in paths)
            if hit:
                unit_extra.add(directories[directory])
                reasons.setdefault("go-unit", f"{directory} reads {prefix or 'the root'}")
    if "all" in areas or whole_go:
        unit, postgres = every, sorted(postgres_packages(root))
    else:
        imported = affected_packages(packages, changed_imports)
        unit, postgres = sorted(imported | unit_extra), sorted(imported & postgres_packages(root))
    if unit:
        areas.add("go-unit")
    if postgres:
        areas.add("go-postgres")
    exports = exported(paths, root)
    if exports:
        areas.add("export")
        reasons.setdefault("export", exports[0])
    return {
        "areas": ["all"] if "all" in areas else sorted(areas),
        "changed": list(paths),
        "unknown": unknown,
        "reasons": reasons,
        "go_unit": "all" if unit == every and every else unit,
        "go_postgres": "all" if set(postgres) == postgres_packages(root) else postgres,
    }


def section_areas(text):
    """{section name: [areas]} from the gate script's `section` calls."""
    sections = {}
    for name, areas in SECTION.findall(text):
        sections.setdefault(name, []).extend(areas.split())
    return sections


def check(root=ROOT, packages=None, tracked=None, script_text=None):
    """Problems that leave a path, an area or a package without a section."""
    root = Path(root)
    problems = []
    tracked = git("ls-files", root=root).splitlines() if tracked is None else tracked
    for path in tracked:
        if classify(path) is None:
            top = path.split("/", 1)[0]
            glob = top + "/**" if "/" in path else path
            problems.append(f"no rule classifies {path}. Fix: add a line to RULES in scripts/gate_select.py, above the last "
                            f"entries, such as    (\"{glob}\", (\"tooling\",)),    with the areas whose sections a change "
                            f"there can break ({', '.join(sorted(set(AREAS) - DERIVED - {'always'}))}); an empty tuple () "
                            "means only the always-run checks read it")
    text = (root / CHECKS).read_text(encoding="utf-8") if script_text is None else script_text
    sections = section_areas(text)
    if not sections:
        problems.append(f"{CHECKS} names no section")
    named = {a for areas in sections.values() for a in areas}
    for name, areas in sorted(sections.items()):
        if not areas:
            problems.append(f"section {name!r} names no area")
        for area in areas:
            if area not in AREAS and area != "all":
                problems.append(f"section {name!r} names unknown area {area!r}")
    used = {a for _g, _rx, areas in COMPILED for a in areas if a != "all"} | DERIVED | {"always"}
    private = EXPORT is not None and (root / EXPORT).is_file()
    # The public tree's gate has no private-only section: the areas only
    # those name are not required there, every other one is.
    required = used if private else used - PRIVATE_ONLY_AREAS
    if private:
        # Prove the list against the script the export writes.
        import importlib.util
        spec = importlib.util.spec_from_file_location("export_public", root / EXPORT)
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        public = section_areas(module.strip_private(text.encode("utf-8"), str(CHECKS)).decode("utf-8"))
        only = named - {a for areas in public.values() for a in areas}
        if only != PRIVATE_ONLY_AREAS:
            problems.append(f"PRIVATE_ONLY_AREAS must be {sorted(only)}: the areas only private-only sections name")
    for area in sorted(required):
        if area not in named:
            problems.append(f"area {area!r} selects no section of {CHECKS}")
    for area in sorted(set(AREAS) - used):
        problems.append(f"area {area!r} is never selected")
    packages = go_packages(root) if packages is None else packages
    directories = {relative_dir(p, root) for p in packages}
    for directory, read in sorted(package_reads(packages, root).items()):
        if "" in read and directory not in ROOT_READERS:
            problems.append(f"{directory} reads the repository root (a \"../..\" path or a search for go.mod). Fix: add to "
                            f"ROOT_READERS in scripts/gate_select.py    \"{directory}\": (\"config/\", \"deploy/\"),    naming "
                            "the paths its tests read (GO_CODE for every Go file; an empty tuple when it reads none)")
    for directory in sorted(set(ROOT_READERS) - directories):
        problems.append(f"ROOT_READERS names {directory}, which is no Go package")
    # A package's Go files must select the Go sections: a package under a
    # path classified otherwise would never run its tests on a change.
    for package in packages:
        for name in (package.get("GoFiles") or []) + (package.get("TestGoFiles") or []) + (package.get("XTestGoFiles") or []):
            path = relative_dir(package, root) + "/" + name
            areas = classify(path)
            if areas is not None and "go" not in areas and "all" not in areas:
                problems.append(f"{path} is Go source of {package['ImportPath']} but selects no Go section")
                break
    return problems


def summary(selection):
    """What the changed gate prints before it runs: base, paths, areas and
    why, and the Go packages."""
    def count(value):
        return "every package" if value == "all" else f"{len(value)} package(s)"
    lines = [f"gate selection: {len(selection['changed'])} changed path(s) since "
             f"{selection.get('merge_base') or '?'} ({selection.get('base') or 'given paths'})",
             "  areas: " + " ".join(selection["areas"])]
    for area, why in sorted(selection["reasons"].items()):
        lines.append(f"  {area}: {why}")
    if selection["unknown"]:
        lines.append("  no rule classifies (everything runs): " + ", ".join(selection["unknown"][:5]))
    lines.append(f"  Go round: {count(selection['go_unit'])}; PostgreSQL step: {count(selection['go_postgres'])}")
    return "\n".join(lines)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter,
                                     allow_abbrev=False)
    parser.add_argument("--base", help=f"compare with the merge-base of HEAD and this ref (default: ${BASE_ENV}, else origin/main)")
    parser.add_argument("--plan", type=Path, help="write the selection as JSON to this file")
    parser.add_argument("--areas", action="store_true", help="print the selected areas, space-separated")
    parser.add_argument("--paths", nargs="*", help="classify these paths instead of the diff (no git)")
    parser.add_argument("--check", action="store_true", help="prove that every path, area and package maps to a section")
    args = parser.parse_args(argv)
    try:
        if args.check:
            problems = check()
            for problem in problems:
                print(f"gate selection map: {problem}", file=sys.stderr)
            if problems:
                return 1
            print("gate selection map complete: every tracked path, area and Go package maps to a section")
            return 0
        if args.paths is not None:
            base, merge_base, paths = None, None, sorted(set(args.paths))
        else:
            base = args.base or default_base()
            merge_base, paths = changed_paths(base)
        selection = plan(paths, go_packages())
        selection["base"], selection["merge_base"] = base, merge_base
    except (SelectError, OSError, ValueError) as error:
        # Fail closed: a selection that cannot be computed is everything.
        print(f"gate selection failed, selecting everything: {error}", file=sys.stderr)
        selection = {"areas": ["all"], "changed": [], "unknown": [], "reasons": {"all": str(error)},
                     "go_unit": "all", "go_postgres": "all", "base": None, "merge_base": None}
    if args.plan:
        args.plan.write_text(json.dumps(selection, indent=1, sort_keys=True) + "\n", encoding="utf-8")
    if args.areas:
        print(summary(selection), file=sys.stderr)
        print(" ".join(selection["areas"]))
    elif not args.plan:
        print(json.dumps(selection, indent=1, sort_keys=True))
    return 0


if __name__ == "__main__":
    sys.exit(main())
