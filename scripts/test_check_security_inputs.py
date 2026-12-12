#!/usr/bin/env python3
"""Counterexamples for scripts/check-security-inputs.py, offline."""
import importlib.util
import io
import json
import os
import shutil
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("check_security_inputs", ROOT / "scripts/check-security-inputs.py")
checker = importlib.util.module_from_spec(spec)
spec.loader.exec_module(checker)
FILES = ("scripts/security-inputs.lock.json", "scripts/security-scan.sh", "scripts/install-security-tools.sh",
         "scripts/security_capture.py", ".gitleaks.toml", ".trivyignore.yaml", "scripts/check-licenses/main.go", "scripts/check-licenses/policy.json",
         "scripts/security_secrets.py", "web/.npmrc",
         "scripts/security_replay.py", "scripts/replay-security-inputs.py",
         "scripts/dead-code.sh", "scripts/dead-code-allow.txt", "scripts/test-support-packages.txt",
         # The Compose rules and exceptions, and the Helm scan profiles.
         ".compose-exceptions.yaml", "scripts/check-compose.py", "internal/composecheck/check.go",
         "internal/composecheck/exceptions.go", "deploy/helm/security-scan/bundled.yaml",
         "deploy/helm/security-scan/external.yaml",
         # The rest of the Compose verdict: offline document builder and command.
         "scripts/offline_bundle.py", "cmd/composecheck/main.go", "internal/lazyregexp/lazyregexp.go",
         # The workflow lint and its accepted findings.
         "scripts/check-workflows.py", ".zizmor-exceptions.yaml",
         # The reader of the release archives the binaries check scans.
         "scripts/release-assets/catalog.go", "scripts/release-assets/pack.go", "scripts/release-assets/verify.go",
         "scripts/release-assets/finalize.go", "scripts/release-assets/main.go", "scripts/release-assets/README.txt.tmpl",
         # The malicious-packages check, which owns the shape of its snapshot pin.
         "scripts/check-malicious-packages.py")
# What only one of the two repositories pins (the documentation site's npm
# settings, where the site is built) comes from the checker's own list.
FILES += tuple(rel for rel in checker.REQUIRED_POLICIES if rel not in FILES)


class CheckSecurityInputs(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        for rel in FILES:
            (self.root / rel).parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(ROOT / rel, self.root / rel)

    def tearDown(self):
        self.tmp.cleanup()

    def lock(self):
        return json.loads((self.root / checker.LOCK).read_text())

    def write_lock(self, lock):
        (self.root / checker.LOCK).write_text(json.dumps(lock, indent=2))

    def edit(self, rel, old, new):
        path = self.root / rel
        text = path.read_text()
        self.assertIn(old, text)
        path.write_text(text.replace(old, new, 1))

    def errors(self):
        return "\n".join(checker.check(self.root))

    def test_repository_inputs_are_pinned(self):
        self.assertEqual(checker.check(ROOT), [])
        self.assertEqual(self.errors(), "")

    def test_moving_or_inexact_tool_versions_fail(self):
        for value in ("latest", "v1.1", "v1.1.4-rc", "^v1.1.4", ""):
            lock = self.lock()
            lock["tools"]["govulncheck"]["version"] = value
            self.write_lock(lock)
            self.assertIn("govulncheck: version", self.errors(), value)
        lock = json.loads((ROOT / checker.LOCK).read_text())
        lock["tools"]["trivy"]["version"] = "v0.76.1"
        self.write_lock(lock)
        self.assertIn("trivy: version", self.errors())

    def test_missing_checksums_and_platform_digests_fail(self):
        lock = self.lock()
        del lock["tools"]["gosec"]["sum"]
        lock["tools"]["syft"]["archives"].pop("linux/arm64")
        lock["tools"]["trivy"]["archives"]["darwin/arm64"]["sha256"] = "ABC"
        self.write_lock(lock)
        text = self.errors()
        self.assertIn("gosec: a Go tool has exactly", text)
        self.assertIn("gosec: sum is not a Go module checksum", text)
        self.assertIn("syft: archives must cover exactly", text)
        self.assertIn("trivy darwin/arm64: sha256 is not", text)
        lock = self.lock()
        lock["tools"]["zizmor"]["archives"]["linux/amd64"]["file"] = "../zizmor.tar.gz"
        lock["tools"]["zizmor"]["url"] = "https://github.com/zizmorcore/zizmor/releases/download/latest"
        self.write_lock(lock)
        text = self.errors()
        self.assertIn("zizmor linux/amd64: archive file must be a bare name", text)
        self.assertIn("zizmor: url must be https and name the pinned version", text)

    def test_unlisted_scanner_and_installer_drift_fail(self):
        self.edit("scripts/security-scan.sh", "for tool in govulncheck", "for tool in semgrep govulncheck")
        self.edit("scripts/install-security-tools.sh", "GOSEC=v2.30.0", "GOSEC=v2.31.0")
        text = self.errors()
        self.assertIn("security-scan.sh runs", text)
        self.assertIn("GOSEC=v2.31.0 does not match", text)

    def test_installer_must_verify_against_the_lock(self):
        self.edit("scripts/install-security-tools.sh", 'go_check deadcode "$DEADCODE"\n', "")
        self.edit("scripts/install-security-tools.sh", '"golang.org/x/vuln/cmd/govulncheck@$GOVULNCHECK"',
                  '"golang.org/x/vuln/cmd/govulncheck@latest"')
        self.edit("scripts/install-security-tools.sh", "lock=scripts/security-inputs.lock.json",
                  "sums=trivy_checksums.txt")
        text = self.errors()
        self.assertIn("deadcode module checksum is not checked", text)
        self.assertIn("govulncheck is not installed as", text)
        self.assertIn("uses @latest or trusts a downloaded checksum file", text)

    def test_rule_set_drift_fails_until_repinned(self):
        self.edit(".gitleaks.toml", "\n", "\n# widened exception\n")
        self.assertIn(".gitleaks.toml: changed since it was pinned", self.errors())
        with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
            self.assertEqual(checker.main(["--root", str(self.root), "--write-policy-digests"]), 0)
        self.assertEqual(self.errors(), "")

    def test_required_policies_and_capture_binding(self):
        lock = self.lock()
        del lock["policies"][".trivyignore.yaml"]
        lock["policies"]["scripts/missing.yaml"] = "0" * 64
        self.write_lock(lock)
        text = self.errors()
        self.assertIn("required policy .trivyignore.yaml is not pinned", text)
        self.assertIn("policy scripts/missing.yaml does not exist", text)
        self.edit("scripts/security_capture.py", '"scripts/check-licenses/main.go",', "")
        self.assertIn("INPUTS does not bind policy scripts/check-licenses/main.go", self.errors())

    def test_advisory_sources_must_match_the_capture_and_never_carry_data(self):
        self.edit("scripts/security_capture.py", 'mirror.gcr.io/aquasec/trivy-db:2', 'ghcr.io/aquasecurity/trivy-db:2')
        self.assertIn("TRIVY_DATABASE is not the lock's trivy_db source", self.errors())
        lock = self.lock()
        lock["advisories"]["go_vulndb"]["pin"] = "latest"
        self.write_lock(lock)
        self.assertIn("advisory go_vulndb needs source and pin publication_manifest", self.errors())

    def test_capture_module_map_and_lock_shape(self):
        self.edit("scripts/security_capture.py", '"golang.org/x/vuln"', '"golang.org/x/vulnfork"')
        self.assertIn("GO_TOOLS does not name", self.errors())
        (self.root / checker.LOCK).write_text('{"schema": 1, "schema": 1}')
        self.assertIn("invalid JSON", self.errors())
        (self.root / checker.LOCK).write_text('{"schema": 2, "tools": {}}')
        self.assertIn("schema must be 1", self.errors())

    def test_implicit_scanner_config_and_required_policies(self):
        for rel, body in ((".trivyignore", "CVE-2099-0001\n"), ("trivy.yaml", "ignore-unfixed: true\n"),
                          ("internal/x/staticcheck.conf", 'checks = ["-U1000"]\n')):
            (self.root / rel).parent.mkdir(parents=True, exist_ok=True)
            (self.root / rel).write_text(body)
            self.assertIn(f"{rel}: scanner configuration loaded implicitly is not pinned", self.errors())
            (self.root / rel).unlink()
        self.edit("web/.npmrc", "save-exact=true", "save-exact=true\nomit=dev")
        self.assertIn("web/.npmrc: changed since it was pinned", self.errors())
        lock = json.loads((ROOT / checker.LOCK).read_text())
        del lock["policies"]["scripts/security_secrets.py"]
        self.write_lock(lock)
        self.assertIn("required policy scripts/security_secrets.py is not pinned", self.errors())

    def test_write_policy_digests_refuses_a_missing_policy(self):
        lock = self.lock()
        lock["policies"]["scripts/gone.yaml"] = "0" * 64
        self.write_lock(lock)
        with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()) as err:
            self.assertEqual(checker.main(["--root", str(self.root), "--write-policy-digests"]), 1)
        self.assertIn("scripts/gone.yaml: does not exist", err.getvalue())

    def stamped(self, tools, names, swap=None):
        """A tools directory of symlinks with the stamp the installer would write."""
        target = self.root / "tools"
        if target.exists():
            shutil.rmtree(target)
        target.mkdir()
        for name in names:
            os.symlink(tools / (swap or {}).get(name, name), target / name)
        lock = self.lock()
        stamp = {"tools_sha256": checker.tools_fingerprint(lock),
                 "binaries": {n: checker.digest(target / n) for n in names}}
        (target / checker.STAMP).write_text(json.dumps(stamp))
        return target

    def test_installed_tools_must_be_the_verified_pinned_ones(self):
        tools = Path(os.environ.get("SECURITY_TOOLS", str(Path.home() / ".cache/m7gtw-tooling/bin")))
        names = list(self.lock()["tools"])
        if not all((tools / name).is_file() for name in names) or not shutil.which("go"):
            if os.environ.get("SECURITY_INPUTS_REQUIRE_TOOLS"):
                self.fail("pinned security tools are required")
            self.skipTest("SKIP installed-tool identity: pinned security tools not installed")
        good = self.stamped(tools, names)
        self.assertEqual(checker.check_installed(self.root, good), [])
        # A binary replaced after installation no longer matches the stamp.
        (good / "syft").unlink()
        (good / "syft").write_text('#!/bin/sh\necho \'{"version":"1.55.0"}\'\n')
        self.assertIn("syft: differs from the binary the installer verified",
                      "\n".join(checker.check_installed(self.root, good)))
        # A stamp that agrees with a wrong binary still fails the identity checks.
        wrong = self.stamped(tools, names, swap={"govulncheck": "gosec", "syft": "trivy"})
        text = "\n".join(checker.check_installed(self.root, wrong))
        self.assertIn("govulncheck: is not golang.org/x/vuln@v1.9.0", text)
        self.assertIn("syft: ", text)
        # Missing binaries, missing stamps and stamps of other pins fail closed.
        (wrong / "staticcheck").unlink()
        self.assertIn("staticcheck: not installed", "\n".join(checker.check_installed(self.root, wrong)))
        (wrong / checker.STAMP).write_text(json.dumps({"tools_sha256": "0" * 64, "binaries": {}}))
        self.assertIn("installed for other tool pins", "\n".join(checker.check_installed(self.root, wrong)))
        (wrong / checker.STAMP).unlink()
        self.assertIn("missing or invalid", "\n".join(checker.check_installed(self.root, wrong)))

    def test_named_go_tools_are_identified_without_the_stamp(self):
        # The dead code check of every gate mode proves its two tools.
        self.assertIn("gosec: not installed; run scripts/install-security-tools.sh",
                      "\n".join(checker.check_go_tools(self.root, self.root / "nowhere", ["gosec"])))
        self.assertIn("trivy: not a Go tool pinned", "\n".join(checker.check_go_tools(self.root, self.root, ["trivy"])))
        tools = Path(os.environ.get("SECURITY_TOOLS", str(Path.home() / ".cache/m7gtw-tooling/bin")))
        names = ["deadcode", "staticcheck"]
        if not all((tools / name).is_file() for name in names) or not shutil.which("go"):
            if os.environ.get("SECURITY_INPUTS_REQUIRE_TOOLS"):
                self.fail("pinned security tools are required")
            self.skipTest("SKIP installed-tool identity: deadcode and staticcheck not installed")
        self.assertEqual(checker.check_go_tools(self.root, tools, names), [])
        target = self.root / "swapped"
        target.mkdir()
        os.symlink(tools / "staticcheck", target / "deadcode")
        self.assertIn("deadcode: is not golang.org/x/tools@v0.52.0", "\n".join(checker.check_go_tools(self.root, target, ["deadcode"])))
        with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()) as err:
            self.assertEqual(checker.main(["--root", str(self.root), "--tools", str(target), "--only", "deadcode"]), 1)
        self.assertIn("with the pinned checksum", err.getvalue())

    def test_named_release_tool_is_the_stamped_binary_at_its_version(self):
        # The workflow lint of every gate mode proves zizmor this way.
        self.assertIn("gosec: not a release tool pinned", "\n".join(checker.check_release_tools(
            self.root, self.stamped(self.root, []), ["gosec"])))
        tools = Path(os.environ.get("SECURITY_TOOLS", str(Path.home() / ".cache/m7gtw-tooling/bin")))
        names = list(self.lock()["tools"])
        if not all((tools / name).is_file() for name in names):
            if os.environ.get("SECURITY_INPUTS_REQUIRE_TOOLS"):
                self.fail("pinned security tools are required")
            self.skipTest("SKIP installed-tool identity: pinned security tools not installed")
        good = self.stamped(tools, names)
        self.assertEqual(checker.check_release_tools(self.root, good, ["zizmor"]), [])
        with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
            self.assertEqual(checker.main(["--root", str(self.root), "--tools", str(good), "--only", "zizmor",
                                           "--only", "deadcode"]), 0)
        # Another binary under its name: not the stamped one.
        (good / "zizmor").unlink()
        os.symlink(tools / "syft", good / "zizmor")
        self.assertIn("zizmor: differs from the binary the installer verified",
                      "\n".join(checker.check_release_tools(self.root, good, ["zizmor"])))
        # A stamped binary that reports another version.
        wrong = self.stamped(tools, names, swap={"zizmor": "syft"})
        self.assertIn("zizmor: ", "\n".join(checker.check_release_tools(self.root, wrong, ["zizmor"])))
        (wrong / checker.STAMP).unlink()
        self.assertIn("missing or invalid", "\n".join(checker.check_release_tools(self.root, wrong, ["zizmor"])))


if __name__ == "__main__":
    unittest.main()
