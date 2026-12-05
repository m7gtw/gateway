"""Real pinned scanner counterexamples, plus deterministic failure controls."""

import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

import security_secrets as security

TOOL = Path(os.environ.get("SECURITY_TOOLS", str(Path.home() / ".cache/m7gtw-tooling/bin"))) / "gitleaks"
POLICY = Path(__file__).resolve().parent.parent / ".gitleaks.toml"


def synthetic_secret():
    # Generated only inside disposable fixtures; this has never been issued.
    return "ghp_" + hashlib.sha256(b"secret scanner synthetic counterexample").hexdigest()[:36]


class InputContracts(unittest.TestCase):
    def test_paths_and_unmerged_or_nonregular_index_fail_closed(self):
        for name in (b"../outside", b"/absolute", b"a/.git/config", b"a/../b", b"a//b"):
            with self.subTest(case=name), self.assertRaises(security.ScanError):
                security.relative_path(name)
        for mode, stage in ((b"120000", b"0"), (b"160000", b"0"), (b"100644", b"2")):
            with self.subTest(mode=mode, stage=stage), self.assertRaises(security.ScanError):
                security.index_entries(mode + b" " + b"a" * 40 + b" " + stage + b"\tfile\0")
        self.assertEqual(security.relative_path(b"-space name\nfile"), Path("-space name\nfile"))

    def test_private_snapshot_entries_cannot_overwrite_each_other(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            security.put(root, Path("entry"), b"first")
            with self.assertRaises(FileExistsError):
                security.put(root, Path("entry"), b"replacement")
            self.assertEqual((root / "entry").read_bytes(), b"first")
            # Some supported hosts fold case; test their actual filesystem.
            if (root / "ENTRY").exists():
                with self.assertRaises(FileExistsError):
                    security.put(root, Path("ENTRY"), b"replacement")

    def test_environment_drops_scanner_git_overrides_and_credentials(self):
        with mock.patch.dict(os.environ, {"GITLEAKS_CONFIG_TOML": "hostile", "GIT_INDEX_FILE": "other",
                                         "OPENAI_API_KEY": "synthetic-owner-key", "GIT_TRACE": "1"}):
            env = security.environment(Path("/private/home"))
        self.assertFalse(any(key.startswith("GITLEAKS_") for key in env))
        for key in ("GIT_INDEX_FILE", "OPENAI_API_KEY", "GIT_TRACE"):
            self.assertNotIn(key, env)
        self.assertEqual(env["GIT_CONFIG_GLOBAL"], os.devnull)

    def test_scanner_requires_clean_exit_empty_report_and_no_diagnostics(self):
        with tempfile.TemporaryDirectory() as temp:
            private = Path(temp)
            for code, stdout, stderr, report in ((1, "", "", []), (0, "unexpected", "", []),
                                                (0, "", "unexpected", []), (0, "", "", {}),
                                                (0, "", "", [dict(RuleID="synthetic")]),
                                                (0, "", "", None)):
                def fake(*_args, **_kwargs):
                    if report is not None:
                        (private / "report.json").write_text(json.dumps(report))
                    return subprocess.CompletedProcess([], code, stdout, stderr)
                with self.subTest(code=code, shape=type(report).__name__), mock.patch.object(
                        security, "run_owned", side_effect=fake), self.assertRaises(security.ScanError):
                    security.scanner(Path("tool"), ["dir", "tree"], private, {}, security.Cancellation())

    def test_byte_limits_and_special_files_fail_without_blocking(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            (root / "file").write_bytes(b"large")
            with mock.patch.object(security, "MAX_FILE_BYTES", 2), self.assertRaises(security.ScanError):
                security.read_regular(root, Path("file"))
            os.mkfifo(root / "fifo")
            with self.assertRaises(security.ScanError):
                security.read_regular(root, Path("fifo"))
            (root / "link").symlink_to(root / "file")
            with self.assertRaises(OSError):
                security.read_regular(root, Path("link"))


class RealScanner(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        if not TOOL.is_file():
            if os.environ.get("SECURITY_SECRET_TEST_REQUIRE_TOOL") == "1":
                raise AssertionError("pinned Gitleaks required; install-security-tools.sh")
            raise unittest.SkipTest("real secret scanner unavailable; full/release require pinned Gitleaks")

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="m7gtw-secret-test-")
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name)
        self.repo = self.base / "repo space"
        self.root = self.repo / "project space"
        self.root.mkdir(parents=True)
        self.env = security.environment(self.base)
        self.git("init", "--quiet", "--initial-branch=main")
        self.git("config", "user.name", "Synthetic validation")
        self.git("config", "user.email", "test@example.invalid")
        (self.root / ".gitleaks.toml").write_bytes(POLICY.read_bytes())
        (self.root / "tracked").write_text("clean\n")
        self.commit()

    def git(self, *args, data=None):
        result = subprocess.run(["git", "-C", str(self.repo), *args], env=self.env,
                                input=data, capture_output=True, timeout=15)
        self.assertEqual(result.returncode, 0, "fixture Git command failed; output suppressed")
        return result.stdout

    def commit(self):
        self.git("add", "--all")
        self.git("commit", "--quiet", "-m", "synthetic fixture")

    def scan(self):
        return security.scan(self.root, TOOL)

    def plant(self, name="tracked"):
        (self.root / name).write_text("token = " + synthetic_secret() + "\n")

    def test_clean_then_committed_and_deleted_secret_is_detected_in_history(self):
        result = self.scan()
        self.assertEqual(result["index_files"], 2)
        self.plant()
        self.commit()
        (self.root / "tracked").unlink()
        self.commit()
        with self.assertRaises(security.ScanError):
            self.scan()

    def test_history_cannot_be_hidden_by_local_presentation_configuration(self):
        # Put the secret in a root commit in a second disposable repository.
        other = self.base / "root-secret"
        other.mkdir()
        subprocess.run(["git", "init", "--quiet", "--initial-branch=main", str(other)],
                       env=self.env, check=True, capture_output=True)
        def git(*args):
            subprocess.run(["git", "-C", str(other), *args], env=self.env,
                           check=True, capture_output=True, timeout=15)
        git("config", "user.name", "Synthetic")
        git("config", "user.email", "test@example.invalid")
        (other / ".gitleaks.toml").write_bytes(POLICY.read_bytes())
        (other / "tracked").write_text("token = " + synthetic_secret())
        git("add", "--all")
        git("commit", "--quiet", "-m", "synthetic")
        (other / "tracked").write_text("clean")
        git("add", "--all")
        git("commit", "--quiet", "-m", "synthetic")
        git("config", "log.showRoot", "false")
        git("config", "format.pretty", "oneline")
        git("config", "diff.noprefix", "true")
        with self.assertRaises(security.ScanError):
            security.scan(other, TOOL)

    def test_history_cannot_be_hidden_by_binary_attributes(self):
        for attribute in ("project", "info"):
            if attribute == "project":
                (self.root / ".gitattributes").write_text("tracked -diff\n")
            else:
                (self.repo / ".git/info/attributes").write_text('"project space/tracked" -diff\n')
            self.plant()
            self.commit()
            (self.root / "tracked").write_text("clean")
            self.commit()
            with self.subTest(attribute=attribute), self.assertRaises(security.ScanError):
                self.scan()

    def test_history_does_not_execute_configured_textconv_program(self):
        marker = self.base / "must-not-run"
        command = self.base / "textconv"
        command.write_text("#!/bin/sh\nprintf executed > '" + str(marker) + "'\ncat \"$1\"\n")
        command.chmod(0o700)
        self.git("config", "diff.synthetic.textconv", str(command))
        (self.root / ".gitattributes").write_text("tracked diff=synthetic\n")
        self.plant()
        self.commit()
        (self.root / "tracked").write_text("clean")
        self.commit()
        with self.assertRaises(security.ScanError):
            self.scan()
        self.assertFalse(marker.exists(), "external textconv executed")

    def test_incomplete_shallow_or_grafted_history_is_rejected(self):
        gitdir = self.repo / ".git"
        (gitdir / "shallow").write_bytes(self.git("rev-parse", "HEAD"))
        with self.assertRaises(security.ScanError):
            self.scan()
        (gitdir / "shallow").unlink()
        (gitdir / "info/grafts").write_text("")
        with self.assertRaises(security.ScanError):
            self.scan()

    def test_mutable_ancestry_metadata_cannot_hide_history_after_preflight(self):
        self.plant()
        self.commit()
        (self.root / "tracked").write_text("clean")
        self.commit()
        head = self.git("rev-parse", "HEAD")
        original = security.scanner
        self.git("config", "advice.graftFileDeprecated", "false")
        for kind in ("grafts", "shallow"):
            metadata = self.repo / ".git" / ("info/grafts" if kind == "grafts" else "shallow")
            def inject(tool, args, private, env, cancellation):
                if args[0] != "git":
                    return original(tool, args, private, env, cancellation)
                metadata.write_bytes(head)
                try:
                    return original(tool, args, private, env, cancellation)
                finally:
                    metadata.unlink(missing_ok=True)
            with self.subTest(kind=kind), mock.patch.object(security, "scanner", side_effect=inject):
                with self.assertRaises(security.ScanError):
                    self.scan()

    def test_cancellation_during_final_acquisition_cannot_succeed(self):
        original = security.git
        count = 0
        cancellation = security.Cancellation()
        def cancel(*args, **kwargs):
            nonlocal count
            result = original(*args, **kwargs)
            if args[2:] == ("rev-parse", "--verify", "HEAD"):
                count += 1
                if count == 2:
                    cancellation.request(15)
            return result
        with mock.patch.object(security, "git", side_effect=cancel):
            with self.assertRaises(security.RunCancelled):
                security.scan(self.root, TOOL, cancellation)

    def test_history_keeps_merged_away_side_branch_content(self):
        self.git("checkout", "--quiet", "-b", "feature")
        self.plant()
        self.commit()
        (self.root / "tracked").write_text("clean\n")
        self.commit()
        self.git("checkout", "--quiet", "main")
        (self.repo / "sibling").write_text("clean")
        self.commit()
        self.git("merge", "--quiet", "--no-ff", "-m", "synthetic merge", "feature")
        with self.assertRaises(security.ScanError):
            self.scan()

    def test_history_keeps_content_introduced_only_by_merge(self):
        self.git("checkout", "--quiet", "-b", "feature")
        (self.repo / "feature").write_text("clean")
        self.commit()
        self.git("checkout", "--quiet", "main")
        (self.repo / "main").write_text("clean")
        self.commit()
        self.git("merge", "--quiet", "--no-ff", "--no-commit", "feature")
        self.plant()
        self.commit()
        (self.root / "tracked").write_text("clean\n")
        self.commit()
        with self.assertRaises(security.ScanError):
            self.scan()

    def test_staged_only_content_survives_clean_or_deleted_working_copy(self):
        for state in ("clean", "deleted"):
            with self.subTest(state=state):
                self.plant("new staged")
                self.git("add", "--", "project space/new staged")
                if state == "clean":
                    (self.root / "new staged").write_text("clean\n")
                else:
                    (self.root / "new staged").unlink()
                with self.assertRaises(security.ScanError):
                    self.scan()

    def test_unstaged_and_untracked_files_with_unusual_names(self):
        for name in ("tracked", "-untracked space\nname"):
            with self.subTest(kind="tracked" if name == "tracked" else "untracked"):
                self.plant(name)
                with self.assertRaises(security.ScanError):
                    self.scan()
                (self.root / name).write_text("clean\n")

    def test_ignored_untracked_is_not_delivered_but_ignored_tracked_is_scanned(self):
        (self.root / ".gitignore").write_text("ignored\ntracked\n")
        self.plant("ignored")
        self.scan()
        self.plant("tracked")
        with self.assertRaises(security.ScanError):
            self.scan()

    def test_tracked_directory_deletion_keeps_index_coverage(self):
        (self.root / "directory").mkdir()
        (self.root / "directory/file").write_text("clean")
        self.commit()
        (self.root / "directory/file").unlink()
        (self.root / "directory").rmdir()
        self.scan()

    def test_working_symlink_cannot_reach_external_content(self):
        sentinel = self.base / "external"
        sentinel.write_text("external content")
        (self.root / "tracked").unlink()
        (self.root / "tracked").symlink_to(sentinel)
        with self.assertRaises(OSError):
            self.scan()
        self.assertEqual(sentinel.read_text(), "external content")

    def test_cancellation_before_version_probe_cleans_private_state(self):
        cancellation = security.Cancellation()
        cancellation.request(15)
        original = tempfile.TemporaryDirectory
        captured = []
        def owned(*args, **kwargs):
            kwargs["dir"] = self.base
            directory = original(*args, **kwargs)
            captured.append(Path(directory.name))
            return directory
        with mock.patch.object(security.tempfile, "TemporaryDirectory", side_effect=owned):
            with self.assertRaises(security.RunCancelled):
                security.scan(self.root, TOOL, cancellation)
        self.assertFalse(any(path.exists() for path in captured))

    def test_sibling_secret_is_outside_project_history_and_working_scope(self):
        (self.repo / "outside").write_text("token = " + synthetic_secret())
        self.commit()
        self.scan()

    def test_approved_synthetic_allowlist_is_preserved(self):
        (self.root / "synthetic").write_text("google_key = AIzaSyDUMMYdummy1234567890\n")
        self.scan()

    def test_inline_suppression_cannot_replace_reviewed_policy(self):
        self.plant()
        with (self.root / "tracked").open("a") as stream:
            stream.write("# gitleaks:allow\n")
        # The directive must be on the same line to trigger Gitleaks' bypass.
        content = (self.root / "tracked").read_text().replace("\n#", " #")
        (self.root / "tracked").write_text(content)
        for stage in ("working", "index", "history"):
            if stage == "index":
                self.git("add", "--all")
            if stage == "history":
                self.commit()
                (self.root / "tracked").write_text("clean")
            with self.subTest(stage=stage), self.assertRaises(security.ScanError):
                self.scan()

    def test_environment_and_ignore_files_cannot_hide_untracked_secret(self):
        self.plant("untracked")
        (self.root / ".gitleaksignore").write_text("untracked:github-pat:1\n")
        with mock.patch.dict(os.environ, {"GITLEAKS_CONFIG_TOML": '[allowlist]\nregexes = [".*"]',
                                         "GIT_INDEX_FILE": str(self.base / "missing-index")}):
            with self.assertRaises(security.ScanError):
                self.scan()

    def test_index_symlink_submodule_and_working_fifo_fail_closed(self):
        self.git("update-index", "--add", "--cacheinfo", "160000," + self.git(
            "rev-parse", "HEAD").decode().strip() + ",project space/submodule")
        with self.assertRaises(security.ScanError):
            self.scan()
        self.git("update-index", "--force-remove", "--", "project space/submodule")
        (self.root / "tracked").unlink()
        os.mkfifo(self.root / "tracked")
        with self.assertRaises(security.ScanError):
            self.scan()

    def test_source_and_index_mutation_during_scan_cannot_pass(self):
        original = security.scanner
        for target in ("working", "index"):
            count = 0
            def mutate(*args, **kwargs):
                nonlocal count
                original(*args, **kwargs)
                count += 1
                if count == 1:
                    (self.root / "tracked").write_text("changed " + target)
                    if target == "index":
                        self.git("add", "--", "project space/tracked")
            with self.subTest(target=target), mock.patch.object(security, "scanner", side_effect=mutate):
                with self.assertRaises(security.ScanError):
                    self.scan()

    def test_failure_output_contains_neither_source_nor_scanner_diagnostic(self):
        self.plant()
        result = subprocess.run([sys.executable, str(Path(security.__file__).resolve()),
                                 "--root", str(self.root), "--tool", str(TOOL)],
                                capture_output=True, text=True, timeout=60)
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse(synthetic_secret() in result.stdout + result.stderr, "synthetic source leaked")
        self.assertNotIn("token =", result.stdout + result.stderr)
        self.assertEqual(result.stdout, "")
        self.assertEqual(result.stderr, "secret scan failed; raw findings and input details suppressed\n")

    def test_private_snapshot_cleanup_on_success_and_failure(self):
        original = tempfile.TemporaryDirectory
        captured = []
        def owned(*args, **kwargs):
            kwargs["dir"] = self.base
            directory = original(*args, **kwargs)
            captured.append(Path(directory.name))
            return directory
        with mock.patch.object(security.tempfile, "TemporaryDirectory", side_effect=owned):
            self.scan()
            self.plant()
            with self.assertRaises(security.ScanError):
                self.scan()
        self.assertEqual(len(captured), 2)
        self.assertFalse(any(path.exists() for path in captured))


if __name__ == "__main__":
    unittest.main()
