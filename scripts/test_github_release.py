#!/usr/bin/env python3
"""Contracts of scripts/github-release.py: what a release needs before it is
built, the page's body, and the gh calls, against a stand-in gh."""
import contextlib
import hashlib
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
    def test_a_release_tag_passes_with_nothing_written_before_it(self):
        (self.root / "release/notes/v1.2.3.md").unlink()
        (self.root / "CHANGELOG.md").write_text("## [Unreleased]\n")
        self.assertEqual(module.check(self.root, "v1.2.3"), "1.2.3")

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
            self.assertEqual(module.main(["check", "--tag", "1.2.3", "--root", str(self.root)]), 1)
        self.assertEqual(out.getvalue(), "1.2.3\n")
        self.assertIn("is not a release tag", err.getvalue())


class Notes(Fixture):
    def test_the_notes_file_then_the_version_s_section_then_unreleased(self):
        self.assertEqual(module.notes(self.root, "v1.2.3"), NOTES)
        (self.root / "release/notes/v1.2.3.md").unlink()
        self.assertEqual(module.notes(self.root, "v1.2.3"), "- x\n")
        # Nothing prepared: what the tagged commit has under [Unreleased],
        # never another version's section.
        (self.root / "CHANGELOG.md").write_text("## [Unreleased]\n\n### Added\n\n- y\n\n## [1.2.30] - 2026-12-05\n\n- z\n")
        self.assertEqual(module.notes(self.root, "v1.2.3"), "### Added\n\n- y\n")
        (self.root / "CHANGELOG.md").write_text("## [Unreleased]\n\n## [1.2.2] - 2026-12-01\n\n- old\n")
        self.assertIn("No change is recorded", module.notes(self.root, "v1.2.3"))


class Body(Fixture):
    def test_a_merge_release_states_only_the_entries_added_since_the_last_release(self):
        (self.root / "CHANGELOG.md").write_text("## [Unreleased]\n\n### Added\n\n- old\n- new\n\n### Fixed\n\n- fix\n")
        previous = "## [Unreleased]\n\n### Added\n\n- old\n\n## [1.2.2] - 2026-12-01\n"
        self.assertEqual(module.body(self.root, "v1.2.3", unreleased=True, previous=previous),
                         "### Added\n\n- new\n\n### Fixed\n\n- fix\n")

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

    def test_without_a_notes_file_the_change_log_is_the_body(self):
        (self.root / "release/notes/v1.2.3.md").unlink()
        self.run_create("missing")
        self.assertEqual((self.root / "sent.md").read_text().split("\n", 1)[0], "- x")


IDENTITY = "https://github.com/m7gtw/gateway/.github/workflows/deliver.yml@refs/heads/main"
FILES = {"SHA256SUMS": b"sums\n", "m7gtw-1.2.3-linux-amd64.tar.gz": b"archive\n",
         "m7gtw-1.2.3-openapi.yaml": b"openapi: 3.1.0\n", "m7gtw-1.2.3-sbom.cdx.json": b"{}\n"}
SIGNATURES = {"SHA256SUMS.sigstore.json": b"{}", "m7gtw-1.2.3-linux-amd64.tar.gz.sigstore.json": b"{}"}


class Assets(Create):
    """The release's files: listed in the body, attached by the same call."""

    def with_assets(self, signed=True, mutate=None):
        files = dict(FILES, **(SIGNATURES if signed else {}))
        self.assets = self.root / "assets"
        self.assets.mkdir(exist_ok=True)
        for name, data in files.items():
            (self.assets / name).write_bytes(data)
        record = json.loads(self.record.read_text())
        record["assets"] = {"signed": signed, "files": [
            {"name": n, "sha256": hashlib.sha256(d).hexdigest(), "size": len(d)} for n, d in sorted(files.items())]}
        if signed:
            record["assets"]["certificate_identity"] = IDENTITY
        if mutate:
            mutate(record["assets"])
        self.record.write_text(json.dumps(record))

    def test_body_lists_each_file_and_the_verification_commands(self):
        self.with_assets()
        text = module.body(self.root, "v1.2.3", self.record, "m7gtw/gateway")
        self.assertTrue(text.startswith(NOTES))
        self.assertLess(text.index("## Digests"), text.index("## Downloads"))
        for name, data in FILES.items():
            self.assertIn(f"| `{name}` | `{hashlib.sha256(data).hexdigest()}` |", text)
        # Signatures are attached, not listed as downloads.
        self.assertNotIn("| `SHA256SUMS.sigstore.json`", text)
        self.assertIn("sha256sum --check --ignore-missing SHA256SUMS", text)
        self.assertIn("cosign verify-blob --bundle SHA256SUMS.sigstore.json \\\n"
                      f"  --certificate-identity {IDENTITY} \\\n"
                      "  --certificate-oidc-issuer https://token.actions.githubusercontent.com SHA256SUMS\n", text)
        self.assertIn("gh attestation verify m7gtw-1.2.3-linux-amd64.tar.gz --repo m7gtw/gateway"
                      " --signer-workflow m7gtw/gateway/.github/workflows/deliver.yml --source-ref refs/heads/main", text)
        self.assertIn("(https://m7gtw.com/docs/start/install-binary/)", text)

    def test_a_historical_record_keeps_its_tag_identity(self):
        identity = "https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/v1.2.3"
        self.with_assets(mutate=lambda assets: assets.update(certificate_identity=identity))
        text = module.body(self.root, "v1.2.3", self.record, "m7gtw/gateway")
        self.assertIn(f"--certificate-identity {identity}", text)
        self.assertIn("--signer-workflow m7gtw/gateway/.github/workflows/release.yml --source-ref refs/tags/v1.2.3", text)

    def test_unsigned_files_say_so_and_show_no_signature_command(self):
        self.with_assets(signed=False)
        text = module.body(self.root, "v1.2.3", self.record, "m7gtw/gateway")
        self.assertIn("sha256sum --check", text)
        self.assertIn("not signed", text)
        self.assertNotIn("cosign", text)
        self.assertNotIn("gh attestation", text)

    def test_a_record_without_files_keeps_the_earlier_body(self):
        text = module.body(self.root, "v1.2.3", self.record, "m7gtw/gateway")
        self.assertNotIn("## Downloads", text)
        self.assertTrue(text.rstrip().endswith("|"))

    def test_create_attaches_exactly_the_recorded_files(self):
        self.with_assets()
        self.run_create("missing", record=self.record, assets_dir=self.assets)
        create = self.calls()[-1]
        attached = create.split(" --latest ", 1)[1].split(" ")
        self.assertEqual(attached, [str(self.assets / n) for n in sorted({**FILES, **SIGNATURES})])
        self.assertEqual((self.root / "sent.md").read_text(),
                         module.body(self.root, "v1.2.3", self.record, "m7gtw/gateway"))

    def test_a_record_that_differs_from_the_stated_digest_refuses_before_any_call(self):
        self.with_assets()
        stated = hashlib.sha256(self.record.read_bytes()).hexdigest()
        for other in ("0" * 64, "", stated.upper(), "sha256:" + stated):
            with self.assertRaisesRegex(module.Refused, "differs from the digest the publish job stated"):
                self.run_create("missing", record=self.record, assets_dir=self.assets, record_sha256=other)
        with self.assertRaisesRegex(module.Refused, "differs from the digest the publish job stated"):
            self.run_create("missing", record=self.root / "absent.json", assets_dir=self.assets, record_sha256=stated)
        with self.assertRaisesRegex(module.Refused, "--record-sha256 needs --record"):
            self.run_create("missing", record_sha256=stated)
        self.assertEqual(self.calls(), [])
        self.run_create("missing", record=self.record, assets_dir=self.assets, record_sha256=stated)
        self.assertTrue(self.calls()[-1].startswith("release create v1.2.3"))
        # One byte more in the record, and the same call refuses.
        self.record.write_text(self.record.read_text() + "\n")
        with self.assertRaisesRegex(module.Refused, "differs from the digest the publish job stated"):
            self.run_create("missing", record=self.record, assets_dir=self.assets, record_sha256=stated)

    def test_files_and_record_go_together(self):
        self.with_assets()
        with self.assertRaisesRegex(module.Refused, "go together"):
            self.run_create("missing", record=self.record)
        record = json.loads(self.record.read_text())
        del record["assets"]
        self.record.write_text(json.dumps(record))
        with self.assertRaisesRegex(module.Refused, "go together"):
            self.run_create("missing", record=self.record, assets_dir=self.assets)
        with self.assertRaisesRegex(module.Refused, "go together"):
            self.run_create("missing", assets_dir=self.assets)
        self.assertEqual(self.calls(), [])

    def test_a_directory_that_differs_from_the_record_refuses_before_any_call(self):
        cases = [
            (lambda d: (d / "m7gtw-1.2.3-openapi.yaml").write_bytes(b"openapi: 3.1.1\n"), "differs from the digest"),
            (lambda d: (d / "m7gtw-1.2.3-openapi.yaml").write_bytes(b"x"), "not the recorded file"),
            (lambda d: (d / "m7gtw-1.2.3-openapi.yaml").unlink(), "differ from the record"),
            (lambda d: (d / "stray.txt").write_text("x"), "differ from the record: stray.txt"),
        ]
        for change, message in cases:
            with self.subTest(message=message):
                self.with_assets()
                change(self.assets)
                with self.assertRaisesRegex(module.Refused, message):
                    self.run_create("missing", record=self.record, assets_dir=self.assets)
                for path in self.assets.iterdir():
                    path.unlink()
        self.with_assets()
        with self.assertRaisesRegex(module.Refused, "no such directory"):
            self.run_create("missing", record=self.record, assets_dir=self.root / "absent")
        self.assertFalse(any(c.startswith("release create") for c in self.calls()))

    def test_a_malformed_file_list_refuses(self):
        mutations = [
            lambda a: a["files"].clear(),
            lambda a: a["files"][0].update(sha256="short"),
            lambda a: a["files"][0].update(name="../SHA256SUMS"),
            lambda a: a["files"][0].update(size=0),
            lambda a: a["files"].append(dict(a["files"][0])),
            lambda a: a.update(files=[f for f in a["files"] if f["name"] != "SHA256SUMS"]),
            lambda a: a.update(signed=False),
            lambda a: a.update(signed="yes"),
            lambda a: a.update(files=[f for f in a["files"] if f["name"] != "SHA256SUMS.sigstore.json"]),
            lambda a: a.update(certificate_identity="https://github.com/m7gtw/gateway/.github/workflows/ci.yml@refs/heads/main"),
            lambda a: a.pop("certificate_identity"),
            lambda a: a.pop("files"),
        ]
        for index, mutate in enumerate(mutations):
            with self.subTest(mutation=index):
                self.with_assets(mutate=mutate)
                with self.assertRaises(module.Refused):
                    module.body(self.root, "v1.2.3", self.record, "m7gtw/gateway")


if __name__ == "__main__":
    unittest.main()
