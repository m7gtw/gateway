#!/usr/bin/env python3
"""Exercise a disposable gateway against an operator-provided PostgreSQL proxy.

The operator provisions the database and loopback proxy. This harness creates
only synthetic application identities and sends inference only to its own HTTP
mock. Database rows intentionally survive the gateway restart; use a dedicated
validation database, not a production database. Secrets never enter the report.
"""

from __future__ import annotations

import argparse
import hashlib
import http.server
import json
import os
from pathlib import Path
import secrets
import signal
import socket
import subprocess
import tempfile
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from datetime import datetime, timezone


# These fields are the application's actual config schema, not a cloud-specific
# abstraction. TLS is disabled only between the application and loopback proxy;
# the operator owns and verifies encryption/authentication beyond that proxy.
CONFIG_TEMPLATE = """version: 1
listen: "127.0.0.1:{gateway_port}"
logging:
  level: info
features:
  ui: true
  admin_viewer: true
  console_users: true
  identity_management: true
  identity_inventory: true
  team_management: true
  usage_analytics: true
  request_logs: true
  chat_completions: true
  otlp_logs: false
  otlp_traces: false
storage:
  database_url_env: GATEWAY_VALIDATION_DATABASE_URL
  database:
    max_connections: 2
    min_connections: 0
    connect_timeout: 20s
    acquire_timeout: 20s
    startup_timeout: 20s
    migration_timeout: 180s
    tls:
      mode: disable
admin:
  token_sha256_env: VALIDATION_ADMIN_HASH
  viewer_token_sha256_env: VALIDATION_VIEWER_HASH
  session_key_env: VALIDATION_SESSION_KEY
  allow_insecure_http: true
keys:
  - id: validation-bootstrap
    principal: validation-bootstrap
    team: validation-bootstrap
    kind: service_account
    sha256_env: VALIDATION_BOOTSTRAP_HASH
    allowed_models: [validation-chat]
    scopes: ["route:models", "route:chat"]
providers:
  - id: validation-mock
    protocol: openai
    base_url: http://127.0.0.1:{mock_port}/v1
    api_key_env: VALIDATION_MOCK_KEY
models:
  - id: validation-chat
    capabilities: [chat]
    targets:
      - provider: validation-mock
        model: validation-upstream
mcp_servers: []
rate_policies: []
"""


class CheckFailure(Exception):
    """A named check failed; the exception deliberately carries no remote data."""


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *_args, **_kwargs):
        return None


def check_loopback_dsn(value: str) -> bool:
    """Prevent accidentally running this plaintext profile against a direct host."""
    try:
        parsed = urllib.parse.urlsplit(value)
        query = urllib.parse.parse_qs(parsed.query, strict_parsing=True)
        return (
            parsed.scheme in ("postgres", "postgresql")
            and parsed.hostname in ("127.0.0.1", "localhost", "::1")
            and parsed.port is not None
            and bool(parsed.path.strip("/"))
            and not parsed.fragment
            and not any(k.lower() in ("host", "hostaddr", "port", "service", "servicefile") for k in query)
        )
    except (ValueError, TypeError):
        return False


def digest_file(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as source:
        for block in iter(lambda: source.read(1024 * 1024), b""):
            digest.update(block)
    return digest.hexdigest()


class Client:
    def __init__(self, base: str):
        self.base = base
        self.opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())

    def request(self, method, path, body=None, cookie="", csrf="", bearer="", headers=None):
        request_headers = dict(headers or {})
        if cookie:
            request_headers["Cookie"] = cookie
        if csrf:
            request_headers["X-CSRF-Token"] = csrf
        if bearer:
            request_headers["Authorization"] = "Bearer " + bearer
        payload = None
        if body is not None:
            payload = json.dumps(body).encode("utf-8")
            request_headers["Content-Type"] = "application/json"
        request = urllib.request.Request(self.base + path, data=payload, method=method, headers=request_headers)
        try:
            response = self.opener.open(request, timeout=30)
        except urllib.error.HTTPError as error:
            response = error
        with response:
            raw = response.read(2 * 1024 * 1024 + 1)
            if len(raw) > 2 * 1024 * 1024:
                raise CheckFailure()
            try:
                data = json.loads(raw) if raw else None
            except (ValueError, UnicodeError):
                data = None
            return response.status, response.headers, data


class MockProvider(http.server.ThreadingHTTPServer):
    daemon_threads = True

    def __init__(self, key):
        self.key = key
        self.observations = []
        self.lock = threading.Lock()
        super().__init__(("127.0.0.1", 0), MockHandler)


class MockHandler(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_args):
        pass

    def do_POST(self):
        self.connection.settimeout(10)
        try:
            length = int(self.headers.get("Content-Length", "0"))
            if self.path != "/v1/chat/completions" or not 0 < length <= 16384:
                self.send_error(400)
                return
            data = json.loads(self.rfile.read(length))
            if self.headers.get("Authorization") != "Bearer " + self.server.key or data.get("model") != "validation-upstream":
                self.send_error(403)
                return
            # Only synthetic correlation identifiers and booleans are retained.
            with self.server.lock:
                self.server.observations.append({
                    "request_id": self.headers.get("X-Request-Id"),
                    "traceparent": self.headers.get("traceparent"),
                    "provider_credential_replaced": True,
                })
            response = json.dumps({
                "id": "validation-completion", "object": "chat.completion", "model": "validation-upstream",
                "choices": [{"index": 0, "message": {"role": "assistant", "content": "synthetic validation"}, "finish_reason": "stop"}],
                "usage": {"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5},
            }).encode("utf-8")
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(response)))
            self.end_headers()
            self.wfile.write(response)
        except (ValueError, OSError):
            self.close_connection = True


class Validation:
    def __init__(self, binary: Path, environment, work: Path, report):
        self.binary, self.environment, self.work, self.report = binary, environment, work, report
        self.process = None
        self.log = None
        self.active_check = "startup"

    def require(self, name, condition):
        self.active_check = name
        if not condition:
            raise CheckFailure()
        self.report["checks"][name] = "passed"

    def start(self, client):
        self.active_check = "gateway_readiness"
        self.log = (self.work / "gateway-private.log").open("ab", buffering=0)
        self.process = subprocess.Popen([str(self.binary)], env=self.environment, stdout=self.log, stderr=subprocess.STDOUT)
        deadline = time.monotonic() + 180
        while time.monotonic() < deadline:
            if self.process.poll() is not None:
                raise CheckFailure()
            try:
                status, _, _ = client.request("GET", "/health/ready")
                if status == 200:
                    return
            except (OSError, urllib.error.URLError):
                pass
            time.sleep(0.2)
        raise CheckFailure()

    def stop(self):
        if self.process is not None:
            if self.process.poll() is None:
                self.process.send_signal(signal.SIGTERM)
                try:
                    self.process.wait(timeout=40)
                except subprocess.TimeoutExpired:
                    self.process.kill()
                    self.process.wait(timeout=5)
            self.process = None
        if self.log is not None:
            self.log.close()
            self.log = None

    def login(self, client, token):
        self.active_check = "console_login"
        status, headers, body = client.request("POST", "/api/v1/admin/login", {"token": token})
        self.require("console_login", status == 200 and isinstance(body, dict) and bool(body.get("csrf_token")))
        cookie = headers.get("Set-Cookie", "").split(";", 1)[0]
        self.require("console_session_cookie", cookie.startswith("gateway_admin="))
        return cookie, body["csrf_token"]


def run(args, report):
    database = os.environ.get("GATEWAY_VALIDATION_DATABASE_URL", "")
    binary = Path(os.environ.get("GATEWAY_VALIDATION_BINARY", ""))
    outage_marker_value = os.environ.get("GATEWAY_VALIDATION_OUTAGE_MARKER", "")
    outage_marker = Path(outage_marker_value) if outage_marker_value else None
    if not check_loopback_dsn(database) or not binary.is_absolute() or not binary.is_file() or not os.access(binary, os.X_OK):
        report["failed_check"] = "required_binary_and_loopback_database_environment"
        return False
    if outage_marker is not None and (not outage_marker.is_absolute() or outage_marker.exists() or not outage_marker.parent.is_dir()):
        report["failed_check"] = "private_new_absolute_outage_marker_required"
        return False
    report["binary_sha256"] = digest_file(binary)
    report["profile"] = {"database": "operator_provided_postgresql_via_loopback_proxy", "tls": "disabled_only_on_loopback", "pool_max": 2, "pool_min": 0, "inference": "loopback_mock_only", "provider_cost_usd": "0"}
    with tempfile.TemporaryDirectory(prefix="gateway-managed-validation-") as temporary:
        work = Path(temporary)
        work.chmod(0o700)
        admin_token, viewer_token, bootstrap_token, mock_key = (secrets.token_hex(32) for _ in range(4))
        with socket.socket() as reservation:
            reservation.bind(("127.0.0.1", 0))
            gateway_port = reservation.getsockname()[1]
        provider = MockProvider(mock_key)
        provider_thread = threading.Thread(target=provider.serve_forever, daemon=True)
        provider_thread.start()
        config_path = work / "config.yaml"
        config_path.write_text(CONFIG_TEMPLATE.format(gateway_port=gateway_port, mock_port=provider.server_port))
        config_path.chmod(0o600)
        environment = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "GATEWAY_CONFIG": str(config_path), "GATEWAY_VALIDATION_DATABASE_URL": database,
            "VALIDATION_ADMIN_HASH": hashlib.sha256(admin_token.encode()).hexdigest(), "VALIDATION_VIEWER_HASH": hashlib.sha256(viewer_token.encode()).hexdigest(),
            "VALIDATION_BOOTSTRAP_HASH": hashlib.sha256(bootstrap_token.encode()).hexdigest(), "VALIDATION_SESSION_KEY": secrets.token_hex(32), "VALIDATION_MOCK_KEY": mock_key}
        client = Client("http://127.0.0.1:" + str(gateway_port))
        validation = Validation(binary, environment, work, report)
        try:
            validation.start(client)
            validation.require("initial_readiness", True)
            cookie, csrf = validation.login(client, admin_token)
            suffix = secrets.token_hex(8)
            status, _, team = client.request("POST", "/api/v1/admin/teams", {"name": "Synthetic managed validation " + suffix}, cookie, csrf)
            validation.require("team_created_in_database", status == 201 and isinstance(team, dict) and team.get("id", "").startswith("team_"))
            status, _, user = client.request("POST", "/api/v1/admin/users", {"name": "Synthetic viewer " + suffix, "role": "viewer"}, cookie, csrf)
            validation.require("named_user_created", status == 201 and isinstance(user, dict) and bool(user.get("secret")))
            user_id, user_token = user["user"]["id"], user["secret"]
            viewer_cookie, _ = validation.login(client, user_token)
            status, _, _ = client.request("GET", "/api/v1/admin/keys/page", cookie=viewer_cookie)
            validation.require("viewer_can_read_allowed_key_inventory", status == 200)
            status, _, _ = client.request("GET", "/api/v1/admin/users/page", cookie=viewer_cookie)
            validation.require("viewer_cannot_read_user_inventory", status == 403)
            status, headers, key = client.request("POST", "/api/v1/admin/keys", {"alias": "Synthetic managed key " + suffix, "kind": "service_account", "principal": "synthetic-managed-validation", "team": team["id"], "allowed_models": ["validation-chat"], "scopes": ["route:chat", "route:models"]}, cookie, csrf)
            validation.require("restricted_key_created_no_store", status == 201 and headers.get("Cache-Control") == "no-store" and isinstance(key, dict) and bool(key.get("secret")))
            key_id, key_token = key["key"]["id"], key["secret"]
            request_id, trace_id, span_id = "managed-validation-" + secrets.token_hex(8), secrets.token_hex(16), secrets.token_hex(8)
            traceparent = "00-" + trace_id + "-" + span_id + "-01"
            status, headers, body = client.request("POST", "/v1/chat/completions", {"model": "validation-chat", "messages": [{"role": "user", "content": "synthetic validation only"}], "max_tokens": 2}, bearer=key_token, headers={"X-Request-Id": request_id, "traceparent": traceparent})
            validation.require("mock_inference_succeeded", status == 200 and isinstance(body, dict) and body.get("usage", {}).get("total_tokens") == 5)
            validation.require("response_request_id_preserved", headers.get("X-Request-Id") == request_id)
            with provider.lock:
                observations = list(provider.observations)
            validation.require("upstream_correlation_and_provider_credential", len(observations) == 1 and observations[0]["request_id"] == request_id and observations[0]["traceparent"].split("-")[1] == trace_id and observations[0]["provider_credential_replaced"])
            validation.active_check = "persisted_correlated_request_log"
            deadline = time.monotonic() + 20
            event = None
            while time.monotonic() < deadline:
                query = urllib.parse.urlencode({"request_id": request_id, "trace_id": trace_id, "team": team["id"], "limit": 10})
                status, _, logs = client.request("GET", "/api/v1/admin/logs?" + query, cookie=cookie)
                if status == 200 and isinstance(logs, dict) and logs.get("items"):
                    event = logs["items"][0]
                    break
                time.sleep(0.2)
            validation.require("persisted_correlated_request_log", bool(event) and event.get("key_id") == key_id and event.get("trace_id") == trace_id and event.get("request_id") == request_id and event.get("status") == 200 and event.get("input_tokens") == 3 and event.get("output_tokens") == 2)
            validation.stop()
            validation.start(client)
            validation.require("restart_readiness", True)
            cookie, csrf = validation.login(client, admin_token)
            for resource, identity in (("teams", team["id"]), ("users", user_id), ("keys", key_id)):
                status, _, page = client.request("GET", "/api/v1/admin/" + resource + "/page?search=" + identity, cookie=cookie)
                validation.require(resource + "_persist_after_restart", status == 200 and isinstance(page, dict) and any(item.get("id") == identity for item in page.get("items", [])))
            viewer_cookie, _ = validation.login(client, user_token)
            status, _, _ = client.request("GET", "/api/v1/admin/config", cookie=viewer_cookie)
            validation.require("named_user_auth_persists_after_restart", status == 200)
            status, _, _ = client.request("GET", "/api/v1/admin/users/page", cookie=viewer_cookie)
            validation.require("viewer_is_still_forbidden_after_restart", status == 403)
            status, _, _ = client.request("GET", "/v1/models", bearer=key_token)
            validation.require("managed_key_auth_persists_after_restart", status == 200)
            status, _, revocation_key = client.request("POST", "/api/v1/admin/keys", {"alias": "Synthetic revocation candidate " + suffix, "kind": "virtual", "principal": "synthetic-revocation-validation", "team": team["id"], "allowed_models": ["validation-chat"], "scopes": ["route:models", "route:chat"]}, cookie, csrf)
            validation.require("separate_revocation_key_created", status == 201 and isinstance(revocation_key, dict) and bool(revocation_key.get("secret")))
            status, _, _ = client.request("GET", "/v1/models", bearer=revocation_key["secret"])
            validation.require("revocation_key_initially_active", status == 200)
            status, _, _ = client.request("POST", "/api/v1/admin/keys/" + revocation_key["key"]["id"] + "/revoke", {}, cookie, csrf)
            validation.require("managed_key_revoked", status == 204)
            status, _, _ = client.request("GET", "/v1/models", bearer=revocation_key["secret"])
            validation.require("revoked_key_denied_immediately", status == 401)
            status, _, _ = client.request("GET", "/v1/models", bearer=key_token)
            validation.require("independent_managed_key_remains_active", status == 200)
            report["outage_check"] = "skipped"
            if outage_marker is not None:
                validation.active_check = "operator_database_outage"
                descriptor = os.open(outage_marker, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
                with os.fdopen(descriptor, "w") as marker:
                    marker.write("ready\n")
                # The parent owns the dedicated proxy and may stop it now. We
                # execute no shell callback, database command or cloud API.
                deadline = time.monotonic() + 30
                status = 0
                while time.monotonic() < deadline:
                    status, _, _ = client.request("GET", "/v1/models", bearer=key_token)
                    if status == 503:
                        break
                    validation.require("outage_probe_has_expected_active_baseline", status == 200)
                    time.sleep(0.2)
                validation.require("database_outage_active_managed_auth_fails_closed", status == 503)
                status, _, _ = client.request("GET", "/api/v1/admin/keys/page", cookie=cookie)
                validation.require("database_outage_inventory_fails_closed", status == 503)
                status, _, _ = client.request("POST", "/v1/chat/completions", {"model": "validation-chat", "messages": [{"role": "user", "content": "synthetic validation only"}]}, bearer=key_token)
                validation.require("database_outage_managed_auth_fails_closed", status == 503)
                with provider.lock:
                    validation.require("database_outage_did_not_reach_provider", len(provider.observations) == 1)
                report["outage_check"] = "passed"
            report["observations"] = {"mock_requests": len(provider.observations), "input_tokens": 3, "output_tokens": 2, "request_id": request_id, "trace_id": trace_id, "gateway_restarts": 1}
            return True
        except (Exception, KeyboardInterrupt) as error:
            report["failed_check"] = validation.active_check
            report["error_type"] = type(error).__name__
            return False
        finally:
            validation.stop()
            provider.shutdown()
            provider.server_close()
            provider_thread.join(timeout=5)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", type=Path, required=True, help="Sanitized JSON evidence file; never contains connection details")
    args = parser.parse_args()
    def interrupted(_signal, _frame):
        raise KeyboardInterrupt()
    signal.signal(signal.SIGTERM, interrupted)
    report = {"schema_version": 1, "started_at": datetime.now(timezone.utc).isoformat(), "checks": {}}
    try:
        passed = run(args, report)
    except (Exception, KeyboardInterrupt) as error:
        report["failed_check"], report["error_type"] = "harness_initialization", type(error).__name__
        passed = False
    report["result"] = "passed" if passed else "failed"
    report["finished_at"] = datetime.now(timezone.utc).isoformat()
    encoded = json.dumps(report, indent=2, sort_keys=True) + "\n"
    output = args.output
    temporary_output = output.with_name(output.name + ".tmp-" + secrets.token_hex(4))
    descriptor = os.open(temporary_output, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(descriptor, "w") as destination:
        destination.write(encoded)
    os.replace(temporary_output, output)
    print(encoded, end="")
    return 0 if passed else 1


if __name__ == "__main__":
    raise SystemExit(main())
