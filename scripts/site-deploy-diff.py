#!/usr/bin/env python3
"""What a deploy of m7gtw.com would change, by content hash (AGENTS.md rule 9).

scripts/deploy-site.sh calls it around `wrangler pages deploy`:

  site-deploy-diff.py plan --state FILE --live URL --out MANIFEST [--full]
      hashes what a deploy uploads (site/dist, the Functions of
      site/functions with site/api, site/wrangler.toml and the pinned wrangler
      of docs-site/package-lock.json), compares it with the manifest recorded
      by the last deploy of this branch, and prints how many files were
      added, changed and removed (the first ones by name). Exit 0: deploy;
      exit 3: nothing changed, deploy nothing.
  site-deploy-diff.py record --state FILE --manifest MANIFEST --url URL --commit SHA
      after a successful deploy, records what it uploaded.

The record holds the deployment's address. When the branch's live
deployment on Pages (--live, from `wrangler pages deployment list`) is not
the recorded one, someone deployed from elsewhere or there is no record yet:
the whole set is deployed once and the output says so. --full does the same
on purpose. Pages itself uploads only the files whose hash it does not hold,
so even then unchanged files cost no upload.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import sys
import tempfile

ROOT = Path(__file__).resolve().parent.parent
# (prefix in the manifest, path from the repository root): what the deploy
# publishes, and what wrangler builds the Functions from.
INPUTS = (("dist", "site/dist"), ("functions", "site/functions"), ("api", "site/api"),
          ("wrangler.toml", "site/wrangler.toml"), ("wrangler.lock", "docs-site/package-lock.json"))
SHOWN = 10


def manifest(root):
    files = {}
    for prefix, rel in INPUTS:
        base = root / rel
        if base.is_file():
            files[prefix] = hashlib.sha256(base.read_bytes()).hexdigest()
            continue
        if not base.is_dir():
            raise SystemExit(f"site-deploy-diff: {rel} is missing; build the site first (scripts/build-site.sh)")
        for path in sorted(base.rglob("*")):
            if path.is_file() and not path.is_symlink():
                files[f"{prefix}/{path.relative_to(base).as_posix()}"] = hashlib.sha256(path.read_bytes()).hexdigest()
    if not any(name.startswith("dist/") for name in files):
        raise SystemExit("site-deploy-diff: site/dist is empty; build the site first")
    return files


def read_state(path):
    if not path.is_file():
        return None
    try:
        state = json.loads(path.read_text(encoding="utf-8"))
        if isinstance(state.get("files"), dict) and isinstance(state.get("url"), str):
            return state
    except ValueError:
        pass
    print(f"site-deploy-diff: {path} is not a deploy record; treating it as absent", file=sys.stderr)
    return None


def write_atomic(path, data):
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp = tempfile.mkstemp(dir=path.parent, prefix=".tmp-")
    with os.fdopen(fd, "w", encoding="utf-8") as out:
        json.dump(data, out, indent=0, sort_keys=True)
    os.replace(tmp, path)


def show(label, names):
    line = f"  {label}: {len(names)}"
    if names:
        line += " (" + ", ".join(names[:SHOWN]) + (f", and {len(names) - SHOWN} more" if len(names) > SHOWN else "") + ")"
    print(line)


def plan(args, root):
    files = manifest(root)
    write_atomic(Path(args.out), files)
    state = read_state(Path(args.state))
    if args.full or state is None or state["url"] != args.live:
        reason = ("--full" if args.full else
                  "no record of an earlier deploy from this repository" if state is None else
                  f"the live deployment is {args.live or 'none'}, the record says {state['url']}")
        print(f"site-deploy-diff: full deploy ({reason}): {len(files)} files; Pages uploads only those whose hash it lacks")
        return 0
    old = state["files"]
    added = sorted(set(files) - set(old))
    removed = sorted(set(old) - set(files))
    changed = sorted(n for n in files if n in old and old[n] != files[n])
    since = f"since {state.get('commit', '?')[:12]} ({state['url']})"
    if not (added or changed or removed):
        print(f"site-deploy-diff: nothing changed {since}: 0 added, 0 changed, 0 removed; nothing to upload")
        return 3
    print(f"site-deploy-diff: {len(added)} added, {len(changed)} changed, {len(removed)} removed {since}")
    show("added", added)
    show("changed", changed)
    show("removed", removed)
    return 0


def record(args):
    files = json.loads(Path(args.manifest).read_text(encoding="utf-8"))
    write_atomic(Path(args.state), {"url": args.url, "commit": args.commit, "files": files})
    return 0


def main(argv=None, root=ROOT):
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    sub = parser.add_subparsers(dest="command", required=True)
    p = sub.add_parser("plan")
    p.add_argument("--state", required=True)
    p.add_argument("--live", default="")
    p.add_argument("--out", required=True)
    p.add_argument("--full", action="store_true")
    r = sub.add_parser("record")
    r.add_argument("--state", required=True)
    r.add_argument("--manifest", required=True)
    r.add_argument("--url", required=True)
    r.add_argument("--commit", required=True)
    args = parser.parse_args(argv)
    return plan(args, root) if args.command == "plan" else record(args)


if __name__ == "__main__":
    raise SystemExit(main())
