#!/usr/bin/env python3
"""Release helpers of the tag workflow. Standard library only.

  version --tag vX.Y.Z[-rc.N]
      Prints X.Y.Z[-rc.N] when the tag names exactly the version this tree
      declares: deploy/npx/package.json "version" (what the binary and the
      image report) and the Helm chart's version and appVersion (the image
      tag the chart deploys). Anything else fails, so a tag cannot publish an
      image under a version the repository does not state. Release
      candidates (-rc.N) stay private; the final vX.Y.Z goes public.

  split ARCHIVE OUT_DIR
      Reads the multi-platform OCI archive written by `docker buildx build
      --output type=oci`, checks every blob against its digest, and writes one
      single-platform OCI archive per platform (linux-amd64.oci.tar, ...) that
      holds byte-identical blobs: the security replay scans exactly the
      manifests that are pushed. OUT_DIR/image.json records the index digest,
      each platform's manifest digest and each archive's SHA-256.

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


def declared_versions(root):
    """The version the tree declares, in each place that names it."""
    package = json.loads((root / "deploy/npx/package.json").read_text(encoding="utf-8"))["version"]
    chart = (root / "deploy/helm/gateway/Chart.yaml").read_text(encoding="utf-8")
    field = lambda name: (lambda m: m.group(1) if m else None)(
        re.search(r"(?m)^" + name + r":\s*[\"']?([^\s\"']+)", chart))
    return {"deploy/npx/package.json version": package,
            "deploy/helm/gateway/Chart.yaml version": field("version"),
            "deploy/helm/gateway/Chart.yaml appVersion": field("appVersion")}


def version(tag, root=ROOT):
    if "+" in (tag or ""):
        raise ReleaseError("build metadata (+...) is not part of a release tag")
    match = TAG.fullmatch(tag or "")
    if not match:
        raise ReleaseError("the tag must be v<major>.<minor>.<patch> or v<major>.<minor>.<patch>-rc.<n>")
    for where, declared in declared_versions(root).items():
        if declared != match[1]:
            raise ReleaseError(f"{where} is {declared}, the tag says {match[1]}")
    return match[1]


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


def platform_archive(path, files, blobs, descriptor):
    manifest = json.loads(descriptor_blob(blobs, descriptor))
    needed = [descriptor, manifest["config"], *manifest["layers"]]
    for item in needed:
        descriptor_blob(blobs, item)
    index = {"schemaVersion": 2, "mediaType": INDEX,
             "manifests": [{k: descriptor[k] for k in ("mediaType", "digest", "size", "platform")}]}
    with tarfile.open(path, "w", format=tarfile.PAX_FORMAT) as tar:
        def add(name, data):
            info = tarfile.TarInfo(name)
            info.size, info.mode, info.mtime = len(data), 0o644, 0
            tar.addfile(info, io.BytesIO(data))
        add("oci-layout", files["oci-layout"])
        add("index.json", json.dumps(index, separators=(",", ":")).encode())
        # Trivy's --input reads a tar only as a Docker archive, so the same
        # blobs are also described by a manifest.json, as `docker save`
        # writes next to the OCI layout.
        add("manifest.json", json.dumps([{
            "Config": "blobs/sha256/" + manifest["config"]["digest"].removeprefix("sha256:"),
            "RepoTags": None,
            "Layers": ["blobs/sha256/" + layer["digest"].removeprefix("sha256:") for layer in manifest["layers"]],
        }], separators=(",", ":")).encode())
        for digest in sorted({item["digest"] for item in needed}):
            add("blobs/sha256/" + digest.removeprefix("sha256:"), blobs[digest])
    return hashlib.sha256(path.read_bytes()).hexdigest()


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
    ln = sub.add_parser("line", help="the release/<major>.<minor> branch of a tag")
    ln.add_argument("--tag", required=True)
    s = sub.add_parser("split")
    s.add_argument("archive", type=Path)
    s.add_argument("out", type=Path)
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
        elif args.command == "line":
            print(line(args.tag))
        elif args.command == "verify":
            record = json.loads(args.record.read_text(encoding="utf-8")) if args.record else None
            platforms = verify(args.archive, args.digest, record)
            print(f"{args.digest}: intact, " + ", ".join(sorted(platforms)))
        elif args.command == "private":
            status = private(args.registry, args.repository)
            print(f"{args.registry}/{args.repository}: anonymous access refused ({status})")
        else:
            print(json.dumps(split(args.archive, args.out), indent=2, sort_keys=True))
    except (ReleaseError, OSError, ValueError, KeyError, TypeError, tarfile.TarError) as error:
        print(f"release-image: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
