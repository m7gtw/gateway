#!/usr/bin/env python3
"""Contracts of scripts/github-release.py: what a release needs before it is
built, the page's body, and the gh calls, against a stand-in gh."""
import contextlib
import importlib.util
import io
import json
import os
import stat
import tempfile
import unittest
from pathlib import Path

spec = importlib.util.spec_from_file_location("github_release", Path(__file__).with_name("github-release.py"))
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)

NOTES = "The first release.\n\n## Install\n\n```sh\ndocker pull ghcr.io/m7gtw/gateway:1.2.3\n```\n"
INDEX = "sha256:" + "a" * 64
AMD64 = "sha256:" + "b" * 64
ARM64 = "sha256:" + "c" * 64
CHART = "sha256:" + "d" * 64


class Fixture(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.root = Path(self.temp.name).resolve()
        (self.root / "release/notes").mkdir(parents=True)
        (self.root / "release/notes/v1.2.3.md").write_text(NOTES, encoding="utf-8")
        (self.root / "CHANGELOG.md").write_text("# Changelog\n\n## [Unreleased]\n\n## [1.2.3] - 2026-12-05\n\n- x\n")
        self.record = self.root / "release.json"
        self.record.write_text(json.dumps({
            "image": "ghcr.io/m7gtw/gateway:1.2.3", "index_digest": INDEX,
            "platforms": {"linux/amd64": {"manifest_digest": AMD64}, "linux/arm64": {"manifest_digest": ARM64}},
            "chart": {"reference": "oci://ghcr.io/m7gtw/charts/gateway:1.2.3", "digest": CHART}}))

    def tearDown(self):
        self.temp.cleanup()


class Check(Fixture):
    def test_notes_and_changelog_entry_pass(self):
        self.assertEqual(module.check(self.root, "v1.2.3"), "1.2.3")

    def test_missing_or_empty_notes_refuse(self):
        (self.root / "release/notes/v1.2.3.md").write_text("\n \n")
        with self.assertRaisesRegex(module.Refused, "release/notes/v1.2.3.md is missing or empty"):
            module.check(self.root, "v1.2.3")
        (self.root / "release/notes/v1.2.3.md").unlink()
        with self.assertRaisesRegex(module.Refused, "missing or empty"):
            module.check(self.root, "v1.2.3")

    def test_missing_changelog_entry_refuses(self):
        # Only a version heading counts: a mention in prose or a longer version does not.
        (self.root / "CHANGELOG.md").write_text("## [Unreleased]\n\n- prepares 1.2.3\n\n## [1.2.30] - 2026-12-05\n")
        with self.assertRaisesRegex(module.Refused, r"no '## \[1.2.3\]' entry"):
            module.check(self.root, "v1.2.3")
        (self.root / "CHANGELOG.md").unlink()
        with self.assertRaisesRegex(module.Refused, "no '## "):
            module.check(self.root, "v1.2.3")

    def test_tag_forms(self):
        for bad in ("1.2.3", "v1.2", "v1.2.3-beta.1", "v1.2.3-rc.0", "v1.2.3\n", ""):
            with self.subTest(tag=bad), self.assertRaises(module.Refused):
                module.version_of(bad)
        self.assertEqual(module.version_of("v1.2.3-rc.2"), "1.2.3-rc.2")
        with self.assertRaisesRegex(module.Refused, "release candidate"):
            module.version_of("v1.2.3-rc.2", final_only=True)

    def test_command_exit_status(self):
        with contextlib.redirect_stdout(io.StringIO()) as out, contextlib.redirect_stderr(io.StringIO()) as err:
            self.assertEqual(module.main(["check", "--tag", "v1.2.3", "--root", str(self.root)]), 0)
            self.assertEqual(module.main(["check", "--tag", "v9.9.9", "--root", str(self.root)]), 1)
        self.assertEqual(out.getvalue(), "1.2.3\n")
        self.assertIn("release/notes/v9.9.9.md is missing", err.getvalue())


class Body(Fixture):
    def test_body_without_record_is_the_notes_byte_for_byte(self):
        self.assertEqual(module.body(self.root, "v1.2.3"), NOTES)

    def test_body_with_record_appends_every_digest(self):
        text = module.body(self.root, "v1.2.3", self.record)
        self.assertTrue(text.startswith(NOTES))
        for digest in (INDEX, AMD64, ARM64, CHART):
            self.assertIn(f"`{digest}` |", text)
        self.assertIn("| linux/arm64 | `ghcr.io/m7gtw/gateway:1.2.3` |", text)
        self.assertIn("`oci://ghcr.io/m7gtw/charts/gateway:1.2.3`", text)

    def test_incomplete_record_refuses(self):
        data = json.loads(self.record.read_text())
        for mutate in (lambda d: d.pop("chart"), lambda d: d["platforms"].clear(),
                       lambda d: d.update(index_digest="sha256:short")):
            broken = json.loads(json.dumps(data))
            mutate(broken)
            self.record.write_text(json.dumps(broken))
            with self.subTest(record=broken), self.assertRaises(module.Refused):
                module.body(self.root, "v1.2.3", self.record)


class Create(Fixture):
    def setUp(self):
        super().setUp()
        bin_dir = self.root / "bin"
        bin_dir.mkdir()
        self.log = self.root / "gh.log"
        gh = bin_dir / "gh"
        # Logs each call; "release view" answers as $GH_VIEW says; "create"
        # copies the notes file it was given.
        gh.write_text(f"""#!/bin/sh
printf '%s\\n' "$*" >> "{self.log}"
if [ "$1 $2" = "release view" ]; then
  case "$GH_VIEW" in
    exists) echo '{{"tagName":"v1.2.3"}}'; exit 0 ;;
    missing) echo 'release not found' >&2; exit 1 ;;
    *) echo 'HTTP 401: Bad credentials' >&2; exit 1 ;;
  esac
fi
while [ $# -gt 0 ]; do [ "$1" = --notes-file ] && cp "$2" "{self.root}/sent.md"; shift; done
echo https://github.com/m7gtw/gateway/releases/tag/v1.2.3
""")
        gh.chmod(gh.stat().st_mode | stat.S_IXUSR)
        self.env = dict(os.environ, PATH=f"{bin_dir}:{os.environ['PATH']}", GITHUB_REPOSITORY="m7gtw/gateway")

    def run_create(self, view, tag="v1.2.3", **kw):
        old = dict(os.environ)
        os.environ.clear()
        os.environ.update(self.env, GH_VIEW=view)
        try:
            return module.create(self.root, tag, **kw)
        finally:
            os.environ.clear()
            os.environ.update(old)

    def calls(self):
        return self.log.read_text().splitlines() if self.log.exists() else []

    def test_creates_a_verified_tag_release_as_latest_with_the_record(self):
        self.run_create("missing", record=self.record)
        create = self.calls()[-1]
        self.assertTrue(create.startswith("release create v1.2.3 --repo m7gtw/gateway --verify-tag --title m7gtw 1.2.3 --notes-file "))
        self.assertTrue(create.endswith(" --latest"))
        self.assertEqual((self.root / "sent.md").read_text(), module.body(self.root, "v1.2.3", self.record))

    def test_release_candidate_is_a_prerelease_never_latest(self):
        (self.root / "release/notes/v1.2.3-rc.1.md").write_text(NOTES)
        (self.root / "CHANGELOG.md").write_text("## [1.2.3-rc.1] - 2026-12-05\n")
        self.run_create("missing", tag="v1.2.3-rc.1")
        self.assertTrue(self.calls()[-1].endswith("--prerelease --latest=false"))
        with self.assertRaisesRegex(module.Refused, "release candidate"):
            self.run_create("missing", tag="v1.2.3-rc.1", final_only=True)

    def test_existing_release_refuses_before_creating(self):
        with self.assertRaisesRegex(module.Refused, "already exists"):
            self.run_create("exists")
        self.assertFalse(any(c.startswith("release create") for c in self.calls()))

    def test_unknown_state_refuses(self):
        with self.assertRaisesRegex(module.Refused, "cannot tell"):
            self.run_create("error")
        self.assertFalse(any(c.startswith("release create") for c in self.calls()))

    def test_missing_notes_refuse_before_any_call(self):
        (self.root / "release/notes/v1.2.3.md").unlink()
        with self.assertRaisesRegex(module.Refused, "missing or empty"):
            self.run_create("missing")
        self.assertEqual(self.calls(), [])


if __name__ == "__main__":
    unittest.main()
