"""A local stand-in model for the agent evaluation tests.

``answer(body)`` answers an OpenAI chat completion body deterministically:

- a judge call (its system message starts "You are a strict evaluator", or
  it asks for a score) passes when the answer under judgment names Paris;
- a task asking to write a file gets a ``write_file`` tool call first, then
  a final text once the tool result is in the conversation;
- "capital of France" is answered "Paris" by every model but ``weak``,
  which answers "Lyon";
- anything else is answered "42".

``serve(port)`` runs it as an OpenAI-compatible upstream for a gateway
(used by the end-to-end run); the unit tests call ``answer`` directly.
No network beyond loopback, no randomness.
"""
from __future__ import annotations

from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import sys


def _completion(model: str, message: dict, prompt_tokens: int = 12, completion_tokens: int = 5) -> dict:
    return {"id": "chatcmpl-standin", "object": "chat.completion", "created": 1764200000, "model": model,
            "choices": [{"index": 0, "message": message, "finish_reason": "tool_calls" if message.get("tool_calls") else "stop"}],
            "usage": {"prompt_tokens": prompt_tokens, "completion_tokens": completion_tokens, "total_tokens": prompt_tokens + completion_tokens}}


def _text(content) -> str:
    if isinstance(content, str):
        return content
    if isinstance(content, list):
        return " ".join(p.get("text", "") for p in content if isinstance(p, dict))
    return ""


def answer(body: dict) -> dict:
    model = str(body.get("model", ""))
    messages = body.get("messages") or []
    system = " ".join(_text(m.get("content")) for m in messages if m.get("role") == "system")
    users = [_text(m.get("content")) for m in messages if m.get("role") == "user"]
    last_user = users[-1] if users else ""
    if system.startswith("You are a strict evaluator") or "\"score\"" in last_user:
        judged = last_user.split("Answer:", 1)[-1]
        verdict = "Paris" in judged
        if "\"score\"" in last_user:
            content = json.dumps({"explanation": "names Paris" if verdict else "does not name Paris", "score": 1 if verdict else 0})
        else:
            content = json.dumps({"pass": verdict, "reason": "names Paris" if verdict else "does not name Paris"})
        return _completion(model, {"role": "assistant", "content": content}, 30, 8)
    if "answer.txt" in last_user and body.get("tools"):
        if not any(m.get("role") == "tool" for m in messages):
            call = {"id": "call_1", "type": "function", "function": {"name": "write_file", "arguments": json.dumps({"path": "answer.txt", "content": "done\n"})}}
            return _completion(model, {"role": "assistant", "content": None, "tool_calls": [call]}, 20, 10)
        return _completion(model, {"role": "assistant", "content": "I wrote answer.txt."})
    if "capital of France" in last_user:
        return _completion(model, {"role": "assistant", "content": "Lyon" if model in ("weak", "weak-model") else "Paris"})
    return _completion(model, {"role": "assistant", "content": "42"})


def serve(port: int) -> None:
    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *_args):
            pass

        def do_POST(self):
            raw = self.rfile.read(int(self.headers.get("Content-Length", "0")))
            try:
                body = json.loads(raw)
            except ValueError:
                body = {}
            out = json.dumps(answer(body)).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(out)))
            self.end_headers()
            self.wfile.write(out)

    ThreadingHTTPServer(("127.0.0.1", port), Handler).serve_forever()


if __name__ == "__main__":
    serve(int(sys.argv[1]))
