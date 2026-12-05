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
OWNER="$owner" python3 -I - "$values" <<'PY'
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
  repository: ghcr.io/{os.environ['OWNER']}/gateway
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
image=$(helm template probe "$chart" --set database.bundled.enabled=true 2>/dev/null | grep -m1 -oE "image: \"?ghcr.io/$owner/gateway:$version\"?" || true)
[ -n "$image" ] || { echo "publish-release-chart: the packaged chart does not render ghcr.io/$owner/gateway:$version" >&2; exit 1; }
if [ "$dry" = "--dry-run" ]; then
  echo "$chart"
  exit 0
fi
helm push "$chart" "oci://ghcr.io/$owner/charts"
echo "pushed oci://ghcr.io/$owner/charts/gateway:$version"
