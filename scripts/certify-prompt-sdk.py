#!/usr/bin/env python3
"""Installed/server-side prompt client against real owned gateway/PostgreSQL.

Provider inference is never called. Run through with-test-services.py. Reports
contain only result/profile/check names, never prompts, credentials or bodies.
"""
from __future__ import annotations

import argparse
import importlib.util
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
from types import SimpleNamespace

ROOT = Path(__file__).resolve().parents[1]
SPEC = importlib.util.spec_from_file_location("owned_artifact", Path(__file__).with_name("certify-npx.py"))
owned = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(owned)
require = owned.require


def expect_prompt_error(action, status):
    from m7gtw_prompts import PromptError
    try:
        action()
    except PromptError as error:
        require(error.status == status, "prompt client returned unexpected denial status")
    else:
        raise owned.CertificationError("prompt client accepted denied operation")


class DriverClient:
    """The TypeScript or Go client behind a line-delimited driver
    process, with the Python client's method names. Keys go over stdin."""

    def __init__(self, process, base, key):
        self._process, self._base, self._key = process, base, key

    def _call(self, op, prompt_id, revision=None, variables=None, request_id=None, traceparent=None):
        from m7gtw_prompts import PromptError
        request = {"base": self._base, "key": self._key, "op": op, "id": prompt_id, "revision": revision or 0, "variables": variables, "request_id": request_id or "", "traceparent": traceparent or ""}
        self._process.stdin.write(json.dumps(request) + "\n")
        self._process.stdin.flush()
        line = self._process.stdout.readline()
        require(line, "client driver stopped")
        answer = json.loads(line)
        if not answer["ok"]:
            if answer["kind"] == "prompt":
                raise PromptError(answer["status"], answer["code"])
            raise owned.CertificationError("client driver refused the call: " + answer["kind"])
        value = answer["value"]
        result = SimpleNamespace(id=value["id"], revision=value["revision"], content_hash=value["content_hash"], messages=[SimpleNamespace(**m) for m in value["messages"]])
        if "schema_profile" in value:
            result.schema_profile = value["schema_profile"]
        if "variables" in value:
            result.variables = value["variables"]
        return result

    def get(self, prompt_id, *, revision=None, request_id=None, traceparent=None):
        return self._call("get", prompt_id, revision, None, request_id, traceparent)

    def render(self, prompt_id, variables, *, revision=None, request_id=None, traceparent=None):
        return self._call("render", prompt_id, revision, variables, request_id, traceparent)

    def render_json(self, prompt_id, variables, *, revision=None, request_id=None, traceparent=None):
        return self._call("render_json", prompt_id, revision, variables, request_id, traceparent)


def driver_processes(typescript_client, go_driver):
    drivers = []
    if typescript_client is not None:
        require(typescript_client.is_absolute() and (typescript_client / "test/driver.mjs").is_file(), "explicit TypeScript client directory required")
        drivers.append(("typescript", ["node", str(typescript_client / "test/driver.mjs")]))
    if go_driver is not None:
        require(go_driver.is_absolute() and go_driver.is_file(), "absolute built Go client driver required")
        drivers.append(("go", [str(go_driver)]))
    # No ambient proxy for the drivers either.
    env = {key: value for key, value in os.environ.items() if "proxy" not in key.lower()}
    return [(name, subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True, env=env)) for name, command in drivers]


def client_parity(name, factory, keys, checks, expected):
    """The same published-only contract through another language's client."""
    alpha, beta, limited = (factory(key) for key in keys)
    trace = "00-" + "c" * 32 + "-" + "d" * 16 + "-01"
    got = alpha.get("sdk-alpha", revision=2, request_id="prompt-sdk-" + name, traceparent=trace)
    require(got.revision == 2 and got.content_hash == expected["hash"] and got.messages[0].content == expected["template"] and got.schema_profile == "flat_strings_v1", name + " client changed the published identity")
    rendered = alpha.render("sdk-alpha", {"input": expected["runtime"]}, revision=2)
    require(rendered.messages[0].content == expected["rendered"] and rendered.content_hash == got.content_hash, name + " client changed literal rendering")
    expect_prompt_error(lambda: alpha.get("sdk-alpha", revision=1), 409)
    expect_prompt_error(lambda: beta.get("sdk-alpha"), 404)
    expect_prompt_error(lambda: limited.get("sdk-alpha"), 403)
    expect_prompt_error(lambda: factory("invalid-synthetic-key").get("sdk-alpha"), 401)
    expect_prompt_error(lambda: alpha.render("sdk-alpha", {}), 422)
    typed = beta.get("sdk-typed", revision=1)
    require(typed.schema_profile == "json_schema_v1" and not hasattr(typed, "variables"), name + " client coerced the typed profile")
    structured = beta.render_json("sdk-typed", {"count": 3, "options": {"ready": True}, "optional": None, "text": "{{literal}} λ"}, revision=1)
    require(structured.messages[0].content == '3|{"ready":true}|null|{{literal}} λ', name + " client changed typed rendering")
    expect_prompt_error(lambda: beta.render_json("sdk-typed", {"count": "wrong", "options": {"ready": True}, "text": "x"}), 422)
    wire = beta.render("sdk-wire-boundary", {"input": "<" * 2048}, revision=1)
    require(wire.messages[0].content == "<" * (32 * 1024), name + " client changed the escaped render boundary")
    checks.append(name + "_client_published_typed_denial_and_boundary_parity")


def profile_config(address):
    result = owned.configuration(address)
    result["features"].update({name: True for name in (
        "prompt_registry", "prompt_management", "prompt_render", "prompt_api", "prompt_api_render", "prompt_json_schema", "key_deletion", "team_deletion")})
    return result


def certify(binary, client_path, typescript_client=None, go_driver=None):
    database = owned.owned_database(os.environ)
    require(os.name == "posix", "this runtime profile requires a POSIX host")
    require(binary.is_absolute() and binary.is_file(), "absolute built gateway binary required")
    require(client_path.is_absolute() and (client_path / "m7gtw_prompts/__init__.py").is_file(), "explicit client package directory required")
    sys.path.insert(0, str(client_path))
    from m7gtw_prompts import PromptClient, __version__
    checks, secrets = [], []
    with tempfile.TemporaryDirectory(prefix="m7gtw-prompt-sdk-") as directory:
        work = Path(directory)
        env, admin, bootstrap = owned.child_environment(work, database)
        secrets += [admin, bootstrap]
        address = owned.free_address()
        base = "http://" + address
        config = profile_config(address)
        path = work / "gateway.json"
        path.write_text(json.dumps(config))
        path.chmod(0o600)
        env["GATEWAY_CONFIG"] = str(path)
        state = {}
        with owned.running(binary, work, env, base, 1, secrets):
            status, headers, raw = owned.request(base, "/api/v1/admin/login", method="POST", payload={"token": admin})
            cookie = headers.get("Set-Cookie", "").split(";", 1)[0]
            csrf = json.loads(raw).get("csrf_token", "")
            require(status == 200 and cookie and csrf, "synthetic admin login failed")
            def admin_call(method, route, payload=None, expected=200):
                status, _, raw = owned.request(base, "/api/v1/admin" + route, method=method, payload=payload, cookie=cookie, csrf=csrf)
                require(status == expected, "synthetic prompt setup/mutation failed")
                return json.loads(raw) if raw else {}
            teams = [admin_call("POST", "/teams", {"name": "Prompt SDK " + suffix}, 201)["id"] for suffix in ("Alpha", "Beta")]
            def issue(team, scopes):
                record = admin_call("POST", "/keys", {"alias": "Prompt SDK fixture", "kind": "service_account", "principal": "prompt-sdk", "team": team, "allowed_models": ["npx-model"], "scopes": scopes}, 201)
                secrets.append(record["secret"])
                issued.append(record["secret"])
                return record["key"]["id"], PromptClient(base, record["secret"])
            issued = []
            key_a, alpha = issue(teams[0], ["prompts:read", "prompts:render"])
            _, beta = issue(teams[1], ["prompts:read", "prompts:render"])
            _, limited = issue(teams[0], ["route:models"])
            def prompt(identity, team, text):
                return {"id": identity, "team": team, "name": "SDK fixture", "schema_profile": "flat_strings_v1", "messages": [{"role": "user", "content": text}], "variables": {"input": {"required": True, "min_length": 1, "max_length": 8192}}}
            template = "PRIVATE_TEMPLATE: {{input}}"
            runtime = "PRIVATE_VARIABLE: {{other}} λ"
            secrets += [template, runtime, "PRIVATE_TEMPLATE:", "PRIVATE_VARIABLE:", "PRIVATE_NEW_TEMPLATE:"]
            definition = prompt("sdk-alpha", teams[0], template)
            state = admin_call("PUT", "/prompts/sdk-alpha", {"version": 0, "expected_base_fingerprint": "", "prompt": definition})
            expect_prompt_error(lambda: alpha.get("sdk-alpha"), 404)
            admin_call("POST", "/prompts/sdk-alpha/publish", {"version": state["version"], "revision": 1, "expected_base_fingerprint": ""})
            request_id = "prompt-sdk-read"
            trace = "00-" + "a" * 32 + "-" + "b" * 16 + "-01"
            first = alpha.get("sdk-alpha", revision=1, request_id=request_id, traceparent=trace)
            require(first.messages[0].content == template and first.revision == 1, "published template identity changed")
            rendered = alpha.render("sdk-alpha", {"input": runtime}, revision=1, request_id="prompt-sdk-render", traceparent=trace)
            require(rendered.messages[0].content == "PRIVATE_TEMPLATE: " + runtime and rendered.content_hash == first.content_hash, "rendering changed literal input or revision identity")
            expect_prompt_error(lambda: beta.get("sdk-alpha"), 404)
            expect_prompt_error(lambda: beta.render("sdk-alpha", {"input": "synthetic"}), 404)
            expect_prompt_error(lambda: limited.get("sdk-alpha"), 403)
            expect_prompt_error(lambda: limited.render("sdk-alpha", {"input": "synthetic"}), 403)
            expect_prompt_error(lambda: PromptClient(base, "invalid-synthetic-key").get("sdk-alpha"), 401)
            expect_prompt_error(lambda: alpha.render("sdk-alpha", {}), 422)
            checks += ["managed_keys_and_two_team_isolation", "published_only_read_render_identity", "literal_variable_rendering", "invalid_key_and_scope_denial", "required_variable_refusal"]
            # Save a draft while the published revision remains1; then publish2.
            definition["messages"][0]["content"] = "PRIVATE_NEW_TEMPLATE: {{input}}"
            secrets.append(definition["messages"][0]["content"])
            state = admin_call("PUT", "/prompts/sdk-alpha", {"version": 2, "expected_base_fingerprint": "", "prompt": definition})
            require(alpha.get("sdk-alpha", revision=1).content_hash == first.content_hash, "draft escaped publication")
            admin_call("POST", "/prompts/sdk-alpha/publish", {"version": state["version"], "revision": 2, "expected_base_fingerprint": ""})
            expect_prompt_error(lambda: alpha.get("sdk-alpha", revision=1), 409)
            expect_prompt_error(lambda: alpha.render("sdk-alpha", {"input": "synthetic"}, revision=1), 409)
            require(alpha.get("sdk-alpha", revision=2).content_hash != first.content_hash, "new immutable revision/hash missing")
            checks.append("current_revision_assertion_and_no_draft_fallback")
            # Beta retains an independent publication for flag inverses/restarts.
            state = admin_call("PUT", "/prompts/sdk-beta", {"version": 0, "expected_base_fingerprint": "", "prompt": prompt("sdk-beta", teams[1], template)})
            admin_call("POST", "/prompts/sdk-beta/publish", {"version": state["version"], "revision": 1, "expected_base_fingerprint": ""})
            require(beta.get("sdk-beta").revision == 1, "second owner publication missing")
            wire_prompt = prompt("sdk-wire-boundary", teams[1], "{{input}}" * 16)
            state = admin_call("PUT", "/prompts/sdk-wire-boundary", {"version": 0, "expected_base_fingerprint": "", "prompt": wire_prompt})
            admin_call("POST", "/prompts/sdk-wire-boundary/publish", {"version": state["version"], "revision": 1, "expected_base_fingerprint": ""})
            plain_render = beta.render("sdk-wire-boundary", {"input": "a" * 8192}, revision=1)
            require(plain_render.messages[0].content == "a" * (128 * 1024), "SDK changed valid maximum decoded render")
            wire_render = beta.render("sdk-wire-boundary", {"input": "<" * 2048}, revision=1)
            require(wire_render.messages[0].content == "<" * (32 * 1024), "SDK changed valid Go-escaped render")
            expect_prompt_error(lambda: beta.render("sdk-wire-boundary", {"input": "<" * 8192}, revision=1), 422)
            checks.append("decoded_render_boundary_and_encoded_json_boundary")
            typed = {"id": "sdk-typed", "team": teams[1], "name": "Typed SDK fixture", "disabled": False,
                     "schema_profile": "json_schema_v1", "messages": [{"role": "user", "content": "{{count}}|{{options}}|{{optional}}|{{text}}"}],
                     "input_schema": {"type": "object", "properties": {"count": {"type": "integer", "minimum": 0}, "options": {"type": "object", "properties": {"ready": {"type": "boolean"}}, "required": ["ready"], "additionalProperties": False}, "optional": {"type": ["string", "null"]}, "text": {"type": "string"}}, "required": ["count", "options", "text"], "additionalProperties": False}}
            typed_state = admin_call("PUT", "/prompts/sdk-typed", {"version": 0, "expected_base_fingerprint": "", "prompt": typed})
            admin_call("POST", "/prompts/sdk-typed/publish", {"version": typed_state["version"], "revision": 1, "expected_base_fingerprint": ""})
            published = beta.get("sdk-typed", revision=1)
            require(published.schema_profile == "json_schema_v1" and not hasattr(published, "variables"), "typed DTO profile was coerced")
            rendered = beta.render_json("sdk-typed", {"count": 3, "options": {"ready": True}, "optional": None, "text": "{{literal}} λ"}, revision=1)
            require(rendered.messages[0].content == '3|{"ready":true}|null|{{literal}} λ', "typed renderer changed JSON, null or one-pass literal insertion")
            require(beta.render_json("sdk-typed", {"count": 0, "options": {"ready": False}, "text": "x"}).messages[0].content == '0|{"ready":false}||x', "missing optional value was not empty")
            expect_prompt_error(lambda: beta.render_json("sdk-typed", {"count": "wrong", "options": {"ready": True}, "text": "x"}), 422)
            expect_prompt_error(lambda: alpha.get("sdk-typed"), 404)
            # A new draft with a different profile must never select public render semantics.
            draft = prompt("sdk-typed", teams[1], "{{input}}")
            admin_call("PUT", "/prompts/sdk-typed", {"version": 2, "expected_base_fingerprint": "", "prompt": draft})
            require(beta.get("sdk-typed").schema_profile == "json_schema_v1", "draft profile replaced publication")
            require(beta.render_json("sdk-typed", {"count": 1, "options": {"ready": True}, "text": "x"}).messages[0].content == '1|{"ready":true}||x', "render selected unpublished schema")
            checks += ["typed_published_record_and_structured_render", "typed_schema_refusal_and_foreign_isolation", "published_profile_independent_of_draft"]
            # The TypeScript and Go clients against the same gateway.
            expected = {"hash": alpha.get("sdk-alpha", revision=2).content_hash, "template": definition["messages"][0]["content"], "runtime": runtime, "rendered": "PRIVATE_NEW_TEMPLATE: " + runtime}
            processes = driver_processes(typescript_client, go_driver)
            try:
                for name, process in processes:
                    client_parity(name, lambda key, process=process: DriverClient(process, base, key), issued, checks, expected)
            finally:
                for _, process in processes:
                    process.stdin.close()
                    try:
                        process.wait(timeout=10)
                    except subprocess.TimeoutExpired:
                        process.kill()
                        process.wait()
            admin_call("DELETE", "/teams/" + teams[0], expected=204)
            expect_prompt_error(lambda: alpha.get("sdk-alpha"), 401)
            expect_prompt_error(lambda: beta.get("sdk-alpha"), 404)
            checks.append("owner_deletion_revokes_managed_key_and_hides_prompt")
        lines = [json.loads(line) for line in (work / "gateway-1.log").read_text().splitlines()]
        for identity in ("prompt-sdk-read", "prompt-sdk-render"):
            require(any(record.get("request_id") == identity and record.get("trace_id") == "a" * 32 for record in lines), "prompt SDK request/trace correlation missing")
        for name in ("typescript", "go"):
            if name + "_client_published_typed_denial_and_boundary_parity" in checks:
                require(any(record.get("request_id") == "prompt-sdk-" + name and record.get("trace_id") == "c" * 32 for record in lines), name + " client request/trace correlation missing")
        checks.append("request_trace_correlation_and_metadata_only_logs")
        # Render-only flag off must not deny authorized reads; parent off deniesboth.
        for index, read_enabled in ((2, True), (3, False)):
            config["features"]["prompt_api"] = read_enabled
            config["features"]["prompt_api_render"] = False
            config["features"]["prompt_json_schema"] = False
            path.write_text(json.dumps(config))
            with owned.running(binary, work, env, base, index, secrets):
                if read_enabled:
                    expect_prompt_error(lambda: beta.get("sdk-typed"), 404)
                    require(beta.get("sdk-beta").revision == 1, "render flag disabled public reads")
                else:
                    expect_prompt_error(lambda: beta.get("sdk-beta"), 404)
                expect_prompt_error(lambda: beta.render("sdk-beta", {"input": "synthetic"}), 404)
        checks += ["render_flag_inverse_with_reads_preserved", "parent_flag_off_and_restart_persistence"]
    return {"check": "prompt_sdk", "result": "pass", "client_version": __version__, "client_profile": "explicit package path; no provider inference", "checks": checks, "owned_processes_and_temp_files_cleaned": True}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, required=True)
    parser.add_argument("--client-path", type=Path, default=ROOT / "clients/python", help="installed package target, or explicit source profile")
    parser.add_argument("--typescript-client", type=Path, help="absolute clients/typescript directory")
    parser.add_argument("--go-driver", type=Path, help="absolute built clients/go/internal/driver binary")
    args = parser.parse_args()
    signal.signal(signal.SIGTERM, lambda *_: (_ for _ in ()).throw(KeyboardInterrupt()))
    try:
        print(json.dumps(certify(args.binary, args.client_path, args.typescript_client, args.go_driver), sort_keys=True))
        return 0
    except owned.CertificationError as error:
        print(json.dumps({"check": "prompt_sdk", "result": "fail", "detail": str(error)}), file=sys.stderr)
        return 1
    except (Exception, KeyboardInterrupt):
        print(json.dumps({"check": "prompt_sdk", "result": "fail", "detail": "prompt SDK certification failed; no credentials, templates or bodies emitted"}), file=sys.stderr)
        return 1


def _self_test():
    import sys
    import unittest

    sys.path.insert(0, str(ROOT / "clients/python"))
    from m7gtw_prompts import PromptError

    module = sys.modules[__name__]

    class PromptCertificationControls(unittest.TestCase):

        def test_denial_proof_cannot_accept_success_or_wrong_error_status(self):
            module.expect_prompt_error(lambda: (_ for _ in ()).throw(PromptError(404, "prompt_not_found")), 404)
            with self.assertRaises(module.owned.CertificationError):
                module.expect_prompt_error(lambda: None, 404)
            with self.assertRaises(module.owned.CertificationError):
                module.expect_prompt_error(lambda: (_ for _ in ()).throw(PromptError(403, "scope_forbidden")), 404)

    suite = unittest.TestSuite([
        PromptCertificationControls('test_denial_proof_cannot_accept_success_or_wrong_error_status'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    raise SystemExit(main())
