#!/usr/bin/env python3
"""The Go tests a release still runs here after the public CI ran its rounds.

A release runs the release gate in two parts: the public CI's release
jobs run the Go rounds, race round and the other sections marked public_ci in
scripts/quality-gate-checks.sh on the exported commit, and the release-local
profile runs everything else on the commit it was exported from. The two
trees differ, so a Go test can pass on the public one and fail here:

- the `*_docs_test.go` files are left out of the export (they read the
  documentation, which stays here);
- a test that reads a file the export leaves out, rewrites (a private-only
  block) or replaces with a public variant (CHANGELOG.md, RELEASED.md,
  README.md) reads something else there.

This script finds both from the tree itself and runs them here, network
denied, -count=1, with the race detector: every package whose tests read a
changed path, hold a docs test, or whose declared root reads
(gate_select.ROOT_READERS, the packages that scan the repository) cover one,
whole. The reads are gate_select.py's map of what each test file names
outside its package; its --check fails on a package that reads the root
without declaring it. A read that reaches a changed path only in appearance
is listed in EXCUSED with the reason, per package; an excused package runs
only its docs tests, by name.

    release_local_go.py plan   print what it would run
    release_local_go.py run    vet the packages, then run the tests

Private repository only: it needs the export's manifest.
"""
import argparse
import importlib.util
from pathlib import Path
import re
import shlex
import subprocess
import sys

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "scripts"))
import gate_select  # noqa: E402

DOCS_TEST = "_docs_test.go"
TEST_FUNC = re.compile(r"^func (Test\w*)\(\s*\w+\s+\*testing\.T\s*\)", re.M)
# Reads of a package's tests that reach a path the export changes only in
# appearance. Any other such read runs the package whole; an excused package
# runs only its *_docs_test.go tests by name. The gateway's is the Go round's
# heaviest package, which the public CI runs.
EXCUSED = {
    "internal/gateway": {
        "deploy/": "its declared root reads are kustomization.yaml, deploy/, config/ and "
                   "scripts/render-quota-development.py; under them the export changes only "
                   "deploy/validation/ (the qualification campaigns), which its kustomize and Helm "
                   "renders never open",
        "internal": "a bare \"..\" in its tests is path-traversal input (credential echoes, MCP and "
                    "docs-site paths, wildcards), never a file it opens",
        "clients/python": "the agent-eval test imports the Python client's package, which is exported "
                          "unchanged; the one changed file there is a docs test it never runs",
    },
}


def export_module():
    spec = importlib.util.spec_from_file_location("export_public", ROOT / "scripts/export-public.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def changed_paths(root=ROOT):
    """Every tracked path the public tree does not hold as it is here: left
    out, rewritten by a private-only block, or replaced by a public variant
    (named by its public path)."""
    export = export_module()
    paths = subprocess.run(["git", "ls-files"], cwd=root, capture_output=True, text=True, check=True).stdout.split()
    chosen = export.select(paths, export.parse_manifest((root / "scripts/public-export/manifest.txt").read_text(encoding="utf-8")))
    same = {private for public, private in chosen.items() if public == private}
    variants = {public for public, private in chosen.items() if public != private}
    blocks = set(subprocess.run(["git", "grep", "-l", "private-only" + ":begin"], cwd=root,
                                capture_output=True, text=True).stdout.split())
    return (set(paths) - same) | variants | (blocks & same)


def covers(read, path):
    """Whether a read (a file, a glob or a directory, with or without its
    trailing slash) covers a path."""
    return gate_select.read_hits(read.rstrip("/") or read, path)


def test_names(text):
    return TEST_FUNC.findall(text)


def plan(packages, changed, root=ROOT, excused=EXCUSED, root_readers=None):
    """{"whole": [dir], "named": {dir: [test names]}, "why": {dir: [reason]}}.

    A package whose test file reads a changed path, or that declares a root
    read covering one, runs whole: a hit in one file can reach tests in any
    other file of the package through a shared helper. Only the reads EXCUSED
    names for a package are left out; such a package, and only it, runs its
    *_docs_test.go tests by name. Test files the host's build leaves out (a
    Linux-only file on the Mac: go list's IgnoredGoFiles) count for the hits;
    they cannot run on the Mac, and the export holds them unchanged (only
    docs tests are left out), so the public CI's Linux rounds run them.
    Non-test files are not read: the gateway's own code never reads the
    repository at run time, so a literal there is a route or a name."""
    root_readers = gate_select.ROOT_READERS if root_readers is None else root_readers
    whole, named, why = set(), {}, {}
    for package in packages:
        directory = gate_select.relative_dir(package, root)
        files = sorted({*(package.get("TestGoFiles") or []), *(package.get("XTestGoFiles") or []),
                        *(n for n in package.get("IgnoredGoFiles") or [] if n.endswith("_test.go"))})
        allowed = excused.get(directory, {})
        reasons, docs, counted = [], [], False
        for name in files:
            text = (Path(package["Dir"]) / name).read_text(encoding="utf-8", errors="replace")
            if name.endswith(DOCS_TEST):
                found = test_names(text)
                if not found:
                    raise SystemExit(f"release_local_go: {directory}/{name} has no Test function")
                docs += found
                reasons.append(f"{name} is left out of the export")
                continue
            for read in sorted(gate_select.reads(text, directory)):
                hit = next((p for p in sorted(changed) if covers(read, p)), None) if read else None
                if hit and read not in allowed:
                    reasons.append(f"{name} reads {read} ({hit})")
                    counted = True
        for read in root_readers.get(directory, ()):
            hit = next((p for p in sorted(changed) if covers(read, p)), None)
            if hit and read not in allowed:
                reasons.append(f"declared root read {read} ({hit})")
                counted = True
        if counted or (docs and not allowed):
            whole.add(directory)
        elif docs:
            named[directory] = sorted(set(docs))
        if reasons:
            why[directory] = reasons
    stale = sorted(set(excused) - {gate_select.relative_dir(p, root) for p in packages})
    if stale:
        raise SystemExit("release_local_go: EXCUSED names no package: " + ", ".join(stale))
    return {"whole": sorted(whole), "named": named, "why": why}


def commands(result):
    """The go commands, in order: vet every package, the whole packages,
    then the named tests of each excused one; with the race detector, as
    the public CI's race round runs them."""
    every = sorted(set(result["whole"]) | set(result["named"]))
    test = ["go", "test", "-race", "-count=1", "-timeout=60m"]
    out = [["go", "vet", *[f"./{d}" for d in every]]]
    if result["whole"]:
        out.append([*test, *[f"./{d}" for d in result["whole"]]])
    for directory, tests in result["named"].items():
        out.append([*test, "-run", "^(" + "|".join(tests) + ")$", f"./{directory}"])
    return out


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("command", choices=("plan", "run"))
    args = parser.parse_args(argv)
    result = plan(gate_select.go_packages(), changed_paths())
    for directory in result["whole"]:
        print(f"whole package ./{directory}: " + "; ".join(result["why"][directory]))
    for directory, tests in result["named"].items():
        print(f"./{directory}, its docs tests only ({', '.join(tests)}): the rest of its reads are excused")
    if not result["whole"] and not result["named"]:
        print("release_local_go: nothing found; the *_docs_test.go files alone should be", file=sys.stderr)
        return 1
    if args.command == "plan":
        return 0
    for command in commands(result):
        print("+ " + shlex.join(command), flush=True)
        if command[1] == "test":
            # Outbound network denied, as in the Go rounds (cmd/denynet).
            command = [sys.executable, str(ROOT / "scripts/deny_network.py"), "--", "sh", "-c",
                       'exec "$DENYNET" "$@"', "go-test", *command]
        if subprocess.run(command, cwd=ROOT).returncode:
            return 1
    return 0


if __name__ == "__main__":
    # Nothing of m7gtw runs on the development machine itself (AGENTS.md
    # rule 15): on macOS it refuses; the release-local gate runs it in the
    # isolated runner, and `python3 scripts/sandbox.py run -- python3
    # scripts/release_local_go.py plan` prints the plan from there.
    import platform
    if platform.system() == "Darwin":
        sys.exit("release_local_go.py: refused on this machine (AGENTS.md rule 15); run it in the isolated runner (scripts/sandbox.py run)")
    raise SystemExit(main())
