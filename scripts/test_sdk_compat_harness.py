"""Deterministic failure controls for the official-client certification harness."""
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch
from urllib.request import ProxyHandler, build_opener

SPEC = importlib.util.spec_from_file_location("sdk_compat", Path(__file__).with_name("verify-sdk-compat.py"))
module = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(module)


class SDKHarnessControls(unittest.TestCase):
    def test_nonzero_gateway_exit_after_ready_cannot_certify(self):
        # A real local process serves readiness, then exits7 on a controlled action.
        # Wait for that actual exit before leaving the helper; no timing inference.
        with tempfile.TemporaryDirectory() as directory:
            work = Path(directory)
            binary = work / "synthetic-gateway"
            binary.write_text(f"#!{sys.executable}\n" + '''
import json,os
from http.server import BaseHTTPRequestHandler,HTTPServer
cfg=json.load(open(os.environ['GATEWAY_CONFIG']))
host,port=cfg['listen'].split(':')
class Handler(BaseHTTPRequestHandler):
 def log_message(self,*args): pass
 def do_GET(self):
  self.send_response(200);self.end_headers();self.wfile.write(b'ok');self.wfile.flush()
  if self.path=='/exit': os._exit(7)
HTTPServer((host,int(port)),Handler).serve_forever()
''')
            binary.chmod(0o755)
            processes = []
            original = subprocess.Popen

            def start(*args, **kwargs):
                process = original(*args, **kwargs)
                processes.append(process)
                return process

            urls = {family: "http://127.0.0.1:9" for family in module.FAMILIES}
            credentials = {family: "synthetic" for family in module.FAMILIES}
            with patch.object(module, "DATABASE_URL", "postgres://synthetic"), patch.object(module.subprocess, "Popen", start):
                with self.assertRaisesRegex(AssertionError, "exited unexpectedly"):
                    with module.gateway(binary, work, urls, credentials, True, [] ) as (base, *_):
                        with build_opener(ProxyHandler({})).open(base + "/exit", timeout=2) as response:
                            self.assertEqual(response.read(), b"ok")
                        self.assertEqual(processes[0].wait(timeout=5), 7)
            self.assertTrue(all(process.poll() is not None for process in processes))

    def test_sdk_environment_discards_owner_credentials_and_config(self):
        with patch.dict(os.environ, {"GATEWAY_TEST_DATABASE_URL": "postgres://fixture", "OPENAI_API_KEY": "PRIVATE", "GATEWAY_CONFIG": "PRIVATE", "HTTPS_PROXY": "PRIVATE"}, clear=True), patch.object(module, "DATABASE_URL", ""):
            module.isolated_environment()
            self.assertFalse(any("PRIVATE" in value for value in os.environ.values()))
            self.assertEqual(module.DATABASE_URL, "postgres://fixture")


if __name__ == "__main__":
    unittest.main()
