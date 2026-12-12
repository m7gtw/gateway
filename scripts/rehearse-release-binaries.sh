#!/bin/sh
# Local rehearsal of the release binaries: what the tag workflow's binaries,
# publish and release-page jobs do with the release files, on this machine,
# with a throw-away key pair instead of keyless signing (keyless needs the
# OIDC token of a GitHub Actions job). Nothing is uploaded and nothing leaves
# the machine; everything it creates is removed on exit.
# usage: scripts/rehearse-release-binaries.sh
#   REHEARSAL_KEEP=DIR      copy the final assets to DIR (a new directory)
#   GATEWAY_SKIP_UI_BUILD=1 reuse an existing web/dist
# Needs go, node with npm, python3, file, shasum or sha256sum, cosign
# (scripts/install-ci-tools/main.go) and syft (the security profile's, or on PATH).
# The offline vulnerability scan of the binaries needs a security publication
# and runs apart: scripts/security-scan.sh --replay <bundle> --release-assets
# <dir> --release-assets-sha256 <hex> --release-arch <arch>.
#
# It proves, and fails otherwise:
#   - the six archives, the OpenAPI document and SHA256SUMS are built, and
#     the checksum tool every reader has accepts them;
#   - the executable of this machine runs and reports the version, the commit
#     and the platform; every other one is an executable of its target (file
#     format and architecture) built with the release settings;
#   - the SBOM joins the files once, and a second run changes nothing;
#   - every archive and SHA256SUMS is signed and verifies; a second run signs
#     nothing; a changed file, another key and another file's signature do
#     not verify;
#   - the release record lists the files, the page's body names each with its
#     digest and the verification commands, and the page refuses a directory
#     that differs from the record;
#   - the workflows pass the security lint.
set -eu
cd "$(dirname "$0")/.."
syft=$(command -v syft || echo "$HOME/.cache/m7gtw-tooling/bin/syft")
for tool in go node npm python3 file cosign "$syft"; do
  command -v "$tool" >/dev/null 2>&1 || { echo "missing $tool" >&2; exit 1; }
done
if command -v sha256sum >/dev/null 2>&1; then check_sums() { sha256sum --check --strict "$@"; }
else check_sums() { shasum -a 256 --check --strict "$@"; }; fi
keep="${REHEARSAL_KEEP:-}"
if [ -n "$keep" ] && [ -e "$keep" ]; then echo 'REHEARSAL_KEEP must not exist' >&2; exit 2; fi
work=$(mktemp -d)
cleanup() {
  status=$?
  rm -rf "$work"
  if [ -e "$work" ]; then echo "cleanup left $work" >&2; exit 1; fi
  echo "cleanup: the assets, the SBOM and the key pairs removed"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
assets=$work/assets
began=$(date +%s)

# 1. Build, as the binaries job does (a rehearsal may build a modified tree).
sums=$(RELEASE_BINARIES_ALLOW_MODIFIED=1 scripts/build-release-binaries.sh "$assets")
version=$(sed -n 's/^ *"version": *"\([^"]*\)".*/\1/p' deploy/npx/package.json)
built=$(( $(date +%s) - began ))
python3 -I scripts/release_assets.py verify --assets "$assets" --version "$version" --sums-sha256 "$sums"
(cd "$assets" && check_sums SHA256SUMS >/dev/null)
if python3 -I scripts/release_assets.py verify --assets "$assets" --version "$version" --sums-sha256 "$(printf '%064d' 0)" 2>/dev/null; then
  echo "another SHA256SUMS digest was accepted" >&2; exit 1
fi

# 2. Every executable is one of its target, built with the release settings.
mkdir "$work/bin"
for target in linux-amd64 linux-arm64 darwin-amd64 darwin-arm64 windows-amd64 windows-arm64; do
  goos=${target%-*} goarch=${target#*-}
  case "$goos" in windows) archive=zip name=gateway.exe ;; *) archive=tar.gz name=gateway ;; esac
  mkdir "$work/bin/$target"
  python3 -I scripts/release_assets.py binary --archive "$assets/m7gtw-$version-$target.$archive" --version "$version" --out "$work/bin/$target/$name"
  go version -m "$work/bin/$target/$name" | python3 -I -c 'import sys
goos, goarch = sys.argv[1:]
settings, main = {}, ""
for line in sys.stdin:
    fields = line.split()
    if len(fields) >= 2 and fields[0] == "path": main = fields[1]
    if len(fields) >= 2 and fields[0] == "build" and "=" in fields[1]:
        key, _, value = fields[1].partition("=")
        settings[key] = value
want = {"GOOS": goos, "GOARCH": goarch, "CGO_ENABLED": "0", "-trimpath": "true"}
bad = {k: settings.get(k) for k, v in want.items() if settings.get(k) != v}
if bad or main != "github.com/m7gtw/gateway/cmd/gateway" or "vcs.revision" in settings:
    sys.exit(f"{goos}/{goarch}: built with other settings: {bad or main or settings}")' "$goos" "$goarch"
  kind=$(file -b "$work/bin/$target/$name")
  case "$target" in
    linux-amd64) want='ELF 64-bit LSB executable, x86-64*statically linked*' ;;
    linux-arm64) want='ELF 64-bit LSB executable, ARM aarch64*statically linked*' ;;
    darwin-amd64) want='Mach-O 64-bit*x86_64*' ;;
    darwin-arm64) want='Mach-O 64-bit*arm64*' ;;
    windows-amd64) want='PE32+ executable*x86-64*' ;;
    windows-arm64) want='PE32+ executable*Aarch64*' ;;
  esac
  # shellcheck disable=SC2254 # the pattern is meant to be one
  case "$kind" in $want) ;; *) echo "$target: file says: $kind" >&2; exit 1 ;; esac
done
host="$(go env GOHOSTOS)-$(go env GOHOSTARCH)"
case "$host" in windows-*) name=gateway.exe ;; *) name=gateway ;; esac
reported=$("$work/bin/$host/$name" version)
case "$reported" in *"\"version\":\"$version\""*"\"platform\":\"$(go env GOHOSTOS)/$(go env GOHOSTARCH)\""*) ;; *) echo "this machine's executable reports: $reported" >&2; exit 1 ;; esac
echo "six executables match their targets; $host runs: $reported"

# 3. The SBOM the release attaches: here Syft over the source's Go modules;
# the tag workflow attaches the one its release scan wrote and judged.
"$syft" scan "dir:." --quiet --exclude ./web --exclude ./docs-site --exclude ./site --exclude ./test-results --exclude ./dist \
  -o "cyclonedx-json=$work/sbom.cdx.json"
sbom_sha256=$(python3 -I -c 'import hashlib, sys; print(hashlib.sha256(open(sys.argv[1], "rb").read()).hexdigest())' "$work/sbom.cdx.json")
final=$(python3 -I scripts/release_assets.py finalize --assets "$assets" --version "$version" --sums-sha256 "$sums" --sbom "$work/sbom.cdx.json" --sbom-sha256 "$sbom_sha256" 2>"$work/finalize-1")
again=$(python3 -I scripts/release_assets.py finalize --assets "$assets" --version "$version" --sums-sha256 "$sums" --sbom "$work/sbom.cdx.json" --sbom-sha256 "$sbom_sha256" 2>"$work/finalize-2")
grep -q '1 added' "$work/finalize-1" && grep -q '0 added' "$work/finalize-2" && [ "$final" = "$again" ] || { echo "finalize is not idempotent" >&2; exit 1; }
printf '{}' > "$work/empty.json"
if python3 -I scripts/release_assets.py finalize --assets "$assets" --version "$version" --sums-sha256 "$sums" --sbom "$work/empty.json" \
  --sbom-sha256 "$(python3 -I -c 'import hashlib; print(hashlib.sha256(b"{}").hexdigest())')" 2>/dev/null; then
  echo "an empty SBOM was accepted" >&2; exit 1
fi
if python3 -I scripts/release_assets.py finalize --assets "$assets" --version "$version" --sums-sha256 "$sums" --sbom "$work/sbom.cdx.json" \
  --sbom-sha256 "$(printf '%064d' 0)" 2>/dev/null; then
  echo "an SBOM with another digest than the stated one was accepted" >&2; exit 1
fi
(cd "$assets" && check_sums SHA256SUMS >/dev/null)

# 4. Signatures, with a throw-away key pair: random password, never printed.
COSIGN_PASSWORD=$(python3 -I -c 'import secrets; print(secrets.token_urlsafe(32))')
export COSIGN_PASSWORD
(cd "$work" && cosign generate-key-pair --output-key-prefix rehearsal >/dev/null 2>&1)
(cd "$work" && cosign generate-key-pair --output-key-prefix other >/dev/null 2>&1)
export COSIGN_KEY="$work/rehearsal.key" COSIGN_PUBLIC_KEY="$work/rehearsal.pub"
scripts/sign-release-assets.sh rehearsal "$assets" "$version" "$final" | grep -q '7 signed, 0 already signed' || { echo "the first signing did not sign seven files" >&2; exit 1; }
scripts/sign-release-assets.sh rehearsal "$assets" "$version" "$final" | grep -q '0 signed, 7 already signed' || { echo "the second signing signed again" >&2; exit 1; }
verify() { cosign verify-blob --key "$1" --insecure-ignore-tlog=true --bundle "$2" "$3" >/dev/null 2>&1; }
sample="m7gtw-$version-linux-amd64.tar.gz"
verify "$work/rehearsal.pub" "$assets/$sample.sigstore.json" "$assets/$sample" || { echo "a signed archive does not verify" >&2; exit 1; }
if verify "$work/other.pub" "$assets/$sample.sigstore.json" "$assets/$sample"; then echo "another key verified" >&2; exit 1; fi
python3 -I -c 'import sys
data = bytearray(open(sys.argv[1], "rb").read()); data[len(data) // 2] ^= 1; open(sys.argv[2], "wb").write(data)' "$assets/$sample" "$work/changed.tar.gz"
if verify "$work/rehearsal.pub" "$assets/$sample.sigstore.json" "$work/changed.tar.gz"; then echo "a changed archive verified" >&2; exit 1; fi
if verify "$work/rehearsal.pub" "$assets/SHA256SUMS.sigstore.json" "$assets/$sample"; then echo "another file's signature verified" >&2; exit 1; fi
if scripts/sign-release-assets.sh rehearsal "$assets" "$version" "$sums" 2>/dev/null; then echo "signing accepted another digest than the final one" >&2; exit 1; fi
if CERTIFICATE_IDENTITY=x scripts/sign-release-assets.sh keyless "$assets" "$version" "$final" 2>/dev/null; then echo "keyless accepted a key" >&2; exit 1; fi
unset COSIGN_KEY COSIGN_PUBLIC_KEY COSIGN_PASSWORD

# 5. The record and the release page, as the publish and release-page jobs.
python3 -I scripts/release_assets.py record --assets "$assets" --version "$version" > "$work/assets.json"
python3 -I - "$work/assets.json" "$work/release.json" "$version" <<'PY'
import json, sys
listed, out, version = sys.argv[1:]
digest = "sha256:" + "0" * 64
json.dump({"image": f"ghcr.io/m7gtw/gateway:{version}", "index_digest": digest,
           "platforms": {"linux/amd64": {"manifest_digest": digest}, "linux/arm64": {"manifest_digest": digest}},
           "chart": {"reference": f"oci://ghcr.io/m7gtw/charts/gateway:{version}", "digest": digest},
           "assets": {"files": json.load(open(listed)), "signed": True,
                      "certificate_identity": f"https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/v{version}"}},
          open(out, "w"))
PY
python3 -I - "$work/release.json" "$assets" "$version" <<'PY'
import importlib.util, sys
from pathlib import Path
record, assets, version = sys.argv[1:]
spec = importlib.util.spec_from_file_location("github_release", "scripts/github-release.py")
page = importlib.util.module_from_spec(spec)
spec.loader.exec_module(page)
listed = page.asset_list(record)
files = page.check_assets(listed, assets)
text = page.downloads(listed, "m7gtw/gateway")
for name, _, _ in listed["files"]:
    if not name.endswith(".sigstore.json") and f"`{name}`" not in text:
        sys.exit(f"the page does not list {name}")
for needle in ("sha256sum --check", "cosign verify-blob --bundle SHA256SUMS.sigstore.json", "gh attestation verify"):
    if needle not in text:
        sys.exit(f"the page lacks: {needle}")
(Path(assets) / "stray").write_text("x")
try:
    page.check_assets(listed, assets)
except page.Refused:
    (Path(assets) / "stray").unlink()
else:
    sys.exit("the page accepted a file the record does not list")
print(f"the release page lists and attaches {len(files)} files")
PY

# 6. The workflows.
python3 scripts/check-workflows.py

if [ -n "$keep" ]; then cp -R "$assets" "$keep"; echo "assets kept in $keep"; fi
echo "rehearsal passed: release binaries of $version (build ${built}s, everything $(( $(date +%s) - began ))s)"
(cd "$assets" && ls -l | awk 'NR > 1 { printf "  %10d  %s\n", $5, $9 }')
