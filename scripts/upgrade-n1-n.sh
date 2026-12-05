#!/usr/bin/env bash
# N-1/N rolling-upgrade test: builds the previous release (N-1) from a
# git ref in a temporary directory and the current tree (N), then runs
# TestUpgradeN1N in internal/deploytest against one PostgreSQL database.
#
#   scripts/upgrade-n1-n.sh [--previous <git ref>] [--keep]
#
# The previous ref is, in order: --previous, $GATEWAY_UPGRADE_PREVIOUS_REF,
# or the newest released version in CHANGELOG.md (tag v<version>). PostgreSQL
# is $GATEWAY_UPGRADE_DATABASE_URL (a server where the test may create and
# drop a database), or an owned ephemeral postgres:16.15-alpine container (pinned by digest) that
# is removed with its volumes at the end. Requires git, go, and docker when
# no database URL is given. See https://m7gtw.com/docs/operate/upgrade-n1-n/.
set -euo pipefail

here="$(cd "$(dirname "$0")/.." && pwd)"
previous="${GATEWAY_UPGRADE_PREVIOUS_REF:-}"
keep=0
while [ $# -gt 0 ]; do
	case "$1" in
	--previous) previous="$2"; shift 2 ;;
	--keep) keep=1; shift ;;
	-h|--help) sed -n '2,14p' "$0"; exit 0 ;;
	*) echo "unknown argument: $1" >&2; exit 2 ;;
	esac
done

if [ -z "$previous" ]; then
	released="$(sed -n 's/^## \[\([0-9][0-9.]*\)\].*/\1/p' "$here/CHANGELOG.md" | head -n 1)"
	if [ -n "$released" ]; then
		previous="v$released"
	else
		echo "No released version in CHANGELOG.md and no --previous: name the N-1 git ref (a release tag or an accepted commit)." >&2
		exit 2
	fi
fi

top="$(git -C "$here" rev-parse --show-toplevel)"
prefix="$(git -C "$here" rev-parse --show-prefix)"
prefix="${prefix%/}"
if ! git -C "$top" rev-parse --verify --quiet "$previous^{commit}" >/dev/null; then
	echo "git ref $previous is not available here (fetch the tag or commit first)." >&2
	exit 2
fi
work="$(mktemp -d "${TMPDIR:-/tmp}/gateway-upgrade.XXXXXX")"
container=""
cleanup() {
	if [ -n "$container" ]; then
		docker rm -f -v "$container" >/dev/null 2>&1 || true
	fi
	if [ "$keep" = 0 ]; then
		rm -rf "$work"
	else
		echo "kept $work"
	fi
}
trap cleanup EXIT

echo "N-1: $previous ($(git -C "$top" rev-parse --short "$previous^{commit}"))"
echo "N:   $(git -C "$top" rev-parse --short HEAD) plus the working tree"
mkdir -p "$work/previous"
if [ -n "$prefix" ]; then
	git -C "$top" archive "$previous" "$prefix" | tar -x -C "$work/previous"
	src="$work/previous/$prefix"
else
	git -C "$top" archive "$previous" | tar -x -C "$work/previous"
	src="$work/previous"
fi
# The binary embeds the console build. The upgrade test exercises the API,
# so when the old tree has no build its source is not rebuilt: the current
# build is embedded instead (the console is not under test).
if [ ! -d "$here/web/dist" ]; then
	echo "build the console first: npm --prefix web ci && npm --prefix web run build" >&2
	exit 2
fi
if [ ! -d "$src/web/dist" ]; then
	cp -R "$here/web/dist" "$src/web/dist"
fi
(cd "$src" && go build -o "$work/gateway-previous" ./cmd/gateway)
(cd "$here" && go build -o "$work/gateway-current" ./cmd/gateway)

database="${GATEWAY_UPGRADE_DATABASE_URL:-}"
if [ -z "$database" ]; then
	container="cc-upgrade-pg-$$"
	password="$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')"
	docker run -d --name "$container" -e POSTGRES_PASSWORD="$password" -e POSTGRES_DB=gw -p 127.0.0.1::5432 postgres:16.15-alpine@sha256:0cefaabd882e42bcb2a2f3dc56d3ce4770560ba62fd7f197f1a2e008fd5731ab >/dev/null
	port="$(docker port "$container" 5432/tcp | head -n 1 | sed 's/.*://')"
	i=0
	until docker exec "$container" pg_isready -U postgres -d gw >/dev/null 2>&1; do
		i=$((i + 1))
		if [ "$i" -gt 60 ]; then
			echo "PostgreSQL did not start" >&2
			exit 1
		fi
		sleep 1
	done
	database="postgres://postgres:$password@127.0.0.1:$port/gw?sslmode=disable"
fi

cd "$here"
GATEWAY_UPGRADE_PREVIOUS_BINARY="$work/gateway-previous" \
	GATEWAY_UPGRADE_CURRENT_BINARY="$work/gateway-current" \
	GATEWAY_UPGRADE_DATABASE_URL="$database" \
	go test -count=1 -v -run '^TestUpgradeN1N$' ./internal/deploytest/
