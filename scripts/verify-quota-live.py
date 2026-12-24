#!/usr/bin/env python3
"""Explicit, bounded real-provider quota validation through the production binary.

Run only inside scripts/with-test-services.py. Paid calls require
GATEWAY_TEST_REAL_QUOTAS=1; --prepare-only never reads provider credentials.
The normal quality gate rejects the paid opt-in. Reports contain metadata only.
"""
from __future__ import annotations

import argparse
import base64
from decimal import Decimal
import hashlib
import json
import math
import os
from pathlib import Path
import re
import secrets
import shlex
import signal
import socket
import subprocess
import struct
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
import zlib

from test_process import Cancellation, RunCancelled, require_parent_budget, run_owned, terminate_group

ROOT = Path(__file__).resolve().parents[1]
OFFICIAL = {
    "openai": ("openai", "https://api.openai.com/v1", "OPENAI_API_KEY"),
    "anthropic": ("anthropic", "https://api.anthropic.com/v1", "ANTHROPIC_API_KEY"),
    "gemini": ("gemini", "https://generativelanguage.googleapis.com/v1beta", "GEMINI_API_KEY"),
}
PROFILES = {
    "openai": {"chat_json", "chat_stream", "responses_json", "responses_stream"},
    "anthropic": {"messages_json", "messages_stream", "messages_cache_write", "messages_cache_read"},
    "gemini": {"generate_json", "generate_stream"},
}
PRICE_FIELDS = {"input_usd_per_million", "output_usd_per_million", "cache_read_usd_per_million", "cache_write_usd_per_million", "cache_write_1h_usd_per_million"}
MODEL = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$")


class CheckFailure(Exception):
    """Only a fixed local check name, never remote text or credentials."""


def require(condition, name):
    if not condition:
        raise CheckFailure(name)


def validate_plan(plan):
    require(isinstance(plan, dict) and set(plan) <= {"providers", "max_requests", "max_output_tokens", "budget_usd"}, "plan_fields")
    providers = plan.get("providers")
    require(isinstance(providers, list) and 1 <= len(providers) <= 3, "plan_providers")
    require(type(plan.get("max_requests", 6)) is int and 1 <= plan.get("max_requests", 6) <= 14, "plan_request_limit")
    require(type(plan.get("max_output_tokens", 64)) is int and 1 <= plan.get("max_output_tokens", 64) <= 256, "plan_output_limit")
    budget = plan.get("budget_usd", "0.25")
    require(isinstance(budget, str) and re.fullmatch(r"0\.[0-9]{1,6}|1(?:\.0{1,6})?", budget) is not None and 0 < Decimal(budget) <= 1, "plan_budget")
    seen, calls = set(), 0
    for provider in providers:
        require(isinstance(provider, dict) and set(provider) <= {"provider", "model", "response_models", "rates", "profiles", "reasoning", "workspace_id", "json_image", "stream_tool"}, "provider_fields")
        name = provider.get("provider")
        require(name in OFFICIAL and name not in seen, "provider_whitelist")
        seen.add(name)
        require(isinstance(provider.get("model"), str) and MODEL.fullmatch(provider["model"]), "model_id")
        models = provider.get("response_models", [])
        require(isinstance(models, list) and len(models) <= 8 and all(isinstance(m, str) and MODEL.fullmatch(m) for m in models), "response_models")
        rates = provider.get("rates")
        require(isinstance(rates, dict) and {"input_usd_per_million", "output_usd_per_million"} <= set(rates) <= PRICE_FIELDS | {"image_input_tokens", "max_images", "image_floor"}, "rate_fields")
        for key, value in rates.items():
            if key not in PRICE_FIELDS:
                continue
            require(isinstance(value, str) and re.fullmatch(r"(?:0|[1-9][0-9]{0,3})(?:\.[0-9]{1,6})?", value) is not None and Decimal(value) <= 1000, "rate_decimal")
        profiles = provider.get("profiles")
        require(isinstance(profiles, list) and 1 <= len(profiles) <= 4 and all(isinstance(p, str) for p in profiles) and len(set(profiles)) == len(profiles) and all(p in PROFILES[name] for p in profiles), "profile_whitelist")
        if any(profile.startswith("messages_cache") for profile in profiles):
            require(name == "anthropic" and "messages_cache_write" in profiles and "messages_cache_read" in profiles and profiles.index("messages_cache_write") < profiles.index("messages_cache_read") and {"cache_read_usd_per_million", "cache_write_1h_usd_per_million"} <= set(rates), "cache_profile_pair_and_prices")
        require(type(provider.get("reasoning", False)) is bool, "reasoning_flag")
        for field in ("json_image", "stream_tool"):
            require(type(provider.get(field, False)) is bool, "profile_option")
        require(not provider.get("stream_tool") or name == "openai", "tool_profile")
        if "workspace_id" in provider:
            require(name == "anthropic" and isinstance(provider["workspace_id"], str) and re.fullmatch(r"[A-Za-z0-9_-]{1,128}", provider["workspace_id"]), "workspace_header")
        if provider.get("json_image"):
            require(type(rates.get("image_input_tokens")) is int and 1 <= rates["image_input_tokens"] <= 65536 and rates.get("max_images") == 1 and rates.get("image_floor") == "ceiling", "approved_single_image_ceiling")
        require("image_input_tokens" not in rates or type(rates["image_input_tokens"]) is int and 1 <= rates["image_input_tokens"] <= 65536, "image_ceiling")
        require("max_images" not in rates or type(rates["max_images"]) is int and rates["max_images"] == 1, "image_count")
        require("image_floor" not in rates or rates["image_floor"] == "ceiling", "image_floor")
        calls += len(profiles)
    require(calls <= plan.get("max_requests", 6), "planned_call_limit")
    return plan


def read_credentials(path, names):
    # Inspect names first; never parse/export other providers from the file.
    values, total = {}, 0
    with open(path) as source:
        while True:
            line = source.readline(16385)
            if not line:
                break
            total += len(line)
            require(len(line) <= 16384 and total <= 1024 * 1024, "credential_file_bound")
            equals = line.find("=")
            if equals < 0:
                continue
            name = line[:equals].strip()
            if name.startswith("export "):
                name = name[7:].strip()
            if name not in names:
                continue
            require(name not in values, "duplicate_credential_variable")
            try:
                parts = shlex.split(line[equals + 1:].strip(), comments=True, posix=True)
            except ValueError:
                raise CheckFailure("credential_syntax") from None
            require(len(parts) == 1 and 0 < len(parts[0]) <= 4096 and not any(marker in parts[0] for marker in ("${", "$(", "`")), "credential_value")
            values[name] = parts[0]
    require(set(values) == set(names), "required_provider_credential")
    return values


def fixture_database(env):
    value = env.get("GATEWAY_TEST_DATABASE_URL", "")
    parsed = urllib.parse.urlsplit(value)
    try:
        good = parsed.scheme in ("postgres", "postgresql") and parsed.hostname in ("127.0.0.1", "localhost", "::1") and parsed.port and parsed.path == "/gateway_test"
    except ValueError:
        good = False
    require(good and parsed.username == "gateway_test" and bool(parsed.password) and re.fullmatch(r"[a-f0-9]{32}", env.get("GATEWAY_TEST_RUN_ID", "")) and env.get("GATEWAY_TEST_COMPOSE_PROJECT") == "m7gtw-test-" + env.get("GATEWAY_TEST_RUN_ID", ""), "owned_local_fixture_required")
    require(urllib.parse.parse_qs(parsed.query) == {"sslmode": ["disable"]}, "fixture_dsn_options")
    return value


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *_args, **_kwargs):
        return None


class Client:
    def __init__(self, origin, cancellation, deadline):
        self.origin, self.cancel, self.deadline = origin, cancellation, deadline
        self.cookie, self.csrf = "", ""
        self.opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())

    def request(self, method, path, body=None, bearer=None, correlation=None, admin=False, stream=False):
        self.cancel.check()
        remaining = self.deadline - time.monotonic()
        require(remaining > 0, "run_deadline")
        headers = {}
        if admin:
            headers.update(Cookie=self.cookie, **{"X-CSRF-Token": self.csrf, "Origin": self.origin})
        if bearer:
            headers["Authorization"] = "Bearer " + bearer
        if correlation:
            headers.update({"X-Request-Id": correlation[0], "traceparent": "00-" + correlation[1] + "-" + correlation[2] + "-01"})
        payload = None
        if body is not None:
            payload = json.dumps(body, separators=(",", ":")).encode()
            headers["Content-Type"] = "application/json"
        try:
            response = self.opener.open(urllib.request.Request(self.origin + path, data=payload, method=method, headers=headers), timeout=min(60, remaining))
        except urllib.error.HTTPError as error:
            response = error
        with response:
            raw = response.read(2 * 1024 * 1024 + 1)
            require(len(raw) <= 2 * 1024 * 1024, "response_size")
            result = None
            if not stream or response.status != 200:
                try:
                    result = json.loads(raw) if raw else None
                except (ValueError, UnicodeError):
                    pass
            if stream and response.status == 200:
                observed = False
                for line in raw.splitlines():
                    if not line.startswith(b"data:"):
                        continue
                    try:
                        event = json.loads(line[5:])
                        observed = observed or any(choice.get("delta", {}).get("tool_calls") for choice in event.get("choices", []))
                    except (ValueError, AttributeError):
                        pass
                result = {"observed_function_call": bool(observed)}
            # Never retain raw model output, response payload or remote errors.
            return response.status, response.headers, result

    def admin(self, method, path, body=None):
        status, _, data = self.request(method, "/api/v1/admin/" + path, body, admin=True)
        require(status == 200 and isinstance(data, dict), "admin_" + path.split("?")[0].split("/")[0])
        return data


class Gateway:
    def __init__(self, binary, env, credentials, cancel):
        self.binary, self.env, self.cancel = binary, env, cancel
        self.secrets = tuple(value.encode() for value in credentials if value)
        self.process, self.reader = None, None
        self.records, self.log_failure, self.total = [], False, 0
        self.raw = bytearray()
        cancel.gateway = self

    def read_logs(self):
        pending, tail = b"", b""
        overlap = max((len(x) for x in self.secrets), default=1) - 1
        try:
            while True:
                chunk = os.read(self.process.stdout.fileno(), 8192)
                if not chunk:
                    break
                self.total += len(chunk)
                if self.total <= 2 * 1024 * 1024:
                    self.raw.extend(chunk)
                if self.total > 2 * 1024 * 1024 or any(secret in tail + chunk for secret in self.secrets):
                    self.log_failure = True
                tail = (tail + chunk)[-overlap:] if overlap else b""
                pending += chunk
                if len(pending) > 65536:
                    self.log_failure = True
                    pending = b""
                while b"\n" in pending:
                    line, pending = pending.split(b"\n", 1)
                    try:
                        event = json.loads(line)
                        record = {k: v for k, v in event.items() if k in {"request_id", "trace_id", "span_id", "status", "code", "route"} and isinstance(v, (str, int)) and len(str(v)) < 256}
                        if record and len(self.records) < 1000:
                            self.records.append(record)
                    except (ValueError, AttributeError):
                        pass
        except OSError:
            self.log_failure = True

    def __enter__(self):
        self.cancel.check()
        self.process = subprocess.Popen([str(self.binary)], env=self.env, cwd=ROOT, start_new_session=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        self.reader = threading.Thread(target=self.read_logs, daemon=True)
        self.reader.start()
        try:
            self.cancel.check()
        except RunCancelled:
            self.__exit__(None, None, None)
            raise
        return self

    def __exit__(self, *_args):
        if self.process:
            try:
                terminate_group(self.process, 10)
            finally:
                self.reader.join(timeout=5)
                self.process.stdout.close()
            require(not self.reader.is_alive(), "gateway_log_reader_cleanup")
            require(self.cancel.signum is not None or self.process.returncode == 0, "gateway_graceful_shutdown")
        require(not self.log_failure and not any(secret in self.raw for secret in self.secrets), "gateway_log_privacy_or_bound")
        self.raw.clear()


def make_config(plan, port, environment):
    models, providers = [], []
    for entry in plan["providers"]:
        name = entry["provider"]
        protocol, url, _ = OFFICIAL[name]
        provider = {"id": name, "protocol": protocol, "base_url": url, "api_key_env": "QUOTA_LIVE_" + name.upper()}
        if name == "anthropic":
            provider["api_version"] = "2023-06-01"
            if entry.get("workspace_id"):
                provider["headers"] = {"anthropic-workspace-id": entry["workspace_id"]}
        providers.append(provider)
        caps = {"openai": ["chat", "responses"], "anthropic": ["messages"], "gemini": ["generate_content"]}[name]
        for cap in caps:
            models.append({"id": name + "-" + cap, "capabilities": [cap], "targets": [{"provider": name, "model": entry["model"]}]})
    aliases = [x["id"] for x in models]
    flags = [
        "ui", "admin_viewer", "usage_analytics", "request_logs", "durable_usage",
        "quota_management", "quota_finance", "budget_limits", "tpm_limits",
        "quota_streaming", "quota_native_protocols", "stream_usage",
        "chat_completions", "openai_responses", "anthropic_messages",
        "gemini_generate_content",
    ]
    keys = [{
        "id": "live_" + owner,
        "principal": "synthetic-live-" + owner,
        "team": "synthetic-live-" + owner,
        "kind": "virtual",
        "sha256_env": "QUOTA_LIVE_" + owner.upper() + "_HASH",
        "allowed_models": aliases,
        "scopes": ["route:models", "route:chat", "route:responses", "route:messages", "route:generate_content"],
    } for owner in ("a", "b")]
    return {
        "version": 1,
        "listen": "127.0.0.1:" + str(port),
        "logging": {"level": "info"},
        "network": {"request_timeout": "60s", "response_header_timeout": "45s"},
        "features": dict.fromkeys(flags, True),
        "storage": {
            "database_url_env": "QUOTA_LIVE_DATABASE",
            "database": {"max_connections": 4, "min_connections": 0, "tls": {"mode": "disable"}},
        },
        "admin": {
            "token_sha256_env": "QUOTA_LIVE_ADMIN_HASH",
            "viewer_token_sha256_env": "QUOTA_LIVE_VIEWER_HASH",
            "session_key_env": "QUOTA_LIVE_SESSION",
            "allow_insecure_http": True,
        },
        "keys": keys,
        "providers": providers,
        "models": models,
        "quotas": {"policies": [], "rates": []},
    }


def synthetic_png():
    def chunk(kind, body):
        return struct.pack(">I", len(body)) + kind + body + struct.pack(">I", zlib.crc32(kind + body))
    header = struct.pack(">IIBBBBB", 32, 32, 8, 0, 0, 0, 0)
    pixels = (b"\x00" + b"\xff" * 32) * 32
    image = b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", header) + chunk(b"IDAT", zlib.compress(pixels)) + chunk(b"IEND", b"")
    return base64.b64encode(image).decode("ascii")


def request_profile(provider, profile, limit, options=None, cache_text=None):
    options = options or {}
    stream = profile.endswith("_stream")
    text = "Reply with OK only."
    if provider == "openai":
        if profile.startswith("responses"):
            return "/v1/responses", {"model": "openai-responses", "input": text, "max_output_tokens": limit, "store": False, "stream": stream}
        body = {"model": "openai-chat", "messages": [{"role": "user", "content": text}], "max_completion_tokens": limit, "stream": stream}
        if stream:
            body["stream_options"] = {"include_usage": True}
            if options.get("stream_tool"):
                body.update(tools=[{"type": "function", "function": {"name": "record_marker", "description": "Record the marker OK.", "parameters": {"type": "object", "properties": {"marker": {"type": "string", "enum": ["OK"]}}, "required": ["marker"], "additionalProperties": False}, "strict": True}}], tool_choice="required", parallel_tool_calls=False)
        elif options.get("json_image"):
            body["messages"][0]["content"] = [{"type": "text", "text": text}, {"type": "image_url", "image_url": {"url": "data:image/png;base64," + synthetic_png(), "detail": "low"}}]
        return "/v1/chat/completions", body
    if provider == "anthropic":
        body = {"model": "anthropic-messages", "messages": [{"role": "user", "content": text}], "max_tokens": limit, "stream": stream}
        if profile.startswith("messages_cache"):
            require(bool(cache_text), "cache_prefix")
            body["system"] = [{"type": "text", "text": cache_text, "cache_control": {"type": "ephemeral", "ttl": "1h"}}]
        if not stream and options.get("json_image"):
            body["messages"][0]["content"] = [{"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": synthetic_png()}}, {"type": "text", "text": text}]
        return "/v1/messages", body
    action = "streamGenerateContent?alt=sse" if stream else "generateContent"
    parts = [{"text": text}]
    if not stream and options.get("json_image"):
        parts.insert(0, {"inlineData": {"mimeType": "image/png", "data": synthetic_png()}})
    return "/v1beta/models/gemini-generate_content:" + action, {"contents": [{"role": "user", "parts": parts}], "generationConfig": {"maxOutputTokens": limit}}


def recorded_inference(client, report, case, path, body, key):
    # Consume the attempt before I/O: a timeout can follow an actual billed send.
    report["inference_attempts"] = report.get("inference_attempts", 0) + 1
    report["active_case"] = {k: case[k] for k in ("provider", "model", "profile", "owner", "request_id", "trace_id")}
    return client.request(
        "POST", path, body, bearer=key,
        correlation=(case["request_id"], case["trace_id"], case["span_id"]),
        stream=case["profile"].endswith("_stream"),
    )


def response_shape(payload, expected_model, confidential=()):
    """Bounded schema/counter and geographic metadata; never content or arguments."""
    hidden = lambda value: any(secret and secret in value for secret in confidential)
    def field(name):
        return name if isinstance(name, str) and re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]{0,63}", name) and not hidden(name) else "redacted_field"
    def typed(value):
        return {"type": type(value).__name__}
    def enum(value, allowed):
        return value if isinstance(value, str) and value in allowed and not hidden(value) else typed(value)
    def usage(value, depth=0):
        if type(value) in (int, float) and math.isfinite(value):
            return value
        if isinstance(value, str):
            return enum(value, {"standard", "global", "us", "default", "5m", "1h"})
        if isinstance(value, dict) and depth < 3:
            return {field(k): usage(v, depth + 1) for k, v in list(value.items())[:32]}
        if isinstance(value, list) and depth < 3:
            return [usage(v, depth + 1) for v in value[:8]]
        return typed(value)
    if not isinstance(payload, dict):
        return typed(payload)
    result = {"top_fields": {field(k): type(v).__name__ for k, v in list(payload.items())[:32]}}
    result["top_lengths"] = {field(k): len(v) for k, v in list(payload.items())[:32] if isinstance(v, (dict, list))}
    model = payload.get("model")
    result["model"] = model if model == expected_model and isinstance(model, str) and not hidden(model) else typed(model)
    result["stop_reason"] = enum(payload.get("stop_reason"), {"end_turn", "max_tokens", "stop_sequence", "tool_use", "pause_turn", "refusal", "model_context_window_exceeded"})
    blocks = payload.get("content")
    if isinstance(blocks, list):
        result["content_blocks"] = [{"type": enum(block.get("type"), {"text", "tool_use", "thinking", "redacted_thinking", "server_tool_use", "web_search_tool_result"}), "fields": {field(k): type(v).__name__ for k, v in list(block.items())[:16]}, "lengths": {field(k): len(v) for k, v in list(block.items())[:16] if isinstance(v, (dict, list))}} if isinstance(block, dict) else typed(block) for block in blocks[:8]]
    result["usage"] = usage(payload.get("usage"))
    # The geographic enum is operational billing metadata, never model text.
    # Capture only this exact field, with a strict bound and credential guard;
    # recording it does not approve it for quota settlement.
    native_usage = payload.get("usage")
    if isinstance(native_usage, dict) and "inference_geo" in native_usage:
        geo = native_usage["inference_geo"]
        result["usage"]["inference_geo"] = geo if isinstance(geo, str) and re.fullmatch(r"[a-z_]{0,32}", geo) and not hidden(geo) else typed(geo)
    return result


def measured_cost(measurement, rate):
    cache_names = ("cache_read_tokens", "cache_write_tokens", "cache_write_1h_tokens")
    plain_input = measurement["input_tokens"] - sum(measurement.get(k, 0) for k in cache_names)
    categories = [
        (plain_input, "input_usd_per_million"),
        (measurement["output_tokens"], "output_usd_per_million"),
        (measurement.get("cache_read_tokens", 0), "cache_read_usd_per_million"),
        (measurement.get("cache_write_tokens", 0), "cache_write_usd_per_million"),
        (measurement.get("cache_write_1h_tokens", 0), "cache_write_1h_usd_per_million"),
    ]
    require(all(count >= 0 for count, _ in categories), "measurement_categories")
    return sum(Decimal(count) * Decimal(rate[field]) / 1000000 for count, field in categories if count)


def execute(args, plan, report, cancel):
    require_parent_budget(os.environ, 27)
    require(not os.environ.get("GATEWAY_GATE_RUNNER"), "paid_validation_not_gate")
    require(args.prepare_only or os.environ.get("GATEWAY_TEST_REAL_QUOTAS") == "1", "explicit_real_provider_opt_in")
    database = fixture_database(os.environ)
    required_keys = [OFFICIAL[x["provider"]][2] for x in plan["providers"]]
    require(args.prepare_only or bool(args.credentials), "explicit_external_credentials")
    keys = {k: "synthetic-prepare-only" for k in required_keys} if args.prepare_only else read_credentials(args.credentials, required_keys)
    with tempfile.TemporaryDirectory(prefix="m7gtw-quota-live-") as temporary:
        work = Path(temporary)
        work.chmod(0o700)
        binary = Path(args.binary).resolve() if args.binary else work / "gateway"
        if not args.binary:
            result = run_owned(["go", "build", "-o", str(binary), "./cmd/gateway"], env={"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "HOME": os.environ.get("HOME", "")}, timeout=120, grace=5, capture=True, cancellation=cancel, cwd=ROOT)
            require(result.returncode == 0, "production_binary_build")
        require(binary.is_file() and os.access(binary, os.X_OK), "production_binary")
        report["binary_sha256"] = hashlib.sha256(binary.read_bytes()).hexdigest()
        synthetic = {key: secrets.token_hex(32) for key in ("admin", "viewer", "a", "b")}
        environment = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "QUOTA_LIVE_DATABASE": database, "QUOTA_LIVE_SESSION": secrets.token_hex(32), "GATEWAY_DRAIN_DELAY": "0s", "GATEWAY_SHUTDOWN_TIMEOUT": "10s"}
        for name, value in synthetic.items():
            environment["QUOTA_LIVE_" + name.upper() + "_HASH"] = hashlib.sha256(value.encode()).hexdigest()
        for entry in plan["providers"]:
            name = entry["provider"]
            environment["QUOTA_LIVE_" + name.upper()] = keys[OFFICIAL[name][2]]
        with socket.socket() as reservation:
            reservation.bind(("127.0.0.1", 0))
            port = reservation.getsockname()[1]
        config = make_config(plan, port, environment)
        config_path = work / "gateway.yaml"
        config_path.write_text(json.dumps(config))
        config_path.chmod(0o600)
        environment["GATEWAY_CONFIG"] = str(config_path)
        client = Client("http://127.0.0.1:" + str(port), cancel, time.monotonic() + 300)
        expected_logs = []
        with Gateway(binary, environment, list(keys.values()) + list(synthetic.values()) + [environment["QUOTA_LIVE_SESSION"], database, urllib.parse.urlsplit(database).password], cancel) as gateway:
            startup = time.monotonic() + 60
            while True:
                cancel.check()
                require(gateway.process.poll() is None and not gateway.log_failure, "production_gateway_startup")
                try:
                    status, _, _ = client.request("GET", "/health/ready")
                    if status == 200:
                        break
                except (OSError, urllib.error.URLError):
                    pass
                require(time.monotonic() < startup, "production_gateway_readiness")
                time.sleep(0.1)
            status, headers, body = client.request("POST", "/api/v1/admin/login", {"token": synthetic["admin"]})
            require(status == 200 and isinstance(body, dict) and body.get("csrf_token"), "admin_login")
            client.cookie, client.csrf = headers.get("Set-Cookie", "").split(";", 1)[0], body["csrf_token"]
            gateway.secrets += (client.cookie.encode(), client.csrf.encode())
            catalog = client.admin("GET", "quota-policies")
            connections = {item["provider_id"]: item["connection"] for item in catalog["connections"]}
            rates = []
            for entry in plan["providers"]:
                rate = dict(entry["rates"], provider_id=entry["provider"], model=entry["model"], connection=connections[entry["provider"]], revision="live-" + entry["provider"])
                if entry.get("response_models"):
                    rate["response_models"] = entry["response_models"]
                if entry.get("reasoning"):
                    rate["reasoning"] = True
                rates.append(rate)
            client.admin("PUT", "quota-rates", {"version": catalog["version"], "base_fingerprint": catalog["base_fingerprint"], "rates": rates})
            for owner in ("a", "b"):
                catalog = client.admin("GET", "quota-policies")
                policy = {"id": "live_" + owner, "subject": "key", "subject_id": "live_" + owner, "tpm": 2000000, "budget_usd": plan.get("budget_usd", "0.25"), "budget_period": "month"}
                client.admin("PUT", "quota-policies/live_" + owner, {"version": catalog["version"], "base_fingerprint": catalog["base_fingerprint"], "policy": policy})
            report.update(prepared=True, inference_attempts=0, completed_provider_calls=0, fixture_run=os.environ["GATEWAY_TEST_RUN_ID"], cases=[])
            if not args.prepare_only:
                count = 0
                cache_text = "Quota validation prefix " + secrets.token_hex(16) + ". " + "alpha " * 12000
                for entry, rate in zip(plan["providers"], rates):
                    for profile in entry["profiles"]:
                        require(count < plan.get("max_requests", 6), "paid_call_limit")
                        count += 1
                        owner = "a" if count % 2 else "b"
                        request_id, trace_id, span_id = "quota-live-" + secrets.token_hex(12), secrets.token_hex(16), secrets.token_hex(8)
                        path, body = request_profile(entry["provider"], profile, plan.get("max_output_tokens", 64), entry, cache_text)
                        case = {"provider": entry["provider"], "model": entry["model"], "profile": profile, "owner": owner, "request_id": request_id, "trace_id": trace_id, "span_id": span_id}
                        status, response_headers, response_meta = recorded_inference(client, report, case, path, body, synthetic[owner])
                        if entry["provider"] == "anthropic":
                            report["active_case"]["response_shape"] = response_shape(response_meta, entry["model"], list(keys.values()) + list(synthetic.values()))
                        if status != 200:
                            remote = response_meta.get("error", {}) if isinstance(response_meta, dict) else {}
                            code = remote.get("code", remote.get("type", "unknown")) if isinstance(remote, dict) else "unknown"
                            known = {"invalid_api_key", "authentication_error", "invalid_request_error", "billing_error", "insufficient_quota", "rate_limit_exceeded", "model_not_found", "quota_profile_unsupported", "quota_base_mismatch", "storage_unavailable", "unsupported_translation", "permission_denied"}
                            raise CheckFailure("inference_http_" + str(status) + "_" + (code if code in known else "unknown"))
                        if profile == "chat_stream" and entry.get("stream_tool"):
                            require(response_meta.get("observed_function_call"), "streamed_function_call")
                        require(response_headers.get("X-Request-Id") == request_id, "response_request_id")
                        require(trace_id in response_headers.get("traceparent", ""), "response_traceparent")
                        finalization = time.monotonic() + 20
                        while True:
                            ledger = client.admin("GET", "quota-policies/ledger?limit=100")["items"]
                            matches = [item for item in ledger if item.get("request_id") == request_id]
                            require(len(matches) <= 1, "unique_ledger_request")
                            if matches and matches[0]["state"] not in ("reserved",):
                                break
                            require(time.monotonic() < finalization, "ledger_finalization")
                            time.sleep(0.05)
                        item = matches[0]
                        report["active_case"].update({k: item[k] for k in ("state", "reserved_usd", "actual_usd", "input_tokens", "output_tokens") if k in item})
                        report["active_case"]["reservation_id"] = item["id"]
                        require(item["trace_id"] == trace_id and item["key_id"] == "live_" + owner and item["provider_id"] == entry["provider"] and item["upstream_model"] == entry["model"] and item["budget_applied"], "ledger_attribution")
                        evidence = client.admin("GET", "quota-finance/evidence?reservation_id=" + item["id"])
                        report["active_case"]["measurement_available"] = evidence.get("measurement_available", False)
                        if evidence.get("measurement_fingerprint"):
                            report["active_case"]["measurement_fingerprint"] = evidence["measurement_fingerprint"]
                        require(item["state"] == "settled" and evidence["measurement_available"] and evidence["tokens_proven"], "terminal_quota_proof")
                        measurement = evidence["measurement"]
                        require(measurement["connection"] == rate["connection"] and measurement["input_tokens"] == item["input_tokens"] and measurement["output_tokens"] == item["output_tokens"], "immutable_measurement")
                        if profile == "messages_cache_write":
                            require(measurement.get("cache_write_1h_tokens", 0) > 0, "one_hour_cache_write_unobserved")
                        if profile == "messages_cache_read":
                            require(measurement.get("cache_read_tokens", 0) > 0, "cache_read_unobserved")
                        actual = measured_cost(measurement, rate)
                        require(actual == Decimal(item["actual_usd"]), "exact_approved_cost")
                        require(actual <= Decimal(item["reserved_usd"]) or Decimal(item.get("overrun_usd", "0")) == actual - Decimal(item["reserved_usd"]), "reservation_or_explicit_overrun")
                        expected_logs.append((request_id, trace_id))
                        report["completed_provider_calls"] += 1
                        report["cases"].append({
                            "provider": entry["provider"], "model": entry["model"], "profile": profile,
                            "request_id": request_id, "trace_id": trace_id, "owner": owner,
                            "state": item["state"], "input_tokens": item["input_tokens"],
                            "output_tokens": item["output_tokens"],
                            "cache_read_tokens": measurement.get("cache_read_tokens", 0),
                            "cache_write_tokens": measurement.get("cache_write_tokens", 0),
                            "cache_write_1h_tokens": measurement.get("cache_write_1h_tokens", 0),
                            "actual_approved_usd": item["actual_usd"], "reserved_usd": item["reserved_usd"],
                            "measurement_fingerprint": evidence["measurement_fingerprint"],
                            "approved_rate_revision": rate["revision"],
                            "image_sent": bool(entry.get("json_image") and profile in ("chat_json", "messages_json", "messages_cache_write", "messages_cache_read", "generate_json")),
                            "function_call_observed": bool(profile == "chat_stream" and entry.get("stream_tool")),
                            "provider_request_id": evidence.get("provider_request_id"),
                        })
            report.pop("active_case", None)
            require(not gateway.log_failure, "gateway_log_privacy_or_bound")
        for request_id, trace_id in expected_logs:
            require(any(record.get("request_id") == request_id and record.get("trace_id") == trace_id for record in gateway.records), "structured_log_correlation")
        report["gateway_cleanup"] = "verified_process_group_absent"


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--plan", required=True)
    parser.add_argument("--credentials", help="external credential file, required for a live run")
    parser.add_argument("--binary")
    parser.add_argument("--prepare-only", action="store_true")
    parser.add_argument("--report", required=True)
    args = parser.parse_args(argv)
    report = {"check": "quota_live", "result": "FAIL", "inference_attempts": 0}
    cancel = Cancellation()
    def requested(sig, frame):
        cancel.request(sig, frame)
        gateway = getattr(cancel, "gateway", None)
        if gateway is not None and gateway.process is not None:
            try:
                os.killpg(gateway.process.pid, signal.SIGTERM)
            except ProcessLookupError:
                pass
    handlers = {sig: signal.signal(sig, requested) for sig in (signal.SIGINT, signal.SIGTERM)}
    try:
        with open(args.plan, "rb") as source:
            raw = source.read(65537)
        require(len(raw) <= 65536, "plan_size")
        plan = validate_plan(json.loads(raw))
        report["plan_sha256"] = hashlib.sha256(raw).hexdigest()
        execute(args, plan, report, cancel)
        report["result"] = "PASS"
    except RunCancelled as error:
        report["failed_check"] = "cancelled"
        report["signal"] = error.signum
    except (CheckFailure, OSError, ValueError, KeyError, subprocess.TimeoutExpired) as error:
        report["failed_check"] = str(error) if isinstance(error, CheckFailure) else type(error).__name__
    finally:
        for sig, handler in handlers.items():
            signal.signal(sig, handler)
    try:
        with open(args.report, "x") as destination:
            os.chmod(args.report, 0o600)
            destination.write(json.dumps(report, indent=2) + "\n")
    except OSError:
        report["result"], report["failed_check"] = "FAIL", "report_write_failed"
    print(json.dumps({k: report[k] for k in ("task", "result", "inference_attempts", "completed_provider_calls", "failed_check") if k in report}))
    return 0 if report["result"] == "PASS" else 1


def _self_test():
    import sys
    from types import SimpleNamespace
    from unittest import mock
    import unittest

    live = sys.modules[__name__]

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

        def test_live_opt_in_is_rejected_from_every_gate_context(self):
            for prepare in (False, True):
                with mock.patch.dict(live.os.environ, {"GATEWAY_GATE_RUNNER": "full", "GATEWAY_TEST_REAL_QUOTAS": "1"}, clear=True):
                    with self.assertRaisesRegex(live.CheckFailure, "paid_validation_not_gate"):
                        live.execute(SimpleNamespace(prepare_only=prepare), plan(), {}, live.Cancellation())
            with mock.patch.dict(live.os.environ, {}, clear=True):
                with self.assertRaisesRegex(live.CheckFailure, "explicit_real_provider_opt_in"):
                    live.execute(SimpleNamespace(prepare_only=False), plan(), {}, live.Cancellation())

    suite = unittest.TestSuite([
        LiveBoundaries('test_explicit_known_profiles_and_bounded_spend_and_output'),
        LiveBoundaries('test_live_opt_in_is_rejected_from_every_gate_context'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    sys.exit(main())
