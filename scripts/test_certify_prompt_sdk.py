"""Safety controls for the real prompt SDK certification entry point."""
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "clients/python"))
from m7gtw_prompts import PromptError
SPEC = importlib.util.spec_from_file_location("certify_prompt_sdk", Path(__file__).with_name("certify-prompt-sdk.py"))
module = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(module)


class PromptCertificationControls(unittest.TestCase):
    def test_cli_refuses_unowned_database_before_loading_or_launching(self):
        env = {"PATH": os.environ.get("PATH", ""), "GATEWAY_TEST_DATABASE_URL": "postgres://PRIVATE@cloud.invalid:5432/db"}
        result = subprocess.run([sys.executable, str(Path(module.__file__)), "--binary", "/PRIVATE_GATEWAY"], env=env, capture_output=True, timeout=5)
        self.assertEqual(result.returncode, 1)
        receipt = json.loads(result.stderr)
        self.assertEqual(receipt["result"], "fail")
        self.assertNotIn("PRIVATE", result.stderr.decode())
        self.assertEqual(result.stdout, b"")

    def test_typed_profile_is_explicit_and_keeps_parent_render_flags(self):
        features = module.profile_config("127.0.0.1:1")["features"]
        self.assertTrue(features["prompt_json_schema"])
        for name in ("prompt_registry", "prompt_management", "prompt_render", "prompt_api", "prompt_api_render"):
            self.assertTrue(features[name])

    def test_denial_proof_cannot_accept_success_or_wrong_error_status(self):
        module.expect_prompt_error(lambda: (_ for _ in ()).throw(PromptError(404, "prompt_not_found")), 404)
        with self.assertRaises(module.owned.CertificationError):
            module.expect_prompt_error(lambda: None, 404)
        with self.assertRaises(module.owned.CertificationError):
            module.expect_prompt_error(lambda: (_ for _ in ()).throw(PromptError(403, "scope_forbidden")), 404)


if __name__ == "__main__":
    unittest.main()
