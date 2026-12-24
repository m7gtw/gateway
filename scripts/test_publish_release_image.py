#!/usr/bin/env python3
"""The package-privacy guard follows the repository's visibility.

scripts/publish-release-image.sh runs from a copy of the scripts directory in
which crane is a recording stand-in and release-image.py's `private` probe is
a stand-in that says whether the package is listed; `verify` is the real one,
on a real two-platform archive. Private repository: the guard runs before and
after the push and a public package stops it before anything is pushed.
Public repository: a public package is expected, the probe is never asked and
the push goes through. No or another visibility stops before any call. The
workflow passes the switch's visibility, which says public only when the
event and the live API both do.
"""
import importlib.util
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
WORKFLOW = ROOT / ".github/workflows/deliver.yml"
spec = importlib.util.spec_from_file_location("test_release_image", Path(__file__).with_name("test_release_image.py"))
fixtures = importlib.util.module_from_spec(spec)
spec.loader.exec_module(fixtures)

PRIVATE_STUB = '''import os, subprocess, sys
from pathlib import Path
if sys.argv[1] == "private":
    with open(os.environ["PROBE_LOG"], "a") as log:
        log.write("private\\n")
    if os.environ.get("PACKAGE_LISTED") == "1":
        print("release-image: the package is public", file=sys.stderr)
        sys.exit(1)
    sys.exit(0)
real = Path(__file__).with_name("release-image.real.py")
sys.exit(subprocess.run([sys.executable, str(real), *sys.argv[1:]]).returncode)
'''

# digest: absent until a push, then the pushed index; push: prints ref@digest.
CRANE_STUB = '''#!/bin/sh
printf '%s\\n' "$*" >> "$CRANE_LOG"
case "$1" in
  digest)
    if [ -f "$CRANE_STATE" ]; then cat "$CRANE_STATE"; exit 0; fi
    echo "Error: GET https://ghcr.io/v2/owner/gateway/manifests/0.0.2: MANIFEST_UNKNOWN: manifest unknown" >&2
    exit 1 ;;
  push) printf '%s\\n' "$EXPECTED" > "$CRANE_STATE"; echo "$3@$EXPECTED" ;;
esac
'''


class Guard(unittest.TestCase):
    def setUp(self):
        self.work = Path(tempfile.mkdtemp(prefix="publish-release-"))
        self.addCleanup(shutil.rmtree, self.work, True)
        scripts = self.work / "tree/scripts"
        scripts.mkdir(parents=True)
        shutil.copy(ROOT / "scripts/publish-release-image.sh", scripts)
        shutil.copy(ROOT / "scripts/release-image.py", scripts / "release-image.real.py")
        (scripts / "release-image.py").write_text(PRIVATE_STUB)
        image = self.work / "image"
        self.digest, _ = fixtures.layout(self.work / "built.oci.tar", [("linux", "amd64"), ("linux", "arm64")])
        module = fixtures.module
        module.split(self.work / "built.oci.tar", image)
        shutil.copy(self.work / "built.oci.tar", image / "image.oci.tar")
        record = json.loads((image / "image.json").read_text())
        record["archive_sha256"] = module.hashlib.sha256((image / "image.oci.tar").read_bytes()).hexdigest()
        (image / "image.json").write_text(json.dumps(record))
        bin_ = self.work / "bin"
        bin_.mkdir()
        (bin_ / "crane").write_text(CRANE_STUB)
        (bin_ / "crane").chmod(0o755)
        self.crane_log, self.probe_log = self.work / "crane.log", self.work / "probe.log"
        self.env = {"PATH": f"{bin_}:{os.environ['PATH']}", "HOME": str(self.work), "TMPDIR": str(self.work), "CRANE_LOG": str(self.crane_log),
                    "CRANE_STATE": str(self.work / "pushed"), "PROBE_LOG": str(self.probe_log), "EXPECTED": self.digest}

    def publish(self, **env):
        return subprocess.run(["sh", str(self.work / "tree/scripts/publish-release-image.sh"), str(self.work / "image"),
                               "ghcr.io/owner/gateway", "0.0.2", self.digest],
                              env=self.env | env, capture_output=True, text=True, timeout=60)

    def lines(self, path):
        return path.read_text().splitlines() if path.exists() else []

    def pushed(self):
        return any(line.startswith("push ") for line in self.lines(self.crane_log))

    def test_private_repository_keeps_the_guard(self):
        result = self.publish(REPOSITORY_VISIBILITY="private")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.splitlines()[-1], self.digest)
        self.assertEqual(self.lines(self.probe_log), ["private", "private"])
        self.assertTrue(self.pushed())

    def test_private_repository_never_pushes_to_a_public_package(self):
        result = self.publish(REPOSITORY_VISIBILITY="private", PACKAGE_LISTED="1")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("the package is public", result.stderr)
        self.assertEqual(self.lines(self.probe_log), ["private"])
        self.assertFalse(self.pushed())
        self.assertEqual(self.lines(self.crane_log), [])

    def test_public_repository_allows_a_public_package(self):
        result = self.publish(REPOSITORY_VISIBILITY="public", PACKAGE_LISTED="1")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.splitlines()[-1], self.digest)
        self.assertEqual(self.lines(self.probe_log), [])
        self.assertTrue(self.pushed())

    def test_unknown_visibility_stops_before_anything(self):
        for env in ({}, {"REPOSITORY_VISIBILITY": ""}, {"REPOSITORY_VISIBILITY": "internal"},
                    {"REPOSITORY_VISIBILITY": "Public"}):
            with self.subTest(env=env):
                result = self.publish(**env)
                self.assertEqual(result.returncode, 2)
                self.assertIn("REPOSITORY_VISIBILITY", result.stderr)
                self.assertEqual(self.lines(self.crane_log), [])
                self.assertEqual(self.lines(self.probe_log), [])


class Workflow(unittest.TestCase):
    def test_push_step_takes_the_switch_visibility(self):
        text = WORKFLOW.read_text(encoding="utf-8")
        steps = re.split(r"(?m)^      - ", text.split("\n  promote:\n", 1)[1])
        switch = next(step for step in steps if step.startswith("id: signing"))
        push = next(step for step in steps if step.startswith("name: Push the scanned index"))
        self.assertIn("REPOSITORY_VISIBILITY: ${{ steps.signing.outputs.visibility }}", push)
        # public only in the branch where both the event and the live API say so.
        both, otherwise = switch.split("else", 1)
        self.assertIn('[ "$EVENT_VISIBILITY" = public ] && [ "$live" = public ]', both)
        self.assertIn('echo "visibility=public"', both)
        self.assertNotIn("visibility=public", otherwise)
        self.assertIn('echo "visibility=private"', otherwise)
        # The live read fails the step (bash -e) rather than defaulting.
        self.assertIn('live=$(gh api "repos/$GITHUB_REPOSITORY" --jq .visibility)', switch)
        self.assertNotIn("|| true", switch)


if __name__ == "__main__":
    unittest.main(verbosity=1)
