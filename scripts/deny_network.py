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


def _self_test():
    import os
    from pathlib import Path
    import socketserver
    import subprocess
    import sys
    import tempfile
    import textwrap
    import threading
    import unittest

    deny_network = sys.modules[__name__]

    PLANTED = textwrap.dedent("""\
    package planted

    import (
    \t"bufio"
    \t"net"
    \t"net/url"
    \t"os"
    \t"testing"
    \t"time"
    )

    func TestPublicAddress(t *testing.T) {
    \tconn, err := net.DialTimeout("tcp", "1.1.1.1:443", 5*time.Second)
    \tif err != nil {
    \t\tt.Fatal(err)
    \t}
    \tconn.Close()
    }

    func TestPublicName(t *testing.T) {
    \tif _, err := net.LookupHost("example.com"); err != nil {
    \t\tt.Fatal(err)
    \t}
    }

    func TestLoopback(t *testing.T) {
    \tlistener, err := net.Listen("tcp", "127.0.0.1:0")
    \tif err != nil {
    \t\tt.Fatal(err)
    \t}
    \tdefer listener.Close()
    \tgo func() {
    \t\tif conn, err := listener.Accept(); err == nil {
    \t\t\tconn.Close()
    \t\t}
    \t}()
    \tconn, err := net.Dial("tcp", listener.Addr().String())
    \tif err != nil {
    \t\tt.Fatal(err)
    \t}
    \tconn.Close()
    }

    func TestNoProxy(t *testing.T) {
    \tfor _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "https_proxy"} {
    \t\tif value := os.Getenv(name); value != "" {
    \t\t\tt.Fatal(name, "reached the test")
    \t\t}
    \t}
    }

    func TestOwnedService(t *testing.T) {
    \tu, err := url.Parse(os.Getenv("GATEWAY_TEST_DATABASE_URL"))
    \tif err != nil || u.Host == "" {
    \t\tt.Fatal("no service", err)
    \t}
    \tconn, err := net.DialTimeout("tcp", u.Host, 5*time.Second)
    \tif err != nil {
    \t\tt.Fatal(err)
    \t}
    \tdefer conn.Close()
    \tconn.SetDeadline(time.Now().Add(5 * time.Second))
    \tif _, err := conn.Write([]byte("ping\\n")); err != nil {
    \t\tt.Fatal(err)
    \t}
    \tif line, err := bufio.NewReader(conn).ReadString('\\n'); err != nil || line != "ping\\n" {
    \t\tt.Fatal("echo", line, err)
    \t}
    }
    """)

    REFUSED = ("operation not permitted", "network is unreachable", "no such host")

    class Echo(socketserver.StreamRequestHandler):
        def handle(self):
            self.wfile.write(self.rfile.readline())

    class DenyNetwork(unittest.TestCase):

        @classmethod
        def setUpClass(cls):
            cls.scratch = tempfile.TemporaryDirectory(prefix="denynet-test-")
            root = Path(cls.scratch.name)
            cls.wrapper = deny_network.prepare(root)
            cls.module = root / "planted"
            cls.module.mkdir()
            (cls.module / "go.mod").write_text("module planted\n\ngo 1.26\n")
            (cls.module / "planted_test.go").write_text(PLANTED)

        @classmethod
        def tearDownClass(cls):
            cls.scratch.cleanup()

        def go_test(self, pattern, *flags, wrapped=True, **env):
            """go test of the planted package, inside the wrapper as the gate
        runs it (scripts/go-test-shards.py) unless wrapped is False."""
            environment = deny_network.environment({**os.environ, "GOFLAGS": "", **env})
            command = deny_network.go_command(self.wrapper, flags) if wrapped else ["go", "test", *flags]
            return subprocess.run([*command, "-v", "-run", pattern, "."],
                                  cwd=self.module, env=environment, text=True, capture_output=True, timeout=300)

        def assert_refused(self, name, reasons=REFUSED, also=None):
            result = self.go_test("^" + name + "$", "-count=1")
            output = result.stdout + result.stderr
            self.assertNotEqual(result.returncode, 0, output)
            self.assertIn("--- FAIL: " + name, output)
            if also:
                self.assertIn(also, output)
            self.assertTrue(any(reason in output for reason in reasons), output)

        def test_a_test_dialing_a_public_address_fails(self):
            self.assert_refused("TestPublicAddress")

        def test_loopback_and_an_owned_service_stay_reachable(self):
            server = socketserver.ThreadingTCPServer(("127.0.0.1", 0), Echo)
            threading.Thread(target=server.serve_forever, daemon=True).start()
            try:
                port = server.server_address[1]
                result = self.go_test("^(TestLoopback|TestOwnedService)$", "-count=1",
                                      GATEWAY_TEST_DATABASE_URL=f"postgres://user:secret@127.0.0.1:{port}/db")
            finally:
                server.shutdown()
                server.server_close()
            output = result.stdout + result.stderr
            self.assertEqual(result.returncode, 0, output)
            self.assertIn("--- PASS: TestLoopback", output)
            self.assertIn("--- PASS: TestOwnedService", output)

    suite = unittest.TestSuite([
        DenyNetwork('test_a_test_dialing_a_public_address_fails'),
        DenyNetwork('test_loopback_and_an_owned_service_stay_reachable'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    sys.exit(main())
