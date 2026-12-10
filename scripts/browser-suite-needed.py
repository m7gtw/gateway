#!/usr/bin/env python3
"""Whether a pull request needs the console's browser suite.

    browser-suite-needed.py --base REF

prints "true" or "false". The suite runs on a pull request (ci.yml, the
browser jobs) when the change can affect what it drives: a path the gate's
selection map (scripts/gate_select.py) gives the console, site or docs-site
area or none it knows (every area), or a Go file of a package the console
preview builds on (go list -deps ./cmd/console-preview). Any doubt (a git or
go failure, an unknown path) answers true: it fails toward running.
"""

import argparse
import os
from pathlib import Path
import subprocess
import sys

import gate_select

ROOT = Path(__file__).resolve().parent.parent
AREAS = {"console", "site", "docs-site", "all"}
PREVIEW = "./cmd/console-preview"


def preview_dirs(root=ROOT):
    done = subprocess.run(["go", "list", "-deps", "-f", "{{if not .Standard}}{{.Dir}}{{end}}", PREVIEW],
                          cwd=root, capture_output=True, text=True, timeout=600)
    if done.returncode:
        raise gate_select.SelectError("go list of the console preview failed")
    return {os.path.relpath(line, root) for line in done.stdout.splitlines() if line.strip()}


def needed(paths, dirs):
    for path in paths:
        areas = gate_select.classify(path)
        if areas is None or AREAS & set(areas):
            return True
        if path.endswith(".go") and str(Path(path).parent) in dirs:
            return True
    return False


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--base", required=True)
    args = parser.parse_args(argv)
    try:
        _merge_base, paths = gate_select.changed_paths(args.base)
        answer = needed(paths, preview_dirs())
    except (gate_select.SelectError, OSError, subprocess.SubprocessError) as error:
        print(f"browser suite: cannot tell ({error}); it runs", file=sys.stderr)
        answer = True
    print("true" if answer else "false")
    return 0


if __name__ == "__main__":
    sys.exit(main())
