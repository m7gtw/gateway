#!/usr/bin/env python3
"""Render a local quota profile from the portable base."""
from pathlib import Path
import argparse
import os
import re
import stat
import subprocess
import sys
import tempfile

FLAGS = (
    "budget_limits", "tpm_limits", "quota_management", "quota_streaming",
    "quota_native_protocols", "quota_embeddings", "quota_media", "quota_finance",
    "quota_video",
)
# Explicit public input list: never stage local credentials, kubeconfig or env.
PUBLIC_INPUTS = (
    "kustomization.yaml", "config/gateway.yaml",
    "deploy/base/namespace.yaml", "deploy/base/gateway.yaml",
    "deploy/datastore/kustomization.yaml", "deploy/datastore/postgres.yaml",
)

# The base Kustomization is deliberately a small fixed profile. New generators,
# remote bases, exec plugins, replacements or patches need an explicit review;
# staging a file allowlist alone would not stop Kustomize fetching remote inputs.
KUSTOMIZATION_LINES = (
    "apiVersion: kustomize.config.k8s.io/v1beta1", "kind: Kustomization",
    "namespace: m7gtw", "resources:",
    # The example Collector is an opt-in component since 2026-11-28; this
    # profile renders the default, without it.
    "- deploy/base/gateway.yaml", "- deploy/datastore",
    "configMapGenerator:", "- name: gateway-config", "files:",
    "- gateway.yaml=config/gateway.yaml",
)
MAX_INPUT_BYTES = 1 << 20
MAX_TOTAL_BYTES = 4 << 20


def public_input(root: Path, relative: str) -> bytes:
    source = root / relative
    for parent in (source, *source.parents):
        if parent == root.parent:
            break
        if parent.is_symlink():
            raise ValueError(f"Public profile input cannot traverse a symlink: {relative}")
    descriptor = os.open(source, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(descriptor, "rb") as stream:
        info = os.fstat(stream.fileno())
        if not stat.S_ISREG(info.st_mode) or info.st_size > MAX_INPUT_BYTES:
            raise ValueError(f"Public profile input must be a bounded regular file: {relative}")
        data = stream.read(MAX_INPUT_BYTES + 1)
        if len(data) > MAX_INPUT_BYTES:
            raise ValueError(f"Public profile input exceeds size limit: {relative}")
        return data


def validate_kustomization(data: bytes) -> None:
    lines = tuple(line.strip() for line in data.decode("utf-8").splitlines()
                  if line.strip() and not line.lstrip().startswith("#"))
    if lines != KUSTOMIZATION_LINES:
        raise ValueError("Base Kustomization changed; review local references and generators before enabling quotas")


def development_config(base: str) -> str:
    for flag in FLAGS:
        if len(re.findall(rf"(?m)^  {flag}\s*:", base)) != 1:
            raise ValueError(f"Default config must declare {flag} exactly once")
        base, count = re.subn(rf"(?m)^(  {flag}: )(?:false|true)(?=[\t ]*(?:#[^\r\n]*)?$)", r"\g<1>true", base)
        if count != 1:
            raise ValueError(f"Default config must set {flag} to a boolean")
    return base


def render(root: Path) -> str:
    with tempfile.TemporaryDirectory(prefix="gateway-quota-profile-") as staging:
        folder = Path(staging)
        total = 0
        for relative in PUBLIC_INPUTS:
            data = public_input(root, relative)
            total += len(data)
            if total > MAX_TOTAL_BYTES:
                raise ValueError("Public profile exceeds total input size limit")
            if relative == "kustomization.yaml":
                validate_kustomization(data)
            target = folder / relative
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(data)
        config = folder / "config/gateway.yaml"
        config.write_text(development_config(config.read_text()))
        return subprocess.run(
            ["kubectl", "kustomize", str(folder)], check=True,
            capture_output=True, text=True, timeout=30,
        ).stdout


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    parser.add_argument("--check", action="store_true", help="Render without printing the manifest")
    args = parser.parse_args()
    try:
        result = render(Path(__file__).resolve().parents[1])
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        print(f"Quota development rendering failed: {error}", file=sys.stderr)
        return 1
    if args.check:
        print("Quota development profile verified (public inputs, explicit flags, Kustomize hashes)")
    else:
        print(result, end="")
    return 0


def _self_test():
    from pathlib import Path
    import sys
    import unittest

    ROOT = Path(__file__).resolve().parents[1]

    profile = sys.modules[__name__]

    class DevelopmentProfileTests(unittest.TestCase):

        def test_only_documented_flags_change(self):
            base = (ROOT / "config/gateway.yaml").read_text()
            disabled = base
            for flag in profile.FLAGS:
                disabled = disabled.replace(f"  {flag}: true", f"  {flag}: false", 1)
            self.assertNotEqual(base, disabled)
            self.assertEqual(base, profile.development_config(disabled))
            self.assertEqual(base, profile.development_config(base))
            self.assertNotIn("deploy/kubernetes/.env.local", profile.PUBLIC_INPUTS)
            self.assertTrue(all(not p.endswith(".env.local") for p in profile.PUBLIC_INPUTS))

        def test_duplicate_and_nonboolean_flags_are_denied(self):
            base = (ROOT / "config/gateway.yaml").read_text()
            for drift in (
                base + "\nextra:\n  budget_limits: true\n",
                base.replace("  budget_limits: true", "  budget_limits: true trailing", 1),
                base.replace("  budget_limits: true", '  budget_limits: "true"', 1),
            ):
                with self.assertRaises(ValueError):
                    profile.development_config(drift)

    suite = unittest.TestSuite([
        DevelopmentProfileTests('test_duplicate_and_nonboolean_flags_are_denied'),
        DevelopmentProfileTests('test_only_documented_flags_change'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    raise SystemExit(main())
