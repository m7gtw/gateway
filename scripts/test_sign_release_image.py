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
import hashlib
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
        python = Path(os.sys.executable).parent
        # The digests the scan jobs stated for the two SBOMs.
        stated = hashlib.sha256(b'{"bomFormat": "CycloneDX"}').hexdigest()
        self.env = {"PATH": f"{bin_}:{python}:/usr/bin:/bin", "COSIGN_LOG": str(self.log), "HOME": str(self.work),
                    "SBOM_AMD64_SHA256": stated, "SBOM_ARM64_SHA256": stated, "SIGN_RETRY_DELAY": "0"}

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
        # The Rekor v2 signing configuration first, then every write uses it.
        self.assertEqual(calls[0][:4], ["signing-config", "create", "--with-default-rekor-v2", "--out"])
        config = calls[0][4]
        self.assertEqual(calls[1], ["sign", "--yes", "--signing-config", config, "--recursive",
                                    "-a", "org.opencontainers.image.version=0.0.1",
                                    "-a", f"org.opencontainers.image.revision={REVISION}", f"{REPOSITORY}@{INDEX}"])
        self.assertEqual(calls[2:4], [
            ["attest", "--yes", "--signing-config", config, "--type", "cyclonedx", "--predicate",
             str(self.work / f"sbom/sbom-linux-{arch}.cdx.json"),
             f"{REPOSITORY}@{digest}"] for arch, digest in (("amd64", AMD64), ("arm64", ARM64))])
        self.assertFalse(Path(config).exists(), "the signing configuration is removed")
        verifies = calls[4:]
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
            # An SBOM that is not the one its scan job stated is never attested.
            ({}, {"CERTIFICATE_IDENTITY": IDENTITY, "SBOM_AMD64_SHA256": "0" * 64}, "sbom-linux-amd64.cdx.json differs"),
            ({}, {"CERTIFICATE_IDENTITY": IDENTITY, "SBOM_ARM64_SHA256": "0" * 64}, "sbom-linux-arm64.cdx.json differs"),
            ({}, {"CERTIFICATE_IDENTITY": IDENTITY, "SBOM_ARM64_SHA256": ""}, "SBOM_ARM64_SHA256"),
            ({}, {"CERTIFICATE_IDENTITY": IDENTITY, "SBOM_AMD64_SHA256": "x"}, "sbom-linux-amd64.cdx.json differs"),
        ]
        for args, env, message in cases:
            with self.subTest(args=args, env=env):
                result = self.run_script(**args, **env)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(message, result.stderr)
                self.assertEqual(self.calls(), [])

    def test_a_failing_sigstore_write_is_retried_then_succeeds(self):
        # The first two signatures fail, as a transparency log answering 500 does.
        count = self.work / "count"
        cosign = self.work / "bin/cosign"
        cosign.write_text('#!/bin/sh\nprintf "%s\\037" "$@" >> "$COSIGN_LOG"\nprintf "\\n" >> "$COSIGN_LOG"\n'
                          f'if [ "$1" = sign ]; then n=$(cat {count} 2>/dev/null || echo 0); n=$((n + 1)); echo $n > {count}; '
                          '[ $n -le 2 ] && exit 1; fi\nexit 0\n')
        result = self.run_script(CERTIFICATE_IDENTITY=IDENTITY)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual([c[0] for c in self.calls()].count("sign"), 3)
        self.assertIn("cosign sign failed (attempt 2 of 6)", result.stderr)

    def test_a_write_that_keeps_failing_gives_up_after_the_attempts(self):
        cosign = self.work / "bin/cosign"
        cosign.write_text('#!/bin/sh\nprintf "%s\\037" "$@" >> "$COSIGN_LOG"\nprintf "\\n" >> "$COSIGN_LOG"\n'
                          '[ "$1" = sign ] && exit 7\nexit 0\n')
        result = self.run_script(CERTIFICATE_IDENTITY=IDENTITY, SIGN_ATTEMPTS="3")
        self.assertEqual(result.returncode, 7)
        self.assertIn("cosign sign failed 3 times; giving up", result.stderr)
        calls = [c[0] for c in self.calls()]
        self.assertEqual(calls.count("sign"), 3)
        self.assertNotIn("attest", calls)
        for bad in ("0", "x", "-1"):
            with self.subTest(attempts=bad):
                result = self.run_script(CERTIFICATE_IDENTITY=IDENTITY, SIGN_ATTEMPTS=bad)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("SIGN_ATTEMPTS", result.stderr)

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
        # The pinned cosign, the signature with its SBOM attestations, and the
        # provenance in up to three tries with a wait before each retry. The
        # scan's SBOMs are downloaded before the push, for the release files
        # too, so that step is no longer one of them.
        self.assertEqual(len(gated), 7)
        self.assertTrue(any("pattern: release-scan-*" in step for step in steps[:push]))
        # A step runs behind the switch, or only after a gated try failed: a
        # skipped try has no failed outcome, so a retry never runs unswitched.
        ran = set()
        for step in gated:
            retry = re.search(r"if: steps\.(image-provenance-[12])\.outcome == 'failure'", step)
            if retry:
                self.assertIn(retry.group(1), ran, step.splitlines()[0])
            else:
                self.assertIn("if: steps.signing.outputs.sign == 'true'", step, step.splitlines()[0])
            ident = re.match(r"id: (\S+)", step)
            if ident:
                ran.add(ident.group(1))
        self.assertIn("continue-on-error: true", gated[2])
        self.assertNotIn("continue-on-error", gated[-1], "the last try fails the job")
        self.assertTrue(any("scripts/sign-release-image.sh" in step for step in gated))
        self.assertTrue(any("actions/attest-build-provenance@" in step for step in gated))
        for step in steps[:push + 1]:
            self.assertNotIn("cosign", step.split("run:", 1)[-1] if "run:" in step else "")
        # Both visibilities, the event's and the live one, must say public.
        self.assertIn('[ "$EVENT_VISIBILITY" = public ] && [ "$live" = public ]', steps[switch])
        self.assertIn("CERTIFICATE_IDENTITY: ${{ github.server_url }}/${{ github.workflow_ref }}", publish)

    def test_each_image_sbom_is_attested_from_the_digest_its_scan_leg_stated(self):
        # The pull request's scan legs state them; the build record carries
        # them to the tag's evidence job, whose outputs the publish job reads.
        scan = publish_job((ROOT / ".github/workflows/ci.yml").read_text(encoding="utf-8"))["release-scan"]
        # One output per leg: a leg sets only its own, so neither replaces the other's.
        for archive in ("linux-amd64", "linux-arm64"):
            self.assertIn(f"sbom-{archive}-sha256: ${{{{ steps.scan.outputs.sbom-{archive}-sha256 }}}}", scan)
        self.assertIn('image_sbom=$(sha256sum < "$RUNNER_TEMP/evidence/sbom-$ARCHIVE.cdx.json" | cut -d\' \' -f1)', scan)
        self.assertIn('echo "sbom-$ARCHIVE-sha256=$image_sbom" >> "$GITHUB_OUTPUT"', scan)
        steps = re.split(r"(?m)^      - ", self.jobs["publish"])[1:]
        sign = next(step for step in steps if "scripts/sign-release-image.sh" in step)
        self.assertIn("SBOM_AMD64_SHA256: ${{ needs.evidence.outputs.sbom-linux-amd64-sha256 }}", sign)
        self.assertIn("SBOM_ARM64_SHA256: ${{ needs.evidence.outputs.sbom-linux-arm64-sha256 }}", sign)
        record = publish_job((ROOT / ".github/workflows/ci.yml").read_text(encoding="utf-8"))["release-build"]
        for arch in ("amd64", "arm64"):
            self.assertIn(f"SBOM_{arch.upper()}_SHA256: ${{{{ needs.release-scan.outputs.sbom-linux-{arch}-sha256 }}}}", record)


if __name__ == "__main__":
    unittest.main(verbosity=1)
