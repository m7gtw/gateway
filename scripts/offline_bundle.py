"""Strict, non-extracting integrity checks for offline-runtime-bundle/v2."""

from contextlib import contextmanager
import gzip
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import stat
import tarfile
import tempfile

# v2: PostgreSQL is mandatory, so the bundle carries its image beside the gateway.
PROFILE = "offline-runtime-bundle/v2"
BOOTSTRAP_CONFIG_SHA256 = "9f134ed27e8c06aec7747261866461634d90a982003bf870589b6e2e7a2ce2b8"
IMAGE_LIMIT = 2 * 1024**3
IMAGES = ("images/gateway.tar", "images/postgres.tar")
FILES = frozenset({"images/gateway.tar", "images/postgres.tar", "charts/gateway.tgz", "config/gateway.yaml", "config/edition-defaults.json", "config/defaults.yaml", "deploy/values.offline.json", "deploy/kubernetes.yaml", "deploy/compose.json", "api/openapi.yaml", "docs/offline-bundle.md", "bin/offline-probe", "source/offline_probe.go", "verify-offline-bundle.py", "offline_bundle.py"})
SHA = re.compile(r"^[a-f0-9]{64}$")
IMAGE_ID = re.compile(r"^sha256:[a-f0-9]{64}$")
TAG = re.compile(r"^[a-zA-Z0-9][a-zA-Z0-9._/:\-]*:[a-zA-Z0-9_][a-zA-Z0-9_.\-]*$")


def require(condition, message):
    if not condition:
        raise ValueError(message)


def safe_name(name):
    require(isinstance(name, str) and 0 < len(name) <= 256, "invalid artifact path")
    require(not any(c in name for c in ("\\", ":", "\x00")), "nonportable artifact path")
    path = PurePosixPath(name)
    require(not path.is_absolute() and all(p not in (".", "..", "") for p in name.split("/")), "unsafe artifact path")
    require(str(path) == name, "noncanonical artifact path")
    return name


def strict_json(raw):
    def unique(pairs):
        result = {}
        for key, value in pairs:
            require(key not in result, "duplicate JSON key")
            result[key] = value
        return result
    return json.loads(raw, object_pairs_hook=unique, parse_constant=lambda _: (_ for _ in ()).throw(ValueError("invalid JSON number")))


@contextmanager
def regular_file(path):
    fd=os.open(path,os.O_RDONLY|os.O_NOFOLLOW|os.O_NONBLOCK)
    try:
        require(stat.S_ISREG(os.fstat(fd).st_mode),"non-regular input file")
        stream=os.fdopen(fd,"rb")
    except BaseException:
        os.close(fd)
        raise
    with stream:
        yield stream


def bounded_bytes(path,limit):
    with regular_file(path) as source:
        require(os.fstat(source.fileno()).st_size<=limit,"input file too large")
        raw=source.read(limit+1)
    require(len(raw)<=limit,"input file grew beyond limit")
    return raw


@contextmanager
def tar_open(path):
    with regular_file(path) as source:
        with tarfile.open(fileobj=source,mode="r:" if str(path).endswith(".tar") else "r:gz") as archive:
            yield archive


def private_copy(source,target,manifest,manifest_raw):
    for name in sorted(FILES):
        destination=target/name
        destination.parent.mkdir(parents=True,exist_ok=True)
        with regular_file(source/name) as input_file,destination.open("xb") as output:
            info=os.fstat(input_file.fileno())
            expected=manifest["files"][name]["size"]
            require(info.st_size==expected,"bundle changed during private copy")
            remaining=expected+1
            while remaining:
                block=input_file.read(min(1024*1024,remaining))
                if not block: break
                output.write(block)
                remaining-=len(block)
            require(remaining>0,"bundle grew during private copy")
        require(destination.stat().st_size==expected and sha256(destination,expected)==manifest["files"][name]["sha256"],"private copy digest mismatch")
    (target/"manifest.json").write_bytes(manifest_raw)


def sha256(path, limit=IMAGE_LIMIT):
    digest = hashlib.sha256()
    with regular_file(path) as source:
        info=os.fstat(source.fileno())
        require(stat.S_ISREG(info.st_mode) and info.st_size<=limit,"hash input bounds/type")
        remaining=limit+1
        while remaining:
            block=source.read(min(1024*1024,remaining))
            if not block: break
            remaining-=len(block)
            digest.update(block)
        require(remaining>0,"hash input grew beyond limit")
    return digest.hexdigest()


def small_json(path, limit=1024*1024):
    return strict_json(bounded_bytes(path,limit))


def preflight_tar(path, max_bytes, max_members):
    # tarfile consumes extended headers internally before yielding a member.
    # This profile rejects them at the physical 512-byte header boundary.
    count, total = 0, 0
    with regular_file(path) as raw, (raw if str(path).endswith(".tar") else gzip.GzipFile(fileobj=raw)) as source:
        while True:
            block=source.read(512)
            require(len(block)==512,"truncated tar header")
            if block==bytes(512):
                tail=source.read(16385)
                require(len(tail)<=16384 and not tail.strip(b"\0"),"unexpected tar trailer")
                return
            count+=1
            require(count<=max_members,"physical tar member limit exceeded")
            require(block[156:157] in (b"0",b"\0",b"5"),"extended/link/sparse tar headers are unsupported")
            info=tarfile.TarInfo.frombuf(block,"utf-8","strict")
            require(info.size>=0,"negative tar member size")
            total+=info.size
            require(total<=max_bytes,"physical tar expansion limit exceeded")
            remaining=((info.size+511)//512)*512
            while remaining:
                part=source.read(min(1024*1024,remaining))
                require(part,"truncated tar member")
                remaining-=len(part)


def tar_inventory(path, max_bytes, max_members=4096):
    """Check names/types/count/declared expansion before callers read selected files."""
    preflight_tar(path,max_bytes,max_members)
    members, total = {}, 0
    with tar_open(path) as archive:
        for index, member in enumerate(archive):
            require(index < max_members, "archive member limit exceeded")
            name = member.name.rstrip("/") if member.isdir() else member.name
            safe_name(name)
            require(name not in members, "duplicate archive path")
            require(member.isfile() or member.isdir(), "archive links/devices are forbidden")
            require(not member.linkname and not any("link" in key.lower() for key in member.pax_headers), "archive link metadata is forbidden")
            require(member.size >= 0, "negative archive size")
            total += member.size
            require(total <= max_bytes, "archive expansion limit exceeded")
            for parent in PurePosixPath(name).parents:
                if str(parent) != "." and str(parent) in members:
                    require(members[str(parent)].isdir(), "archive file/directory collision")
            if member.isfile():
                require(not any(existing.startswith(name + "/") for existing in members), "archive directory/file collision")
            members[name] = member
    return members


def archive_read(path, member, limit):
    require(member.isfile() and member.size <= limit, "archive metadata bounds exceeded")
    with tar_open(path) as archive:
        stream = archive.extractfile(member)
        require(stream is not None, "missing archive content")
        raw = stream.read(limit + 1)
    require(len(raw) == member.size and len(raw) <= limit, "truncated/oversized archive metadata")
    return raw


def verify_image(path, image):
    members = tar_inventory(path, IMAGE_LIMIT)
    require("manifest.json" in members, "Docker-save manifest missing")
    manifest = strict_json(archive_read(path, members["manifest.json"], 1024*1024))
    require(isinstance(manifest, list) and len(manifest) == 1, "image archive must contain exactly one image")
    record = manifest[0]
    require(isinstance(record, dict) and set(record) <= {"Config", "RepoTags", "Layers", "LayerSources"}, "unsupported Docker-save image record")
    require(record.get("RepoTags") == [image["reference"]], "image archive includes unapproved tags")
    config_path = safe_name(record.get("Config"))
    require(config_path in members, "image config missing")
    raw = archive_read(path, members[config_path], 1024*1024)
    require("sha256:" + hashlib.sha256(raw).hexdigest() == image["id"], "image config ID differs from approved image")
    config = strict_json(raw)
    require(config.get("os") == image["os"] and config.get("architecture") == image["architecture"], "image platform differs from manifest")
    layers = record.get("Layers")
    require(isinstance(layers, list) and 0 < len(layers) <= 128 and len(set(layers)) == len(layers), "invalid image layers")
    for name in layers:
        require(safe_name(name) in members and members[name].isfile(), "image layer missing")
    sources=record.get("LayerSources",{})
    require(isinstance(sources,dict) and len(sources)<=len(layers),"invalid Docker layer sources")
    for digest,source in sources.items():
        require(isinstance(digest,str) and IMAGE_ID.fullmatch(digest) and isinstance(source,dict) and set(source)=={"mediaType","size","digest"},"unsupported Docker layer source metadata")
        name="blobs/sha256/"+digest[7:]
        require(name in layers and source["digest"]==digest and type(source["size"])is int and source["size"]==members[name].size and source["mediaType"]=="application/vnd.oci.image.layer.v1.tar","Docker layer source differs")
    allowed = {"manifest.json", config_path, *layers}
    if "index.json" in members or "oci-layout" in members:
        require("index.json" in members and "oci-layout" in members,"partial OCI metadata")
        layout = strict_json(archive_read(path,members["oci-layout"],4096))
        require(layout == {"imageLayoutVersion":"1.0.0"},"unsupported OCI layout")
        index = strict_json(archive_read(path,members["index.json"],1024*1024))
        manifests=index.get("manifests",[]) if isinstance(index,dict) else []
        require(isinstance(index,dict) and index.get("schemaVersion")==2 and isinstance(manifests,list) and len(manifests) in (1,2),"OCI index includes extra images")
        # Official images also export one build attestation (SBOM/provenance)
        # bound to the image manifest. It is never runnable: exactly one is
        # allowed, its subject must be this image, and its blobs are verified.
        attestations=[m for m in manifests if isinstance(m,dict) and "io.containerd.manifest.subject" in (m.get("annotations") or {})]
        images=[m for m in manifests if m not in attestations]
        require(len(images)==1 and len(attestations)==len(manifests)-1,"OCI index includes extra images")
        descriptor=images[0]
        require(descriptor.get("mediaType") in ("application/vnd.oci.image.manifest.v1+json","application/vnd.docker.distribution.manifest.v2+json"),"unsupported OCI image descriptor type")
        if "platform" in descriptor:
            platform=descriptor["platform"]
            require(isinstance(platform,dict) and set(platform)<={"os","architecture","variant"} and platform.get("os")==image["os"] and platform.get("architecture")==image["architecture"],"OCI platform differs")
        descriptor_path=verify_descriptor(path,members,descriptor,1024*1024)
        annotations=descriptor.get("annotations",{})
        canonical=image["reference"] if "/" in image["reference"] else "docker.io/library/"+image["reference"]
        # Official images carry descriptive OCI/registry annotations; they are
        # metadata only. The two that name the image are checked below.
        require(isinstance(annotations,dict) and len(annotations)<=32 and all(isinstance(k,str) and isinstance(v,str) and len(v)<=1024 and (k in ("io.containerd.image.name","org.opencontainers.image.ref.name") or k.startswith(("org.opencontainers.image.","com.docker.official-images.","containerd.io/distribution.source."))) for k,v in annotations.items()),"unsupported OCI image annotations")
        require(annotations.get("io.containerd.image.name",canonical) in (image["reference"],canonical) and annotations.get("org.opencontainers.image.ref.name",image["reference"].rsplit(":",1)[1])==image["reference"].rsplit(":",1)[1],"OCI image tag differs")
        oci = strict_json(archive_read(path,members[descriptor_path],1024*1024))
        require(isinstance(oci,dict) and oci.get("schemaVersion")==2 and "subject" not in oci,"unsupported OCI manifest")
        require(oci.get("mediaType")==descriptor["mediaType"],"OCI manifest type differs")
        require(oci.get("config",{}).get("digest")==image["id"] and oci["config"].get("mediaType") in ("application/vnd.oci.image.config.v1+json","application/vnd.docker.container.image.v1+json"),"OCI config differs from approved image")
        config_blob=verify_descriptor(path,members,oci["config"],1024*1024)
        for attestation in attestations:
            require(set(attestation)=={"mediaType","digest","size","annotations"} and attestation["mediaType"]=="application/vnd.oci.image.manifest.v1+json" and attestation["annotations"]=={"io.containerd.manifest.subject":descriptor["digest"]},"unsupported OCI attestation descriptor")
            attestation_path=verify_descriptor(path,members,attestation,1024*1024)
            statement=strict_json(archive_read(path,members[attestation_path],1024*1024))
            require(isinstance(statement,dict) and statement.get("schemaVersion")==2 and statement.get("mediaType")==attestation["mediaType"] and set(statement)<={"schemaVersion","mediaType","config","layers","annotations"},"unsupported OCI attestation manifest")
            require(isinstance(statement.get("config"),dict) and statement["config"].get("mediaType")=="application/vnd.oci.image.config.v1+json","unsupported OCI attestation config")
            allowed.update({attestation_path,verify_descriptor(path,members,statement["config"],1024*1024)})
            parts=statement.get("layers")
            require(isinstance(parts,list) and 0<len(parts)<=8,"OCI attestation layer count invalid")
            for part in parts:
                require(isinstance(part,dict) and part.get("mediaType")=="application/vnd.in-toto+json","only in-toto attestation statements are allowed")
                allowed.add(verify_descriptor(path,members,part,32*1024*1024))
        oci_layers=oci.get("layers")
        require(isinstance(oci_layers,list) and 0<len(oci_layers)<=128,"OCI layer count invalid")
        allowed.update({"index.json","oci-layout",descriptor_path,config_blob})
        for layer in oci_layers:
            require(layer.get("mediaType") in ("application/vnd.oci.image.layer.v1.tar","application/vnd.oci.image.layer.v1.tar+gzip","application/vnd.docker.image.rootfs.diff.tar.gzip"),"unsupported OCI layer type")
            allowed.add(verify_descriptor(path,members,layer,IMAGE_LIMIT))
    if "repositories" in members:
        allowed.add("repositories")
        repository, tag = image["reference"].rsplit(":", 1)
        mapping = strict_json(archive_read(path, members["repositories"], 1024*1024))
        require(isinstance(mapping, dict) and set(mapping) == {repository} and set(mapping[repository]) == {tag}, "legacy archive contains unapproved tags")
    legacy = []
    for name,member in members.items():
        if member.isfile() and name not in allowed:
            require(re.fullmatch(r"blobs/sha256/[a-f0-9]{64}",name) and member.size<=65536,"unreferenced image archive artifact")
            raw=archive_read(path,member,65536)
            require(hashlib.sha256(raw).hexdigest()==name.rsplit("/",1)[1],"legacy metadata digest mismatch")
            value=strict_json(raw)
            require(isinstance(value,dict) and set(value)<={"id","parent","created","container_config","config","os","architecture","author","comment","throwaway"},"unexpected legacy image metadata")
            require(isinstance(value.get("id"),str) and SHA.fullmatch(value["id"]) and isinstance(value.get("container_config"),dict) and value.get("os")==image["os"],"invalid legacy image metadata")
            if "parent" in value: require(isinstance(value["parent"],str) and SHA.fullmatch(value["parent"]),"invalid legacy parent")
            legacy.append(value)
    if legacy:
        ids={row["id"] for row in legacy}
        parents={row["parent"] for row in legacy if "parent" in row}
        require(len(legacy)<=len(layers) and len(ids)==len(legacy) and parents<=ids and len(ids-parents)==1 and sum("parent" not in row for row in legacy)==1,"legacy metadata must be one bounded parent chain")
        by_id={row["id"]:row for row in legacy}
        cursor=next(iter(ids-parents))
        visited=set()
        while cursor is not None:
            require(cursor not in visited,"legacy parent cycle")
            visited.add(cursor)
            cursor=by_id[cursor].get("parent")
        require(visited==ids,"disconnected legacy parent metadata")


def archive_config_id(path):
    """Content ID of the one image in a Docker-save archive: its config digest.

    It is the same under the classic and the containerd image stores, while the
    local `docker image inspect` ID is the index or manifest digest under
    containerd. verify_image() then proves the whole archive against it."""
    members=tar_inventory(path,IMAGE_LIMIT)
    require("manifest.json" in members,"Docker-save manifest missing")
    manifest=strict_json(archive_read(path,members["manifest.json"],1024*1024))
    require(isinstance(manifest,list) and len(manifest)==1 and isinstance(manifest[0],dict),"image archive must contain exactly one image")
    config=safe_name(manifest[0].get("Config"))
    require(config in members,"image config missing")
    return "sha256:"+hashlib.sha256(archive_read(path,members[config],1024*1024)).hexdigest()


def archive_ids(path,image):
    """IDs the local daemon may show for this exact verified image: the config
    digest (classic store) or, for an OCI export, its one image manifest digest
    (containerd store, `docker image inspect --platform`)."""
    ids={image["id"]}
    members=tar_inventory(path,IMAGE_LIMIT)
    if "index.json" in members:
        index=strict_json(archive_read(path,members["index.json"],1024*1024))
        images=[m for m in index.get("manifests",[]) if "io.containerd.manifest.subject" not in (m.get("annotations") or {})]
        require(len(images)==1 and IMAGE_ID.fullmatch(images[0].get("digest","")),"OCI image manifest missing")
        ids.add(images[0]["digest"])
    return ids


def image_layers(path,image):
    """Layer diff IDs of the verified archive, to recognize the loaded image."""
    members=tar_inventory(path,IMAGE_LIMIT)
    manifest=strict_json(archive_read(path,members["manifest.json"],1024*1024))
    raw=archive_read(path,members[safe_name(manifest[0]["Config"])],1024*1024)
    require("sha256:"+hashlib.sha256(raw).hexdigest()==image["id"],"image config ID differs from approved image")
    layers=strict_json(raw).get("rootfs",{}).get("diff_ids")
    require(isinstance(layers,list) and 0<len(layers)<=128 and all(isinstance(x,str) and IMAGE_ID.fullmatch(x) for x in layers),"invalid image layer IDs")
    return layers


def verify_descriptor(path,members,descriptor,limit):
    require(isinstance(descriptor,dict) and set(descriptor)<={"mediaType","digest","size","annotations","platform"},"unsupported OCI descriptor fields")
    digest=descriptor.get("digest")
    size=descriptor.get("size")
    require(isinstance(digest,str) and IMAGE_ID.fullmatch(digest) and type(size)is int and 0<size<=limit,"invalid OCI descriptor")
    name="blobs/sha256/"+digest[7:]
    require(name in members and members[name].isfile() and members[name].size==size,"OCI blob missing/size mismatch")
    actual=hashlib.sha256()
    with tar_open(path) as archive:
        source=archive.extractfile(members[name])
        for block in iter(lambda:source.read(1024*1024),b""):
            actual.update(block)
    require(actual.hexdigest()==digest[7:],"OCI blob digest mismatch")
    return name


def verify_chart(path):
    members = tar_inventory(path, 32*1024*1024, 256)
    require("gateway/Chart.yaml" in members, "chart metadata missing")
    for name, member in members.items():
        require(name == "gateway" or name.startswith("gateway/"), "unexpected chart root")
        require(not name.endswith((".env", ".env.local", ".key", ".pem")), "secret-like chart artifact")
        if member.isfile() and name.endswith((".yaml", ".yml", ".json")):
            body = archive_read(path, member, 2*1024*1024)
            require(not re.search(rb"(?m)^kind:\s*Secret\s*$", body), "Secret resource in chart")
    return members


# Both offline services run as deploy/docker/compose.yaml runs them
# (checked by cmd/composecheck): read-only root, no capability, no privilege
# gain, PostgreSQL as its image's own user 70, the port on loopback only (the
# bootstrap allows plain HTTP for local use).
COMPOSE_HARDENING = {"read_only": True, "security_opt": ["no-new-privileges:true"], "cap_drop": ["ALL"]}
OFFLINE_ENVIRONMENT = ["GATEWAY_CONFIG=/etc/gateway/gateway.yaml", "GATEWAY_CLIENT_KEY_SHA256", "GATEWAY_UI_ADMIN_SHA256", "GATEWAY_UI_SESSION_KEY", "GATEWAY_OFFLINE_PROVIDER_KEY", "GATEWAY_DATABASE_URL"]


def compose_database(reference):
    """The one PostgreSQL service the offline Compose profile runs."""
    return {"image":reference,"pull_policy":"never","restart":"unless-stopped","environment":["POSTGRES_DB=gateway","POSTGRES_USER=gateway","POSTGRES_PASSWORD=${GATEWAY_DATABASE_PASSWORD:?set GATEWAY_DATABASE_PASSWORD}"],"volumes":["gateway_db:/var/lib/postgresql/data"],"healthcheck":{"test":["CMD-SHELL","pg_isready -U gateway -d gateway"],"interval":"5s","timeout":"3s","retries":12},"user":"70:70","tmpfs":["/tmp","/var/run/postgresql"]} | COMPOSE_HARDENING


def offline_compose(gateway, database):
    """The whole offline Compose profile for an approved gateway and database image.

    Both are the local tags the preparer was given, never digest references:
    a loaded archive keeps no registry digest under the classic image store,
    and a `docker image save --platform` export carries the platform manifest,
    not the multi-platform index a pinned reference names, so with
    pull_policy never a digest reference could not resolve. The bundle
    approves each image by its config digest in the manifest instead, which
    the verifier proves before loading. The Compose gate
    (scripts/check-compose.py) renders the document through this function."""
    for reference in (gateway, database):
        require(isinstance(reference, str) and TAG.fullmatch(reference) and "@" not in reference, "Offline Compose images are local tags")
    service = {"image": gateway, "pull_policy": "never", "restart": "unless-stopped", "ports": ["127.0.0.1:8080:8080"], "environment": list(OFFLINE_ENVIRONMENT), "volumes": ["../config/gateway.yaml:/etc/gateway/gateway.yaml:ro"], "depends_on": {"db": {"condition": "service_healthy"}}, "healthcheck": {"test": ["CMD", "/gateway", "healthcheck"], "interval": "10s", "timeout": "3s", "retries": 3}, "stop_grace_period": "150s", "tmpfs": ["/tmp"]} | COMPOSE_HARDENING
    return {"services": {"gateway": service, "db": compose_database(database)}, "volumes": {"gateway_db": {}}}


def compose_document(gateway, database):
    """deploy/compose.json as the preparer writes it."""
    return json.dumps(offline_compose(gateway, database), indent=2) + "\n"


def offline_values(gateway, database, config):
    """The Helm values of the offline profile: the approved images, never pulled,
    the bootstrap config and the operator's external Secret. The bundled
    database sits under database.bundled, its function's name; the
    chart refuses the earlier postgresql block at render time."""
    repository, tag = gateway.rsplit(":", 1)
    return {"image": {"repository": repository, "tag": tag, "digest": "", "pullPolicy": "Never"}, "gateway": {"config": config, "existingConfigMap": "", "existingSecret": "gateway-secrets"}, "collector": {"enabled": False}, "database": {"bundled": {"enabled": True, "image": database, "pullPolicy": "Never"}}}


def image_metadata(image):
    require(isinstance(image, dict) and set(image) == {"reference", "id", "os", "architecture", "repo_digests"}, "invalid image metadata")
    require(isinstance(image["reference"],str) and TAG.fullmatch(image["reference"]) and "@" not in image["reference"] and isinstance(image["id"],str) and IMAGE_ID.fullmatch(image["id"]), "image must have explicit tag and content ID")
    require(image["os"] == "linux" and image["architecture"] in ("arm64", "amd64"), "unsupported probe image platform")
    require(isinstance(image["repo_digests"], list) and len(image["repo_digests"]) <= 32 and all(isinstance(x, str) and len(x) <= 512 and "@sha256:" in x for x in image["repo_digests"]), "invalid advisory registry digests")
    return image


def verify_deploy(root,image,database,chart_members):
    config=(root/"config/gateway.yaml").read_text()
    require(sha256(root/"config/gateway.yaml")==BOOTSTRAP_CONFIG_SHA256,"bootstrap config differs from fixed offline profile")
    values=small_json(root/"deploy/values.offline.json")
    expected_values=offline_values(image["reference"],database["reference"],config)
    require(isinstance(values,dict) and set(values)==set(expected_values),"unexpected values surfaces")
    require(values["database"]==expected_values["database"],"Helm database differs from the bundled image")
    require(values["image"]==expected_values["image"],"Helm image differs from approved image")
    require(values["gateway"]==expected_values["gateway"] and values["collector"]==expected_values["collector"],"Helm profile differs from offline config")
    compose=small_json(root/"deploy/compose.json")
    require(set(compose)=={"services","volumes"} and set(compose["services"])=={"gateway","db"} and compose["volumes"]=={"gateway_db":{}},"unexpected Compose services")
    service=compose["services"]["gateway"]
    expected=offline_compose(image["reference"],database["reference"])
    require(set(service)==set(expected["services"]["gateway"]),"unexpected Compose deployment surface")
    require(service["depends_on"]=={"db":{"condition":"service_healthy"}},"Compose gateway must wait for its PostgreSQL")
    require(compose["services"]["db"]==compose_database(database["reference"]),"Compose PostgreSQL differs from the bundled image")
    require(service["image"]==image["reference"] and service["pull_policy"]=="never" and service["volumes"]==["../config/gateway.yaml:/etc/gateway/gateway.yaml:ro"],"Compose image/config differs")
    require(service["environment"]==OFFLINE_ENVIRONMENT,"Compose must contain only approved external environment references")
    require(compose==expected,"Compose differs from the hardened offline profile")
    rendered=(root/"deploy/kubernetes.yaml").read_text()
    require(not re.search(r"(?m)^kind:\s*Secret\s*$",rendered),"Secret resource in rendered deployment")
    images=re.findall(r"(?m)^\s*image:\s*([^\s]+)\s*$",rendered)
    require(sorted(value.strip('\"') for value in images)==sorted([image["reference"],database["reference"]]),"Kubernetes images differ from approval")
    require(rendered.count("imagePullPolicy: Never")==2 and "secretRef: {name: gateway-secrets}" in rendered,"Kubernetes must use local images and external Secret reference")
    require("secretKeyRef: {name: gateway-secrets, key: GATEWAY_DATABASE_PASSWORD}" in rendered and re.search(r"(?m)^kind: StatefulSet$",rendered),"Kubernetes must run the bundled PostgreSQL with its Secret password")
    require("\n".join("    "+line for line in config.rstrip().splitlines()) in rendered,"Kubernetes config differs from bundle")


def verify(directory, expected_manifest=None, expected_id=None, expected_database_id=None):
    root = Path(os.path.abspath(directory))
    require(root.is_dir() and not root.is_symlink(), "bundle must be a real directory")
    manifest_path = root / "manifest.json"
    require(manifest_path.is_file() and not manifest_path.is_symlink(), "manifest missing or linked")
    manifest_raw=bounded_bytes(manifest_path,1024*1024)
    manifest_hash=hashlib.sha256(manifest_raw).hexdigest()
    if expected_manifest is not None:
        require(SHA.fullmatch(expected_manifest) and manifest_hash == expected_manifest, "manifest digest differs from trusted expected value")
    manifest = strict_json(manifest_raw)
    require(isinstance(manifest, dict) and set(manifest) == {"profile", "created_at", "image", "database_image", "files"}, "unexpected manifest fields")
    require(manifest["profile"] == PROFILE and isinstance(manifest["created_at"], str), "unsupported bundle profile")
    image = image_metadata(manifest["image"])
    database = image_metadata(manifest["database_image"])
    require(database["os"] == image["os"] and database["architecture"] == image["architecture"] and database["id"] != image["id"], "PostgreSQL image must be a distinct image for the same platform")
    if expected_id is not None:
        require(IMAGE_ID.fullmatch(expected_id) and image["id"] == expected_id, "image ID differs from trusted expected value")
    if expected_database_id is not None:
        require(IMAGE_ID.fullmatch(expected_database_id) and database["id"] == expected_database_id, "PostgreSQL image ID differs from trusted expected value")
    files = manifest["files"]
    require(isinstance(files, dict) and set(files) == FILES, "manifest cannot expand or omit profile artifacts")
    allowed_dirs = {str(parent) for name in FILES for parent in PurePosixPath(name).parents if str(parent) != "."}
    actual, pending, count = set(), [root], 0
    while pending:
        parent = pending.pop()
        with os.scandir(parent) as entries:
            for entry in entries:
                count += 1
                require(count <= 64, "bundle entry limit exceeded")
                path = Path(entry.path)
                relative = path.relative_to(root).as_posix()
                safe_name(relative)
                info = entry.stat(follow_symlinks=False)
                require(not stat.S_ISLNK(info.st_mode), "bundle symlink forbidden")
                if stat.S_ISDIR(info.st_mode):
                    require(relative in allowed_dirs, "unlisted bundle directory")
                    pending.append(path)
                else:
                    require(stat.S_ISREG(info.st_mode) and info.st_nlink == 1, "bundle links/devices forbidden")
                    actual.add(relative)
    require(actual == FILES | {"manifest.json"}, "unlisted or missing bundle artifact")
    for name in sorted(FILES):
        item = files[name]
        require(isinstance(item, dict) and set(item) == {"size", "sha256"}, "invalid artifact metadata")
        require(type(item["size"]) is int and 0 < item["size"] <= (IMAGE_LIMIT if name in IMAGES else 64*1024*1024) and isinstance(item["sha256"], str) and SHA.fullmatch(item["sha256"]), "artifact size/digest bounds")
        path = root / name
        require(path.stat().st_size == item["size"] and sha256(path,item["size"]) == item["sha256"], "artifact integrity mismatch: " + name)
    with tempfile.TemporaryDirectory(prefix="gateway-offline-parse-") as temporary:
        private=Path(temporary)
        private_copy(root,private,manifest,manifest_raw)
        verify_image(private / "images/gateway.tar", image)
        verify_image(private / "images/postgres.tar", database)
        chart_members=verify_chart(private / "charts/gateway.tgz")
        verify_deploy(private,image,database,chart_members)
        edition = small_json(private / "config/edition-defaults.json", 64*1024)
        require(isinstance(edition, dict) and set(edition) == {"version", "defaults"} and type(edition["version"]) is int and edition["version"] == 1 and isinstance(edition["defaults"], dict) and all(isinstance(k, str) and type(v) is bool for k, v in edition["defaults"].items()), "invalid advisory edition manifest")
        # These hash-covered publisher defaults do not replace the trusted smoke profile.
        require(0 < (private / "config/defaults.yaml").stat().st_size <= 2*1024*1024, "invalid publisher default profile")
    return manifest, manifest_hash


def _self_test_image():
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

    suite = unittest.TestSuite([
        ImageArchiveTests('test_no_additional_tags_images_or_unreferenced_records'),
        ImageArchiveTests('test_valid_classic_export_and_config_identity_inverse'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1

def _self_test_inventory():
    import sys
    from pathlib import Path
    import tempfile
    import unittest
    from unittest import mock

    bundle = sys.modules[__name__]

    class OfflineBundleReview(unittest.TestCase):

        def test_manifest_bound_precedes_hashing_an_arbitrary_file(self):
            with tempfile.TemporaryDirectory() as directory:
                (Path(directory) / "manifest.json").write_bytes(b" " * (1024 * 1024 + 1))
                with mock.patch.object(bundle, "sha256", side_effect=AssertionError("unbounded manifest hashed before size validation")):
                    with self.assertRaises(ValueError):
                        bundle.verify(directory)

    class EditionImageReview(unittest.TestCase):

        ID='a'*64

        def test_artifact_cannot_self_declare_a_replacement_bootstrap(self):
            with tempfile.TemporaryDirectory() as directory:
                root=Path(directory);(root/'config').mkdir()
                (root/'config/gateway.yaml').write_text('features: {ui: false}\n')
                with self.assertRaisesRegex(ValueError,'fixed offline profile'):
                    bundle.verify_deploy(root,{},{},[])

    suite = unittest.TestSuite([
        OfflineBundleReview('test_manifest_bound_precedes_hashing_an_arbitrary_file'),
        EditionImageReview('test_artifact_cannot_self_declare_a_replacement_bootstrap'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1

def _self_test_oci():
    import hashlib
    import io
    import json
    from pathlib import Path
    import shutil
    import tarfile
    import tempfile
    import unittest

    bundle = sys.modules[__name__]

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

    def image_row(reference, identity):
        return {"reference": reference, "id": identity, "os": "linux", "architecture": "arm64", "repo_digests": []}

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

    suite = unittest.TestSuite([
        OCIExportTests('test_attestation_must_be_one_in_toto_record_bound_to_this_image'),
        OCIExportTests('test_containerd_export_with_its_attestation_is_one_verified_image'),
        DeployTests('test_every_database_deviation_is_refused'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(max(_self_test_image(), _self_test_inventory(), _self_test_oci()))
