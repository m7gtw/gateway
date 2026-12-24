#!/bin/sh
# Build the gateway, console embedded, for every target a release ships
# (linux, darwin and windows on amd64 and arm64) and write the files the
# release page carries: six archives, the OpenAPI document and SHA256SUMS
# (scripts/release_assets.py). Nothing is uploaded.
# usage: scripts/build-release-binaries.sh OUT_DIR [VERSION]
#   OUT_DIR   a new directory for the assets
#   VERSION   the release's version (release/next-version's), stamped into
#             every executable and the file names; without it, the version
#             deploy/npx/package.json declares (rehearsals)
#
# The same build as the image's (Dockerfile): CGO off, -trimpath, no VCS
# stamp read from the checkout, symbols stripped, and the version, the commit
# and whether the tree had changes linked in. With the same Go toolchain and
# the same console build, a rebuild of the same commit gives the same
# executables; SOURCE_DATE_EPOCH (the commit time) is the only time in the
# archives.
#
# RELEASE_TRUST_KEYS names the vendor's public licence keys for an official
# build, placed for the build and restored after, as in
# scripts/build-release-image.sh. RELEASE_BINARIES_ALLOW_MODIFIED=1 lets a
# local rehearsal build a modified tree; the executables say so.
# GATEWAY_SKIP_UI_BUILD=1 reuses an existing web/dist: rehearsals, and the
# second and third targets of one CI job, whose first target built it from
# the same tree.
#
# The release build splits in two steps, so its jobs end within minutes (all
# six at once took eight to ten minutes on a 4-vCPU runner):
#   RELEASE_BINARIES_GOOS=linux|darwin|windows builds only that system's two
#       executables into OUT_DIR/<goos>-<arch>/ and packs nothing; stdout's one
#       line is the SHA-256 of their sorted `sha256sum` listing
#   RELEASE_BINARIES_GOARCH=amd64|arm64 likewise builds only that architecture
#       for all three systems. The two filters can be combined.
#   RELEASE_BINARIES_FROM=DIR packs the six executables DIR holds (the three
#       jobs' outputs, checked by the caller against their listings) instead
#       of building them, then runs the host's one as below
# Needs Go, Node.js with npm, Python 3 and git.
set -eu
cd "$(dirname "$0")/.."
if [ "$#" -lt 1 ] || [ "$#" -gt 2 ]; then echo 'usage: scripts/build-release-binaries.sh OUT_DIR [VERSION]' >&2; exit 2; fi
out=$1
expected="${2:-}"
if [ -e "$out" ]; then echo 'output directory must not exist' >&2; exit 2; fi
revision=$(git rev-parse HEAD)
status=$(git status --porcelain --untracked-files=all)
if [ -n "$status" ]; then
  if [ "${RELEASE_BINARIES_ALLOW_MODIFIED:-}" != 1 ]; then
    echo 'the working tree has changes; release binaries are built from a clean commit' >&2
    exit 1
  fi
  modified=true
else
  modified=false
fi
if [ -n "$expected" ]; then
  # The version release/next-version declares, which a tag must name.
  version=$expected
else
  version=$(sed -n 's/^ *"version": *"\([^"]*\)".*/\1/p' deploy/npx/package.json)
  if [ -z "$version" ]; then echo 'deploy/npx/package.json declares no version' >&2; exit 1; fi
fi
work=$(mktemp -d)
restore=false
cleanup() {
  status=$?
  rm -rf "$work"
  if [ "$restore" = true ]; then git checkout -- internal/license/trust-keys.json || status=1; fi
  exit "$status"
}
trap cleanup EXIT
if [ -n "${RELEASE_TRUST_KEYS:-}" ]; then
  [ -f "$RELEASE_TRUST_KEYS" ] || { echo "RELEASE_TRUST_KEYS: $RELEASE_TRUST_KEYS not found" >&2; exit 1; }
  restore=true
  cp "$RELEASE_TRUST_KEYS" internal/license/trust-keys.json
fi
SOURCE_DATE_EPOCH=$(git log -1 --format=%ct HEAD)
export SOURCE_DATE_EPOCH
# Ambient build flags must not change the executables.
unset GOFLAGS
began=$(date +%s)
only=${RELEASE_BINARIES_GOOS:-}
arch=${RELEASE_BINARIES_GOARCH:-}
from=${RELEASE_BINARIES_FROM:-}
case "$only" in '' | linux | darwin | windows) ;; *) echo 'RELEASE_BINARIES_GOOS must be linux, darwin or windows' >&2; exit 2 ;; esac
case "$arch" in '' | amd64 | arm64) ;; *) echo 'RELEASE_BINARIES_GOARCH must be amd64 or arm64' >&2; exit 2 ;; esac
if [ -n "$only$arch" ] && [ -n "$from" ]; then echo 'release binary filters do not combine with RELEASE_BINARIES_FROM' >&2; exit 2; fi
# Packing executables built elsewhere needs no console: they embed it.
if [ -z "$from" ] && [ "${GATEWAY_SKIP_UI_BUILD:-0}" != 1 ]; then
  # Stdout carries one line only, the digest at the end: the tools' own
  # output goes to stderr.
  npm --prefix web ci --no-audit --no-fund >&2
  npm --prefix web run build >&2
fi
if [ -z "$from" ]; then
  if [ ! -f web/dist/index.html ]; then echo 'web/dist is missing' >&2; exit 1; fi
  echo "console built in $(( $(date +%s) - began ))s" >&2
fi
if [ -z "$only$arch" ]; then go run ./cmd/edition -out "$work/edition" >&2; fi
# The six targets build at once: one at a time took 56 s each (5.6 minutes
# of the release's 7-minute binaries job), most of it in single-threaded
# links. The builds are reproducible (-trimpath, no VCS stamp, the commit's
# time), so the order changes nothing; each one's log is printed after it,
# and any failure fails the script.
mkdir -p "$work/logs"
pids=
set -- linux amd64 linux arm64 darwin amd64 darwin arm64 windows amd64 windows arm64
if [ -n "$from" ]; then
  # The executables come from the build jobs; nothing is built here.
  set --
  [ -d "$from" ] || { echo "RELEASE_BINARIES_FROM: $from is not a directory" >&2; exit 1; }
  mkdir -p "$work/binaries"
  cp -R "$from"/. "$work/binaries/"
fi
while [ "$#" -gt 0 ]; do
  goos="$1"; goarch="$2"; shift 2
  if [ -n "$only" ] && [ "$goos" != "$only" ]; then continue; fi
  if [ -n "$arch" ] && [ "$goarch" != "$arch" ]; then continue; fi
  extension=''; if [ "$goos" = windows ]; then extension='.exe'; fi
  (
    started=$(date +%s)
    CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build -trimpath -buildvcs=false -ldflags "-s -w -X main.version=$version -X main.revision=$revision -X main.modified=$modified" -o "$work/binaries/$goos-$goarch/gateway$extension" ./cmd/gateway >&2
    echo "$goos/$goarch built in $(( $(date +%s) - started ))s" >&2
  ) > "$work/logs/$goos-$goarch.log" 2>&1 &
  pids="$pids $!:$goos-$goarch"
done
failed=
for entry in $pids; do
  if ! wait "${entry%%:*}"; then failed="$failed ${entry#*:}"; fi
  cat "$work/logs/${entry#*:}.log" >&2
done
if [ -n "$failed" ]; then echo "release binaries failed to build:$failed" >&2; exit 1; fi
if [ -n "$only$arch" ]; then
  mkdir -p "$out"
  cp -R "$work/binaries"/. "$out/"
  listing=$(cd "$out" && find . -type f | LC_ALL=C sort | xargs sha256sum | sha256sum | cut -d' ' -f1)
  echo "release executables of $version for ${only:-all systems}/${arch:-all architectures} built in $(( $(date +%s) - began ))s; listing $listing" >&2
  echo "$listing"
  exit 0
fi
sums=$(python3 -I scripts/release_assets.py pack --binaries "$work/binaries" --edition "$work/edition" \
  --version "$version" --epoch "$SOURCE_DATE_EPOCH" --out "$out")
# The builder's own executable, read back out of its archive, must say what
# was built: a wrong stamp fails here, before anything is scanned or signed.
host="$(go env GOHOSTOS)-$(go env GOHOSTARCH)"
extension=''; archive=tar.gz
if [ "$(go env GOHOSTOS)" = windows ]; then extension='.exe'; archive=zip; fi
python3 -I scripts/release_assets.py binary --archive "$out/m7gtw-$version-$host.$archive" --version "$version" --out "$work/host$extension"
"$work/host$extension" version | python3 -I -c 'import json, sys
got = json.load(sys.stdin)
version, revision, modified, platform = sys.argv[1:]
want = {"product": "m7gtw", "version": version, "revision": revision, "modified": modified == "true", "platform": platform.replace("-", "/")}
bad = {k: got.get(k) for k, v in want.items() if got.get(k) != v}
if bad:
    sys.exit("the built executable reports " + json.dumps(bad, sort_keys=True))' "$version" "$revision" "$modified" "$host"
echo "release binaries of $version built in $(( $(date +%s) - began ))s; SHA256SUMS $sums" >&2
# The only line on stdout: the digest the later jobs check the assets against.
echo "$sums"
