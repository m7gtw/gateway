#!/usr/bin/env python3
"""Inspect a pinned reference image without leaving resources behind.

Development tooling only. Every declared image volume is mounted as
tmpfs, so Docker allocates no anonymous volume; the container has no network.
A receipt with the exact daemon, container and mounts is written before the
container can run, and cleanup removes only what that receipt names.

    python3 scripts/inspect-image.py --image IMAGE@sha256:... --out DIR \\
        [--extract /path/in/image ...] [--timeout-seconds N] [-- command ...]
    python3 scripts/inspect-image.py --recover DIR/receipt.json
"""

import argparse
import json
import re
import secrets
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_services import PINNED_IMAGE, FixtureError, LocalDocker  # noqa: E402

LABEL = "io.m7gtw.inspection"
CONTAINER_ID = re.compile(r"[a-f0-9]{64}")
RUN_ID = re.compile(r"[a-f0-9]{32}")
IMAGE_PATH = re.compile(r"/[A-Za-z0-9._/@+-]{0,511}")


def declared_volumes(raw):
    """Volumes the image declares (Config.Volumes); null means none."""
    value = json.loads(raw)
    if value is None:
        return []
    if not isinstance(value, dict) or not all(isinstance(k, str) and IMAGE_PATH.fullmatch(k) for k in value):
        raise FixtureError("unexpected image volume declaration")
    return sorted(value)


def volume_mounts(raw):
    """Named or anonymous volumes attached to the container; tmpfs is not one."""
    mounts = json.loads(raw) or []
    if not isinstance(mounts, list):
        raise FixtureError("unexpected container mounts")
    names = []
    for mount in mounts:
        if not isinstance(mount, dict):
            raise FixtureError("unexpected container mount")
        if mount.get("Type") == "volume":
            names.append(str(mount.get("Name", "")))
    return names


def write_receipt(path, receipt):
    tmp = path.with_suffix(".tmp")
    tmp.write_text(json.dumps(receipt, indent=2, sort_keys=True) + "\n")
    tmp.replace(path)


def cleanup(docker, receipt):
    """Remove exactly this run's container (found by its unique label) and the
    receipt's volumes, then prove absence. A container whose create call was
    interrupted before its ID was recorded is still found by the label."""
    if docker.context != receipt["docker_context"] or docker.daemon_id != receipt["daemon_id"]:
        raise FixtureError("receipt belongs to another Docker context or daemon; nothing removed")
    run = receipt.get("run_id", "")
    if not RUN_ID.fullmatch(run):
        raise FixtureError("invalid run id in receipt")
    labelled = ["ps", "-aq", "--no-trunc", "--filter", "label=" + LABEL + "=" + run]
    found = docker.call(labelled).split()
    recorded = receipt.get("container_id")
    if recorded and recorded not in found and recorded in docker.call(["ps", "-aq", "--no-trunc", "--filter", "id=" + recorded]).split():
        raise FixtureError("recorded container lacks this run's label; nothing removed")
    for container in found:
        if not CONTAINER_ID.fullmatch(container):
            raise FixtureError("unexpected container id")
        docker.call(["rm", "-f", "-v", container])
    if docker.call(labelled).split():
        raise FixtureError("container still present after removal")
    for volume in receipt.get("volumes", []):
        if volume in docker.call(["volume", "ls", "-q", "--filter", "name=^" + re.escape(volume) + "$"]).split():
            docker.call(["volume", "rm", volume])
        if volume in docker.call(["volume", "ls", "-q", "--filter", "name=^" + re.escape(volume) + "$"]).split():
            raise FixtureError("volume still present after removal")
    receipt["cleaned"] = True


def validate(args):
    if not PINNED_IMAGE.fullmatch(args.image):
        raise FixtureError("image must be pinned as name:version@sha256:digest")
    for path in args.extract:
        if not IMAGE_PATH.fullmatch(path) or ".." in path.split("/"):
            raise FixtureError("extract paths must be absolute image paths without ..")
    receipt_path = Path(args.out) / "receipt.json"
    if receipt_path.exists():
        try:
            previous = json.loads(receipt_path.read_text())
        except (OSError, ValueError):
            raise FixtureError("existing receipt is unreadable; inspect it before reusing this folder") from None
        if not isinstance(previous, dict):
            raise FixtureError("existing receipt is malformed; inspect it before reusing this folder")
        if not previous.get("cleaned"):
            raise FixtureError("existing receipt was not cleaned; run --recover on it first")
    return receipt_path


def inspect(args, docker_factory=LocalDocker):
    receipt_path = validate(args)
    out = receipt_path.parent
    out.mkdir(parents=True, exist_ok=True)
    docker = docker_factory(timeout=args.docker_timeout_seconds)
    # Never pull: an absent image is an error, not a download.
    volumes = declared_volumes(docker.call(["image", "inspect", "--format", "{{json .Config.Volumes}}", args.image]))
    run = secrets.token_hex(16)
    name = "m7gtw-inspect-" + run
    # Recorded before create: an interrupted create is still found by its label.
    receipt = {"run_id": run, "container_name": name, "docker_context": docker.context, "daemon_id": docker.daemon_id,
               "image": args.image, "declared_volumes": volumes, "container_id": None, "volumes": [], "cleaned": False}
    write_receipt(receipt_path, receipt)
    create = ["create", "--pull", "never", "--network", "none", "--name", name, "--label", LABEL + "=" + run]
    for volume in volumes:
        create += ["--tmpfs", volume]
    if args.command:
        create += ["--entrypoint", args.command[0], args.image, *args.command[1:]]
    else:
        create += [args.image]
    try:
        receipt["container_id"] = docker.call(create)
        if not CONTAINER_ID.fullmatch(receipt["container_id"]):
            raise FixtureError("unexpected container id")
        receipt["volumes"] = volume_mounts(docker.call(["inspect", "--format", "{{json .Mounts}}", receipt["container_id"]]))
        write_receipt(receipt_path, receipt)
        if receipt["volumes"]:
            raise FixtureError("container received volumes despite tmpfs; recorded for cleanup")
        if args.command:
            output = docker.call(["start", "--attach", receipt["container_id"]], timeout=args.timeout_seconds)
            (out / "command-output.txt").write_text(output + "\n")
        for path in args.extract:
            target = out / "extracted" / path.lstrip("/")
            target.parent.mkdir(parents=True, exist_ok=True)
            docker.call(["cp", receipt["container_id"] + ":" + path, str(target)])
    finally:
        cleanup(docker, receipt)
        if receipt["container_id"] is None:
            # create did not answer: the daemon may still finish it after this
            # lookup. Keep the receipt pending so --recover runs again later.
            receipt["cleaned"] = False
            receipt["create_outcome"] = "unknown; run --recover"
        write_receipt(receipt_path, receipt)
    print(json.dumps({"receipt": str(receipt_path), "declared_volumes": volumes, "cleaned": receipt["cleaned"]}))


def recover(path):
    receipt_path = Path(path)
    receipt = json.loads(receipt_path.read_text())
    docker = LocalDocker(context=receipt["docker_context"])
    cleanup(docker, receipt)
    write_receipt(receipt_path, receipt)
    print(json.dumps({"receipt": str(receipt_path), "cleaned": True}))


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--image")
    parser.add_argument("--out")
    parser.add_argument("--extract", action="append", default=[])
    parser.add_argument("--timeout-seconds", type=int, default=120)
    parser.add_argument("--docker-timeout-seconds", type=int, default=30)
    parser.add_argument("--recover")
    parser.add_argument("command", nargs="*")
    args = parser.parse_args(argv)
    try:
        if args.recover:
            recover(args.recover)
        elif args.image and args.out:
            inspect(args)
        else:
            parser.error("use --image and --out, or --recover")
    except FixtureError as error:
        print("inspect-image: " + str(error), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
