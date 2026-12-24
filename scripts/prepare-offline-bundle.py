#!/usr/bin/env python3
"""Package the explicitly approved LOCAL gateway and PostgreSQL images and fixed non-secret deployment artifacts."""
import argparse
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import shutil
import signal
import subprocess
import sys
import tempfile
import uuid

sys.dont_write_bytecode = True
from offline_bundle import FILES, IMAGE_ID, PROFILE, TAG, archive_config_id, archive_ids, compose_document, offline_values, require, sha256, strict_json, verify, verify_image

ROOT = Path(__file__).resolve().parents[1]
CHART_FILES = {"Chart.yaml", "values.yaml", "values-ha.yaml", "values.schema.json", "files/gateway.yaml", "files/collector.yaml", "templates/_helpers.tpl", "templates/gateway.yaml", "templates/collector.yaml", "templates/availability.yaml", "templates/postgres.yaml", "templates/migrations.yaml", "templates/networkpolicy.yaml", "templates/serviceaccount.yaml", "templates/prometheusrule.yaml", "templates/ingress.yaml", "templates/servicemonitor.yaml", "files/alert-rules.yml",
               # The optional analytics store; off unless analyticsStore.bundled.enabled.
               "templates/clickhouse.yaml", "files/clickhouse/config.xml", "files/clickhouse/users.xml",
               # Optional SLO rules; off unless serviceMonitor.sloRules.
               "files/slo-rules.yml",
               # The install notes and the optional Kyverno image policy;
               # the policy is off unless imageVerification.policy: kyverno.
               "templates/NOTES.txt", "templates/imageverification.yaml",
               # The generated admin token; off unless gateway.adminToken.generate.
               "templates/admin-token.yaml"}
# The PostgreSQL every other deployment mode pins; the bundle carries the same one.
PINNED_DATABASE = "postgres:16.15-alpine@sha256:0cefaabd882e42bcb2a2f3dc56d3ce4770560ba62fd7f197f1a2e008fd5731ab"


def command(args, timeout=120, env=None):
    result = subprocess.run(args, capture_output=True, timeout=timeout, env=env, cwd=ROOT)
    require(result.returncode == 0, "Preparation command failed: " + " ".join(args[:3]))
    require(len(result.stdout) <= 8*1024*1024, "Preparation command output too large")
    return result.stdout


def image_info(reference, expected, data_volume=None):
    raw = json.loads(command(["docker", "image", "inspect", reference], 10))
    require(len(raw) == 1 and raw[0]["Id"] == expected, "Local image does not match explicit approved ID")
    row = raw[0]
    require(row["Os"] == "linux" and row["Architecture"] in ("arm64", "amd64"), "Unsupported single-platform image")
    # The database declares exactly its data directory, which every profile mounts.
    volumes = set((row.get("Config") or {}).get("Volumes") or {})
    require(volumes == ({data_volume} if data_volume else set()), "Approved image must not declare anonymous volumes")
    return {"reference": reference, "id": expected, "os": row["Os"], "architecture": row["Architecture"], "repo_digests": sorted(row.get("RepoDigests") or [])}



def approved_database(reference, expected, architecture):
    # Tags are local names; immutable approval and the pinned source remain mandatory.
    require(TAG.fullmatch(reference) and "@" not in reference and IMAGE_ID.fullmatch(expected), "Explicit PostgreSQL tag and approved sha256 ID are required")
    database = image_info(reference, expected, "/var/lib/postgresql/data")
    require(PINNED_DATABASE.replace(":16.15-alpine", "") in database["repo_digests"] and database["architecture"] == architecture, "Local PostgreSQL is not the pinned digest for the gateway platform")
    return database


def image_edition(reference):
    """Execute only the no-startup utility; remove only a proved-owned ID."""
    name = "gateway-edition-" + uuid.uuid4().hex
    owned_id = None
    timed_out = False
    def valid_id(value):
        return isinstance(value, str) and len(value) == 64 and all(c in "0123456789abcdef" for c in value)
    try:
        raw_id = command(["docker", "create", "--pull=never", "--name", name, "--label", "m7gtw.edition=" + name,
                          "--network", "none", "--read-only", "--cap-drop", "ALL",
                          "--entrypoint", "/gateway", reference, "edition"], 15)
        candidate = raw_id.decode("ascii").strip()
        require(valid_id(candidate), "Invalid owned edition container ID")
        owned_id = candidate
        row = json.loads(command(["docker", "inspect", owned_id], 10))
        require(len(row) == 1 and row[0].get("Id") == owned_id and (row[0].get("Config") or {}).get("Labels", {}).get("m7gtw.edition") == name,
                "Edition utility ownership differs")
        require(not row[0].get("Mounts"), "Edition utility must not mount volumes")
        raw = command(["docker", "start", "--attach", owned_id], 15)
        state = json.loads(command(["docker", "inspect", owned_id], 10))[0]["State"]
        require(state.get("ExitCode") == 0 and not state.get("Running"), "Image edition utility failed")
        return strict_json(raw)
    except subprocess.TimeoutExpired:
        timed_out = True
        raise
    finally:
        if owned_id is None:
            # An interrupted create can have succeeded server-side. A name alone
            # is never ownership: recover its ID only with this run's exact label.
            try:
                rows = json.loads(command(["docker", "inspect", name], 10))
                if len(rows) == 1 and valid_id(rows[0].get("Id")) and (rows[0].get("Config") or {}).get("Labels", {}).get("m7gtw.edition") == name:
                    owned_id = rows[0]["Id"]
            except (ValueError, TypeError, KeyError, OSError, subprocess.SubprocessError):
                require(not timed_out, "Interrupted edition utility cleanup ownership unavailable")
        if owned_id is not None:
            result = subprocess.run(["docker", "rm", "--force", "--volumes", owned_id], capture_output=True, timeout=15)
            require(result.returncode == 0, "Owned edition utility cleanup failed")


def bound(approved, image, archive):
    """The exported archive is the approved local image for its platform: the
    daemon resolves the approved ID to this archive's config or manifest."""
    row = json.loads(command(["docker", "image", "inspect", "--platform", image["os"] + "/" + image["architecture"], approved], 10))
    require(len(row) == 1 and row[0]["Id"] in archive_ids(archive, image), "Exported archive is not the approved image")


def copy_chart(source, target):
    actual = set()
    for index,path in enumerate(source.rglob("*")):
        require(index<32,"Chart source entry limit")
        require(not path.is_symlink(), "Chart source symlink forbidden")
        if path.is_file():
            require(path.stat().st_size<2*1024*1024,"Chart source file too large")
            actual.add(path.relative_to(source).as_posix())
    require(actual == CHART_FILES, "Chart source must match fixed profile allowlist")
    shutil.copytree(source, target)


def prepare(args):
    require(TAG.fullmatch(args.image) and "@" not in args.image and IMAGE_ID.fullmatch(args.expected_id), "Explicit tagged image and approved sha256 ID are required")
    output = Path(os.path.abspath(args.output))
    require(not output.exists() and output.parent.is_dir(), "Output must be new and its parent must exist")
    image = image_info(args.image, args.expected_id)
    database = approved_database(args.database_image, args.database_expected_id, image["architecture"])
    release = args.release_inputs
    chart_source = release / "chart" if release else ROOT / "deploy/helm/gateway"
    api_source = release / "openapi.yaml" if release else ROOT / "api/openapi.yaml"
    require(api_source.is_file() and not api_source.is_symlink() and api_source.stat().st_size < 2*1024*1024, "Public OpenAPI source missing/unsafe")
    with tempfile.TemporaryDirectory(prefix=".offline-prepare-", dir=output.parent) as temporary:
        stage = Path(temporary) / "bundle"
        for name in FILES:
            (stage / name).parent.mkdir(parents=True, exist_ok=True)
        generated = Path(temporary) / "defaults"
        command(["go", "run", "./cmd/edition", "-root", str(ROOT), "-out", str(generated)], 120,
                env={**os.environ, "GOOS": "", "GOARCH": "", "GOPROXY": "off", "GOSUMDB": "off"})
        edition = strict_json((generated / "config/edition-defaults.json").read_bytes())
        require(image_edition(image["id"]) == edition, "Approved image edition differs from generated defaults")
        shutil.copyfile(generated / "config/edition-defaults.json", stage / "config/edition-defaults.json")
        shutil.copyfile(generated / "config/gateway.yaml", stage / "config/defaults.yaml")
        archive = stage / "images/gateway.tar"
        command(["docker", "image", "save", "--platform", image["os"] + "/" + image["architecture"], "--output", str(archive), args.image])
        # The bundle names each image by its config digest, which does not depend
        # on the local image store; --expected-id is the local ID approved above.
        image["id"] = archive_config_id(archive)
        verify_image(archive, image)
        bound(args.expected_id, image, archive)
        require(image_info(args.image, args.expected_id)["id"] == args.expected_id, "Image tag changed during export")
        database_archive = stage / "images/postgres.tar"
        command(["docker", "image", "save", "--platform", database["os"] + "/" + database["architecture"], "--output", str(database_archive), args.database_image])
        database["id"] = archive_config_id(database_archive)
        verify_image(database_archive, database)
        bound(args.database_expected_id, database, database_archive)
        require(image_info(args.database_image, args.database_expected_id, "/var/lib/postgresql/data")["id"] == args.database_expected_id, "PostgreSQL tag changed during export")
        shutil.copyfile(ROOT / "deploy/offline/gateway.yaml", stage / "config/gateway.yaml")
        shutil.copyfile(api_source, stage / "api/openapi.yaml")
        for source, target in [(ROOT / "docs/offline-bundle.md", "docs/offline-bundle.md"), (ROOT / "scripts/offline_probe.go", "source/offline_probe.go"), (ROOT / "scripts/verify-offline-bundle.py", "verify-offline-bundle.py"), (ROOT / "scripts/offline_bundle.py", "offline_bundle.py")]:
            require(source.is_file() and not source.is_symlink(), "Unsafe fixed source artifact")
            shutil.copyfile(source, stage / target)
        tag = args.image.rsplit(":", 1)[1]
        values = offline_values(args.image, args.database_image, (stage / "config/gateway.yaml").read_text())
        (stage / "deploy/values.offline.json").write_text(json.dumps(values, indent=2) + "\n")
        # The document scripts/check-compose.py checks, from the same inputs.
        (stage / "deploy/compose.json").write_text(compose_document(args.image, args.database_image))
        chart = Path(temporary) / "chart"
        copy_chart(chart_source, chart)
        command(["helm", "package", str(chart), "--app-version", tag, "--destination", temporary])
        packages = list(Path(temporary).glob("gateway-*.tgz"))
        require(len(packages) == 1, "Unexpected chart output")
        shutil.copyfile(packages[0], stage / "charts/gateway.tgz")
        rendered = command(["helm", "template", "offline-gateway", str(stage / "charts/gateway.tgz"), "--namespace", "gateway", "--values", str(stage / "deploy/values.offline.json")])
        (stage / "deploy/kubernetes.yaml").write_bytes(rendered)
        command(["docker", "compose", "-f", str(stage / "deploy/compose.json"), "config", "--quiet"], 15, env={**os.environ, "GATEWAY_DATABASE_PASSWORD": "compose-syntax-check-only"})
        command(["go", "build", "-trimpath", "-o", str(stage / "bin/offline-probe"), str(ROOT / "scripts/offline_probe.go")], env={**os.environ, "GOOS": "linux", "GOARCH": image["architecture"], "CGO_ENABLED": "0", "GOPROXY": "off", "GOSUMDB": "off", "GOTOOLCHAIN": "local"})
        (stage / "bin/offline-probe").chmod(0o755)
        manifest = {"profile": PROFILE, "created_at": datetime.now(timezone.utc).isoformat(timespec="seconds"), "image": image, "database_image": database, "files": {name: {"sha256": sha256(stage / name), "size": (stage / name).stat().st_size} for name in sorted(FILES)}}
        (stage / "manifest.json").write_text(json.dumps(manifest, indent=2, sort_keys=True) + "\n")
        _, digest = verify(stage, expected_id=image["id"], expected_database_id=database["id"])
        os.rename(stage, output)
    print(json.dumps({"result": "PREPARED", "profile": PROFILE, "manifest_sha256": digest, "image_id": image["id"], "database_image_id": database["id"], "platform": image["os"] + "/" + image["architecture"], "output": str(output)}, sort_keys=True))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--image", required=True)
    parser.add_argument("--expected-id", required=True)
    parser.add_argument("--database-image", required=True, help="Explicit local tag of the exact pinned PostgreSQL image; owned aliases are allowed")
    parser.add_argument("--database-expected-id", required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--release-inputs", type=Path, help="Explicit public release snapshot containing chart/ and openapi.yaml; default uses current versioned sources")
    prepare(parser.parse_args())


def cancel_signal(_signum, _frame):
    raise KeyboardInterrupt


def _self_test():
    import importlib.util
    from pathlib import Path
    import tempfile
    import unittest
    from unittest import mock

    class OfflineCLIControls(unittest.TestCase):

        def test_current_chart_is_allowed_but_an_unreviewed_template_is_refused(self):
            spec = importlib.util.spec_from_file_location("offline_chart_subject", Path(__file__).with_name("prepare-offline-bundle.py"))
            subject = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(subject)
            with tempfile.TemporaryDirectory() as temporary:
                work = Path(temporary)
                source = subject.ROOT / "deploy/helm/gateway"
                subject.copy_chart(source, work / "accepted")
                (work / "accepted/templates/unreviewed.yaml").write_text("kind: Unreviewed")
                with self.assertRaisesRegex(ValueError, "allowlist"):
                    subject.copy_chart(work / "accepted", work / "refused")

        def test_local_alias_still_requires_exact_pinned_digest_and_platform(self):
            spec = importlib.util.spec_from_file_location("offline_alias_subject", Path(__file__).with_name("prepare-offline-bundle.py"))
            subject = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(subject)
            pin = subject.PINNED_DATABASE.replace(":16.15-alpine", "")
            identity = "sha256:" + "1" * 64
            for tag in ("postgres:16.15-alpine", "owned-pg:16.15"):
                row = {"reference": tag, "id": identity, "architecture": "arm64", "repo_digests": [pin]}
                with mock.patch.object(subject, "image_info", return_value=row) as inspect:
                    self.assertEqual(subject.approved_database(tag, identity, "arm64"), row)
                    inspect.assert_called_once_with(tag, identity, "/var/lib/postgresql/data")
                for wrong in ({**row, "repo_digests": []}, {**row, "repo_digests": ["postgres@sha256:" + "2" * 64]}, {**row, "architecture": "amd64"}):
                    with mock.patch.object(subject, "image_info", return_value=wrong):
                        with self.assertRaisesRegex(ValueError, "pinned digest"):
                            subject.approved_database(tag, identity, "arm64")

    suite = unittest.TestSuite([
        OfflineCLIControls('test_current_chart_is_allowed_but_an_unreviewed_template_is_refused'),
        OfflineCLIControls('test_local_alias_still_requires_exact_pinned_digest_and_platform'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    signal.signal(signal.SIGTERM, cancel_signal)
    try:
        main()
    except KeyboardInterrupt:
        print("Offline preparation cancelled", file=sys.stderr)
        sys.exit(130)
    except (ValueError, TypeError, KeyError, RecursionError, OSError, subprocess.SubprocessError) as error:
        print("Offline preparation FAIL: " + str(error), file=sys.stderr)
        sys.exit(1)
