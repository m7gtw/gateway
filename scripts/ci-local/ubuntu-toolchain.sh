#!/usr/bin/env bash
# Bootstrap the development tools inside a dedicated Noble amd64 guest.
# Use an ordinary user. The GitHub-hosted image and its kernel are managed
# separately; this command installs the three tools pinned by the workflow.
set -euo pipefail
source /etc/os-release
[[ "$ID" == ubuntu && "$VERSION_ID" == 24.04 && "$(dpkg --print-architecture)" == amd64 ]]
[[ "$(uname -s)" == Linux && "$(id -u)" != 0 ]]
repo=$(cd "$(dirname "$0")/../.." && pwd)
go_version=$(sed -n 's/^toolchain go//p' "$repo/go.mod")
node_version=$(sed -n 's/^FROM .*node:\([0-9.]*\)-alpine@sha256:.*/\1/p' "$repo/Dockerfile")
python_version=$(sed -n 's/^        python-version: "\([0-9.]*\)"$/\1/p' "$repo/.github/actions/setup/action.yml")
if [[ "$go_version/$node_version/$python_version" != 1.27.5/26.13.1/3.14.7 ]]; then
  echo "The workflow tool versions changed. Refresh and verify the Ubuntu archive digests." >&2
  exit 1
fi
root="$HOME/.local/share/m7gtw-ci"
mkdir -p "$root"
tmp=$(mktemp -d "$root/setup.XXXXXXXX")
trap 'rm -rf "$tmp"' EXIT
install_tool() {
  local name=$1 url=$2 sum=$3 strip=$4
  if [[ -f "$root/$name/.archive-sha256" && "$(<"$root/$name/.archive-sha256")" == "$sum" ]]; then
    return
  fi
  [[ ! -e "$root/$name" ]] || { echo "Existing install at $root/$name needs inspection" >&2; return 1; }
  curl --fail --location --silent --show-error --retry 2 "$url" -o "$tmp/archive"
  printf '%s  %s\n' "$sum" "$tmp/archive" | sha256sum --check --status
  mkdir "$tmp/$name"
  tar --no-same-owner --strip-components="$strip" -xf "$tmp/archive" -C "$tmp/$name"
  printf '%s\n' "$sum" > "$tmp/$name/.archive-sha256"
  mv -T "$tmp/$name" "$root/$name"
}
install_tool "go-$go_version" "https://go.dev/dl/go$go_version.linux-amd64.tar.gz" \
  174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91 1
install_tool "node-$node_version" "https://nodejs.org/dist/v$node_version/node-v$node_version-linux-x64.tar.xz" \
  5c063e46bab0fbc1c17cc445d7ff129cbdcd0471be6ed83b6ab864f8143bc864 1
install_tool "python-$python_version" "https://github.com/actions/python-versions/releases/download/3.14.7-31064857500/python-3.14.7-linux-24.04-x64.tar.gz" \
  76d5ddab6d2dd89a39c06220f6efeda486a48ed481eae97bfc596c74ac3623db 0
# The hosted Python was linked for /opt/hostedtoolcache. Tests and subprocesses
# may start with a clean environment. Keep the loader relative to this private
# installation so they resolve the same library without LD_LIBRARY_PATH.
py="$root/python-$python_version/bin/python3"
if ! env -u LD_LIBRARY_PATH "$py" -V >/dev/null 2>&1; then
  command -v patchelf >/dev/null || { echo "Install the Ubuntu patchelf package in the guest." >&2; exit 1; }
  patchelf --set-rpath '$ORIGIN/../lib' "$(readlink -f "$py")"
fi
env -u LD_LIBRARY_PATH "$py" -c 'import bz2, sqlite3, ssl'

cat > "$tmp/env" <<ENV
export PATH="\$HOME/.local/share/m7gtw-ci/go-$go_version/bin:\$HOME/.local/share/m7gtw-ci/node-$node_version/bin:\$HOME/.local/share/m7gtw-ci/python-$python_version/bin:\$PATH"
export LD_LIBRARY_PATH="\$HOME/.local/share/m7gtw-ci/python-$python_version/lib\${LD_LIBRARY_PATH:+:\$LD_LIBRARY_PATH}"
ENV
source "$tmp/env"
[[ "$(go env GOVERSION)/$(go env GOHOSTARCH)" == "go$go_version/amd64" ]]
[[ "$(node --version)" == "v$node_version" ]]
[[ "$(python3 -c 'import bz2, platform, sqlite3, ssl; print(platform.python_version())')" == "$python_version" ]]
mv -T "$tmp/env" "$root/env"
printf 'Ubuntu %s amd64 | %s | Node %s | %s\n' "$VERSION_ID" "$(go version)" "$(node --version)" "$(python3 --version)"
