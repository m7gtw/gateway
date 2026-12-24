#!/usr/bin/env python3
"""Release helpers of the tag workflow. Standard library only.

  version --tag vX.Y.Z[-rc.N]
      Prints X.Y.Z[-rc.N], the tag's version. Anything but a release tag
      fails. Release candidates (-rc.N) stay private; the final vX.Y.Z goes
      public.

  next
      Prints the version release/next-version declares: the version the
      pull request's release build stamps into the binaries and the image
      (a tag publishes what that build made, so the version is known before
      the tag), and the one a tag on that commit must name; the chart is
      packaged with it as version and appVersion at the tag. Nothing else of
      the tree is bumped for a release. After a release, the next change
      that is to be released declares the next version.

  split ARCHIVE OUT_DIR
      Reads the multi-platform OCI archive written by `docker buildx build
      --output type=oci`, checks every blob against its digest, and writes one
      single-platform OCI archive per platform (linux-amd64.oci.tar, ...) that
      holds byte-identical blobs: the security replay scans exactly the
      manifests that are pushed. OUT_DIR/image.json records the index digest,
      each platform's manifest digest and each archive's SHA-256.

  platform ARCHIVE PLATFORM OUT_ARCHIVE
      Prepares the OCI and Docker archive views of one native build.

  combine SOURCE_DIR OUT_DIR
      Builds the release index from two scanned platform archives without
      changing their manifests or blobs, and writes its image.json record.

  verify ARCHIVE DIGEST [--record image.json]
      Fails unless the archive's single index has DIGEST, every blob matches
      its digest, and (with --record) the platform manifests are the scanned
      ones. Run on the archive right before the push.

  private --registry ghcr.io --repository OWNER/NAME
      Fails when an anonymous client can list the repository's tags (a public
      package) or when the answer proves nothing; a missing package (404) or a
      refusal (401/403) passes. Run before and after the push.
"""
import argparse
import hashlib
import io
import json
import os
from pathlib import Path
import re
import sys
import tarfile
import urllib.error
import urllib.parse
import urllib.request

ROOT = Path(__file__).resolve().parent.parent
# A final release (v1.2.3) or a release candidate (v1.2.3-rc.4). Numbers
# have no leading zero (SemVer); no other pre-release label and no build
# metadata (+...) is a release name here.
CORE = r"(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)"
TAG = re.compile(r"^v(" + CORE + r"(?:-rc\.[1-9][0-9]*)?)$")
DIGEST = re.compile(r"^sha256:[0-9a-f]{64}$")
INDEX = "application/vnd.oci.image.index.v1+json"
MANIFEST = "application/vnd.oci.image.manifest.v1+json"
PLATFORMS = ("linux/amd64", "linux/arm64")
MAX_BLOB = 1 << 30


class ReleaseError(Exception):
    pass


def version(tag):
    if "+" in (tag or ""):
        raise ReleaseError("build metadata (+...) is not part of a release tag")
    match = TAG.fullmatch(tag or "")
    if not match:
        raise ReleaseError("the tag must be v<major>.<minor>.<patch> or v<major>.<minor>.<patch>-rc.<n>")
    return match[1]


NEXT_VERSION = "release/next-version"


def next_version(root=ROOT):
    """The version release/next-version declares, as a tag would state it."""
    text = (Path(root) / NEXT_VERSION).read_text(encoding="utf-8")
    if text.count("\n") != 1 or not text.endswith("\n"):
        raise ReleaseError(f"{NEXT_VERSION} must hold one line: the version, such as 1.2.3")
    return version("v" + text.strip("\n"))


def line(tag):
    """The release line branch a version may also be tagged on:
    release/<major>.<minor>. Today every version is tagged on main; a line
    is opened only when a version needs fixes after main moved on."""
    match = TAG.fullmatch(tag or "")
    if not match:
        raise ReleaseError("the tag must be v<major>.<minor>.<patch> or v<major>.<minor>.<patch>-rc.<n>")
    major, minor, _ = match[1].split("-")[0].split(".")
    return f"release/{major}.{minor}"


def read_layout(archive):
    blobs, files = {}, {}
    with tarfile.open(archive) as tar:
        for member in tar:
            if member.isdir():
                continue
            if not member.isfile() or member.size > MAX_BLOB:
                raise ReleaseError(f"unexpected archive member {member.name}")
            name = member.name.removeprefix("./")
            data = tar.extractfile(member).read()
            if name.startswith("blobs/sha256/"):
                digest = "sha256:" + name.rsplit("/", 1)[1]
                if "sha256:" + hashlib.sha256(data).hexdigest() != digest:
                    raise ReleaseError(f"blob {digest} does not match its content")
                blobs[digest] = data
            else:
                files[name] = data
    if "oci-layout" not in files or "index.json" not in files:
        raise ReleaseError("not an OCI image layout archive")
    return files, blobs


def descriptor_blob(blobs, descriptor):
    digest = descriptor.get("digest", "")
    if not DIGEST.fullmatch(digest) or digest not in blobs or len(blobs[digest]) != descriptor.get("size"):
        raise ReleaseError(f"descriptor {digest or '?'} has no matching blob")
    return blobs[digest]


def write_layout(path, files, blobs):
    members = list(files.items())
    members.extend(("blobs/sha256/" + digest.removeprefix("sha256:"), data)
                   for digest, data in sorted(blobs.items()))
    with tarfile.open(path, "w", format=tarfile.PAX_FORMAT) as tar:
        for name, data in members:
            info = tarfile.TarInfo(name)
            info.size, info.mode, info.mtime = len(data), 0o644, 0
            tar.addfile(info, io.BytesIO(data))


def index_bytes(descriptors, annotations=None):
    body = {"schemaVersion": 2, "mediaType": INDEX, "manifests": descriptors}
    if annotations:
        body["annotations"] = annotations
    return json.dumps(body, separators=(",", ":")).encode()


def platform_archive(path, files, blobs, descriptor):
    manifest = json.loads(descriptor_blob(blobs, descriptor))
    needed = [descriptor, manifest["config"], *manifest["layers"]]
    for item in needed:
        descriptor_blob(blobs, item)
    # Trivy's --input needs the Docker archive view of the same blobs.
    docker_manifest = [{
        "Config": "blobs/sha256/" + manifest["config"]["digest"].removeprefix("sha256:"),
        "RepoTags": None,
        "Layers": ["blobs/sha256/" + layer["digest"].removeprefix("sha256:") for layer in manifest["layers"]],
    }]
    write_layout(path, {"oci-layout": files["oci-layout"],
                        "index.json": index_bytes([{k: descriptor[k] for k in ("mediaType", "digest", "size", "platform")}]),
                        "manifest.json": json.dumps(docker_manifest, separators=(",", ":")).encode()},
                 {item["digest"]: blobs[item["digest"]] for item in needed})
    return hashlib.sha256(path.read_bytes()).hexdigest()


def native_descriptor(files, blobs, platform):
    entries = json.loads(files["index.json"])["manifests"]
    if len(entries) == 1 and entries[0]["mediaType"] == INDEX:
        entries = json.loads(descriptor_blob(blobs, entries[0]))["manifests"]
    if len(entries) != 1 or entries[0]["mediaType"] != MANIFEST:
        raise ReleaseError(f"expected exactly one native manifest for {platform}")
    entry = entries[0]
    manifest = json.loads(descriptor_blob(blobs, entry))
    config = json.loads(descriptor_blob(blobs, manifest["config"]))
    if f'{config["os"]}/{config["architecture"]}' != platform:
        raise ReleaseError(f"image config is not for {platform}")
    os_name, arch = platform.split("/")
    declared = entry.get("platform", {})
    if declared and (declared.get("os"), declared.get("architecture")) != (os_name, arch):
        raise ReleaseError(f"image descriptor is not for {platform}")
    return {**entry, "platform": {**declared, "os": os_name, "architecture": arch}}


def combine(source, out):
    """Assemble the native legs without rebuilding or changing their digests."""
    entries, all_blobs, platforms = [], {}, {}
    for platform in PLATFORMS:
        path = source / (platform.replace("/", "-") + ".oci.tar")
        files, blobs = read_layout(path)
        entry = native_descriptor(files, blobs, platform)
        entries.append({k: entry[k] for k in ("mediaType", "digest", "size", "platform")})
        all_blobs.update(blobs)
        platforms[platform] = {"manifest_digest": entry["digest"], "archive": path.name,
                               "archive_sha256": hashlib.sha256(path.read_bytes()).hexdigest()}
    # The registry links a new package to its repository from the index's
    # source annotation (each platform image carries the same label).
    source_url = os.environ.get("SOURCE_URL", "")
    index = index_bytes(entries, {"org.opencontainers.image.source": source_url} if source_url else None)
    digest = "sha256:" + hashlib.sha256(index).hexdigest()
    all_blobs[digest] = index
    out.mkdir(parents=True, exist_ok=True)
    archive = out / "image.oci.tar"
    write_layout(archive, {"oci-layout": files["oci-layout"], "index.json": index_bytes([
        {"mediaType": INDEX, "digest": digest, "size": len(index)}])}, all_blobs)
    record = {"index_digest": digest, "archive_sha256": hashlib.sha256(archive.read_bytes()).hexdigest(),
              "platforms": platforms}
    verify(archive, digest, record)
    (out / "image.json").write_text(json.dumps(record, indent=2, sort_keys=True) + "\n", encoding="utf-8")


def split(archive, out):
    files, blobs = read_layout(archive)
    top = json.loads(files["index.json"])
    if len(top.get("manifests", [])) != 1 or top["manifests"][0].get("mediaType") != INDEX:
        raise ReleaseError("the archive must hold exactly one image index (a multi-platform build)")
    index_descriptor = top["manifests"][0]
    index = json.loads(descriptor_blob(blobs, index_descriptor))
    by_platform = {}
    for descriptor in index.get("manifests", []):
        platform = descriptor.get("platform", {})
        key = f"{platform.get('os')}/{platform.get('architecture')}"
        if descriptor.get("mediaType") != MANIFEST or key in by_platform:
            raise ReleaseError(f"unexpected index entry for {key}; build with --provenance=false --sbom=false")
        by_platform[key] = descriptor
    if set(by_platform) != set(PLATFORMS):
        raise ReleaseError("the index must hold exactly " + ", ".join(PLATFORMS) + "; it holds " + ", ".join(sorted(by_platform)))
    out.mkdir(parents=True, exist_ok=True)
    record = {"index_digest": index_descriptor["digest"],
              "archive_sha256": hashlib.sha256(Path(archive).read_bytes()).hexdigest(), "platforms": {}}
    for key in PLATFORMS:
        path = out / (key.replace("/", "-") + ".oci.tar")
        record["platforms"][key] = {"manifest_digest": by_platform[key]["digest"], "archive": path.name,
                                    "archive_sha256": platform_archive(path, files, blobs, by_platform[key])}
    (out / "image.json").write_text(json.dumps(record, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    return record


def verify(archive, digest, record=None):
    """The archive's single index has this digest and every blob is intact.

    The publish job calls it on the archive it is about to push, so a
    changed artifact never reaches the registry, not even for a moment."""
    files, blobs = read_layout(archive)
    top = json.loads(files["index.json"])
    entries = top.get("manifests", [])
    if len(entries) != 1 or entries[0].get("mediaType") != INDEX or entries[0].get("digest") != digest:
        raise ReleaseError(f"the archive's index is not {digest}")
    index = json.loads(descriptor_blob(blobs, entries[0]))
    pushed = {f"{d.get('platform', {}).get('os')}/{d.get('platform', {}).get('architecture')}": d["digest"]
              for d in index.get("manifests", [])}
    for descriptor in index.get("manifests", []):
        manifest = json.loads(descriptor_blob(blobs, descriptor))
        for item in [manifest["config"], *manifest["layers"]]:
            descriptor_blob(blobs, item)
    if record is not None:
        scanned = {p: v["manifest_digest"] for p, v in record["platforms"].items()}
        if record["index_digest"] != digest or pushed != scanned:
            raise ReleaseError("the archive's platform manifests differ from the scanned ones")
    return pushed


def anonymous_status(registry, repository, opener=urllib.request.urlopen):
    """HTTP status of an anonymous tag listing: 200 means anyone can pull."""
    token = None
    query = urllib.parse.urlencode({"scope": f"repository:{repository}:pull", "service": registry})
    try:
        with opener(f"https://{registry}/token?{query}", timeout=30) as response:  # nosec B310 -- fixed https registry
            token = json.loads(response.read(1 << 16)).get("token")
    except urllib.error.HTTPError:
        token = None
    request = urllib.request.Request(f"https://{registry}/v2/{repository}/tags/list")
    if token:
        request.add_header("Authorization", "Bearer " + token)
    try:
        with opener(request, timeout=30) as response:  # nosec B310 -- fixed https registry
            return response.status
    except urllib.error.HTTPError as error:
        return error.code


def private(registry, repository, opener=urllib.request.urlopen):
    if (not re.fullmatch(r"[a-z0-9.-]+", registry) or not re.fullmatch(r"[a-z0-9._-]+/[a-z0-9._/-]+", repository)
            or any(part in ("", ".", "..") for part in repository.split("/"))):
        raise ReleaseError("invalid registry or repository name")
    status = anonymous_status(registry, repository, opener)
    if status == 200:
        raise ReleaseError(f"{registry}/{repository} can be listed without credentials: the package is public")
    if status not in (401, 403, 404):
        raise ReleaseError(f"unexpected anonymous status {status}; privacy not proven")
    return status


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = parser.add_subparsers(dest="command", required=True)
    v = sub.add_parser("version")
    v.add_argument("--tag", required=True)
    sub.add_parser("next", help="the version release/next-version declares")
    ln = sub.add_parser("line", help="the release/<major>.<minor> branch of a tag")
    ln.add_argument("--tag", required=True)
    s = sub.add_parser("split")
    s.add_argument("archive", type=Path)
    s.add_argument("out", type=Path)
    n = sub.add_parser("platform", help="prepare one native build for the release scanner")
    n.add_argument("archive", type=Path)
    n.add_argument("platform", choices=PLATFORMS)
    n.add_argument("out", type=Path)
    m = sub.add_parser("combine", help="assemble an OCI index from both scanned native archives")
    m.add_argument("source", type=Path)
    m.add_argument("out", type=Path)
    p = sub.add_parser("private", help="fail unless an anonymous client is refused")
    p.add_argument("--registry", required=True)
    p.add_argument("--repository", required=True)
    c = sub.add_parser("verify", help="the archive holds exactly the scanned index, intact")
    c.add_argument("archive", type=Path)
    c.add_argument("digest")
    c.add_argument("--record", type=Path, help="image.json of the split, whose platform digests must match")
    args = parser.parse_args(argv)
    try:
        if args.command == "version":
            print(version(args.tag))
        elif args.command == "next":
            print(next_version())
        elif args.command == "line":
            print(line(args.tag))
        elif args.command == "verify":
            record = json.loads(args.record.read_text(encoding="utf-8")) if args.record else None
            platforms = verify(args.archive, args.digest, record)
            print(f"{args.digest}: intact, " + ", ".join(sorted(platforms)))
        elif args.command == "private":
            status = private(args.registry, args.repository)
            print(f"{args.registry}/{args.repository}: anonymous access refused ({status})")
        elif args.command == "platform":
            files, blobs = read_layout(args.archive)
            platform_archive(args.out, files, blobs, native_descriptor(files, blobs, args.platform))
        elif args.command == "combine":
            combine(args.source, args.out)
        else:
            print(json.dumps(split(args.archive, args.out), indent=2, sort_keys=True))
    except (ReleaseError, OSError, ValueError, KeyError, TypeError, tarfile.TarError) as error:
        print(f"release-image: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
