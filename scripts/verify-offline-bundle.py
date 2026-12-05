#!/usr/bin/env python3
"""Verify offline artifacts without extraction; loading/smoke require explicit trusted hashes."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import secrets
import shutil
import signal
import stat
import subprocess
import sys
import tempfile
import time

sys.dont_write_bytecode = True
from offline_bundle import FILES, archive_ids, image_layers, require, sha256, verify


def docker(*arguments, timeout=30, check=True):
    result = subprocess.run(["docker", *arguments], capture_output=True, timeout=timeout)
    require(len(result.stdout) <= 1024*1024 and len(result.stderr) <= 1024*1024, "Docker response exceeded control limit")
    if check:
        require(result.returncode == 0, "Docker operation failed: " + " ".join(arguments[:2]))
    return result


def inspect(reference, required=True, platform=None):
    # --platform resolves a containerd index to the one platform manifest the
    # bundle exported; the classic store answers with the config digest.
    result = docker("image", "inspect", *(("--platform", platform) if platform else ()), reference, timeout=10, check=False)
    if result.returncode != 0:
        require(not required, "Approved image is not loaded")
        return None
    rows = json.loads(result.stdout)
    require(len(rows) == 1, "Ambiguous local image")
    return rows[0]


def assert_local_image(image, archive, allow_missing=False):
    """Return the local ID of exactly the verified image, or None if absent.

    For the bundle's platform the ID must resolve to the archive's config
    digest or its image manifest digest, so a look-alike with the same layers
    and another entrypoint is refused. Callers run that top-level ID with the
    same --platform, never the tag, which could move meanwhile."""
    top = inspect(image["reference"], not allow_missing)
    if not top:
        return None
    # Resolve that exact top-level ID (an index under containerd) for the
    # platform, so the check and the later run see the same image.
    row = inspect(top["Id"], True, image["os"] + "/" + image["architecture"])
    require(row["Id"] in archive_ids(archive, image) and row["Os"] == image["os"] and row["Architecture"] == image["architecture"] and (row.get("RootFS") or {}).get("Layers") == image_layers(archive, image), "Existing image tag differs; refusing to overwrite it")
    return top["Id"]


def snapshot(source, target, manifest):
    # Load only a private copy whose hashes were rechecked; mutable input media
    # cannot change the bytes later passed to the daemon by this process.
    for name in sorted(FILES | {"manifest.json"}):
        destination = target / name
        destination.parent.mkdir(parents=True, exist_ok=True)
        fd = os.open(source / name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        with os.fdopen(fd, "rb") as input_file, destination.open("xb") as output:
            info = os.fstat(input_file.fileno())
            expected = manifest["files"][name]["size"] if name != "manifest.json" else 1024*1024
            require(stat.S_ISREG(info.st_mode) and info.st_size <= expected, "Bundle changed during snapshot")
            remaining = expected + 1
            while remaining:
                block = input_file.read(min(1024*1024, remaining))
                if not block:
                    break
                output.write(block)
                remaining -= len(block)
            require(remaining > 0, "Bundle grew during snapshot")
        destination.chmod(0o755 if name == "bin/offline-probe" else 0o644)


def smoke(root, image_id, database_id, platform):
    nonce = secrets.token_hex(12)
    volume, staging, runtime, data, db = ("gateway-offline-" + part + "-" + nonce for part in ("volume", "stage", "run", "data", "db"))
    # Order is cleanup order reversed: the gateway goes before the PostgreSQL whose network it shares.
    created = [("volume",data),("container",db),("volume",volume),("container",staging),("container",runtime)]
    with tempfile.TemporaryDirectory(prefix="gateway-offline-env-") as temporary:
        key, provider = "offline-client-" + secrets.token_hex(24), "offline-provider-" + secrets.token_hex(24)
        admin, session, password = secrets.token_hex(32), secrets.token_hex(32), secrets.token_hex(24)
        # PostgreSQL is mandatory: the bundled one runs with no network,
        # and the gateway joins its network namespace to reach it on loopback.
        variables = {"GATEWAY_DATABASE_URL": "postgres://gateway:" + password + "@127.0.0.1:5432/gateway?sslmode=disable", "GATEWAY_CONFIG": "/offline/gateway.yaml", "GATEWAY_CLIENT_KEY_SHA256": hashlib.sha256(key.encode()).hexdigest(), "OFFLINE_PROBE_CLIENT_KEY": key, "GATEWAY_UI_ADMIN_SHA256": hashlib.sha256(admin.encode()).hexdigest(), "GATEWAY_UI_SESSION_KEY": session, "GATEWAY_OFFLINE_PROVIDER_KEY": provider, "OFFLINE_PROBE_OPENAPI_SHA256": sha256(root / "api/openapi.yaml"), "GATEWAY_DRAIN_DELAY": "0s", "GATEWAY_SHUTDOWN_TIMEOUT": "2s", "GATEWAY_HTTP_READ_TIMEOUT": "5s"}
        env_path = Path(temporary) / "synthetic.env"
        env_path.write_text("".join(name + "=" + value + "\n" for name, value in variables.items()))
        env_path.chmod(0o600)
        db_env = Path(temporary) / "database.env"
        db_env.write_text("POSTGRES_DB=gateway\nPOSTGRES_USER=gateway\nPOSTGRES_PASSWORD=" + password + "\n")
        db_env.chmod(0o600)
        try:
            docker("volume", "create", "--label", "m7gtw.offline-probe=" + nonce, data)
            docker("run", "-d", "--pull=never", "--platform", platform, "--name", db, "--label", "m7gtw.offline-probe="+nonce, "--network", "none", "--cap-drop", "ALL", "--cap-add", "CHOWN", "--cap-add", "FOWNER", "--cap-add", "SETUID", "--cap-add", "SETGID", "--cap-add", "DAC_OVERRIDE", "--security-opt", "no-new-privileges:true", "--pids-limit", "128", "--memory", "256m", "--mount", "type=volume,src=" + data + ",dst=/var/lib/postgresql/data", "--env-file", str(db_env), database_id, timeout=60)
            ready_by = time.monotonic() + 60
            while docker("exec", db, "pg_isready", "-h", "127.0.0.1", "-U", "gateway", "-d", "gateway", timeout=5, check=False).returncode != 0:
                require(time.monotonic() < ready_by, "Bundled PostgreSQL readiness timed out")
                time.sleep(0.5)
            docker("volume", "create", "--label", "m7gtw.offline-probe=" + nonce, volume)
            docker("create", "--pull=never", "--platform", platform, "--name", staging, "--label", "m7gtw.offline-probe="+nonce, "--mount", "type=volume,src=" + volume + ",dst=/offline", "--entrypoint", "/gateway", image_id, "validate")
            docker("cp", str(root / "config/gateway.yaml"), staging + ":/offline/gateway.yaml")
            docker("cp", str(root / "bin/offline-probe"), staging + ":/offline/probe")
            docker("run", "-d", "--pull=never", "--platform", platform, "--name", runtime, "--label", "m7gtw.offline-probe="+nonce, "--network", "container:" + db, "--read-only", "--tmpfs", "/tmp:rw,noexec,nosuid,size=16m", "--cap-drop", "ALL", "--security-opt", "no-new-privileges:true", "--pids-limit", "64", "--memory", "128m", "--cpus", "1", "--mount", "type=volume,src=" + volume + ",dst=/offline,readonly", "--env-file", str(env_path), image_id)
            ready_by = time.monotonic() + 10
            while docker("exec", runtime, "/gateway", "healthcheck", timeout=4, check=False).returncode != 0:
                require(time.monotonic() < ready_by, "Network-none gateway readiness timed out")
                time.sleep(0.1)
            raw = docker("inspect", runtime).stdout
            state = json.loads(raw)[0]
            db_state = json.loads(docker("inspect", db).stdout)[0]
            require(db_state["HostConfig"]["NetworkMode"] == "none" and state["HostConfig"]["NetworkMode"] == "container:" + db_state["Id"] and state["HostConfig"]["ReadonlyRootfs"], "Smoke isolation differs from requested profile")
            result = docker("exec", runtime, "/offline/probe", timeout=20, check=False)
            require(result.returncode == 0,"Offline UI/core probe failed: "+result.stderr.decode(errors="replace")[:512])
            require(b"offline UI/core probe PASS" in result.stdout, "Offline UI/core probe did not pass")
            captured = docker("logs", "--tail", "200", runtime)
            logs = captured.stdout + captured.stderr
            require(all(value.encode() not in logs for value in (key, provider, admin, session, password, "synthetic-offline-input", "synthetic-offline-output")), "Synthetic payload or credential leaked to gateway logs")
        finally:
            failed = []
            for kind, name in reversed(created):
                try:
                    existing=docker(kind,"inspect",name,check=False,timeout=10)
                    if existing.returncode!=0:
                        if b"No such" not in existing.stderr and b"not found" not in existing.stderr: failed.append(name)
                        continue
                    info=json.loads(existing.stdout)[0]
                    labels=info.get("Labels",{}) if kind=="volume" else info.get("Config",{}).get("Labels",{})
                    if labels.get("m7gtw.offline-probe")!=nonce:
                        failed.append(name)
                        continue
                    if kind == "container":
                        target = info.get("Id", "")
                        if not isinstance(target, str) or len(target) != 64 or any(c not in "0123456789abcdef" for c in target):
                            failed.append(name)
                            continue
                        # Names may be rebound after inspect; delete the proved-owned ID.
                        command = ("rm", "--force", "--volumes", target)
                    else:
                        command = ("volume", "rm", name)
                    if docker(*command, check=False, timeout=10).returncode != 0:
                        failed.append(name)
                except (subprocess.SubprocessError, ValueError, TypeError, KeyError):
                    failed.append(name)
            require(not failed, "Own smoke resources could not be removed: " + ",".join(failed))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("bundle", type=Path)
    parser.add_argument("--expected-manifest-sha256")
    parser.add_argument("--expected-id")
    parser.add_argument("--expected-database-id")
    parser.add_argument("--load", action="store_true", help="Explicitly load the verified archive; never pull")
    parser.add_argument("--smoke", action="store_true", help="Explicitly run network-none UI/core/fake-provider proof")
    args = parser.parse_args()
    manifest, digest = verify(args.bundle, args.expected_manifest_sha256, args.expected_id, args.expected_database_id)
    if args.load or args.smoke:
        require(args.expected_manifest_sha256 and args.expected_id and args.expected_database_id, "Load/smoke require separately trusted manifest hash and both image IDs")
        with tempfile.TemporaryDirectory(prefix="gateway-offline-verified-") as directory:
            private = Path(directory)
            snapshot(args.bundle, private, manifest)
            manifest, _ = verify(private, args.expected_manifest_sha256, args.expected_id, args.expected_database_id)
            local = {}
            for role, image, archive in (("gateway", manifest["image"], "images/gateway.tar"), ("database", manifest["database_image"], "images/postgres.tar")):
                assert_local_image(image, private / archive, allow_missing=args.load)
                if args.load:
                    docker("image", "load", "--input", str(private / archive), timeout=180)
                local[role] = assert_local_image(image, private / archive)
            if args.smoke:
                smoke(private, local["gateway"], local["database"], manifest["image"]["os"] + "/" + manifest["image"]["architecture"])
    print(json.dumps({"result": "PASS", "profile": manifest["profile"], "manifest_sha256": digest, "image_id": manifest["image"]["id"], "database_image_id": manifest["database_image"]["id"], "integrity": "checksums-not-signatures", "loaded": args.load, "smoke": "network-none-ui-core-synthetic-bundled-postgresql" if args.smoke else "not-requested"}, sort_keys=True))


def cancel_signal(_signum, _frame):
    raise KeyboardInterrupt


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, cancel_signal)
    try:
        main()
    except KeyboardInterrupt:
        print("Offline verification cancelled", file=sys.stderr)
        sys.exit(130)
    except (ValueError, TypeError, KeyError, RecursionError, OSError, subprocess.SubprocessError) as error:
        print("Offline verification FAIL: " + str(error), file=sys.stderr)
        sys.exit(1)
