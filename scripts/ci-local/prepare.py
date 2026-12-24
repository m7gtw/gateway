#!/usr/bin/env python3
"""Fills /src from the tar stream scripts/sandbox.py sends on stdin.

Runs in the runner with no network. The stream holds .sandbox/meta.json (mode
sync, the only one), an optional .sandbox/history.bundle (the commits the
volume lacks) and tree/<path> for every file of the working tree.

/src is a checkout of the change, kept between runs like a workstation's.
HEAD, origin/main (the base) and the tags are set from the meta; every file
of the stream is written with its time from the host, so Go's test cache
sees an unchanged file as unchanged; a file /src holds that the stream does
not (and Git does not ignore) is removed. Ignored output, such as
node_modules, stays.

Standard library and git only. SANDBOX_SOURCE overrides /src (tests).
"""
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile

SOURCE = Path(os.environ.get("SANDBOX_SOURCE", "/src"))


def git(*args, check=True, **kw):
    result = subprocess.run(["git", "-C", str(SOURCE), *args], capture_output=True, text=True, **kw)
    if check and result.returncode:
        raise SystemExit(f"prepare: git {' '.join(args)} failed: {result.stderr.strip()[-400:]}")
    return result.stdout


def write_member(archive, member, target):
    if target.is_symlink() or target.is_file():
        target.unlink()
    elif target.is_dir():
        shutil.rmtree(target)
    target.parent.mkdir(parents=True, exist_ok=True)
    if member.issym():
        target.symlink_to(member.linkname)
        return
    if not member.isfile():
        raise SystemExit(f"prepare: {member.name} is not a file")
    with archive.extractfile(member) as data, open(target, "wb") as out:
        shutil.copyfileobj(data, out)
    os.chmod(target, 0o755 if member.mode & 0o100 else 0o644)
    os.utime(target, (member.mtime, member.mtime))


def main():
    work = Path(tempfile.mkdtemp(prefix="prepare-"))
    meta, bundle, written = None, None, set()
    with tarfile.open(fileobj=sys.stdin.buffer, mode="r|") as archive:
        for member in archive:
            name = member.name
            if name == ".sandbox/meta.json":
                meta = json.load(archive.extractfile(member))
                if meta.get("mode") != "sync":
                    raise SystemExit(f"prepare: unknown mode {meta.get('mode')!r}")
            elif name == ".sandbox/history.bundle":
                bundle = work / "history.bundle"
                with archive.extractfile(member) as data, open(bundle, "wb") as out:
                    shutil.copyfileobj(data, out)
            elif name.startswith("tree/"):
                rel = name[len("tree/"):]
                if meta is None or meta["mode"] != "sync" or rel.startswith("/") or ".." in Path(rel).parts or rel.split("/")[0] == ".git":
                    raise SystemExit(f"prepare: refusing member {name}")
                write_member(archive, member, SOURCE / rel)
                written.add(rel)
            else:
                raise SystemExit(f"prepare: unexpected member {name}")
    if meta is None:
        raise SystemExit("prepare: no meta in the stream")
    if not (SOURCE / ".git").is_dir():
        # A new volume. One that holds another tree's checkout is a
        # repository already: the bundle brings what it lacks, and the stray
        # files of the other tree are removed below.
        subprocess.run(["git", "init", "--quiet", "--initial-branch=sandbox", str(SOURCE)], check=True)
    if bundle is not None:
        # Every tip the bundle names (HEAD among them, which refs/* misses).
        heads = [line.split()[1] for line in git("bundle", "list-heads", str(bundle)).splitlines() if line.strip()]
        specs = [f"+{name}:refs/sandbox-incoming/{index}" for index, name in enumerate(heads)]
        if specs:
            git("fetch", "--quiet", "--no-tags", str(bundle), *specs)
    for ref, sha in (("refs/heads/sandbox", meta["head"]), ("refs/remotes/origin/main", meta["base"]),
                     *((f"refs/tags/{name}", sha) for name, sha in meta["tags"].items())):
        if subprocess.run(["git", "-C", str(SOURCE), "cat-file", "-e", sha], capture_output=True).returncode:
            raise SystemExit(f"prepare: {sha[:12]} ({ref}) is not in the volume's repository after the bundle")
        git("update-ref", ref, sha)
    git("symbolic-ref", "HEAD", "refs/heads/sandbox")
    for line in git("for-each-ref", "--format=%(refname)", "refs/sandbox-incoming", "refs/tags").splitlines():
        if line.startswith("refs/sandbox-incoming/") or line[len("refs/tags/"):] not in meta["tags"]:
            git("update-ref", "-d", line)
    git("read-tree", "refs/heads/sandbox")
    # What /src holds that the working tree does not: removed, unless Git
    # ignores it (build output, dependencies).
    listed = git("ls-files", "-z", "--cached", "--others", "--exclude-standard").split("\0")
    stray = [p for p in listed if p and p not in written and ((SOURCE / p).is_file() or (SOURCE / p).is_symlink())]
    for rel in stray:
        (SOURCE / rel).unlink()
    git("update-index", "-q", "--refresh", check=False)
    changed = git("status", "--porcelain", "--untracked-files=all").splitlines()
    print(f"prepare: {len(written)} files at {SOURCE}, {len(stray)} stray removed; HEAD {meta['head'][:12]}, "
          f"origin/main {meta['base'][:12]} ({meta.get('base_name', 'base')}), {len(changed)} paths differ from HEAD")
    shutil.rmtree(work, ignore_errors=True)
    return 0


if __name__ == "__main__":
    sys.exit(main())
