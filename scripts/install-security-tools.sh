#!/bin/sh
# Installs the security scanners and the dead code checks of the gate
# at pinned versions into SECURITY_TOOLS (default
# ~/.cache/m7gtw-tooling/bin), outside the repository.
#
# Every input is pinned in scripts/security-inputs.lock.json: each Go
# tool's module checksum must equal the lock's h1: value before it is built,
# and each release archive's SHA-256 must equal the lock's digest for this
# platform. A checksum file downloaded next to an archive is never trusted.
# The version lines below are read by the advisory capture and must equal the
# lock; scripts/check-security-inputs.py enforces both.
set -eu
cd "$(dirname "$0")/.."
lock=scripts/security-inputs.lock.json
dir="${SECURITY_TOOLS:-$HOME/.cache/m7gtw-tooling/bin}"
mkdir -p "$dir"
GOVULNCHECK=v1.9.0
GOSEC=v2.30.0
GOLANGCI=v2.15.0
DEADCODE=v0.52.0
STATICCHECK=v0.8.2
GITLEAKS=v8.28.0
OSVSCANNER=v2.7.1
CAPSLOCK=v0.3.4
TRIVY=0.76.1
SYFT=1.55.0
ZIZMOR=1.33.1

# pin <tool> <field> [platform]: one value from the lock, standard library only.
pin() {
  python3 -I -c 'import json, sys
tool = json.load(open(sys.argv[1]))["tools"][sys.argv[2]]
value = tool["archives"][sys.argv[4]][sys.argv[3]] if len(sys.argv) > 4 else tool[sys.argv[3]]
print(value)' "$lock" "$@"
}

# Ambient settings must not weaken module verification: the user's go env
# file is ignored, the checksum database stays on, no module is exempt, and
# modules come from a fresh private cache, so a modified cached source cannot
# pass for the pinned one.
work=$(mktemp -d)
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
unset GONOSUMDB GOINSECURE GOPRIVATE GOFLAGS GONOPROXY
export GOENV=off GOSUMDB=sum.golang.org GOPROXY=https://proxy.golang.org GOTOOLCHAIN=local
export GOMODCACHE="$work/mod"
sha256() { python3 -I -c 'import hashlib, sys; print(hashlib.sha256(open(sys.argv[1], "rb").read()).hexdigest())' "$1"; }

# go_check <name> <VERSION>: the module checksum must equal the lock before
# the explicit install line below builds it (sum.golang.org still verifies).
go_check() {
  module=$(pin "$1" module)
  want=$(pin "$1" sum)
  if [ "$(pin "$1" version)" != "$2" ]; then
    echo "$1: installer version $2 differs from $lock" >&2
    exit 1
  fi
  have=$(cd "$work" && go mod download -json "$module@$2" |
    python3 -I -c 'import json, sys; print(json.load(sys.stdin)["Sum"])')
  if [ "$have" != "$want" ]; then
    echo "module checksum mismatch for $module@$2" >&2
    exit 1
  fi
}
# The two static-analysis jobs need only these Go binaries. Their consumers
# verify the module, version and checksum embedded in each binary.
case "${1:-all}" in
  all|go-analysis) ;;
  *) echo "usage: $0 [go-analysis]" >&2; exit 2 ;;
esac
go_check deadcode "$DEADCODE"
GOBIN="$dir" go install "golang.org/x/tools/cmd/deadcode@$DEADCODE"
go_check staticcheck "$STATICCHECK"
GOBIN="$dir" go install "honnef.co/go/tools/cmd/staticcheck@$STATICCHECK"
if [ "${1:-all}" = go-analysis ]; then
  exit 0
fi
go_check govulncheck "$GOVULNCHECK"
GOBIN="$dir" go install "golang.org/x/vuln/cmd/govulncheck@$GOVULNCHECK"
go_check gosec "$GOSEC"
GOBIN="$dir" go install "github.com/securego/gosec/v2/cmd/gosec@$GOSEC"
# gosec's rules again through golangci-lint, which loads by package: gosec
# alone type-checks from file lists that go/packages splits.
go_check golangci "$GOLANGCI"
GOBIN="$dir" go install "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$GOLANGCI"
mv -f "$dir/golangci-lint" "$dir/golangci"
go_check gitleaks "$GITLEAKS"
GOBIN="$dir" go install "github.com/zricethezav/gitleaks/v8@$GITLEAKS"
# The matcher of the malicious-packages check (scripts/check-malicious-packages.py):
# it runs offline against the pinned snapshot built at the end of this script.
go_check osvscanner "$OSVSCANNER"
GOBIN="$dir" go install "github.com/google/osv-scanner/v2/cmd/osv-scanner@$OSVSCANNER"
mv -f "$dir/osv-scanner" "$dir/osvscanner"
# The capability analysis of Go dependencies (scripts/check-go-capabilities.py).
go_check capslock "$CAPSLOCK"
GOBIN="$dir" go install "github.com/google/capslock/cmd/capslock@$CAPSLOCK"

os=$(uname -s); arch=$(uname -m)
case "$os/$arch" in
  Darwin/arm64) platform=darwin/arm64 ;;
  Darwin/x86_64) platform=darwin/amd64 ;;
  Linux/x86_64) platform=linux/amd64 ;;
  Linux/aarch64 | Linux/arm64) platform=linux/arm64 ;;
  *) echo "unsupported platform $os/$arch" >&2; exit 1 ;;
esac
release_tool() { # name VERSION
  if [ "$(pin "$1" version)" != "$2" ]; then
    echo "$1: installer version $2 differs from $lock" >&2
    exit 1
  fi
  base=$(pin "$1" url)
  file=$(pin "$1" file "$platform")
  want=$(pin "$1" sha256 "$platform")
  curl -fsSL -o "$work/$file" "$base/$file"
  have=$(sha256 "$work/$file")
  if [ "$have" != "$want" ]; then
    echo "archive digest mismatch for $file" >&2
    exit 1
  fi
  tar -xzf "$work/$file" -C "$work" "$1"
  install -m 0755 "$work/$1" "$dir/$1"
}
release_tool trivy "$TRIVY"
release_tool syft "$SYFT"
# The GitHub Actions security lint (scripts/check-workflows.py).
release_tool zizmor "$ZIZMOR"
"$dir/trivy" --version | head -1
"$dir/syft" version | grep '^Version'
"$dir/zizmor" --version
# The malicious-packages records of the commit the lock pins, reduced to the
# npm and Go databases the check reads; both digests must equal the lock's.
# Nothing is downloaded when the pinned snapshot is already in place.
python3 -I scripts/check-malicious-packages.py --install --tools "$dir"
# The stamp records what was verified: the tool pins and the SHA-256 of each
# installed binary. check-security-inputs.py --tools compares against it.
python3 -I -c 'import hashlib, json, os, sys
lock = json.load(open(sys.argv[1]))
pins = hashlib.sha256(json.dumps(lock["tools"], sort_keys=True, separators=(",", ":")).encode()).hexdigest()
binaries = {n: hashlib.sha256(open(os.path.join(sys.argv[2], n), "rb").read()).hexdigest() for n in lock["tools"]}
json.dump({"tools_sha256": pins, "binaries": binaries}, open(os.path.join(sys.argv[2], "security-inputs.stamp.json"), "w"), indent=2, sort_keys=True)' "$lock" "$dir"
