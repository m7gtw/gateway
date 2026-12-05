"""Bounded loopback fixtures for verify-sdk-compat.py; no external services."""

from collections import Counter
from contextlib import contextmanager
import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import threading

INPUT = "synthetic-sdk-input"
OUTPUT = "synthetic-sdk-output"
IMAGE = "data:image/png;base64,iVBORw0KGgo="
MODELS = {"openai": "synthetic-openai-model", "anthropic": "synthetic-anthropic-model", "gemini": "synthetic-gemini-model"}


def trace_id(case):
    return hashlib.sha256(case.encode()).hexdigest()[:32]


def headers(case):
    return {"X-Request-Id": case, "traceparent": "00-" + trace_id(case) + "-0123456789abcdef-01"}


def require(condition, message):
    if not condition:
        raise AssertionError(message)


def sse(events):
    return "".join(("event: " + name + "\n" if name else "") + "data: " + (json.dumps(body) if not isinstance(body, str) else body) + "\n\n" for name, body in events).encode()


def chat_stream():
    base = {"id": "chatcmpl-synthetic", "object": "chat.completion.chunk", "created": 1700000000, "model": MODELS["openai"]}
    return sse([(None, {**base, "choices": [{"index": 0, "delta": {"role": "assistant", "content": OUTPUT}, "finish_reason": None}]}), (None, {**base, "choices": [{"index": 0, "delta": {}, "finish_reason": "stop"}]}), (None, {**base, "choices": [], "usage": {"prompt_tokens": 1, "completion_tokens": 2, "total_tokens": 3}}), (None, "[DONE]")])


def message_stream():
    message = {"id": "msg_synthetic", "type": "message", "role": "assistant", "model": MODELS["anthropic"], "content": [], "stop_reason": None, "stop_sequence": None, "usage": {"input_tokens": 1, "output_tokens": 0}}
    return sse([("message_start", {"type": "message_start", "message": message}), ("content_block_start", {"type": "content_block_start", "index": 0, "content_block": {"type": "text", "text": ""}}), ("content_block_delta", {"type": "content_block_delta", "index": 0, "delta": {"type": "text_delta", "text": OUTPUT}}), ("content_block_stop", {"type": "content_block_stop", "index": 0}), ("message_delta", {"type": "message_delta", "delta": {"stop_reason": "end_turn", "stop_sequence": None}, "usage": {"output_tokens": 2}}), ("message_stop", {"type": "message_stop"})])


def response_object():
    return {"id": "resp_synthetic", "object": "response", "created_at": 1700000000, "status": "completed", "model": MODELS["openai"], "output": [{"id": "msg_synthetic", "type": "message", "role": "assistant", "status": "completed", "content": [{"type": "output_text", "text": OUTPUT, "annotations": []}]}], "usage": {"input_tokens": 1, "output_tokens": 2, "total_tokens": 3}}


def response_stream():
    base = {"item_id": "msg_synthetic", "output_index": 0, "content_index": 0}
    return sse([("response.output_text.delta", {**base, "type": "response.output_text.delta", "sequence_number": 0, "delta": OUTPUT, "logprobs": []}), ("response.output_text.done", {**base, "type": "response.output_text.done", "sequence_number": 1, "text": OUTPUT, "logprobs": []}), ("response.completed", {"type": "response.completed", "sequence_number": 2, "response": response_object()})])


def moderation_object():
    names = ("harassment", "harassment/threatening", "hate", "hate/threatening", "illicit", "illicit/violent", "self-harm", "self-harm/intent", "self-harm/instructions", "sexual", "sexual/minors", "violence", "violence/graphic")
    image = {"self-harm", "self-harm/intent", "self-harm/instructions", "sexual", "violence", "violence/graphic"}
    categories = {name: (None if name.startswith("illicit") else False) for name in names}
    scores = {name: (0.25 if name == "violence" else 0.0) for name in names}
    applied = {name: (["text", "image"] if name in image else ["text"]) for name in names}
    return {"id": "modr-synthetic", "model": MODELS["openai"], "results": [{"flagged": False, "categories": categories, "category_scores": scores, "category_applied_input_types": applied}]}


def response_for(family, path, body):
    if family == "openai":
        if path == "/v1/chat/completions":
            require(body.get("messages") == [{"role": "user", "content": INPUT}], "chat input changed")
            if body.get("stream"):
                return "text/event-stream", chat_stream()
            return "application/json", {"id": "chatcmpl-synthetic", "object": "chat.completion", "created": 1700000000, "model": MODELS[family], "choices": [{"index": 0, "message": {"role": "assistant", "content": OUTPUT}, "finish_reason": "stop"}], "usage": {"prompt_tokens": 1, "completion_tokens": 2, "total_tokens": 3}}
        if path == "/v1/responses":
            require(body.get("input") == INPUT and body.get("store") is False, "Responses input/store changed")
            return ("text/event-stream", response_stream()) if body.get("stream") else ("application/json", response_object())
        if path == "/v1/embeddings":
            require(body.get("input") == INPUT and body.get("encoding_format") == "float", "embedding input/format changed")
            return "application/json", {"object": "list", "model": MODELS[family], "data": [{"object": "embedding", "index": 0, "embedding": [0.25, 0.75]}], "usage": {"prompt_tokens": 1, "total_tokens": 1}}
        if path == "/v1/moderations":
            require(body.get("input") == [{"type": "text", "text": INPUT}, {"type": "image_url", "image_url": {"url": IMAGE}}], "moderation input changed")
            return "application/json", moderation_object()
    if family == "anthropic" and path == "/v1/messages":
        require(body.get("messages") == [{"role": "user", "content": INPUT}] and body.get("max_tokens") == 16, "Messages input/max_tokens changed")
        if body.get("stream"):
            return "text/event-stream", message_stream()
        return "application/json", {"id": "msg_synthetic", "type": "message", "role": "assistant", "model": MODELS[family], "content": [{"type": "text", "text": OUTPUT}], "stop_reason": "end_turn", "stop_sequence": None, "usage": {"input_tokens": 1, "output_tokens": 2}}
    if family == "gemini" and path in ("/v1beta/models/" + MODELS[family] + ":generateContent", "/v1beta/models/" + MODELS[family] + ":streamGenerateContent?alt=sse"):
        require(body.get("contents") == [{"parts": [{"text": INPUT}], "role": "user"}], "Gemini contents changed")
        if ":streamGenerateContent" in path:
            return "text/event-stream", sse([(None, {"candidates": [{"content": {"role": "model", "parts": [{"text": OUTPUT}]}, "index": 0}], "modelVersion": MODELS[family]}), (None, {"candidates": [{"content": {"role": "model", "parts": []}, "finishReason": "STOP", "index": 0}], "usageMetadata": {"promptTokenCount": 1, "candidatesTokenCount": 2, "totalTokenCount": 3}, "modelVersion": MODELS[family]})])
        return "application/json", {"candidates": [{"content": {"role": "model", "parts": [{"text": OUTPUT}]}, "finishReason": "STOP", "index": 0}], "usageMetadata": {"promptTokenCount": 1, "candidatesTokenCount": 2, "totalTokenCount": 3}, "modelVersion": MODELS[family]}
    raise AssertionError("unexpected fake provider path")


class FixtureState:
    def __init__(self, family, credential):
        self.family, self.credential = family, credential
        self.lock, self.calls, self.errors = threading.Lock(), Counter(), []

    def count(self, case=None):
        with self.lock:
            return self.calls[case] if case else sum(self.calls.values())

    def check(self):
        with self.lock:
            require(not self.errors, "; ".join(self.errors))


@contextmanager
def fake_provider(family, credential):
    state = FixtureState(family, credential)

    class Handler(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def log_message(self, *_):
            pass

        def do_POST(self):
            self.connection.settimeout(5)
            case = self.headers.get("X-Request-Id", "")
            with state.lock:
                state.calls[case] += 1
            try:
                length = int(self.headers.get("Content-Length", "0"))
                require(0 < length <= 1024 * 1024, "fake body bounds")
                body = json.loads(self.rfile.read(length))
                require(case.startswith("sdk-"), "request ID missing at provider")
                trace = self.headers.get("traceparent", "").split("-")
                require(len(trace) == 4 and trace[1] == trace_id(case), "trace journey changed")
                require(self.headers.get("Content-Type", "").startswith("application/json"), "content type changed")
                if family == "openai":
                    require(self.headers.get("Authorization") == "Bearer " + credential, "upstream bearer not replaced")
                    require(not self.headers.get("x-api-key") and not self.headers.get("x-goog-api-key"), "foreign credential forwarded")
                elif family == "anthropic":
                    require(self.headers.get("x-api-key") == credential and not self.headers.get("Authorization"), "Anthropic auth boundary failed")
                    require(self.headers.get("anthropic-version") == "2023-06-01", "operator API version missing")
                else:
                    require(self.headers.get("x-goog-api-key") == credential and not self.headers.get("Authorization"), "Gemini auth boundary failed")
                if family != "gemini":
                    require(body.get("model") == MODELS[family], "alias was not rewritten")
                kind, payload = response_for(family, self.path, body)
                status = 200
                if case.endswith("rate-limit"):
                    status, kind = 429, "application/json"
                    payload = {"error": {"code": 429, "status": "RESOURCE_EXHAUSTED", "type": "rate_limit_error", "message": "Synthetic rate limit"}, "type": "error"}
                raw = payload if isinstance(payload, bytes) else json.dumps(payload).encode()
            except Exception as error:
                with state.lock:
                    state.errors.append(type(error).__name__ + ": " + str(error))
                status, kind, raw = 500, "application/json", b'{"error":{"message":"Synthetic fixture assertion failed"}}'
            self.send_response(status)
            self.send_header("Content-Type", kind)
            self.send_header("Content-Length", str(len(raw)))
            if status == 429:
                self.send_header("Retry-After", "1")
            self.end_headers()
            self.wfile.write(raw)
            self.wfile.flush()

    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    server.daemon_threads = True
    thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.05}, name="sdk-fake-" + family)
    thread.start()
    try:
        yield "http://127.0.0.1:" + str(server.server_port), state
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=5)
        require(not thread.is_alive(), "fake server failed to stop")
        state.check()
