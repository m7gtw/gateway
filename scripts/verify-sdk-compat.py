#!/usr/bin/env python3
"""Official SDKs -> real local gateway -> fake local providers; never paid calls.

Install the hashed test lock in a temporary venv first. See https://m7gtw.com/docs/reference/sdk-compatibility/.
"""

import argparse
from contextlib import ExitStack, closing, contextmanager
import hashlib
from importlib import metadata
import json
import os
from pathlib import Path
import platform
import re
import secrets
import socket
import subprocess
import sys
import tempfile
import time
from urllib.request import ProxyHandler, build_opener

sys.dont_write_bytecode = True

from sdk_compat_fixtures import IMAGE, INPUT, MODELS, OUTPUT, fake_provider, headers, require, trace_id

ROOT = Path(__file__).resolve().parents[1]
LOCK = ROOT / "scripts/sdk-compat-requirements.lock"
VERSIONS = {"openai": "3.37.0", "anthropic": "2.3.0", "google-genai": "2.33.0"}
FAMILIES = ("openai", "anthropic", "gemini")


def check_dependencies():
    require(sys.version_info >= (3, 11), "SDK harness requires Python >=3.11")
    for name, version in re.findall(r"^([\w.-]+)==([^\s]+)", LOCK.read_text(), re.M):
        try:
            actual = metadata.version(name)
        except metadata.PackageNotFoundError:
            raise RuntimeError("Missing pinned test dependency: " + name) from None
        require(actual == version, "Pinned test dependency mismatch: " + name)
    for name, version in VERSIONS.items():
        require(metadata.version(name) == version, "SDK profile and lock disagree")


def loopback_guard():
    """A process audit hook rejects DNS/connect outside explicit IPv4 loopback."""
    def guard(event, args):
        if event == "socket.getaddrinfo":
            require(args[0] == "127.0.0.1", "SDK attempted non-loopback DNS")
        elif event in ("socket.connect", "socket.bind"):
            address = args[1]
            require(isinstance(address, tuple) and address[0] == "127.0.0.1", "SDK attempted non-loopback socket")
    sys.addaudithook(guard)
    try:
        socket.create_connection(("api.openai.com", 443), timeout=0.1)
    except AssertionError:
        pass
    else:
        raise AssertionError("Loopback guard inverse failed")


# Read before the environment is cleared: only the gateway child gets it.
DATABASE_URL = ""


def isolated_environment():
    # SDKs must not discover real credentials, profiles, proxies or exporters.
    global DATABASE_URL
    DATABASE_URL = os.environ.get("GATEWAY_TEST_DATABASE_URL", "")
    keep = {name: os.environ[name] for name in ("PATH", "GOCACHE", "GOPATH", "HOME", "SYSTEMROOT", "TMPDIR") if name in os.environ}
    os.environ.clear()
    os.environ.update(keep)
    os.environ.update({"NO_PROXY": "127.0.0.1", "ANTHROPIC_OPEN_TELEMETRY": "false", "OTEL_SDK_DISABLED": "true"})
    return keep


def available_address():
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        return "127.0.0.1:" + str(listener.getsockname()[1])


def configuration(address, providers, enabled):
    features = {name: enabled for name in ("chat_completions", "openai_responses", "embeddings", "moderations", "anthropic_messages", "gemini_generate_content", "stream_usage")}
    return {
        "version": 1, "listen": address, "features": features,
        "keys": [{"id": "sdk-fixture", "principal": "sdk-fixture", "kind": "service_account", "team": "synthetic", "sha256_env": "SDK_CLIENT_SHA256", "allowed_models": ["sdk-openai", "sdk-anthropic", "sdk-gemini"], "scopes": ["route:chat", "route:responses", "route:embeddings", "route:moderations", "route:messages", "route:generate_content"]}, {"id": "sdk-scope-limited", "principal": "sdk-scope-limited", "kind": "service_account", "team": "synthetic", "sha256_env": "SDK_LIMITED_SHA256", "allowed_models": ["sdk-openai", "sdk-anthropic", "sdk-gemini"], "scopes": ["route:models"]}],
        "providers": [{"id": family, "protocol": "openai" if family == "openai" else family, "base_url": providers[family] + ("/v1beta" if family == "gemini" else "/v1"), "api_key_env": "SDK_PROVIDER_" + family.upper(), **({"api_version": "2023-06-01"} if family == "anthropic" else {})} for family in FAMILIES],
        "models": [{"id": "sdk-" + family, "capabilities": {"openai": ["chat", "responses", "embeddings", "moderations"], "anthropic": ["messages"], "gemini": ["generate_content"]}[family], "targets": [{"provider": family, "model": MODELS[family]}]} for family in FAMILIES],
    }


@contextmanager
def gateway(binary, temporary, provider_urls, credentials, enabled, expected_cases):
    address = available_address()
    config_path = temporary / ("enabled.json" if enabled else "disabled.json")
    config_path.write_text(json.dumps(configuration(address, provider_urls, enabled)))
    config_path.chmod(0o600)
    client_key = "sdk-client-" + secrets.token_hex(24)
    limited_key = "sdk-limited-" + secrets.token_hex(24)
    environment = {"SDK_LIMITED_SHA256": hashlib.sha256(limited_key.encode()).hexdigest(), "PATH": os.environ.get("PATH", ""), "GATEWAY_CONFIG": str(config_path), "SDK_CLIENT_SHA256": hashlib.sha256(client_key.encode()).hexdigest(), "GATEWAY_DRAIN_DELAY": "0s", "GATEWAY_SHUTDOWN_TIMEOUT": "2s", "GATEWAY_HTTP_READ_TIMEOUT": "5s"}
    environment.update({"SDK_PROVIDER_" + family.upper(): value for family, value in credentials.items()})
    # PostgreSQL is mandatory; the gate's owned fixture provides it.
    require(DATABASE_URL != "", "SDK compatibility needs the owned test PostgreSQL (GATEWAY_TEST_DATABASE_URL)")
    environment["GATEWAY_DATABASE_URL"] = DATABASE_URL
    log_path = temporary / ("enabled.log" if enabled else "disabled.log")
    with log_path.open("wb") as output:
        process = subprocess.Popen([str(binary)], cwd=ROOT, env=environment, stdout=output, stderr=output)
        try:
            opener, ready_by = build_opener(ProxyHandler({})), time.monotonic() + 10
            while True:
                require(process.poll() is None, "Synthetic gateway failed startup; inspect configuration contract")
                try:
                    with opener.open("http://" + address + "/health/ready", timeout=0.2) as response:
                        if response.status == 200:
                            break
                except OSError:
                    pass
                require(time.monotonic() < ready_by, "Synthetic gateway readiness timeout")
                time.sleep(0.02)
            yield "http://" + address, client_key, limited_key
        finally:
            was_running = process.poll() is None
            if was_running:
                process.terminate()
                try:
                    process.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait(timeout=2)
                    raise AssertionError("Synthetic gateway failed bounded shutdown") from None
            require(was_running and process.returncode == 0, "Gateway exited unexpectedly or failed clean shutdown")
    log = log_path.read_text()
    require(len(log) <= 1024 * 1024, "Synthetic logs exceeded fixture budget")
    require(all(secret not in log for secret in [client_key, limited_key, *credentials.values(), INPUT, OUTPUT, IMAGE, DATABASE_URL]), "Gateway logs exposed synthetic payload or credential")
    seen = set()
    for line in log.splitlines():
        record = json.loads(line)
        case = record.get("request_id", "")
        if record.get("msg") == "request" and case.startswith("sdk-"):
            require(record.get("correlation_id") == case and record.get("trace_id") == trace_id(case), "SDK request could not be correlated in gateway logs")
            seen.add(case)
    require(seen == set(expected_cases), "Gateway logs did not correlate every SDK request")


def client_for(stack, family, base, key, case, responses):
    import httpx
    import httpx2
    import openai
    import anthropic
    from google import genai
    from google.genai import types

    def observe(response):
        responses.append((case, response.status_code, response.headers.get("x-request-id")))
    options = dict(timeout=5, trust_env=False, event_hooks={"response": [observe]})
    if family == "openai":
        transport = stack.enter_context(httpx2.Client(**options))
        return stack.enter_context(openai.OpenAI(api_key=key, base_url=base + "/v1", max_retries=0, timeout=5, default_headers=headers(case), http_client=transport))
    if family == "anthropic":
        transport = stack.enter_context(httpx2.Client(**options))
        return stack.enter_context(anthropic.Anthropic(auth_token=key, base_url=base, max_retries=0, timeout=5, default_headers=headers(case), http_client=transport, open_telemetry=False))
    transport = stack.enter_context(httpx.Client(**options))
    options = types.HttpOptions(base_url=base, api_version="v1beta", headers={**headers(case), "Authorization": "Bearer " + key}, timeout=5000, retry_options=types.HttpRetryOptions(attempts=1), httpx_client=transport)
    return stack.enter_context(genai.Client(api_key="sdk-unused-placeholder", http_options=options))


def send(client, family, flow, model=None):
    model = model or "sdk-" + family
    if family == "openai":
        if flow == "responses":
            result = client.responses.create(model=model, input=INPUT, store=False)
            require(result.output_text == OUTPUT and result.usage.total_tokens == 3, "Responses parsing changed")
        elif flow == "responses-stream":
            with client.responses.create(model=model, input=INPUT, store=False, stream=True) as stream:
                events = list(stream)
            text = "".join(event.delta for event in events if event.type == "response.output_text.delta")
            completed = [event.response for event in events if event.type == "response.completed"]
            require(text == OUTPUT and len(completed) == 1 and completed[0].status == "completed" and completed[0].output_text == OUTPUT, "Responses SSE text/terminal changed")
            require(completed[0].usage.input_tokens == 1 and completed[0].usage.output_tokens == 2 and completed[0].usage.total_tokens == 3, "Responses SSE final usage changed")
        elif flow == "embeddings":
            result = client.embeddings.create(model=model, input=INPUT, encoding_format="float")
            require(result.data[0].embedding == [0.25, 0.75], "Embeddings parsing changed")
        elif flow == "moderations":
            result = client.moderations.create(model=model, input=[{"type": "text", "text": INPUT}, {"type": "image_url", "image_url": {"url": IMAGE}}])
            moderation = result.results[0]
            require(result.id == "modr-synthetic" and result.model == MODELS["openai"] and len(result.results) == 1, "Moderation envelope changed")
            require(moderation.flagged is False and moderation.categories.violence is False and moderation.categories.illicit is None, "Moderation categories changed")
            require(moderation.category_scores.violence == 0.25 and moderation.category_applied_input_types.violence == ["text", "image"], "Moderation scores/applied input types changed")
        elif flow == "stream":
            with client.chat.completions.create(model=model, messages=[{"role": "user", "content": INPUT}], stream=True, stream_options={"include_usage": True}) as stream:
                chunks = list(stream)
            text = "".join(chunk.choices[0].delta.content or "" for chunk in chunks if chunk.choices)
            require(text == OUTPUT and chunks[-1].usage.total_tokens == 3, "Chat SSE parsing/final usage changed")
        else:
            result = client.chat.completions.create(model=model, messages=[{"role": "user", "content": INPUT}])
            require(result.choices[0].message.content == OUTPUT and result.usage.total_tokens == 3, "Chat parsing changed")
    elif family == "anthropic":
        params = dict(model=model, max_tokens=16, messages=[{"role": "user", "content": INPUT}])
        if flow == "stream":
            with client.messages.stream(**params) as stream:
                text = "".join(stream.text_stream)
                result = stream.get_final_message()
            require(text == OUTPUT and result.usage.output_tokens == 2, "Messages SSE parsing/final usage changed")
        else:
            result = client.messages.create(**params)
            require(result.content[0].text == OUTPUT and result.usage.input_tokens == 1, "Messages parsing changed")
    else:
        if flow == "generate-stream":
            with closing(client.models.generate_content_stream(model=model, contents=INPUT)) as stream:
                chunks = list(stream)
            require("".join(chunk.text or "" for chunk in chunks) == OUTPUT and chunks[-1].candidates[0].finish_reason == "STOP", "Gemini SSE text/terminal changed")
            usage = chunks[-1].usage_metadata
            require(usage.prompt_token_count == 1 and usage.candidates_token_count == 2 and usage.total_token_count == 3, "Gemini SSE final usage changed")
        else:
            result = client.models.generate_content(model=model, contents=INPUT)
            require(result.text == OUTPUT and result.usage_metadata.total_token_count == 3, "Gemini parsing changed")


def expect_failure(action, status):
    try:
        action()
    except Exception as error:
        require(getattr(error, "status_code", getattr(error, "code", None)) == status, "SDK returned unexpected error type/status: " + type(error).__name__)
    else:
        raise AssertionError("SDK accepted a denied request")


def run(binary, temporary):
    with ExitStack() as stack:
        credentials = {family: "sdk-provider-" + secrets.token_hex(24) for family in FAMILIES}
        providers, states, responses, cases = {}, {}, [], []
        for family in FAMILIES:
            providers[family], states[family] = stack.enter_context(fake_provider(family, credentials[family]))
        for enabled in (True, False):
            expected_cases = []
            with gateway(binary, temporary, providers, credentials, enabled, expected_cases) as (base, key, limited_key):
                for family in FAMILIES:
                    flows = ("chat", "stream", "responses", "responses-stream", "embeddings", "moderations") if family == "openai" else ("message", "stream") if family == "anthropic" else ("generate", "generate-stream")
                    disabled_flows = (flows[0], "responses-stream", "moderations") if family == "openai" else flows if family == "gemini" else flows[:1]
                    for flow in (flows if enabled else disabled_flows):
                        case = "sdk-" + family + "-" + flow + ("" if enabled else "-flag-off")
                        with ExitStack() as clients:
                            client = client_for(clients, family, base, key, case, responses)
                            if enabled:
                                send(client, family, flow)
                            else:
                                expect_failure(lambda: send(client, family, flow), 404)
                        require(states[family].count(case) == (1 if enabled else 0), "Unexpected provider send count for " + case)
                        cases.append(case)
                        expected_cases.append(case)
                    if enabled:
                        for suffix, credential, model, status, count in (("bad-key", "sdk-invalid-key", None, 401, 0), ("model-denied", key, "sdk-forbidden-model", 403, 0), ("scope-denied", limited_key, None, 403, 0), ("rate-limit", key, None, 429, 1)):
                            case = "sdk-" + family + "-" + suffix
                            with ExitStack() as clients:
                                client = client_for(clients, family, base, credential, case, responses)
                                expect_failure(lambda: send(client, family, flows[0], model), status)
                            require(states[family].count(case) == count, "SDK retried or bypassed denial: " + case)
                            cases.append(case)
                            expected_cases.append(case)
        for state in states.values():
            state.check()
        require(len(responses) == len(cases), "SDK retried internally or failed before HTTP")
        require(all(case == request_id for case, _, request_id in responses), "Response request ID lost in SDK transport")
        print(json.dumps({"result": "PASS", "sdk_versions": VERSIONS, "python": platform.python_version(), "platform": platform.system() + "/" + platform.machine(), "cases": len(cases), "provider_requests": {family: state.count() for family, state in states.items()}, "network": "loopback-only", "providers": "synthetic"}, sort_keys=True))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, help="Existing gateway binary; otherwise build a temporary binary with GOPROXY=off")
    args = parser.parse_args()
    check_dependencies()
    environment = isolated_environment()
    loopback_guard()
    with tempfile.TemporaryDirectory(prefix="gateway-sdk-") as directory:
        temporary = Path(directory)
        binary = args.binary.resolve() if args.binary else temporary / "gateway"
        if not args.binary:
            result = subprocess.run(["go", "build", "-o", str(binary), "./cmd/gateway"], cwd=ROOT, env={**environment, "GOPROXY": "off", "GOSUMDB": "off", "GOTOOLCHAIN": "local", "CGO_ENABLED": "0"}, capture_output=True, timeout=120)
            require(result.returncode == 0, "Temporary gateway build failed (dependencies must already be cached)")
        run(binary, temporary)


def _self_test():
    import os
    from pathlib import Path
    import subprocess
    import sys
    import tempfile
    import unittest
    from unittest.mock import patch
    from urllib.request import ProxyHandler, build_opener

    module = sys.modules[__name__]

    class SDKHarnessControls(unittest.TestCase):

        def test_nonzero_gateway_exit_after_ready_cannot_certify(self):
            # A real local process serves readiness, then exits7 on a controlled action.
            # Wait for that actual exit before leaving the helper; no timing inference.
            with tempfile.TemporaryDirectory() as directory:
                work = Path(directory)
                binary = work / "synthetic-gateway"
                binary.write_text(f"#!{sys.executable}\n" + '''
import json,os
from http.server import BaseHTTPRequestHandler,HTTPServer
cfg=json.load(open(os.environ['GATEWAY_CONFIG']))
host,port=cfg['listen'].split(':')
class Handler(BaseHTTPRequestHandler):
 def log_message(self,*args): pass
 def do_GET(self):
  self.send_response(200);self.end_headers();self.wfile.write(b'ok');self.wfile.flush()
  if self.path=='/exit': os._exit(7)
HTTPServer((host,int(port)),Handler).serve_forever()
''')
                binary.chmod(0o755)
                processes = []
                original = subprocess.Popen

                def start(*args, **kwargs):
                    process = original(*args, **kwargs)
                    processes.append(process)
                    return process

                urls = {family: "http://127.0.0.1:9" for family in module.FAMILIES}
                credentials = {family: "synthetic" for family in module.FAMILIES}
                with patch.object(module, "DATABASE_URL", "postgres://synthetic"), patch.object(module.subprocess, "Popen", start):
                    with self.assertRaisesRegex(AssertionError, "exited unexpectedly"):
                        with module.gateway(binary, work, urls, credentials, True, [] ) as (base, *_):
                            with build_opener(ProxyHandler({})).open(base + "/exit", timeout=2) as response:
                                self.assertEqual(response.read(), b"ok")
                            self.assertEqual(processes[0].wait(timeout=5), 7)
                self.assertTrue(all(process.poll() is not None for process in processes))

        def test_sdk_environment_discards_owner_credentials_and_config(self):
            with patch.dict(os.environ, {"GATEWAY_TEST_DATABASE_URL": "postgres://fixture", "OPENAI_API_KEY": "PRIVATE", "GATEWAY_CONFIG": "PRIVATE", "HTTPS_PROXY": "PRIVATE"}, clear=True), patch.object(module, "DATABASE_URL", ""):
                module.isolated_environment()
                self.assertFalse(any("PRIVATE" in value for value in os.environ.values()))
                self.assertEqual(module.DATABASE_URL, "postgres://fixture")

    suite = unittest.TestSuite([
        SDKHarnessControls('test_nonzero_gateway_exit_after_ready_cannot_certify'),
        SDKHarnessControls('test_sdk_environment_discards_owner_credentials_and_config'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    try:
        main()
    except (AssertionError, RuntimeError, OSError, subprocess.SubprocessError) as error:
        print("SDK compatibility FAIL: " + str(error), file=sys.stderr)
        sys.exit(1)
    except Exception as error:
        print("SDK compatibility FAIL: unexpected " + type(error).__name__ + " status=" + str(getattr(error,"status_code",getattr(error,"code",None))),file=sys.stderr)
        sys.exit(1)
