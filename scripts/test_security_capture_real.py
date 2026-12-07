"""Actual pinned-tool regressions; only disposable loopback protocol services."""

import http.server
import os
import shutil
import struct
import unittest
import json
from pathlib import Path
import sys
import tempfile
import threading
from unittest import mock

import security_capture as capture
from security_secrets import environment
from test_process import Cancellation


def require(condition, message):
    if not condition:
        raise AssertionError(message)


def exercise_npm_modes():
    state = {"mode": "clean", "authorization": [], "posts": 0, "gets": 0}

    class Handler(http.server.BaseHTTPRequestHandler):
        def reply(self, status, value):
            body = json.dumps(value).encode()
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def do_POST(self):
            self.rfile.read(int(self.headers.get("Content-Length", "0")))
            state["posts"] += 1
            state["authorization"].append(self.headers.get("Authorization") is not None)
            if state["mode"] == "error":
                return self.reply(503, {"error": "synthetic diagnostic must remain private"})
            data = {} if state["mode"] == "clean" else {"is-number": [{
                "id": 999999001,
                "url": "https://example.invalid/synthetic-advisory",
                "title": "Synthetic local advisory",
                "severity": "high",
                "vulnerable_versions": "<8.0.0",
                "cwe": ["CWE-000"],
                "cvss": {"score": 7.5, "vectorString": None},
            }]}
            self.reply(200, data)

        def do_GET(self):
            state["gets"] += 1
            state["authorization"].append(self.headers.get("Authorization") is not None)
            self.reply(200, {
                "name": "is-number", "dist-tags": {"latest": "8.0.0"},
                "versions": {version: {
                    "name": "is-number", "version": version,
                    "dist": {"tarball": "https://example.invalid/never-fetch.tgz"},
                } for version in ("7.0.0", "8.0.0")},
            })

        def log_message(self, *_args):
            pass

    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    thread = threading.Thread(target=server.serve_forever)
    thread.start()
    results = []
    try:
        with tempfile.TemporaryDirectory(prefix="m7gtw-capture-npm-fixture-") as temp:
            base = Path(temp).resolve()
            registry = "http://127.0.0.1:" + str(server.server_port) + "/"
            for mode in ("clean", "finding", "error"):
                state.update(mode=mode, authorization=[], posts=0, gets=0)
                case = base / mode
                root, payload, work = case / "original", case / "payload", case / "work"
                root.mkdir(parents=True)
                payload.mkdir()
                work.mkdir()
                for tree in capture.NPM_TREES:
                    original, private = root / tree, work / "inputs" / tree
                    original.mkdir()
                    private.mkdir(parents=True)
                    package = {"name": "synthetic-fixture", "version": "1.0.0",
                               "dependencies": {"is-number": "7.0.0"}}
                    lock = {"name": "synthetic-fixture", "version": "1.0.0",
                            "lockfileVersion": 3, "requires": True,
                            "packages": {"": package, "node_modules/is-number": {
                                "version": "7.0.0",
                                "resolved": "https://registry.npmjs.org/is-number/-/is-number-7.0.0.tgz",
                            }}}
                    for location in (private, original):
                        (location / "package.json").write_text(json.dumps(package))
                        (location / "package-lock.json").write_text(json.dumps(lock))
                    (original / ".npmrc").write_text(
                        "//127.0.0.1:" + str(server.server_port)
                        + "/:_authToken=fixture\n")
                with mock.patch.object(capture, "NPM_REGISTRY", registry):
                    try:
                        reports = capture.fetch_npm(work / "inputs", payload, work, environment(work), Cancellation())
                    except capture.BundleError:
                        require(mode == "error", "unexpected fixture rejection; diagnostics suppressed")
                        outcome = {"capture": "rejected"}
                    else:
                        require(mode != "error", "failed endpoint unexpectedly accepted")
                        require(set(reports) == set(capture.NPM_TREES), "incomplete report set")
                        for report in reports.values():
                            require(report["exit_code"] == (1 if mode == "finding" else 0), "wrong captured exit")
                            require(report["vulnerabilities"]["high"] == (1 if mode == "finding" else 0), "missing expected advisory")
                        outcome = {"capture": "accepted", "high": reports["web"]["vulnerabilities"]["high"],
                                   "recorded_exit": reports["web"]["exit_code"]}
                count = len(list((payload / "npm").glob("*.json")))
                require(count == (0 if mode == "error" else len(capture.NPM_TREES)), "wrong accepted report count")
                require(not any(state["authorization"]), "original project credential influenced capture")
                results.append({"case": mode, **outcome, "posts": state["posts"],
                                "packument_gets": state["gets"], "authorization_sent": False,
                                "accepted_report_files": count})
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=5)
    require(not thread.is_alive(), "owned protocol server did not stop")
    return results


class RealNpmContracts(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        if shutil.which("npm") is None:
            if os.environ.get("SECURITY_CAPTURE_REQUIRE_REAL_TOOL") == "1":
                raise AssertionError("npm required for real capture regressions")
            raise unittest.SkipTest("npm absent; full/release require real capture tools")

    def test_anonymous_private_input_capture_clean_finding_and_endpoint_failure(self):
        result = exercise_npm_modes()
        self.assertEqual([r["capture"] for r in result], ["accepted", "accepted", "rejected"])
        self.assertFalse(any(r["authorization_sent"] for r in result))


class RealTrivyContracts(unittest.TestCase):
    def test_forged_bbolt_header_is_rejected_by_actual_pinned_reader(self):
        tool = Path(os.environ.get("SECURITY_TOOLS", str(Path.home() / ".cache/m7gtw-tooling/bin"))) / "trivy"
        if not tool.is_file():
            if os.environ.get("SECURITY_CAPTURE_REQUIRE_REAL_TOOL") == "1":
                self.fail("pinned Trivy required; install-security-tools.sh")
            self.skipTest("Trivy absent; full/release require pinned capture tools")
        with tempfile.TemporaryDirectory(prefix="m7gtw-corrupt-trivy-") as temporary:
            root = Path(temporary).resolve()
            cache, probe = root / "cache", root / "empty"
            (cache / "db").mkdir(parents=True)
            (cache / "policy/content").mkdir(parents=True)
            probe.mkdir()
            date = "2026-01-01T00:00:00Z"
            (cache / "db/metadata.json").write_text(json.dumps({"Version": 2, "UpdatedAt": date,
                "NextUpdate": "2026-01-02T00:00:00Z", "DownloadedAt": date}))
            (cache / "policy/metadata.json").write_text(json.dumps({"MajorVersion": 2,
                "Digest": "sha256:" + "0" * 64, "DownloadedAt": date}))
            (cache / "policy/content/fixture.rego").write_text("package fixture\n")
            data = bytearray(8192)
            data[16:32] = struct.pack("<IIII", 0xED0CDAED, 2, 4096, 0)
            (cache / "db/trivy.db").write_bytes(data)
            env = environment(root)
            version = capture.strict_json(capture.command([tool, "version", "--format", "json"], env, Cancellation()).stdout)
            self.assertEqual(version["Version"], "0.76.1")
            with self.assertRaises(capture.BundleError):
                capture.validate_trivy(cache, tool.parent, env, Cancellation(), probe)


if __name__ == "__main__":
    unittest.main()
