#!/bin/sh
# Build for the host and keep the Go test process's exit status.
set -eu
# A standalone bootstrap needs a separate job group before the native runner
# exists. Bash job control works in a noninteractive shell on Linux and macOS.
if [ "${1-}" = postgres ] && [ -z "${GATEWAY_TEST_PARENT_SHUTDOWN_GRACE_SECONDS-}" ] && [ -z "${BASH_VERSION-}" ]; then
    exec bash "$0" "$@"
fi
root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
build() {
    cd "$root"
    exec env GOFLAGS= GOOS= GOARCH= go build -o "$scratch/go-test-shards" ./scripts/go-test-shards
}
export M7GTW_TEST_SHARDS_ROOT="$root"
if [ "${1-}" = postgres ]; then
    # A signal to this launcher alone must reach the runner as well. TERM
    # asks it to drain every part; the launcher preserves the original status.
    cancelled=0
    child=
    owned_build=
    stop() {
        cancelled=$1
        if [ -z "$child" ]; then return; fi
        if [ -z "$owned_build" ]; then kill -TERM "$child" 2>/dev/null || :; return; fi
        kill -TERM -- "-$child" 2>/dev/null || return 0
        for tick in 1 2 3 4 5 6 7 8 9 10; do
            kill -0 -- "-$child" 2>/dev/null || return 0
            sleep 0.1
        done
        kill -KILL -- "-$child" 2>/dev/null || :
    }
    trap 'stop 130' INT
    trap 'stop 143' TERM
    await_child() {
        child=$!
        if [ "$cancelled" -ne 0 ]; then stop "$cancelled"; fi
        while :; do
            status=0
            wait "$child" || status=$?
            if [ "$cancelled" -eq 0 ]; then child=; return "$status"; fi
            if ! kill -0 "$child" 2>/dev/null; then exit "$cancelled"; fi
        done
    }
    if [ -z "${GATEWAY_TEST_PARENT_SHUTDOWN_GRACE_SECONDS-}" ]; then
        set -m
        owned_build=yes
    fi
    build &
    await_child
    if [ -n "$owned_build" ]; then set +m; owned_build=; fi
    "$scratch/go-test-shards" "$@" &
    await_child
    exit 0
fi
(build)
"$scratch/go-test-shards" "$@"
