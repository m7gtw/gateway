"""offline-runtime-bundle/v2: OCI exports, attestations, two images, the bundled PostgreSQL.

Synthetic archives and files only; no Docker or network."""
import hashlib
import io
import json
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile
import unittest

import offline_bundle as bundle

ROOT = Path(__file__).resolve().parents[1]
MANIFEST = "application/vnd.oci.image.manifest.v1+json"


def digest(body):
    return "sha256:" + hashlib.sha256(body).hexdigest()


def blob(files, body):
    files["blobs/sha256/" + digest(body)[7:]] = body
    return {"digest": digest(body), "size": len(body)}


def oci_export(directory, *, attestation="valid", image_annotations=None):
    """One image as `docker image save --platform` writes it under containerd."""
    files = {}
    layer = b"synthetic-layer"
    blob(files, layer)
    config = json.dumps({"os": "linux", "architecture": "arm64", "rootfs": {"type": "layers", "diff_ids": [digest(layer)]}, "config": {}}).encode()
    blob(files, config)
    oci = json.dumps({"schemaVersion": 2, "mediaType": MANIFEST, "config": {"mediaType": "application/vnd.oci.image.config.v1+json", **{k: v for k, v in blob({}, config).items()}}, "layers": [{"mediaType": "application/vnd.oci.image.layer.v1.tar", "digest": digest(layer), "size": len(layer)}]}).encode()
    image_descriptor = {"mediaType": MANIFEST, **blob(files, oci), "annotations": image_annotations or {"io.containerd.image.name": "docker.io/library/synthetic:approved", "org.opencontainers.image.ref.name": "approved", "org.opencontainers.image.version": "1"}, "platform": {"os": "linux", "architecture": "arm64", "variant": "v8"}}
    manifests = [image_descriptor]
    if attestation:
        statement = b'{"_type":"https://in-toto.io/Statement/v0.1"}'
        part = {"mediaType": "application/vnd.in-toto+json" if attestation != "not-in-toto" else "application/vnd.oci.image.layer.v1.tar", **blob(files, statement), "annotations": {"in-toto.io/predicate-type": "https://spdx.dev/Document"}}
        attestation_config = b"{}"
        record = json.dumps({"schemaVersion": 2, "mediaType": MANIFEST, "config": {"mediaType": "application/vnd.oci.image.config.v1+json", **blob(files, attestation_config)}, "layers": [part]}).encode()
        subject = image_descriptor["digest"] if attestation != "wrong-subject" else digest(b"another image")
        descriptor = {"mediaType": MANIFEST, **blob(files, record), "annotations": {"io.containerd.manifest.subject": subject}}
        if attestation == "extra-field":
            descriptor["platform"] = {"os": "unknown", "architecture": "unknown"}
        manifests.append(descriptor)
        if attestation == "two":
            manifests.append(dict(descriptor))
    files["index.json"] = json.dumps({"schemaVersion": 2, "mediaType": "application/vnd.oci.image.index.v1+json", "manifests": manifests}).encode()
    files["oci-layout"] = b'{"imageLayoutVersion":"1.0.0"}'
    files["manifest.json"] = json.dumps([{"Config": "blobs/sha256/" + digest(config)[7:], "RepoTags": ["synthetic:approved"], "Layers": ["blobs/sha256/" + digest(layer)[7:]]}]).encode()
    path = Path(directory) / "image.tar"
    with tarfile.open(path, "w", format=tarfile.USTAR_FORMAT) as archive:
        for name in sorted({str(Path(n).parent) for n in files if "/" in n}, key=len):
            for i in range(1, len(Path(name).parts) + 1):
                part = "/".join(Path(name).parts[:i])
                if part not in archive.getnames():
                    info = tarfile.TarInfo(part)
                    info.type = tarfile.DIRTYPE
                    archive.addfile(info)
        for name, body in files.items():
            info = tarfile.TarInfo(name)
            info.size = len(body)
            archive.addfile(info, io.BytesIO(body))
    image = {"reference": "synthetic:approved", "id": digest(config), "os": "linux", "architecture": "arm64"}
    return path, image, image_descriptor["digest"], [digest(layer)]


class OCIExportTests(unittest.TestCase):
    def test_containerd_export_with_its_attestation_is_one_verified_image(self):
        with tempfile.TemporaryDirectory() as directory:
            path, image, manifest_digest, layers = oci_export(directory)
            bundle.verify_image(path, image)
            self.assertEqual(bundle.archive_config_id(path), image["id"])
            self.assertEqual(bundle.archive_ids(path, image), {image["id"], manifest_digest})
            self.assertEqual(bundle.image_layers(path, image), layers)
            with self.assertRaisesRegex(ValueError, "config ID"):
                bundle.image_layers(path, {**image, "id": "sha256:" + "0" * 64})

    def test_attestation_must_be_one_in_toto_record_bound_to_this_image(self):
        for case in ("wrong-subject", "not-in-toto", "two", "extra-field"):
            with self.subTest(case=case), tempfile.TemporaryDirectory() as directory:
                path, image, _, _ = oci_export(directory, attestation=case)
                with self.assertRaises(ValueError):
                    bundle.verify_image(path, image)

    def test_image_annotations_allow_metadata_only(self):
        with tempfile.TemporaryDirectory() as directory:
            path, image, _, _ = oci_export(directory, attestation=None, image_annotations={"io.containerd.image.name": "docker.io/library/synthetic:approved", "vendor.example/run": "x"})
            with self.assertRaisesRegex(ValueError, "annotations"):
                bundle.verify_image(path, image)
        with tempfile.TemporaryDirectory() as directory:
            path, image, _, _ = oci_export(directory, attestation=None, image_annotations={"io.containerd.image.name": "docker.io/library/synthetic:other"})
            with self.assertRaisesRegex(ValueError, "tag differs"):
                bundle.verify_image(path, image)


def image_row(reference, identity):
    return {"reference": reference, "id": identity, "os": "linux", "architecture": "arm64", "repo_digests": []}


class ManifestTests(unittest.TestCase):
    def test_database_image_must_be_a_distinct_image_for_the_same_platform(self):
        gateway = image_row("synthetic:gateway", "sha256:" + "1" * 64)
        for database in (image_row("postgres:16.15-alpine", gateway["id"]), {**image_row("postgres:16.15-alpine", "sha256:" + "2" * 64), "architecture": "amd64"}):
            with self.subTest(database=database), tempfile.TemporaryDirectory() as directory:
                (Path(directory) / "manifest.json").write_text(json.dumps({"profile": bundle.PROFILE, "created_at": "now", "image": gateway, "database_image": database, "files": {}}))
                with self.assertRaisesRegex(ValueError, "distinct image"):
                    bundle.verify(directory)

    def test_v1_manifest_is_refused(self):
        with tempfile.TemporaryDirectory() as directory:
            (Path(directory) / "manifest.json").write_text(json.dumps({"profile": "offline-runtime-bundle/v1", "created_at": "now", "image": image_row("synthetic:gateway", "sha256:" + "1" * 64), "files": {}}))
            with self.assertRaises(ValueError):
                bundle.verify(directory)


class DeployTests(unittest.TestCase):
    GATEWAY = image_row("synthetic:gateway", "sha256:" + "1" * 64)
    DATABASE = image_row("postgres:16.15-alpine", "sha256:" + "2" * 64)

    def root(self, directory, mutate=None):
        root = Path(directory)
        (root / "config").mkdir()
        (root / "deploy").mkdir()
        shutil.copyfile(ROOT / "deploy/offline/gateway.yaml", root / "config/gateway.yaml")
        config = (root / "config/gateway.yaml").read_text()
        values = bundle.offline_values(self.GATEWAY["reference"], self.DATABASE["reference"], config)
        compose = bundle.offline_compose(self.GATEWAY["reference"], self.DATABASE["reference"])
        indented = "\n".join("    " + line for line in config.rstrip().splitlines())
        rendered = ("kind: ConfigMap\ndata:\n  gateway.yaml: |\n" + indented + "\n---\nkind: StatefulSet\nspec:\n  template:\n    spec:\n      containers:\n        - name: postgres\n          image: \"" + self.DATABASE["reference"] + "\"\n          imagePullPolicy: Never\n          env:\n            - name: POSTGRES_PASSWORD\n              valueFrom:\n                secretKeyRef: {name: gateway-secrets, key: GATEWAY_DATABASE_PASSWORD}\n---\nkind: Deployment\nspec:\n  template:\n    spec:\n      containers:\n        - name: gateway\n          image: \"" + self.GATEWAY["reference"] + "\"\n          imagePullPolicy: Never\n          envFrom:\n            - secretRef: {name: gateway-secrets}\n")
        parts = {"values": values, "compose": compose, "rendered": rendered}
        if mutate:
            mutate(parts)
        (root / "deploy/values.offline.json").write_text(json.dumps(parts["values"]))
        (root / "deploy/compose.json").write_text(json.dumps(parts["compose"]))
        (root / "deploy/kubernetes.yaml").write_text(parts["rendered"])
        return root

    def test_bundled_database_profile_is_exact(self):
        with tempfile.TemporaryDirectory() as directory:
            bundle.verify_deploy(self.root(directory), self.GATEWAY, self.DATABASE, [])

    def test_every_database_deviation_is_refused(self):
        mutations = {
            "helm database off": lambda p: p["values"]["database"]["bundled"].update(enabled=False),
            "helm pulls": lambda p: p["values"]["database"]["bundled"].update(pullPolicy="IfNotPresent"),
            "helm pre-postgresql block": lambda p: p["values"].update(postgresql=p["values"].pop("database")["bundled"]),
            "helm extra database setting": lambda p: p["values"]["database"].update(engine="postgres"),
            "compose other image": lambda p: p["compose"]["services"]["db"].update(image="postgres:latest"),
            "compose plain password": lambda p: p["compose"]["services"]["db"].update(environment=["POSTGRES_PASSWORD=secret"]),
            "compose no wait": lambda p: p["compose"]["services"]["gateway"].pop("depends_on"),
            "compose no database": lambda p: p["compose"]["services"].pop("db"),
            "compose all interfaces": lambda p: p["compose"]["services"]["gateway"].update(ports=["8080:8080"]),
            "compose writable root": lambda p: p["compose"]["services"]["db"].pop("read_only"),
            "compose capabilities kept": lambda p: p["compose"]["services"]["gateway"].pop("cap_drop"),
            "kubernetes no database": lambda p: p.update(rendered=p["rendered"].split("---\nkind: StatefulSet")[0] + "---\nkind: Deployment" + p["rendered"].split("---\nkind: Deployment")[1]),
            "kubernetes pulls database": lambda p: p.update(rendered=p["rendered"].replace("imagePullPolicy: Never", "imagePullPolicy: IfNotPresent", 1)),
        }
        for name, mutate in mutations.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as directory:
                with self.assertRaises(ValueError):
                    bundle.verify_deploy(self.root(directory, mutate), self.GATEWAY, self.DATABASE, [])


class ChartRenderTests(unittest.TestCase):
    """The values the preparer writes render with the real chart, and the
    verifier accepts that render. The bundle wrote the earlier postgresql
    block for a while, which the chart refuses, so preparation failed at
    helm template while every synthetic check here still passed."""

    def render(self, values):
        helm = shutil.which("helm")
        self.assertIsNotNone(helm, "Helm is required, as scripts/verify-helm-chart.sh requires it")
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "values.offline.json"
            path.write_text(json.dumps(values))
            # Offline, as the preparer runs it: the chart has no dependencies.
            return subprocess.run([helm, "template", "offline-gateway", str(ROOT / "deploy/helm/gateway"), "--namespace", "gateway", "--values", str(path)], capture_output=True, text=True, timeout=60)

    def test_offline_values_render_with_the_chart_and_pass_the_verifier(self):
        gateway, database = DeployTests.GATEWAY, DeployTests.DATABASE
        config = (ROOT / "deploy/offline/gateway.yaml").read_text()
        values = bundle.offline_values(gateway["reference"], database["reference"], config)
        result = self.render(values)
        self.assertEqual(result.returncode, 0, result.stderr)
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "config").mkdir()
            (root / "deploy").mkdir()
            shutil.copyfile(ROOT / "deploy/offline/gateway.yaml", root / "config/gateway.yaml")
            (root / "deploy/values.offline.json").write_text(json.dumps(values))
            (root / "deploy/compose.json").write_text(json.dumps(bundle.offline_compose(gateway["reference"], database["reference"])))
            (root / "deploy/kubernetes.yaml").write_text(result.stdout)
            bundle.verify_deploy(root, gateway, database, [])

    def test_the_chart_refuses_the_pre_offline_block_the_bundle_once_wrote(self):
        values = bundle.offline_values("synthetic:gateway", "postgres:16.15-alpine", "server: {}\n")
        values["postgresql"] = values.pop("database")["bundled"]
        result = self.render(values)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("postgresql was renamed to database.bundled", result.stderr)


class LocalImageTests(unittest.TestCase):
    """verify-offline-bundle.py recognizes the loaded image by ID, not by tag."""

    def subject(self):
        import importlib.util
        spec = importlib.util.spec_from_file_location("verify_offline_subject", Path(__file__).with_name("verify-offline-bundle.py"))
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        return module

    def test_look_alike_with_the_same_layers_is_refused_and_the_top_id_is_run(self):
        from unittest import mock
        subject = self.subject()
        with tempfile.TemporaryDirectory() as directory:
            path, image, manifest_digest, layers = oci_export(directory)
            top = {"Id": "sha256:" + "9" * 64}

            def rows(platform_id):
                def inspect(reference, required=True, platform=None):
                    if platform is None:
                        return top
                    self.assertEqual((reference, platform), (top["Id"], "linux/arm64"))
                    return {"Id": platform_id, "Os": "linux", "Architecture": "arm64", "RootFS": {"Layers": layers}}
                return inspect
            with mock.patch.object(subject, "inspect", side_effect=rows(manifest_digest)):
                self.assertEqual(subject.assert_local_image(image, path), top["Id"])
            with mock.patch.object(subject, "inspect", side_effect=rows(image["id"])):
                self.assertEqual(subject.assert_local_image(image, path), top["Id"])
            with mock.patch.object(subject, "inspect", side_effect=rows("sha256:" + "8" * 64)):
                with self.assertRaisesRegex(ValueError, "differs"):
                    subject.assert_local_image(image, path)
            with mock.patch.object(subject, "inspect", return_value=None):
                self.assertIsNone(subject.assert_local_image(image, path, allow_missing=True))


class SmokeCleanupOwnershipTests(unittest.TestCase):
    def test_cleanup_uses_label_checked_container_id_not_replaceable_name(self):
        import importlib.util
        import subprocess
        from unittest import mock
        spec = importlib.util.spec_from_file_location("offline_smoke_subject", Path(__file__).with_name("verify-offline-bundle.py"))
        subject = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(subject)
        nonce = "a" * 24
        names = {part: "gateway-offline-" + part + "-" + nonce for part in ("stage", "run", "db")}
        ids = {names[part]: digit * 64 for part, digit in (("stage", "1"), ("run", "2"), ("db", "3"))}
        foreign = "f" * 64
        bindings = dict(ids)
        removals = []

        def docker(*args, **kwargs):
            def result(body=b"", code=0):
                return subprocess.CompletedProcess(args, code, body, b"")
            if args[:2] == ("container", "inspect"):
                name = args[2]
                body = [{"Id": ids[name], "Config": {"Labels": {"m7gtw.offline-probe": nonce}}}]
                # The inspect result is genuine; the mutable name changes next.
                if name == names["run"]:
                    bindings[name] = foreign
                return result(json.dumps(body).encode())
            if args[:2] == ("volume", "inspect"):
                return result(json.dumps([{"Labels": {"m7gtw.offline-probe": nonce}}]).encode())
            if args[0] == "inspect":
                return result(json.dumps([{"Id": ids[args[1]], "HostConfig": {
                    "NetworkMode": "none" if args[1] == names["db"] else "container:" + ids[names["db"]],
                    "ReadonlyRootfs": True,
                }}]).encode())
            if args[:2] == ("rm", "--force"):
                removals.append(bindings.get(args[-1], args[-1]))
            if args[0] == "exec" and args[-1] == "/offline/probe":
                return result(b"offline UI/core probe PASS")
            return result()

        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            (root / "api").mkdir()
            (root / "api/openapi.yaml").write_text("public contract")
            with mock.patch.object(subject, "docker", side_effect=docker), mock.patch.object(subject.secrets, "token_hex", return_value=nonce):
                subject.smoke(root, "sha256:" + "4" * 64, "sha256:" + "5" * 64, "linux/arm64")
        self.assertNotIn(foreign, removals)
        self.assertEqual(set(removals), set(ids.values()))


if __name__ == "__main__":
    unittest.main()
