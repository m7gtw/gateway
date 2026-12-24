#!/usr/bin/env python3
"""No deprecated API in the repository's Go code (staticcheck SA1019).

A deprecated function, method, field or package keeps working until the
release that removes it; using one is debt the next toolchain collects. The
check runs the pinned staticcheck with SA1019 over every Go module of the
tree (the gateway, the published Go client, any other go.mod outside
testdata), tests included, and fails on any finding.

Every Go file is analysed by some build: the host's covers most of them,
and the files a build constraint keeps out of it (windows, the other unix,
wasip1, race) are covered by the extra builds in EXTRA, each run only over
the packages that hold such files. A file no build reaches is a failure
naming it: add a build to EXTRA. A manual probe under //go:build ignore is
not part of any build and is left out.

An accepted exception (a deprecation with no successor, or one a dependency
forces) is a line of scripts/deprecated-api-allow.txt:

    <file from the repository root> <deprecated symbol> -- <reason>

An entry no finding matches is stale and fails too. A missing tool, a
missing allow list, or a package that does not compile for a build is an
error, never a silent pass.
"""

import argparse
import json
import os
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
ALLOW = Path("scripts/deprecated-api-allow.txt")
# Builds beyond the host's, tried in order for the files the host build
# leaves out: (name, environment, build tags, full gate only). The race
# build re-checks a whole package's tests for the one constant file the
# race detector selects (internal/gateway: 27 s with an empty cache, of
# about 70), so the fast gate names what it leaves to the full and release
# gates instead of running it.
EXTRA = (
    ("windows/amd64", {"GOOS": "windows", "GOARCH": "amd64"}, "", False),
    ("linux/amd64", {"GOOS": "linux", "GOARCH": "amd64"}, "", False),
    ("darwin/arm64", {"GOOS": "darwin", "GOARCH": "arm64"}, "", False),
    ("wasip1/wasm", {"GOOS": "wasip1", "GOARCH": "wasm"}, "", False),
    ("race", {}, "race", True),
)
SKIP_DIRS = {"testdata", "node_modules", "vendor"}
DEPRECATED = re.compile(r"^(.+?) has been deprecated")
IGNORED = re.compile(r"^//go:build ignore\s*$", re.M)


class CheckError(Exception):
    pass


def walk(top):
    """Directories under top a Go build can see: no testdata, vendor,
    node_modules, or name starting with "." or "_"."""
    for current, dirs, files in os.walk(top):
        dirs[:] = sorted(d for d in dirs if d not in SKIP_DIRS and not d.startswith((".", "_")))
        yield Path(current), dirs, files


def tracked(root):
    """The files git tracks under root, resolved; None outside a repository.
    Ignored folders (research checkouts, scratch modules) are not the
    repository's code and must not fail its check."""
    result = subprocess.run(["git", "-C", str(root), "ls-files", "-z", "--cached", "--others", "--exclude-standard"],
                            capture_output=True)
    if result.returncode:
        return None
    return {(Path(root) / name).resolve() for name in result.stdout.decode("utf-8", "replace").split("\0") if name}


def modules(root, files=None):
    """Every Go module of the tree, the root's first; with files, only the
    modules whose go.mod is among them."""
    found = [Path(current) for current, _, names in walk(root) if "go.mod" in names
             and (files is None or (Path(current) / "go.mod").resolve() in files)]
    return sorted(found, key=lambda p: (p != root, str(p)))


def go_files(module, tracked_files=None):
    """The module's Go files, without its nested modules and the manual
    probes under //go:build ignore; with tracked_files, only those."""
    out = set()
    for current, dirs, files in walk(module):
        dirs[:] = [d for d in dirs if not (current / d / "go.mod").exists()]
        for name in files:
            if name.endswith(".go"):
                path = current / name
                if tracked_files is not None and path.resolve() not in tracked_files:
                    continue
                head = path.read_text(encoding="utf-8", errors="replace")[:2048]
                if not IGNORED.search(head.split("\npackage ", 1)[0]):
                    out.add(path.resolve())
    return out


def environment(extra):
    env = dict(os.environ)
    env.update(extra)
    return env


def go_list(module, env, tags, patterns):
    """The Go files the packages matching patterns build, tests included."""
    command = ["go", "list", "-e", "-json=Dir,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles"]
    if tags:
        command.append("-tags=" + tags)
    result = subprocess.run(command + list(patterns), cwd=module, env=environment(env), capture_output=True, text=True)
    if result.returncode:
        raise CheckError(f"go list in {module}: {result.stderr.strip()[-400:]}")
    files = set()
    decoder, text, at = json.JSONDecoder(), result.stdout, 0
    while at < len(text):
        while at < len(text) and text[at].isspace():
            at += 1
        if at >= len(text):
            break
        package, at = decoder.raw_decode(text, at)
        for key in ("GoFiles", "CgoFiles", "TestGoFiles", "XTestGoFiles"):
            for name in package.get(key) or ():
                files.add((Path(package["Dir"]) / name).resolve())
    return files


def pattern(module, directory):
    rel = directory.relative_to(module).as_posix()
    return "./" if rel == "." else "./" + rel + "/"


def plan(module, full=True, files=None):
    """The builds that together analyse every Go file of the module:
    (name, environment, tags, with tests, patterns). An extra build covers
    only the packages holding files the host leaves out, and their tests
    only when one of those files is a test (a package's tests may assume a
    unix host its other build never needs)."""
    wanted = go_files(module, files)
    passes = [("host", {}, "", True, ["./..."])]
    deferred = []
    missing = wanted - go_list(module, {}, "", ["./..."])
    for name, env, tags, full_only in EXTRA:
        if not missing:
            break
        directories = sorted({f.parent for f in missing})
        newly = go_list(module, env, tags, [pattern(module, d) for d in directories]) & missing
        if not newly:
            continue
        if full_only and not full:
            deferred += [(name, f) for f in sorted(newly)]
            missing -= newly
            continue
        for tests in (True, False):
            dirs = sorted({f.parent for f in newly if any(g.parent == f.parent and g.name.endswith("_test.go") for g in newly) == tests})
            if dirs:
                passes.append((name, env, tags, tests, [pattern(module, d) for d in dirs]))
        missing -= newly
    if missing:
        names = ", ".join(sorted(str(f) for f in missing))
        raise CheckError(f"no build analyses {names}: add one to EXTRA in scripts/deprecated-api.py")
    return passes, deferred


def staticcheck(tool, module, env, tags, tests, patterns):
    command = [str(tool), "-f", "json", "-checks", "SA1019", "-tests=" + str(tests).lower()]
    if tags:
        command.append("-tags=" + tags)
    result = subprocess.run(command + list(patterns), cwd=module, env=environment(env), capture_output=True, text=True)
    findings = []
    for line in result.stdout.splitlines():
        if line.strip():
            findings.append(json.loads(line))
    if result.returncode and not findings:
        raise CheckError(f"staticcheck in {module} failed with no finding: {result.stderr.strip()[-400:]}")
    return findings


def read_allow(root):
    path = root / ALLOW
    if not path.is_file():
        raise CheckError(f"{ALLOW} is missing: the exceptions are a list, never an absent one")
    entries = {}
    for number, raw in enumerate(path.read_text(encoding="utf-8").splitlines(), 1):
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        key, separator, reason = line.partition(" -- ")
        parts = key.split()
        if not separator or len(parts) != 2 or len(reason.split()) < 2:
            raise CheckError(f"{ALLOW}:{number}: want '<file> <symbol> -- <reason of at least two words>'")
        entries[tuple(parts)] = reason
    return entries


def check(root, tool, full=True):
    if not tool.is_file() or not os.access(tool, os.X_OK):
        raise CheckError(f"missing staticcheck at {tool}; run scripts/install-security-tools.sh (pinned version, needs the network once)")
    allow = read_allow(root)
    used, problems, passes, deferred = set(), [], 0, []
    files = tracked(root)
    for module in modules(root, files):
        builds, later = plan(module, full, files)
        deferred += [(name, f.relative_to(root).as_posix()) for name, f in later]
        for name, env, tags, tests, patterns in builds:
            passes += 1
            for finding in staticcheck(tool, module, env, tags, tests, patterns):
                location = finding.get("location", {})
                try:
                    rel = Path(location.get("file", "")).resolve().relative_to(root).as_posix()
                except ValueError:
                    rel = location.get("file", "")
                where = f"{rel}:{location.get('line', 0)}"
                if finding.get("code") != "SA1019":
                    problems.append(f"{where}: {finding.get('message')} ({finding.get('code')}, build {name}): the package must compile to be checked")
                    continue
                match = DEPRECATED.match(finding.get("message", ""))
                symbol = match.group(1).strip('"') if match else "?"
                if (rel, symbol) in allow:
                    used.add((rel, symbol))
                    continue
                problems.append(f"{where}: {finding.get('message')} (build {name})")
    for key in sorted(set(allow) - used):
        if full or not any(rel == key[0] for _, rel in deferred):
            problems.append(f"{ALLOW}: {key[0]} {key[1]} matches no finding: remove it")
    return problems, passes, len(used), deferred


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--root", type=Path, default=ROOT)
    parser.add_argument("--fast", action="store_true", help="leave the builds marked full-only to the full and release gates, naming the files they cover")
    parser.add_argument("--tools", type=Path, default=Path(os.environ.get("SECURITY_TOOLS", str(Path.home() / ".cache/m7gtw-tooling/bin"))))
    args = parser.parse_args(argv)
    root = args.root.resolve()
    try:
        problems, passes, accepted, deferred = check(root, args.tools / "staticcheck", full=not args.fast)
    except CheckError as error:
        print(f"deprecated API check: {error}", file=sys.stderr)
        return 2
    if problems:
        print("deprecated API (replace it with its documented successor, or accept it in scripts/deprecated-api-allow.txt with the reason):", file=sys.stderr)
        for problem in problems:
            print("  " + problem, file=sys.stderr)
        return 1
    for name, rel in deferred:
        print(f"deprecated API check: {rel} is left to the full gate ({name} build)")
    print(f"deprecated API check passed: {passes} builds, {accepted} accepted exceptions")
    return 0


def _self_test():
    import io
    import os
    import tempfile
    import unittest
    from contextlib import redirect_stderr, redirect_stdout
    from pathlib import Path

    deprecated_api = sys.modules[__name__]

    TOOLS = Path(os.environ.get("SECURITY_TOOLS", str(Path.home() / ".cache/m7gtw-tooling/bin")))

    DEPRECATED = 'package a\n\nimport "runtime"\n\n// Root is deprecated since Go 1.24.\nfunc Root() string { return runtime.GOROOT() }\n'

    SUCCESSOR = 'package a\n\nimport "os"\n\n// Root reads the environment instead.\nfunc Root() string { return os.Getenv("GOROOT") }\n'

    class DeprecatedAPI(unittest.TestCase):

        def setUp(self):
            if not (TOOLS / "staticcheck").is_file():
                self.fail(f"missing staticcheck in {TOOLS}: run scripts/install-security-tools.sh; the check never skips")
            self.temp = tempfile.TemporaryDirectory()
            self.root = Path(self.temp.name).resolve()
            self.write("go.mod", "module example.test/a\n\ngo 1.26\n")
            self.write("a.go", SUCCESSOR)
            self.write("scripts/deprecated-api-allow.txt", "# exceptions\n")

        def tearDown(self):
            self.temp.cleanup()

        def write(self, name, text):
            path = self.root / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(text)

        def run_check(self, tools=TOOLS):
            out, err = io.StringIO(), io.StringIO()
            with redirect_stdout(out), redirect_stderr(err):
                code = deprecated_api.main(["--root", str(self.root), "--tools", str(tools)])
            return code, out.getvalue() + err.getvalue()

        def test_successor_passes(self):
            self.assertEqual(self.run_check(), (0, "deprecated API check passed: 1 builds, 0 accepted exceptions\n"))

        def test_planted_deprecated_call_fails(self):
            self.write("a.go", DEPRECATED)
            code, text = self.run_check()
            self.assertEqual(code, 1, text)
            self.assertIn("a.go:6: runtime.GOROOT has been deprecated", text)

    suite = unittest.TestSuite([
        DeprecatedAPI('test_planted_deprecated_call_fails'),
        DeprecatedAPI('test_successor_passes'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    sys.exit(main())
