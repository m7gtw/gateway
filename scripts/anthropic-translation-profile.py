#!/usr/bin/env python3
"""Chat Completions -> Anthropic Messages translation profile.

Drives the compiled gateway on PostgreSQL through the minimum Chat
Completions profiles that reach an Anthropic target by translation, and
writes one sanitized receipt per profile: HTTP outcome, correlation IDs,
reported usage, the valued cost and the quota ledger row (reserved and
settled USD at the approved rate), each with its own checks.

Modes:
  --plan                print the profiles, exact requests and the token and
                        cost upper bound; no process, no network.
  --dry-run             a local mock answers as Anthropic does; the gateway
                        translates to it. No paid call.
  --real                the official Anthropic API. Refused unless
                        --authorized-calls equals the number of profiles: it
                        spends real money and needs the owner's approval.

The provider key (real mode only) is read as data from the file named by
--key-file, one ANTHROPIC_API_KEY=... line; it is passed to the gateway in
its environment only, never printed, logged, put in argv or in a receipt.
"""
import argparse
import hashlib
import http.server
import json
import os
import re
import secrets
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request
from decimal import Decimal
from pathlib import Path

MODEL = "claude-haiku-4-5-20251001"
# Published per-million prices, to be confirmed on the pricing page on the
# day of the run: the approved rate and the manual price both use them.
INPUT_USD, OUTPUT_USD, CACHE_READ_USD, CACHE_WRITE_USD = Decimal("1"), Decimal("5"), Decimal("0.10"), Decimal("1.25")
PRICE_SOURCE = "https://platform.claude.com/docs/en/about-claude/pricing"
ALIAS, PROVIDER = "profile-claude", "profile-anthropic"

WEATHER_TOOL = {"type": "function", "function": {"name": "get_weather", "description": "Current weather for a city.",
                "parameters": {"type": "object", "properties": {"city": {"type": "string"}}, "required": ["city"]}}}

# The minimum profiles the synthetic replay did not cover.
# input_bound counts the request text at 3 bytes per token plus the
# provider's tool-use system prompt (about 350 tokens on Claude 4 models);
# output_bound is max_tokens, which a cancelled stream may still spend.
PROFILES = [
    {"id": "chat_json", "why": "Plain text JSON: translation, credential replacement, usage proof, exact settlement",
     "body": {"model": ALIAS, "max_tokens": 8, "temperature": 0, "messages": [
         {"role": "system", "content": "Answer with one word."}, {"role": "user", "content": "Reply with the word ok."}]},
     "tool_overhead": 0},
    {"id": "chat_sse", "why": "Streamed text with include_usage: SSE translation, final usage chunk, [DONE], streamed settlement",
     "body": {"model": ALIAS, "max_tokens": 8, "temperature": 0, "stream": True, "stream_options": {"include_usage": True}, "messages": [
         {"role": "system", "content": "Answer with one word."}, {"role": "user", "content": "Reply with the word ok."}]},
     "tool_overhead": 0},
    {"id": "chat_tool_json", "why": "Forced function call: tool and tool_choice translation, tool_calls answer, input-heavy usage",
     "body": {"model": ALIAS, "max_tokens": 64, "temperature": 0, "tools": [WEATHER_TOOL],
              "tool_choice": {"type": "function", "function": {"name": "get_weather"}},
              "messages": [{"role": "user", "content": "What is the weather in Paris?"}]},
     "tool_overhead": 350},
    {"id": "chat_sse_cancel", "why": "Client cancels a stream after its first content delta: no retry, the reservation ends settled from proven usage or held unknown, never released as zero",
     "body": {"model": ALIAS, "max_tokens": 128, "temperature": 0, "stream": True, "stream_options": {"include_usage": True},
              "messages": [{"role": "user", "content": "Count from 1 to 40, separated by spaces."}]},
     "tool_overhead": 0, "cancel": True},
]


def estimate(profile):
    text = json.dumps(profile["body"]["messages"]) + json.dumps(profile["body"].get("tools", []))
    input_bound = (len(text.encode()) + 2) // 3 + profile["tool_overhead"] + 16
    output_bound = profile["body"]["max_tokens"]
    usd = (Decimal(input_bound) * INPUT_USD + Decimal(output_bound) * OUTPUT_USD) / Decimal(1_000_000)
    return input_bound, output_bound, usd


def plan():
    rows, total = [], Decimal(0)
    for p in PROFILES:
        i, o, usd = estimate(p)
        total += usd
        rows.append({"profile": p["id"], "why": p["why"], "request": p["body"], "input_tokens_bound": i, "output_tokens_bound": o, "usd_upper_bound": str(usd)})
    return {"model": MODEL, "paid_calls": len(PROFILES), "prices_per_million": {"input": str(INPUT_USD), "output": str(OUTPUT_USD)},
            "profiles": rows, "usd_upper_bound_total": str(total)}


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


class MockAnthropic(http.server.BaseHTTPRequestHandler):
    """Answers /v1/messages as Anthropic does, JSON or SSE, and records
    what reached it (path, auth headers, translated body)."""
    seen = []
    key = ""

    def log_message(self, *_):
        pass

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers.get("Content-Length", "0"))) or b"{}")
        MockAnthropic.seen.append({"path": self.path, "x_api_key_matches": self.headers.get("x-api-key") == MockAnthropic.key,
                                   "authorization_present": bool(self.headers.get("Authorization")),
                                   "anthropic_version": self.headers.get("anthropic-version", ""), "body": body})
        tool = bool(body.get("tools"))
        content = [{"type": "tool_use", "id": "toolu_" + secrets.token_hex(8), "name": "get_weather", "input": {"city": "Paris"}}] if tool else [{"type": "text", "text": "ok"}]
        usage_in = 21 if not tool else 412
        if not body.get("stream"):
            answer = {"id": "msg_" + secrets.token_hex(8), "type": "message", "role": "assistant", "model": MODEL, "content": content,
                      "stop_reason": "tool_use" if tool else "end_turn", "stop_sequence": None,
                      "usage": {"input_tokens": usage_in, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0, "output_tokens": 18 if tool else 2, "service_tier": "standard"}}
            raw = json.dumps(answer).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)
            return
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        long = "Count" in json.dumps(body.get("messages"))
        words = [f"{n} " for n in range(1, 41)] if long else ["ok"]

        def event(name, data):
            self.wfile.write(f"event: {name}\ndata: {json.dumps(data)}\n\n".encode())
            self.wfile.flush()
        try:
            event("message_start", {"type": "message_start", "message": {"id": "msg_" + secrets.token_hex(8), "type": "message", "role": "assistant", "model": MODEL, "content": [], "stop_reason": None, "stop_sequence": None,
                                                                         "usage": {"input_tokens": usage_in, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0, "output_tokens": 1, "service_tier": "standard"}}})
            event("content_block_start", {"type": "content_block_start", "index": 0, "content_block": {"type": "text", "text": ""}})
            for word in words:
                event("content_block_delta", {"type": "content_block_delta", "index": 0, "delta": {"type": "text_delta", "text": word}})
                if long:
                    time.sleep(0.05)
            event("content_block_stop", {"type": "content_block_stop", "index": 0})
            event("message_delta", {"type": "message_delta", "delta": {"stop_reason": "end_turn", "stop_sequence": None}, "usage": {"output_tokens": len(words) * 2}})
            event("message_stop", {"type": "message_stop"})
        except (BrokenPipeError, ConnectionResetError):
            pass


def workspace_headers():
    """A user key that is not scoped to a workspace needs the workspace ID on
    every call; it is not a secret, so it travels as a fixed provider header."""
    workspace = os.environ.get("PROFILE_ANTHROPIC_WORKSPACE_ID", "").strip()
    if not workspace:
        return ""
    if not re.fullmatch(r"wrkspc_[A-Za-z0-9]{8,64}", workspace):
        raise SystemExit("PROFILE_ANTHROPIC_WORKSPACE_ID must look like wrkspc_...")
    return "    headers:\n      anthropic-workspace-id: " + workspace + "\n"


CONFIG = """version: 1
listen: "127.0.0.1:{gw_port}"
logging:
  level: info
features:
  ui: true
  chat_completions: true
  usage_analytics: true
  usage_valuation: true
  manual_price_catalog: true
  durable_usage: true
  budget_limits: true
  tpm_limits: true
  quota_management: true
  stream_usage: true
  quota_streaming: true
storage:
  database_url_env: GATEWAY_DATABASE_URL
  database:
    tls:
      mode: disable
server:
  response_headers:
    cost: true
admin:
  token_sha256_env: PROFILE_ADMIN_HASH
  session_key_env: PROFILE_SESSION_KEY
  allow_insecure_http: true
keys:
  - id: profile-client
    principal: profile-client
    team: profile
    kind: service_account
    sha256_env: PROFILE_CLIENT_HASH
    allowed_models: [{alias}]
    scopes: ["route:chat"]
providers:
  - id: {provider}
    protocol: anthropic
    base_url: {base_url}
    api_key_env: PROFILE_PROVIDER_KEY
{provider_headers}models:
  - id: {alias}
    capabilities: [chat]
    targets: [{{provider: {provider}, model: {model}}}]
price_book:
  - provider_id: {provider}
    model_id: {model}
    input_per_million: "{input}"
    output_per_million: "{output}"
    effective_from: "2026-01-01T00:00:00Z"
    source_url: {source}
quotas:
  policies:
    - id: profile-key
      subject: key
      subject_id: profile-client
      tpm: 100000
      budget_usd: "1"
      budget_period: day
  rates:
    - provider_id: {provider}
      model: {model}
      connection: "{connection}"
      input_usd_per_million: "{input}"
      output_usd_per_million: "{output}"
      cache_read_usd_per_million: "{cache_read}"
      cache_write_usd_per_million: "{cache_write}"
      revision: profile-rev-1
mcp_servers: []
rate_policies: []
"""


def call(base, method, path, body=None, headers=None, timeout=60):
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(base + path, data=data, method=method, headers={"Content-Type": "application/json", **(headers or {})})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            return r.status, dict(r.headers), r.read()
    except urllib.error.HTTPError as e:
        return e.code, dict(e.headers), e.read()


def read_key_file(path):
    for line in Path(path).read_text().splitlines():
        name, _, value = line.partition("=")
        if name.strip() == "ANTHROPIC_API_KEY":
            return value.strip().strip('"').strip("'")
    raise SystemExit("ANTHROPIC_API_KEY not found in the key file")


def stream_chat(base, token, body, cancel):
    """Reads an SSE answer; with cancel, closes after the first content delta."""
    req = urllib.request.Request(base + "/v1/chat/completions", data=json.dumps(body).encode(), method="POST",
                                 headers={"Content-Type": "application/json", "Authorization": "Bearer " + token})
    events, usage, done, cancelled = 0, None, False, False
    try:
        opened = urllib.request.urlopen(req, timeout=60)
    except urllib.error.HTTPError as e:
        return e.code, dict(e.headers), {"events": 0, "usage": None, "done": False, "cancelled": False, "error": e.read()[:300].decode(errors="replace")}
    with opened as r:
        headers = dict(r.headers)
        for raw in r:
            line = raw.decode().strip()
            if not line.startswith("data:"):
                continue
            data = line[5:].strip()
            if data == "[DONE]":
                done = True
                break
            chunk = json.loads(data)
            events += 1
            usage = chunk.get("usage") or usage
            if cancel and any((c.get("delta") or {}).get("content") for c in chunk.get("choices", [])):
                cancelled = True
                break
        status = r.status
    return status, headers, {"events": events, "usage": usage, "done": done, "cancelled": cancelled}


def expected_usd(usage):
    if not usage:
        return None
    cost = (Decimal(usage.get("prompt_tokens", 0)) * INPUT_USD + Decimal(usage.get("completion_tokens", 0)) * OUTPUT_USD) / Decimal(1_000_000)
    return cost


def run(args):
    mode = "real" if args.real else "dry_run"
    if args.real and args.authorized_calls != len(PROFILES):
        raise SystemExit(f"--real needs --authorized-calls {len(PROFILES)}: the owner must approve each paid call")
    database = os.environ.get("PROFILE_DATABASE_URL")
    if not database:
        raise SystemExit("set PROFILE_DATABASE_URL to an owned, empty PostgreSQL database")
    binary = Path(args.gateway_bin).resolve()
    work = Path(tempfile.mkdtemp(prefix="anthropic-profile-"))
    out_dir = Path(args.out) / f"{mode}-{time.strftime('%Y%m%dT%H%M%S')}"
    out_dir.mkdir(parents=True, exist_ok=True)
    mock = None
    provider_key = secrets.token_hex(16)
    if args.real:
        provider_key = read_key_file(args.key_file)
        base_url = "https://api.anthropic.com/v1"
    else:
        MockAnthropic.key, MockAnthropic.seen = provider_key, []
        mock = http.server.ThreadingHTTPServer(("127.0.0.1", free_port()), MockAnthropic)
        threading.Thread(target=mock.serve_forever, daemon=True).start()
        base_url = f"http://127.0.0.1:{mock.server_address[1]}/v1"
    connection = hashlib.sha256(("anthropic\x00" + base_url + "\x00").encode()).hexdigest()
    gw_port = free_port()
    config = work / "gateway.yaml"
    config.write_text(CONFIG.format(gw_port=gw_port, alias=ALIAS, provider=PROVIDER, model=MODEL, base_url=base_url, connection=connection,
                                    input=INPUT_USD, output=OUTPUT_USD, cache_read=CACHE_READ_USD, cache_write=CACHE_WRITE_USD, source=PRICE_SOURCE,
                                    provider_headers=workspace_headers()))
    admin, client = secrets.token_urlsafe(24), "gw_profile_" + secrets.token_urlsafe(24)
    env = {"PATH": "/usr/bin:/bin", "HOME": str(work), "TMPDIR": str(work), "GATEWAY_CONFIG": str(config), "GATEWAY_DATABASE_URL": database,
           "PROFILE_ADMIN_HASH": hashlib.sha256(admin.encode()).hexdigest(), "PROFILE_SESSION_KEY": secrets.token_hex(32),
           "PROFILE_CLIENT_HASH": hashlib.sha256(client.encode()).hexdigest(), "PROFILE_PROVIDER_KEY": provider_key}
    log = (work / "gateway.log").open("wb")
    gateway = subprocess.Popen([str(binary)], env=env, cwd=work, stdout=log, stderr=subprocess.STDOUT)
    base = f"http://127.0.0.1:{gw_port}"
    receipts, checks = [], {}
    try:
        for _ in range(120):
            try:
                if call(base, "GET", "/health/ready", timeout=2)[0] == 200:
                    break
            except OSError:
                pass
            time.sleep(0.25)
        else:
            raise SystemExit("gateway did not become ready; see " + str(work / "gateway.log"))
        status, headers, raw = call(base, "POST", "/api/v1/admin/login", {"token": admin})
        cookie = headers.get("Set-Cookie", "").split(";")[0]
        csrf = cookie.split("=", 1)[1].split(".")[1] if "." in cookie else ""
        session = {"Cookie": cookie, "X-CSRF-Token": csrf}
        status, _, raw = call(base, "GET", "/api/v1/admin/quota-policies", headers=session)
        quota = json.loads(raw)
        status, _, raw = call(base, "POST", "/api/v1/admin/quota-policies/adopt-base", {"version": quota.get("version"), "base_fingerprint": quota.get("base_fingerprint")}, headers=session)
        checks["quota_base_adopted"] = status == 200
        for profile in PROFILES:
            before = len(MockAnthropic.seen)
            receipt = {"profile": profile["id"], "mode": mode}
            if profile["body"].get("stream"):
                status, headers, stream = stream_chat(base, client, profile["body"], profile.get("cancel", False))
                receipt.update({"status": status, "stream": stream})
                usage = stream["usage"]
            else:
                status, headers, raw = call(base, "POST", "/v1/chat/completions", profile["body"], {"Authorization": "Bearer " + client})
                answer = json.loads(raw)
                usage = answer.get("usage")
                choice = (answer.get("choices") or [{}])[0]
                receipt.update({"status": status, "finish_reason": choice.get("finish_reason"), "has_text": bool((choice.get("message") or {}).get("content")),
                                "tool_calls": [c.get("function", {}).get("name") for c in (choice.get("message") or {}).get("tool_calls") or []]})
            receipt.update({"request_id": headers.get("X-Request-Id"), "traceparent": headers.get("Traceparent") or headers.get("traceparent"),
                            "provider": headers.get("X-Gateway-Provider"), "usage": usage, "cost_header": headers.get("X-Gateway-Cost-USD")})
            time.sleep(1.0 if profile.get("cancel") else 0.3)
            if mock is not None:
                upstream = MockAnthropic.seen[before:]
                receipt["upstream"] = [{"path": u["path"], "x_api_key_matches": u["x_api_key_matches"], "authorization_present": u["authorization_present"],
                                        "anthropic_version": u["anthropic_version"], "model": u["body"].get("model"), "max_tokens": u["body"].get("max_tokens"),
                                        "stream": bool(u["body"].get("stream")), "tools": [t.get("name") for t in u["body"].get("tools") or []],
                                        "system_present": bool(u["body"].get("system"))} for u in upstream]
            receipts.append(receipt)
        status, _, raw = call(base, "GET", "/api/v1/admin/quota-policies/ledger?limit=100", headers=session)
        ledger = {row.get("request_id"): row for row in json.loads(raw).get("items", [])} if status == 200 else {}
        # The cost header follows a relayed answer as a trailer, which urllib
        # does not expose: the persisted valuation is read instead.
        status, _, raw = call(base, "GET", "/api/v1/admin/valuation", headers=session)  # the last 24 hours
        valued = {row.get("request_id"): row for row in json.loads(raw).get("items", [])} if status == 200 else {}
        checks["valuation_readable"] = status == 200
        if status != 200:
            print("valuation read failed:", status, raw[:300].decode(errors="replace"), file=sys.stderr)
        for receipt in receipts:
            row = ledger.get(receipt["request_id"]) or {}
            receipt["ledger"] = {k: row.get(k) for k in ("state", "reserved_tokens", "reserved_usd", "actual_usd", "input_tokens", "output_tokens", "budget_applied", "overrun_usd")}
            value = valued.get(receipt["request_id"]) or {}
            receipt["valuation"] = {k: value.get(k) for k in ("state", "reason", "amount_usd")}
            want = expected_usd(receipt.get("usage"))
            name = receipt["profile"]
            checks[f"{name}_http_200"] = receipt["status"] == 200
            checks[f"{name}_correlated"] = bool(receipt["request_id"]) and bool(receipt["traceparent"]) and receipt["provider"] == PROVIDER
            if name == "chat_sse_cancel":
                # Cancelled: never released as zero; settled only from usage the provider proved.
                checks[f"{name}_no_zero_release"] = row.get("state") in ("settled", "unknown", "reserved")
                checks[f"{name}_single_upstream_send"] = mock is None or len(receipt.get("upstream", [])) == 1
                continue
            checks[f"{name}_usage_reported"] = bool(receipt["usage"]) and receipt["usage"].get("prompt_tokens", 0) > 0
            checks[f"{name}_settled_exact"] = row.get("state") == "settled" and want is not None and Decimal(row.get("actual_usd") or "-1") == want
            checks[f"{name}_reserved_covers"] = row.get("budget_applied") is True and Decimal(row.get("reserved_usd") or "0") >= (want or Decimal(0))
            checks[f"{name}_valued_exact"] = value.get("state") == "known" and want is not None and Decimal(value.get("amount_usd") or "-1") == want
            if mock is not None:
                up = receipt.get("upstream") or [{}]
                checks[f"{name}_credential_replaced"] = len(up) == 1 and up[0].get("x_api_key_matches") is True and up[0].get("authorization_present") is False
                checks[f"{name}_translated_to_messages"] = up[0].get("path") == "/v1/messages" and up[0].get("model") == MODEL and bool(up[0].get("anthropic_version"))
        checks["tool_call_translated"] = any(r["profile"] == "chat_tool_json" and r.get("tool_calls") == ["get_weather"] and r.get("finish_reason") == "tool_calls" for r in receipts)
        checks["stream_terminated"] = any(r["profile"] == "chat_sse" and r["stream"]["done"] and r["stream"]["usage"] for r in receipts)
        log_text = (work / "gateway.log").read_text(errors="replace")
        checks["secrets_absent_from_logs"] = provider_key not in log_text and client not in log_text and admin not in log_text
    finally:
        gateway.terminate()
        try:
            gateway.wait(20)
        except subprocess.TimeoutExpired:
            gateway.kill()
        log.close()
        if mock is not None:
            mock.shutdown()
    summary = {"task": "anthropic-translation-profile", "mode": mode, "model": MODEL, "gateway_binary_sha256": hashlib.sha256(binary.read_bytes()).hexdigest(),
               "paid_calls": len(PROFILES) if args.real else 0, "plan": plan(), "checks": checks, "passed": all(checks.values()), "receipts": receipts}
    (out_dir / "receipt.json").write_text(json.dumps(summary, indent=2, default=str))
    print(json.dumps({"receipt": str(out_dir / "receipt.json"), "passed": summary["passed"], "failed": sorted(k for k, v in checks.items() if not v)}, indent=2))
    return 0 if summary["passed"] else 1


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--plan", action="store_true")
    mode.add_argument("--dry-run", action="store_true")
    mode.add_argument("--real", action="store_true")
    parser.add_argument("--gateway-bin", default="gateway")
    parser.add_argument("--out", required=True, help="folder for the run's records (each run writes a dated subfolder)")
    parser.add_argument("--key-file", default="")
    parser.add_argument("--authorized-calls", type=int, default=0)
    args = parser.parse_args()
    if args.plan:
        print(json.dumps(plan(), indent=2))
        return 0
    return run(args)


if __name__ == "__main__":
    sys.exit(main())
