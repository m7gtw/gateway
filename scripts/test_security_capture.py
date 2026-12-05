"""Deterministic security-capture integrity, coverage and atomic failure cases."""

import copy
import gzip
import hashlib
import io
import subprocess
import sys
import tarfile
from contextlib import contextmanager
import json
import contextlib
import importlib.util
import os
from pathlib import Path
import stat
import struct
import tempfile
import unittest
from unittest import mock
import zipfile

import security_bundle as bundle
import security_capture as capture
import security_go_database as go
import security_oci as oci
from security_secrets import environment
from test_process import run_owned
from test_process import Cancellation, RunCancelled

DATE = "2026-01-01T00:00:00Z"


def go_files(repeated=False):
    affected = {"package": {"ecosystem": "Go", "name": "example.invalid/package"}}
    item = {"id": "GO-2026-0001", "modified": DATE, "fixed": "1.0.1"}
    return {
        "index/db.json": {"modified": DATE},
        "index/modules.json": [{"path": "example.invalid/package", "vulns": [item] * (2 if repeated else 1)}],
        "index/vulns.json": [{"id": "GO-2026-0001", "modified": DATE}],
        "ID/GO-2026-0001.json": {"id": "GO-2026-0001", "modified": DATE,
                               "affected": [affected] * (2 if repeated else 1)},
    }


def archive(path, entries):
    with zipfile.ZipFile(path, "w", compression=zipfile.ZIP_DEFLATED) as output:
        for name, value in entries.items():
            output.writestr(name, bundle.canonical_json(value))


def npm_report(severity=None):
    counts = dict.fromkeys(("info", "low", "moderate", "high", "critical", "total"), 0)
    findings = {}
    if severity:
        counts[severity] = counts["total"] = 1
        findings = {"fixture": {"name": "fixture", "severity": severity, "isDirect": True,
                                "range": "<2.0.0", "effects": [], "fixAvailable": False,
                                "nodes": ["node_modules/fixture"], "via": [{"source": 1,
                                "name": "fixture", "dependency": "fixture", "title": "Synthetic advisory",
                                "url": "https://example.invalid/advisory", "severity": severity, "range": "<2.0.0"}]}}
    return {"auditReportVersion": 2, "vulnerabilities": findings,
            "metadata": {"vulnerabilities": counts, "dependencies": {"prod": 2, "dev": 0,
                     "optional": 0, "peer": 0, "peerOptional": 0, "total": 1}}}


def lock():
    return {"lockfileVersion": 3, "packages": {"": {"name": "root", "dependencies": {"fixture": "1.0.0"}},
                                              "node_modules/fixture": {"version": "1.0.0"}}}


class BundleContracts(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="m7gtw-capture-test-")
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name).resolve()
        self.output = self.base / "bundles"
        self.output.mkdir(mode=0o700)

    def staging(self):
        stage = self.base / ("stage-" + str(len(list(self.base.iterdir()))))
        (stage / "payload/dir").mkdir(parents=True)
        (stage / "payload/dir/fixture").write_bytes(b"public fixture")
        return stage

    def test_roundtrip_and_existing_publication_never_replaced(self):
        first = bundle.publish(self.staging(), self.output, "first", {"purpose": "fixture"}, Cancellation()).path
        before = (first / "manifest.json").read_bytes()
        self.assertEqual(bundle.verify(first)["publication"], "first")
        with self.assertRaises(FileExistsError):
            bundle.publish(self.staging(), self.output, "first", {}, Cancellation())
        self.assertEqual((first / "manifest.json").read_bytes(), before)
        bundle.verify(first)

    def test_empty_or_symlink_racing_destination_is_preserved(self):
        for kind in ("empty", "symlink"):
            dest = self.output / kind
            if kind == "empty":
                dest.mkdir()
            else:
                dest.symlink_to(self.base, target_is_directory=True)
            with self.subTest(kind=kind), self.assertRaises(FileExistsError):
                bundle.publish(self.staging(), self.output, kind, {}, Cancellation())
            self.assertTrue(dest.is_symlink() if kind == "symlink" else dest.is_dir())

    def test_uncommitted_partial_directory_never_verifies(self):
        path = self.output / "partial"
        path.mkdir()
        (path / "data").mkdir()
        with self.assertRaises((bundle.BundleError, OSError)):
            bundle.verify(path)

    def test_failure_at_manifest_commit_rolls_back_only_new_bundle(self):
        old = bundle.publish(self.staging(), self.output, "old", {}, Cancellation()).path
        with mock.patch.object(bundle, "rename_exclusive", side_effect=OSError("fixture failure")):
            with self.assertRaises(OSError):
                bundle.publish(self.staging(), self.output, "new", {}, Cancellation())
        self.assertFalse((self.output / "new").exists())
        bundle.verify(old)

    def test_tampered_extra_missing_or_symlink_payload_is_rejected(self):
        for mutation in ("changed", "extra", "missing", "symlink"):
            path = bundle.publish(self.staging(), self.output, mutation, {}, Cancellation()).path
            target = path / "data/dir/fixture"
            if mutation == "changed":
                target.write_bytes(b"changed")
            if mutation == "extra":
                (path / "data/extra").write_bytes(b"extra")
            if mutation in ("missing", "symlink"):
                target.unlink()
            if mutation == "symlink":
                target.symlink_to(self.base / "outside")
            with self.subTest(mutation=mutation), self.assertRaises((bundle.BundleError, OSError)):
                bundle.verify(path)

    def test_unsafe_manifest_and_json_are_rejected(self):
        for data in (b'{"x":1,"x":2}', b'{"x":NaN}', b'{"x":Infinity}', b'{"x":1e999}', b'{"x":-1e999}', b'not JSON'):
            with self.subTest(data=data), self.assertRaises(bundle.BundleError):
                bundle.strict_json(data)
        with self.assertRaises(ValueError):
            bundle.canonical_json({"invalid": float("inf")})
        for name in ("../outside", "/absolute", "dir/../file", "dir\\file", ".git/config"):
            with self.subTest(name=name), self.assertRaises(bundle.BundleError):
                bundle.relative(name)
        for name in ("../outside", "/outside", "..", "", "has space"):
            with self.subTest(name=name), self.assertRaises(bundle.BundleError):
                bundle.publication_id(name)

    def test_output_and_beneath_file_reader_refuse_symlink_ancestors(self):
        outside = self.base / "outside"
        outside.mkdir()
        (outside / "sentinel").write_bytes(b"unchanged")
        (self.base / "alias").symlink_to(outside, target_is_directory=True)
        with self.assertRaises((bundle.BundleError, OSError)):
            bundle.private_output(self.base / "alias/nested")
        root = self.base / "input"
        root.mkdir()
        (root / "dir").symlink_to(outside, target_is_directory=True)
        with self.assertRaises(OSError):
            bundle.digest_file(root / "dir/sentinel", root=root)
        self.assertFalse((outside / "nested").exists())
        self.assertEqual((outside / "sentinel").read_bytes(), b"unchanged")

    def test_cancellation_before_or_during_commit_keeps_prior_bundle(self):
        old = bundle.publish(self.staging(), self.output, "old", {}, Cancellation()).path
        cancellation = Cancellation()
        original = bundle.os.rename
        def cancel(*args, **kwargs):
            result = original(*args, **kwargs)
            cancellation.request(15)
            return result
        with mock.patch.object(bundle.os, "rename", side_effect=cancel):
            with self.assertRaises(RunCancelled):
                bundle.publish(self.staging(), self.output, "cancelled", {}, cancellation)
        self.assertFalse((self.output / "cancelled").exists())
        bundle.verify(old)

    def test_unreadable_directory_is_not_omitted(self):
        stage = self.staging()
        denied = stage / "payload/denied"
        denied.mkdir()
        (denied / "required").write_bytes(b"required public input")
        expected = denied.stat()
        original = bundle.os.scandir
        def permission(path):
            info = os.fstat(path) if isinstance(path, int) else os.stat(path, follow_symlinks=False)
            if (info.st_dev, info.st_ino) == (expected.st_dev, expected.st_ino):
                raise PermissionError("controlled directory denial")
            return original(path)
        with mock.patch.object(bundle.os, "scandir", side_effect=permission):
            with self.assertRaises((bundle.BundleError, OSError)):
                bundle.inventory(stage / "payload")

    def test_postcommit_uncertainty_keeps_complete_immutable_bundle(self):
        original = bundle.rename_exclusive
        cancellation = Cancellation()
        def committed(*args):
            result = original(*args)
            cancellation.request(15)
            return result
        with mock.patch.object(bundle, "rename_exclusive", side_effect=committed):
            with self.assertRaises(bundle.CommitUncertain):
                bundle.publish(self.staging(), self.output, "committed", {}, cancellation)
        bundle.verify(self.output / "committed")

    def test_postcommit_close_failure_still_closes_other_owned_descriptors(self):
        original_check, original_close = bundle.assert_output_identity, bundle.os.close
        state = {"ready": False, "raised": False, "later_closes": 0}
        def checked(*args):
            original_check(*args)
            state["ready"] = True
        def closing(fd):
            original_close(fd)
            if state["ready"]:
                if not state["raised"]:
                    state["raised"] = True
                    raise OSError("controlled close failure")
                state["later_closes"] += 1
        with mock.patch.object(bundle, "assert_output_identity", side_effect=checked), \
             mock.patch.object(bundle.os, "close", side_effect=closing):
            with self.assertRaises(bundle.CommitUncertain):
                bundle.publish(self.staging(), self.output, "committed", {}, Cancellation())
        self.assertGreaterEqual(state["later_closes"], 3)
        bundle.verify(self.output / "committed")

    def test_output_swap_at_commit_reports_uncertainty_without_deleting_either(self):
        original = bundle.rename_exclusive
        moved = self.base / "moved-bundles"
        def swap(*args):
            self.output.rename(moved)
            self.output.mkdir(mode=0o700)
            return original(*args)
        with mock.patch.object(bundle, "rename_exclusive", side_effect=swap):
            with self.assertRaises(bundle.CommitUncertain):
                bundle.publish(self.staging(), self.output, "committed", {}, Cancellation())
        self.assertEqual(list(self.output.iterdir()), [])
        bundle.verify(moved / "committed")

    def test_hash_cancellation_stops_before_later_owned_inputs(self):
        stage = self.staging()
        (stage / "payload/zz-later").write_bytes(b"later")
        cancellation = Cancellation()
        original = bundle.digest_fd
        calls = []
        def cancel(fd, token=None):
            result = original(fd, token)
            calls.append(result)
            cancellation.request(15)
            return result
        with mock.patch.object(bundle, "digest_fd", side_effect=cancel):
            with self.assertRaises(RunCancelled):
                bundle.inventory(stage / "payload", cancellation)
        self.assertEqual(len(calls), 1)

    def test_capacity_is_failure_not_truncation(self):
        stage = self.staging()
        with mock.patch.object(bundle, "MAX_BUNDLE_BYTES", 2), self.assertRaises(bundle.BundleError):
            bundle.inventory(stage / "payload")
        with mock.patch.object(bundle, "MAX_FILES", 0), self.assertRaises(bundle.BundleError):
            bundle.inventory(stage / "payload")


class OciContracts(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="m7gtw-oci-test-")
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name).resolve()

    def artifact(self, mutation=None):
        raw = io.BytesIO()
        with tarfile.open(fileobj=raw, mode="w", format=tarfile.USTAR_FORMAT) as output:
            info = tarfile.TarInfo("../outside" if mutation == "path" else "policies/fixture.rego")
            content = b"package fixture\n"
            if mutation == "symlink":
                info.type = tarfile.SYMTYPE
                info.linkname = "../outside"
            else:
                info.size = len(content)
            output.addfile(info, io.BytesIO(content))
        blob = gzip.compress(raw.getvalue(), mtime=0)
        descriptor = {"mediaType": oci.LAYER_TYPE, "digest": "sha256:" + hashlib.sha256(blob).hexdigest(),
                      "size": len(blob), "annotations": {"org.opencontainers.image.title": "bundle.tar.gz"}}
        if mutation == "size":
            descriptor["size"] += 1
        manifest = bundle.canonical_json({"schemaVersion": 2, "mediaType": oci.MANIFEST_TYPE,
                                         "artifactType": oci.CONFIG_TYPE, "layers": [descriptor]})
        def download(url, path, limit, headers):
            data = manifest if "/manifests/" in url else blob
            self.assertLessEqual(len(data), limit)
            path.write_bytes(data)
        return oci.resolve(self.base, download, Cancellation())

    def test_complete_publisher_map_matches_and_detects_each_mutation(self):
        artifact = self.artifact()
        cache = self.base / "cache"
        content = cache / "policy/content/policies"
        content.mkdir(parents=True)
        (cache / "policy/metadata.json").write_bytes(bundle.canonical_json({"Digest": artifact["manifest_digest"]}))
        target = content / "fixture.rego"
        target.write_bytes(b"package fixture\n")
        self.assertEqual(oci.match_cache(cache, artifact, Cancellation())["file_count"], 1)
        for kind in ("changed", "extra", "missing"):
            if kind == "changed":
                target.write_bytes(b"changed")
            if kind == "extra":
                target.write_bytes(b"package fixture\n")
                (content / "extra.rego").write_bytes(b"extra")
            if kind == "missing":
                (content / "extra.rego").unlink()
                target.unlink()
            with self.subTest(kind=kind), self.assertRaises(bundle.BundleError):
                oci.match_cache(cache, artifact, Cancellation())

    def test_unsafe_archive_or_wrong_descriptor_fails_before_cache_use(self):
        for mutation in ("path", "symlink", "size"):
            with self.subTest(mutation=mutation), self.assertRaises(bundle.BundleError):
                self.artifact(mutation)
        self.assertFalse((self.base.parent / "outside").exists())


class SupervisorDirectoryContract(unittest.TestCase):
    def test_real_child_uses_owned_directory(self):
        with tempfile.TemporaryDirectory(prefix="m7gtw-capture-cwd-") as temporary:
            root = Path(temporary).resolve()
            result = run_owned([sys.executable, "-c", "from pathlib import Path; print(Path.cwd())"],
                               env=environment(root), cwd=root, timeout=10, capture=True)
            self.assertEqual(result.returncode, 0)
            self.assertEqual(result.stdout.strip(), str(root))


class RefreshOrchestrationContracts(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="m7gtw-refresh-test-")
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name).resolve()
        self.root, self.output = self.base / "source", self.base / "bundles"
        self.root.mkdir()
        self.output.mkdir(mode=0o700)
        for name in capture.INPUTS:
            path = self.root / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(b"public fixture input")
        stage = self.base / "old-stage"
        (stage / "payload").mkdir(parents=True)
        (stage / "payload/old").write_bytes(b"previous accepted fixture")
        self.old = bundle.publish(stage, self.output, "old", {}, Cancellation()).path

    def boundaries(self, *, failing=False, cancellation=None):
        stack = contextlib.ExitStack()
        self.addCleanup(stack.close)
        stack.enter_context(mock.patch.object(capture, "tool_inventory", return_value={"fixture": {"version": "1"}}))
        # The fixture root is not a Git checkout; replay tests cover identity.
        stack.enter_context(mock.patch.object(capture, "source_identity",
                                              return_value={"head": "a" * 40, "index_sha256": "b" * 64, "clean": True}))
        def go_input(payload, *_args):
            if cancellation is not None:
                cancellation.request(15)
                cancellation.check()
            if failing:
                raise bundle.BundleError("synthetic diagnostic must remain private")
            (payload / "go-fixture").write_bytes(b"controlled acquisition boundary")
            return {"fixture": True}
        def trivy_input(payload, *_args):
            (payload / "trivy-fixture").write_bytes(b"controlled acquisition boundary")
            return {"fixture": True}
        def npm_input(_root, payload, *_args):
            (payload / "npm-fixture").write_bytes(b"controlled acquisition boundary")
            return {"fixture": True}
        stack.enter_context(mock.patch.object(capture, "fetch_go", side_effect=go_input))
        stack.enter_context(mock.patch.object(capture, "fetch_trivy", side_effect=trivy_input))
        stack.enter_context(mock.patch.object(capture, "fetch_npm", side_effect=npm_input))

    def test_actual_refresh_failure_cleans_staging_and_preserves_prior_bundle(self):
        self.boundaries(failing=True)
        original, allocated = tempfile.TemporaryDirectory, []
        def tracked(*args, **kwargs):
            result = original(*args, **kwargs)
            allocated.append(Path(result.name))
            return result
        with mock.patch.object(capture.tempfile, "TemporaryDirectory", side_effect=tracked):
            with self.assertRaises(bundle.BundleError):
                capture.refresh(self.root, self.output, "failed", Path("unused"))
        self.assertFalse(any(path.exists() for path in allocated))
        self.assertEqual({p.name for p in self.output.iterdir()}, {"old"})
        bundle.verify(self.old)

    def test_cancellation_across_refresh_boundary_preserves_prior_bundle(self):
        cancellation = Cancellation()
        self.boundaries(cancellation=cancellation)
        with self.assertRaises(RunCancelled):
            capture.refresh(self.root, self.output, "cancelled", Path("unused"), cancellation)
        self.assertEqual({p.name for p in self.output.iterdir()}, {"old"})
        bundle.verify(self.old)

    def test_ignored_project_auth_and_raw_source_are_not_retained(self):
        self.boundaries()
        for tree in ("web", "docs-site"):
            (self.root / tree / ".npmrc").write_text("unused private fixture must not be read")
        original = capture.read_input
        read_names = []
        def observed(root, name, cancellation):
            read_names.append(name)
            return original(root, name, cancellation)
        with mock.patch.object(capture, "read_input", side_effect=observed):
            result = capture.refresh(self.root, self.output, "clean", Path("unused"))
        manifest = bundle.verify(result.path)
        self.assertFalse(any(name.endswith(".npmrc") for name in read_names))
        self.assertFalse(any(name.startswith("inputs/") for name in manifest["artifacts"]))
        self.assertFalse(any(name.endswith(".npmrc") for name in manifest["inputs"]))

    def test_input_mutation_cannot_create_an_accepted_capture(self):
        self.boundaries()
        original = capture.inputs
        calls = 0
        def changed(*args, **kwargs):
            nonlocal calls
            calls += 1
            if calls == 2:
                (self.root / "go.mod").write_bytes(b"changed source")
            return original(*args, **kwargs)
        with mock.patch.object(capture, "inputs", side_effect=changed):
            with self.assertRaises(bundle.BundleError):
                capture.refresh(self.root, self.output, "changed", Path("unused"))
        self.assertEqual({p.name for p in self.output.iterdir()}, {"old"})

    def test_postcommit_temporary_cleanup_failure_is_uncertain_not_rollback(self):
        self.boundaries()
        original = tempfile.TemporaryDirectory
        @contextmanager
        def failed_cleanup(*args, **kwargs):
            with original(*args, **kwargs) as path:
                yield path
            raise OSError("controlled cleanup failure")
        with mock.patch.object(capture.tempfile, "TemporaryDirectory", side_effect=failed_cleanup):
            with self.assertRaises(bundle.CommitUncertain):
                capture.refresh(self.root, self.output, "committed", Path("unused"))
        bundle.verify(self.old)
        bundle.verify(self.output / "committed")

    def test_cli_failure_never_prints_source_or_raw_diagnostics(self):
        path = Path(capture.__file__).with_name("refresh-security-inputs.py")
        spec = importlib.util.spec_from_file_location("capture_cli_fixture", path)
        cli = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(cli)
        stdout, stderr = io.StringIO(), io.StringIO()
        with mock.patch.object(sys, "argv", [str(path), "--publication", "fixture"]), \
             mock.patch.object(cli.signal, "signal"), \
             mock.patch.object(cli, "refresh", side_effect=bundle.BundleError("synthetic private detail")), \
             contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
            self.assertEqual(cli.main(), 1)
        self.assertEqual(stdout.getvalue(), "")
        self.assertEqual(stderr.getvalue(), "security capture failed; raw source and diagnostics suppressed\n")


class GoDatabaseContracts(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="m7gtw-go-db-test-")
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name).resolve()

    def unpack(self, entries):
        source = self.base / "db.zip"
        archive(source, entries)
        target = self.base / ("db-" + str(len(list(self.base.iterdir()))))
        return go.unpack(source, target, Cancellation())

    def test_complete_and_legitimate_repeated_module_references(self):
        for repeated in (False, True):
            with self.subTest(repeated=repeated):
                result = self.unpack(go_files(repeated))
                self.assertEqual(result["advisories"], 1)
                self.assertEqual(result["module_references"], 2 if repeated else 1)

    def test_timestamp_validation_preserves_nanoseconds_and_equivalent_offsets(self):
        self.assertEqual(go.timestamp("2026-01-01T01:00:00+01:00"), go.timestamp(DATE))
        self.assertEqual(go.timestamp("2026-01-01T00:00:00.1Z"), go.timestamp("2026-01-01T00:00:00.100000000Z"))
        self.assertEqual(go.timestamp("2026-01-01T00:00:00.000000002Z") - go.timestamp("2026-01-01T00:00:00.000000001Z"), 1)
        data = go_files()
        data["ID/GO-2026-0001.json"]["modified"] = "2026-01-01T00:00:00.000000001Z"
        with self.assertRaises(bundle.BundleError):
            self.unpack(data)

    def test_missing_or_extra_reference_and_id_are_rejected(self):
        for kind in ("missing-reference", "extra-reference", "missing-id", "extra-id", "modified"):
            data = go_files()
            if kind == "missing-reference":
                data["ID/GO-2026-0001.json"]["affected"].append({"package": {"ecosystem": "Go", "name": "other.invalid"}})
            if kind == "extra-reference":
                data["index/modules.json"][0]["vulns"] *= 2
            if kind == "missing-id":
                del data["ID/GO-2026-0001.json"]
            if kind == "extra-id":
                data["ID/GO-2026-0002.json"] = data["ID/GO-2026-0001.json"]
            if kind == "modified":
                data["index/modules.json"][0]["vulns"][0]["modified"] = "2026-01-02T00:00:00Z"
            with self.subTest(kind=kind), self.assertRaises((bundle.BundleError, OSError)):
                self.unpack(data)

    def test_archive_path_symlink_duplicate_and_bomb_are_rejected(self):
        for kind in ("path", "symlink", "duplicate", "bomb"):
            source = self.base / (kind + ".zip")
            archive(source, go_files())
            with zipfile.ZipFile(source, "a") as out:
                info = zipfile.ZipInfo("../outside" if kind == "path" else "ID/GO-2026-0002.json")
                info.external_attr = ((stat.S_IFLNK | 0o777) << 16) if kind == "symlink" else (stat.S_IFREG | 0o600) << 16
                if kind == "duplicate":
                    info.filename = "index/db.json"
                import warnings
                with warnings.catch_warnings():
                    warnings.simplefilter("ignore", UserWarning)
                    out.writestr(info, b"{}" if kind != "bomb" else b"x" * 64)
            with self.subTest(kind=kind), mock.patch.object(go, "MAX_JSON_BYTES", 32 if kind == "bomb" else go.MAX_JSON_BYTES):
                with self.assertRaises(bundle.BundleError):
                    go.unpack(source, self.base / kind, Cancellation())
            self.assertFalse((self.base / "outside").exists())


class NpmContracts(unittest.TestCase):
    def test_clean_and_each_severity_are_distinguished_from_capture_errors(self):
        for severity in (None, "info", "low", "moderate", "high", "critical"):
            code = 0 if severity in (None, "info") else 1
            with self.subTest(severity=severity):
                summary = capture.validate_npm(npm_report(severity), code, lock())
                self.assertEqual(summary["exit_code"], code)

    def test_dependency_classes_overlap_and_include_the_root(self):
        data, report = lock(), npm_report()
        data["packages"]["node_modules/fixture"].update(dev=True, optional=True)
        report["metadata"]["dependencies"] = {"prod": 1, "dev": 1, "optional": 1,
                                              "peer": 0, "peerOptional": 0, "total": 1}
        capture.validate_npm(report, 0, data)

    def test_remediation_other_package_and_legacy_optional_advisory_metadata(self):
        data = npm_report("high")
        finding = data["vulnerabilities"]["fixture"]
        finding["fixAvailable"] = {"name": "other-top-level", "version": "2.0.0", "isSemVerMajor": True}
        finding["via"][0].update(cwe="CWE-471", cvss={"score": None, "vectorString": None})
        capture.validate_npm(data, 1, lock())

    def test_published_workspace_metadata_is_distinct_from_root_workspace_install(self):
        data = lock()
        data["packages"]["node_modules/fixture"]["workspaces"] = ["packages/*"]
        capture.validate_npm(npm_report(), 0, data)
        data["packages"][""]["workspaces"] = ["packages/*"]
        with self.assertRaises(bundle.BundleError):
            capture.validate_npm(npm_report(), 0, data)

    def test_error_envelopes_missing_nodes_and_counter_coverage_fail(self):
        for kind in ("error", "count", "severity", "nodes", "deps", "exit", "empty", "foreign-node", "missing-shape", "class-count"):
            data, code = npm_report("high"), 1
            if kind == "error":
                data = {"error": {"code": "fixture"}}
            if kind == "count":
                data["metadata"]["vulnerabilities"]["total"] = 0
            if kind == "severity":
                data["vulnerabilities"]["fixture"]["severity"] = "low"
            if kind == "nodes":
                data["vulnerabilities"]["fixture"]["nodes"] = []
            if kind == "deps":
                data["metadata"]["dependencies"]["total"] = 0
            if kind == "exit":
                code = 0
            if kind == "empty":
                data = {}
            if kind == "foreign-node":
                data["vulnerabilities"]["fixture"]["nodes"] = ["node_modules/foreign"]
            if kind == "missing-shape":
                del data["vulnerabilities"]["fixture"]["isDirect"]
            if kind == "class-count":
                data["metadata"]["dependencies"]["dev"] = 1
            with self.subTest(kind=kind), self.assertRaises(bundle.BundleError):
                capture.validate_npm(data, code, lock())


if __name__ == "__main__":
    unittest.main()
