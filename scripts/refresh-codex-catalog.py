#!/usr/bin/env python3
"""Vendor or check the Codex CLI's bundled model catalog.

The gateway answers the Codex CLI model picker with the client's own entry
for a model that catalog knows, so it ships a copy of the open-source Codex
repository's `codex-rs/models-manager/models.json` and `prompt.md`, with the
repository's LICENSE and NOTICE (Apache-2.0), under
internal/gateway/third_party/codex/. SOURCE.json records where each file came
from and its sha256.

  --check                     verify the vendored files against SOURCE.json
                              (offline; run by the Go tests too)
  --tag rust-vX.Y.Z --commit SHA
                              download the four files at that commit (the
                              tag's commit, so the copy is immutable) and
                              rewrite SOURCE.json

Refresh with a recent CLI release, then run the Go tests: entries newer than
the requesting client (minimal_client_version) are translated instead.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import re
import sys
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
VENDOR = ROOT / "internal" / "gateway" / "third_party" / "codex"
SOURCE = VENDOR / "SOURCE.json"
REPOSITORY = "https://github.com/openai/codex"
RAW = "https://raw.githubusercontent.com/openai/codex/{commit}/{path}"
FILES = {
    "models.json": "codex-rs/models-manager/models.json",
    "prompt.md": "codex-rs/models-manager/prompt.md",
    "LICENSE": "LICENSE",
    "NOTICE": "NOTICE",
}
MAX_BYTES = 4 << 20


def sha256(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def check() -> int:
    try:
        source = json.loads(SOURCE.read_text(encoding="utf-8"))
    except (OSError, ValueError) as e:
        print(f"refresh-codex-catalog: cannot read {SOURCE}: {e}", file=sys.stderr)
        return 1
    failures = 0
    recorded = source.get("files", {})
    if sorted(recorded) != sorted(FILES):
        print(f"refresh-codex-catalog: SOURCE.json lists {sorted(recorded)}, expected {sorted(FILES)}", file=sys.stderr)
        failures += 1
    for name, entry in recorded.items():
        try:
            got = sha256((VENDOR / name).read_bytes())
        except OSError as e:
            print(f"refresh-codex-catalog: {name}: {e}", file=sys.stderr)
            failures += 1
            continue
        if got != entry.get("sha256"):
            print(f"refresh-codex-catalog: {name} sha256 {got} does not match SOURCE.json {entry.get('sha256')}", file=sys.stderr)
            failures += 1
    if failures:
        return 1
    print(f"refresh-codex-catalog: {len(recorded)} vendored files match {source.get('tag')} ({source.get('commit')})")
    return 0


def fetch(url: str) -> bytes:
    # A connection cut short can end in a clean EOF, so the body must match
    # Content-Length; a short read is retried, never vendored.
    for attempt in range(3):
        data = b""
        with urllib.request.urlopen(url, timeout=30) as response:  # noqa: S310 - fixed https origin
            expected = int(response.headers.get("Content-Length") or -1)
            while len(data) <= MAX_BYTES:
                chunk = response.read(65536)
                if not chunk:
                    break
                data += chunk
        if len(data) > MAX_BYTES:
            raise SystemExit(f"refresh-codex-catalog: {url} is larger than {MAX_BYTES} bytes")
        if expected == len(data):
            return data
        print(f"refresh-codex-catalog: {url} returned {len(data)} of {expected} bytes (attempt {attempt + 1})", file=sys.stderr)
    raise SystemExit(f"refresh-codex-catalog: {url} could not be downloaded completely")


def refresh(tag: str, commit: str) -> int:
    if not re.fullmatch(r"rust-v[0-9]+\.[0-9]+\.[0-9]+", tag) or not re.fullmatch(r"[0-9a-f]{40}", commit):
        print("refresh-codex-catalog: --tag must be rust-vX.Y.Z and --commit a 40-character sha", file=sys.stderr)
        return 2
    downloaded = {name: fetch(RAW.format(commit=commit, path=path)) for name, path in FILES.items()}
    catalog = json.loads(downloaded["models.json"])
    if not isinstance(catalog.get("models"), list) or not all(isinstance(m.get("slug"), str) for m in catalog["models"]):
        print("refresh-codex-catalog: models.json has no models[].slug list", file=sys.stderr)
        return 1
    VENDOR.mkdir(parents=True, exist_ok=True)
    for name, data in downloaded.items():
        (VENDOR / name).write_bytes(data)
    source = {
        "repository": REPOSITORY,
        "license": "Apache-2.0",
        "tag": tag,
        "commit": commit,
        "files": {
            name: {"path": path, "url": RAW.format(commit=commit, path=path), "sha256": sha256(downloaded[name])}
            for name, path in FILES.items()
        },
    }
    SOURCE.write_text(json.dumps(source, indent=2) + "\n", encoding="utf-8")
    print(f"refresh-codex-catalog: vendored {len(catalog['models'])} models from {tag} ({commit})")
    return check()


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--check", action="store_true")
    parser.add_argument("--tag")
    parser.add_argument("--commit")
    args = parser.parse_args()
    if args.check:
        return check()
    if args.tag and args.commit:
        return refresh(args.tag, args.commit)
    parser.print_usage(sys.stderr)
    return 2


if __name__ == "__main__":
    sys.exit(main())
