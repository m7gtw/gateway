"""Complete identity check for the fixed public Trivy checks artifact."""

import gzip
import hashlib
import io
from pathlib import Path
import re
import tarfile

from security_bundle import BundleError, digest_file, inventory, relative, strict_json

BASE = "https://mirror.gcr.io/v2/aquasec/trivy-checks"
REPOSITORY = "mirror.gcr.io/aquasec/trivy-checks"
MANIFEST_TYPE = "application/vnd.oci.image.manifest.v1+json"
CONFIG_TYPE = "application/vnd.cncf.openpolicyagent.config.v1+json"
LAYER_TYPE = "application/vnd.cncf.openpolicyagent.layer.v1.tar+gzip"
MAX_COMPRESSED = 16 * 1024**2
MAX_EXPANDED = 16 * 1024**2


def resolve(work, download, cancellation):
    manifest_path = work / "checks-manifest.json"
    download(BASE + "/manifests/2", manifest_path, 1024**2,
             ["Accept: " + MANIFEST_TYPE])
    manifest = strict_json(manifest_path.read_bytes())
    if (not isinstance(manifest, dict) or type(manifest.get("schemaVersion")) is not int
            or manifest["schemaVersion"] != 2 or manifest.get("mediaType") != MANIFEST_TYPE
            or manifest.get("artifactType") != CONFIG_TYPE
            or not isinstance(manifest.get("layers"), list) or len(manifest["layers"]) != 1):
        raise BundleError("unsupported checks OCI manifest")
    layer = manifest["layers"][0]
    if (not isinstance(layer, dict) or layer.get("mediaType") != LAYER_TYPE
            or layer.get("annotations", {}).get("org.opencontainers.image.title") != "bundle.tar.gz"
            or not isinstance(layer.get("digest"), str) or not re.fullmatch(r"sha256:[0-9a-f]{64}", layer["digest"])
            or type(layer.get("size")) is not int or not 0 < layer["size"] <= MAX_COMPRESSED):
        raise BundleError("unsupported checks OCI layer")
    blob_path = work / "checks-layer.gz"
    download(BASE + "/blobs/" + layer["digest"], blob_path, MAX_COMPRESSED, [])
    expected = {"sha256": layer["digest"][7:], "bytes": layer["size"]}
    if digest_file(blob_path, cancellation=cancellation) != expected:
        raise BundleError("checks OCI layer integrity mismatch")
    with gzip.open(blob_path, "rb") as stream:
        expanded = stream.read(MAX_EXPANDED + 1)
    if len(expanded) > MAX_EXPANDED:
        raise BundleError("checks OCI expansion limit exceeded")
    members, total = {}, 0
    with tarfile.open(fileobj=io.BytesIO(expanded), mode="r:") as archive:
        for member in archive:
            cancellation.check()
            relative(member.name)
            if (not member.isfile() or member.name in members or len(members) >= 100000
                    or not 0 <= member.size <= MAX_EXPANDED):
                raise BundleError("unsupported checks archive member")
            total += member.size
            if total > MAX_EXPANDED:
                raise BundleError("checks OCI payload limit exceeded")
            with archive.extractfile(member) as content:
                data = content.read(MAX_EXPANDED + 1)
            if len(data) != member.size:
                raise BundleError("truncated checks archive")
            members[member.name] = {"sha256": hashlib.sha256(data).hexdigest(), "bytes": len(data)}
    if not members:
        raise BundleError("empty checks OCI artifact")
    manifest_digest = "sha256:" + digest_file(manifest_path, cancellation=cancellation)["sha256"]
    return {"manifest_digest": manifest_digest, "layer": expected, "members": members,
            "repository": REPOSITORY, "requested_tag": "2"}


def match_cache(cache, artifact, cancellation):
    metadata = strict_json((cache / "policy/metadata.json").read_bytes())
    if metadata.get("Digest") != artifact["manifest_digest"]:
        raise BundleError("checks cache manifest does not match publisher")
    if inventory(cache / "policy/content", cancellation) != artifact["members"]:
        raise BundleError("checks cache content does not match complete publisher artifact")
    return {"manifest_digest": artifact["manifest_digest"], "layer": artifact["layer"],
            "file_count": len(artifact["members"]), "repository": REPOSITORY, "requested_tag": "2"}
