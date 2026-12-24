#!/bin/sh
# Package the Helm chart for a release and, unless --dry-run, push it to
# oci://ghcr.io/<owner>/charts. The published chart points at
# the release image by default (ghcr.io/<owner>/gateway at the chart's
# appVersion), so `helm install oci://.../gateway --version X` and the
# Terraform module in deploy/terraform/local/ work with no image settings.
# The chart in the repository keeps image gateway:local for local builds.
#
#   scripts/publish-release-chart.sh <owner> <version> <out-dir> [--dry-run]
#
# Expects `helm` on PATH and, for a push, an earlier `helm registry login`.
set -eu
[ $# -ge 3 ] || { echo "usage: $0 <owner> <version> <out-dir> [--dry-run]" >&2; exit 2; }
owner=$(printf '%s' "$1" | tr '[:upper:]' '[:lower:]')
version=$2
out=$3
dry=${4:-}
# Delivery supplies the OCI namespace and the image the chart installs.
target=${RELEASE_CHART_TARGET-oci://ghcr.io/$owner/charts}
image_repository=${RELEASE_CHART_IMAGE-ghcr.io/$owner/gateway}
: "${target:?missing chart target}" "${image_repository:?missing image repository}"
case "$version" in
  [0-9]*.[0-9]*.[0-9]*) ;;
  *) echo "publish-release-chart: '$version' is not a release version" >&2; exit 2 ;;
esac
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cp -R deploy/helm/gateway "$work/gateway"
values="$work/gateway/values.yaml"
# Exactly the two lines of the image block; anything else stops the run, so a
# changed values.yaml cannot publish a chart that still points at a local tag.
IMAGE_REPOSITORY="$image_repository" python3 -I - "$values" <<'PY'
import os, sys
path = sys.argv[1]
s = open(path).read()
old = """image:
  # The tag scripts/build-image.sh and Compose produce. No image is published:
  # build it, then load it into the cluster or push it to your registry and
  # set repository plus digest (operations guide, "The image").
  repository: gateway
  tag: local
"""
new = f"""image:
  # The release image this chart was published with (its appVersion). Set
  # digest to pin it, or repository and tag for your own registry.
  repository: {os.environ['IMAGE_REPOSITORY']}
  tag: ""
"""
if s.count(old) != 1:
    sys.exit("publish-release-chart: the image block of values.yaml changed; update this script")
open(path, "w").write(s.replace(old, new))
PY
helm lint "$work/gateway" >/dev/null
mkdir -p "$out"
helm package "$work/gateway" --version "$version" --app-version "$version" --destination "$out" >/dev/null
chart="$out/gateway-$version.tgz"
[ -f "$chart" ] || { echo "publish-release-chart: $chart was not written" >&2; exit 1; }
image="$image_repository:$version"
rendered=$(helm template probe "$chart" --set database.bundled.enabled=true)
if ! printf '%s\n' "$rendered" | sed -n 's/^ *image: //p' | grep -Fx -e "$image" -e "\"$image\"" >/dev/null; then
  echo "publish-release-chart: the packaged chart does not render $image" >&2
  exit 1
fi
if [ "$dry" = "--dry-run" ]; then
  echo "$chart"
  exit 0
fi
# Delivery may resume after the chart push. Compare the member contents
# because Helm's tar timestamps can change between packaging runs.
if [ "${RELEASE_CHART_IMMUTABLE:-0}" = 1 ]; then
  ref="${target#oci://}/gateway:$version"
  if crane digest "$ref" >/dev/null 2>"$work/chart.err"; then
    mkdir "$work/remote"
    helm pull "$target/gateway" --version "$version" --destination "$work/remote"
    python3 -I - "$chart" "$work/remote/gateway-$version.tgz" <<'PY'
import hashlib
import sys
import tarfile

def contents(path):
    with tarfile.open(path) as archive:
        return sorted((item.name, hashlib.sha256(archive.extractfile(item).read()).hexdigest())
                      for item in archive if item.isfile())

if contents(sys.argv[1]) != contents(sys.argv[2]):
    sys.exit("the published chart has different contents; versions are immutable")
PY
    echo "$ref already holds this chart; nothing to push"
    exit 0
  fi
  if ! grep -Eq '^Error: GET [^ ]+: (MANIFEST_UNKNOWN|NAME_UNKNOWN): ' "$work/chart.err"; then
    echo "cannot tell whether $ref exists; refusing to push" >&2
    exit 1
  fi
fi
helm push "$chart" "$target"
echo "pushed $target/gateway:$version"
