#!/usr/bin/env python3
"""What a change needs to run: deterministic test selection.

Reads the files changed against a base ref and answers, as JSON:

  go_packages   Go test packages to run: each changed package plus every
                package that imports it, directly or not (test imports
                included). Never a guess: a change the graph cannot place
                (go.mod, a build script, an unknown top-level path) selects
                every package ("go_all": true).
  postgres      whether any selected package needs PostgreSQL tests.
  web           the console changed: typecheck, unit tests, build, smoke.
  site          the documentation site or the landing changed.
  reasons       why each group was selected, for the PR summary.

A missing record means "run more", never "skip" (the OpenClaw rule).
Usage: scripts/ci/affected.py [--base origin/main] [--files a b ...]
"""
import argparse
import json
import subprocess
import sys
from collections import defaultdict
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
MODULE = "github.com/m7gtw/gateway"
# Paths whose change can affect every Go test (toolchain, shared fixtures).
GO_ALL = ("go.mod", "go.sum", "Makefile", "scripts/ci/", "testdata/")
# Paths that never affect Go or the console.
INERT = ("docs/", "CHANGELOG.md", "README.md", "release/notes/", ".github/ISSUE_TEMPLATE/")
POSTGRES_PREFIXES = ("internal/store", "internal/usagerepo", "internal/identityrepo", "internal/database", "cmd/gateway")


def changed_files(base):
    run = lambda *a: subprocess.run(["git", *a], cwd=ROOT, capture_output=True, text=True, check=True).stdout
    out = run("diff", "--name-only", f"{base}...HEAD").split()
    out += [line[3:].strip() for line in run("status", "--porcelain", "--untracked-files=all").splitlines()]
    return sorted({f.split(" -> ")[-1] for f in out if f})


def go_graph():
    raw = subprocess.run(["go", "list", "-e", "-json=ImportPath,Dir,Imports,TestImports,XTestImports,TestGoFiles,XTestGoFiles",
                          "./..."], cwd=ROOT, capture_output=True, text=True, check=True).stdout
    dec, pos, pkgs = json.JSONDecoder(), 0, []
    while pos < len(raw):
        while pos < len(raw) and raw[pos].isspace():
            pos += 1
        if pos >= len(raw):
            break
        obj, pos = dec.raw_decode(raw, pos)
        pkgs.append(obj)
    rdeps = defaultdict(set)
    for p in pkgs:
        for imp in set(p.get("Imports", [])) | set(p.get("TestImports", [])) | set(p.get("XTestImports", [])):
            if imp.startswith(MODULE):
                rdeps[imp].add(p["ImportPath"])
    by_dir = {str(Path(p["Dir"]).relative_to(ROOT)): p for p in pkgs}
    return pkgs, rdeps, by_dir


def select(files):
    res = {"go_packages": [], "go_all": False, "postgres": False, "web": False, "site": False, "reasons": []}
    go_files = []
    for f in files:
        if f.startswith(INERT):
            continue
        if f.startswith(("web/",)):
            res["web"] = True
            res["reasons"].append(f"web: {f}")
        elif f.startswith(("site/", "docs-site/")):
            res["site"] = True
            res["reasons"].append(f"site: {f}")
        elif f.startswith(GO_ALL):
            res["go_all"] = True
            res["reasons"].append(f"go_all: {f}")
        elif f.startswith(("cmd/", "internal/", "ee/", "api/", "config/", "deploy/")) or f.endswith(".go"):
            go_files.append(f)
        elif f.startswith((".github/", "scripts/", "charts/", "Dockerfile")):
            res["reasons"].append(f"pipeline: {f}")
            res["go_all"] = True
        else:
            # Unknown place: run more, never skip.
            res["go_all"] = True
            res["reasons"].append(f"unknown path, run all: {f}")
    # The console is embedded in the binary: a web change rebuilds Go too,
    # but only the packages that embed or serve it need their tests.
    pkgs, rdeps, by_dir = go_graph()
    if res["go_all"]:
        selected = {p["ImportPath"] for p in pkgs if p.get("TestGoFiles") or p.get("XTestGoFiles")}
    else:
        seeds = set()
        for f in go_files:
            d = str(Path(f).parent)
            while d not in by_dir and d not in (".", ""):
                d = str(Path(d).parent)
            if d in by_dir:
                seeds.add(by_dir[d]["ImportPath"])
            elif not f.endswith(".go"):
                # api/openapi.yaml, config/*.yaml: read by tests across the tree.
                res["go_all"] = True
                res["reasons"].append(f"shared input, run all: {f}")
        if res["go_all"]:
            selected = {p["ImportPath"] for p in pkgs if p.get("TestGoFiles") or p.get("XTestGoFiles")}
        else:
            selected, stack = set(seeds), list(seeds)
            while stack:
                for dep in rdeps.get(stack.pop(), ()):
                    if dep not in selected:
                        selected.add(dep)
                        stack.append(dep)
            if res["web"]:
                selected |= {MODULE + "/web"}
            testable = {p["ImportPath"] for p in pkgs if p.get("TestGoFiles") or p.get("XTestGoFiles")}
            selected &= testable
            for s in sorted(seeds):
                res["reasons"].append(f"go: {s.removeprefix(MODULE + '/')} and its importers")
    res["go_packages"] = sorted(selected)
    res["postgres"] = any(p.removeprefix(MODULE + "/").startswith(POSTGRES_PREFIXES) or p.endswith("/gateway")
                          for p in selected)
    res["counts"] = {"go_packages": len(selected), "go_total": sum(1 for p in pkgs if p.get("TestGoFiles") or p.get("XTestGoFiles"))}
    return res


def main(argv):
    ap = argparse.ArgumentParser()
    ap.add_argument("--base", default="origin/main")
    ap.add_argument("--files", nargs="*")
    args = ap.parse_args(argv)
    files = args.files if args.files is not None else changed_files(args.base)
    json.dump(select(files), sys.stdout, indent=1)
    print()


if __name__ == "__main__":
    main(sys.argv[1:])
