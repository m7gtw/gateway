#!/usr/bin/env python3
"""The release signature's wiring, without cosign or a registry.

scripts/sign-release-image.sh runs with a recording stand-in for cosign: the
keyless path signs the index by digest with --recursive and both annotations,
attests each platform's SBOM on that platform's digest, and verifies every
signature with the exact identity and issuer; its refusals hold. The release
workflow is read as text: only the publish job may request an OIDC token, and
every signing step is behind the public-repository switch. The real cosign
path is the local rehearsal (scripts/rehearse-release-signing.sh).
"""
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
SCRIPT = ROOT / "scripts/sign-release-image.sh"
WORKFLOW = ROOT / ".github/workflows/release.yml"
INDEX = "sha256:" + "1" * 64
AMD64 = "sha256:" + "2" * 64
ARM64 = "sha256:" + "3" * 64
REVISION = "a" * 40
IDENTITY = "https://github.com/owner/repo/.github/workflows/release.yml@refs/tags/v0.0.1"
ISSUER = "https://token.actions.githubusercontent.com"
REPOSITORY = "ghcr.io/owner/gateway"


class Script(unittest.TestCase):
    def setUp(self):
        self.work = Path(tempfile.mkdtemp(prefix="sign-release-"))
        self.addCleanup(lambda: subprocess.run(["rm", "-rf", str(self.work)], check=True))
        (self.work / "image").mkdir()
        (self.work / "image/image.json").write_text(json.dumps({
            "index_digest": INDEX,
            "platforms": {"linux/amd64": {"manifest_digest": AMD64}, "linux/arm64": {"manifest_digest": ARM64}}}))
        (self.work / "sbom").mkdir()
        for arch in ("amd64", "arm64"):
            (self.work / f"sbom/sbom-linux-{arch}.cdx.json").write_text('{"bomFormat": "CycloneDX"}')
        bin_ = self.work / "bin"
        bin_.mkdir()
        self.log = self.work / "cosign.log"
        cosign = bin_ / "cosign"
        # One line per call: the arguments, separated by a unit separator.
        cosign.write_text('#!/bin/sh\nprintf "%s\\037" "$@" >> "$COSIGN_LOG"\nprintf "\\n" >> "$COSIGN_LOG"\n')
        cosign.chmod(0o755)
        self.env = {"PATH": f"{bin_}:/usr/bin:/bin", "COSIGN_LOG": str(self.log), "HOME": str(self.work)}

    def run_script(self, repository=REPOSITORY, version="0.0.1", revision=REVISION, sboms=None, **env):
        return subprocess.run(["sh", str(SCRIPT), str(self.work / "image"), repository, version, revision,
                               str(sboms or self.work / "sbom")],
                              env=self.env | env, capture_output=True, text=True, timeout=60)

    def calls(self):
        if not self.log.exists():
            return []
        return [line.rstrip("\x1f").split("\x1f") for line in self.log.read_text().splitlines()]

    def test_keyless_signs_attests_and_verifies_by_digest(self):
        result = self.run_script(CERTIFICATE_IDENTITY=IDENTITY)
        self.assertEqual(result.returncode, 0, result.stderr)
        calls = self.calls()
        self.assertEqual(calls[0], ["sign", "--yes", "--recursive",
                                    "-a", "org.opencontainers.image.version=0.0.1",
                                    "-a", f"org.opencontainers.image.revision={REVISION}", f"{REPOSITORY}@{INDEX}"])
        self.assertEqual(calls[1:3], [
            ["attest", "--yes", "--type", "cyclonedx", "--predicate", str(self.work / f"sbom/sbom-linux-{arch}.cdx.json"),
             f"{REPOSITORY}@{digest}"] for arch, digest in (("amd64", AMD64), ("arm64", ARM64))])
        verifies = calls[3:]
        self.assertEqual(len(verifies), 5)
        pinned = ["--certificate-identity", IDENTITY, "--certificate-oidc-issuer", ISSUER]
        for call, digest in zip(verifies[:3], (INDEX, AMD64, ARM64)):
            self.assertEqual(call, ["verify", "-a", "org.opencontainers.image.version=0.0.1",
                                    "-a", f"org.opencontainers.image.revision={REVISION}",
                                    f"{REPOSITORY}@{digest}", *pinned])
        for call, digest in zip(verifies[3:], (AMD64, ARM64)):
            self.assertEqual(call, ["verify-attestation", "--type", "cyclonedx", f"{REPOSITORY}@{digest}", *pinned])
        # Nothing is ever addressed by tag, and no key is involved.
        for call in calls:
            self.assertFalse(any(arg.startswith(REPOSITORY + ":") for arg in call), call)
            self.assertNotIn("--key", call)

    def test_refusals_sign_nothing(self):
        cases = [
            ({}, {}, "CERTIFICATE_IDENTITY"),
            ({}, {"CERTIFICATE_IDENTITY": IDENTITY.replace("refs/tags/v0.0.1", "refs/heads/main")}, "refs/tags/v0.0.1"),
            ({}, {"CERTIFICATE_IDENTITY": IDENTITY.replace("v0.0.1", "v0.0.2")}, "refs/tags/v0.0.1"),
            ({}, {"CERTIFICATE_IDENTITY": IDENTITY.replace("release.yml", "other.yml")}, "refs/tags/v0.0.1"),
            ({}, {"CERTIFICATE_IDENTITY": IDENTITY, "COSIGN_KEY": "k"}, "keyless"),
            ({"repository": "docker.io/owner/gateway"}, {"CERTIFICATE_IDENTITY": IDENTITY}, "ghcr.io"),
            ({"revision": "abc"}, {"CERTIFICATE_IDENTITY": IDENTITY}, "full commit"),
            ({"version": "0.0.1;x"}, {"CERTIFICATE_IDENTITY": IDENTITY}, "invalid version"),
            ({"repository": "localhost:5000/gateway"}, {}, "COSIGN_KEY"),
            ({"sboms": Path("/nonexistent")}, {"CERTIFICATE_IDENTITY": IDENTITY}, "missing"),
        ]
        for args, env, message in cases:
            with self.subTest(args=args, env=env):
                result = self.run_script(**args, **env)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(message, result.stderr)
                self.assertEqual(self.calls(), [])

    def test_a_failed_verification_fails_the_script(self):
        cosign = self.work / "bin/cosign"
        cosign.write_text('#!/bin/sh\n[ "$1" = verify ] && exit 1\nexit 0\n')
        result = self.run_script(CERTIFICATE_IDENTITY=IDENTITY)
        self.assertNotEqual(result.returncode, 0)


def publish_job(text):
    jobs = re.split(r"(?m)^  (?=[a-z][a-z-]*:\n)", text.split("\njobs:\n", 1)[1])
    return {job.split(":", 1)[0]: job for job in jobs if job.strip()}


class Workflow(unittest.TestCase):
    def setUp(self):
        self.text = WORKFLOW.read_text(encoding="utf-8")
        self.jobs = publish_job(self.text)

    def test_only_publish_may_sign(self):
        self.assertIn("permissions: {}", self.text)
        self.assertNotIn("write-all", self.text)
        for name, job in self.jobs.items():
            for permission in ("id-token: write", "attestations: write"):
                self.assertEqual(permission in job, name == "publish", (name, permission))

    def test_every_signing_step_is_behind_the_switch(self):
        publish = self.jobs["publish"]
        steps = re.split(r"(?m)^      - ", publish)[1:]
        names = [step.splitlines()[0] for step in steps]
        switch = next(i for i, step in enumerate(steps) if step.startswith("id: signing"))
        push = next(i for i, name in enumerate(names) if "Push the scanned index" in name)
        record = next(i for i, step in enumerate(steps) if "name: Record the published digest" in step)
        self.assertLess(switch, push, "the switch runs before anything is pushed")
        gated = steps[push + 1:record]
        self.assertGreaterEqual(len(gated), 4)
        for step in gated:
            self.assertIn("if: steps.signing.outputs.sign == 'true'", step, step.splitlines()[0])
        self.assertTrue(any("scripts/sign-release-image.sh" in step for step in gated))
        self.assertTrue(any("actions/attest-build-provenance@" in step for step in gated))
        for step in steps[:push + 1]:
            self.assertNotIn("cosign", step.split("run:", 1)[-1] if "run:" in step else "")
        # Both visibilities, the event's and the live one, must say public.
        self.assertIn('[ "$EVENT_VISIBILITY" = public ] && [ "$live" = public ]', steps[switch])
        self.assertIn("CERTIFICATE_IDENTITY: ${{ github.server_url }}/${{ github.workflow_ref }}", publish)


if __name__ == "__main__":
    unittest.main(verbosity=1)
