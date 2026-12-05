#!/bin/sh
# Dead code check: unused Go code fails every gate mode, not only a
# release. Two pinned tools (scripts/security-inputs.lock.json, installed by
# scripts/install-security-tools.sh):
#   deadcode     functions no binary (cmd/, scripts/) reaches, without tests,
#                so a helper only tests call is reported: it belongs in a
#                _test.go file of its package
#   staticcheck  U1000 without tests: unused constants, variables, types and
#                fields, which deadcode does not see
# Accepted deadcode findings are scripts/dead-code-allow.txt, each with its
# reason; functions declared in the test-support packages of
# scripts/test-support-packages.txt are skipped (a Go test proves only tests
# import those). An accepted U1000 finding is annotated in place with
# //lint:ignore U1000 and the reason; there is none.
#
# The embedded console (web/dist) must exist: without it staticcheck cannot
# compile the packages that import web, and reports nothing for them.
set -eu
cd "$(dirname "$0")/.."
tools="${SECURITY_TOOLS:-$HOME/.cache/m7gtw-tooling/bin}"
for tool in deadcode staticcheck; do
  if [ ! -x "$tools/$tool" ]; then
    echo "dead code check: missing $tool in $tools; run scripts/install-security-tools.sh (pinned versions, needs the network once)" >&2
    exit 2
  fi
done
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
"$tools/deadcode" -test=false ./... >"$work/raw"
# Inverse control: an analysis that loaded no binary would report nothing.
if [ -z "$("$tools/deadcode" -whylive=github.com/m7gtw/gateway/internal/gateway.New ./...)" ]; then
  echo "deadcode found no path from main to gateway.New: the analysis is not seeing the binaries" >&2
  exit 1
fi
sed -E 's/:[0-9]+:[0-9]+: unreachable func: / /' "$work/raw" >"$work/found"
sed -e '/^#/d' -e '/^[[:space:]]*$/d' scripts/dead-code-allow.txt >"$work/allow"
sed -e '/^#/d' -e '/^[[:space:]]*$/d' scripts/test-support-packages.txt >"$work/support"
# A finding is "<file> <function>"; its package directory is the file's.
dead=$(awk -v allow="$work/allow" -v support="$work/support" '
  BEGIN {
    while ((getline line < allow) > 0) allowed[line] = 1
    while ((getline line < support) > 0) skipped[line] = 1
  }
  {
    dir = $1
    sub(/\/[^\/]*$/, "", dir)
    if (!($0 in allowed) && !(dir in skipped)) print
  }' "$work/found")
# Both tools run before the verdict, so one run lists everything to remove.
failed=0
if [ -n "$dead" ]; then
  echo "dead code (delete it, or move a helper only tests call into a _test.go file of its package):" >&2
  echo "$dead" >&2
  failed=1
fi
# An allow list entry that no longer matches is itself dead: remove it.
stale=$(grep -vxF -f "$work/found" "$work/allow" || [ $? -eq 1 ])
if [ -n "$stale" ]; then
  echo "scripts/dead-code-allow.txt accepts findings deadcode no longer reports; remove them:" >&2
  echo "$stale" >&2
  failed=1
fi
if ! "$tools/staticcheck" -tests=false -checks U1000 ./... >"$work/unused"; then
  echo "unused code (staticcheck U1000; delete it):" >&2
  cat "$work/unused" >&2
  failed=1
fi
if [ "$failed" -ne 0 ]; then
  exit 1
fi
echo "dead code check passed"
