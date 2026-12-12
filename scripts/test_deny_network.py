#!/usr/bin/env python3
"""The hermetic gate's network denial (cmd/denynet), for real on this host.

A planted Go test package, outside the repository, runs inside the wrapper
the way the gate's Go rounds run every go test (the whole go command): a test
that dials a public address or resolves a public name fails, and one that
dials loopback or an owned service published on loopback passes. The
wrapper is built and proven by scripts/deny_network.py, as the gate does;
a host where it cannot be proven fails here, never skips.
"""

import os
from pathlib import Path
import socketserver
import subprocess
import sys
import tempfile
import textwrap
import threading
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import deny_network  # noqa: E402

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

# The errors a refused dial or lookup reports: the macOS sandbox's, or no
# route out of the Linux namespace.
REFUSED = ("operation not permitted", "network is unreachable", "no such host")
# In the Linux namespace the system's stub resolver (127.0.0.53 on GitHub's
# runners) is a loopback address of the host, absent inside: the lookup is
# refused, which is the name not resolving.
LOOKUP_REFUSED = REFUSED + ("connection refused",)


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
        runs it (scripts/go-test-shards.sh) unless wrapped is False."""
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

    def test_a_test_resolving_a_public_name_fails(self):
        self.assert_refused("TestPublicName", LOOKUP_REFUSED, also="lookup example.com")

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

    def test_proxy_variables_do_not_reach_the_test(self):
        # A proxy on loopback is reachable, so it would carry HTTP out.
        proxy = "http://127.0.0.1:9"
        result = self.go_test("^TestNoProxy$", "-count=1", HTTP_PROXY=proxy, HTTPS_PROXY=proxy, ALL_PROXY=proxy, https_proxy=proxy)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def test_the_test_cache_works_and_keeps_denied_results_apart(self):
        # A result cached by a plain go test is not taken for a denied run's;
        # a second denied run on an unchanged package comes from the cache.
        plain = self.go_test("^TestLoopback$", wrapped=False)
        self.assertEqual(plain.returncode, 0, plain.stdout + plain.stderr)
        first = self.go_test("^TestLoopback$")
        second = self.go_test("^TestLoopback$")
        self.assertEqual((first.returncode, second.returncode), (0, 0), first.stdout + second.stdout)
        self.assertNotIn("(cached)", first.stdout)
        self.assertIn("--- PASS: TestLoopback", first.stdout)
        self.assertIn("(cached)", second.stdout)

    def test_exit_status_and_signal_pass_through(self):
        self.assertEqual(subprocess.run([self.wrapper, sys.executable, "-I", "-c", "raise SystemExit(3)"]).returncode, 3)
        # On macOS the wrapper becomes the command (exec), so the signal ends
        # it directly; on Linux it reports the child's signal as a shell does.
        self.assertIn(subprocess.run([self.wrapper, "sh", "-c", "kill -TERM $$"]).returncode, (-15, 128 + 15))

    def test_a_service_off_loopback_is_refused(self):
        result = subprocess.run([self.wrapper, "true"], env={**os.environ, "GATEWAY_TEST_REDIS_URL": "redis://10.0.0.5:6379/0"},
                                text=True, capture_output=True)
        self.assertEqual(result.returncode, 1)
        self.assertIn("not on loopback", result.stderr)


class Preparation(unittest.TestCase):
    """prepare() trusts only a wrapper that built and proved its denial."""

    def test_a_build_failure_or_an_unproven_denial_stops(self):
        failed = subprocess.CompletedProcess([], 1, "", "denynet: network denial not proven: example.com resolved")
        unproven_output = subprocess.CompletedProcess([], 0, "something else\n", "")
        for outcomes, message in (([subprocess.CompletedProcess([], 2)], "did not build"),
                                  ([subprocess.CompletedProcess([], 0), failed], "example.com resolved"),
                                  ([subprocess.CompletedProcess([], 0), unproven_output], "not proven")):
            with self.subTest(message=message), tempfile.TemporaryDirectory() as scratch, \
                    patch.object(deny_network.subprocess, "run", side_effect=outcomes):
                with self.assertRaises(deny_network.DenialError) as raised:
                    deny_network.prepare(scratch)
                self.assertIn(message, str(raised.exception))

    def test_the_command_form_runs_with_the_wrapper_or_not_at_all(self):
        with patch.object(deny_network, "prepare", side_effect=deny_network.DenialError("not proven")), \
                patch.object(deny_network.subprocess, "run") as run, \
                patch("sys.stderr"):
            self.assertEqual(deny_network.main(["--", "true"]), 1)
        run.assert_not_called()
        with patch.object(deny_network, "prepare", return_value="/scratch/denynet"), \
                patch.object(deny_network.subprocess, "run", return_value=subprocess.CompletedProcess([], -15)) as run:
            self.assertEqual(deny_network.main(["--", "go", "test"]), 143)
        self.assertEqual(run.call_args.kwargs["env"]["DENYNET"], "/scratch/denynet")
        with patch("sys.stderr"):
            self.assertEqual(deny_network.main(["true"]), 2)


if __name__ == "__main__":
    unittest.main()
