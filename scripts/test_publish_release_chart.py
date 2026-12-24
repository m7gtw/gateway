"""The release publishes the Helm chart beside the image:
the packaged chart carries the release version and points at the release
image by default, and the release workflow runs the script after the image."""
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
SCRIPT = ROOT / "scripts/publish-release-chart.sh"
WORKFLOW = ROOT / ".github/workflows/deliver.yml"


class ReleaseWorkflow(unittest.TestCase):
    def test_the_chart_is_pushed_after_the_image(self):
        text = WORKFLOW.read_text()
        image = text.index("scripts/publish-release-image.sh")
        chart = text.index("scripts/publish-release-chart.sh")
        self.assertLess(image, chart)
        self.assertIn("helm registry login ghcr.io", text)
        sign = text.index("Sign and verify the Helm chart by digest")
        self.assertLess(chart, sign)
        chart_signing = text[sign:text.index("Sign the release files", sign)]
        self.assertIn("CERTIFICATE_IDENTITY: ${{ github.server_url }}/${{ github.workflow_ref }}", chart_signing)
        self.assertIn('cosign verify --certificate-identity "$CERTIFICATE_IDENTITY"', chart_signing)


@unittest.skipUnless(shutil.which("helm"), "helm is not installed")
class PackagedChart(unittest.TestCase):
    def test_version_and_image_defaults(self):
        with tempfile.TemporaryDirectory() as out:
            run = subprocess.run(["sh", str(SCRIPT), "Example", "1.2.3", out, "--dry-run"],
                                 capture_output=True, text=True, cwd=ROOT)
            self.assertEqual(run.returncode, 0, run.stderr)
            chart = Path(out) / "gateway-1.2.3.tgz"
            with tarfile.open(chart) as tar:
                values = tar.extractfile("gateway/values.yaml").read().decode()
                meta = tar.extractfile("gateway/Chart.yaml").read().decode()
            self.assertIn("  repository: ghcr.io/example/gateway\n", values)
            self.assertIn('  tag: ""\n', values)
            self.assertIn("releaseWorkflow: https://github.com/m7gtw/gateway/.github/workflows/deliver.yml", values)
            self.assertIn("version: 1.2.3", meta)
            self.assertIn("appVersion: 1.2.3", meta)
        # The repository's own chart keeps the local image.
        self.assertIn("  tag: local\n", (ROOT / "deploy/helm/gateway/values.yaml").read_text())

    def test_refuses_a_non_release_version(self):
        with tempfile.TemporaryDirectory() as out:
            run = subprocess.run(["sh", str(SCRIPT), "example", "latest", out, "--dry-run"],
                                 capture_output=True, text=True, cwd=ROOT)
            self.assertEqual(run.returncode, 2)

    def test_verification_pins_main_with_a_version_prefixed_image_tag(self):
        run = subprocess.run(
            ["helm", "template", "gateway", "deploy/helm/gateway", "--debug", "--render-subchart-notes",
             "--set", "image.repository=ghcr.io/m7gtw/gateway", "--set", "image.tag=v0.1.10",
             "--set", "imageVerification.policy=kyverno"],
            capture_output=True, text=True, cwd=ROOT)
        self.assertEqual(run.returncode, 0, run.stderr)
        self.assertIn(
            r"subjectRegExp: '^https://github\.com/m7gtw/gateway/\.github/workflows/deliver\.yml@refs/heads/main$'",
            run.stdout)
        notes = subprocess.run(
            ["helm", "install", "gateway", "deploy/helm/gateway", "--dry-run=client",
             "--set", "image.repository=ghcr.io/m7gtw/gateway", "--set", "image.tag=v0.1.10"],
            capture_output=True, text=True, cwd=ROOT)
        self.assertEqual(notes.returncode, 0, notes.stderr)
        self.assertIn("--certificate-identity 'https://github.com/m7gtw/gateway/.github/workflows/deliver.yml@refs/heads/main'",
                      notes.stdout)
        self.assertIn("-a org.opencontainers.image.version=0.1.10", notes.stdout)
        self.assertIn("ghcr.io/m7gtw/gateway:v0.1.10", notes.stdout)
        self.assertIn("--source-ref refs/heads/main", notes.stdout)


if __name__ == "__main__":
    unittest.main()
