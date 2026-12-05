"""Trust-boundary tests use synthetic archives only; no Docker or network."""
import hashlib
import io
import json
from pathlib import Path
import tarfile
import tempfile
import unittest

from offline_bundle import verify_image


class ImageArchiveTests(unittest.TestCase):
    def archive(self, directory, *, tags=None, extra_image=False, shadow_oci=False, extra_blob=False, remote_source=False):
        config = b'{"os":"linux","architecture":"arm64"}'
        identity = "sha256:" + hashlib.sha256(config).hexdigest()
        image = {"reference": "synthetic:approved", "id": identity, "os": "linux", "architecture": "arm64"}
        entry = {"Config": "config.json", "RepoTags": tags or [image["reference"]], "Layers": ["layer.tar"]}
        if remote_source:
            entry["LayerSources"]={"sha256:"+"0"*64:{"urls":["https://synthetic.example.invalid/layer"]}}
        records = [entry, entry] if extra_image else [entry]
        files = {"config.json": config, "layer.tar": b"synthetic-layer", "manifest.json": json.dumps(records).encode()}
        if shadow_oci:
            files["oci-layout"] = b'{"imageLayoutVersion":"1.0.0"}'
            files["index.json"] = b'{"schemaVersion":2,"manifests":[{},{}]}'
        if extra_blob:
            files["unapproved-image.json"] = b'{"RepoTags":["synthetic:unapproved"]}'
        path = Path(directory) / "image.tar"
        with tarfile.open(path, "w", format=tarfile.USTAR_FORMAT) as archive:
            for name, body in files.items():
                info = tarfile.TarInfo(name)
                info.size = len(body)
                archive.addfile(info, io.BytesIO(body))
        return path, image

    def test_valid_classic_export_and_config_identity_inverse(self):
        with tempfile.TemporaryDirectory() as directory:
            path, image = self.archive(directory)
            verify_image(path, image)
            image["id"] = "sha256:" + "0" * 64
            with self.assertRaisesRegex(ValueError, "config ID"):
                verify_image(path, image)

    def test_no_additional_tags_images_or_unreferenced_records(self):
        for option in ({"tags": ["synthetic:approved", "synthetic:unapproved"]}, {"extra_image": True}, {"extra_blob": True}, {"remote_source": True}):
            with self.subTest(option=option), tempfile.TemporaryDirectory() as directory:
                path, image = self.archive(directory, **option)
                with self.assertRaises(ValueError):
                    verify_image(path, image)

    def test_oci_index_cannot_shadow_valid_docker_manifest(self):
        with tempfile.TemporaryDirectory() as directory:
            path, image = self.archive(directory, shadow_oci=True)
            with self.assertRaisesRegex(ValueError, "extra images"):
                verify_image(path, image)


if __name__ == "__main__":
    unittest.main()
