#!/usr/bin/env python3
"""Flag data-integrity audit: does turning a feature flag on or off
change the data the gateway records for the same traffic?

For every flag of the catalog it runs the real gateway binary with the
shipped config/gateway.yaml, changing only that flag (turned on with every
flag it requires, or off with every flag that depends on it), against a real
PostgreSQL and a local upstream that reports known usage. It sends the same
requests each run and fingerprints what the gateway recorded for each of
them (the usage event, its valuation and charge lines), then compares with
the shipped configuration. Fields that differ between two runs of the shipped
configuration are volatile (IDs, clocks) and left out.

A difference is not a verdict: it lists what a human must read. A recorded
value that changed while the upstream reported the same usage is a
distortion; a value that became NULL ("unknown") or a request the flag now
refuses is honest.

Usage:
  scripts/flag-integrity-audit.py --work DIR [--only flag,flag] [--jobs 4]
Writes DIR/report.json and prints a summary. Needs Docker and Go.
"""
import argparse
import concurrent.futures
import hashlib
import http.server
import json
import os
import re
import secrets
import signal
import socket
import subprocess
import sys
import threading
import time
import urllib.request

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
PG = "flag-audit-pg"
PG_IMAGE = "postgres:16.15-alpine"
CHAT_USAGE = {"prompt_tokens": 11, "completion_tokens": 7, "total_tokens": 18}
RESP_USAGE = {"input_tokens": 13, "output_tokens": 5, "total_tokens": 18}


# ---------------------------------------------------------------- upstream

class Upstream(http.server.BaseHTTPRequestHandler):
    """An OpenAI-shaped upstream with fixed usage. A chat stream carries its
    usage chunk only when the request asks for it (stream_options
    include_usage), as OpenAI does."""

    protocol_version = "HTTP/1.1"

    def log_message(self, *a):
        pass

    def _json(self, obj):
        body = json.dumps(obj).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        if self.path.startswith("/.well-known/openid-configuration"):
            base = f"http://127.0.0.1:{self.server.server_address[1]}"
            return self._json({"issuer": base, "authorization_endpoint": base + "/authorize", "token_endpoint": base + "/token",
                               "jwks_uri": base + "/jwks", "end_session_endpoint": base + "/logout", "response_types_supported": ["code"],
                               "subject_types_supported": ["public"], "id_token_signing_alg_values_supported": ["RS256"]})
        if self.path.startswith("/jwks"):
            return self._json(SERVICES.get("jwks", {"keys": []}))
        if self.path.endswith("/models"):
            return self._json({"object": "list", "data": [{"id": "gpt-4o-mini", "object": "model", "owned_by": "test"}]})
        self.send_response(404)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def do_POST(self):
        raw = self.rfile.read(int(self.headers.get("Content-Length") or 0))
        try:
            req = json.loads(raw or b"{}")
        except ValueError:
            req = {}  # multipart (a transcription upload)
        if self.path.startswith("/mcp"):
            return self._mcp(req)
        if self.path.endswith("/anthropic/v1/messages"):
            if req.get("stream"):
                return self._sse([
                    {"type": "message_start", "message": {"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-audit", "content": [], "usage": {"input_tokens": 13, "output_tokens": 0}}},
                    {"type": "content_block_start", "index": 0, "content_block": {"type": "text", "text": ""}},
                    {"type": "content_block_delta", "index": 0, "delta": {"type": "text_delta", "text": "ok"}},
                    {"type": "content_block_stop", "index": 0},
                    {"type": "message_delta", "delta": {"stop_reason": "end_turn"}, "usage": {"output_tokens": 5}},
                    {"type": "message_stop"},
                ], typed=True)
            return self._json({"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-audit", "content": [{"type": "text", "text": "ok"}],
                               "stop_reason": "end_turn", "usage": {"input_tokens": 13, "output_tokens": 5}})
        if self.path.endswith("/images/generations"):
            return self._json({"created": 1, "data": [{"b64_json": "aGk="}]})
        if self.path.endswith("/audio/speech"):
            body = b"ID3" + b"\x00" * 61
            self.send_response(200)
            self.send_header("Content-Type", "audio/mpeg")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        if self.path.endswith("/audio/transcriptions"):
            return self._json({"text": "hi", "duration": 2.0, "usage": {"type": "duration", "seconds": 2}})
        if self.path.endswith("/embeddings"):
            return self._json({"object": "list", "model": "text-embedding-3-small", "data": [{"object": "embedding", "index": 0, "embedding": [0.1, 0.2, 0.3]}],
                               "usage": {"prompt_tokens": 9, "total_tokens": 9}})
        if self.path.endswith("/responses"):
            if req.get("stream"):
                return self._sse([
                    {"type": "response.created", "response": {"id": "resp_1", "object": "response", "status": "in_progress", "model": "gpt-4o-mini", "output": []}},
                    {"type": "response.output_text.delta", "item_id": "msg_1", "output_index": 0, "content_index": 0, "delta": "ok"},
                    {"type": "response.completed", "response": {"id": "resp_1", "object": "response", "status": "completed", "model": "gpt-4o-mini",
                                                                "output": [{"type": "message", "id": "msg_1", "role": "assistant", "status": "completed", "content": [{"type": "output_text", "text": "ok", "annotations": []}]}], "usage": RESP_USAGE}},
                ], typed=True)
            return self._json({"id": "resp_1", "object": "response", "created_at": 1, "status": "completed", "model": "gpt-4o-mini",
                               "output": [{"type": "message", "id": "msg_1", "role": "assistant", "status": "completed", "content": [{"type": "output_text", "text": "ok", "annotations": []}]}],
                               "usage": RESP_USAGE})
        if self.path.endswith("/chat/completions"):
            if req.get("stream") and any(m.get("content") == "slow" for m in req.get("messages") or []):
                # A long stream: a chunk a second, its usage at the end.
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.send_header("Transfer-Encoding", "chunked")
                self.end_headers()
                try:
                    for i in range(30):
                        line = ("data: " + json.dumps({"id": "c1", "object": "chat.completion.chunk", "created": 1, "model": "gpt-4o-mini", "choices": [{"index": 0, "delta": {"content": "x"}, "finish_reason": None}]}) + "\n\n").encode()
                        self.wfile.write(b"%x\r\n%s\r\n" % (len(line), line))
                        self.wfile.flush()
                        time.sleep(1)
                except OSError:
                    pass
                return
            if req.get("stream"):
                chunks = [
                    {"id": "c1", "object": "chat.completion.chunk", "created": 1, "model": "gpt-4o-mini", "choices": [{"index": 0, "delta": {"role": "assistant", "content": "ok"}, "finish_reason": None}]},
                    {"id": "c1", "object": "chat.completion.chunk", "created": 1, "model": "gpt-4o-mini", "choices": [{"index": 0, "delta": {}, "finish_reason": "stop"}]},
                ]
                if (req.get("stream_options") or {}).get("include_usage"):
                    chunks.append({"id": "c1", "object": "chat.completion.chunk", "created": 1, "model": "gpt-4o-mini", "choices": [], "usage": CHAT_USAGE})
                return self._sse(chunks)
            return self._json({"id": "c1", "object": "chat.completion", "created": 1, "model": "gpt-4o-mini",
                               "choices": [{"index": 0, "message": {"role": "assistant", "content": "ok"}, "finish_reason": "stop"}], "usage": CHAT_USAGE})
        self.send_response(404)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def _mcp(self, req):
        """A minimal MCP server (streamable HTTP, JSON answers): one tool."""
        if "id" not in req:  # a notification
            self.send_response(202)
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        method = req.get("method")
        if method == "server/discover":
            # The stateless revision's probe (2026-07-28): both eras served.
            result = {"supportedVersions": ["2026-07-28", "2025-11-25"], "capabilities": {"tools": {}},
                      "serverInfo": {"name": "audit", "version": "1"}}
        elif method == "initialize":
            result = {"protocolVersion": (req.get("params") or {}).get("protocolVersion", "2025-11-25"),
                      "capabilities": {"tools": {}}, "serverInfo": {"name": "audit", "version": "1"}}
        elif method == "tools/list":
            result = {"tools": [{"name": "echo", "description": "Echo", "inputSchema": {"type": "object", "properties": {"text": {"type": "string"}}}}]}
        elif method == "tools/call":
            result = {"content": [{"type": "text", "text": "ok"}], "isError": False}
        else:
            result = {}
        self.send_response(200)
        body = json.dumps({"jsonrpc": "2.0", "id": req["id"], "result": result}).encode()
        self.send_header("Content-Type", "application/json")
        self.send_header("Mcp-Session-Id", "audit-session")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _sse(self, events, typed=False):
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Transfer-Encoding", "chunked")
        self.end_headers()

        def chunk(b):
            self.wfile.write(b"%x\r\n%s\r\n" % (len(b), b))

        for e in events:
            line = (f"event: {e['type']}\n" if typed else "") + "data: " + json.dumps(e) + "\n\n"
            chunk(line.encode())
        if not typed:
            chunk(b"data: [DONE]\n\n")
        self.wfile.write(b"0\r\n\r\n")


SERVICES = {}


def services_setup(work):
    """The external services of the services profile, run for real: Redis and
    a Vault dev server in containers, an RSA key and certificate (SAML, JWKS)
    and an Ed25519 key (skill signing). Returns the environment they need."""
    env = {}
    for name, image, port, extra in (("flag-audit-redis", "redis:7.4-alpine", "6379", []),
                                     ("flag-audit-vault", "hashicorp/vault:1.18", "8200", ["-e", "VAULT_DEV_ROOT_TOKEN_ID=audit-root", "--cap-add", "IPC_LOCK"])):
        subprocess.run(["docker", "rm", "-f", name], capture_output=True)
        subprocess.run(["docker", "run", "-d", "--rm", "--name", name, "-p", "127.0.0.1::" + port] + extra + [image], check=True, capture_output=True)
        SERVICES[name] = subprocess.run(["docker", "port", name, port + "/tcp"], capture_output=True, text=True, check=True).stdout.strip().split(":")[-1]
    env["AUDIT_REDIS_URL"] = f"redis://127.0.0.1:{SERVICES['flag-audit-redis']}/0"
    import base64
    env["AUDIT_REDIS_KEY"] = base64.b64encode(secrets.token_bytes(32)).decode()
    env["AUDIT_VAULT_TOKEN"] = "audit-root"
    key, cert = os.path.join(work, "sp.key"), os.path.join(work, "sp.crt")
    subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-keyout", key, "-out", cert, "-days", "2", "-subj", "/CN=audit"], check=True, capture_output=True)
    env["AUDIT_SAML_KEY"], env["AUDIT_SAML_CERT"] = open(key).read(), open(cert).read()
    ed = os.path.join(work, "ed.pem")
    subprocess.run(["openssl", "genpkey", "-algorithm", "ed25519", "-out", ed], check=True, capture_output=True)
    der = subprocess.run(["openssl", "pkey", "-in", ed, "-pubout", "-outform", "DER"], check=True, capture_output=True).stdout
    import base64
    SERVICES["ed25519"] = base64.b64encode(der[-32:]).decode()
    env["AUDIT_OIDC_SECRET"] = secrets.token_hex(16)
    env["GATEWAY_SCIM_SHA256"] = hashlib.sha256(secrets.token_hex(16).encode()).hexdigest()
    for i in range(60):
        if subprocess.run(["docker", "exec", "flag-audit-vault", "vault", "status", "-address=http://127.0.0.1:8200"], capture_output=True).returncode == 0:
            break
        time.sleep(1)
    return env


def services_teardown():
    for name in ("flag-audit-redis", "flag-audit-vault"):
        subprocess.run(["docker", "rm", "-f", name], capture_output=True)


def start_upstream():
    srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Upstream)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return srv.server_address[1]


# ---------------------------------------------------------------- traffic

REQUESTS = [
    ("chat", "/v1/chat/completions", {"model": "chat-default", "messages": [{"role": "user", "content": "hi"}]}),
    ("chat_stream_usage", "/v1/chat/completions", {"model": "chat-default", "stream": True, "stream_options": {"include_usage": True}, "messages": [{"role": "user", "content": "hi"}]}),
    ("chat_stream_plain", "/v1/chat/completions", {"model": "chat-default", "stream": True, "messages": [{"role": "user", "content": "hi"}]}),
    ("responses", "/v1/responses", {"model": "chat-default", "input": "hi"}),
    ("responses_stream", "/v1/responses", {"model": "chat-default", "input": "hi", "stream": True}),
    ("messages", "/v1/messages", {"model": "messages-default", "max_tokens": 32, "messages": [{"role": "user", "content": "hi"}]}),
    ("messages_stream", "/v1/messages", {"model": "messages-default", "max_tokens": 32, "stream": True, "messages": [{"role": "user", "content": "hi"}]}),
    ("embeddings", "/v1/embeddings", {"model": "embed-default", "input": "hi"}),
    ("images", "/v1/images/generations", {"model": "image-default", "prompt": "a cat", "n": 1, "response_format": "b64_json"}),
    ("speech", "/v1/audio/speech", {"model": "tts-default", "input": "hello", "voice": "alloy"}),
    ("transcription", "/v1/audio/transcriptions", {"model": "stt-default"}),
]


def wav(seconds=2, rate=8000):
    """A silent PCM WAV of the given length: a transcription the gateway can
    measure in seconds."""
    import struct
    data = b"\x00\x00" * rate * seconds
    return b"RIFF" + struct.pack("<I", 36 + len(data)) + b"WAVEfmt " + struct.pack("<IHHIIHH", 16, 1, 1, rate, rate * 2, 2, 16) + b"data" + struct.pack("<I", len(data)) + data


def send(port, client, path, body, request_id):
    headers = {"Authorization": "Bearer " + client, "Content-Type": "application/json", "X-Request-Id": request_id, "anthropic-version": "2023-06-01"}
    data = json.dumps(body).encode()
    if path.endswith("/audio/transcriptions"):
        b = "auditboundary"
        data = (f"--{b}\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\n{body['model']}\r\n"
                f"--{b}\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.wav\"\r\nContent-Type: audio/wav\r\n\r\n").encode() + wav() + f"\r\n--{b}--\r\n".encode()
        headers["Content-Type"] = "multipart/form-data; boundary=" + b
    req = urllib.request.Request(f"http://127.0.0.1:{port}{path}", data=data, method="POST", headers=headers)
    try:
        with urllib.request.urlopen(req, timeout=30) as r:
            r.read()
            return r.status
    except urllib.error.HTTPError as e:
        return f"{e.code} {e.read()[:240].decode(errors='replace')}"
    except Exception as e:  # connection refused, timeout
        return "error:" + type(e).__name__


# ---------------------------------------------------------------- config

def flag_catalog():
    out = subprocess.run(["go", "run", "./cmd/edition", "-flags"], cwd=ROOT, capture_output=True, text=True, check=True).stdout
    return {f["id"]: f for f in json.loads(out)}


def closure(cat, start, key):
    """Every flag reachable from start through requires (key='requires') or
    through dependents (key='dependents')."""
    dependents = {}
    for f in cat.values():
        for r in f["requires"]:
            dependents.setdefault(r, []).append(f["id"])
    seen, todo = set(), [start]
    while todo:
        i = todo.pop()
        nxt = cat[i]["requires"] if key == "requires" else dependents.get(i, [])
        for j in nxt:
            if j not in seen and j != start:
                seen.add(j)
                todo.append(j)
    return seen


def set_flag(text, flag, value):
    pat = re.compile(r"^(  %s): (true|false)\b" % re.escape(flag), re.M)
    if pat.search(text):
        return pat.sub(r"\1: " + ("true" if value else "false"), text, count=1)
    # A flag the shipped file does not list: add it to the features block.
    return re.sub(r"^features:\n", "features:\n  %s: %s\n" % (flag, "true" if value else "false"), text, count=1, flags=re.M)


def shipped_values(text, cat):
    block = text[text.index("\nfeatures:\n"):]
    vals = {}
    for m in re.finditer(r"^  ([a-z0-9_]+): (true|false)\b", block, re.M):
        vals.setdefault(m.group(1), m.group(2) == "true")
    return {i: vals.get(i, cat[i]["fallback"]) for i in cat}


def base_config(upstream_port, profile):
    text = open(os.path.join(ROOT, "config/gateway.yaml")).read()
    text = text.replace("base_url: https://api.openai.com/v1", f"base_url: http://127.0.0.1:{upstream_port}/v1", 1)
    text = re.sub(r"^price_book: \[\].*$",
                  "price_book:\n  - {provider_id: openai, model_id: gpt-4o-mini, input_per_million: \"1\", output_per_million: \"2\", effective_from: \"2026-01-01T00:00:00Z\", source_url: \"https://example.com/prices\"}",
                  text, count=1, flags=re.M)
    # Every route the audit sends: chat and Responses on the OpenAI alias,
    # Messages on an Anthropic-protocol provider, embeddings.
    text = text.replace("models:\n  - id: chat-default\n", "models:\n  - id: image-default\n    capabilities: [images]\n    targets:\n      - provider: openai\n        model: dall-e-3\n  - id: tts-default\n    capabilities: [audio_speech]\n    targets:\n      - provider: openai\n        model: tts-1\n  - id: stt-default\n    capabilities: [audio_transcriptions]\n    targets:\n      - provider: openai\n        model: whisper-1\n  - id: messages-default\n    capabilities: [messages]\n    targets:\n      - provider: anthropic-audit\n        model: claude-audit\n  - id: embed-default\n    capabilities: [embeddings]\n    targets:\n      - provider: openai\n        model: text-embedding-3-small\n  - id: chat-default\n", 1)
    text = text.replace("providers:\n", f"providers:\n  - id: anthropic-audit\n    protocol: anthropic\n    base_url: http://127.0.0.1:{upstream_port}/anthropic/v1\n    api_key_env: OPENAI_API_KEY\n", 1)
    text = text.replace("allowed_models: [chat-default]", "allowed_models: [chat-default, messages-default, embed-default, image-default, tts-default, stt-default]")
    text = text.replace('"route:responses", "mcp:read"]', '"route:responses", "route:embeddings", "route:messages", "route:images", "route:audio_speech", "route:audio_transcriptions", "mcp:read"]', 1)
    text = text.replace('  - {provider_id: openai, model_id: gpt-4o-mini, input_per_million: "1", output_per_million: "2", effective_from: "2026-01-01T00:00:00Z", source_url: "https://example.com/prices"}',
                        '  - {provider_id: openai, model_id: gpt-4o-mini, input_per_million: "1", output_per_million: "2", effective_from: "2026-01-01T00:00:00Z", source_url: "https://example.com/prices"}\n  - {provider_id: anthropic-audit, model_id: claude-audit, input_per_million: "3", output_per_million: "15", effective_from: "2026-01-01T00:00:00Z", source_url: "https://example.com/prices"}\n  - {provider_id: openai, model_id: text-embedding-3-small, input_per_million: "0.02", output_per_million: "0", effective_from: "2026-01-01T00:00:00Z", source_url: "https://example.com/prices"}\n  - {provider_id: openai, model_id: dall-e-3, unit: per_image, unit_price: "0.04", effective_from: "2026-01-01T00:00:00Z", source_url: "https://example.com/prices"}\n  - {provider_id: openai, model_id: tts-1, unit: per_character, unit_price: "0.000015", effective_from: "2026-01-01T00:00:00Z", source_url: "https://example.com/prices"}\n  - {provider_id: openai, model_id: whisper-1, unit: per_audio_second, unit_price: "0.0001", effective_from: "2026-01-01T00:00:00Z", source_url: "https://example.com/prices"}', 1)
    text = text.replace("  - id: chat-default\n", "  - id: chat-default\n    capabilities: [chat, responses]\n", 1)
    text = text.replace('scopes: ["route:models", "route:chat", "route:responses", "mcp:read"]',
                        'scopes: ["route:models", "route:chat", "route:responses", "route:messages", "mcp:read"]', 1)
    if profile == "services":
        # The services the remaining flags need, run for real: an MCP server
        # (the upstream's /mcp), the registry entry and its execution policy.
        for flag in ("mcp_registry", "mcp_execution"):
            text = set_flag(text, flag, True)
        text = text.replace("mcp_servers: []", f"mcp_servers:\n  - {{id: audit, name: Audit, transport: streamable_http, url: \"http://127.0.0.1:{upstream_port}/mcp\", scopes: [\"mcp:read\", \"mcp:execute\"]}}", 1)
        text = text.replace('mcp_execution:\n  protocol_version: "2025-11-25"\n',
                            f"mcp_execution:\n  protocol_version: auto\n  allow_loopback_http: true\n  allowed_origins: [\"http://127.0.0.1:{upstream_port}\"]\n  servers:\n    - {{id: audit, endpoint_url: \"http://127.0.0.1:{upstream_port}/mcp\", tools: [{{name: echo, allowed_team_ids: [platform]}}]}}\n", 1)
        text = text.replace('scopes: ["mcp:read", "route:*"]', 'scopes: ["mcp:read", "mcp:execute", "route:*"]', 1)
        text = text.replace('"route:messages", "mcp:read"]', '"route:messages", "mcp:read", "mcp:execute"]', 1)
        up = f"http://127.0.0.1:{upstream_port}"
        # A remote cache, an OIDC issuer (the upstream), JIT, SCIM, SAML keys,
        # JWT trust, a Vault and skill keys.
        text = text.replace("cache_backend:\n  backend: memory\n", "cache_backend:\n  backend: redis\n  namespace: audit\n  url_env: AUDIT_REDIS_URL\n  key_env: AUDIT_REDIS_KEY\n  allow_insecure: true\n", 1)
        text = re.sub(r"(?m)^  (saml_service_provider|jit): null.*\n", "", text)
        text = re.sub(r"(?m)^admin:\n", lambda m: "admin:\n"
            f"  oidc:\n    label: Audit SSO\n    group_policy: {{claim: groups, match: any, required_groups: [/audit]}}\n    issuer_url: {up}\n    client_id: m7gtw\n    client_secret_env: AUDIT_OIDC_SECRET\n    redirect_url: http://127.0.0.1:8080/api/v1/admin/auth/oidc/callback\n    allowed_endpoint_origins: [\"{up}\"]\n    allow_loopback_http: true\n    session_epoch: audit-1\n    subject_users:\n      audit-subject: usr_00000000000000000000000000000001\n"
            "  jit:\n    allowed_email_domains: [example.com]\n"
            "  saml_service_provider:\n    key_env: AUDIT_SAML_KEY\n    certificate_env: AUDIT_SAML_CERT\n", text, count=1)
        text += (f"jwt_auth:\n  issuer_url: {up}\n  audience: m7gtw-inference\n  jwks_url: {up}/jwks\n  algorithms: [RS256]\n  allowed_origins: [\"{up}\"]\n  allow_loopback_http: true\n  max_ttl_seconds: 900\n  clock_skew_seconds: 30\n  bindings: []\n"
                 f"secret_manager:\n  kind: hashicorp_vault\n  address: http://127.0.0.1:{SERVICES.get('flag-audit-vault', '8200')}\n  allow_insecure_http: true\n  auth: token\n  token_env: AUDIT_VAULT_TOKEN\n  mount: secret\n  path_prefix: gateway\n"
                 "skill_marketplace:\n  public_base_url: http://127.0.0.1:8080\n"
                 f"skill_signing:\n  trusted_keys:\n    - {{id: audit, public_key: \"{SERVICES.get('ed25519', '')}\"}}\n")
    if profile == "budget":
        # A USD day budget on the team, with an approved rate for the
        # upstream's connection (sha256 of protocol, Base URL, API version).
        conn = hashlib.sha256(f"openai\x00http://127.0.0.1:{upstream_port}/v1\x00".encode()).hexdigest()
        text = set_flag(text, "budget_limits", True)
        text = text.replace("  policies: [] # Key/team TPM", "  policies:\n    - {id: audit-team, subject: team, subject_id: platform, budget_usd: \"100\", budget_period: day}\n  policies_note: [] # Key/team TPM", 1).replace("\n  policies_note: []", "\n ", 1)
        text = text.replace("  rates: [] # Explicitly approved", f"  rates:\n    - {{provider_id: openai, model: gpt-4o-mini, connection: \"{conn}\", input_usd_per_million: \"1\", output_usd_per_million: \"2\", revision: rev-1}}\n  # Explicitly approved", 1)
    return text


# ---------------------------------------------------------------- database

def psql(sql):
    return subprocess.run(["docker", "exec", PG, "psql", "-U", "gateway", "-d", "gateway", "-At", "-c", sql],
                          capture_output=True, text=True, check=True).stdout


def start_postgres(password):
    subprocess.run(["docker", "rm", "-f", PG], capture_output=True)
    subprocess.run(["docker", "run", "-d", "--rm", "--name", PG, "-p", "127.0.0.1::5432", "-e", "POSTGRES_USER=gateway",
                    "-e", "POSTGRES_PASSWORD=" + password, "-e", "POSTGRES_DB=gateway", PG_IMAGE], check=True, capture_output=True)
    for _ in range(60):
        if subprocess.run(["docker", "exec", PG, "pg_isready", "-U", "gateway", "-d", "gateway"], capture_output=True).returncode == 0:
            break
        time.sleep(1)
    time.sleep(2)
    return subprocess.run(["docker", "port", PG, "5432/tcp"], capture_output=True, text=True, check=True).stdout.strip().split(":")[-1]


FINGERPRINT_SQL = """
SELECT json_build_object(
 'event', (SELECT row_to_json(e) FROM gateway_usage_events e WHERE e.request_id = '{rid}' ORDER BY e.id LIMIT 1),
 'events', (SELECT count(*) FROM gateway_usage_events e WHERE e.request_id = '{rid}'),
 'valuation', (SELECT row_to_json(v) FROM gateway_usage_valuations v JOIN gateway_usage_events e ON e.id = v.usage_id WHERE e.request_id = '{rid}' LIMIT 1),
 'charge_lines', (SELECT coalesce(json_agg(row_to_json(l) ORDER BY l.amount_usd), '[]'::json) FROM gateway_usage_charge_lines l JOIN gateway_usage_events e ON e.id = l.usage_id WHERE e.request_id = '{rid}'),
 'reservation', (SELECT row_to_json(q) FROM gateway_quota_reservations q WHERE q.request_id = '{rid}' LIMIT 1),
 'reservations', (SELECT count(*) FROM gateway_quota_reservations q WHERE q.request_id = '{rid}')
)"""


def fingerprint(rid):
    try:
        return json.loads(psql(FINGERPRINT_SQL.replace("{rid}", rid)) or "null")
    except subprocess.CalledProcessError as e:
        return {"error": e.stderr.strip()[:300]}


# ---------------------------------------------------------------- one run

def free_port():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    p = s.getsockname()[1]
    s.close()
    return p


def run_case(work, binary, env, base_text, name, changes, client):
    """Run the gateway with the shipped config plus changes; return the
    validation result and the fingerprint of each request."""
    port = free_port()
    text = re.sub(r"^listen: .*$", f'listen: "127.0.0.1:{port}"', base_text, count=1, flags=re.M)
    for flag, value in changes.items():
        text = set_flag(text, flag, value)
    cfg = os.path.join(work, "cfg", name + ".yaml")
    with open(cfg, "w") as f:
        f.write(text)
    run_env = dict(os.environ, **env, GATEWAY_CONFIG=cfg)
    v = subprocess.run([binary, "validate"], env=run_env, capture_output=True, text=True)
    if v.returncode != 0:
        return {"name": name, "changes": changes, "valid": False, "reason": (v.stderr or v.stdout).strip()[-400:]}
    log = open(os.path.join(work, "logs", name + ".log"), "w")
    proc = subprocess.Popen([binary], env=run_env, stdout=log, stderr=log)
    ready = False
    for _ in range(300):
        if proc.poll() is not None:
            break
        try:
            with urllib.request.urlopen(f"http://127.0.0.1:{port}/health/ready", timeout=1) as r:
                ready = r.status == 200
        except Exception:
            pass
        if ready:
            break
        time.sleep(0.1)
    if not ready:
        proc.kill()
        proc.wait()
        return {"name": name, "changes": changes, "valid": True, "started": False}
    results = {}
    for kind, path, body in REQUESTS:
        rid = f"audit.{name}.{kind}"
        results[kind] = {"status": send(port, client, path, body, rid)}
    proc.send_signal(signal.SIGTERM)
    try:
        proc.wait(timeout=30)
    except subprocess.TimeoutExpired:
        proc.kill()
        proc.wait()
    for kind, _, _ in REQUESTS:
        results[kind]["data"] = fingerprint(f"audit.{name}.{kind}")
    return {"name": name, "changes": changes, "valid": True, "started": True, "requests": results}


# ---------------------------------------------------------------- compare

def flatten(obj, prefix=""):
    out = {}
    if isinstance(obj, dict):
        for k, v in obj.items():
            out.update(flatten(v, f"{prefix}.{k}" if prefix else k))
    elif isinstance(obj, list):
        out[prefix] = json.dumps(obj, sort_keys=True)
    else:
        out[prefix] = obj
    return out


def volatile_fields(a, b):
    """Fields that differ between two runs of the same configuration."""
    vol = set()
    for kind in a["requests"]:
        fa, fb = flatten(a["requests"][kind]), flatten(b["requests"][kind])
        for k in set(fa) | set(fb):
            if fa.get(k) != fb.get(k):
                vol.add((kind, k))
    return vol


def normalise(results, name):
    """Run-specific text (the run's name inside request IDs) removed."""
    return json.loads(json.dumps(results).replace(f"audit.{name}.", "audit.RUN."))


def compare(base, run, vol):
    diffs = []
    for kind in base["requests"]:
        fa, fb = flatten(base["requests"][kind]), flatten(run["requests"].get(kind, {}))
        for k in sorted(set(fa) | set(fb)):
            if (kind, k) in vol or k.endswith(("_at", ".id", "usage_id")):
                continue
            if fa.get(k) != fb.get(k):
                diffs.append({"request": kind, "field": k, "shipped": fa.get(k), "changed": fb.get(k)})
    return diffs


# ---------------------------------------------------------------- main

def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--work", required=True)
    ap.add_argument("--only", default="")
    ap.add_argument("--jobs", type=int, default=4)
    ap.add_argument("--profile", default="shipped", choices=["shipped", "budget", "services"])
    a = ap.parse_args()
    work = os.path.abspath(a.work)
    for d in ("cfg", "logs"):
        os.makedirs(os.path.join(work, d), exist_ok=True)
    binary = os.path.join(work, "gateway")
    subprocess.run(["go", "build", "-o", binary, "./cmd/gateway"], cwd=ROOT, check=True)
    cat = flag_catalog()
    password = secrets.token_hex(12)
    pg_port = start_postgres(password)
    client = "gw_" + secrets.token_hex(24)
    sha = lambda s: hashlib.sha256(s.encode()).hexdigest()
    env = {
        "GATEWAY_DATABASE_URL": f"postgres://gateway:{password}@127.0.0.1:{pg_port}/gateway?sslmode=disable",
        "GATEWAY_UI_ADMIN_SHA256": sha(secrets.token_hex(16)), "GATEWAY_UI_VIEWER_SHA256": sha(secrets.token_hex(16)),
        "GATEWAY_UI_SESSION_KEY": secrets.token_hex(32), "GATEWAY_PROVIDER_ENCRYPTION_KEY": secrets.token_hex(32),
        "GATEWAY_CONTENT_ENCRYPTION_KEY": secrets.token_hex(32), "GATEWAY_CLIENT_KEY_SHA256": sha(client),
        "OPENAI_API_KEY": "sk-audit-not-a-real-key",
    }
    if a.profile == "services":
        env.update(services_setup(work))
    up = start_upstream()
    base_text = base_config(up, a.profile)
    if a.profile == "services":
        REQUESTS.append(("mcp_call", "/v1/mcp/servers/audit/tools/call", {"name": "echo", "arguments": {"text": "hi"}}))
    if a.profile == "budget":
        # A budgeted request declares its output bound.
        for _, _, body in REQUESTS:
            body["max_output_tokens" if "input" in body else "max_tokens"] = 32
    shipped = shipped_values(base_text, cat)
    # The shipped configuration twice: what it records, and which fields are
    # volatile between two identical runs.
    b1 = run_case(work, binary, env, base_text, "shipped-1", {}, client)
    b2 = run_case(work, binary, env, base_text, "shipped-2", {}, client)
    if not (b1.get("started") and b2.get("started")):
        sys.exit("the shipped configuration did not start: " + json.dumps(b1)[:600])
    b1["requests"], b2["requests"] = normalise(b1["requests"], "shipped-1"), normalise(b2["requests"], "shipped-2")
    vol = volatile_fields(b1, b2)
    flags = [f for f in (a.only.split(",") if a.only else sorted(cat)) if f]
    cases = []
    for f in flags:
        target = not shipped[f]
        changes = {f: target}
        # Turned on: with what it requires. Turned off: with what depends on it.
        for g in closure(cat, f, "requires" if target else "dependents"):
            if shipped[g] != target:
                changes[g] = target
        if target:
            # A "one of" group with none on gets its first flag, and that
            # flag's own prerequisites.
            for h in [f] + sorted(closure(cat, f, "requires")):
                for group in cat[h].get("requires_any") or []:
                    if not any(changes.get(x, shipped[x]) for x in group):
                        changes[group[0]] = True
                        for g in closure(cat, group[0], "requires"):
                            if not shipped[g]:
                                changes[g] = True
        cases.append((f, changes))
    report = {"shipped": b1, "volatile": sorted(f"{k}:{v}" for k, v in vol), "flags": {}}

    def one(case):
        f, changes = case
        r = run_case(work, binary, env, base_text, f, changes, client)
        if r.get("started"):
            r["requests"] = normalise(r["requests"], f)
            r["diffs"] = compare(b1, r, vol)
        return f, r

    with concurrent.futures.ThreadPoolExecutor(a.jobs) as ex:
        for i, (f, r) in enumerate(ex.map(one, cases), 1):
            report["flags"][f] = r
            state = "refused" if not r["valid"] else "no-start" if not r.get("started") else f"{len(r['diffs'])} diffs"
            print(f"[{i}/{len(cases)}] {f} -> {'on' if not shipped[f] else 'off'} ({len(r['changes'])} flags): {state}", flush=True)
    with open(os.path.join(work, "report.json"), "w") as fh:
        json.dump(report, fh, indent=1, sort_keys=True, default=str)
    refused = [f for f, r in report["flags"].items() if not r["valid"]]
    nostart = [f for f, r in report["flags"].items() if r["valid"] and not r.get("started")]
    changed = [f for f, r in report["flags"].items() if r.get("diffs")]
    print(f"\n{len(flags)} flags: {len(changed)} change recorded data, {len(refused)} refused by validation, {len(nostart)} did not start, "
          f"{len(flags) - len(changed) - len(refused) - len(nostart)} recorded the same data")
    subprocess.run(["docker", "rm", "-f", PG], capture_output=True)
    services_teardown()


if __name__ == "__main__":
    main()
