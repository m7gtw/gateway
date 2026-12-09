#!/usr/bin/env python3
"""The two trees Semgrep scans, written by the runner for the launcher.

The local gate selects Semgrep when its inputs changed (area security). The
scan runs in the pinned Semgrep image, which the runner cannot start (no
Docker socket), so the runner writes the trees the full gate's
scripts/semgrep-gate.py would scan (a snapshot commit of /src's working
tree, every file of it, and the public tree the export builds from it) to
OUT/private and OUT/public, and scripts/sandbox.py scans them with the main
checkout's scripts/semgrep-scan.py, network off.

    semgrep_trees.py OUT
"""
import importlib.util
import os
from pathlib import Path
import shutil
import sys

ROOT = Path("/src")
# Whose code builds the trees: the launcher mounts its own checkout's
# scripts/ (SANDBOX_SCRIPTS=/code), so the tree under test only provides
# data; without it, the tree's own scripts.
SCRIPTS = Path(os.environ.get("SANDBOX_SCRIPTS") or ROOT / "scripts")


def main(argv):
    out = Path(argv[0])
    spec = importlib.util.spec_from_file_location("semgrep_gate", SCRIPTS / "semgrep-gate.py")
    gate = importlib.util.module_from_spec(spec)
    sys.path.insert(0, str(SCRIPTS))
    spec.loader.exec_module(gate)
    # The tree is /src whoever's code reads it.
    gate.ROOT = gate.export.ROOT = ROOT
    shutil.rmtree(out, ignore_errors=True)
    out.mkdir(parents=True)
    commit = gate.snapshot()
    private = gate.write_private(commit, out / "private")
    public = gate.export.build(commit, out / "public")[1]
    print(f"semgrep trees: private {private} files, public {public} files (snapshot {commit[:12]})")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
