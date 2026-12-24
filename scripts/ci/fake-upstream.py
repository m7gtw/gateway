#!/usr/bin/env python3
"""Loopback OpenAI-compatible upstream for real-stack console journeys."""

import json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


class Upstream(BaseHTTPRequestHandler):
    def log_message(self, *_args):
        pass

    def reply(self, status, body):
        data = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        if self.path != "/v1/models":
            self.send_error(404)
            return
        self.reply(200, {
            "object": "list",
            "data": [{"id": "fake-chat", "object": "model", "created": 0, "owned_by": "e2e"}],
        })

    def do_POST(self):
        if self.path != "/v1/chat/completions":
            self.send_error(404)
            return
        try:
            size = int(self.headers["Content-Length"])
            if not 0 < size <= 1024 * 1024:
                raise ValueError()
            body = json.loads(self.rfile.read(size))
            if body["model"] != "fake-chat" or not body["messages"] or body.get("stream"):
                raise ValueError()
        except (KeyError, TypeError, ValueError):
            self.reply(400, {"error": {"message": "Expected a buffered fake-chat request"}})
            return
        self.reply(200, {
            "id": "chatcmpl-e2e",
            "object": "chat.completion",
            "created": 0,
            "model": "fake-chat",
            "choices": [{
                "index": 0,
                "message": {"role": "assistant", "content": "pong"},
                "finish_reason": "stop",
            }],
            "usage": {"prompt_tokens": 3, "completion_tokens": 1, "total_tokens": 4},
        })


if __name__ == "__main__":
    with ThreadingHTTPServer(("127.0.0.1", 18080), Upstream) as server:
        server.serve_forever()
