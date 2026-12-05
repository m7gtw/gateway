#!/usr/bin/env python3
"""Contracts of scripts/release-image.py: tag version, OCI split, privacy."""
import hashlib
import importlib.util
import io
import json
from pathlib import Path
import tarfile
import tempfile
import unittest
import urllib.error

spec = importlib.util.spec_from_file_location("release_image", Path(__file__).with_name("release-image.py"))
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)


def tree(base, package, chart, chart_version=None):
    (base / "deploy/npx").mkdir(parents=True)
    (base / "deploy/helm/gateway").mkdir(parents=True)
    (base / "deploy/npx/package.json").write_text(json.dumps({"name": "x", "version": package}))
    (base / "deploy/helm/gateway/Chart.yaml").write_text(
        f"apiVersion: v2\nversion: {chart_version or chart}\nappVersion: {chart}\n")


def blob(blobs, data, media):
    digest = "sha256:" + hashlib.sha256(data).hexdigest()
    blobs[digest] = data
    return {"mediaType": media, "digest": digest, "size": len(data)}


def layout(path, platforms, corrupt=False, extra=None):
    blobs = {}
    manifests = []
    for os_, arch in platforms:
        config = blob(blobs, json.dumps({"architecture": arch, "os": os_}).encode(), "application/vnd.oci.image.config.v1+json")
        layer = blob(blobs, f"layer {arch}".encode(), "application/vnd.oci.image.layer.v1.tar+gzip")
        manifest = blob(blobs, json.dumps({"schemaVersion": 2, "mediaType": module.MANIFEST, "config": config,
                                           "layers": [layer]}).encode(), module.MANIFEST)
        manifests.append(manifest | {"platform": {"os": os_, "architecture": arch}})
    if extra:
        manifests.append(extra)
    index = blob(blobs, json.dumps({"schemaVersion": 2, "mediaType": module.INDEX, "manifests": manifests}).encode(), module.INDEX)
    with tarfile.open(path, "w") as tar:
        def add(name, data):
            info = tarfile.TarInfo(name)
            info.size = len(data)
            tar.addfile(info, io.BytesIO(data))
        add("oci-layout", b'{"imageLayoutVersion":"1.0.0"}')
        add("index.json", json.dumps({"schemaVersion": 2, "manifests": [index]}).encode())
        for digest, data in blobs.items():
            add("blobs/sha256/" + digest[7:], b"tampered" if corrupt and data.startswith(b"layer") else data)
    return index["digest"], {m["platform"]["architecture"]: m["digest"] for m in manifests if "platform" in m}


class Version(unittest.TestCase):
    def check(self, declared, tag, chart_version=None):
        with tempfile.TemporaryDirectory() as temporary:
            base = Path(temporary)
            tree(base, declared, declared, chart_version)
            return module.version(tag, base)

    def test_release_candidates(self):
        self.assertEqual(self.check("0.0.1-rc.1", "v0.0.1-rc.1"), "0.0.1-rc.1")
        self.assertEqual(self.check("1.10.0-rc.12", "v1.10.0-rc.12"), "1.10.0-rc.12")
        for declared, tag in [("0.0.1-rc.1", "v0.0.1-rc.2"),   # another candidate
                              ("0.0.1-rc.1", "v0.0.1"),        # the final, not declared
                              ("0.0.1", "v0.0.1-rc.1"),        # a candidate of a final tree
                              ("0.0.1-rc", "v0.0.1-rc"),       # rc without a number
                              ("0.0.1-rc.0", "v0.0.1-rc.0"),   # numbers start at 1
                              ("0.0.1-rc.01", "v0.0.1-rc.01"),  # leading zero
                              ("0.0.1-beta.1", "v0.0.1-beta.1"),  # only rc
                              ("0.0.1-rc.1", "v0.0.1-rc.1+build.5"),  # build metadata
                              ("0.0.1+build.5", "v0.0.1+build.5"),
                              ("01.0.0", "v01.0.0")]:
            with self.assertRaises(module.ReleaseError, msg=tag):
                self.check(declared, tag)
        with self.assertRaisesRegex(module.ReleaseError, "build metadata"):
            self.check("0.0.1-rc.1", "v0.0.1-rc.1+meta")
        # The chart's own version must say the same.
        with self.assertRaisesRegex(module.ReleaseError, "Chart.yaml version"):
            self.check("0.0.1-rc.1", "v0.0.1-rc.1", chart_version="0.1.0")

    def test_release_line_of_a_tag(self):
        self.assertEqual(module.line("v1.4.2"), "release/1.4")
        self.assertEqual(module.line("v0.10.0-rc.3"), "release/0.10")
        for bad in ["1.4.2", "v1.4", "v1.4.2+meta", "", "v01.4.2"]:
            with self.assertRaises(module.ReleaseError):
                module.line(bad)
        self.assertEqual(module.main(["line", "--tag", "v2.0.1"]), 0)

    def test_tag_must_match_both_declarations(self):
        with tempfile.TemporaryDirectory() as temporary:
            base = Path(temporary)
            tree(base, "0.0.1", "0.0.1")
            self.assertEqual(module.version("v0.0.1", base), "0.0.1")
            for tag in ("v0.0.2", "0.0.1", "v0.0.1\n", "v0.0.1; echo", "refs/tags/v0.0.1", "", "v1"):
                with self.assertRaises(module.ReleaseError, msg=tag):
                    module.version(tag, base)
        with tempfile.TemporaryDirectory() as temporary:
            base = Path(temporary)
            tree(base, "0.0.1", "0.0.0-dev")
            with self.assertRaises(module.ReleaseError):
                module.version("v0.0.1", base)


class Split(unittest.TestCase):
    def test_per_platform_archives_keep_the_pushed_digests(self):
        with tempfile.TemporaryDirectory() as temporary:
            base = Path(temporary)
            index, manifests = layout(base / "image.oci.tar", [("linux", "amd64"), ("linux", "arm64")])
            record = module.split(base / "image.oci.tar", base / "out")
            self.assertEqual(record["index_digest"], index)
            for arch in ("amd64", "arm64"):
                entry = record["platforms"]["linux/" + arch]
                self.assertEqual(entry["manifest_digest"], manifests[arch])
                archive = base / "out" / entry["archive"]
                self.assertEqual(hashlib.sha256(archive.read_bytes()).hexdigest(), entry["archive_sha256"])
                files, blobs = module.read_layout(archive)
                inner = json.loads(files["index.json"])["manifests"]
                self.assertEqual([m["digest"] for m in inner], [manifests[arch]])
                self.assertEqual(len(blobs), 3)  # manifest, config, layer of that platform only
                # The Docker-archive view Trivy's --input needs, over the same blobs.
                docker = json.loads(files["manifest.json"])
                manifest = json.loads(blobs[manifests[arch]])
                self.assertEqual(docker[0]["Config"], "blobs/sha256/" + manifest["config"]["digest"][7:])
                self.assertEqual(docker[0]["Layers"], ["blobs/sha256/" + l["digest"][7:] for l in manifest["layers"]])

    def test_verify_before_push(self):
        with tempfile.TemporaryDirectory() as temporary:
            base = Path(temporary)
            index, manifests = layout(base / "image.oci.tar", [("linux", "amd64"), ("linux", "arm64")])
            record = module.split(base / "image.oci.tar", base / "out")
            self.assertEqual(module.verify(base / "image.oci.tar", index, record),
                             {"linux/amd64": manifests["amd64"], "linux/arm64": manifests["arm64"]})
            with self.assertRaises(module.ReleaseError):
                module.verify(base / "image.oci.tar", "sha256:" + "1" * 64)
            other = dict(record, platforms={"linux/amd64": {"manifest_digest": "sha256:" + "2" * 64}})
            with self.assertRaises(module.ReleaseError):
                module.verify(base / "image.oci.tar", index, other)
            layout(base / "bad.oci.tar", [("linux", "amd64"), ("linux", "arm64")], corrupt=True)
            with self.assertRaises(module.ReleaseError):
                module.verify(base / "bad.oci.tar", index)

    def test_tampered_missing_or_extra_platforms_fail(self):
        attestation = {"mediaType": module.MANIFEST, "digest": "sha256:" + "0" * 64, "size": 1,
                       "platform": {"os": "unknown", "architecture": "unknown"}}
        cases = [dict(platforms=[("linux", "amd64"), ("linux", "arm64")], corrupt=True),
                 dict(platforms=[("linux", "amd64")]),
                 dict(platforms=[("linux", "amd64"), ("linux", "arm64")], extra=attestation)]
        for case in cases:
            with tempfile.TemporaryDirectory() as temporary:
                base = Path(temporary)
                layout(base / "image.oci.tar", **case)
                with self.assertRaises(module.ReleaseError, msg=case):
                    module.split(base / "image.oci.tar", base / "out")


class Response:
    def __init__(self, status, body=b"{}"):
        self.status, self.body = status, body

    def read(self, _=None):
        return self.body

    def __enter__(self):
        return self

    def __exit__(self, *_):
        return False


def opener(listing_status):
    def open_(request, timeout=None):
        url = request if isinstance(request, str) else request.full_url
        if "/token?" in url:
            return Response(200, b'{"token":"anonymous"}')
        if listing_status == 200:
            return Response(200)
        raise urllib.error.HTTPError(url, listing_status, "refused", {}, None)
    return open_


class Private(unittest.TestCase):
    def test_public_or_unproven_fails_refused_or_missing_passes(self):
        for status in (401, 403, 404):
            self.assertEqual(module.private("ghcr.io", "owner/gateway", opener(status)), status)
        for status in (200, 500, 429):
            with self.assertRaises(module.ReleaseError, msg=status):
                module.private("ghcr.io", "owner/gateway", opener(status))
        with self.assertRaises(module.ReleaseError):
            module.private("ghcr.io", "Owner/../x?", opener(401))


if __name__ == "__main__":
    unittest.main()
