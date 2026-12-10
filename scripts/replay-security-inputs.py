#!/usr/bin/env python3
"""Offline security verdict from one captured publication bundle.

Exit 0: every check passed with the network denied. 1: a check found
something, or the replay could not produce a verdict (integrity, drift,
unknown exit, denied network not proven). 2: usage. 4: a comparison run
(--network allow) passed; it is never a ship verdict. The report is written
to --output; raw scanner output and source content are never printed.
"""

import argparse
import os
from pathlib import Path
import signal
import sys

from security_replay import ReplayError, replay
from test_process import Cancellation, RunCancelled


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--bundle", type=Path, required=True, help="test-results/security-inputs/<publication>")
    parser.add_argument("--root", type=Path, default=Path(__file__).resolve().parent.parent)
    parser.add_argument("--output", type=Path, default=Path("test-results/security"))
    parser.add_argument("--tools", type=Path, default=Path(os.environ.get(
        "SECURITY_TOOLS", str(Path.home() / ".cache/m7gtw-tooling/bin"))))
    parser.add_argument("--modcache", type=Path, help="module cache to use instead of a fresh private download")
    parser.add_argument("--image-archive", type=Path, help="docker save / OCI archive of the image to scan")
    parser.add_argument("--image-sha256", help="SHA-256 of --image-archive")
    parser.add_argument("--release-assets", type=Path,
                        help="directory of release assets (scripts/build-release-binaries.sh) whose binaries to scan")
    parser.add_argument("--release-assets-sha256", help="SHA-256 of its SHA256SUMS")
    parser.add_argument("--release-arch", choices=("amd64", "arm64"), help="the architecture whose binaries to scan")
    parser.add_argument("--scope", choices=("all", "artifacts"), default="all",
                        help="artifacts: only the source SBOM, the image and the binaries (the release workflow)")
    parser.add_argument("--network", choices=("deny", "allow"), default="deny",
                        help="allow only to compare evidence; a ship verdict is always deny")
    args = parser.parse_args()
    if (args.image_archive is None) != (args.image_sha256 is None):
        parser.error("--image-archive and --image-sha256 go together")
    if len({args.release_assets is None, args.release_assets_sha256 is None, args.release_arch is None}) != 1:
        parser.error("--release-assets, --release-assets-sha256 and --release-arch go together")
    cancellation = Cancellation()
    for signum in (signal.SIGINT, signal.SIGTERM):
        signal.signal(signum, cancellation.request)
    try:
        report = replay(args.root, args.bundle, args.tools, args.output, modcache=args.modcache,
                        image=args.image_archive, image_sha256=args.image_sha256,
                        assets=args.release_assets, assets_sha256=args.release_assets_sha256,
                        assets_arch=args.release_arch,
                        network=args.network, cancellation=cancellation, scope=args.scope)
    except RunCancelled as error:
        print("security replay cancelled; no ship verdict", file=sys.stderr)
        return 128 + error.signum
    except ReplayError as error:
        print("security replay failed: " + str(error) + "; no ship verdict", file=sys.stderr)
        return 1
    except Exception:
        print("security replay failed; raw diagnostics suppressed; no ship verdict", file=sys.stderr)
        return 1
    for name, check in report["checks"].items():
        print(f"{name}: {check['verdict']} (evidence {check['evidence_sha256'][:16]})")
    label = "ship verdict" if report["network"] == "deny" else "comparison run, not a ship verdict"
    print(f"security replay {report['verdict']} for {report['publication']} "
          f"(manifest {report['manifest_sha256'][:16]}, network {report['network']}; {label})")
    if report["verdict"] != "pass":
        return 1
    return 0 if report["network"] == "deny" else 4


if __name__ == "__main__":
    sys.exit(main())
