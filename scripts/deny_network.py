#!/usr/bin/env python3
"""Outbound network denied for the hermetic gate's Go tests.

prepare() builds cmd/denynet into a private directory and runs its -prove
on this host, with the caller's environment (so the owned services it will
relay are proven reachable): a wrapped child must reach loopback and every
owned service, and be refused a public address and a public name. A Go round
then runs its go test commands inside it; a wrapper that
does not build or does not prove its denial stops the round, never a silent
pass without it.

A Go round runs the whole go command inside the wrapper (go_command), not
each test binary through `go test -exec`, which would turn the test result
cache off: the build needs no network (modules come from the module cache,
GOPROXY=off, the local toolchain), and DENIED_FLAGS keep the results of a
denied run apart from those of a run without the denial in the cache.

As a command it prepares the wrapper and runs the rest of the line with
DENYNET set to its path:

    python3 scripts/deny_network.py -- sh -c '"$DENYNET" go test ./...'
"""

import os
from pathlib import Path
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parent.parent


class DenialError(Exception):
    pass


# A link-time setting that no package reads: it changes every test
# binary's identity, so a result cached by a plain `go test` is never
# taken for a denied run's, while the compiled packages stay shared.
DENIED_FLAGS = ["-ldflags=-X=main.gatewayNetworkDenied=1"]


def go_command(wrapper, flags):
    """The argument vector of a `go test` run inside the wrapper."""
    return [wrapper, "go", "test", *DENIED_FLAGS, *flags]


def environment(base):
    """The environment of a wrapped go command: no module download and no
    toolchain switch, which would need the network the wrapper denies."""
    return {**base, "GOPROXY": "off", "GOTOOLCHAIN": "local"}


def prepare(directory, env=None):
    """The path of a wrapper proven to deny the network on this host."""
    binary = Path(directory) / "denynet"
    if subprocess.run(["go", "build", "-o", str(binary), "./cmd/denynet"], cwd=ROOT).returncode:
        raise DenialError("the network-denial wrapper (cmd/denynet) did not build")
    proof = subprocess.run([str(binary), "-prove"], cwd=ROOT, env=env, text=True, capture_output=True)
    if proof.returncode or not proof.stdout.startswith("network denial proven"):
        raise DenialError("network denial is not proven on this host: " + (proof.stderr.strip() or proof.stdout.strip()))
    print(proof.stdout.strip(), flush=True)
    return str(binary)


def main(argv=None):
    argv = sys.argv[1:] if argv is None else argv
    if argv[:1] != ["--"] or len(argv) < 2:
        print("usage: deny_network.py -- COMMAND [ARG...]", file=sys.stderr)
        return 2
    with tempfile.TemporaryDirectory(prefix="denynet-") as scratch:
        try:
            wrapper = prepare(scratch)
        except (DenialError, OSError) as error:
            print(f"deny_network: {error}", file=sys.stderr)
            return 1
        status = subprocess.run(argv[1:], env={**os.environ, "DENYNET": wrapper}).returncode
    return 128 - status if status < 0 else status


if __name__ == "__main__":
    sys.exit(main())
