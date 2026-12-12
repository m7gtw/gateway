#!/bin/sh
# Local rehearsal of the release signature: the publish and sign
# scripts of the tag workflow against a throw-away registry container, with a
# throw-away key pair instead of keyless signing (keyless needs the OIDC token
# of a GitHub Actions job). Nothing leaves the machine; everything it creates
# is removed on exit, and the exit audit fails if anything is left.
# usage: scripts/rehearse-release-signing.sh
#   REHEARSAL_PORT            registry port on 127.0.0.1 (default 57316)
#   REHEARSAL_REGISTRY_NAME   container name (default release-signing-rehearsal)
# Needs docker, cosign and crane (scripts/install-ci-tools/main.go) and syft (the
# security profile's, or on PATH).
#
# It proves: the signature and the SBOM attestations of a published index
# verify with the version and commit annotations; the attested predicate is
# the scan job's SBOM; and verification fails for an unsigned image, for
# another key, for a wrong commit annotation and for a tag moved onto another
# signed version.
set -eu
cd "$(dirname "$0")/.."
port=${REHEARSAL_PORT:-57316}
name=${REHEARSAL_REGISTRY_NAME:-release-signing-rehearsal}
case "$port" in *[!0-9]* | "") echo "invalid REHEARSAL_PORT" >&2; exit 2 ;; esac
# Pinned by digest, like every third-party image of this project.
registry_image=registry:3@sha256:82f6ff4a7f982960c8aa51617fea3aabc485df6e55cce80d22deb1de36f1bc3c
syft=$(command -v syft || echo "$HOME/.cache/m7gtw-tooling/bin/syft")
for tool in docker cosign crane "$syft"; do
  command -v "$tool" >/dev/null 2>&1 || { echo "missing $tool" >&2; exit 1; }
done
if docker container inspect "$name" >/dev/null 2>&1; then echo "container $name already exists" >&2; exit 1; fi
work=$(mktemp -d)
volume=
cleanup() {
  status=$?
  docker rm -f -v "$name" >/dev/null 2>&1 || true
  if [ -n "$volume" ]; then docker volume rm "$volume" >/dev/null 2>&1 || true; fi
  rm -rf "$work"
  # The audit: no container, no volume, no key, no image left behind.
  left=
  if docker container inspect "$name" >/dev/null 2>&1; then left="$left container:$name"; fi
  if [ -n "$volume" ] && docker volume inspect "$volume" >/dev/null 2>&1; then left="$left volume:$volume"; fi
  if [ -e "$work" ]; then left="$left directory:$work"; fi
  if [ -n "$left" ]; then echo "cleanup left:$left" >&2; exit 1; fi
  echo "cleanup: registry container, its volume, the key pair and the images removed"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

docker run -d --rm --name "$name" -p "127.0.0.1:$port:5000" "$registry_image" >/dev/null
volume=$(docker inspect --format '{{range .Mounts}}{{if eq .Type "volume"}}{{.Name}}{{end}}{{end}}' "$name")
repository=localhost:$port/gateway
tries=0
until crane catalog --insecure "localhost:$port" >/dev/null 2>&1; do
  tries=$((tries + 1))
  [ "$tries" -lt 30 ] || { echo "the registry did not start" >&2; exit 1; }
  sleep 1
done

# Three small two-platform images, each a real OCI layout archive as buildx
# writes it, split by the release script exactly as the image job does.
for image in a b unsigned; do
  python3 -I - "$work/$image.oci.tar" "$image" <<'PY'
import hashlib, io, json, sys, tarfile
out, label = sys.argv[1:]
blobs = {}
def blob(data, media):
    digest = "sha256:" + hashlib.sha256(data).hexdigest()
    blobs[digest] = data
    return {"mediaType": media, "digest": digest, "size": len(data)}
def tar_bytes(files):
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w", format=tarfile.PAX_FORMAT) as tar:
        for name, data in files.items():
            info = tarfile.TarInfo(name)
            info.size, info.mtime, info.mode = len(data), 0, 0o644
            tar.addfile(info, io.BytesIO(data))
    return buf.getvalue()
manifests = []
for arch in ("amd64", "arm64"):
    layer = tar_bytes({"rehearsal.txt": f"release signing rehearsal {label} {arch}\n".encode()})
    config = json.dumps({"architecture": arch, "os": "linux", "config": {},
                         "rootfs": {"type": "layers", "diff_ids": ["sha256:" + hashlib.sha256(layer).hexdigest()]}},
                        sort_keys=True).encode()
    manifest = json.dumps({"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
                           "config": blob(config, "application/vnd.oci.image.config.v1+json"),
                           "layers": [blob(layer, "application/vnd.oci.image.layer.v1.tar")]}, sort_keys=True).encode()
    descriptor = blob(manifest, "application/vnd.oci.image.manifest.v1+json")
    descriptor["platform"] = {"architecture": arch, "os": "linux"}
    manifests.append(descriptor)
index = json.dumps({"schemaVersion": 2, "mediaType": "application/vnd.oci.image.index.v1+json",
                    "manifests": manifests}, sort_keys=True).encode()
top = json.dumps({"schemaVersion": 2, "mediaType": "application/vnd.oci.image.index.v1+json",
                  "manifests": [blob(index, "application/vnd.oci.image.index.v1+json")]}, sort_keys=True).encode()
files = {"oci-layout": b'{"imageLayoutVersion":"1.0.0"}', "index.json": top}
files.update({"blobs/sha256/" + d.split(":", 1)[1]: data for d, data in blobs.items()})
open(out, "wb").write(tar_bytes(files))
PY
  python3 scripts/release-image.py split "$work/$image.oci.tar" "$work/$image" >/dev/null
  cp "$work/$image.oci.tar" "$work/$image/image.oci.tar"
  mkdir "$work/$image/sbom"
  for arch in amd64 arm64; do
    "$syft" scan "docker-archive:$work/$image/linux-$arch.oci.tar" --quiet \
      -o "cyclonedx-json=$work/$image/sbom/sbom-linux-$arch.cdx.json"
  done
done
field() { python3 -I -c 'import json, sys; d = json.load(open(sys.argv[1])); print(d["index_digest"] if sys.argv[2] == "index" else d["platforms"][sys.argv[2]]["manifest_digest"])' "$work/$1/image.json" "$2"; }

# Publish a as 0.0.1, b as 0.0.2 and the unsigned image as 0.0.3, with the
# workflow's own publish script (localhost: plain HTTP).
revision_a=$(printf a | shasum | cut -c1-40)
revision_b=$(printf b | shasum | cut -c1-40)
scripts/publish-release-image.sh "$work/a" "$repository" 0.0.1 "$(field a index)" >/dev/null
scripts/publish-release-image.sh "$work/b" "$repository" 0.0.2 "$(field b index)" >/dev/null
scripts/publish-release-image.sh "$work/unsigned" "$repository" 0.0.3 "$(field unsigned index)" >/dev/null

# A throw-away key pair: random password, never printed, removed on exit.
COSIGN_PASSWORD=$(python3 -I -c 'import secrets; print(secrets.token_urlsafe(32))')
export COSIGN_PASSWORD
(cd "$work" && cosign generate-key-pair --output-key-prefix rehearsal >/dev/null 2>&1)
(cd "$work" && cosign generate-key-pair --output-key-prefix other >/dev/null 2>&1)
COSIGN_KEY=$work/rehearsal.key COSIGN_PUBLIC_KEY=$work/rehearsal.pub
export COSIGN_KEY COSIGN_PUBLIC_KEY
for image in a b; do
  version=0.0.1 revision=$revision_a
  if [ "$image" = b ]; then version=0.0.2 revision=$revision_b; fi
  sbom_digest() { python3 -I -c 'import hashlib, sys; print(hashlib.sha256(open(sys.argv[1], "rb").read()).hexdigest())' "$1"; }
  SBOM_AMD64_SHA256=$(sbom_digest "$work/$image/sbom/sbom-linux-amd64.cdx.json") \
  SBOM_ARM64_SHA256=$(sbom_digest "$work/$image/sbom/sbom-linux-arm64.cdx.json") \
  scripts/sign-release-image.sh "$work/$image" "$repository" "$version" "$revision" "$work/$image/sbom" >"$work/sign.log" 2>&1 ||
    { cat "$work/sign.log" >&2; exit 1; }
  tail -n 1 "$work/sign.log"
done
# Where cosign stored them: the registry has no referrers API (nor has
# GHCR), so cosign writes the OCI referrers tag sha256-<digest>, an index of
# the Sigstore bundles that refer to that digest.
fallback=$(field a index | tr : -)
echo "tags: $(crane ls --insecure "$repository" | tr '\n' ' ')"
echo "referrers of 0.0.1's index ($fallback): $(crane manifest --insecure "$repository:$fallback" |
  python3 -I -c 'import json, sys; print(sorted(m.get("artifactType", "?") for m in json.load(sys.stdin)["manifests"]))')"

pass=0
expect() { # expect pass|fail DESCRIPTION COMMAND...
  want=$1 what=$2
  shift 2
  if "$@" >"$work/out" 2>&1; then got=pass; else got=fail; fi
  if [ "$got" != "$want" ]; then
    echo "FAILED: $what: expected $want, got $got" >&2
    sed 's/^/  /' "$work/out" >&2
    exit 1
  fi
  pass=$((pass + 1))
  echo "ok: $what ($want)"
}
key=--key=$COSIGN_PUBLIC_KEY
notlog=--insecure-ignore-tlog=true
v1="-a org.opencontainers.image.version=0.0.1"
expect pass "0.0.1 by tag, with its version and commit" \
  cosign verify "$key" "$notlog" $v1 -a "org.opencontainers.image.revision=$revision_a" "$repository:0.0.1"
expect pass "0.0.1 by index digest" cosign verify "$key" "$notlog" $v1 "$repository@$(field a index)"
expect pass "0.0.1 linux/arm64 manifest (recursive signature)" \
  cosign verify "$key" "$notlog" $v1 "$repository@$(field a linux/arm64)"
for arch in amd64 arm64; do
  expect pass "0.0.1 linux/$arch CycloneDX attestation" \
    cosign verify-attestation "$key" "$notlog" --type cyclonedx "$repository@$(field a "linux/$arch")"
  # The attested predicate is the scan job's SBOM, unchanged.
  cosign verify-attestation "$key" "$notlog" --type cyclonedx "$repository@$(field a "linux/$arch")" 2>/dev/null >"$work/attestation.json"
  expect pass "0.0.1 linux/$arch predicate equals the SBOM" python3 -I - "$work/attestation.json" "$work/a/sbom/sbom-linux-$arch.cdx.json" <<'PY'
import base64, json, sys
envelope = json.loads(open(sys.argv[1]).readline())
statement = json.loads(base64.b64decode(envelope["payload"]))
assert statement["predicateType"] == "https://cyclonedx.org/bom", statement["predicateType"]
assert statement["predicate"] == json.load(open(sys.argv[2])), "predicate differs from the SBOM"
PY
done
expect fail "0.0.1 with a wrong commit annotation" \
  cosign verify "$key" "$notlog" $v1 -a "org.opencontainers.image.revision=$revision_b" "$repository:0.0.1"
expect fail "0.0.1 with another key" \
  cosign verify "--key=$work/other.pub" "$notlog" $v1 "$repository:0.0.1"
expect fail "an unsigned image" cosign verify "$key" "$notlog" "$repository:0.0.3"
expect fail "an unsigned image's attestation" \
  cosign verify-attestation "$key" "$notlog" --type cyclonedx "$repository@$(field unsigned linux/amd64)"
# Someone with write access moves the 0.0.1 tag onto the signed 0.0.2: the
# signature is valid, the version annotation is not.
crane tag --insecure "$repository@$(field b index)" 0.0.1 >/dev/null
expect pass "the moved tag now resolves to 0.0.2's index" \
  test "$(crane digest --insecure "$repository:0.0.1")" = "$(field b index)"
expect pass "the moved tag without annotations (why -a is required)" \
  cosign verify "$key" "$notlog" "$repository:0.0.1"
expect fail "the moved tag with the version annotation" cosign verify "$key" "$notlog" $v1 "$repository:0.0.1"
echo "rehearsal passed: $pass checks"
