#!/usr/bin/env python3
"""The files a fixer changed in /src, for the launcher to copy back.

Runs in the runner with no network, after `pre` or `fix` (scripts/sandbox.py).
Reads on stdin the JSON map {path: sha256} of every file the launcher sent;
writes /src/.sandbox-out/fixes.tar with every file Git does not ignore whose
content differs from what was sent, or that was not sent at all. Regular
files only: a symlink a fixer left is reported and not packed (the launcher
refuses anything but a regular file anyway). A sent file now gone is listed
in the archive's .sandbox/deleted, never deleted on the host by itself.

Standard library and git only. SANDBOX_SOURCE overrides /src (tests).
"""
import hashlib
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tarfile

SOURCE = Path(os.environ.get("SANDBOX_SOURCE", "/src"))
OUT = SOURCE / ".sandbox-out"
LIMIT = 64 * 1024 * 1024


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def main():
    sent = json.load(sys.stdin)
    listed = subprocess.run(["git", "-C", str(SOURCE), "ls-files", "-z", "--cached", "--others", "--exclude-standard"],
                            capture_output=True, check=True).stdout.decode("utf-8", "surrogateescape").split("\0")
    changed, skipped = [], []
    for rel in sorted(p for p in set(listed) if p and not p.startswith(".sandbox")):
        path = SOURCE / rel
        if path.is_symlink():
            if rel not in sent:
                skipped.append(rel)
            continue
        if not path.is_file():
            continue
        if sent.get(rel) != digest(path):
            changed.append(rel)
    deleted = sorted(rel for rel in sent if not (SOURCE / rel).exists() and not (SOURCE / rel).is_symlink())
    # The launcher refuses an archive past 64 MiB; refuse it here first.
    if sum((SOURCE / rel).stat().st_size for rel in changed) > LIMIT:
        print(f"fixes: {len(changed)} changed files hold more than {LIMIT // 1048576} MiB; nothing is packed", file=sys.stderr)
        sys.exit(1)
    OUT.mkdir(exist_ok=True)
    with tarfile.open(OUT / "fixes.tar", "w", format=tarfile.PAX_FORMAT) as archive:
        for rel in changed:
            archive.add(str(SOURCE / rel), arcname=rel, recursive=False)
        data = "\n".join(deleted).encode()
        info = tarfile.TarInfo(".sandbox/deleted")
        info.size = len(data)
        archive.addfile(info, io.BytesIO(data))
    for rel in skipped:
        print(f"fixes: {rel} is a new symlink; not copied back", file=sys.stderr)
    print(f"fixes: {len(changed)} file(s) changed, {len(deleted)} gone")


if __name__ == "__main__":
    main()
