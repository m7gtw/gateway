#!/usr/bin/env python3
"""Does a change touch the site? The paths that deploy it decide.

`.github/workflows/deploy-site.yml` builds and deploys the site on a push to
main that touches one of its `on.push.paths`. The pull request's CI builds the
site when the change touches one of those same paths, read from that file, so
the two never disagree: a page, a post or a schema that breaks the build is
found before the merge (PR #53 merged green, then its deploy failed on a blog
post's description).

usage: scripts/site-paths.py BASE HEAD
  prints `build` when a file changed between the two commits matches a path,
  `skip` otherwise.
usage: scripts/site-paths.py --paths
  prints the paths, one per line.

A path is `dir/**` (the folder and everything under it) or an exact file;
any other shape stops the script, so a new pattern is never silently
ignored. Standard library only.
"""

from pathlib import Path
import re
import subprocess
import sys

ROOT = Path(__file__).resolve().parent.parent
WORKFLOW = ".github/workflows/deploy-site.yml"


def deploy_paths(text):
    """The `on.push.paths` list of the deploy workflow."""
    block = re.search(r"^on:\n(.*?)^\S", text, re.M | re.S)
    if not block:
        raise SystemExit(f"{WORKFLOW}: no on: block")
    paths = re.search(r"^  push:\n(?:    .*\n)*?    paths:\n((?:      - .*\n)+)", block.group(1), re.M)
    if not paths:
        raise SystemExit(f"{WORKFLOW}: on.push has no paths")
    found = [line.strip()[2:].strip().strip('"').strip("'") for line in paths.group(1).splitlines()]
    for path in found:
        if "*" in path.removesuffix("/**") or not path:
            raise SystemExit(f"{WORKFLOW}: path {path!r} is neither dir/** nor a file")
    return found


def matches(path, patterns):
    for pattern in patterns:
        if pattern.endswith("/**"):
            if path.startswith(pattern[:-2]):
                return True
        elif path == pattern:
            return True
    return False


def changed(base, head, root=ROOT):
    out = subprocess.run(["git", "diff", "--name-only", "-z", base, head], cwd=root,
                         capture_output=True, check=True).stdout.decode()
    return [p for p in out.split("\0") if p]


def main(argv=None, root=ROOT):
    argv = sys.argv[1:] if argv is None else argv
    patterns = deploy_paths((root / WORKFLOW).read_text(encoding="utf-8"))
    if argv == ["--paths"]:
        print("\n".join(patterns))
        return 0
    if len(argv) != 2:
        print("usage: scripts/site-paths.py BASE HEAD | --paths", file=sys.stderr)
        return 2
    hits = [p for p in changed(argv[0], argv[1], root) if matches(p, patterns)]
    print("build" if hits else "skip")
    for path in hits[:5]:
        print(f"  touches {path}", file=sys.stderr)
    return 0


if __name__ == "__main__":
    sys.exit(main())
