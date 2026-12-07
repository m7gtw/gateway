#!/usr/bin/env python3
"""Contracts of scripts/check-malicious-packages.py.

The scan cases run the real pinned osv-scanner (scripts/install-security-tools.sh)
against a small snapshot built here from a synthetic source archive, in a
scratch tree: a clean tree passes; a planted malicious npm package or Go
module fails with its record named; a release hijacked from one version on
fails only from that version; a configuration file beside the lockfile
cannot ignore a finding; a damaged, missing or unread snapshot, an unread
lockfile, a scanner that finds nothing at all (the canaries) or gives no
verdict, and a stale snapshot at release are each a failure. The tool is
required: the gate's next step requires it too. Nothing here uses the
network.
"""
import importlib.util
import io
import json
import os
from pathlib import Path
import stat
import subprocess
import sys
import tarfile
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout

ROOT = Path(__file__).resolve().parent.parent
TOOLS = Path(os.environ.get("SECURITY_TOOLS") or Path.home() / ".cache/m7gtw-tooling/bin")
spec = importlib.util.spec_from_file_location("check_malicious_packages", ROOT / "scripts/check-malicious-packages.py")
check = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check)
COMMIT = "0123456789abcdef0123456789abcdef01234567"


def record(identifier, ecosystem, name, *, introduced="0", fixed=None, versions=None, withdrawn=False):
    events = [{"introduced": introduced}] + ([{"fixed": fixed}] if fixed else [])
    affected = {"package": {"ecosystem": ecosystem, "name": name}}
    if versions:
        affected["versions"] = versions
    else:
        affected["ranges"] = [{"type": "SEMVER", "events": events}]
    out = {"id": identifier, "modified": "2026-01-01T00:00:00Z", "summary": "planted", "affected": [affected],
           "details": "x" * 200}
    if withdrawn:
        out["withdrawn"] = "2026-02-01T00:00:00Z"
    return out


RECORDS = (
    ("npm", record("MAL-2020-1", "npm", "aaa-canary")),
    ("npm", record("MAL-2020-2", "npm", "left-padz")),
    ("npm", record("MAL-2020-3", "npm", "hijacked", introduced="2.0.0", fixed="2.0.2")),
    ("npm", record("MAL-2020-4", "npm", "listed", versions=["3.1.4"])),
    ("npm", record("MAL-2020-5", "npm", "forgiven", withdrawn=True)),
    ("go", record("MAL-2020-6", "Go", "example.test/evil")),
    ("pypi", record("MAL-2020-7", "PyPI", "requestz")),
    ("nuget", record("MAL-2020-10", "NuGet", "left-padz")),
)


def source_archive(path, records=RECORDS, commit=COMMIT):
    with tarfile.open(path, "w:gz") as tar:
        for directory, rec in records:
            data = json.dumps(rec).encode()
            name = rec["affected"][0]["package"]["name"]
            info = tarfile.TarInfo(f"malicious-packages-{commit}/osv/malicious/{directory}/{name}/{rec.get('id', 'MAL-0')}.json")
            info.size = len(data)
            tar.addfile(info, io.BytesIO(data))
        # Outside osv/malicious: never read.
        data = json.dumps(record("MAL-2020-8", "npm", "elsewhere")).encode()
        info = tarfile.TarInfo(f"malicious-packages-{commit}/osv/withdrawn/npm/elsewhere/MAL-2020-8.json")
        info.size = len(data)
        tar.addfile(info, io.BytesIO(data))


def npm_lock(packages):
    return json.dumps({"name": "app", "version": "1.0.0", "lockfileVersion": 3, "requires": True,
                       "packages": {"": {"name": "app", "version": "1.0.0"},
                                    **{"node_modules/" + n: {"version": v} for n, v in packages.items()}}})


class Derivation(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.dir = Path(self.tmp.name)

    def tearDown(self):
        self.tmp.cleanup()

    def test_the_same_source_gives_the_same_bytes_and_only_npm_go_and_pypi(self):
        source_archive(self.dir / "a.tar.gz")
        source_archive(self.dir / "b.tar.gz", records=tuple(reversed(RECORDS)))
        first, second = check.derive(self.dir / "a.tar.gz", self.dir / "a"), check.derive(self.dir / "b.tar.gz", self.dir / "b")
        self.assertEqual(first, second)
        # Withdrawn records, other ecosystems and other directories are left out.
        self.assertEqual((first["npm"]["records"], first["Go"]["records"], first["PyPI"]["records"]), (4, 1, 1))
        self.assertEqual(first["PyPI"]["canary"], "requestz@1.0.0#MAL-2020-7")
        self.assertEqual(first["npm"]["canary"], "aaa-canary@1.0.0#MAL-2020-1")
        self.assertEqual(first["Go"]["canary"], "example.test/evil@1.0.0#MAL-2020-6")

    def test_a_record_without_versions_covers_every_version_and_a_bad_one_stops_the_build(self):
        reduced = check.reduce_record({"id": "MAL-1", "affected": [{"package": {"ecosystem": "npm", "name": "x"}}]})
        self.assertEqual(reduced["npm"]["affected"][0]["ranges"][0]["events"], [{"introduced": "0"}])
        source_archive(self.dir / "bad.tar.gz", records=(("npm", {"affected": [{"package": {"ecosystem": "npm", "name": "x"}}]}),))
        with self.assertRaisesRegex(check.Failure, "not an OSV record"):
            check.derive(self.dir / "bad.tar.gz", self.dir / "out")
        source_archive(self.dir / "empty.tar.gz", records=(("npm", record("MAL-2020-1", "npm", "aaa")),))
        with self.assertRaisesRegex(check.Failure, "no (Go|PyPI) record"):
            check.derive(self.dir / "empty.tar.gz", self.dir / "out2")

    def test_pin_shape(self):
        good = {"source": check.SOURCE, "commit": COMMIT, "committed": "2026-01-01T00:00:00Z",
                "npm_sha256": "a" * 64, "go_sha256": "b" * 64, "pypi_sha256": "c" * 64, "npm_records": 4, "go_records": 1,
                "pypi_records": 1, "npm_canary": "aaa-canary@1.0.0#MAL-2020-1", "go_canary": "example.test/evil@1.0.0#MAL-2020-6",
                "pypi_canary": "requestz@1.0.0#MAL-2020-7"}
        self.assertEqual(check.pin_problems(good), [])
        for field, value, message in (("commit", "main", "full commit SHA"), ("source", "https://example.test/x", "source must be"),
                                      ("npm_sha256", "A" * 64, "npm_sha256"), ("go_records", 0, "go_records"),
                                      ("npm_records", True, "npm_records"), ("committed", "yesterday", "ISO 8601"),
                                      ("go_canary", "evil", "go_canary"), ("pypi_sha256", "", "pypi_sha256"),
                                      ("pypi_records", "1", "pypi_records")):
            self.assertIn(message, "\n".join(check.pin_problems(good | {field: value})), field)
        self.assertIn("exactly", check.pin_problems({k: v for k, v in good.items() if k != "go_canary"})[0])
        self.assertIn("exactly", check.pin_problems(good | {"data": "inline"})[0])

    def test_refresh_rewrites_only_the_pin_block(self):
        lock = self.dir / check.LOCK
        lock.parent.mkdir(parents=True)
        lock.write_text('{\n  "schema": 1,\n  "tools": {"a": {"kind": "go"}},\n  "snapshots": {\n    '
                        '"malicious_packages": {\n      "source": "old"\n    }\n  }\n}\n')
        pin = {"source": check.SOURCE, "commit": COMMIT, "committed": "2026-01-01T00:00:00Z",
               "npm_sha256": "a" * 64, "go_sha256": "b" * 64, "pypi_sha256": "c" * 64, "npm_records": 4, "go_records": 1,
               "pypi_records": 1, "npm_canary": "aaa-canary@1.0.0#MAL-2020-1", "go_canary": "example.test/evil@1.0.0#MAL-2020-6",
               "pypi_canary": "requestz@1.0.0#MAL-2020-7"}
        check.write_pin(self.dir, pin)
        self.assertEqual(check.read_pin(self.dir), pin)
        self.assertIn('"tools": {"a": {"kind": "go"}},', lock.read_text())
        lock.write_text('{"schema": 1}')
        with self.assertRaisesRegex(check.Failure, "no snapshots.malicious_packages block"):
            check.write_pin(self.dir, pin)


class Scan(unittest.TestCase):
    """The real pinned scanner against a small snapshot in a scratch tree."""

    def setUp(self):
        if not (TOOLS / check.SCANNER).is_file():
            self.fail(f"{TOOLS / check.SCANNER}: not installed; run scripts/install-security-tools.sh")
        self.tmp = tempfile.TemporaryDirectory()
        self.dir = Path(self.tmp.name).resolve()
        self.root, self.tools = self.dir / "root", self.dir / "tools"
        self.tools.mkdir()
        os.symlink(TOOLS / check.SCANNER, self.tools / check.SCANNER)
        source_archive(self.dir / "source.tar.gz")
        built = check.derive(self.dir / "source.tar.gz", self.tools / check.SNAPSHOT_DIR)
        self.pin = {"source": check.SOURCE, "commit": COMMIT, "committed": "2026-01-10T00:00:00+00:00"}
        for ecosystem, prefix in check.PREFIX.items():
            for field in ("sha256", "records", "canary"):
                self.pin[f"{prefix}_{field}"] = built[ecosystem][field]
        self.write("scripts/security-inputs.lock.json", json.dumps({"snapshots": {"malicious_packages": self.pin}}))
        self.write("go.mod", "module app\n\ngo 1.24\n\nrequire example.test/good v1.2.3\n")
        self.write("web/package-lock.json", npm_lock({"left-pad": "1.3.0", "hijacked": "1.9.9", "listed": "3.1.3", "forgiven": "1.0.0"}))

    def tearDown(self):
        self.tmp.cleanup()

    def write(self, rel, text):
        path = self.root / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)

    def run_check(self, *args):
        out, err = io.StringIO(), io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            status = check.main(["--root", str(self.root), "--tools", str(self.tools), *args])
        return status, out.getvalue() + err.getvalue()

    def assert_fails(self, message, *args):
        status, text = self.run_check(*args)
        self.assertEqual(status, 1, text)
        self.assertIn(message, text)
        return text

    def test_clean_tree_passes_and_says_what_it_read(self):
        status, text = self.run_check()
        self.assertEqual(status, 0, text)
        self.assertIn("no known malicious package in 2 lockfile(s)", text)
        self.assertIn("canaries found", text)

    def test_planted_npm_package_fails_with_its_record_and_lockfile(self):
        self.write("docs-site/package-lock.json", npm_lock({"left-padz": "0.0.7", "left-pad": "1.3.0"}))
        text = self.assert_fails("docs-site/package-lock.json: left-padz 0.0.7 is a known malicious package (MAL-2020-2")
        self.assertIn("1 malicious package(s)", text)
        self.assertNotIn("left-pad 1.3.0", text)

    def test_planted_python_package_fails_in_a_requirements_lock(self):
        self.write("scripts/sdk-requirements.lock", "# pinned\nrequests==2.32.0 \\\n    --hash=sha256:" + "a" * 64 + "\nrequestz==0.9.1 \\\n    --hash=sha256:" + "b" * 64 + "\n")
        text = self.assert_fails("scripts/sdk-requirements.lock: requestz 0.9.1 is a known malicious package (MAL-2020-7")
        self.assertNotIn("requests 2.32.0", text)
        self.write("scripts/sdk-requirements.lock", "requests==2.32.0\n")
        self.write("tools/requirements.txt", "requestz==3.0.0\n")
        self.assert_fails("tools/requirements.txt: requestz 3.0.0 is a known malicious package")
        (self.root / "tools/requirements.txt").unlink()
        status, text = self.run_check()
        self.assertEqual(status, 0, text)
        self.assertIn("3 lockfile(s)", text)

    def test_planted_go_module_fails(self):
        self.write("clients/go/go.mod", "module client\n\ngo 1.24\n\nrequire example.test/evil v0.4.0 // indirect\n")
        self.assert_fails("clients/go/go.mod: example.test/evil 0.4.0 is a known malicious package (MAL-2020-6")

    def test_hijacked_release_fails_only_in_its_versions(self):
        for version, malicious in (("1.9.9", False), ("2.0.0", True), ("2.0.1", True), ("2.0.2", False)):
            self.write("web/package-lock.json", npm_lock({"hijacked": version}))
            status, text = self.run_check()
            self.assertEqual(status, 1 if malicious else 0, version + text)
        self.write("web/package-lock.json", npm_lock({"listed": "3.1.4"}))
        self.assert_fails("listed 3.1.4 is a known malicious package (MAL-2020-4")

    def test_scanner_configuration_beside_a_lockfile_cannot_ignore_a_finding(self):
        self.write("web/package-lock.json", npm_lock({"left-padz": "1.0.0"}))
        self.write("web/osv-scanner.toml", '[[IgnoredVulns]]\nid = "MAL-2020-2"\nreason = "planted"\n\n'
                                           '[[PackageOverrides]]\nname = "left-padz"\necosystem = "npm"\nignore = true\n')
        self.assert_fails("left-padz 1.0.0 is a known malicious package")

    def test_package_json_without_a_lockfile_is_checked_by_its_exact_versions(self):
        self.write("clients/typescript/package.json", json.dumps({"devDependencies": {"left-padz": "1.0.0"}}))
        self.assert_fails("clients/typescript/package.json: left-padz 1.0.0 is a known malicious package")
        self.write("clients/typescript/package.json", json.dumps({"devDependencies": {"typescript": "^5.9.3"}}))
        self.assert_fails("typescript '^5.9.3' is not an exact version and there is no lockfile")
        self.write("clients/typescript/package.json", json.dumps({"devDependencies": {"typescript": "5.9.3"}, "name": "c"}))
        self.write("site/analytics/package.json", json.dumps({"name": "no-dependencies"}))
        status, text = self.run_check()
        self.assertEqual(status, 0, text)
        self.assertIn("3 lockfile(s)", text)

    def test_installed_and_generated_trees_are_not_lockfiles(self):
        self.write("web/node_modules/left-padz/package-lock.json", npm_lock({"left-padz": "1.0.0"}))
        self.write("test-results/bundle/package-lock.json", npm_lock({"left-padz": "1.0.0"}))
        self.assertEqual(self.run_check()[0], 0)

    def test_folders_git_ignores_are_not_this_repositorys_manifests(self):
        subprocess.run(["git", "init", "-q", str(self.root)], check=True, capture_output=True)
        self.write(".gitignore", "/research/\n")
        self.write("research/copy/package-lock.json", npm_lock({"left-padz": "1.0.0"}))
        self.write("research/copy/tools/package.json", json.dumps({"dependencies": {"x": "^1.0.0"}}))
        status, text = self.run_check()
        self.assertEqual(status, 0, text)
        self.write("docs/public/package-lock.json", npm_lock({"left-padz": "1.0.0"}))
        self.assertNotEqual(self.run_check()[0], 0)

    def test_missing_required_lockfile_or_unread_lockfile_is_never_a_pass(self):
        self.write("site/landing/package-lock.json", npm_lock({}))
        self.assert_fails("site/landing/package-lock.json: the scanner read no package from it")
        (self.root / "site/landing/package-lock.json").unlink()
        (self.root / "web/package-lock.json").unlink()
        self.assert_fails("web/package-lock.json: missing; nothing to check is never a pass")

    def test_damaged_missing_or_other_snapshot_and_missing_scanner_fail(self):
        database = self.tools / check.SNAPSHOT_DIR / check.DATABASE_DIR / "npm/all.zip"
        data = database.read_bytes()
        database.write_bytes(data.replace(b"left-padz", b"left-pady"))
        self.assert_fails("differs from the pinned snapshot; run scripts/install-security-tools.sh")
        database.unlink()
        self.assert_fails("not installed; run scripts/install-security-tools.sh")
        database.write_bytes(data)
        self.assertEqual(self.run_check()[0], 0)
        (self.tools / check.SCANNER).unlink()
        self.assert_fails("osvscanner: not installed")

    def test_unpinned_or_malformed_pin_fails(self):
        self.write("scripts/security-inputs.lock.json", json.dumps({"snapshots": {}}))
        self.assert_fails("no snapshots.malicious_packages pin")
        self.write("scripts/security-inputs.lock.json", json.dumps({"snapshots": {"malicious_packages": self.pin | {"commit": "main"}}}))
        self.assert_fails("commit is not a full commit SHA")

    def fake_scanner(self, body):
        scanner = self.tools / check.SCANNER
        scanner.unlink()
        scanner.write_text("#!/bin/sh\n" + body)
        scanner.chmod(scanner.stat().st_mode | stat.S_IXUSR)

    def test_scanner_that_finds_nothing_at_all_or_gives_no_verdict_fails(self):
        # Reads every file, loads both databases, reports no finding: only the
        # canaries tell this from a clean tree.
        self.fake_scanner('db=; while [ $# -gt 0 ]; do case "$1" in --local-db-path) db=$2; shift ;; '
                          '--lockfile) echo "Scanned $2 file and found 3 packages" >&2; shift ;; esac; shift; done\n'
                          'echo "Loaded npm local db from $db/osv-scalibr/npm/all.zip" >&2\n'
                          'echo "Loaded Go local db from $db/osv-scalibr/Go/all.zip" >&2\n'
                          'echo "Loaded PyPI local db from $db/osv-scalibr/PyPI/all.zip" >&2\n'
                          'echo \'{"results": []}\'\n')
        self.assert_fails("the planted malicious package MAL-2020-1 was not found: the check is not working")
        self.fake_scanner('echo \'{"results": []}\'\n')
        self.assert_fails("the scanner read no package from it")
        self.fake_scanner("echo boom >&2; exit 127\n")
        self.assert_fails("the scanner gave no verdict (exit 127): boom")
        self.fake_scanner("echo not-json; exit 1\n")
        self.assert_fails("the scanner read no package")

    def commit(self, when):
        env = {"PATH": os.environ["PATH"], "HOME": str(self.dir), "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_SYSTEM": os.devnull,
               "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.test", "GIT_COMMITTER_NAME": "t",
               "GIT_COMMITTER_EMAIL": "t@example.test", "GIT_AUTHOR_DATE": when, "GIT_COMMITTER_DATE": when}
        for args in (["init", "-q"], ["add", "-A"], ["commit", "-q", "--allow-empty", "-m", "c"]):
            subprocess.run(["git", "-C", str(self.root), *args], check=True, env=env, capture_output=True)

    def test_release_refuses_a_snapshot_older_than_the_commit_by_more_than_the_limit(self):
        self.commit("2026-01-23T12:00:00+00:00")
        self.assertEqual(self.run_check("--release")[0], 0)
        self.commit("2026-01-24T12:00:00+00:00")
        self.assert_fails("14 days older than this commit (limit 14); run scripts/check-malicious-packages.py --refresh", "--release")
        # Every other mode still passes with the same snapshot.
        self.assertEqual(self.run_check()[0], 0)

    def test_install_downloads_nothing_when_the_pinned_snapshot_is_in_place(self):
        original = check.download
        check.download = lambda *_: self.fail("downloaded although the pinned snapshot is installed")
        try:
            status, text = self.run_check("--install")
        finally:
            check.download = original
        self.assertEqual(status, 0, text)
        self.assertIn("nothing downloaded", text)

    def test_install_refuses_a_source_that_does_not_build_the_pinned_bytes(self):
        import shutil
        shutil.rmtree(self.tools / check.SNAPSHOT_DIR)
        original = check.download

        def tampered(_url, dest):
            source_archive(dest, records=RECORDS + (("npm", record("MAL-2020-9", "npm", "added-later")),))
        check.download = tampered
        try:
            self.assert_fails("is not the pinned one", "--install")
            self.assertFalse((self.tools / check.SNAPSHOT_DIR).exists())
            check.download = lambda _url, dest: source_archive(dest, commit="f" * 40)
            self.assert_fails("not the requested commit", "--install")
            check.download = lambda _url, dest: source_archive(dest)
            status, text = self.run_check("--install")
            self.assertEqual(status, 0, text)
            self.assertEqual(self.run_check()[0], 0)
        finally:
            check.download = original


if __name__ == "__main__":
    unittest.main()
