"""Hermetic boundaries for the opt-in, paid-provider validation tool."""
from decimal import Decimal
import importlib.util
import http.server
import os
import signal
import sys
import threading
import time
from pathlib import Path
import tempfile
from types import SimpleNamespace
from unittest import mock
import unittest

spec = importlib.util.spec_from_file_location("quota_live", Path(__file__).with_name("verify-quota-live.py"))
live = importlib.util.module_from_spec(spec)
spec.loader.exec_module(live)


def plan():
    return {"providers": [{"provider": "openai", "model": "synthetic-model", "profiles": ["chat_json", "chat_stream"], "rates": {"input_usd_per_million": "1", "output_usd_per_million": "2"}}]}


class LiveBoundaries(unittest.TestCase):
    def test_explicit_known_profiles_and_bounded_spend_and_output(self):
        self.assertEqual(live.validate_plan(plan()), plan())
        for key, value in [("max_requests", 0), ("max_requests", True), ("max_requests", 15), ("max_output_tokens", 257), ("budget_usd", "0"), ("budget_usd", "1.01"), ("budget_usd", "NaN"), ("url", "https://example.invalid")]:
            bad = plan(); bad[key] = value
            with self.subTest(field=key, value=value), self.assertRaises(live.CheckFailure):
                live.validate_plan(bad)
        for key, value in [("provider", "unknown"), ("model", "../outside"), ("profiles", [{}]), ("profiles", ["chat_json", "chat_json"]), ("profiles", ["hosted_tools"]), ("rates", {"input_usd_per_million": "NaN", "output_usd_per_million": "2"}), ("headers", {"Authorization": "synthetic"})]:
            bad = plan(); bad["providers"][0][key] = value
            with self.subTest(field=key), self.assertRaises(live.CheckFailure):
                live.validate_plan(bad)

    def test_plan_call_ceiling_counts_every_selected_profile(self):
        p = plan(); p["max_requests"] = 1
        with self.assertRaises(live.CheckFailure):
            live.validate_plan(p)
        p["max_requests"] = 2
        self.assertEqual(live.validate_plan(p)["max_requests"], 2)

    def test_credentials_are_data_not_shell_and_only_selected_names_loaded(self):
        with tempfile.TemporaryDirectory() as temp:
            file = Path(temp) / "credentials"
            file.write_text("UNUSED_KEY=not-loaded\nexport OPENAI_API_KEY='synthetic-value' # note\nANTHROPIC_API_KEY=other\n")
            with mock.patch.object(live.shlex, "split", wraps=live.shlex.split) as parsed:
                self.assertEqual(live.read_credentials(file, ["OPENAI_API_KEY"]), {"OPENAI_API_KEY": "synthetic-value"})
                parsed.assert_called_once_with("'synthetic-value' # note", comments=True, posix=True)
            for value in ["$(touch marker)", "${OTHER_KEY}", "`id`", "", "'unterminated"]:
                file.write_text("OPENAI_API_KEY=" + value + "\n")
                with self.subTest(value=value), self.assertRaises(live.CheckFailure):
                    live.read_credentials(file, ["OPENAI_API_KEY"])
            self.assertFalse((Path(temp) / "marker").exists())
            file.write_text("OPENAI_API_KEY=first\nOPENAI_API_KEY=second\n")
            with self.assertRaises(live.CheckFailure):
                live.read_credentials(file, ["OPENAI_API_KEY"])

    def test_fixture_requires_owned_local_marker_password_and_canonical_dsn(self):
        env = {"GATEWAY_TEST_DATABASE_URL": "postgres://gateway_test:synthetic@127.0.0.1:1234/gateway_test?sslmode=disable", "GATEWAY_TEST_COMPOSE_PROJECT": "m7gtw-test-" + "a" * 32, "GATEWAY_TEST_RUN_ID": "a" * 32}
        self.assertEqual(live.fixture_database(env), env["GATEWAY_TEST_DATABASE_URL"])
        for key, value in [("GATEWAY_TEST_RUN_ID", ""), ("GATEWAY_TEST_COMPOSE_PROJECT", "wrong"), ("GATEWAY_TEST_DATABASE_URL", env["GATEWAY_TEST_DATABASE_URL"].replace("127.0.0.1", "example.invalid")), ("GATEWAY_TEST_DATABASE_URL", env["GATEWAY_TEST_DATABASE_URL"] + "&host=example.invalid")]:
            bad = dict(env); bad[key] = value
            with self.subTest(field=key), self.assertRaises(live.CheckFailure):
                live.fixture_database(bad)

    def test_native_profile_contracts_are_stateless_and_preserve_required_stream_usage(self):
        path, request = live.request_profile("openai", "chat_stream", 64)
        self.assertEqual(path, "/v1/chat/completions")
        self.assertEqual(request["stream_options"], {"include_usage": True})
        self.assertEqual(request["max_completion_tokens"], 64)
        _, response = live.request_profile("openai", "responses_json", 64)
        self.assertIs(response["store"], False)
        self.assertNotIn("previous_response_id", response)
        self.assertTrue(live.request_profile("gemini", "generate_stream", 64)[0].endswith(":streamGenerateContent?alt=sse"))

    def test_live_opt_in_is_rejected_from_every_gate_context(self):
        for prepare in (False, True):
            with mock.patch.dict(live.os.environ, {"GATEWAY_GATE_RUNNER": "full", "GATEWAY_TEST_REAL_QUOTAS": "1"}, clear=True):
                with self.assertRaisesRegex(live.CheckFailure, "paid_validation_not_gate"):
                    live.execute(SimpleNamespace(prepare_only=prepare), plan(), {}, live.Cancellation())
        with mock.patch.dict(live.os.environ, {}, clear=True):
            with self.assertRaisesRegex(live.CheckFailure, "explicit_real_provider_opt_in"):
                live.execute(SimpleNamespace(prepare_only=False), plan(), {}, live.Cancellation())

    def test_fixed_images_function_tools_and_cache_profiles_are_explicit(self):
        p = plan(); entry = p["providers"][0]
        entry.update(json_image=True, stream_tool=True)
        with self.assertRaisesRegex(live.CheckFailure, "approved_single_image_ceiling"):
            live.validate_plan(p)
        entry["rates"].update(image_input_tokens=8192, max_images=1, image_floor="ceiling")
        live.validate_plan(p)
        import base64
        import struct
        image = base64.b64decode(live.synthetic_png())
        self.assertEqual(image[:8], b"\x89PNG\r\n\x1a\n")
        self.assertEqual(struct.unpack(">II", image[16:24]), (32, 32))
        _, body = live.request_profile("openai", "chat_json", 64, entry)
        self.assertEqual(body["messages"][0]["content"][1]["type"], "image_url")
        _, body = live.request_profile("openai", "chat_stream", 64, entry)
        self.assertEqual(body["tool_choice"], "required")
        _, cache = live.request_profile("anthropic", "messages_cache_write", 64, {}, "synthetic prefix")
        self.assertEqual(cache["system"][0]["cache_control"], {"type": "ephemeral", "ttl": "1h"})
        entry["workspace_id"] = "wrkspc_synthetic"
        with self.assertRaisesRegex(live.CheckFailure, "workspace_header"):
            live.validate_plan(p)

    def test_attempt_and_journey_survive_failure_after_the_send_boundary(self):
        report = {"inference_attempts": 0}
        case = {"provider": "openai", "model": "synthetic-model", "profile": "chat_json", "owner": "a", "request_id": "synthetic-request", "trace_id": "a" * 32, "span_id": "b" * 16}
        observed = []
        class FailedTransport:
            def request(self, *args, **kwargs):
                observed.append((report["inference_attempts"], dict(report["active_case"])))
                raise OSError("synthetic transport failure after send")
        with self.assertRaises(OSError):
            live.recorded_inference(FailedTransport(), report, case, "/v1/chat/completions", {}, "synthetic-key")
        self.assertEqual(observed[0][0], 1)
        self.assertEqual(report["inference_attempts"], 1)
        self.assertEqual(report["active_case"]["request_id"], "synthetic-request")
        self.assertEqual(report["active_case"]["trace_id"], "a" * 32)
        self.assertNotIn("synthetic-key", str(report))
        self.assertNotIn("span_id", report["active_case"])

    def test_redirect_never_forwards_client_authorization_to_second_origin(self):
        hits = []
        class Second(http.server.BaseHTTPRequestHandler):
            def log_message(self, *_args):
                pass
            def do_GET(self):
                hits.append(True)
                self.send_response(200)
                self.end_headers()
                self.wfile.write(b"{}")
        second = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Second)
        class First(Second):
            def do_GET(self):
                self.send_response(302)
                self.send_header("Location", "http://127.0.0.1:" + str(second.server_port) + "/other")
                self.end_headers()
        first = http.server.ThreadingHTTPServer(("127.0.0.1", 0), First)
        threads = []
        try:
            for server in (first, second):
                thread = threading.Thread(target=server.serve_forever)
                thread.start()
                threads.append(thread)
            client = live.Client("http://127.0.0.1:" + str(first.server_port), live.Cancellation(), time.monotonic() + 10)
            status, _, _ = client.request("GET", "/redirect", bearer="synthetic-authorization")
            self.assertEqual(status, 302)
            self.assertEqual(hits, [])
        finally:
            for server in (first, second):
                server.shutdown()
                server.server_close()
            for thread in threads:
                thread.join(timeout=5)
                self.assertFalse(thread.is_alive())

    def test_actual_child_secret_log_fails_without_leak_and_cleans_group(self):
        observed = threading.Event()
        class ObservedGateway(live.Gateway):
            @property
            def log_failure(self):
                return self._log_failure
            @log_failure.setter
            def log_failure(self, value):
                self._log_failure = value
                if value:
                    observed.set()
        with tempfile.TemporaryDirectory() as temporary:
            binary = Path(temporary) / "synthetic-writer"
            secret = "synthetic-child-secret"
            binary.write_text("#!" + sys.executable + "\nimport json,signal,sys\nsignal.signal(signal.SIGTERM,lambda *_:sys.exit(0))\nprint(json.dumps({\"request_id\":\"synthetic-child-secret\"}),flush=True)\nsignal.pause()\n")
            binary.chmod(0o700)
            gateway = ObservedGateway(binary, {"PATH": os.environ.get("PATH", "/usr/bin:/bin")}, [secret], live.Cancellation())
            with self.assertRaisesRegex(live.CheckFailure, "^gateway_log_privacy_or_bound$") as caught:
                with gateway:
                    self.assertTrue(observed.wait(timeout=5), "actual reader did not observe the secret")
            self.assertNotIn(secret, str(caught.exception))
            self.assertEqual(gateway.process.poll(), 0)
            self.assertFalse(gateway.reader.is_alive())
            with self.assertRaises(ProcessLookupError):
                os.killpg(gateway.process.pid, 0)

    def test_response_shape_never_retains_secret_text_arguments_or_unknown_strings(self):
        secret = "synthetic_private_secret"
        body = {"id": secret, "model": "claude-public", "stop_reason": "end_turn", "content": [{"type": "text", "text": secret, "citations": [], secret: secret}, {"type": "tool_use", "input": {"argument": secret}}], "usage": {"input_tokens": 11, "output_tokens": 5, "inference_geo": "global", "service_tier": "standard", "unknown": secret, "nested": {"cache": 0, "region": secret}}}
        shape = live.response_shape(body, "claude-public", [secret])
        encoded = live.json.dumps(shape)
        self.assertNotIn(secret, encoded)
        self.assertNotIn("argument", encoded)
        self.assertEqual(shape["usage"]["input_tokens"], 11)
        self.assertEqual(shape["usage"]["nested"]["cache"], 0)
        self.assertEqual(shape["usage"]["unknown"], {"type": "str"})
        self.assertEqual(shape["usage"]["inference_geo"], "global")
        self.assertEqual(shape["content_blocks"][0]["fields"]["citations"], "list")
        self.assertEqual(shape["content_blocks"][0]["lengths"]["citations"], 0)
        self.assertEqual(shape["top_lengths"]["content"], 2)
        self.assertNotIn(secret, live.json.dumps(live.response_shape(body, secret, [secret])))

    def test_geographic_diagnostic_is_exact_bounded_metadata_not_generic_strings(self):
        for value in ("", "global", "us", "not_available"):
            body = {"usage": {"inference_geo": value, "nested": {"inference_geo": "arbitrary"}, "other": "arbitrary"}}
            shape = live.response_shape(body, "claude-public")
            self.assertEqual(shape["usage"]["inference_geo"], value)
            self.assertEqual(shape["usage"]["nested"]["inference_geo"], {"type": "str"})
            self.assertEqual(shape["usage"]["other"], {"type": "str"})
        for value in ("GLOBAL", "us west", "us-1", "global\n", "a" * 33, "secret_metadata", 1, None, {}):
            shape = live.response_shape({"usage": {"inference_geo": value}}, "claude-public", ["secret_metadata"])
            self.assertEqual(shape["usage"]["inference_geo"], {"type": type(value).__name__})

    def test_anthropic_cache_json_can_include_an_explicitly_approved_image(self):
        bodies = []
        for profile in ("messages_cache_write", "messages_cache_read"):
            path, body = live.request_profile("anthropic", profile, 64, {"json_image": True}, "synthetic unique cache prefix")
            self.assertEqual(path, "/v1/messages")
            self.assertEqual(body["system"][0]["cache_control"], {"type": "ephemeral", "ttl": "1h"})
            self.assertEqual(body["messages"][0]["content"][0]["type"], "image")
            self.assertTrue(live.base64.b64decode(body["messages"][0]["content"][0]["source"]["data"]).startswith(b"\x89PNG"))
            self.assertEqual(body["max_tokens"], 64)
            bodies.append(body)
        self.assertEqual(bodies[0], bodies[1])
        _, plain = live.request_profile("anthropic", "messages_cache_write", 64, {}, "synthetic unique cache prefix")
        self.assertIsInstance(plain["messages"][0]["content"], str)
        _, stream = live.request_profile("anthropic", "messages_stream", 64, {"json_image": True})
        self.assertTrue(stream["stream"])
        self.assertIsInstance(stream["messages"][0]["content"], str)

    def test_gemini_config_uses_the_explicit_official_api_version_base(self):
        p = {"providers": [{"provider": "gemini", "model": "gemini-3.5-flash-lite"}]}
        config = live.make_config(p, 1234, {})
        base = config["providers"][0]["base_url"]
        self.assertEqual(base + "/models/gemini-3.5-flash-lite:generateContent", "https://generativelanguage.googleapis.com/v1beta/models/gemini-3.5-flash-lite:generateContent")
        self.assertEqual(base.count("/v1beta"), 1)

    def test_cache_categories_are_exact_decimal_and_unknown_price_never_zero(self):
        m = {"input_tokens": 100, "output_tokens": 5, "cache_read_tokens": 30, "cache_write_tokens": 10, "cache_write_1h_tokens": 20}
        r = {"input_usd_per_million": "2", "output_usd_per_million": "10", "cache_read_usd_per_million": "0.2", "cache_write_usd_per_million": "2.5", "cache_write_1h_usd_per_million": "4"}
        self.assertEqual(live.measured_cost(m, r), Decimal("0.000241"))
        del r["cache_write_1h_usd_per_million"]
        with self.assertRaises(KeyError):
            live.measured_cost(m, r)
        m["input_tokens"] = 1
        with self.assertRaises(live.CheckFailure):
            live.measured_cost(m, r)


if __name__ == "__main__":
    unittest.main()
