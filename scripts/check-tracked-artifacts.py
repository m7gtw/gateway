#!/usr/bin/env python3
"""Fail when a build output is tracked: an executable or an oversized file.

A 61 MB gateway build was once committed by mistake. Native
executables are recognised by their magic numbers (ELF, Mach-O, PE), never by
name, and any tracked file above MAX_BYTES fails too: the largest legitimate
file, the OpenAPI contract, is about 2 MB. WebAssembly modules the product
embeds are not executables for the host and are allowed. Standard library
only; the list comes from git (tracked plus untracked, not ignored).

Usage: check-tracked-artifacts.py [--root DIR]
"""
import argparse
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
MAX_BYTES = 8 * 1024 * 1024
MAGIC = {
    b"\x7fELF": "ELF executable",
    b"\xfe\xed\xfa\xce": "Mach-O executable",
    b"\xfe\xed\xfa\xcf": "Mach-O executable",
    b"\xce\xfa\xed\xfe": "Mach-O executable",
    b"\xcf\xfa\xed\xfe": "Mach-O executable",
}


def classify(path):
    """Return why a file must not be versioned, or None."""
    try:
        size = path.stat().st_size
        with path.open("rb") as f:
            head = f.read(64)
    except OSError:
        return None
    if head[:4] in MAGIC:
        return MAGIC[head[:4]]
    # A Mach-O universal binary starts with CAFEBABE, as a Java class does; a
    # fat header's architecture count is small, a class file's version is not.
    if head[:4] == b"\xca\xfe\xba\xbe" and len(head) >= 8 and 0 < int.from_bytes(head[4:8], "big") < 20:
        return "Mach-O universal executable"
    if head[:2] == b"MZ" and len(head) >= 64:
        offset = int.from_bytes(head[60:64], "little")
        if 64 <= offset < size:
            with path.open("rb") as f:
                f.seek(offset)
                if f.read(4) == b"PE\0\0":
                    return "PE executable"
    if size > MAX_BYTES:
        return f"larger than {MAX_BYTES // (1024 * 1024)} MiB"
    return None


def versioned_files(root):
    out = subprocess.run(["git", "ls-files", "-z", "-co", "--exclude-standard"], cwd=root,
                         capture_output=True, check=True).stdout
    return [name.decode("utf-8", "surrogateescape") for name in out.split(b"\0") if name]


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", type=Path, default=ROOT)
    args = parser.parse_args(argv)
    files = versioned_files(args.root)
    problems = [(name, why) for name in files if (why := classify(args.root / name))]
    for name, why in problems:
        print(f"{name}: {why}; build outputs are not versioned (add it to .gitignore)", file=sys.stderr)
    if problems:
        return 1
    print(f"no tracked build outputs ({len(files)} files)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
