"""Hermetic checks for scripts/inspect-image.py (no Docker needed)."""

import argparse
import importlib.util
import json
from pathlib import Path
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
spec = importlib.util.spec_from_file_location("inspect_image", Path(__file__).with_name("inspect-image.py"))
inspect_image = importlib.util.module_from_spec(spec)
spec.loader.exec_module(inspect_image)
FixtureError = inspect_image.FixtureError
PINNED = "postgres:16.15-alpine@sha256:" + "a" * 64
RUN = "b" * 32


class FakeDocker:
    """Tracks containers as id -> labels; create can be made to fail after it
    has already created the container (an interrupted CLI)."""

    def __init__(self, containers=None, volumes=(), fail_create_after=False):
        self.context, self.daemon_id = "local", "daemon-one"
        self.containers = dict(containers or {})
        self.volume_names, self.calls = set(volumes), []
        self.fail_create_after = fail_create_after

    def call(self, args, timeout=None):
        self.calls.append(args)
        if args[:2] == ["image", "inspect"]:
            return '{"/var/lib/data":{}}'
        if args[0] == "create":
            label = args[args.index("--label") + 1]
            cid = "c" * 64
            self.containers[cid] = label
            if self.fail_create_after:
                raise FixtureError("Docker command unavailable or timed out")
            return cid
        if args[:2] == ["inspect", "--format"]:
            return "[]"
        if args[:2] == ["ps", "-aq"]:
            kind, value = args[-1].split("=", 1)
            if kind == "id":
                return value if value in self.containers else ""
            return "\n".join(c for c, label in self.containers.items() if label == value)
        if args[:3] == ["rm", "-f", "-v"]:
            self.containers.pop(args[3], None)
            return ""
        if args[:2] == ["volume", "ls"]:
            name = args[-1].split("=", 1)[1].strip("^$").replace("\\", "")
            return name if name in self.volume_names else ""
        if args[:2] == ["volume", "rm"]:
            self.volume_names.discard(args[2])
            return ""
        raise AssertionError(args)


def refuse_docker(**_kwargs):
    raise AssertionError("Docker must not be reached before the input guards")


def args(out, image=PINNED, extract=()):
    return argparse.Namespace(image=image, out=str(out), extract=list(extract), command=[],
                              timeout_seconds=1, docker_timeout_seconds=1)


class InspectImageTest(unittest.TestCase):
    def test_declared_volumes_and_mounts(self):
        self.assertEqual(inspect_image.declared_volumes("null"), [])
        self.assertEqual(inspect_image.declared_volumes('{"/var/lib/data":{},"/app/data":{}}'), ["/app/data", "/var/lib/data"])
        with self.assertRaises(FixtureError):
            inspect_image.declared_volumes('{"relative":{}}')
        mounts = '[{"Type":"volume","Name":"abc"},{"Type":"tmpfs","Destination":"/x"},{"Type":"bind","Source":"/h"}]'
        self.assertEqual(inspect_image.volume_mounts(mounts), ["abc"])
        self.assertEqual(inspect_image.volume_mounts("null"), [])

    def test_input_guards_run_before_docker_or_the_output_folder(self):
        with tempfile.TemporaryDirectory() as tmp:
            for bad, message in ((args(Path(tmp) / "a", image="postgres:16"), "pinned"),
                                 (args(Path(tmp) / "b", extract=["/a/../etc"]), "without .."),
                                 (args(Path(tmp) / "c", extract=["relative"]), "without ..")):
                with self.assertRaisesRegex(FixtureError, message):
                    inspect_image.inspect(bad, docker_factory=refuse_docker)
                self.assertFalse(Path(bad.out).exists())

    def test_an_uncleaned_receipt_is_never_overwritten(self):
        with tempfile.TemporaryDirectory() as tmp:
            (Path(tmp) / "receipt.json").write_text(json.dumps({"run_id": RUN, "cleaned": False}))
            with self.assertRaisesRegex(FixtureError, "--recover"):
                inspect_image.inspect(args(tmp), docker_factory=refuse_docker)
            (Path(tmp) / "receipt.json").write_text("[]")
            with self.assertRaisesRegex(FixtureError, "malformed"):
                inspect_image.inspect(args(tmp), docker_factory=refuse_docker)

    def test_an_interrupted_create_is_found_by_label_and_removed(self):
        docker = FakeDocker(fail_create_after=True)
        with tempfile.TemporaryDirectory() as tmp:
            with self.assertRaises(FixtureError):
                inspect_image.inspect(args(tmp), docker_factory=lambda **_: docker)
            receipt = json.loads((Path(tmp) / "receipt.json").read_text())
        self.assertIsNone(receipt["container_id"])
        # Removed by label, but the daemon might still finish a late create:
        # the receipt stays pending so the folder is not reused before --recover.
        self.assertFalse(receipt["cleaned"])
        self.assertIn("unknown", receipt["create_outcome"])
        self.assertEqual(docker.containers, {})
        create = next(c for c in docker.calls if c[0] == "create")
        self.assertIn("m7gtw-inspect-" + receipt["run_id"], create)

    def test_cleanup_removes_only_this_run_and_proves_absence(self):
        mine, other = "c" * 64, "d" * 64
        label = inspect_image.LABEL + "=" + RUN
        docker = FakeDocker(containers={mine: label, other: "unrelated"}, volumes={"owned", "unrelated"})
        receipt = {"run_id": RUN, "docker_context": "local", "daemon_id": "daemon-one", "container_id": mine, "volumes": ["owned"]}
        inspect_image.cleanup(docker, receipt)
        self.assertTrue(receipt["cleaned"])
        self.assertEqual(docker.containers, {other: "unrelated"})
        self.assertEqual(docker.volume_names, {"unrelated"})

    def test_cleanup_refuses_a_recorded_container_without_this_runs_label(self):
        other = "d" * 64
        docker = FakeDocker(containers={other: "unrelated"})
        receipt = {"run_id": RUN, "docker_context": "local", "daemon_id": "daemon-one", "container_id": other, "volumes": []}
        with self.assertRaisesRegex(FixtureError, "label"):
            inspect_image.cleanup(docker, receipt)
        self.assertIn(other, docker.containers)
        self.assertNotIn("cleaned", receipt)

    def test_cleanup_refuses_another_daemon(self):
        docker = FakeDocker(containers={"c" * 64: inspect_image.LABEL + "=" + RUN})
        receipt = {"run_id": RUN, "docker_context": "local", "daemon_id": "other", "container_id": "c" * 64, "volumes": []}
        with self.assertRaises(FixtureError):
            inspect_image.cleanup(docker, receipt)
        self.assertEqual(docker.calls, [])


if __name__ == "__main__":
    unittest.main()
