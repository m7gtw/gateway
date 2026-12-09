#!/usr/bin/env python3
"""The Semgrep CE scan of the full and release gates: both trees the two CIs scan.

The private CI scans this repository; the public CI scans the tree the
export publishes, which differs from it: fewer files, private-only blocks
removed from the rest, public variants of some files, and an
.semgrep-exceptions.yaml and .semgrepignore without their private-only
entries. A scan of one tree says nothing certain about the other (an
exception kept inside a private-only block for an exported file passes here
and fails in public), so the gate scans both with scripts/semgrep-scan.py,
the rules checkout and the image the lock pins, exactly as the CI jobs run
it. One after the other: each scan already uses most cores, and two at once
took longer than both in turn and left more functions without their taint
analysis (scripts/semgrep-scan.py).

Both trees come from one snapshot of the working tree: every tracked file as
it is now, plus the untracked files Git does not ignore, which is what a
commit of the working tree would hold. The snapshot is a commit object
written through a temporary index; the branch, the index and the working
tree are not touched. The private tree is that commit's files; the public
tree is what scripts/export-public.py builds from it.

The gate never downloads: a missing Docker, image or rules checkout fails
it, and `install` provides the last two once (the rules at the pinned commit
under ~/.cache/m7gtw-tooling/semgrep-rules, or SEMGREP_RULES; the image by
digest). A second `install` with both in place changes nothing.

Usage: semgrep-gate.py [check] [--output DIR] [--docker docker]
       semgrep-gate.py install [--docker docker]
Standard library only.
"""
import argparse
import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import time

ROOT = Path(__file__).resolve().parent.parent
SCAN = Path(__file__).resolve().with_name("semgrep-scan.py")
LOCK = "scripts/ci-tools.lock.json"
IDENTITY = {"GIT_AUTHOR_NAME": "m7gtw", "GIT_AUTHOR_EMAIL": "noreply@m7gtw.com",
            "GIT_COMMITTER_NAME": "m7gtw", "GIT_COMMITTER_EMAIL": "noreply@m7gtw.com"}

# Where the export exists, the repository it publishes from differs from the
# tree it publishes, and both are scanned. Where it does not (this public
# repository, developed in place), the snapshot is the one tree the CI scans.
EXPORT = Path(__file__).resolve().with_name("export-public.py")
if EXPORT.is_file():
    spec = importlib.util.spec_from_file_location("export_public", EXPORT)
    export = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(export)
else:
    export = None


class GateError(Exception):
    pass


REFUSED = export.Refused if export else GateError


def rules_dir():
    given = os.environ.get("SEMGREP_RULES")
    return Path(given) if given else Path.home() / ".cache/m7gtw-tooling/semgrep-rules"


def pins():
    lock = json.loads((ROOT / LOCK).read_text(encoding="utf-8"))
    return lock["images"]["semgrep"], lock["semgrep_rules"]


def git(*args, cwd=None, env=None):
    result = subprocess.run(["git", *args], cwd=cwd or ROOT, env=env, capture_output=True, text=True)
    if result.returncode:
        raise GateError(f"git {' '.join(args[:2])} failed: {result.stderr.strip()[-300:]}")
    return result.stdout.strip()


def checkout_head(rules):
    if not (rules / ".git").exists():
        return None
    result = subprocess.run(["git", "-C", str(rules), "rev-parse", "HEAD"], capture_output=True, text=True)
    return result.stdout.strip() if result.returncode == 0 else None


def image_present(docker, image):
    try:
        return subprocess.run([docker, "image", "inspect", image], capture_output=True).returncode == 0
    except FileNotFoundError:
        raise GateError(f"{docker}: not found; the scan runs Semgrep in Docker")


# ------------------------------------------------------------ install

def install(docker, url=None):
    image, pin = pins()
    rules = rules_dir()
    if checkout_head(rules) == pin["commit"]:
        print(f"rules: {rules} already at {pin['commit'][:12]}")
    else:
        partial = rules.with_name(rules.name + ".partial")
        shutil.rmtree(partial, ignore_errors=True)
        partial.mkdir(parents=True)
        git("init", "-q", cwd=partial)
        git("fetch", "-q", "--depth", "1", url or f"https://github.com/{pin['repository']}", pin["commit"], cwd=partial)
        git("-c", "advice.detachedHead=false", "checkout", "-q", "FETCH_HEAD", cwd=partial)
        if checkout_head(partial) != pin["commit"]:
            raise GateError("the fetched rules are not at the pinned commit")
        shutil.rmtree(rules, ignore_errors=True)
        partial.rename(rules)
        print(f"rules: {rules} fetched at {pin['commit'][:12]}")
    if image_present(docker, image):
        print(f"image: {image} already present")
    else:
        if subprocess.run([docker, "pull", "--quiet", image]).returncode or not image_present(docker, image):
            raise GateError(f"cannot pull {image}")
        print(f"image: {image} pulled")


# ------------------------------------------------------------ trees

def snapshot():
    """A commit of the working tree as it is, written through a temporary
    index: tracked files with their changes, untracked files Git does not
    ignore, deletions applied. HEAD, the index and the files stay as they are."""
    with tempfile.TemporaryDirectory(prefix="semgrep-index-") as work:
        env = dict(os.environ, GIT_INDEX_FILE=str(Path(work) / "index"), **IDENTITY)
        git("read-tree", "HEAD", env=env)
        git("add", "-A", env=env)
        tree = git("write-tree", env=env)
        return git("commit-tree", "--no-gpg-sign", tree, "-p", "HEAD", "-m", "working tree scanned by the gate", env=env)


def tree_entries(rev):
    """path -> (mode, kind, sha) of every entry of rev's tree."""
    entries = {}
    for item in git("ls-tree", "-r", "-z", "--full-tree", rev).split("\0"):
        if item:
            meta, path = item.split("\t", 1)
            mode, kind, sha = meta.split()
            entries[path] = (mode, kind, sha)
    return entries


def read_blobs(shas):
    proc = subprocess.run(["git", "cat-file", "--batch"], cwd=ROOT, input="\n".join(shas).encode() + b"\n",
                          check=True, capture_output=True)
    data, blobs, i = proc.stdout, {}, 0
    for sha in shas:
        end = data.index(b"\n", i)
        _, _, size = data[i:end].split()
        start = end + 1
        blobs[sha] = data[start:start + int(size)]
        i = start + int(size) + 1
    return blobs


def write_trees(commit, out):
    """{tree name: file count} of the trees the CIs scan, written under out:
    the snapshot as "private" and the export's tree as "public" where the
    export exists; else the snapshot alone, as "public"."""
    if export is None:
        return {"public": write_private(commit, out / "public")}
    return {"private": write_private(commit, out / "private"), "public": export.build(commit, out / "public")[1]}


def write_private(commit, out):
    """Every file of the snapshot, as a checkout of it would hold."""
    entries = tree_entries(commit)
    blobs = read_blobs(sorted({sha for mode, kind, sha in entries.values() if kind == "blob"}))
    written = 0
    for path, (mode, kind, sha) in entries.items():
        # A nested repository is a gitlink, which a checkout leaves empty.
        if kind != "blob":
            continue
        written += 1
        target = out / path
        target.parent.mkdir(parents=True, exist_ok=True)
        if mode == "120000":
            target.symlink_to(blobs[sha].decode("utf-8"))
            continue
        target.write_bytes(blobs[sha])
        target.chmod(0o755 if mode == "100755" else 0o644)
    return written


# ------------------------------------------------------------ check

def check(output, docker):
    image, pin = pins()
    rules = rules_dir()
    head = checkout_head(rules)
    if head != pin["commit"]:
        found = f"at {head[:12]}" if head else "missing"
        raise GateError(f"the Semgrep rules checkout {rules} is {found}, the lock pins {pin['commit'][:12]}; "
                        "run python3 scripts/semgrep-gate.py install")
    if not image_present(docker, image):
        raise GateError(f"the image {image} is not present; run python3 scripts/semgrep-gate.py install")
    started = time.monotonic()
    commit = snapshot()
    with tempfile.TemporaryDirectory(prefix="semgrep-trees-") as work:
        files = write_trees(commit, Path(work))
        trees = {name: Path(work) / name for name in files}
        failed = []
        for name, tree in trees.items():
            shutil.rmtree(output / name, ignore_errors=True)
            print(f"### {name} tree ({files[name]} files)\n", flush=True)
            command = [sys.executable, "-I", str(SCAN), "--rules", str(rules), "--lock", str(ROOT / LOCK),
                       "--source", str(tree),
                       "--output", str(output / name), "--docker", docker, "--pull", "never"]
            run = subprocess.run(command, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
            print(run.stdout.strip() + "\n", flush=True)
            if run.returncode:
                failed.append(name)
    elapsed = time.monotonic() - started
    if failed:
        raise GateError(f"the scan of the {' and '.join(failed)} tree failed ({elapsed:.0f} s); "
                        f"reports in {output}")
    print(f"semgrep gate: {' and '.join(trees)} tree passed in {elapsed:.0f} s (snapshot {commit[:12]})")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("command", nargs="?", choices=("check", "install"), default="check")
    parser.add_argument("--output", type=Path, default=ROOT / "test-results/semgrep-gate")
    parser.add_argument("--docker", default="docker")
    args = parser.parse_args(argv)
    try:
        if args.command == "install":
            install(args.docker)
        else:
            check(args.output.resolve(), args.docker)
        return 0
    except (GateError, REFUSED, subprocess.CalledProcessError, OSError, ValueError, KeyError) as error:
        print(f"semgrep gate: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
