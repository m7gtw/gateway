"""Deterministic offline-replay contracts: no network, no real
scanner. Fake tools are small scripts; the real pinned scanners run in the
documented capture/replay procedure, not here."""

import hashlib
import json
import os
import re
from pathlib import Path
import stat
import subprocess
import sys
import tarfile
import tempfile
import unittest

import security_bundle as bundle
import security_capture as capture
import security_replay as replay
from test_process import Cancellation
from test_security_capture import lock as npm_lock, npm_report

ROOT = Path(__file__).resolve().parent.parent
TOOLCHAIN = {"go": "go version go1.0.0 test/test", "node": "v0.0.0", "npm": "0.0.0", "helm": "v0.0.0+g0000000"}
SOURCE = {"head": "a" * 40, "index_sha256": "b" * 64, "clean": True}


def script(path, body):
    path.write_text("#!/bin/sh\n" + body)
    path.chmod(path.stat().st_mode | stat.S_IXUSR)
    return path


class Fixture(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.dir = Path(self.temp.name).resolve()
        self.tools = self.dir / "tools"
        self.tools.mkdir()
        for name in replay.SCANNERS:
            script(self.tools / name, "exit 0\n")
        self.private = self.dir / "private"
        self.private.mkdir()
        self.env = replay.go_environment(self.private, self.dir / "modcache")
        self.cancel = Cancellation()

    def tearDown(self):
        self.temp.cleanup()

    def runner(self, root=None):
        return replay.Runner(root or ROOT, self.env, self.cancel, "allow")

    def make_bundle(self, mutate=None, name="pub-1"):
        lock = replay.lock(ROOT)["advisories"]
        meta = {"purpose": "security-intelligence-capture-not-a-ship-verdict",
                "inputs": capture.inputs(ROOT, self.cancel), "source": dict(SOURCE),
                "tools": {n: bundle.digest_file(self.tools / n) for n in replay.SCANNERS}
                | {k: {"version": v} for k, v in TOOLCHAIN.items()},
                "sources": {"go": {"url": lock["go_vulndb"]["source"], "publisher_modified": "2026-01-01T00:00:00Z"},
                            "trivy": {"database_repository": lock["trivy_db"]["source"]},
                            "npm": {t: {"registry": lock["npm_registry"]["source"]} for t in replay.NPM_TREES}}}
        if mutate:
            mutate(meta)
        staging = self.dir / ("staging-" + name)
        (staging / "payload").mkdir(parents=True)
        (staging / "payload/marker.txt").write_text("synthetic advisory data")
        out = self.dir / "bundles"
        bundle.publish(staging, out, name, meta, self.cancel)
        return out / name


class NetworkDenial(Fixture):
    @unittest.skipUnless(sys.platform == "darwin" or sys.platform.startswith("linux"), "platform without denial")
    def test_descendant_connection_is_denied_and_control_connects(self):
        try:
            proof = replay.prove_network_denied(self.env, self.cancel)
        except replay.ReplayError as error:
            if "listener unavailable" in str(error) or "control failed" in str(error):
                if os.environ.get("SECURITY_REPLAY_REQUIRE_DENIAL") == "1":
                    raise
                self.skipTest("host forbids the probe listener")
            raise
        self.assertTrue(proof["control_connected"])
        self.assertNotEqual(proof["denied_descendant_exit"], 0)

    def test_wrapper_that_does_not_deny_is_refused(self):
        try:
            replay.prove_network_denied(self.env, self.cancel, wrap=lambda argv: argv)
        except replay.ReplayError as error:
            if "listener unavailable" in str(error):
                if os.environ.get("SECURITY_REPLAY_REQUIRE_DENIAL") == "1":
                    raise
                self.skipTest("host forbids the probe listener")
            self.assertIn("not enforced", str(error))
        else:
            self.fail("a wrapper that does not deny was accepted")

    def test_wrapper_that_never_runs_the_probe_is_refused(self):
        # A nested sandbox-exec exits 71 and a failed unshare exits 1 without
        # running anything: a nonzero status alone proves no denial.
        for status in ("71", "1"):
            try:
                replay.prove_network_denied(self.env, self.cancel, wrap=lambda argv, s=status: ["sh", "-c", "exit " + s])
            except replay.ReplayError as error:
                if "listener unavailable" in str(error):
                    self.skipTest("host forbids the probe listener")
                self.assertIn("does not run programs", str(error))
            else:
                self.fail("a wrapper that runs nothing was accepted")


class BundleIdentity(Fixture):
    def check(self, path, source=SOURCE):
        return replay.check_bundle(ROOT, path, self.tools, self.cancel, TOOLCHAIN, dict(source))

    def test_source_tree_must_be_the_captured_clean_commit(self):
        path = self.make_bundle()
        with self.assertRaisesRegex(replay.ReplayError, "uncommitted"):
            self.check(path, SOURCE | {"clean": False})
        with self.assertRaisesRegex(replay.ReplayError, "not the commit"):
            self.check(path, SOURCE | {"head": "c" * 40})
        with self.assertRaisesRegex(replay.ReplayError, "not the commit"):
            self.check(path, SOURCE | {"index_sha256": "d" * 64})

    def test_bundle_from_an_unclean_tree_gives_no_verdict(self):
        def unclean(meta):
            meta["source"]["clean"] = False
        with self.assertRaisesRegex(replay.ReplayError, "unclean"):
            self.check(self.make_bundle(unclean))

    def test_exact_bundle_tools_and_toolchain_pass(self):
        self.assertEqual(self.check(self.make_bundle())["publication"], "pub-1")

    def test_altered_payload_fails_integrity(self):
        path = self.make_bundle()
        (path / "data/marker.txt").write_text("changed")
        with self.assertRaisesRegex(replay.ReplayError, "integrity"):
            self.check(path)

    def test_source_input_drift_is_named(self):
        def drift(meta):
            meta["inputs"]["go.sum"] = {"sha256": "0" * 64, "bytes": 1}
        with self.assertRaisesRegex(replay.ReplayError, "go.sum"):
            self.check(self.make_bundle(drift))

    def test_compose_verdict_inputs_are_bound(self):
        # Check-compose.py builds the offline document with
        # offline_bundle.compose_document, and cmd/composecheck (with its
        # regexp wrapper) decides the exit: a change to any of them must
        # change the publication's inputs and the pinned policies.
        import importlib.util
        spec = importlib.util.spec_from_file_location("check_security_inputs", ROOT / "scripts/check-security-inputs.py")
        pinned = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(pinned)
        for name in ("scripts/offline_bundle.py", "cmd/composecheck/main.go", "internal/lazyregexp/lazyregexp.go",
                     "scripts/check-compose.py", "internal/composecheck/check.go", "internal/composecheck/exceptions.go"):
            with self.subTest(name=name):
                self.assertIn(name, capture.INPUTS)
                self.assertIn(name, pinned.REQUIRED_POLICIES)
                self.assertIn(name, replay.lock(ROOT)["policies"])

                def missing(meta, name=name):
                    del meta["inputs"][name]

                def changed(meta, name=name):
                    meta["inputs"][name] = {"sha256": "0" * 64, "bytes": 1}
                for mutate, tag in ((missing, "missing"), (changed, "changed")):
                    with self.assertRaisesRegex(replay.ReplayError, "differ from the bundle: .*" + name.replace(".", r"\.")):
                        self.check(self.make_bundle(mutate, name=tag + "-" + name.replace("/", "-")))

    def test_replaced_scanner_is_refused(self):
        path = self.make_bundle()
        script(self.tools / "trivy", "echo replaced\n")
        with self.assertRaisesRegex(replay.ReplayError, "trivy"):
            self.check(path)

    def test_other_toolchain_is_refused(self):
        path = self.make_bundle()
        with self.assertRaisesRegex(replay.ReplayError, "toolchain version differs: go|toolchain version differs from the bundle: go"):
            replay.check_bundle(ROOT, path, self.tools, self.cancel, TOOLCHAIN | {"go": "go version go9.9.9"}, dict(SOURCE))

    def test_foreign_advisory_source_is_refused(self):
        def foreign(meta):
            meta["sources"]["go"]["url"] = "https://mirror.invalid/vulndb.zip"
        with self.assertRaisesRegex(replay.ReplayError, "sources differ"):
            self.check(self.make_bundle(foreign))

    def test_not_a_capture_bundle(self):
        def other(meta):
            meta["purpose"] = "something-else"
        with self.assertRaisesRegex(replay.ReplayError, "not a security capture"):
            self.check(self.make_bundle(other))


class SourceIdentity(Fixture):
    def test_commit_index_and_dirtiness_are_observed(self):
        import subprocess
        from security_secrets import environment
        repo = self.dir / "repo"
        repo.mkdir()
        env = environment(self.private) | {"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.invalid",
                                           "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.invalid"}
        (repo / "a.go").write_text("package a\n")
        for args in (["init", "-q"], ["add", "a.go"], ["commit", "-q", "-m", "x"]):
            subprocess.run(["g" + "it", "-C", str(repo), *args], env=env, check=True, capture_output=True)
        clean = capture.source_identity(repo, env)
        self.assertTrue(clean["clean"])
        (repo / "a.go").write_text("package a // changed\n")
        self.assertFalse(capture.source_identity(repo, env)["clean"])
        (repo / "a.go").write_text("package a\n")
        (repo / "new.go").write_text("package a\n")
        dirty = capture.source_identity(repo, env)
        self.assertFalse(dirty["clean"])
        self.assertEqual(dirty["head"], clean["head"])
        git = lambda *a: subprocess.run(["g" + "it", "-C", str(repo), *a], env=env, check=True, capture_output=True)
        # Hidden from git status, still read by the scanners.
        (repo / ".git/info/exclude").write_text("new.go\n")
        self.assertFalse(capture.source_identity(repo, env)["clean"])
        (repo / "new.go").unlink()
        self.assertTrue(capture.source_identity(repo, env)["clean"])
        git("update-index", "--skip-worktree", "a.go")
        self.assertFalse(capture.source_identity(repo, env)["clean"])
        git("update-index", "--no-skip-worktree", "a.go")
        git("update-index", "--assume-unchanged", "a.go")
        self.assertFalse(capture.source_identity(repo, env)["clean"])

    def test_unscanned_outputs_and_identical_generated_copies_stay_clean(self):
        import subprocess
        from security_secrets import environment
        repo = self.dir / "repo"
        (repo / "api").mkdir(parents=True)
        env = environment(self.private) | {"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.invalid",
                                           "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.invalid"}
        (repo / "api/openapi.yaml").write_text("openapi: 3.1.0\n")
        (repo / ".gitignore").write_text("docs-site/dist/\ndocs-site/dist-hosted/\ndocs-site/public/openapi.yaml\ntest-results/\nbuild/\n")
        for args in (["init", "-q"], ["add", "."], ["commit", "-q", "-m", "x"]):
            subprocess.run(["g" + "it", "-C", str(repo), *args], env=env, check=True, capture_output=True)
        # The site builds (the gateway's and the hosted one) and earlier
        # bundles: no scanner reads them.
        for path in ("docs-site/dist/openapi.yaml", "docs-site/dist-hosted/docs/openapi.yaml", "test-results/security-inputs/x/policy.yaml"):
            (repo / path).parent.mkdir(parents=True, exist_ok=True)
            (repo / path).write_text("kind: Pod\n")
        copy = repo / "docs-site/public/openapi.yaml"
        copy.parent.mkdir(parents=True)
        copy.write_text("openapi: 3.1.0\n")
        self.assertTrue(capture.source_identity(repo, env)["clean"])
        # A generated copy that drifted from its tracked source is read by
        # the scanners, and so is any other ignored scanned file.
        copy.write_text("openapi: 3.1.0\nkind: Pod\n")
        self.assertFalse(capture.source_identity(repo, env)["clean"])
        copy.write_text("openapi: 3.1.0\n")
        # The Go analyses walk ./... whatever .gitignore says.
        stray = repo / "test-results/x/main.go"
        stray.parent.mkdir(parents=True, exist_ok=True)
        stray.write_text("package main\n")
        self.assertFalse(capture.source_identity(repo, env)["clean"])
        stray.unlink()
        self.assertTrue(capture.source_identity(repo, env)["clean"])
        (repo / "build").mkdir()
        (repo / "build/deploy.yaml").write_text("kind: Pod\n")
        self.assertFalse(capture.source_identity(repo, env)["clean"])


class NpmReplay(Fixture):
    def tree(self, report=None, code=0, lockdoc=None, settings=None, deps=1, counts=None, exceptions="rules:\n"):
        root, data = self.dir / "root", self.dir / "bundle"
        root.mkdir(parents=True, exist_ok=True)
        (root / ".npm-audit-exceptions.yaml").write_text(exceptions)
        for t in replay.NPM_TREES:
            (root / t).mkdir(parents=True, exist_ok=True)
            (root / t / "package-lock.json").write_text(json.dumps(lockdoc or npm_lock()))
            (data / "data/npm").mkdir(parents=True, exist_ok=True)
            (data / "data/npm" / (t + ".json")).write_text(json.dumps(report or npm_report()))
        rep = report or npm_report()
        manifest = {"sources": {"npm": {t: {"settings": settings or replay.NPM_SETTINGS, "exit_code": code,
                                            "dependencies": deps,
                                            "vulnerabilities": counts or rep["metadata"]["vulnerabilities"]}
                                        for t in replay.NPM_TREES}}}
        return root, data, manifest

    def test_clean_recorded_reports_pass(self):
        ok, detail = replay.check_npm(*self.tree())
        self.assertTrue(ok)
        self.assertEqual(detail["web"]["vulnerabilities"]["total"], 0)

    def test_low_or_higher_finding_fails_the_verdict(self):
        for severity in ("low", "moderate", "high", "critical"):
            ok, detail = replay.check_npm(*self.tree(npm_report(severity), code=1))
            self.assertFalse(ok, severity)
            self.assertEqual(detail["web"]["findings"], ["fixture"])

    def test_an_accepted_advisory_passes_only_in_its_tree(self):
        # The fixture's advisory, given a GitHub ID, accepted in the
        # documentation site's tree only: the console's report still fails.
        report = npm_report("moderate")
        report["vulnerabilities"]["fixture"]["via"][0]["url"] = "https://github.com/advisories/GHSA-4x64-245j-54h4"
        accepted = ("rules:\n  - id: GHSA-4x64-245j-54h4\n    paths:\n" + "".join(
            f"      - {t}: 1\n" for t in replay.NPM_TREES) + "    statement: accepted in the fixture for this test only\n")
        ok, detail = replay.check_npm(*self.tree(report, code=1, exceptions=accepted))
        self.assertTrue(ok)
        self.assertEqual(detail["refused"], 0)
        docs_only = accepted.replace("      - web: 1\n", "")
        ok, detail = replay.check_npm(*self.tree(report, code=1, exceptions=docs_only))
        self.assertFalse(ok)
        self.assertEqual(detail["refused"], 1)
        with self.assertRaisesRegex(replay.ReplayError, "exceptions"):
            replay.check_npm(*self.tree(report, code=1, exceptions="not the format\n"))

    def test_info_only_passes(self):
        ok, _ = replay.check_npm(*self.tree(npm_report("info"), code=0))
        self.assertTrue(ok)

    def test_malformed_report_inconsistent_exit_and_altered_lock_fail(self):
        broken = npm_report()
        broken["metadata"]["vulnerabilities"]["total"] = 3
        with self.assertRaises(replay.ReplayError):
            replay.check_npm(*self.tree(broken))
        with self.assertRaises(replay.ReplayError):
            replay.check_npm(*self.tree(npm_report("high"), code=0))
        altered = npm_lock()
        altered["packages"]["node_modules/extra"] = {"version": "9.9.9"}
        with self.assertRaises(replay.ReplayError):
            replay.check_npm(*self.tree(lockdoc=altered))

    def test_other_settings_or_summary_fail(self):
        with self.assertRaisesRegex(replay.ReplayError, "settings"):
            replay.check_npm(*self.tree(settings=replay.NPM_SETTINGS | {"audit_level": "high"}))
        with self.assertRaisesRegex(replay.ReplayError, "summary"):
            replay.check_npm(*self.tree(deps=2))


class Scanners(Fixture):
    def test_secret_scan_script_imports_under_isolated_python(self):
        # check_gitleaks runs it with -I from the replay's root.
        import subprocess
        script = Path(replay.__file__).resolve().parent / "security_secrets.py"
        result = subprocess.run([sys.executable, "-I", str(script), "--help"], cwd=self.dir,
                                capture_output=True, text=True, timeout=30)
        self.assertEqual(result.returncode, 0, "security_secrets.py does not start under python3 -I")

    def test_unknown_exit_status_is_not_a_verdict(self):
        script(self.tools / "gosec", "exit 5\n")
        with self.assertRaisesRegex(replay.ReplayError, "gosec failed with an unknown exit"):
            replay.check_gosec(self.runner(), self.tools, self.private)

    def gosec(self, report, status):
        body = ('while [ "$1" != "-out" ]; do shift; done; out=$2\n'
                "cat > \"$out\" <<'EOF'\n" + json.dumps(report) + "\nEOF\nexit " + str(status) + "\n")
        script(self.tools / "gosec", body)

    def test_gosec_must_analyse_every_package_and_agree(self):
        issue = {"rule_id": "G115", "file": str(ROOT / "x.go"), "line": "3"}
        self.gosec({"Issues": [], "Stats": {"files": 9}, "Golang errors": {str(ROOT / "a.go"): [{"error": "type"}]}}, 1)
        ok, detail = replay.check_gosec(self.runner(), self.tools, self.private)
        # Reported, not decided here: gosec-packages must analyse every package.
        self.assertTrue(ok)
        self.assertEqual(detail["unanalysed"], ["a.go"])
        # A clean, completely analysed tree is a passing verdict.
        self.gosec({"Issues": [], "Stats": {"files": 9}}, 0)
        ok, detail = replay.check_gosec(self.runner(), self.tools, self.private)
        self.assertTrue(ok)
        self.assertEqual(detail, {"issues": [], "unanalysed": []})
        self.gosec({"Issues": [], "Stats": {"files": 9}, "Golang errors": {str(ROOT / "a.go"): [{"error": "type"}]}}, 0)
        with self.assertRaisesRegex(replay.ReplayError, "disagrees"):
            replay.check_gosec(self.runner(), self.tools, self.private)
        self.gosec({"Issues": [], "Stats": {"files": 0}}, 0)
        with self.assertRaisesRegex(replay.ReplayError, "no file"):
            replay.check_gosec(self.runner(), self.tools, self.private)
        self.gosec({"Issues": [], "Stats": {"files": 9}}, 1)
        with self.assertRaisesRegex(replay.ReplayError, "disagrees"):
            replay.check_gosec(self.runner(), self.tools, self.private)
        self.gosec({"Issues": [issue], "Stats": {"files": 9}}, 1)
        ok, detail = replay.check_gosec(self.runner(), self.tools, self.private)
        self.assertFalse(ok)
        self.assertEqual(detail["issues"], [["G115", "x.go", "3"]])

    def golangci(self, report, status):
        body = ('while [ "$1" != "--output.json.path" ]; do shift; done; out=$2\n'
                "cat > \"$out\" <<'EOF'\n" + json.dumps(report) + "\nEOF\nexit " + str(status) + "\n")
        script(self.tools / "golangci", body)

    def test_gosec_packages_fails_closed_on_any_unanalysed_package(self):
        # Gosec's file-list loading left the late files of the large
        # packages unanalysed; the per-package run must cover them all.
        ran = {"Linters": [{"Name": "gosec", "Enabled": True}]}
        finding = {"FromLinter": "gosec", "Text": "G115: integer overflow", "Pos": {"Filename": str(ROOT / "x.go"), "Line": 7}}
        typecheck = {"FromLinter": "typecheck", "Text": "undefined: Server", "Pos": {"Filename": str(ROOT / "internal/gateway/saml.go"), "Line": 1}}
        self.golangci({"Issues": [], "Report": ran}, 0)
        ok, detail = replay.check_gosec_packages(self.runner(), self.tools, self.private)
        self.assertTrue(ok)
        self.assertEqual(detail, {"issues": [], "unanalysed": [], "nolint": []})
        self.golangci({"Issues": [finding], "Report": ran}, 1)
        ok, detail = replay.check_gosec_packages(self.runner(), self.tools, self.private)
        self.assertFalse(ok)
        self.assertEqual(detail["issues"], [["G115", "x.go", "7"]])
        self.golangci({"Issues": [typecheck], "Report": ran}, 1)
        ok, detail = replay.check_gosec_packages(self.runner(), self.tools, self.private)
        self.assertFalse(ok)
        self.assertEqual(detail["unanalysed"], ["internal/gateway/saml.go"])
        self.golangci({"Issues": [], "Report": {"Linters": [{"Name": "gosec", "Enabled": False}]}}, 0)
        with self.assertRaisesRegex(replay.ReplayError, "did not run gosec"):
            replay.check_gosec_packages(self.runner(), self.tools, self.private)
        self.golangci({"Issues": [], "Report": ran}, 1)
        with self.assertRaisesRegex(replay.ReplayError, "disagrees"):
            replay.check_gosec_packages(self.runner(), self.tools, self.private)
        script(self.tools / "golangci", "exit 3\n")
        with self.assertRaisesRegex(replay.ReplayError, "unknown exit"):
            replay.check_gosec_packages(self.runner(), self.tools, self.private)
        # relative-path-mode wd: names relative to the root, as gosec's are.
        relative = dict(finding, Pos={"Filename": "internal/gateway/x.go", "Line": 7})
        self.golangci({"Issues": [relative], "Report": ran}, 1)
        ok, detail = replay.check_gosec_packages(self.runner(), self.tools, self.private)
        self.assertEqual(detail["issues"], [["G115", "internal/gateway/x.go", "7"]])
        for setting in ("relative-path-mode: wd", "generated: disable", "presets: []", "max-issues-per-linter: 0",
                        "max-same-issues: 0", "severity: medium", "confidence: medium", "enable: [gosec]"):
            self.assertIn(setting, replay.GOLANGCI_CONFIG)

    def test_nolint_in_shipped_go_code_is_refused(self):
        # golangci-lint honours //nolint; standalone gosec does not.
        root = self.dir / "src"
        (root / "internal/a").mkdir(parents=True)
        (root / "internal/a/a.go").write_text("package a\n")
        (root / "internal/a/a_test.go").write_text("package a // nolint:gosec\n")
        self.assertEqual(replay.nolint_directives(root), [])
        (root / "internal/a/b.go").write_text("package a\nvar x = 1 //nolint:gosec\n")
        self.assertEqual(replay.nolint_directives(root), ["internal/a/b.go"])
        self.assertEqual(replay.nolint_directives(ROOT), [])

    def test_every_tracked_deploy_directory_is_classified(self):
        # A new deploy directory must be named as shipped or as tooling before
        # the configuration scope can be trusted.
        import subprocess
        tracked = subprocess.run(["g" + "it", "-C", str(ROOT), "ls-files", "deploy"], capture_output=True,
                                 text=True, check=True).stdout.split()
        tops = {"/".join(p.split("/")[:2]) for p in tracked if p.count("/") >= 2}
        unknown = sorted(t for t in tops if t not in replay.PRODUCT_CONFIG and t != "deploy/validation")
        self.assertEqual(unknown, [])

    def test_no_tooling_configuration_reaches_the_scan(self):
        # A validation kit added without its CONFIG_TOOLING_EXCLUDED entry
        # (windows-gce, found only by the 0.0.1 release scan) fails here, in
        # every gate, instead of blocking a release.
        files, charts, terraform = replay.expected_config_targets(ROOT)
        scanned = sorted(t for t in files | charts | terraform if t.startswith(replay.TOOLING_ROOTS))
        self.assertEqual(scanned, [])

    def test_configuration_exclusions_never_name_product_paths(self):
        # Decided 2026-11-19: only named tooling directories.
        # The and validation kits, which broke the replay's
        # coverage (unrendered kit templates) and verdict (their Terraform).
        self.assertEqual(replay.tooling_exclusions(), ("deploy/validation/cloudsql", "deploy/validation/gke-multiregion",
                                                       "deploy/validation/gke-vault",
                                                       "deploy/validation/loadtest-gce",
                                                       "deploy/validation/sagemaker-endpoint",
                                                       "deploy/validation/windows-ec2",
                                                       "deploy/validation/windows-gce",
                                                       "docs/benchmarks/kit/terraform"))
        for path in ("deploy/helm/gateway", "deploy", "deploy/validation", "deploy/validation/*", "Dockerfile",
                     "deploy/kubernetes", "deploy/base", "docs/benchmarks/../../deploy/helm", "docs", ".",
                     "deploy/validation/cloudsql/", "deploy/profiles/ha", "docs/benchmarks/kit/terraform*"):
            with self.subTest(path=path), self.assertRaises(replay.ReplayError):
                replay.tooling_exclusions({path: "reason"})
        with self.assertRaises(replay.ReplayError):
            replay.tooling_exclusions({"deploy/validation/cloudsql": " "})
        files, charts, terraform = replay.expected_config_targets(ROOT)
        self.assertFalse(any(t.startswith(replay.tooling_exclusions()) for t in files | terraform))
        self.assertIn("deploy/helm/gateway", charts)
        self.assertIn("Dockerfile", files)

    def test_trivy_fs_must_report_every_lock(self):
        # Every required lock but the last: the trees audited differ between
        # the two repositories, the rule does not.
        report = {"SchemaVersion": 2, "Results": [{"Target": target} for target in replay.FS_TARGETS[:-1]]}
        script(self.tools / "trivy", 'while [ "$1" != "--output" ]; do shift; done; out=$2\n'
               "cat > \"$out\" <<'EOF'\n" + json.dumps(report) + "\nEOF\n")
        with self.assertRaisesRegex(replay.ReplayError, "skipped a required lock"):
            replay.check_trivy_fs(self.runner(), self.tools, self.dir, self.private)

    def test_runner_wraps_commands_when_denied(self):
        if not (sys.platform == "darwin" or sys.platform.startswith("linux")):
            self.skipTest("platform without denial")
        r = replay.Runner(ROOT, self.env, self.cancel, "deny")
        script(self.tools / "probe", "exit 6\n")
        with self.assertRaisesRegex(replay.ReplayError, "probe failed with an unknown exit"):
            r.run([self.tools / "probe"])

    def test_go_environment_ignores_ambient_weakening(self):
        os.environ["GOFLAGS"] = "-mod=mod"
        os.environ["GONOSUMDB"] = "*"
        try:
            env = replay.go_environment(self.private, self.dir)
        finally:
            del os.environ["GOFLAGS"], os.environ["GONOSUMDB"]
        self.assertEqual(env["GOFLAGS"], "-mod=readonly")
        self.assertEqual(env["GONOSUMDB"], "")
        self.assertEqual(env["GOPROXY"], "off")
        self.assertEqual(env["GOTOOLCHAIN"], "local")
        self.assertEqual((env["GOOS"], env["CGO_ENABLED"]), ("linux", "0"))
        self.assertNotIn("TRIVY_IGNOREFILE", env)

    def govulncheck(self, db, called):
        trace = {"module": "stdlib"} | ({"function": "Do"} if called else {})
        out = [{"config": {"db": db, "db_last_modified": "2026-01-01T00:00:00Z"}},
               {"finding": {"osv": "GO-2026-0001", "trace": [trace]}}]
        script(self.tools / "govulncheck", "cat <<'EOF'\n" + "\n".join(json.dumps(m, indent=1) for m in out) + "\nEOF\n")

    def test_govulncheck_must_use_the_bundle_database(self):
        b = self.dir / "b"
        (b / "data/go-db").mkdir(parents=True)
        manifest = {"sources": {"go": {"publisher_modified": "2026-01-01T00:00:00Z"}}}
        self.govulncheck("https://vuln.go.dev", True)
        with self.assertRaisesRegex(replay.ReplayError, "bundle's vulnerability database"):
            replay.check_govulncheck(self.runner(), self.tools, b, manifest)
        uri = (b / "data/go-db").resolve().as_uri()
        self.govulncheck(uri, True)
        ok, detail = replay.check_govulncheck(self.runner(), self.tools, b, manifest)
        self.assertFalse(ok)
        self.assertEqual(detail["called"], ["GO-2026-0001"])
        self.govulncheck(uri, False)
        self.assertTrue(replay.check_govulncheck(self.runner(), self.tools, b, manifest)[0])

    def test_trivy_config_refuses_embedded_checks(self):
        report = {"SchemaVersion": 2, "Results": [{"Target": "Dockerfile", "Misconfigurations": [
            {"ID": "DS-0001", "Severity": "HIGH", "Status": "FAIL"}, {"ID": "DS-0002", "Severity": "LOW", "Status": "PASS"}]}]}
        body = ('while [ "$1" != "--output" ]; do shift; done; out=$2\n'
                "cat > \"$out\" <<'EOF'\n" + json.dumps(report) + "\nEOF\n")
        script(self.tools / "trivy", body + "echo 'Embedded checks are loaded' >&2\n")
        with self.assertRaisesRegex(replay.ReplayError, "embedded fallback"):
            replay.check_trivy_config(self.runner(), self.tools, self.dir, self.private, ROOT)
        markers = "echo 'Checks successfully loaded from disk' >&2\necho 'Checks from disk are loaded' >&2\n"
        script(self.tools / "trivy", body + markers)
        # A tracked manifest Trivy could not parse is absent from its report.
        with self.assertRaisesRegex(replay.ReplayError, "could not parse"):
            replay.check_trivy_config(self.runner(), self.tools, self.dir, self.private, ROOT)
        files, charts, terraform = replay.expected_config_targets(ROOT)
        self.assertIn("Dockerfile", files)
        report["Results"] += [{"Target": t} for t in sorted((files | terraform) - {"Dockerfile"})]
        report["Results"] += [{"Target": c + "/templates/gateway.yaml"} for c in sorted(charts)]
        body = ('while [ "$1" != "--output" ]; do shift; done; out=$2\n'
                "cat > \"$out\" <<'EOF'\n" + json.dumps(report) + "\nEOF\n")
        script(self.tools / "trivy", body + markers)
        ok, detail = replay.check_trivy_config(self.runner(), self.tools, self.dir, self.private, ROOT)
        self.assertFalse(ok)
        self.assertEqual(detail["misconfigurations"], [["Dockerfile", "DS-0001", "HIGH"]])

    def path_runner(self, root):
        """A runner whose PATH finds the fake go and helm in self.tools first."""
        env = self.env | {"PATH": f"{self.tools}:{os.environ.get('PATH', os.defpath)}"}
        return replay.Runner(root, env, self.cancel, "allow")

    def write(self, root, name, text):
        path = root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)

    def test_platform_packages_are_the_constrained_ones_that_build_there(self):
        # Gosec runs for windows and darwin over these, so a package
        # with platform files must be found and one without files there left out.
        root = self.dir / "src"
        self.write(root, "cmd/gateway/main.go", "package main\n")
        self.write(root, "internal/a/a_windows.go", "package a\n")
        self.write(root, "internal/b/b.go", "package b\n")
        self.write(root, "internal/c/c.go", "//go:build wasip1\n\npackage c\n")
        self.write(root, "internal/d/d_windows_test.go", "package d\n")
        self.write(root, "internal/e/e_linux_arm64.go", "package e\n")
        self.write(root, "internal/x/testdata/t_windows.go", "package t\n")
        calls = self.dir / "go-calls"
        script(self.tools / "go", f'echo "$GOOS/$GOARCH $*" >> "{calls}"\n'
               'for a; do case "$a" in ./*) n=1; [ "$a" = ./internal/c ] && n=0; '
               'printf "%s\\t%s\\n" "$PWD/${a#./}" "$n";; esac; done\n')
        got = replay.platform_packages(self.path_runner(root), "windows", "amd64")
        self.assertEqual(got, ["./cmd/gateway", "./internal/a", "./internal/e"])
        self.assertIn("windows/amd64 list -e", calls.read_text())
        self.assertNotIn("./internal/b", calls.read_text())
        self.assertNotIn("./internal/d", calls.read_text())
        # go list that leaves a candidate out describes nothing reliable.
        script(self.tools / "go", 'printf "%s\\t1\\n" "$PWD/cmd/gateway"\n')
        with self.assertRaisesRegex(replay.ReplayError, "did not describe"):
            replay.platform_packages(self.path_runner(root), "windows", "amd64")
        self.assertEqual(replay.GO_PLATFORMS, (("windows", "amd64"), ("darwin", "arm64"), ("darwin", "amd64")))

    def test_platform_analyses_run_for_their_target(self):
        b = self.dir / "b"
        (b / "data/go-db").mkdir(parents=True)
        manifest = {"sources": {"go": {"publisher_modified": "2026-01-01T00:00:00Z"}}}
        uri = (b / "data/go-db").resolve().as_uri()
        out = {"config": {"db": uri, "db_last_modified": "2026-01-01T00:00:00Z"}}
        script(self.tools / "govulncheck", '[ "$GOOS/$GOARCH" = windows/amd64 ] || exit 9\n'
               "cat <<'EOF'\n" + json.dumps(out) + "\nEOF\n")
        ok, detail = replay.check_govulncheck(self.runner(), self.tools, b, manifest, "windows", "amd64")
        self.assertTrue(ok)
        self.assertEqual((detail["goos"], detail["goarch"]), ("windows", "amd64"))
        with self.assertRaisesRegex(replay.ReplayError, "unknown exit"):
            replay.check_govulncheck(self.runner(), self.tools, b, manifest, "darwin", "arm64")
        # gosec: the target's environment and exactly the given packages.
        report = {"Issues": [], "Stats": {"files": 3}}
        script(self.tools / "gosec", '[ "$GOOS/$GOARCH" = darwin/arm64 ] || exit 9\n'
               'for a; do [ "$a" = ./... ] && exit 8; done\n'
               'while [ "$1" != "-out" ]; do shift; done; out=$2\n'
               "cat > \"$out\" <<'EOF'\n" + json.dumps(report) + "\nEOF\n")
        ok, detail = replay.check_gosec(self.runner(), self.tools, self.private, ["./internal/a"], ("darwin", "arm64"))
        self.assertTrue(ok)
        self.assertTrue((self.private / "gosec-darwin-arm64.json").is_file())
        ran = {"Linters": [{"Name": "gosec", "Enabled": True}]}
        script(self.tools / "golangci", '[ "$GOOS/$GOARCH" = darwin/amd64 ] || exit 9\n'
               '[ "$TMPDIR" = "' + str(self.private / "golangci-darwin-amd64") + '" ] || exit 7\n'
               'while [ "$1" != "--output.json.path" ]; do shift; done; out=$2\n'
               "cat > \"$out\" <<'EOF'\n" + json.dumps({"Issues": [], "Report": ran}) + "\nEOF\n")
        ok, _ = replay.check_gosec_packages(self.runner(), self.tools, self.private, ["./internal/a"], ("darwin", "amd64"))
        self.assertTrue(ok)

    def chart(self, templates=("gateway.yaml", "migrations.yaml")):
        root = self.dir / "src"
        for name in templates + ("_helpers.tpl",):
            self.write(root, replay.HELM_CHART + "/templates/" + name, "")
        return root

    def fake_helm(self, renders):
        # Writes the named templates for each profile, as helm --output-dir does.
        cases = "".join(f'  *{p}.yaml) files="{" ".join(t)}";;\n' for p, t in renders.items())
        script(self.tools / "helm", 'for a; do case "$a" in\n' + cases + "esac; done\n"
               'while [ "$1" != "--output-dir" ]; do shift; done; dir=$2/gateway/templates\n'
               'mkdir -p "$dir"; for f in $files; do echo "kind: Job" > "$dir/$f"; done\n')

    def fake_trivy(self, failing=(), dropped=(), markers=True):
        # Reports every file under the scanned directory (its last argument)
        # by its relative path, as Trivy does, except the dropped ones.
        program = ("import json, os, sys\nargs = sys.argv[1:]\nout, root = args[args.index('--output') + 1], args[-1]\n"
                   "names = sorted(os.path.relpath(os.path.join(d, f), root) for d, _, fs in os.walk(root) for f in fs)\n"
                   f"failing, dropped = {list(failing)!r}, {list(dropped)!r}\n"
                   "results = [{'Target': n, 'Misconfigurations': [{'ID': 'KSV-0001', 'Severity': 'HIGH',"
                   " 'Status': 'FAIL' if n in failing else 'PASS'}]} for n in names if n not in dropped]\n"
                   "json.dump({'SchemaVersion': 2, 'Results': results}, open(out, 'w'))\n")
        if markers:
            program += "print('Checks successfully loaded from disk', file=sys.stderr)\nprint('Checks from disk are loaded', file=sys.stderr)\n"
        (self.dir / "fake_trivy.py").write_text(program)
        script(self.tools / "trivy", f'exec "{sys.executable}" "{self.dir / "fake_trivy.py"}" "$@"\n')

    def test_trivy_helm_profiles_must_render_and_report_every_template(self):
        # The chart with its opt-in templates, hooks included.
        root = self.chart()
        prefix = replay.HELM_CHART + "/templates/"
        both = [prefix + "gateway.yaml", prefix + "migrations.yaml"]
        self.fake_helm({"bundled": ["gateway.yaml"], "external": ["gateway.yaml", "migrations.yaml"]})
        self.fake_trivy(failing=[prefix + "migrations.yaml"])
        ok, detail = replay.check_trivy_helm(self.path_runner(root), self.tools, self.dir, self.private, root)
        self.assertFalse(ok)
        self.assertEqual(detail["misconfigurations"], [["external", prefix + "migrations.yaml", "KSV-0001", "HIGH"]])
        self.assertEqual(detail["rendered"]["external"], both)
        self.fake_trivy()
        self.assertTrue(replay.check_trivy_helm(self.path_runner(root), self.tools, self.dir, self.private, root)[0])
        # A template no profile turns on was never scanned.
        self.fake_helm({"bundled": ["gateway.yaml"], "external": ["gateway.yaml"]})
        with self.assertRaisesRegex(replay.ReplayError, "no opt-in Helm profile renders: .*migrations.yaml"):
            replay.check_trivy_helm(self.path_runner(root), self.tools, self.dir, self.private, root)
        # A rendered file Trivy did not report (could not parse) fails.
        self.fake_helm({"bundled": ["gateway.yaml"], "external": ["gateway.yaml", "migrations.yaml"]})
        self.fake_trivy(dropped=[prefix + "migrations.yaml"])
        with self.assertRaisesRegex(replay.ReplayError, "skipped a rendered chart file"):
            replay.check_trivy_helm(self.path_runner(root), self.tools, self.dir, self.private, root)
        self.fake_trivy(markers=False)
        with self.assertRaisesRegex(replay.ReplayError, "embedded fallback"):
            replay.check_trivy_helm(self.path_runner(root), self.tools, self.dir, self.private, root)
        self.assertEqual(replay.HELM_PROFILES, ("deploy/helm/security-scan/bundled.yaml",
                                                "deploy/helm/security-scan/external.yaml"))
        self.assertIn(replay.HELM_CHART + "/templates/migrations.yaml", replay.chart_templates(ROOT))

    def fake_compose(self, root, report, status):
        self.write(root, "scripts/check-compose.py",
                   "import json, sys\nout = sys.argv[sys.argv.index('--json') + 1]\n"
                   f"open(out, 'w').write({json.dumps(json.dumps(report))})\nsys.exit({status})\n")

    def test_compose_verdict_must_agree_with_its_exit(self):
        root = self.dir / "src"
        clean = {"files": ["deploy/docker/compose.yaml"], "unjustified": [], "stale": [], "accepted": [],
                 "stale_exclusions": [], "excluded": []}
        finding = dict(clean, unjustified=[{"rule": "privileged", "path": "deploy/docker/compose.yaml",
                                            "service": "db", "detail": "x"}])
        self.fake_compose(root, clean, 0)
        self.assertTrue(replay.check_compose(self.runner(root), self.private, root)[0])
        self.fake_compose(root, finding, 1)
        ok, detail = replay.check_compose(self.runner(root), self.private, root)
        self.assertFalse(ok)
        self.assertEqual(detail["unjustified"], [["privileged", "deploy/docker/compose.yaml", "db"]])
        for report, status, message in ((finding, 0, "disagrees"), (clean, 1, "disagrees"),
                                        (dict(clean, files=[]), 0, "no Compose file"),
                                        (dict(clean, stale=[{"rule": "x"}]), 0, "disagrees"),
                                        (clean, 2, "unknown exit")):
            self.fake_compose(root, report, status)
            with self.subTest(message=message, status=status), self.assertRaisesRegex(replay.ReplayError, message):
                replay.check_compose(self.runner(root), self.private, root)

    def fake_workflow_lint(self, root, report, status):
        self.write(root, "scripts/check-workflows.py",
                   "import json, sys\nout = sys.argv[sys.argv.index('--json') + 1]\n"
                   f"open(out, 'w').write({json.dumps(json.dumps(report))})\nsys.exit({status})\n")

    def test_workflow_lint_verdict_must_agree_with_its_exit(self):
        root = self.dir / "src"
        clean = {"inputs": [".github/workflows/ci.yml"], "findings": 0, "accepted": 0, "unaccepted": [], "stale": []}
        finding = dict(clean, unaccepted=[{"rule": "template-injection", "path": ".github/workflows/ci.yml",
                                           "line": 9, "severity": "High", "description": "x"}])
        self.fake_workflow_lint(root, clean, 0)
        self.assertTrue(replay.check_zizmor(self.runner(root), self.tools, self.private, root)[0])
        self.fake_workflow_lint(root, finding, 1)
        ok, detail = replay.check_zizmor(self.runner(root), self.tools, self.private, root)
        self.assertFalse(ok)
        self.assertEqual(detail["unaccepted"], [["template-injection", ".github/workflows/ci.yml", 9]])
        for report, status, message in ((finding, 0, "disagrees"), (clean, 1, "disagrees"),
                                        (dict(clean, inputs=[]), 0, "no workflow"),
                                        (dict(clean, stale=[{"rule": "x"}]), 0, "disagrees"),
                                        (clean, 2, "unknown exit")):
            self.fake_workflow_lint(root, report, status)
            with self.subTest(message=message, status=status), self.assertRaisesRegex(replay.ReplayError, message):
                replay.check_zizmor(self.runner(root), self.tools, self.private, root)

    def test_concurrent_checks_keep_their_order_and_raise_the_first_failure(self):
        import time
        ran = []

        def check(name, delay, error=None):
            def run():
                time.sleep(delay)
                ran.append(name)
                if error:
                    raise error
                return name == "a", {"name": name}
            return run
        result = replay.run_checks([("a", check("a", 0.2)), ("b", check("b", 0))], 2)
        self.assertEqual([n for n, _ in result], ["a", "b"])
        self.assertEqual(ran, ["b", "a"])
        ran.clear()
        with self.assertRaisesRegex(replay.ReplayError, "first"):
            replay.run_checks([("a", check("a", 0.2, replay.ReplayError("first"))),
                               ("b", check("b", 0, replay.ReplayError("second"))), ("c", check("c", 0.1))], 3)
        # Every check ran to its end before the failure was raised.
        self.assertEqual(sorted(ran), ["a", "b", "c"])

    def test_serial_checks_wait_without_holding_a_worker(self):
        # Trivy checks waiting for the shared cache held every
        # worker, so the other checks queued behind them. The first serial
        # check here finishes only once the others ran: with the waiting
        # serial check holding the second slot, it would time out.
        import threading
        others_ran, first_done, overlap = threading.Event(), threading.Event(), []

        def first():
            return others_ran.wait(10), {}

        def second():
            overlap.append(not first_done.is_set())
            return True, {}

        def other(name, last=False):
            def run():
                if last:
                    others_ran.set()
                return True, {"name": name}
            return run
        checks = [("t1", lambda: (first(), first_done.set())[0]), ("t2", second),
                  ("a", other("a")), ("b", other("b", last=True))]
        result = replay.run_checks(checks, 2, serial={"t1", "t2"})
        self.assertEqual([n for n, _ in result], ["t1", "t2", "a", "b"])
        self.assertTrue(result[0][1][0], "a serial check starved the others of their workers")
        self.assertEqual(overlap, [False], "serial checks overlapped")
        # The first failure in declared order is raised, a serial one included,
        # after every check ran.
        ran = []

        def failing(name, error=None):
            def run():
                ran.append(name)
                if error:
                    raise error
                return True, {}
            return run
        with self.assertRaisesRegex(replay.ReplayError, "first"):
            replay.run_checks([("a", failing("a")), ("t", failing("t", replay.ReplayError("first"))),
                               ("b", failing("b", replay.ReplayError("second")))], 1, serial={"t"})
        self.assertEqual(sorted(ran), ["a", "b", "t"])
        self.assertEqual(replay.TRIVY_CHECKS, ("trivy-fs", "trivy-config", "trivy-helm", "image", "binaries"))

    def test_live_scan_skips_outputs_and_checks_every_template(self):
        # The live root `trivy config .` scanned the previous
        # run's rendered chart in test-results/, and its Helm loop did not
        # check that the profiles render every template.
        skips = replay.live_config_skips()
        named = skips[1::2]
        self.assertEqual(skips[0::2], ["--skip-dirs"] * len(named))
        self.assertEqual(set(named), set(replay.SKIP_DIRS) | set(replay.tooling_exclusions()))
        self.assertIn("test-results", named)
        scan = (ROOT / "scripts/security-scan.sh").read_text()
        for wiring in ("security_replay.live_config_skips()", "security_replay.HELM_PROFILES",
                       "security_replay.unrendered_templates("):
            self.assertIn(wiring, scan)
        root = self.chart()
        bundled, external = self.dir / "out-bundled", self.dir / "out-external"
        for out, names in ((bundled, ["gateway.yaml"]), (external, ["gateway.yaml"])):
            for name in names:
                self.write(out, replay.HELM_CHART + "/templates/" + name, "kind: Job\n")
        self.assertEqual(replay.unrendered_templates(root, [bundled, external]),
                         [replay.HELM_CHART + "/templates/migrations.yaml"])
        self.write(external, replay.HELM_CHART + "/templates/migrations.yaml", "kind: Job\n")
        self.assertEqual(replay.unrendered_templates(root, [bundled, external]), [])

    def test_staticcheck_exit_must_agree_with_findings(self):
        script(self.tools / "staticcheck", "exit 1\n")
        with self.assertRaisesRegex(replay.ReplayError, "disagrees"):
            replay.check_staticcheck(self.runner(), self.tools)

    def test_deadcode_inverse_control(self):
        script(self.tools / "deadcode", "exit 0\n")
        with self.assertRaisesRegex(replay.ReplayError, "not seeing the binaries"):
            replay.check_deadcode(self.runner(), self.tools)

    def test_deadcode_lists_decide_the_verdict(self):
        # The accepted findings and the test-support packages are the
        # two lists of scripts/dead-code.sh; a stale accepted finding fails.
        root = self.dir / "tree"
        (root / "scripts").mkdir(parents=True)
        (root / "scripts/dead-code-allow.txt").write_text("# reason\ninternal/a/a.go kept\n")
        (root / "scripts/test-support-packages.txt").write_text("# fixtures\ninternal/fixtures\n")
        found = ["internal/a/a.go:3:6: unreachable func: kept", "internal/fixtures/f.go:9:6: unreachable func: Clone"]

        def verdict(lines):
            script(self.tools / "deadcode", "case \"$*\" in *whylive*) echo path ;; *) cat <<'END'\n" + "\n".join(lines) + "\nEND\n;; esac\n")
            return replay.check_deadcode(self.runner(root), self.tools)

        self.assertEqual(verdict(found), (True, {"unreachable": [], "stale_allowed": []}))
        # A package below a test-support package is not that package.
        dead = ["internal/b/b.go:1:6: unreachable func: unused", "internal/fixtures/sub/s.go:1:6: unreachable func: Sub"]
        self.assertEqual(verdict(found + dead), (False, {"unreachable": ["internal/b/b.go unused", "internal/fixtures/sub/s.go Sub"], "stale_allowed": []}))
        self.assertEqual(verdict(found[1:]), (False, {"unreachable": [], "stale_allowed": ["internal/a/a.go kept"]}))
        (root / "scripts/test-support-packages.txt").unlink()
        with self.assertRaisesRegex(replay.ReplayError, "test-support-packages.txt not found"):
            verdict(found)

    def test_empty_or_partial_sbom_is_refused(self):
        sbom = self.dir / "sbom.json"
        sbom.write_text(json.dumps({"bomFormat": "CycloneDX", "components": []}))
        with self.assertRaisesRegex(replay.ReplayError, "empty"):
            replay.sbom_inventory(sbom)
        sbom.write_text("{not json")
        with self.assertRaisesRegex(replay.ReplayError, "malformed"):
            replay.sbom_inventory(sbom)
        only_go = {"bomFormat": "CycloneDX", "components": [{"purl": "pkg:golang/example.invalid/m@v1.0.0"}]}
        body = ('for a; do case "$a" in cyclonedx-json=*) out=${a#cyclonedx-json=};; esac; done\n'
                "cat > \"$out\" <<'EOF'\n" + json.dumps(only_go) + "\nEOF\n")
        script(self.tools / "syft", body)
        with self.assertRaisesRegex(replay.ReplayError, "parser was skipped"):
            replay.check_syft(self.runner(), self.tools, self.private, ROOT)

    def test_image_archive_identity(self):
        archive = self.dir / "image.tar"
        member = self.dir / "manifest.json"
        member.write_text("[]")
        with tarfile.open(archive, "w") as tar:
            tar.add(member, arcname="manifest.json")
        digest = bundle.digest_file(archive)["sha256"]
        self.assertTrue(replay.image_reference(archive).startswith("docker-archive:"))
        with self.assertRaisesRegex(replay.ReplayError, "declared SHA-256"):
            replay.check_image(self.runner(), self.tools, self.dir, self.private, archive, "0" * 64, self.cancel)
        with self.assertRaisesRegex(replay.ReplayError, "needs its SHA-256"):
            replay.check_image(self.runner(), self.tools, self.dir, self.private, archive, "", self.cancel)
        other = self.dir / "other.tar"
        with tarfile.open(other, "w") as tar:
            tar.add(member, arcname="layer.json")
        with self.assertRaisesRegex(replay.ReplayError, "neither"):
            replay.image_reference(other)
        self.assertEqual(len(digest), 64)


RELEASE_SOURCE_FILES = ("LICENSE", "ee/LICENSE", "internal/gateway/third_party/codex/LICENSE",
                "internal/gateway/third_party/codex/NOTICE", "internal/gateway/third_party/codex/SOURCE.json")
RELEASE_TARGETS = [(system, arch) for system in ("linux", "darwin", "windows") for arch in ("amd64", "arm64")]


def build_release_fixture_tool(work):
    executable = Path(work) / "release-assets"
    subprocess.run(["go", "build", "-o", executable, "./scripts/release-assets"], cwd=ROOT,
                   env=dict(os.environ, GOPROXY="off", GOTOOLCHAIN="local"), check=True, timeout=120)
    return executable


def make_release_assets(tool, base, version):
    src = base / "root"
    for name in (*RELEASE_SOURCE_FILES, "api/openapi.yaml", "config/gateway.yaml", "config/edition-defaults.json"):
        file = src / name
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text("fixture " + name + "\n")
    for system, arch in RELEASE_TARGETS:
        exe = base / "built" / (system + "-" + arch) / ("gateway.exe" if system == "windows" else "gateway")
        exe.parent.mkdir(parents=True, exist_ok=True)
        exe.write_bytes((system + "/" + arch).encode())
    out = base / "assets"
    digest = subprocess.run([tool, "pack", "--root", src, "--binaries", base / "built", "--edition", src,
                             "--version", version, "--epoch", "0", "--out", out], capture_output=True,
                            text=True, check=True, timeout=30).stdout.strip()
    return out, digest


class ReleaseBinaries(Fixture):
    """check_binaries with stand-in go, trivy and syft; the real tools ran
    over the real executables in the rehearsal of the change that added it."""
    VERSION = "1.2.3"

    @classmethod
    def setUpClass(cls):
        super().setUpClass()
        work = tempfile.TemporaryDirectory()
        cls.addClassCleanup(work.cleanup)
        cls.reader = build_release_fixture_tool(work.name)

    def setUp(self):
        super().setUp()
        self.assets, self.sums = make_release_assets(self.reader, self.dir, self.VERSION)
        # go version -m: the settings of the target named by the directory.
        self.bin = self.dir / "bin"
        self.bin.mkdir()
        self.toolchain = re.search(r"^toolchain (go\S+)$", (ROOT / "go.mod").read_text(), re.M).group(1)
        self.go('printf "\\tbuild\\tGOOS=%s\\n\\tbuild\\tGOARCH=%s\\n" "${target%-*}" "${target#*-}"')
        self.trivy(["linux-amd64/gateway", "darwin-amd64/gateway", "windows-amd64/gateway.exe"])
        sbom = {"bomFormat": "CycloneDX", "components": [{"purl": "pkg:golang/example.invalid/m@v1.0.0"}]}
        self.syft(sbom)

    def go(self, target_lines, built_with=None):
        script(self.bin / "go", 'for a; do last=$a; done\ntarget=$(basename "$(dirname "$last")")\n'
               'printf "%s: ' + (built_with or self.toolchain) + '\\n" "$last"\n'
               'printf "\\tpath\\tgithub.com/m7gtw/gateway/cmd/gateway\\n'
               '\\tbuild\\t-trimpath=true\\n\\tbuild\\tCGO_ENABLED=0\\n"\n' + target_lines + "\n")

    def trivy(self, targets, vulnerabilities=()):
        report = {"SchemaVersion": 2, "Results": [
            {"Target": t, "Type": "gobinary", "Vulnerabilities": list(vulnerabilities) if i == 0 else []}
            for i, t in enumerate(targets)]}
        script(self.tools / "trivy", 'while [ "$#" -gt 0 ]; do [ "$1" = --output ] && out=$2; shift; done\n'
               "cat > \"$out\" <<'EOF'\n" + json.dumps(report) + "\nEOF\n")

    def syft(self, sbom):
        script(self.tools / "syft", 'for a; do case "$a" in cyclonedx-json=*) out=${a#cyclonedx-json=};; esac; done\n'
               "cat > \"$out\" <<'EOF'\n" + json.dumps(sbom) + "\nEOF\n")

    def check(self, sums=None, arch="amd64"):
        private = Path(tempfile.mkdtemp(dir=self.dir))
        env = dict(self.env, PATH=str(self.bin) + os.pathsep + self.env["PATH"])
        runner = replay.Runner(ROOT, env, self.cancel, "allow")
        return replay.check_binaries(runner, self.tools, self.dir, private, self.assets,
                                     self.sums if sums is None else sums, arch, self.reader, self.cancel)

    def test_three_binaries_of_the_architecture_pass(self):
        passed, detail = self.check()
        self.assertTrue(passed)
        self.assertEqual(sorted(detail["binaries"]), ["darwin/amd64", "linux/amd64", "windows/amd64"])
        self.assertEqual(detail["binaries"]["windows/amd64"], hashlib.sha256(b"windows/amd64").hexdigest())
        self.assertEqual(detail["components"], {"linux/amd64": 1, "darwin/amd64": 1, "windows/amd64": 1})
        self.assertEqual((detail["vulnerabilities"], detail["sums_sha256"]), ([], self.sums))

    def test_a_vulnerability_fails_the_verdict(self):
        self.trivy(["linux-amd64/gateway", "darwin-amd64/gateway", "windows-amd64/gateway.exe"],
                   [{"VulnerabilityID": "CVE-0000-0001", "PkgName": "example.invalid/m",
                     "InstalledVersion": "v1.0.0", "Severity": "HIGH"}])
        passed, detail = self.check()
        self.assertFalse(passed)
        self.assertEqual(detail["vulnerabilities"],
                         [["linux-amd64/gateway", "CVE-0000-0001", "example.invalid/m", "v1.0.0", "HIGH"]])

    def test_a_binary_no_scanner_read_fails_closed(self):
        self.trivy(["linux-amd64/gateway", "darwin-amd64/gateway"])
        with self.assertRaisesRegex(replay.ReplayError, "did not read a release binary as a Go binary"):
            self.check()
        self.trivy(["linux-amd64/gateway", "darwin-amd64/gateway", "windows-amd64/gateway.exe"])
        self.syft({"bomFormat": "CycloneDX", "components": [{"purl": "pkg:npm/x@1.0.0"}]})
        with self.assertRaisesRegex(replay.ReplayError, "no Go inventory"):
            self.check()
        self.syft({"bomFormat": "CycloneDX", "components": []})
        with self.assertRaisesRegex(replay.ReplayError, "empty"):
            self.check()
        script(self.tools / "trivy", "exit 1\n")
        with self.assertRaisesRegex(replay.ReplayError, "unknown exit status"):
            self.check()

    def test_a_binary_of_another_target_or_build_fails(self):
        for lines in ('printf "\\tbuild\\tGOOS=linux\\n\\tbuild\\tGOARCH=%s\\n" "${target#*-}"',
                      'printf "\\tbuild\\tGOOS=%s\\n\\tbuild\\tGOARCH=arm64\\n" "${target%-*}"',
                      'printf "\\tbuild\\tGOOS=%s\\n\\tbuild\\tGOARCH=%s\\n\\tbuild\\tCGO_ENABLED=1\\n" '
                      '"${target%-*}" "${target#*-}"'):
            self.go(lines)
            with self.assertRaisesRegex(replay.ReplayError, "not built for its target with the release settings"):
                self.check()
        # A go that prints nothing: no toolchain line, no settings.
        script(self.bin / "go", "exit 0\n")
        with self.assertRaisesRegex(replay.ReplayError, "not built by the Go toolchain"):
            self.check()

    def test_a_binary_built_by_another_go_than_the_declared_toolchain_fails(self):
        # The image is built by the Dockerfile's Go, which a test ties to
        # go.mod's toolchain: a binary from another Go is not the same build.
        target = 'printf "\\tbuild\\tGOOS=%s\\n\\tbuild\\tGOARCH=%s\\n" "${target%-*}" "${target#*-}"'
        for other in ("go1.0.1", self.toolchain + "1", "devel"):
            self.go(target, built_with=other)
            with self.assertRaisesRegex(replay.ReplayError, "not built by the Go toolchain go.mod declares"):
                self.check()
        self.go(target)
        self.assertTrue(self.check()[0])

    def test_assets_that_differ_from_the_declared_digest_fail(self):
        with self.assertRaisesRegex(replay.ReplayError, "need the SHA-256"):
            self.check(sums="")
        with self.assertRaisesRegex(replay.ReplayError, "differ from their declared SHA256SUMS"):
            self.check(sums="0" * 64)
        with self.assertRaisesRegex(replay.ReplayError, "amd64 or arm64"):
            self.check(arch="riscv64")
        archive = self.assets / "m7gtw-1.2.3-darwin-arm64.tar.gz"
        archive.write_bytes(archive.read_bytes() + b"x")
        # Another architecture's archive changed: the whole set is refused.
        with self.assertRaisesRegex(replay.ReplayError, "differ from their declared SHA256SUMS"):
            self.check()

    def test_the_assets_name_the_version_and_the_scan_passes_only_its_options(self):
        # The tag states the version: the scan reads it from the files the
        # release built, never from the tree.
        self.assertEqual(replay.assets_version(self.runner(), self.reader, self.assets), self.VERSION)
        with self.assertRaisesRegex(replay.ReplayError, "name no single version"):
            replay.assets_version(self.runner(), self.reader, self.dir)
        sums = self.assets / "SHA256SUMS"
        sums.write_text(sums.read_text() + "0" * 64 + "  m7gtw-9.9.9-openapi.yaml\n")
        with self.assertRaisesRegex(replay.ReplayError, "name no single version"):
            replay.assets_version(self.runner(), self.reader, self.assets)
        text = (ROOT / "scripts/security-scan.sh").read_text()
        check = text[text.index("image_args() {"):text.index("case \"${1:-}\" in")]
        body = check + 'image_args "$@"\necho accepted\n'
        image = ["--image-archive", "a.tar", "--image-sha256", "0" * 64]
        binaries = ["--release-assets", "d", "--release-assets-sha256", "0" * 64, "--release-arch", "amd64"]
        for args, accepted in (([], True), (image, True), (binaries, True), (image + binaries, True),
                               (binaries + image, False), (image[:2], False), (binaries[:4], False),
                               (image + ["--network", "allow"], False), (["--bundle", "x"], False)):
            result = subprocess.run(["sh", "-c", body, "sh", *args], capture_output=True, text=True)
            self.assertEqual(result.returncode == 0 and "accepted" in result.stdout, accepted, args)

    def test_a_replay_passes_the_module_cache_it_is_given(self):
        # A replay with no network replays on a module cache it is given:
        # its own download would fail.
        text = (ROOT / "scripts/security-scan.sh").read_text()
        replay_case = text[text.index("  --replay)"):text.index("    ;;", text.index("  --replay)"))]
        replay_case = replay_case.replace("exec python3 scripts/replay-security-inputs.py", "printf '%s\\n'")
        body = (text[text.index("image_args() {"):text.index("case \"${1:-}\" in")] + 'tools=T\ncase "$1" in\n'
                + replay_case + "\n    ;;\nesac\n")
        image = ["--image-archive", "a.tar", "--image-sha256", "0" * 64]
        for args, argv in ((["b"], ["--bundle", "b", "--tools", "T"]),
                           (["b", "--modcache", "/m c"], ["--bundle", "b", "--tools", "T", "--modcache", "/m c"]),
                           (["b", "--modcache", "/m", *image], ["--bundle", "b", "--tools", "T", "--modcache", "/m", *image]),
                           (["b", "--modcache"], None), (["b", *image, "--modcache", "/m"], None)):
            result = subprocess.run(["sh", "-c", body, "sh", "--replay", *args], capture_output=True, text=True)
            self.assertEqual(result.stdout.splitlines() if result.returncode == 0 else None, argv, args)



class Scopes(Fixture):
    """The release workflow replays only what it ships (the artifacts
    scope); every other check stays in the full replay."""

    def run_replay(self, scope, image=True, assets=True):
        from unittest import mock
        called = []

        def check(name):
            def run(*_args, **_kwargs):
                called.append(name)
                detail = {"name": name}
                if name == "syft":
                    sbom = self.private / "sbom-source.cdx.json"
                    sbom.write_text("{}")
                    detail["sbom"] = str(sbom)
                return True, detail
            return run

        bundle_dir = self.dir / "bundle"
        bundle_dir.mkdir(exist_ok=True)
        (bundle_dir / "manifest.json").write_text("{}")
        names = ("govulncheck", "gosec", "gosec_packages", "deadcode", "staticcheck", "gitleaks", "npm",
                 "trivy_fs", "trivy_config", "trivy_helm", "compose", "zizmor", "syft", "image", "binaries")
        patches = [mock.patch.object(replay, "check_" + n, check(n)) for n in names]
        patches += [mock.patch.object(replay, "check_bundle", return_value={"source": dict(SOURCE)}),
                    mock.patch.object(replay, "prepare_modcache"),
                    mock.patch.object(replay, "trivy_cache", return_value=self.private),
                    mock.patch.object(replay, "platform_packages", side_effect=lambda *a: called.append("platforms") or ["./cmd/gateway"]),
                    mock.patch.object(replay.Runner, "run"),
                    mock.patch.object(replay, "assets_version", return_value="0.0.0")]
        for patch in patches:
            patch.start()
        try:
            report = replay.replay(ROOT, bundle_dir, self.tools, self.dir / "out", network="allow",
                                   toolchain=TOOLCHAIN, scope=scope,
                                   image=self.dir / "a.tar" if image else None, image_sha256="0" * 64 if image else None,
                                   assets=self.dir / "assets" if assets else None,
                                   assets_sha256="0" * 64 if assets else None, assets_arch="amd64" if assets else None)
        finally:
            for patch in patches:
                patch.stop()
        return report, called

    def test_the_artifacts_scope_runs_only_the_sbom_the_image_and_the_binaries(self):
        report, called = self.run_replay("artifacts")
        self.assertEqual(sorted(report["checks"]), ["binaries", "image", "syft"])
        self.assertEqual(sorted(called), ["binaries", "image", "syft"])
        self.assertEqual((report["scope"], report["go_platforms"], report["verdict"]), ("artifacts", [], "pass"))
        # The full replay still runs every check, the platform analyses too.
        report, called = self.run_replay("all")
        self.assertIn("platforms", called)
        self.assertEqual(len(report["checks"]), 13 + 3 * len(replay.GO_PLATFORMS) + 2)
        self.assertTrue(set(replay.ARTIFACT_CHECKS) < set(report["checks"]))

    def test_the_artifacts_scope_needs_both_artifacts_and_a_known_scope(self):
        for image, assets in ((False, True), (True, False), (False, False)):
            with self.subTest(image=image, assets=assets), \
                    self.assertRaisesRegex(replay.ReplayError, "needs the image archive and the release assets"):
                self.run_replay("artifacts", image, assets)
        with self.assertRaisesRegex(replay.ReplayError, "scope must be"):
            self.run_replay("source")

    def test_the_scan_passes_the_artifacts_scope_only_after_the_publication(self):
        text = (ROOT / "scripts/security-scan.sh").read_text()
        case = text[text.index("  --publication)"):text.index("    ;;", text.index("  --publication)"))]
        case = case.replace("python3 scripts/refresh-security-inputs.py", ": ").replace(
            "exec python3 scripts/replay-security-inputs.py", "printf '%s\\n'")
        body = (text[text.index("image_args() {"):text.index("case \"${1:-}\" in")] + 'tools=T\ncase "$1" in\n'
                + case + "\n    ;;\nesac\n")
        image = ["--image-archive", "a.tar", "--image-sha256", "0" * 64]
        bundle = ["--bundle", "test-results/security-inputs/p", "--tools", "T"]
        for args, argv in ((["p"], [*bundle, "--scope", "all"]),
                           (["p", "--artifacts-only", *image], [*bundle, "--scope", "artifacts", *image]),
                           (["p", *image, "--artifacts-only"], None)):
            result = subprocess.run(["sh", "-c", body, "sh", "--publication", *args], capture_output=True, text=True)
            self.assertEqual(result.stdout.splitlines() if result.returncode == 0 else None, argv, args)


if __name__ == "__main__":
    unittest.main()
