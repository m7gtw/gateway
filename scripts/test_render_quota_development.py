#!/usr/bin/env python3
import importlib.util
from pathlib import Path
import tempfile
import os
import re
import shutil
import subprocess
import sys
from unittest import mock
import unittest

ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location("quota_profile", ROOT / "scripts/render-quota-development.py")
profile = importlib.util.module_from_spec(spec)
spec.loader.exec_module(profile)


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

    def test_drifted_base_and_symlink_fail_before_render(self):
        with self.assertRaises(ValueError):
            profile.development_config("features:\n  quota_management: false\n")
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            (root / "kustomization.yaml").symlink_to(ROOT / "kustomization.yaml")
            with self.assertRaises(ValueError):
                profile.render(root)

    def test_duplicate_and_nonboolean_flags_are_denied(self):
        base = (ROOT / "config/gateway.yaml").read_text()
        for drift in (
            base + "\nextra:\n  budget_limits: true\n",
            base.replace("  budget_limits: true", "  budget_limits: true trailing", 1),
            base.replace("  budget_limits: true", '  budget_limits: "true"', 1),
        ):
            with self.assertRaises(ValueError):
                profile.development_config(drift)

    def test_total_bound_fails_before_kustomize(self):
        with mock.patch.object(profile, "MAX_TOTAL_BYTES", 16), mock.patch.object(profile.subprocess, "run") as execution:
            with self.assertRaises(ValueError):
                profile.render(ROOT)
            execution.assert_not_called()

    def test_remote_refs_and_other_generators_fail_before_execution(self):
        base = (ROOT / "kustomization.yaml").read_bytes()
        profile.validate_kustomization(base)
        for drift in (
            base.replace(b"deploy/base/gateway.yaml", b"https://example.invalid/base"),
            base + b"generators:\n  - exec-plugin.yaml\n",
            base.replace(b"gateway.yaml=config/gateway.yaml", b"gateway.yaml=../secret"),
            base.replace(b"namespace: m7gtw", b"namespace: other"),
        ):
            with self.subTest(drift=drift), self.assertRaises(ValueError):
                profile.validate_kustomization(drift)
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            (root / "kustomization.yaml").write_bytes(base + b"resources: [https://example.invalid/base]\n")
            with mock.patch.object(profile.subprocess, "run") as execution:
                with self.assertRaises(ValueError):
                    profile.render(root)
                execution.assert_not_called()

    def test_parent_symlink_fifo_and_oversize_are_denied(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            (root / "config").symlink_to(ROOT / "config", target_is_directory=True)
            with self.assertRaises(ValueError):
                profile.public_input(root, "config/gateway.yaml")
            fifo = root / "fifo"
            os.mkfifo(fifo)
            with self.assertRaises(ValueError):
                profile.public_input(root, "fifo")
            (root / "oversized").write_bytes(b"x" * (profile.MAX_INPUT_BYTES + 1))
            with self.assertRaises(ValueError):
                profile.public_input(root, "oversized")
            (root / "regular").write_bytes(b"public")
            self.assertEqual(b"public", profile.public_input(root, "regular"))

    def test_cli_does_not_accept_kubectl_options_or_abbreviations(self):
        for option in ("--context=other", "--kubeconfig=/tmp/secret", "--chec"):
            result = subprocess.run([sys.executable, str(ROOT / "scripts/render-quota-development.py"), option], capture_output=True, text=True)
            self.assertEqual(2, result.returncode)
            self.assertIn("unrecognized arguments", result.stderr)

    @unittest.skipUnless(shutil.which("kubectl"), "kubectl required for real render")
    def test_real_render_is_deterministic_and_references_hashed_configmaps(self):
        with mock.patch.object(profile.subprocess, "run", wraps=subprocess.run) as execution:
            first = profile.render(ROOT)
            second = profile.render(ROOT)
        self.assertEqual(first, second)
        for call in execution.call_args_list:
            self.assertEqual(["kubectl", "kustomize"], call.args[0][:2])
            self.assertEqual(3, len(call.args[0]))
        names = set(re.findall(r"name: ((?:gateway-config|otel-config)-[a-z0-9]+)", first))
        # Only the gateway's: the example Collector is an opt-in component.
        self.assertEqual(1, len(names))
        for name in names:
            self.assertGreaterEqual(first.count("name: " + name), 2)
        self.assertNotIn("kind: Secret", first)
        for flag in profile.FLAGS:
            self.assertIn("  " + flag + ": true", first)


if __name__ == "__main__":
    unittest.main()
