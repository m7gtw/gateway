"""Python guardrail example over the generic guardrail API.

Python runs out of process: the gateway calls this service with
provider.type: generic_api, exactly as it calls any other guardrail service.
It has the same rules as the sandbox examples (Go, AssemblyScript, Rust,
JavaScript): deny a request that mentions a forbidden project code name and
redact strings that look like internal ticket references (TCK- followed by
3 to 8 digits). Replace check() with your own logic - an ML model, a PII
library, a lookup in your own database.

Standard library only, so there is nothing to pin besides the base image.

Contract (what the gateway sends and reads; see https://m7gtw.com/docs/features/extensions/):
  POST /check  {"input_type": "request"|"response", "texts": [...],
                "request_data": {...}, "model": "...", "call_id": "...",
                "trace_id": "...", "additional_provider_specific_params": {...}}
  200          {"action": "BLOCKED" | "NONE" | "GUARDRAIL_INTERVENED", ...}
  GET /health  200 {"status": "ok"}

Environment:
  GUARD_PORT           listen port (default 8080)
  GUARD_HOST           listen address (default 0.0.0.0)
  GUARD_API_KEY        when set, requests must send it as x-api-key
  GUARD_MAX_BODY_BYTES request bound (default 4194304)
  GUARD_DELAY_SECONDS  test hook: sleep before answering (default 0)
"""

import hmac
import json
import os
import re
import signal
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

TICKET = re.compile(r"\bTCK-[0-9]{3,8}\b")
CODENAME = "project bluebird"

API_KEY = os.environ.get("GUARD_API_KEY", "")
MAX_BODY = int(os.environ.get("GUARD_MAX_BODY_BYTES", str(4 << 20)))
DELAY = float(os.environ.get("GUARD_DELAY_SECONDS", "0"))


def check(texts):
    """Return the generic guardrail API answer for texts."""
    redacted, changed = [], False
    for text in texts:
        if CODENAME in text.lower():
            return {"action": "BLOCKED", "blocked_reason": "codename"}
        new = TICKET.sub("[TICKET]", text)
        changed = changed or new != text
        redacted.append(new)
    if changed:
        # The answer carries the replacement texts, as the generic API
        # defines: one text per text received, in the same order. The
        # gateway applies them when the guardrail sets apply_redactions and
        # otherwise treats them as advice (see https://m7gtw.com/docs/features/extensions/).
        return {"action": "GUARDRAIL_INTERVENED", "texts": redacted, "blocked_reason": "ticket_reference"}
    return {"action": "NONE"}


class Handler(BaseHTTPRequestHandler):
    server_version = "python-guardrail/1"
    protocol_version = "HTTP/1.1"
    # A client that stops sending mid-request frees its thread after this.
    timeout = 30

    def log_message(self, fmt, *args):
        # Never log texts or headers: only what was asked and how it ended.
        pass

    def answer(self, status, body):
        data = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)
        sys.stderr.write(json.dumps({"method": self.command, "path": self.path.split("?", 1)[0], "status": status}) + "\n")

    def do_GET(self):
        if self.path == "/health":
            self.answer(200, {"status": "ok"})
        else:
            self.answer(404, {"error": "not_found"})

    def do_POST(self):
        # Answers given before the body is read close the connection, so
        # unread body bytes never become the next request.
        requested_close = self.close_connection
        self.close_connection = True
        if self.path != "/check":
            self.answer(404, {"error": "not_found"})
            return
        if API_KEY and not hmac.compare_digest(self.headers.get("x-api-key", "").encode(), API_KEY.encode()):
            self.answer(401, {"error": "unauthorized"})
            return
        try:
            length = int(self.headers.get("Content-Length", ""))
        except ValueError:
            self.answer(411, {"error": "length_required"})
            return
        if length < 0 or length > MAX_BODY:
            self.answer(413, {"error": "too_large"})
            return
        body = self.rfile.read(length)
        self.close_connection = requested_close
        try:
            payload = json.loads(body)
            texts = payload["texts"]
            if not isinstance(texts, list) or not all(isinstance(t, str) for t in texts):
                raise ValueError
        except (ValueError, KeyError, TypeError, RecursionError):
            self.answer(400, {"error": "invalid_request"})
            return
        if DELAY > 0:
            time.sleep(DELAY)
        self.answer(200, check(texts))


def main():
    server = ThreadingHTTPServer((os.environ.get("GUARD_HOST", "0.0.0.0"), int(os.environ.get("GUARD_PORT", "8080"))), Handler)
    server.daemon_threads = True

    def stop(*_):
        threading.Thread(target=server.shutdown, daemon=True).start()

    signal.signal(signal.SIGTERM, stop)
    signal.signal(signal.SIGINT, stop)
    if not API_KEY:
        sys.stderr.write(json.dumps({"event": "warning", "message": "GUARD_API_KEY is not set: any client can call /check"}) + "\n")
    sys.stderr.write(json.dumps({"event": "listening", "port": server.server_address[1]}) + "\n")
    server.serve_forever()
    server.server_close()


if __name__ == "__main__":
    main()
