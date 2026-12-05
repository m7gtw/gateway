"""Independent inverse controls for the offline OpenAPI semantic gate."""
import copy
import importlib.util
from pathlib import Path
import socket
import tempfile
import unittest
from unittest import mock

_spec = importlib.util.spec_from_file_location("openapi_gate_subject", Path(__file__).with_name("verify-openapi.py"))
gate = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(gate)


def contract():
    return {"openapi": "3.1.0", "info": {"title": "Synthetic", "version": "1.0.0"}, "paths": {"/health": {"get": {"operationId": "health", "responses": {"200": {"description": "Ready"}}}}}}


class OpenAPISemanticGateReview(unittest.TestCase):
    def test_scoped_prompt_role_actions_require_the_exact_builtin_ceiling(self):
        from jsonschema import Draft202012Validator
        spec = gate.load_document(Path(__file__).resolve().parents[1] / "api/openapi.yaml")
        for name in ["CustomRoleDefinition", "CustomRoleView"]:
            validator = Draft202012Validator({"$ref": "#/components/schemas/" + name, "components": spec["components"]})
            for base in ["user", "team_admin", "team_viewer", "viewer", "operator", "admin"]:
                for action in ["prompts:write", "prompts:publish", "prompts:delete"]:
                    value = {"id": "prompt-author", "name": "Prompt author", "base_role": base, "permissions": [action], "disabled": False}
                    if name == "CustomRoleView":
                        value.update(source="console", declared=False)
                    with self.subTest(schema=name, base=base, action=action), gate.network_disabled():
                        self.assertEqual(validator.is_valid(value), base in {"user", "team_admin"})

    def test_prompt_delegation_writes_refuse_implicit_or_malformed_authority(self):
        from jsonschema import Draft202012Validator
        spec = gate.load_document(Path(__file__).resolve().parents[1] / "api/openapi.yaml")
        validator = Draft202012Validator({"$ref": "#/components/schemas/PromptDelegationWrite", "components": spec["components"]})
        value = {"version": 0, "expected_base_fingerprint": "a" * 64, "prompt_delegations": [{"team": "team_existing", "actions": ["prompts:write"]}]}
        bad = [None, {}, {**value, "version": -1}, {**value, "expected_base_fingerprint": "a" * 64 + "\n"}, {**value, "actor": "bootstrap_admin"}, {**value, "prompt_delegations": None}, {**value, "prompt_delegations": [{"team": "team_existing", "actions": ["prompts:manage"]}]}, {**value, "prompt_delegations": [{"team": "team_existing", "actions": ["prompts:write", "prompts:write"]}]}, {**value, "prompt_delegations": [{"team": "team_existing\n", "actions": []}]}, {**value, "prompt_delegations": [{"team": "team_existing", "actions": [], "role": "admin"}]}]
        with gate.network_disabled():
            self.assertTrue(validator.is_valid(value))
            self.assertTrue(validator.is_valid({**value, "prompt_delegations": []}))
            self.assertTrue(validator.is_valid({**value, "prompt_delegations": [{"team": "team_existing", "actions": []}]}))
            for candidate in bad:
                with self.subTest(candidate=candidate):
                    self.assertFalse(validator.is_valid(candidate))

    def test_passthrough_policy_is_not_an_arbitrary_destination_or_credential(self):
        from jsonschema import Draft202012Validator
        spec = gate.load_document(Path(__file__).resolve().parents[1] / "api/openapi.yaml")
        validator = Draft202012Validator({"$ref": "#/components/schemas/PassthroughPolicy", "components": spec["components"]})
        value = {"method": "POST", "upstream_path": "/responses"}
        with gate.network_disabled():
            self.assertTrue(validator.is_valid(value))
            self.assertTrue(validator.is_valid({**value, "usage_profile": "openai_responses", "allowed_query_params": ["alt"]}))
            for bad in [None, {}, {**value, "method": "CONNECT"}, {**value, "method": "post"}, {**value, "upstream_path": "https://foreign.invalid"}, {**value, "upstream_path": "/a%2fb"}, {**value, "upstream_path": "/../admin"}, {**value, "upstream_path": "//host"}, {**value, "allowed_query_params": ["_page"]}, {**value, "allowed_query_params": ["API_KEY"]}, {**value, "allowed_query_params": ["x-forwarded-for"]}, {**value, "upstream_path": "/responses?api_key=secret"}, {**value, "upstream_path": "/responses\n"}, {**value, "upstream_path": "/foreign-\u00e9"}, {**value, "target": "https://foreign.invalid"}, {**value, "headers": {"Authorization": "secret"}}, {**value, "usage_profile": "jsonpath"}, {**value, "allowed_query_params": ["alt", "alt"]}]:
                with self.subTest(value=bad):
                    self.assertFalse(validator.is_valid(bad))

    def test_passthrough_usage_write_capability_is_parent_bounded(self):
        from jsonschema import Draft202012Validator
        spec = gate.load_document(Path(__file__).resolve().parents[1] / "api/openapi.yaml")
        validator = Draft202012Validator({"$ref": "#/components/schemas/PassthroughAccess", "components": spec["components"]})
        with gate.network_disabled():
            for value in [{"write": False, "usage_write": False}, {"write": True, "usage_write": False}, {"write": True, "usage_write": True}]:
                self.assertTrue(validator.is_valid(value))
            self.assertFalse(validator.is_valid({"write": False, "usage_write": True}))
            self.assertFalse(validator.is_valid({"write": True}))

    def test_provider_network_profile_keeps_reference_and_reset_boundary(self):
        from jsonschema import Draft202012Validator
        spec = gate.load_document(Path(__file__).resolve().parents[1] / "api/openapi.yaml")
        validator = Draft202012Validator({"$ref": "#/components/schemas/ProviderNetworkProfile", "components": spec["components"]})
        with gate.network_disabled():
            for value in [{}, {"ca_file_env": "PRIVATE_CA", "proxy_url_env": "PROXY_URL", "no_proxy": ["api.example.com", ".example.com", "192.0.2.0/24", "[2001:db8::1]:443"]}, {"proxy_url_env": "", "no_proxy": []}]:
                self.assertTrue(validator.is_valid(value))
            for value in [None, {"ca_file_env": None}, {"ca_file_env": "/secret/path"}, {"ca_file_env": "REF\n"}, {"proxy_url_env": "https://user:secret@proxy"}, {"cert_pem": "private"}, {"no_proxy": None}, {"no_proxy": ["*"]}, {"no_proxy": [""]}, {"no_proxy": ["https://example.com"]}, {"no_proxy": ["duplicate", "duplicate"]}]:
                with self.subTest(value=value):
                    self.assertFalse(validator.is_valid(value))

    def test_provider_network_readonly_capability_has_no_host_reference_inventory(self):
        from jsonschema import Draft202012Validator
        spec = gate.load_document(Path(__file__).resolve().parents[1] / "api/openapi.yaml")
        validator = Draft202012Validator({"$ref": "#/components/schemas/ProviderNetworkAccess", "components": spec["components"]})
        refs = {key: [] for key in ["ca_file_env", "client_cert_file_env", "client_key_file_env", "proxy_url_env"]}
        with gate.network_disabled():
            self.assertTrue(validator.is_valid({"write": False}))
            self.assertFalse(validator.is_valid({"write": False, "global_references": refs}))
            self.assertTrue(validator.is_valid({"write": True, "global_references": refs}))
            self.assertFalse(validator.is_valid({"write": True, "global_references": {**refs, "client_key_file_env": ["ONE", "TWO"]}}))

    def test_system_prompt_reference_is_closed_and_not_a_template_body(self):
        from jsonschema import Draft202012Validator
        spec = gate.load_document(Path(__file__).resolve().parents[1] / "api/openapi.yaml")
        validator = Draft202012Validator({"$ref": "#/components/schemas/SystemPromptPolicy", "components": spec["components"]})
        value = {"prompt_id": "support.policy", "owner_team": "team_platform", "revision": 1}
        with gate.network_disabled():
            self.assertTrue(validator.is_valid(value))
            self.assertTrue(validator.is_valid({**value, "position": "prepend"}))
            for bad in [None, {}, {**value, "revision": 0}, {**value, "revision": 101}, {**value, "revision": "1"}, {**value, "prompt_id": "foreign/id"}, {**value, "prompt_id": "support.policy\n"}, {**value, "owner_team": ""}, {**value, "position": "append"}, {**value, "messages": []}, {**value, "variables": {}}]:
                with self.subTest(value=bad):
                    self.assertFalse(validator.is_valid(bad))

    def test_model_listing_optional_policies_are_nullable_but_when_is_not(self):
        from jsonschema import Draft202012Validator
        spec = gate.load_document(Path(__file__).resolve().parents[1] / "api/openapi.yaml")
        validator = Draft202012Validator({"$ref": "#/components/schemas/AdminModel", "components": spec["components"]})
        model = {"id": "probe", "capabilities": ["chat"], "targets": [{"provider": "openai", "model": "test"}], "latency_routing": None, "retry": None, "cache": None}
        with gate.network_disabled():
            self.assertTrue(validator.is_valid(model))
            self.assertFalse(validator.is_valid({**model, "targets": [{"provider": "openai", "model": "test", "when": None}]}))

    def test_target_when_typed_predicate_rejects_empty_and_ambiguous_shapes(self):
        from jsonschema import Draft202012Validator
        spec = gate.load_document(Path(__file__).resolve().parents[1] / "api/openapi.yaml")
        validator = Draft202012Validator({"$ref": "#/components/schemas/TargetWhen", "components": spec["components"]})
        with gate.network_disabled():
            for valid in [{"key_ids": ["Bootstrap.Key", "foo/bar"]}, {"team_ids": ["team_platform"]}, {"tags": {"region": ["EU", "US"]}}]:
                self.assertTrue(validator.is_valid(valid))
            for invalid in [None, {}, {"key_ids": []}, {"team_ids": None}, {"tags": {}}, {"tags": {"region": []}}, {"tags": {"region": "EU"}}, {"key_ids": ["same", "same"]}, {"Key_IDs": ["x"]}, {"expression": "true"}]:
                with self.subTest(value=invalid):
                    self.assertFalse(validator.is_valid(invalid))

    def test_global_provider_policies_are_money_only_exact_scopes(self):
        from jsonschema import Draft202012Validator
        spec = gate.load_document(Path(__file__).resolve().parents[1] / "api/openapi.yaml")
        validator = Draft202012Validator({"$ref": "#/components/schemas/QuotaPolicy", "components": spec["components"]})
        global_policy = {"id": "global", "subject": "global", "subject_id": "gateway", "budget_usd": "1", "budget_period": "month"}
        provider_policy = {**global_policy, "subject": "provider", "subject_id": "openai"}
        with gate.network_disabled():
            for value in [global_policy, provider_policy, {**provider_policy, "budget_period": "lifetime", "tpm": 0, "tpd": 0}]:
                self.assertTrue(validator.is_valid(value))
            for bad in [{**global_policy, "subject_id": "replica"}, {**global_policy, "tpm": 1}, {**provider_policy, "tpd": 1}, {**provider_policy, "budget_usd": "0.000000"}, {**provider_policy, "budget_usd": "1000001"}, {k: v for k, v in global_policy.items() if k != "budget_usd"}]:
                with self.subTest(value=bad):
                    self.assertFalse(validator.is_valid(bad))

    def test_temporary_history_known_no_usd_is_not_unknown_context(self):
        from jsonschema import Draft202012Validator
        spec = gate.load_document(Path(__file__).resolve().parents[1] / "api/openapi.yaml")
        shape = {"$ref": "#/components/schemas/QuotaTemporaryPolicyContext", "components": spec["components"]}
        context = {"id": "temporary", "subject": "key", "subject_id": "key", "budget_usd": "", "budget_period": "", "disabled": False, "temporary_budget_increase": None}
        with gate.network_disabled():
            validator = Draft202012Validator(shape)
            self.assertTrue(validator.is_valid(context))
            self.assertTrue(validator.is_valid({**context, "budget_usd": "1000000.000000", "budget_period": "month"}))
            for bad in [
                {**context, "budget_period": "month"},
                {**context, "budget_usd": "1"},
                {**context, "temporary_budget_increase": {"amount_usd": "1", "expires_at": "2035-01-01T00:00:00Z"}},
                {**context, "budget_usd": "0", "budget_period": "day"},
                {**context, "budget_usd": "1000001", "budget_period": "day"},
            ]:
                with self.subTest(value=bad):
                    self.assertFalse(validator.is_valid(bad))

    def test_valid_local_contract_and_real_document_pass_without_network(self):
        gate.validate_document(contract())
        gate.validate_document(gate.load_document(Path(__file__).resolve().parents[1] / "api/openapi.yaml"))

    def test_stream_clock_model_null_and_global_override_cardinality(self):
        from jsonschema import Draft202012Validator
        spec = gate.load_document(Path(__file__).resolve().parents[1] / "api/openapi.yaml")
        schemas = spec["components"]["schemas"]
        model = schemas["AdminModel"]["properties"]["stream_timeouts"]
        override = {"$ref": "#/components/schemas/StreamTimeoutsOverride"}
        def validator(shape):
            return Draft202012Validator({"allOf": [shape], "components": spec["components"]})
        # Listings actually emit null; model {} is inheritance, global {} is not.
        cases = [
            ("model-null", model, None, True),
            ("model-empty", model, {}, True),
            ("model-disabled-idle", model, {"idle": "0s"}, True),
            ("global-empty", override, {}, False),
            ("global-null", override, None, False),
            ("global-only-empty-clock", override, {"idle": ""}, False),
            ("global-inherit-one-disable-one", override, {"first_byte": "", "idle": "0s"}, True),
            ("valid-duration-longer-than-16", override, {"idle": "1000.000000000000ms"}, True),
            ("null-clock", override, {"idle": None}, False),
            ("unknown-clock", model, {"idlee": "1s"}, False),
        ]
        with gate.network_disabled():
            for name, shape, value, valid in cases:
                with self.subTest(case=name):
                    self.assertEqual(validator(shape).is_valid(value), valid)

    def test_model_request_policy_bounds_and_composite_status_identity(self):
        from jsonschema import Draft202012Validator
        spec = gate.load_document(Path(__file__).resolve().parents[1] / "api/openapi.yaml")
        def validator(name):
            return Draft202012Validator({"$ref": "#/components/schemas/" + name, "components": spec["components"]})
        policy = validator("RatePolicy")
        row = {"id": "probe", "subject": "key_model", "subject_id": "key", "model_id": "canonical", "requests_per_window": 1, "window": "1d", "window_start": "2026-11-12T00:00:00Z", "resets_at": "2026-11-13T00:00:00Z", "used": 0, "remaining": 1}
        cases = [
            ("model129", policy, {"id": "probe", "subject": "model", "subject_id": "m" * 129, "requests_per_window": 1}, True),
            ("model200", policy, {"id": "probe", "subject": "model", "subject_id": "m" * 200, "requests_per_window": 1}, True),
            ("model201", policy, {"id": "probe", "subject": "model", "subject_id": "m" * 201, "requests_per_window": 1}, False),
            ("key128", policy, {"id": "probe", "subject": "key", "subject_id": "k" * 128, "rpm": 1}, True),
            ("key129", policy, {"id": "probe", "subject": "key", "subject_id": "k" * 129, "rpm": 1}, False),
            ("composite-valid", validator("RatePolicyCounterV2"), row, True),
            ("composite-missing-model", validator("RatePolicyCounterV2"), {k: v for k, v in row.items() if k != "model_id"}, False),
            ("composite-empty-model", validator("RatePolicyCounterV2"), {**row, "model_id": ""}, False),
            ("global-extra-model", validator("RatePolicyCounterV2"), {**row, "subject": "model"}, False),
            ("legacy-extra-model", validator("RatePolicyCounterV2"), {**{k: v for k, v in row.items() if k != "requests_per_window"}, "subject": "key", "rpm": 1, "window": "1m"}, False),
            ("legacy-valid", validator("RatePolicyCounterV2"), {**{k: v for k, v in row.items() if k not in ("requests_per_window", "model_id")}, "subject": "key", "rpm": 1, "window": "1m"}, True),
        ]
        with gate.network_disabled():
            for name, subject, value, valid in cases:
                with self.subTest(case=name):
                    self.assertEqual(subject.is_valid(value), valid)
        # Request-rate IDs do not widen the separately supported money path.
        self.assertEqual(spec["components"]["schemas"]["QuotaPolicy"]["properties"]["subject_id"]["maxLength"], 128)

    def test_calendar_budget_periods_and_versioned_snapshot_contract(self):
        from jsonschema import Draft202012Validator, FormatChecker
        spec = gate.load_document(Path(__file__).resolve().parents[1] / "api/openapi.yaml")
        def validator(name):
            return Draft202012Validator({"$ref": "#/components/schemas/" + name, "components": spec["components"]}, format_checker=FormatChecker())
        policy = validator("QuotaPolicy")
        for period in ("day", "week", "month", "quarter", "year", "lifetime"):
            self.assertTrue(policy.is_valid({"id": "calendar", "subject": "key", "subject_id": "key", "budget_usd": "1", "budget_period": period}))
        for period in ("Week", "7d", "90d", "365d", "quarter ", None):
            self.assertFalse(policy.is_valid({"id": "calendar", "subject": "key", "subject_id": "key", "budget_usd": "1", "budget_period": period}))
        snapshot = {"schema_version": 2, "version": 0, "base_fingerprint": "a" * 64, "observed_at": "2024-02-29T12:00:00Z", "tpm_enabled": False, "budget_enabled": True, "calendar_budget_periods_enabled": True, "items": [{"id": "calendar", "subject": "key", "subject_id": "key", "budget_usd": "1", "budget_period": "quarter", "committed_usd": "0.2", "remaining_usd": "0.8", "budget_window_start": "2024-01-01T00:00:00Z", "budget_resets_at": "2024-04-01T00:00:00Z"}]}
        current = validator("QuotaStatusV2")
        self.assertTrue(current.is_valid(snapshot))
        self.assertFalse(current.is_valid({**snapshot, "items": [{**snapshot["items"][0], "subject": "end_user"}]}))
        self.assertFalse(current.is_valid({**snapshot, "items": [{**snapshot["items"][0], "unknown": 1}]}))
        legacy_item = Draft202012Validator({**spec["components"]["schemas"]["QuotaStatus"]["properties"]["items"]["items"], "components": spec["components"]})
        self.assertFalse(legacy_item.is_valid(snapshot["items"][0]))
        self.assertTrue(legacy_item.is_valid({"id": "calendar", "subject": "key", "subject_id": "key", "tpm": 100, "tokens_used": 1, "tokens_remaining": 99}))
        for mutation in ({**snapshot, "schema_version": 1}, {**snapshot, "version": -1}, {k: v for k, v in snapshot.items() if k != "base_fingerprint"}, {**snapshot, "observed_at": "tomorrow"}, {**snapshot, "calendar_budget_periods_enabled": "true"}):
            self.assertFalse(current.is_valid(mutation))
        self.assertTrue(validator("QuotaPolicyAccess").is_valid({"calendar_write": False}))
        self.assertFalse(validator("QuotaPolicyAccess").is_valid({"calendar_write": "true"}))
        self.assertTrue(validator("QuotaBaseAccess").is_valid({"adopt_write": False}))
        self.assertFalse(validator("QuotaBaseAccess").is_valid({"adopt_write": True, "secret": "unknown"}))

    def test_lifetime_status_requires_explicit_no_reset_and_preserves_old_profiles(self):
        from jsonschema import Draft202012Validator, FormatChecker
        spec = gate.load_document(Path(__file__).resolve().parents[1] / "api/openapi.yaml")
        def validator(name):
            return Draft202012Validator({"$ref": "#/components/schemas/" + name, "components": spec["components"]}, format_checker=FormatChecker())
        row = {"id": "forever", "subject": "key", "subject_id": "key", "budget_usd": "1", "budget_period": "lifetime", "committed_usd": "0.2", "remaining_usd": "0.8", "budget_window_start": None, "budget_resets_at": None}
        current = validator("QuotaStatusItemV3")
        self.assertTrue(current.is_valid(row))
        for altered in ({**row, "budget_window_start": "1970-01-01T00:00:00Z"}, {**row, "budget_resets_at": "9999-01-01T00:00:00Z"}, {k: v for k, v in row.items() if k != "budget_resets_at"}, {**row, "subject": "end_user"}, {**row, "private_anchor": "1970"}):
            self.assertFalse(current.is_valid(altered))
        self.assertFalse(validator("QuotaStatusItemV2").is_valid(row))
        operation_shape = spec["paths"]["/api/v1/admin/quota-policies/status"]["get"]["responses"]["200"]["content"]["application/json"]["schema"]
        operation = Draft202012Validator({**operation_shape, "components": spec["components"]}, format_checker=FormatChecker())
        wrapper = {"schema_version": 3, "version": 0, "base_fingerprint": "a" * 64, "observed_at": "2026-11-12T00:00:00Z", "tpm_enabled": False, "budget_enabled": True, "calendar_budget_periods_enabled": False, "lifetime_budget_limits_enabled": True, "items": [row]}
        self.assertTrue(operation.is_valid(wrapper))
        self.assertFalse(operation.is_valid({**wrapper, "items": [{**row, "private_anchor": "1970"}]}))
        self.assertFalse(operation.is_valid({**wrapper, "schema_version": 4}))
        calendar = {**row, "budget_period": "year", "budget_window_start": "2024-01-01T00:00:00Z", "budget_resets_at": "2025-01-01T00:00:00Z"}
        self.assertTrue(current.is_valid(calendar))
        self.assertFalse(current.is_valid({**calendar, "budget_resets_at": None}))
        self.assertTrue(current.is_valid({"id": "tokens", "subject": "key", "subject_id": "key", "tpm": 100, "budget_window_start": None, "budget_resets_at": None}))
        self.assertTrue(validator("QuotaPolicyAccess").is_valid({"calendar_write": False}))
        self.assertFalse(validator("QuotaPolicyAccess").is_valid({"calendar_write": True, "lifetime_write": True}))
        self.assertTrue(validator("QuotaPolicyAccessV2").is_valid({"calendar_write": False, "lifetime_write": True}))
        self.assertFalse(validator("QuotaPolicyAccessV2").is_valid({"calendar_write": True}))

    def test_inverse_flow_mapping_response_is_rejected(self):
        broken = contract()
        broken["paths"]["/health"]["get"]["responses"]["200"] = {"description": "Ready", "private/no-store": None}
        with self.assertRaises(gate.ContractError):
            gate.validate_document(broken)

    def test_external_reference_fails_before_validator_import_or_network(self):
        for keyword in ("$ref", "$dynamicRef", "$recursiveRef"):
            for reference in ("https://127.0.0.1:9/untrusted", "other.yaml#/components/schemas/Model", "file:///tmp/not-a-contract"):
                with self.subTest(keyword=keyword, reference=reference):
                    broken = copy.deepcopy(contract())
                    broken["components"] = {"schemas": {"Model": {keyword: reference}}}
                    with mock.patch.object(gate, "network_disabled", side_effect=AssertionError("validator/network phase reached")):
                        with self.assertRaisesRegex(gate.ContractError, "External references"):
                            gate.validate_document(broken)

    def test_network_guard_rejects_dns_and_direct_ip(self):
        def direct_ip():
            with socket.socket() as client:
                client.connect(("127.0.0.1", 9))

        with gate.network_disabled():
            for call in (lambda: socket.getaddrinfo("example.invalid", 443), lambda: socket.create_connection(("127.0.0.1", 9)), direct_ip):
                with self.assertRaises(OSError):
                    call()

    def test_cli_dependency_check_is_exact_and_uses_only_named_lock_packages(self):
        import re
        lock = Path(__file__).with_name("openapi-validation-requirements.lock").read_text()
        expected = dict(re.findall(r"^([A-Za-z0-9_.-]+)==([^ \\\t]+)", lock, re.MULTILINE))
        calls = []
        def installed(name):
            calls.append(name)
            return expected[name]
        with mock.patch.object(gate.metadata, "version", side_effect=installed):
            gate.verify_locked_versions()
        self.assertEqual(set(calls), set(expected))
        self.assertEqual(len(calls), 20)
        with mock.patch.object(gate.metadata, "version", return_value="0.0.0"):
            with self.assertRaises(gate.DependencyError):
                gate.verify_locked_versions()

    def test_yaml_duplicate_keys_and_non_31_contract_are_rejected(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "duplicate.yaml"
            path.write_text("openapi: 3.1.0\ninfo: {title: First, title: Last, version: 1.0.0}\npaths: {}\n")
            with self.assertRaisesRegex(gate.ContractError, "Duplicate YAML"):
                gate.load_document(path)
        broken = contract()
        broken["openapi"] = "3.0.3"
        with self.assertRaises(gate.ContractError):
            gate.validate_document(broken)

    def test_input_bound_refuses_a_larger_file_and_leaves_room_for_the_contract(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "large.yaml"
            head = b"openapi: 3.1.0\ninfo: {title: Large, version: 1.0.0}\npaths: {}\n"
            path.write_bytes(head + b"#" * (gate.MAX_SPEC_BYTES - len(head)))
            self.assertEqual(gate.load_document(path)["info"]["title"], "Large")
            path.write_bytes(head + b"#" * (gate.MAX_SPEC_BYTES - len(head) + 1))
            with self.assertRaisesRegex(gate.ContractError, gate.SPEC_BOUND):
                gate.load_document(path)
        real = Path(__file__).resolve().parents[1] / "api/openapi.yaml"
        self.assertLess(real.stat().st_size, gate.MAX_SPEC_BYTES)

    def test_boolean_exclusive_bounds_of_the_older_dialect_are_rejected(self):
        # OpenAPI 3.1 uses JSON Schema 2020-12, where an exclusive bound is
        # the number itself; the boolean form belongs to OpenAPI 3.0.
        for keyword in ["exclusiveMinimum", "exclusiveMaximum"]:
            broken = contract()
            broken["paths"]["/health"]["get"]["parameters"] = [{"name": "ratio", "in": "query", "schema": {"type": "number", "minimum": 0, "maximum": 1, keyword: True}}]
            with self.subTest(keyword=keyword), self.assertRaisesRegex(gate.ContractError, "True is not of type 'number'"):
                gate.validate_document(broken)
        valid = contract()
        valid["paths"]["/health"]["get"]["parameters"] = [{"name": "ratio", "in": "query", "schema": {"type": "number", "exclusiveMinimum": 0, "maximum": 1}}]
        gate.validate_document(valid)
        from jsonschema import Draft202012Validator
        spec = gate.load_document(Path(__file__).resolve().parents[1] / "api/openapi.yaml")
        rules = {item["name"]: item["schema"] for item in spec["paths"]["/api/v1/admin/prompt-cache"]["get"]["parameters"] if "name" in item}
        for name in ["low_hit_rate", "regression_points"]:
            validator = Draft202012Validator(rules[name])
            with self.subTest(parameter=name), gate.network_disabled():
                self.assertFalse(validator.is_valid(0))
                self.assertTrue(validator.is_valid(0.2))
                self.assertTrue(validator.is_valid(1))
                self.assertFalse(validator.is_valid(1.01))


if __name__ == "__main__":
    unittest.main()
