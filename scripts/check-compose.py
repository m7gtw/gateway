#!/usr/bin/env python3
"""Compose misconfiguration check of the security gate.

Trivy has no Compose checks, so cmd/composecheck applies explicit rules to
every Compose file of the project (internal/composecheck names them) and to
the one the offline bundle writes at packaging time, which is not a file in
the tree: this script renders it with the preparer's own builder
(offline_bundle.compose_document) from the inputs the preparer takes, local
tags for the gateway and for the pinned PostgreSQL of
deploy/docker/compose.yaml (the preparer refuses a digest reference), then
checks it under the name it ships as. Accepted findings live in
.compose-exceptions.yaml with their statements.

Offline and standard library only; the Go side reads no network either.
Usage: check-compose.py [--json FILE] [--go GO]
"""
import argparse
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "scripts"))
import offline_bundle  # noqa: E402

# The name the offline bundle ships its Compose file as, inside the bundle.
OFFLINE_NAME = "offline-bundle/deploy/compose.json"
# Local tags, as the preparer is given them (--image, --database-image): the
# bundle approves each image by its content ID, never by a registry digest.
OFFLINE_GATEWAY = "gateway:offline"


def database_tag(root):
    """The local tag of the pinned PostgreSQL: its reference without the
    digest, which is what the preparer takes and the bundle ships."""
    text = (Path(root) / "deploy/docker/compose.yaml").read_text(encoding="utf-8")
    match = re.search(r"^\s*image:\s*(postgres:\S+)@sha256:[0-9a-f]{64}\s*$", text, re.M)
    if match is None:
        raise SystemExit("deploy/docker/compose.yaml has no pinned PostgreSQL image")
    return match[1]


def offline_document(root):
    return offline_bundle.compose_document(OFFLINE_GATEWAY, database_tag(root))


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--root", default=str(ROOT))
    parser.add_argument("--json", help="write the verdict as JSON to this file")
    parser.add_argument("--go", default="go")
    args = parser.parse_args(argv)
    with tempfile.TemporaryDirectory(prefix="m7gtw-compose-") as temporary:
        generated = Path(temporary) / "offline-compose.json"
        generated.write_text(offline_document(args.root))
        # Built for this host, whatever GOOS/GOARCH the caller analyses (the
        # replay sets linux); a build failure is no verdict (2), never a
        # finding (1), which `go run` would make it.
        binary = Path(temporary) / "composecheck"
        env = {k: v for k, v in os.environ.items() if k not in ("GOOS", "GOARCH")}
        if subprocess.run([args.go, "build", "-o", str(binary), "./cmd/composecheck"], cwd=args.root, env=env).returncode:
            print("Compose check failed: cmd/composecheck does not build", file=sys.stderr)
            return 2
        # The project's files: tracked, and untracked but not ignored (an
        # operator's local override or a build output is not the project's).
        inventory = Path(temporary) / "files"
        listed = subprocess.run(["git", "ls-files", "-z", "--cached", "--others", "--exclude-standard"],
                                cwd=args.root, env=env, capture_output=True)
        if listed.returncode:
            print("Compose check failed: the project's files cannot be listed", file=sys.stderr)
            return 2
        inventory.write_bytes(listed.stdout)
        command = [str(binary), "--root", ".", "--files", str(inventory), "--generated", f"{OFFLINE_NAME}={generated}"]
        if args.json:
            command += ["--json", os.path.abspath(args.json)]
        return subprocess.run(command, cwd=args.root, env=env).returncode


def _self_test():
    import json
    from pathlib import Path
    import sys
    import unittest

    ROOT = Path(__file__).resolve().parent.parent

    import offline_bundle  # noqa: E402

    check_compose = sys.modules[__name__]

    class OfflineDocument(unittest.TestCase):

        def test_document_is_the_preparers_for_local_tags(self):
            text = check_compose.offline_document(ROOT)
            database = check_compose.database_tag(ROOT)
            # The preparer refuses a digest reference for either image
            # (prepare-offline-bundle.py), so the bundle never holds one.
            self.assertNotIn("@", database)
            self.assertTrue(offline_bundle.TAG.fullmatch(database))
            self.assertEqual(text, offline_bundle.compose_document(check_compose.OFFLINE_GATEWAY, database))
            services = json.loads(text)["services"]
            self.assertEqual(services["db"]["image"], database)
            self.assertEqual(services["gateway"]["image"], check_compose.OFFLINE_GATEWAY)
            self.assertEqual(services["db"]["pull_policy"], "never")

        def test_builder_refuses_what_the_bundle_cannot_hold(self):
            digest = "postgres:16.15-alpine@sha256:" + "0" * 64
            for gateway, database in ((check_compose.OFFLINE_GATEWAY, digest), (digest, "postgres:16.15-alpine"),
                                      (check_compose.OFFLINE_GATEWAY, "postgres")):
                with self.subTest(gateway=gateway, database=database), self.assertRaisesRegex(ValueError, "local tags"):
                    offline_bundle.offline_compose(gateway, database)

    suite = unittest.TestSuite([
        OfflineDocument('test_builder_refuses_what_the_bundle_cannot_hold'),
        OfflineDocument('test_document_is_the_preparers_for_local_tags'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    sys.exit(main())
