"""Real loopback HTTP tests; no provider, database or owner credentials."""
from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
import socket
from pathlib import Path
import sys
import threading
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from m7gtw_prompts import PromptClient, PromptError, PromptProtocolError, PromptTransportError

TOKEN = "PRIVATE_SYNTHETIC_GATEWAY_KEY"
DIGEST = "a" * 64


def value(rendered=False, revision=1):
    result = {"id": "support", "revision": revision, "content_hash": DIGEST,
              "messages": [{"role": "user", "content": "Hello {{input}}"}]}
    if not rendered:
        result.update(schema_profile="flat_strings_v1", variables={"input": {"required": True, "min_length": 1, "max_length": 8192}})
    return result


@contextmanager
def server(responder):
    state = []
    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *_args):
            pass
        def do_POST(self):
            self.do_GET()
        def do_PUT(self):
            self.do_GET()
        def do_GET(self):
            raw = self.rfile.read(int(self.headers.get("Content-Length", "0")))
            state.append({"path": self.path, "headers": dict(self.headers), "body": raw})
            status, headers, body = responder(state[-1])
            body = body if isinstance(body, bytes) else json.dumps(body).encode()
            self.send_response(status)
            for key, item in headers.items():
                self.send_header(key, item)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
    http = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    http.daemon_threads = True
    thread = threading.Thread(target=http.serve_forever, kwargs={"poll_interval": 0.01})
    thread.start()
    try:
        yield "http://127.0.0.1:" + str(http.server_port), state
    finally:
        http.shutdown()
        http.server_close()
        thread.join(timeout=2)
        if thread.is_alive():
            raise AssertionError("owned HTTP test thread survived")


def ok(body):
    return 200, {"Content-Type": "application/json"}, body


class PromptClientTests(unittest.TestCase):
    def test_get_and_render_by_label(self):
        # Prompt_labels: the label travels in the query or the
        # body, and the answer must name the label it resolved.
        def respond(request):
            if request["path"].endswith("/render"):
                body = json.loads(request["body"])
                result = value(True, revision=3)
                result["label"] = body["label"]
                return ok(result)
            result = value(revision=3)
            result["label"] = "staging"
            return ok(result)
        with server(respond) as (url, calls):
            client = PromptClient(url, TOKEN)
            self.assertEqual(client.get("support", label="staging").revision, 3)
            self.assertEqual(client.render("support", {"input": "x"}, label="production").revision, 3)
            self.assertEqual(calls[0]["path"], "/v1/prompts/support?label=staging")
            self.assertEqual(json.loads(calls[1]["body"]), {"variables": {"input": "x"}, "label": "production"})
            with self.assertRaises(PromptProtocolError):
                client.get("support", label="canary")
            with self.assertRaises(ValueError):
                client.get("support", label="Prod uction")
        with server(lambda request: ok(value())) as (url, _):
            with self.assertRaises(PromptProtocolError):
                PromptClient(url, TOKEN).get("support", label="staging")

    def test_get_render_version_and_literal_variables(self):
        def respond(request):
            if request["path"].endswith("/render"):
                body = json.loads(request["body"])
                result = value(True)
                result["messages"][0]["content"] = body["variables"]["input"]
                return ok(result)
            return ok(value())
        with server(respond) as (url, calls):
            client = PromptClient(url, TOKEN)
            published = client.get("support", revision=1)
            result = client.render("support", {"input": "{{other}} λ"}, revision=1,
                                   request_id="client-123", traceparent="00-" + "a"*32 + "-" + "b"*16 + "-01")
            self.assertEqual(published.revision, 1)
            self.assertEqual(published.content_hash, DIGEST)
            self.assertEqual(result.as_messages(), [{"role": "user", "content": "{{other}} λ"}])
            self.assertEqual(calls[0]["path"], "/v1/prompts/support?revision=1")
            self.assertEqual(calls[1]["headers"]["X-Request-Id"], "client-123")
            self.assertEqual(calls[1]["headers"]["Authorization"], "Bearer " + TOKEN)
            with self.assertRaises(TypeError):
                published.variables["new"] = None
            self.assertNotIn(TOKEN, repr(client))

    def test_typed_publication_is_immutable_and_render_json_is_explicit(self):
        typed = value()
        typed.pop("variables")
        typed.update(schema_profile="json_schema_v1", input_schema={"type": "object", "properties": {"count": {"type": "integer"}, "items": {"type": "array", "items": {"type": "string"}}}, "additionalProperties": False})
        with server(lambda req: ok(value(True) if req["path"].endswith("/render") else typed)) as (url, calls):
            client = PromptClient(url, TOKEN)
            published = client.get("support")
            self.assertEqual(published.schema_profile, "json_schema_v1")
            self.assertFalse(hasattr(published, "variables"))
            with self.assertRaises(TypeError):
                published.input_schema["properties"]["count"]["type"] = "string"
            client.render_json("support", {"count": 3, "items": ["{{literal}}"], "optional": None})
            self.assertEqual(json.loads(calls[-1]["body"])["variables"]["count"], 3)
            with self.assertRaises(ValueError):
                client.render("support", {"count": 3})
            self.assertEqual(len(calls), 2)

    def test_schema_enum_metadata_is_not_counted_as_schema_nodes(self):
        typed = value()
        typed.pop("variables")
        typed.update(schema_profile="json_schema_v1", input_schema={"type": "object", "properties": {"v"+str(i): {"type": "string", "enum": ["a", "b", "c", "d", "e", "f"]} for i in range(64)}, "additionalProperties": False})
        with server(lambda _: ok(typed)) as (url, _):
            self.assertEqual(len(PromptClient(url, TOKEN).get("support").input_schema["properties"]), 64)

    def test_typed_preflight_rejects_unsafe_trees_without_transport(self):
        client = PromptClient("http://127.0.0.1:1", TOKEN)
        cycle = []
        cycle.append(cycle)
        nested = []
        for _ in range(6):
            nested = [nested]
        for item in (2**53, -(2**53), float("nan"), float("inf"), [0]*65, "x"*8193, {1: "x"}, (1,), cycle, nested, "\ud800"):
            with self.subTest(kind=type(item).__name__), self.assertRaises(ValueError) as raised:
                client.render_json("support", {"value": item})
            self.assertIsNone(raised.exception.__context__)
        # Integers near the exact boundary, booleans/null, decimals and Unicode are legal.
        with server(lambda _: ok(value(True))) as (url, calls):
            PromptClient(url, TOKEN).render_json("support", {"n": 9007199254740991, "f": 0.1, "b": False, "x": None, "text": "λ"})
            self.assertEqual(len(calls), 1)

    def test_unknown_profile_and_unsafe_schema_numbers_are_finite_protocol_errors(self):
        for number in ("9007199254740993", "0.10000000000000001", "1e999999999999999999999", "1e-309"):
            typed = value()
            typed.pop("variables")
            typed.update(schema_profile="json_schema_v1", input_schema={"type": "object", "properties": {}, "additionalProperties": False, "minimum": "NUMBER"})
            raw = json.dumps(typed).replace('"NUMBER"', number).encode()
            with server(lambda _: ok(raw)) as (url, _), self.assertRaises(PromptProtocolError) as raised:
                PromptClient(url, TOKEN).get("support")
            self.assertIsNone(raised.exception.__context__)
        unknown = value()
        unknown["schema_profile"] = "future_v2"
        with server(lambda _: ok(unknown)) as (url, _), self.assertRaises(PromptProtocolError):
            PromptClient(url, TOKEN).get("support")

    def test_constructor_rejects_unsafe_origin_and_budgets(self):
        for url in ("https://user:pass@host", "https://host/?x=1", "https://host/?", "https://host/#", "http://other.invalid", "file:///tmp/file", "https://host\\evil", "https://host\n/private", "https://host/λ"):
            with self.subTest(url=url), self.assertRaises(ValueError):
                PromptClient(url, TOKEN)
        for timeout in (True, 0, -1, float("nan"), float("inf"), 301):
            with self.subTest(timeout=timeout), self.assertRaises(ValueError):
                PromptClient("https://host", TOKEN, timeout=timeout)
        for limit in (True, 0, -1, 16*1024*1024+1):
            with self.assertRaises(ValueError):
                PromptClient("https://host", TOKEN, max_response_bytes=limit)
        PromptClient("http://other.invalid", TOKEN, allow_insecure_http=True)
        with self.assertRaises(ValueError):
            PromptClient("https://host", TOKEN, allow_insecure_http="false")

    def test_bad_inputs_do_not_send(self):
        with server(lambda _: ok(value())) as (url, calls):
            client = PromptClient(url, TOKEN)
            for prompt in ("../support", "support?x=1", "a/b", "a"*65, "λ"):
                with self.assertRaises(ValueError):
                    client.get(prompt)
            for revision in (True, 0, 101, "1", 1.0):
                with self.assertRaises(ValueError):
                    client.get("support", revision=revision)
            for variables in ({"input": None}, {"input": True}, {"bad.name": "x"}, {"input": "x"*8193}):
                with self.assertRaises(ValueError):
                    client.render("support", variables)
            for trace in ("00-"+"0"*32+"-"+"b"*16+"-01", "\r\nsecret"):
                with self.assertRaises(ValueError):
                    client.get("support", traceparent=trace)
            self.assertEqual(calls, [])

    def test_redirect_is_not_followed_or_retried(self):
        with server(lambda _: ok(value())) as (target, leaked):
            with server(lambda _: (307, {"Location": target + "/capture"}, b"PRIVATE_BODY")) as (url, calls):
                with self.assertRaises(PromptError) as error:
                    PromptClient(url, TOKEN).get("support")
                self.assertEqual(error.exception.status, 307)
                self.assertEqual(len(calls), 1)
                self.assertEqual(leaked, [])
                self.assertNotIn("PRIVATE", str(error.exception))

    def test_arbitrary_error_body_and_identifiers_never_expose_key(self):
        payload = {"error": {"code": TOKEN, "message": "PRIVATE_BODY"}}
        with server(lambda _: (503, {"Content-Type": "application/json", "X-Request-Id": TOKEN}, payload)) as (url, calls):
            with self.assertRaises(PromptError) as failure:
                PromptClient(url, TOKEN).render("support", {"input": "PRIVATE_INPUT"})
            error = failure.exception
            self.assertEqual((error.status, error.code, error.request_id), (503, "gateway_error", None))
            self.assertNotIn("PRIVATE", repr(error))
            self.assertEqual(len(calls), 1)
            self.assertIsNone(error.__cause__)

    def test_known_error_code_and_safe_request_id_survive(self):
        for status, code in ((409, "prompt_revision_conflict"), (503, "overloaded"), (504, "request_timeout"), (413, "request_too_large"), (503, "auth_unavailable")):
            with self.subTest(code=code), server(lambda _, status=status, code=code: (status, {"Content-Type": "application/json", "X-Request-Id": "request-123"}, {"error": {"code": code, "message": "PRIVATE_BODY"}})) as (url, _):
                with self.assertRaises(PromptError) as failure:
                    PromptClient(url, TOKEN).get("support", revision=1)
                self.assertEqual(failure.exception.code, code)
                self.assertEqual(failure.exception.request_id, "request-123")
                self.assertNotIn("PRIVATE", str(failure.exception))

    def test_response_bounds_shape_revision_and_duplicates_fail_closed(self):
        bads = []
        for change in ({"revision": True}, {"revision": 2}, {"id": "foreign"}, {"content_hash": "bad"}, {"messages": []}, {"actor": "private"}, {"schema_profile": "jinja"}, {"variables": {"x": {"required": "yes", "min_length": 0, "max_length": 1}}}):
            bads.append({**value(), **change})
        bads += [b'{"id":"support","id":"support"}', b'not json', b'"x"', b'{"revision":NaN}']
        for body in bads:
            with self.subTest(body=body), server(lambda _, body=body: ok(body)) as (url, _):
                with self.assertRaises(PromptProtocolError):
                    PromptClient(url, TOKEN).get("support", revision=1)
        with server(lambda _: ok(value())) as (url, _):
            with self.assertRaises(PromptProtocolError):
                PromptClient(url, TOKEN, max_response_bytes=8).get("support")

    def test_enum_profile_accepts_all100_choices_and_rejects_overflow(self):
        body = value()
        body["variables"]["input"]["enum"] = [str(n) for n in range(100)]
        with server(lambda _: ok(body)) as (url, _):
            self.assertEqual(len(PromptClient(url, TOKEN).get("support").variables["input"].enum), 100)
            body["variables"]["input"]["enum"].append("100")
            with self.assertRaises(PromptProtocolError):
                PromptClient(url, TOKEN).get("support")
        with server(lambda _: (200, {"Content-Type": "application/jsonp"}, value())) as (url, _):
            with self.assertRaises(PromptProtocolError):
                PromptClient(url, TOKEN).get("support")

    def test_private_codec_failures_do_not_survive_in_exception_chains(self):
        for body in (b'PRIVATE_INVALID_JSON', b'{"private":"PRIVATE_UTF8_\xff"}'):
            with self.subTest(body=body), server(lambda _, body=body: ok(body)) as (url, _):
                with self.assertRaises(PromptProtocolError) as failure:
                    PromptClient(url, TOKEN).get("support")
                self.assertIsNone(failure.exception.__cause__)
                self.assertIsNone(failure.exception.__context__)
                self.assertNotIn("PRIVATE", str(failure.exception))
        with server(lambda _: ok(value())) as (url, _):
            with self.assertRaises(ValueError) as failure:
                PromptClient(url, TOKEN).render("support", {"input": "PRIVATE_\ud800"})
            self.assertIsNone(failure.exception.__context__)

    def test_supported_render_boundaries_and_explicit_wire_cap(self):
        result = value(True)
        result["messages"][0]["content"] = "a" * (128 * 1024)
        wire = json.dumps(result).encode()
        with server(lambda _: ok(wire)) as (url, _):
            rendered = PromptClient(url, TOKEN).render("support", {"input": "synthetic"})
            self.assertEqual(len(rendered.messages[0].content.encode()), 128 * 1024)
            with self.assertRaises(PromptProtocolError):
                PromptClient(url, TOKEN, max_response_bytes=len(wire)-1).render("support", {"input": "synthetic"})
        # The gateway additionally bounds the encoded messages JSON at256KiB.
        # A32KiB HTML-sensitive result fits both of its independent limits.
        result["messages"][0]["content"] = "<" * (32 * 1024)
        escaped = json.dumps(result).replace("<", "\\u003c").encode()
        with server(lambda _: ok(escaped)) as (url, _):
            self.assertEqual(len(PromptClient(url, TOKEN).render("support", {}).messages[0].content), 32 * 1024)
        result["messages"][0]["content"] = "a" * (128 * 1024 + 1)
        with server(lambda _: ok(result)) as (url, _):
            with self.assertRaises(PromptProtocolError):
                PromptClient(url, TOKEN).render("support", {"input": "synthetic"})

    def test_no_ambient_proxy_and_fixed_base_prefix(self):
        with server(lambda _: ok(value())) as (url, calls), patch.dict(os.environ, {"HTTP_PROXY": "http://127.0.0.1:1", "HTTPS_PROXY": "http://127.0.0.1:1", "NO_PROXY": ""}):
            PromptClient(url + "/gateway/", TOKEN).get("support")
            self.assertEqual(calls[0]["path"], "/gateway/v1/prompts/support")

    def test_malformed_http_status_cannot_escape_as_private_transport_exception(self):
        listener = socket.socket()
        listener.bind(("127.0.0.1", 0))
        listener.listen(1)
        listener.settimeout(2)
        port = listener.getsockname()[1]
        def malformed_reply():
            try:
                connection, _ = listener.accept()
                with connection:
                    connection.settimeout(2)
                    connection.recv(4096)
                    connection.sendall(b"PRIVATE_INVALID_STATUS\r\n\r\n")
            finally:
                listener.close()
        thread = threading.Thread(target=malformed_reply, daemon=True)
        thread.start()
        try:
            with self.assertRaises(PromptTransportError) as failure:
                PromptClient("http://127.0.0.1:" + str(port), TOKEN).get("support")
            self.assertNotIn("PRIVATE", repr(failure.exception))
            self.assertIsNone(failure.exception.__context__)
            self.assertIsNone(failure.exception.__cause__)
        finally:
            thread.join(timeout=3)
            listener.close()
        self.assertFalse(thread.is_alive())

    def test_transport_error_is_sanitized(self):
        with server(lambda _: ok(value())) as (url, _):
            pass
        with self.assertRaises(PromptTransportError) as failure:
            PromptClient(url, TOKEN).get("support")
        self.assertNotIn(url, str(failure.exception))
        self.assertNotIn(TOKEN, repr(failure.exception))
        self.assertIsNone(failure.exception.__cause__)
        self.assertIsNone(failure.exception.__context__)


if __name__ == "__main__":
    unittest.main()
