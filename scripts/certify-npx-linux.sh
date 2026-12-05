#!/bin/sh
# Certify the local NPX tarball on Linux by running
# scripts/certify-npx.py inside a pinned Node 22 container that shares the
# network namespace of an owned PostgreSQL container, so the database is on
# the container's loopback as certify-npx.py requires.
#
# usage: scripts/certify-npx-linux.sh <postgres-container> <platform> [tarball]
#   postgres-container  an owned PostgreSQL 16 container (user postgres,
#                       password in PGPASSWORD, database gw, port 5432)
#   platform            linux/arm64 or linux/amd64 (amd64 runs emulated on an
#                       arm64 host; the report names the platform it ran on)
# The JSON receipt goes to stdout. Nothing is published and no provider is
# called; the run's temporary files live inside the removed container.
set -eu
cd "$(dirname "$0")/.."
pg=${1:?postgres container}
platform=${2:?linux/arm64 or linux/amd64}
tarball=${3:-dist/npx/m7gtw-0.0.1-rc.2.tgz}
case "$platform" in linux/arm64|linux/amd64) ;; *) echo 'platform must be linux/arm64 or linux/amd64' >&2; exit 2 ;; esac
case "$tarball" in /*|*..*) echo 'tarball must be a path inside the repository' >&2; exit 2 ;; esac
[ -f "$tarball" ] || { echo "missing $tarball: run scripts/package-npx.sh all" >&2; exit 2; }
: "${PGPASSWORD:?set PGPASSWORD to the fixture password}"
# node:22-bookworm, pinned by its multi-platform index digest.
image='node:22-bookworm@sha256:e13726ca604184d7a91fcacab1fc09eefd642dc28e79ac34e85540dd93b78cfb'
run_id=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
# The password travels as an environment variable, not on the command line,
# and is percent-encoded into the URL inside the container.
exec docker run --rm --platform "$platform" --network "container:$pg" \
  -v "$PWD:/src:ro" -e TMPDIR=/tmp -e GATEWAY_TEST_RUN_ID="$run_id" -e PGPASSWORD \
  "$image" sh -c 'GATEWAY_TEST_DATABASE_URL="postgres://postgres:$(python3 -c "import os,urllib.parse;print(urllib.parse.quote(os.environ[\"PGPASSWORD\"],safe=\"\"))")@127.0.0.1:5432/gw?sslmode=disable" exec python3 /src/scripts/certify-npx.py "$1"' sh "/src/$tarball"
