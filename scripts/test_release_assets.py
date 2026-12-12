#!/usr/bin/env python3
"""Contracts of the release's files, without Go, cosign or GitHub.

scripts/release_assets.py: the archives a release attaches, their checksums,
the SBOM that joins them and the record, with stand-in executables.
scripts/sign-release-assets.sh, with a recording stand-in for cosign: the
keyless path signs each archive and SHA256SUMS into one bundle per file and
verifies each with the exact identity and issuer; its refusals hold. The
release workflow is read as text: the files are built once, checked in every
job against the build job's digest, signed only behind the public-repository
switch and attached by the release-page job. The real build, the real
signatures and the real page body are the rehearsal
(scripts/rehearse-release-binaries.sh).
"""
import contextlib
import hashlib
import io
import json
import os
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest
import zipfile
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_assets as assets  # noqa: E402

ROOT = Path(__file__).resolve().parent.parent
VERSION = "1.2.3"
EPOCH = 1765000000
SBOM = json.dumps({"bomFormat": "CycloneDX", "components": [{"purl": "pkg:golang/example.invalid/m@v1.0.0"}]})


class Fixture(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.dir = Path(self.temp.name).resolve()
        self.root = self.dir / "root"
        for source, _ in assets.NOTICES:
            (self.root / source).parent.mkdir(parents=True, exist_ok=True)
            (self.root / source).write_text("notice " + source + "\n")
        (self.root / "api").mkdir()
        (self.root / "api/openapi.yaml").write_text("openapi: 3.1.0\n")
        self.edition = self.dir / "edition"
        (self.edition / "config").mkdir(parents=True)
        (self.edition / "config/gateway.yaml").write_text("version: 1\n")
        (self.edition / "config/edition-defaults.json").write_text("{}\n")
        self.binaries = self.dir / "binaries"
        for goos, goarch in assets.TARGETS:
            path = self.binaries / f"{goos}-{goarch}" / assets.binary_name(goos)
            path.parent.mkdir(parents=True)
            path.write_bytes(f"executable {goos}/{goarch}\n".encode() * 100)
        self.out = self.dir / "assets"
        self.sbom = self.dir / "sbom.cdx.json"
        self.sbom.write_text(SBOM)

    def tearDown(self):
        self.temp.cleanup()

    def pack(self, out=None, epoch=EPOCH):
        return assets.pack(self.root, self.binaries, self.edition, VERSION, epoch, out or self.out)


class Pack(Fixture):
    def test_writes_the_six_archives_the_contract_and_the_checksums(self):
        digest = self.pack()
        names = sorted(p.name for p in self.out.iterdir())
        self.assertEqual(names, sorted([
            "SHA256SUMS", "m7gtw-1.2.3-openapi.yaml",
            "m7gtw-1.2.3-linux-amd64.tar.gz", "m7gtw-1.2.3-linux-arm64.tar.gz",
            "m7gtw-1.2.3-darwin-amd64.tar.gz", "m7gtw-1.2.3-darwin-arm64.tar.gz",
            "m7gtw-1.2.3-windows-amd64.zip", "m7gtw-1.2.3-windows-arm64.zip"]))
        sums = (self.out / "SHA256SUMS").read_bytes()
        self.assertEqual(digest, hashlib.sha256(sums).hexdigest())
        # The format sha256sum --check reads: digest, two spaces, name.
        for line in sums.decode().splitlines():
            value, name = line.split("  ")
            self.assertEqual(value, hashlib.sha256((self.out / name).read_bytes()).hexdigest())
        self.assertEqual((self.out / "m7gtw-1.2.3-openapi.yaml").read_text(), "openapi: 3.1.0\n")
        listed, found = assets.verify(self.out, VERSION, digest)
        self.assertEqual((len(listed), found), (7, digest))

    def test_archive_members_modes_and_owner(self):
        self.pack()
        top = "m7gtw-1.2.3-linux-arm64"
        with tarfile.open(self.out / (top + ".tar.gz")) as tar:
            infos = {i.name: i for i in tar}
            self.assertEqual(sorted(infos), sorted(f"{top}/{n}" for n in (
                "gateway", "README.txt", "LICENSE", "ee/LICENSE", "config/gateway.yaml",
                "config/edition-defaults.json", "third_party/codex/LICENSE", "third_party/codex/NOTICE",
                "third_party/codex/SOURCE.json")))
            self.assertEqual(infos[f"{top}/gateway"].mode, 0o755)
            self.assertEqual(infos[f"{top}/LICENSE"].mode, 0o644)
            for info in infos.values():
                self.assertEqual((info.uid, info.gid, info.uname, info.gname, info.mtime), (0, 0, "", "", EPOCH))
            self.assertEqual(tar.extractfile(f"{top}/ee/LICENSE").read(), b"notice ee/LICENSE\n")
            readme = tar.extractfile(f"{top}/README.txt").read().decode()
            self.assertIn("m7gtw 1.2.3 for linux/arm64", readme)
            self.assertIn("https://m7gtw.com/docs/start/install-binary/", readme)
        with zipfile.ZipFile(self.out / "m7gtw-1.2.3-windows-amd64.zip") as archive:
            names = archive.namelist()
            self.assertIn("m7gtw-1.2.3-windows-amd64/gateway.exe", names)
            self.assertNotIn("m7gtw-1.2.3-windows-amd64/gateway", names)
            self.assertIn(b"\r\n", archive.read("m7gtw-1.2.3-windows-amd64/README.txt"))
        self.assertEqual(assets.read_binary(self.out / "m7gtw-1.2.3-windows-amd64.zip", VERSION),
                         b"executable windows/amd64\n" * 100)

    def test_same_inputs_give_the_same_bytes(self):
        first = self.pack()
        second = self.pack(self.dir / "again")
        self.assertEqual(first, second)
        # Only the commit time enters the bytes, and it does.
        self.assertNotEqual(first, self.pack(self.dir / "later", EPOCH + 2))

    def test_refusals(self):
        with self.assertRaisesRegex(assets.AssetError, "not a release version"):
            assets.pack(self.root, self.binaries, self.edition, "1.2", EPOCH, self.out)
        (self.binaries / "windows-arm64/gateway.exe").unlink()
        with self.assertRaisesRegex(assets.AssetError, "windows/arm64 executable is missing"):
            self.pack()
        (self.binaries / "windows-arm64/gateway.exe").write_bytes(b"")
        with self.assertRaisesRegex(assets.AssetError, "empty"):
            self.pack(self.dir / "empty")
        (self.binaries / "windows-arm64/gateway.exe").write_bytes(b"x")
        (self.root / "ee/LICENSE").unlink()
        with self.assertRaisesRegex(assets.AssetError, "ee/LICENSE is missing"):
            self.pack(self.dir / "licence")
        (self.root / "ee/LICENSE").write_text("x")
        self.pack(self.dir / "ok")
        with self.assertRaisesRegex(assets.AssetError, "not empty"):
            self.pack(self.dir / "ok")


class Verify(Fixture):
    def setUp(self):
        super().setUp()
        self.digest = self.pack()

    def test_another_digest_of_the_checksums_refuses(self):
        with self.assertRaisesRegex(assets.AssetError, "differs from the digest the build job recorded"):
            assets.verify(self.out, VERSION, "0" * 64)
        with self.assertRaisesRegex(assets.AssetError, "differs from the digest"):
            assets.verify(self.out, VERSION, "not a digest")

    def test_a_changed_missing_or_extra_file_refuses(self):
        target = self.out / "m7gtw-1.2.3-openapi.yaml"
        original = target.read_bytes()
        target.write_bytes(original + b"x")
        with self.assertRaisesRegex(assets.AssetError, "openapi.yaml differs from its line"):
            assets.verify(self.out, VERSION, self.digest)
        target.unlink()
        with self.assertRaisesRegex(assets.AssetError, "exactly the listed files"):
            assets.verify(self.out, VERSION, self.digest)
        target.write_bytes(original)
        (self.out / "extra.txt").write_text("x")
        with self.assertRaisesRegex(assets.AssetError, "exactly the listed files: extra.txt"):
            assets.verify(self.out, VERSION, self.digest)
        (self.out / "extra.txt").unlink()
        os.symlink(target, self.out / "m7gtw-1.2.3-linux-amd64.tar.gz.sigstore.json")
        with self.assertRaisesRegex(assets.AssetError, "not a plain file"):
            assets.verify(self.out, VERSION, self.digest)

    def test_checksums_of_another_version_or_shape_refuse(self):
        with self.assertRaisesRegex(assets.AssetError, "exactly the files of 1.2.4"):
            assets.verify(self.out, "1.2.4")
        sums = self.out / "SHA256SUMS"
        text = sums.read_text()
        for broken in (text + text.splitlines()[0] + "\n", text.replace("  ", " ", 1), text + "../x\n",
                       text.replace("m7gtw-1.2.3-openapi.yaml", "../../etc/passwd")):
            sums.write_text(broken)
            with self.assertRaisesRegex(assets.AssetError, "malformed or repeated"):
                assets.verify(self.out, VERSION)
        sums.unlink()
        with self.assertRaisesRegex(assets.AssetError, "missing"):
            assets.verify(self.out, VERSION)

    def repack(self, name, change):
        """Rewrites one archive and its checksum line, as a tampered build would."""
        path = self.out / name
        entries = []
        with tarfile.open(path) as tar:
            for info in tar:
                entries.append((info, tar.extractfile(info).read() if info.isreg() else None))
        with tarfile.open(path, "w:gz") as tar:
            for info, data in change(entries):
                tar.addfile(info, io.BytesIO(data) if data is not None else None)
        listed, _ = assets.read_sums(self.out)
        listed[name] = assets.sha256_file(path)
        (self.out / "SHA256SUMS").write_text("".join(f"{v}  {k}\n" for k, v in sorted(listed.items())))

    def test_an_archive_with_other_members_refuses_even_with_matching_checksums(self):
        name = "m7gtw-1.2.3-linux-amd64.tar.gz"

        def extra(entries):
            info = tarfile.TarInfo("m7gtw-1.2.3-linux-amd64/install.sh")
            info.size = 1
            return entries + [(info, b"x")]

        def link(entries):
            info = tarfile.TarInfo("m7gtw-1.2.3-linux-amd64/LICENSE")
            info.type, info.linkname = tarfile.SYMTYPE, "/etc/passwd"
            return [e for e in entries if not e[0].name.endswith("/LICENSE") or "/ee/" in e[0].name] + [(info, None)]

        def not_executable(entries):
            for info, _ in entries:
                if info.name.endswith("/gateway"):
                    info.mode = 0o644
            return entries

        for change, message in ((extra, "exactly its members"), (link, "not a plain file"),
                                (not_executable, "exactly its members")):
            with self.subTest(change=change.__name__):
                shutil.rmtree(self.out)
                self.pack()
                self.repack(name, change)
                with self.assertRaisesRegex(assets.AssetError, message):
                    assets.verify(self.out, VERSION)
        (self.out / name).write_bytes(b"not an archive")
        with self.assertRaisesRegex(assets.AssetError, "not a readable archive"):
            assets.read_binary(self.out / name, VERSION)
        with self.assertRaisesRegex(assets.AssetError, "not an archive of 1.2.3"):
            assets.read_binary(self.out / "m7gtw-9.9.9-linux-amd64.tar.gz", VERSION)


class Finalize(Fixture):
    def setUp(self):
        super().setUp()
        self.digest = self.pack()

    def test_adds_the_sbom_once(self):
        with self.assertRaisesRegex(assets.AssetError, "does not list the SBOM"):
            assets.verify(self.out, VERSION, self.digest, final=True)
        final, changed = assets.finalize(self.out, VERSION, self.digest, self.sbom)
        self.assertTrue(changed)
        self.assertNotEqual(final, self.digest)
        self.assertEqual((self.out / "m7gtw-1.2.3-sbom.cdx.json").read_text(), SBOM)
        listed, found = assets.verify(self.out, VERSION, final, final=True)
        self.assertEqual((len(listed), found), (8, final))
        before = {p.name: (p.read_bytes(), p.stat().st_mtime_ns) for p in self.out.iterdir()}
        # A second run, handed the build's digest or the final one, writes nothing.
        for handed in (self.digest, final):
            self.assertEqual(assets.finalize(self.out, VERSION, handed, self.sbom), (final, False))
        self.assertEqual(before, {p.name: (p.read_bytes(), p.stat().st_mtime_ns) for p in self.out.iterdir()})

    def test_refusals_write_nothing(self):
        before = sorted(p.name for p in self.out.iterdir())
        with self.assertRaisesRegex(assets.AssetError, "differs from the digest the build job recorded"):
            assets.finalize(self.out, VERSION, "0" * 64, self.sbom)
        for content in ("{not json", "{}", json.dumps({"bomFormat": "CycloneDX", "components": []}),
                        json.dumps({"bomFormat": "SPDX", "components": [1]})):
            self.sbom.write_text(content)
            with self.assertRaisesRegex(assets.AssetError, "not a CycloneDX SBOM with components"):
                assets.finalize(self.out, VERSION, self.digest, self.sbom)
        self.assertEqual(before, sorted(p.name for p in self.out.iterdir()))

    def test_another_sbom_or_digest_after_the_first_refuses(self):
        assets.finalize(self.out, VERSION, self.digest, self.sbom)
        with self.assertRaisesRegex(assets.AssetError, "differs from the digest the build job recorded"):
            assets.finalize(self.out, VERSION, "0" * 64, self.sbom)
        self.sbom.write_text(SBOM.replace("v1.0.0", "v2.0.0"))
        with self.assertRaisesRegex(assets.AssetError, "already carry another SBOM"):
            assets.finalize(self.out, VERSION, self.digest, self.sbom)


    def test_the_digest_is_checked_before_any_archive_is_opened(self):
        # The publish job parses nothing of an artifact that is not the build's.
        opened = []
        real = assets.archive_members
        assets.archive_members = lambda path: opened.append(path.name) or real(path)
        try:
            for handed in ("0" * 64, "", None):
                with self.assertRaisesRegex(assets.AssetError, "differs from the digest the build job recorded"):
                    assets.finalize(self.out, VERSION, handed, self.sbom)
            self.assertEqual(opened, [])
            final, _ = assets.finalize(self.out, VERSION, self.digest, self.sbom)
            self.assertEqual(len(opened), 6)
            del opened[:]
            with self.assertRaisesRegex(assets.AssetError, "differs from the digest the build job recorded"):
                assets.finalize(self.out, VERSION, "0" * 64, self.sbom)
            self.assertEqual(opened, [])
        finally:
            assets.archive_members = real

    def test_the_sbom_is_the_one_the_scan_job_stated(self):
        stated = hashlib.sha256(SBOM.encode()).hexdigest()
        before = sorted(p.name for p in self.out.iterdir())
        for other in ("0" * 64, "", stated.upper()):
            with self.assertRaisesRegex(assets.AssetError, "differs from the digest the scan job stated"):
                assets.finalize(self.out, VERSION, self.digest, self.sbom, other)
        self.assertEqual(before, sorted(p.name for p in self.out.iterdir()))
        final, changed = assets.finalize(self.out, VERSION, self.digest, self.sbom, stated)
        self.assertTrue(changed)
        # A second run is held to the same digest.
        self.assertEqual(assets.finalize(self.out, VERSION, self.digest, self.sbom, stated), (final, False))
        with self.assertRaisesRegex(assets.AssetError, "differs from the digest the scan job stated"):
            assets.finalize(self.out, VERSION, self.digest, self.sbom, "0" * 64)
        # The command line always needs it.
        result = subprocess.run([sys.executable, "-I", str(ROOT / "scripts/release_assets.py"), "finalize", "--assets",
                                 str(self.out), "--version", VERSION, "--sums-sha256", self.digest, "--sbom",
                                 str(self.sbom)], capture_output=True, text=True, timeout=60)
        self.assertEqual(result.returncode, 2)
        self.assertIn("--sbom-sha256", result.stderr)


class Record(Fixture):
    def setUp(self):
        super().setUp()
        self.digest = self.pack()

    def test_needs_the_final_assets_and_lists_every_file(self):
        with self.assertRaisesRegex(assets.AssetError, "does not list the SBOM"):
            assets.record(self.out, VERSION)
        assets.finalize(self.out, VERSION, self.digest, self.sbom)
        unsigned = assets.record(self.out, VERSION)
        self.assertEqual(len(unsigned), 9)
        self.assertEqual([f["name"] for f in unsigned], sorted(f["name"] for f in unsigned))
        for entry in unsigned:
            path = self.out / entry["name"]
            self.assertEqual((entry["sha256"], entry["size"]),
                             (hashlib.sha256(path.read_bytes()).hexdigest(), path.stat().st_size))
        signed = assets.signed_names(VERSION)
        self.assertEqual(len(signed), 7)
        self.assertIn("SHA256SUMS", signed)
        self.assertNotIn("m7gtw-1.2.3-openapi.yaml", signed)
        (self.out / (signed[0] + ".sigstore.json")).write_text("{}")
        with self.assertRaisesRegex(assets.AssetError, "signatures are incomplete"):
            assets.record(self.out, VERSION)
        for name in signed:
            (self.out / (name + ".sigstore.json")).write_text("{}")
        self.assertEqual(len(assets.record(self.out, VERSION)), 16)
        (self.out / "m7gtw-1.2.3-openapi.yaml.sigstore.json").write_text("{}")
        with self.assertRaisesRegex(assets.AssetError, "exactly the listed files"):
            assets.record(self.out, VERSION)


class CommandLine(Fixture):
    def run_main(self, *argv):
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            code = assets.main([str(a) for a in argv])
        return code, out.getvalue(), err.getvalue()

    def test_exit_status_and_output(self):
        code, out, _ = self.run_main("pack", "--root", self.root, "--binaries", self.binaries, "--edition",
                                     self.edition, "--version", VERSION, "--epoch", EPOCH, "--out", self.out)
        digest = out.strip()
        self.assertEqual((code, len(digest)), (0, 64))
        self.assertEqual(self.run_main("verify", "--assets", self.out, "--version", VERSION,
                                       "--sums-sha256", digest)[0], 0)
        code, out, err = self.run_main("verify", "--assets", self.out, "--version", VERSION, "--final")
        self.assertEqual((code, out), (1, ""))
        self.assertIn("release-assets: SHA256SUMS does not list the SBOM", err)
        code, out, err = self.run_main("finalize", "--assets", self.out, "--version", VERSION,
                                       "--sums-sha256", digest, "--sbom", self.sbom,
                                       "--sbom-sha256", hashlib.sha256(SBOM.encode()).hexdigest())
        self.assertEqual(code, 0)
        self.assertIn("1 added, 0 changed, 0 removed", err)
        final = out.strip()
        code, out, err = self.run_main("finalize", "--assets", self.out, "--version", VERSION,
                                       "--sums-sha256", digest, "--sbom", self.sbom,
                                       "--sbom-sha256", hashlib.sha256(SBOM.encode()).hexdigest())
        self.assertEqual((code, out.strip()), (0, final))
        self.assertIn("0 added, 0 changed, 0 removed", err)
        code, out, _ = self.run_main("record", "--assets", self.out, "--version", VERSION)
        self.assertEqual((code, len(json.loads(out))), (0, 9))
        target = self.dir / "gateway"
        archive = self.out / "m7gtw-1.2.3-darwin-arm64.tar.gz"
        self.assertEqual(self.run_main("binary", "--archive", archive, "--version", VERSION, "--out", target)[0], 0)
        self.assertEqual(target.read_bytes(), b"executable darwin/arm64\n" * 100)
        self.assertTrue(os.access(target, os.X_OK))
        # It never overwrites a file.
        with self.assertRaises(FileExistsError):
            self.run_main("binary", "--archive", archive, "--version", VERSION, "--out", target)
        self.assertEqual(self.run_main("signed", "--version", VERSION)[1].splitlines(), assets.signed_names(VERSION))
        self.assertEqual(self.run_main("openapi", "--version", VERSION)[1].strip(), "m7gtw-1.2.3-openapi.yaml")
        self.assertEqual(self.run_main("signed", "--version", "1.2.3;x")[0], 1)

    def test_runs_isolated_with_the_standard_library_only(self):
        result = subprocess.run([sys.executable, "-I", str(ROOT / "scripts/release_assets.py"), "signed",
                                 "--version", "1.2.3-rc.1"], capture_output=True, text=True, timeout=60)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(len(result.stdout.splitlines()), 7)


IDENTITY = "https://github.com/owner/repo/.github/workflows/release.yml@refs/tags/v1.2.3"
ISSUER = "https://token.actions.githubusercontent.com"
SIGN = ROOT / "scripts/sign-release-assets.sh"


class Sign(Fixture):
    def setUp(self):
        super().setUp()
        self.final, _ = assets.finalize(self.out, VERSION, self.pack(), self.sbom)
        bin_ = self.dir / "bin"
        bin_.mkdir()
        self.log = self.dir / "cosign.log"
        # One line per call, arguments separated by a unit separator. A
        # signature is the signed file's name; verification compares it.
        self.cosign = bin_ / "cosign"
        self.cosign.write_text("""#!/bin/sh
printf '%s\\037' "$@" >> "$COSIGN_LOG"; printf '\\n' >> "$COSIGN_LOG"
command=$1; shift
while [ "$#" -gt 1 ]; do [ "$1" = --bundle ] && bundle=$2; shift; done
case "$command" in
  sign-blob) basename "$1" > "$bundle" ;;
  verify-blob) [ "$(cat "$bundle")" = "$(basename "$1")" ] ;;
esac
""")
        self.cosign.chmod(0o755)
        python = Path(sys.executable).parent
        self.env = {"PATH": f"{bin_}:{python}:/usr/bin:/bin", "COSIGN_LOG": str(self.log), "HOME": str(self.dir),
                    "SIGN_RETRY_DELAY": "0"}

    def sign(self, mode="keyless", version=VERSION, sums=None, **env):
        sums = [self.final if sums is None else sums] if sums != "absent" else []
        return subprocess.run(["sh", str(SIGN), mode, str(self.out), version, *sums], env=self.env | env,
                              capture_output=True, text=True, timeout=60)

    def calls(self):
        if not self.log.exists():
            return []
        return [line.rstrip("\x1f").split("\x1f") for line in self.log.read_text().splitlines()]

    def test_keyless_signs_each_archive_and_the_checksums_and_verifies_them(self):
        result = self.sign(CERTIFICATE_IDENTITY=IDENTITY)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("7 signed, 0 already signed, all verified", result.stdout)
        names = assets.signed_names(VERSION)
        calls = self.calls()
        # The Rekor v2 signing configuration, once, then every signature uses it.
        self.assertEqual(calls[0][:4], ["signing-config", "create", "--with-default-rekor-v2", "--out"])
        config = calls[0][4]
        self.assertEqual(calls[1:8], [["sign-blob", "--yes", "--signing-config", config, "--bundle",
                                       str(self.out / (n + ".sigstore.json")), str(self.out / n)] for n in names])
        pinned = ["verify-blob", "--certificate-identity", IDENTITY, "--certificate-oidc-issuer", ISSUER]
        self.assertEqual(calls[8:15], [[*pinned, "--bundle", str(self.out / (n + ".sigstore.json")),
                                        str(self.out / n)] for n in names])
        # The inverse control: the last signature against another file.
        self.assertEqual(calls[15], [*pinned, "--bundle", str(self.out / (names[-1] + ".sigstore.json")),
                                     str(self.out / "m7gtw-1.2.3-openapi.yaml")])
        self.assertEqual(len(calls), 16)
        for call in calls:
            self.assertNotIn("--key", call)
        self.assertEqual(len(assets.record(self.out, VERSION)), 16)

    def test_a_second_run_signs_nothing(self):
        self.assertEqual(self.sign(CERTIFICATE_IDENTITY=IDENTITY).returncode, 0)
        before = {p.name: p.stat().st_mtime_ns for p in self.out.iterdir()}
        self.log.unlink()
        result = self.sign(CERTIFICATE_IDENTITY=IDENTITY)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("0 signed, 7 already signed", result.stdout)
        self.assertFalse(any(call[0] in ("sign-blob", "signing-config") for call in self.calls()))
        self.assertEqual(before, {p.name: p.stat().st_mtime_ns for p in self.out.iterdir()})

    def test_a_bundle_that_does_not_verify_fails_and_is_not_replaced(self):
        bundle = self.out / "SHA256SUMS.sigstore.json"
        bundle.write_text("someone else's\n")
        result = self.sign(CERTIFICATE_IDENTITY=IDENTITY)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("SHA256SUMS has a signature that does not verify", result.stderr)
        self.assertEqual(bundle.read_text(), "someone else's\n")

    def test_a_verifier_that_accepts_anything_fails_the_inverse_control(self):
        self.cosign.write_text('#!/bin/sh\ncommand=$1; shift\nwhile [ "$#" -gt 1 ]; do [ "$1" = --bundle ] && bundle=$2; '
                               'shift; done\n[ "$command" = sign-blob ] && echo x > "$bundle"\nexit 0\n')
        result = self.sign(CERTIFICATE_IDENTITY=IDENTITY)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("verified a file it was not made for", result.stderr)

    def test_a_failed_signature_or_verification_fails(self):
        self.cosign.write_text('#!/bin/sh\n[ "$1" = sign-blob ] && exit 1\nexit 0\n')
        self.assertNotEqual(self.sign(CERTIFICATE_IDENTITY=IDENTITY).returncode, 0)
        self.cosign.write_text('#!/bin/sh\ncommand=$1; shift\nwhile [ "$#" -gt 1 ]; do [ "$1" = --bundle ] && bundle=$2; '
                               'shift; done\n[ "$command" = sign-blob ] && echo x > "$bundle" && exit 0\n'
                               '[ "$command" = signing-config ] && exit 0\nexit 1\n')
        result = self.sign(CERTIFICATE_IDENTITY=IDENTITY)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("does not verify", result.stderr)

    def test_refusals_sign_nothing(self):
        cases = [
            ({}, {}, "CERTIFICATE_IDENTITY"),
            ({}, {"CERTIFICATE_IDENTITY": IDENTITY.replace("refs/tags/v1.2.3", "refs/heads/main")}, "refs/tags/v1.2.3"),
            ({}, {"CERTIFICATE_IDENTITY": IDENTITY.replace("v1.2.3", "v1.2.4")}, "refs/tags/v1.2.3"),
            ({}, {"CERTIFICATE_IDENTITY": IDENTITY.replace("release.yml", "other.yml")}, "refs/tags/v1.2.3"),
            ({}, {"CERTIFICATE_IDENTITY": IDENTITY, "COSIGN_KEY": "k"}, "keyless"),
            ({"version": "1.2.3;x"}, {"CERTIFICATE_IDENTITY": IDENTITY}, "invalid version"),
            ({"mode": "key"}, {"CERTIFICATE_IDENTITY": IDENTITY}, "keyless or rehearsal"),
            ({"mode": "rehearsal"}, {}, "COSIGN_KEY"),
            ({"mode": "rehearsal"}, {"COSIGN_KEY": "k"}, "COSIGN_PUBLIC_KEY"),
            # Nothing is signed that is not the files of the final digest.
            ({"sums": "absent"}, {"CERTIFICATE_IDENTITY": IDENTITY}, "usage:"),
            ({"sums": "0" * 64}, {"CERTIFICATE_IDENTITY": IDENTITY}, "differs from the digest the build job recorded"),
            ({"sums": "x"}, {"CERTIFICATE_IDENTITY": IDENTITY}, "differs from the digest the build job recorded"),
        ]
        for args, env, message in cases:
            with self.subTest(args=args, env=env):
                result = self.sign(**args, **env)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(message, result.stderr)
                self.assertEqual(self.calls(), [])

    def test_assets_that_are_not_final_or_were_changed_sign_nothing(self):
        (self.out / "m7gtw-1.2.3-openapi.yaml").write_text("changed\n")
        result = self.sign(CERTIFICATE_IDENTITY=IDENTITY)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("differs from its line in SHA256SUMS", result.stderr)
        shutil.rmtree(self.out)
        result = self.sign(sums=self.pack(), CERTIFICATE_IDENTITY=IDENTITY)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("does not list the SBOM", result.stderr)
        self.assertEqual(self.calls(), [])

    def test_rehearsal_signs_with_the_key_and_no_transparency_log(self):
        result = self.sign(mode="rehearsal", COSIGN_KEY="private.key", COSIGN_PUBLIC_KEY="public.pub")
        self.assertEqual(result.returncode, 0, result.stderr)
        calls = self.calls()
        self.assertEqual(calls[0][:2], ["signing-config", "create"])
        signs = [c for c in calls if c[0] == "sign-blob"]
        self.assertEqual(len(signs), 7)
        for call in signs:
            self.assertEqual(call[1:4], ["--yes", "--key", "private.key"])
            self.assertIn("--signing-config", call)
        for call in (c for c in calls if c[0] == "verify-blob"):
            self.assertEqual(call[1:4], ["--key", "public.pub", "--insecure-ignore-tlog=true"])
            self.assertNotIn("--certificate-identity", call)


def jobs_of(text):
    jobs = re.split(r"(?m)^  (?=[a-z][a-z-]*:\n)", text.split("\njobs:\n", 1)[1])
    return {job.split(":", 1)[0]: job for job in jobs if job.strip()}


def steps_of(job):
    return re.split(r"(?m)^      - ", job)[1:]


class Workflow(unittest.TestCase):
    """The tag's jobs (release.yml) and the pull request's release build
    (ci.yml), which makes what the tag publishes."""

    def setUp(self):
        self.jobs = jobs_of((ROOT / ".github/workflows/release.yml").read_text(encoding="utf-8"))
        self.build = jobs_of((ROOT / ".github/workflows/ci.yml").read_text(encoding="utf-8"))

    def test_the_files_are_built_once_from_the_declared_version_with_no_cache(self):
        # Each system's executables in a job of its own, then one job packs
        # the six, after checking each system's against the listing its
        # job stated.
        build, pack = self.build["release-binaries"], self.build["release-pack"]
        self.assertIn("goos: [linux, darwin, windows]", build)
        self.assertIn("RELEASE_BINARIES_GOOS=$GOOS_ONLY RELEASE_TRUST_KEYS=release/licensing/trust-keys.json "
                      'scripts/build-release-binaries.sh "$RUNNER_TEMP/binaries" "$version"', build)
        self.assertIn('RELEASE_BINARIES_FROM="$RUNNER_TEMP/executables" RELEASE_TRUST_KEYS=release/licensing/trust-keys.json '
                      'scripts/build-release-binaries.sh "$RUNNER_TEMP/assets" "$version"', pack)
        for goos in ("linux", "darwin", "windows"):
            self.assertIn(f"{goos}-sha256: ${{{{ steps.build.outputs.{goos}-sha256 }}}}", build)
            self.assertIn(f"{goos.upper()}_SHA256: ${{{{ needs.release-binaries.outputs.{goos}-sha256 }}}}", pack)
        self.assertIn('[ "$got" = "$want" ]', pack)
        for job in (build, pack):
            self.assertRegex(job, r"permissions:\n      contents: read\n    outputs:")
            self.assertIn("ref: ${{ github.event.pull_request.head.sha || github.sha }}", job)
            self.assertIn("version=$(python3 scripts/release-image.py next)", job)
            self.assertIn("cache: false", job)
            self.assertIn("package-manager-cache: false", job)
            self.assertNotIn("actions/cache", job)
            self.assertNotIn("environment:", job)
        for name, other in {**self.jobs, **self.build}.items():
            self.assertEqual("scripts/build-release-binaries.sh" in other, name in ("release-binaries", "release-pack"), name)

    def test_every_action_is_pinned_by_commit(self):
        for name, job in {**self.jobs, **self.build}.items():
            for use in re.findall(r"uses: (\S+)", job):
                # A local action is this commit's own file; any other is pinned.
                self.assertRegex(use, r"^(?:[\w.-]+/[\w./-]+@[0-9a-f]{40}|\./\.github/actions/[\w-]+)$", (name, use))

    def test_each_architecture_is_scanned_from_the_digest_the_build_job_stated(self):
        job = self.build["release-scan"]
        self.assertIn("needs: [release-image, release-pack, scanner-tools]", job)
        self.assertIn("SUMS_SHA256: ${{ needs.release-pack.outputs.sums-sha256 }}", job)
        self.assertIn('--release-assets "$RUNNER_TEMP/assets" --release-assets-sha256 "$SUMS_SHA256" '
                      '--release-arch "${ARCHIVE#linux-}"', job)
        self.assertIn("fail-fast: true", job)
        self.assertEqual(re.findall(r"archive: (\S+)", job), ["linux-amd64", "linux-arm64"])
        self.assertIn('cp test-results/security/sbom-source.cdx.json "$RUNNER_TEMP/evidence/sbom-source.cdx.json"', job)
        # The leg that keeps the SBOM states its SHA-256 as a job output; the
        # other leg sets nothing, so it cannot replace it.
        self.assertIn("sbom-source-sha256: ${{ steps.scan.outputs.sbom-source-sha256 }}", job)
        keep = job.split('if [ "$ARCHIVE" = linux-amd64 ]; then', 1)[1].split("\n          fi", 1)[0]
        self.assertIn('sha256sum < "$RUNNER_TEMP/evidence/sbom-source.cdx.json"', keep)
        self.assertEqual(job.count("sbom-source-sha256="), 1)
        self.assertIn('echo "sbom-source-sha256=$sbom" >> "$GITHUB_OUTPUT"', keep)

    def test_publish_checks_the_files_before_the_push_and_signs_behind_the_switch(self):
        job = self.jobs["publish"]
        self.assertIn("needs: [version, evidence]", job)
        # The pull request run's files, downloaded by its id before any check.
        self.assertEqual(job.count("run-id: ${{ needs.evidence.outputs.run-id }}"), 3)
        self.assertIn("environment: release", job)
        steps = steps_of(job)

        def index(needle):
            return next(i for i, step in enumerate(steps) if needle in step)
        final, push = index("release_assets.py finalize"), index("Push the scanned index")
        sign, attest = index("scripts/sign-release-assets.sh keyless"), index("subject-checksums:")
        record, upload = index("release_assets.py record"), index("name: release-assets")
        self.assertLess(final, push, "a file that is not the built one stops the release before anything is public")
        self.assertIn('--sums-sha256 "$SUMS_SHA256"', steps[final])
        self.assertIn('--sbom "$RUNNER_TEMP/evidence/sbom-source.cdx.json" --sbom-sha256 "$SBOM_SHA256"', steps[final])
        self.assertIn("SBOM_SHA256: ${{ needs.evidence.outputs.sbom-source-sha256 }}", steps[final])
        self.assertIn("SUMS_SHA256: ${{ needs.evidence.outputs.sums-sha256 }}", job)
        self.assertLess(push, sign)
        self.assertLess(sign, attest)
        self.assertLess(attest, record)
        self.assertLess(record, upload)
        for step in (steps[sign], steps[attest]):
            self.assertIn("if: steps.signing.outputs.sign == 'true'", step)
        self.assertIn("CERTIFICATE_IDENTITY: ${{ github.server_url }}/${{ github.workflow_ref }}", steps[sign])
        # Nothing is signed or attested before the files match the final digest.
        self.assertIn('scripts/sign-release-assets.sh keyless "$RUNNER_TEMP/assets" "$VERSION" "$FINAL_SUMS_SHA256"',
                      steps[sign])
        self.assertIn("FINAL_SUMS_SHA256: ${{ steps.assets.outputs.sums-sha256 }}", steps[sign])
        self.assertIn("actions/attest-build-provenance@", steps[attest])
        self.assertIn("subject-checksums: ${{ runner.temp }}/assets/SHA256SUMS", steps[attest])
        # The record is made from the files checked again against the final digest.
        self.assertIn('--sums-sha256 "$FINAL_SUMS_SHA256" --final', steps[record])
        self.assertIn("FINAL_SUMS_SHA256: ${{ steps.assets.outputs.sums-sha256 }}", steps[record])
        self.assertNotIn("if:", steps[record].split("run:", 1)[0])
        self.assertNotIn("go build", job)
        # The chart follows the image with no signing service in between.
        chart = index("scripts/publish-release-chart.sh")
        self.assertLess(push, chart)
        self.assertLess(chart, sign)

    def test_publish_states_the_final_digests_the_release_page_checks(self):
        job = self.jobs["publish"]
        self.assertIn("final-sums-sha256: ${{ steps.assets.outputs.sums-sha256 }}", job)
        self.assertIn("record-sha256: ${{ steps.stated.outputs.record-sha256 }}", job)
        steps = steps_of(job)
        stated = next(i for i, step in enumerate(steps) if "id: stated" in step)
        # The record's digest is taken after its last change and before its upload.
        for i, step in enumerate(steps):
            if "record/release.json" in step and i != stated and "upload-artifact" not in step:
                self.assertLess(i, stated, step)
        self.assertEqual(stated, len(steps) - 3)
        self.assertIn("name: release-assets", steps[-2])
        self.assertIn("name: release-record", steps[-1])
        self.assertIn('sha256sum < "$RUNNER_TEMP/record/release.json"', steps[stated])
        page = self.jobs["release-page"]
        self.assertIn("RECORD_SHA256: ${{ needs.publish.outputs.record-sha256 }}", page)
        self.assertIn("FINAL_SUMS_SHA256: ${{ needs.publish.outputs.final-sums-sha256 }}", page)
        self.assertIn("VERSION: ${{ needs.version.outputs.version }}", page)
        verify = page.index('release_assets.py verify --assets "$RUNNER_TEMP/assets" --version "$VERSION" \\\n'
                            '            --sums-sha256 "$FINAL_SUMS_SHA256" --final')
        create = page.index("scripts/github-release.py create")
        self.assertLess(verify, create)
        self.assertIn('--record "$RUNNER_TEMP/record/release.json" --record-sha256 "$RECORD_SHA256"', page)

    def test_the_files_outlive_a_failed_page_and_the_upload_is_not_cut_short(self):
        publish, page = self.jobs["publish"], self.jobs["release-page"]
        kept = {name: int(days) for name, days in
                re.findall(r"name: (release-assets|release-record)\n(?:.*\n)*?\s+retention-days: (\d+)", publish)}
        self.assertEqual(kept["release-assets"], kept["release-record"])
        self.assertGreaterEqual(kept["release-assets"], 90)
        # The runner must not kill gh before the script's own limit ends it.
        script = (ROOT / "scripts/github-release.py").read_text(encoding="utf-8")
        limit = int(re.search(r"timeout=(\d+)\)", script).group(1))
        minutes = int(re.search(r"timeout-minutes: (\d+)", page).group(1))
        self.assertGreater(minutes * 60, limit + 120)

    def test_the_binaries_are_built_with_the_go_of_the_image(self):
        self.assertIn("go-version-file: go.mod", self.build["release-binaries"])
        go_mod = (ROOT / "go.mod").read_text(encoding="utf-8")
        dockerfile = (ROOT / "Dockerfile").read_text(encoding="utf-8")
        toolchain = re.search(r"^toolchain go(\S+)$", go_mod, re.M).group(1)
        tags = re.findall(r"^FROM .*\bgolang:([0-9.]+)-alpine@sha256:", dockerfile, re.M)
        self.assertEqual(tags, [toolchain], "the image and the binaries are built by different Go toolchains")

    def test_only_the_release_page_job_attaches_the_files(self):
        for name, job in self.jobs.items():
            self.assertEqual("contents: write" in job, name == "release-page", name)
        job = self.jobs["release-page"]
        self.assertIn("needs: [version, publish]", job)
        self.assertIn("name: release-assets", job)
        self.assertIn('--assets "$RUNNER_TEMP/assets"', job)


if __name__ == "__main__":
    unittest.main(verbosity=1)
