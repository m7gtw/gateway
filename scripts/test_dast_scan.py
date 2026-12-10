#!/usr/bin/env python3
"""Contracts of scripts/dast-scan.py that need no scanner, offline.

The verdict over planted ZAP reports: an alert of risk low or higher fails
with its rule, method and path; an informational alert is counted; an
accepted alert passes only on the exact method and path listed; an accepted
entry ZAP no longer reports is stale; a malformed report or exceptions file
is no verdict. The scan's inputs: the shipped configuration takes the three
changes or the scan refuses, the emergency stop is cut from what is attacked,
the credentials reach ZAP through a file, the images are pinned by digest.
The scan itself and its self-test against a vulnerable target run in the
full and release gates (scripts/dast-scan.py, scripts/dast-scan.py --self-test).
"""
import importlib.util
import json
from pathlib import Path
import re
import unittest

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("dast_scan", ROOT / "scripts/dast-scan.py")
dast = importlib.util.module_from_spec(spec)
spec.loader.exec_module(dast)


def alert(plugin, risk, *requests, name="Planted"):
    return {"pluginid": plugin, "alert": name, "riskcode": str(risk), "confidence": "2",
            "instances": [{"uri": "http://host.docker.internal:1234" + path, "method": method, "param": "q", "attack": "x"}
                          for method, path in requests]}


def report(*alerts_):
    return {"site": [{"@name": "http://host.docker.internal:1234", "alerts": list(alerts_)}]}


def exceptions(text):
    return dast.parse_exceptions(text)


ACCEPTED = """# reviewed
rules:
  - id: 40018
    name: SQL Injection
    paths:
      - PUT /api/v1/admin/price-book
    statement: The write is compare-and-swap on a version, so two identical
    statement: requests answer differently; the value is bound as a parameter.
"""


class Verdict(unittest.TestCase):
    def test_clean_and_informational_reports_pass(self):
        self.assertEqual(dast.verdict(report(), []), ([], 0, 0))
        failures, informational, accepted = dast.verdict(report(alert("10109", 0, ("GET", "/ui"))), [])
        self.assertEqual((failures, informational, accepted), ([], 1, 0))

    def test_alert_of_risk_low_or_higher_fails_with_rule_method_and_path(self):
        found = report(alert("40018", 3, ("GET", "/v1/models?limit=1%27"), ("POST", "/v1/chat/completions"), name="SQL Injection"),
                       alert("10021", 1, ("GET", "/health/ready"), name="X-Content-Type-Options Header Missing"))
        failures, _, _ = dast.verdict(found, [])
        self.assertEqual(failures, ["low: X-Content-Type-Options Header Missing (ZAP 10021) on GET /health/ready",
                                    "high: SQL Injection (ZAP 40018) on GET /v1/models",
                                    "high: SQL Injection (ZAP 40018) on POST /v1/chat/completions"])

    def test_accepted_alert_passes_only_on_its_exact_method_and_path(self):
        accepted = exceptions(ACCEPTED)
        self.assertEqual(dast.verdict(report(alert("40018", 3, ("PUT", "/api/v1/admin/price-book"))), accepted), ([], 0, 1))
        for method, path in (("POST", "/api/v1/admin/price-book"), ("PUT", "/api/v1/admin/price-book/history"), ("PUT", "/v1/models")):
            failures, _, _ = dast.verdict(report(alert("40018", 3, ("PUT", "/api/v1/admin/price-book"), (method, path), name="SQL Injection")), accepted)
            self.assertEqual(failures, [f"high: SQL Injection (ZAP 40018) on {method} {path}"])
        # Another rule on the accepted path is not accepted.
        failures, _, _ = dast.verdict(report(alert("40018", 3, ("PUT", "/api/v1/admin/price-book")),
                                             alert("90020", 3, ("PUT", "/api/v1/admin/price-book"), name="Command Injection")), accepted)
        self.assertEqual(failures, ["high: Command Injection (ZAP 90020) on PUT /api/v1/admin/price-book"])

    def test_unused_accepted_entry_fails_unless_marked_flaky(self):
        unused = "40018 on PUT /api/v1/admin/price-book"
        steady, flaky = exceptions(ACCEPTED), exceptions(ACCEPTED + "    flaky: true\n")
        # Not flaky: the scan fails on it. Flaky: it is only listed.
        self.assertEqual((dast.unreported(report(), steady, flaky=False), dast.unreported(report(), steady, flaky=True)), ([unused], []))
        self.assertEqual((dast.unreported(report(), flaky, flaky=False), dast.unreported(report(), flaky, flaky=True)), ([], [unused]))
        found = report(alert("40018", 3, ("PUT", "/api/v1/admin/price-book")))
        self.assertEqual(dast.unreported(found, steady, flaky=False) + dast.unreported(found, flaky, flaky=True), [])
        # Nothing accepted in the repository is timing-dependent.
        listed = dast.parse_exceptions((ROOT / dast.EXCEPTIONS).read_text(encoding="utf-8"))
        self.assertEqual([entry["id"] for entry in listed if entry["flaky"]], [])

    def test_boolean_sql_heuristic_is_not_judged_but_database_evidence_is(self):
        heuristic = alert("40018", 3, ("POST", "/v1/decisions"), name="SQL Injection")
        heuristic["instances"][0].update(evidence="", otherinfo="The page results were successfully manipulated using the boolean conditions [a AND 1=1 -- ] and [a AND 1=2 -- ]")
        self.assertEqual(dast.verdict(report(heuristic), []), ([], 1, 0))
        # The same rule with a database error in the answer, or on another operation of the same alert, fails.
        both = alert("40018", 3, ("POST", "/v1/decisions"), ("GET", "/v1/files"), name="SQL Injection")
        both["instances"][0].update(evidence="", otherinfo=heuristic["instances"][0]["otherinfo"])
        both["instances"][1].update(evidence="ERROR: syntax error at or near", otherinfo="RDBMS [PostgreSQL] likely")
        self.assertEqual(dast.verdict(report(both), [])[0], ["high: SQL Injection (ZAP 40018) on GET /v1/files"])
        with_evidence = alert("40018", 3, ("POST", "/v1/decisions"), name="SQL Injection")
        with_evidence["instances"][0].update(evidence="You have an error in your SQL syntax", otherinfo=heuristic["instances"][0]["otherinfo"])
        self.assertEqual(len(dast.verdict(report(with_evidence), [])[0]), 1)
        # Another rule with the same words is judged.
        other = alert("40019", 3, ("POST", "/v1/decisions"), name="SQL Injection - MySQL")
        other["instances"][0].update(evidence="", otherinfo=heuristic["instances"][0]["otherinfo"])
        self.assertEqual(len(dast.verdict(report(other), [])[0]), 1)

    def test_alerts_of_one_plugin_keep_their_own_risk_and_paths(self):
        # The informational alert's paths must not be judged at the other's risk.
        found = report(alert("90001", 0, ("GET", "/a"), name="Note"), alert("90001", 2, ("GET", "/b"), name="Leak"))
        failures, informational, _ = dast.verdict(found, [])
        self.assertEqual((failures, informational), (["medium: Leak (ZAP 90001) on GET /b"], 1))

    def test_status_code_alerts_are_not_judged_and_server_errors_come_from_the_log(self):
        found = report(alert("100000", 1, ("GET", "/v1/models"), name="A Server Error response code was returned by the server"),
                       alert("100001", 1, ("GET", "/ui"), name="Unexpected Content-Type was returned"))
        self.assertEqual(dast.verdict(found, []), ([], 2, 0))
        line = lambda status: '{"level":"INFO","msg":"request","status":%d,"route":"GET /v1/models"}' % status  # noqa: E731
        clean = "\n".join([line(200)] * 150 + [line(404)] * 849 + [line(503)] + ["not json", '{"msg":"request_failed","status":500}'])
        self.assertEqual(dast.server_errors(clean), ([], 1000, 1))
        failures, _, _ = dast.server_errors(clean + "\n" + line(500) + "\n" + line(502))
        self.assertEqual(failures, ["the gateway answered 500 to 1 request(s) of the scan: see gateway.log in the report",
                                    "the gateway answered 502 to 1 request(s) of the scan: see gateway.log in the report"])
        failures, _, _ = dast.server_errors("\n".join([line(200)] * 89 + [line(503)] * 11))
        self.assertIn("answered 503 to 11 of 100 requests (limit 1%)", failures[0])
        self.assertEqual(dast.server_errors("")[0], ["the gateway logged no request: the scan did not reach it"])

    def test_malformed_report_is_no_verdict(self):
        for broken in ({}, {"site": [{"alerts": [{"alert": "x", "riskcode": "3", "instances": []}]}]},
                       report({"pluginid": "40018", "alert": "x", "riskcode": "9", "instances": [{"uri": "http://h/x", "method": "GET"}]}),
                       report({"pluginid": "40018", "alert": "x", "riskcode": "3", "instances": []}),
                       report({"pluginid": "40018", "alert": "x", "riskcode": "3", "instances": [{"uri": "http://h/x"}]})):
            with self.assertRaisesRegex(dast.ScanError, "malformed"):
                dast.verdict(broken, [])


class Exceptions(unittest.TestCase):
    def test_repository_file_parses_and_an_empty_list_is_allowed(self):
        dast.parse_exceptions((ROOT / dast.EXCEPTIONS).read_text(encoding="utf-8"))
        self.assertEqual(exceptions("# none\nrules: []\n"), [])
        entry = exceptions(ACCEPTED)[0]
        self.assertEqual((entry["id"], entry["paths"]), ("40018", ["PUT /api/v1/admin/price-book"]))
        self.assertIn("bound as a parameter", entry["statement"])

    def test_malformed_entries_are_refused(self):
        for text, message in (
                ("  - id: 40018\n", "expected 'rules:' first"),
                ("rules:\n    paths:\n", "expected '  - id: <plugin id>'"),
                ("rules:\n  - id: sql-injection\n    paths:\n      - GET /x\n    statement: long enough statement here\n", "ZAP plugin id"),
                ("rules:\n  - id: 40018\n    statement: long enough statement here\n", "no paths"),
                ("rules:\n  - id: 40018\n    paths:\n      - GET /x\n    statement: short\n", "must say why"),
                ("rules:\n  - id: 40018\n    paths:\n      - GET *\n    statement: long enough statement here\n", "never patterns"),
                ("rules:\n  - id: 40018\n    paths:\n      - FETCH /x\n    statement: long enough statement here\n", "not '<METHOD> /path'"),
                ("rules:\n  - id: 40018\n    paths:\n      - GET /x\n      - GET /x\n    statement: long enough statement here\n", "duplicate path"),
                (ACCEPTED + ACCEPTED.split("rules:\n")[1], "one entry per rule"),
                ("rules:\n  - id: 40018\n    severity: low\n", "not part of the format")):
            with self.assertRaisesRegex(dast.ScanError, re.escape(message)):
                exceptions(text)


def shipped_config():
    return (ROOT / dast.CONFIG).read_text(encoding="utf-8")


class Inputs(unittest.TestCase):
    def test_shipped_configuration_takes_the_three_changes_or_the_scan_refuses(self):
        shipped = (ROOT / dast.CONFIG).read_text(encoding="utf-8")
        text = dast.gateway_config(shipped, 18080, 19090)
        self.assertIn('listen: "127.0.0.1:18080"', text)
        self.assertIn("base_url: http://127.0.0.1:19090/v1", text)
        self.assertIn("token_bearer: true", text)
        self.assertNotIn("api.openai.com", text.split("providers:")[1].split("models:")[0])
        for missing in ("listen: ", "base_url: https://api.openai.com/v1", "token_bearer: false"):
            with self.assertRaisesRegex(dast.ScanError, "no longer applies"):
                dast.gateway_config(shipped.replace(missing, "removed: ", 1), 18080, 19090)

    def test_emergency_stop_is_cut_from_what_is_attacked_and_must_exist(self):
        spec_text = (ROOT / dast.OPENAPI).read_text(encoding="utf-8")
        cut = dast.without_stops(spec_text)
        self.assertIn("  /api/v1/admin/panic:\n", spec_text)
        self.assertNotIn("/api/v1/admin/panic:", cut)
        declared, kept = dast.operations(spec_text), dast.operations(cut)
        self.assertGreater(declared, 500)
        self.assertTrue(0 < declared - kept <= 4, (declared, kept))
        # The neighbouring paths and the components are still there.
        self.assertEqual(len(re.findall(r"(?m)^  /", spec_text)) - len(re.findall(r"(?m)^  /", cut)), len(dast.NOT_ATTACKED))
        self.assertIn("\ncomponents:\n", cut)
        with self.assertRaisesRegex(dast.ScanError, "not in the contract any more"):
            dast.without_stops(cut)

    def test_credentials_go_by_path_in_a_properties_file(self):
        text = dast.credentials_properties("gw_team", "admin_token")
        rules = dict(line.split("=", 1) for line in text.splitlines())
        team, admin = rules["replacer.full_list(0).url"], rules["replacer.full_list(1).url"]
        self.assertEqual(rules["replacer.full_list(0).replacement"], "Bearer gw_team")
        self.assertEqual(rules["replacer.full_list(1).replacement"], "Bearer admin_token")
        # As ZAP reads them: a properties file halves the backslashes.
        team, admin = (re.compile(pattern.replace("\\\\", "\\")) for pattern in (team, admin))
        for url, is_admin in (("http://h:1/v1/chat/completions", False), ("http://h:1/api/v1/admin/keys?x=1", True),
                              ("http://h:1/api/v1/admin/", True), ("http://h:1/api/v1/administrator", False), ("http://h:1/openapi.yaml", False)):
            self.assertEqual(bool(admin.match(url)), is_admin, url)
            self.assertEqual(bool(team.match(url)), not is_admin, url)

    def test_images_are_pinned_by_tag_and_digest_and_the_scan_never_updates_its_rules(self):
        self.assertRegex(dast.ZAP_IMAGE, r"^zaproxy/zap-stable:[0-9]+\.[0-9]+\.[0-9]+@sha256:[a-f0-9]{64}$")
        self.assertRegex(dast.postgres_image(), r"^postgres:[0-9.]+-alpine@sha256:[a-f0-9]{64}$")
        source = (ROOT / "scripts/dast-scan.py").read_text(encoding="utf-8")
        self.assertIn('"-z", "-silent"', source)

    def test_scan_alias_is_the_example_model_and_takes_every_valid_capability(self):
        spec_text = (ROOT / dast.OPENAPI).read_text(encoding="utf-8")
        named = dast.with_scan_alias(spec_text)
        self.assertIn('model: {type: string, example: chat-default, description: "Public model alias"}', named)
        self.assertEqual(named.count("model: {type: string, example: chat-default"), len(re.findall(r"\bmodel: \{type: string", spec_text)))
        self.assertNotIn("default_model: {type: string, example", named)
        # A whole-body example names the alias too, and a chat message is one ZAP can send.
        self.assertIn("              model: chat-default\n              input:\n", named)
        self.assertNotIn("model: moderation\n", named)
        self.assertIn("messages: {type: array, minItems: 1, items: {type: object, required: [role, content], properties: "
                      "{role: {type: string, enum: [user]}, content: {type: string, example: hello}}}}", named)
        with self.assertRaisesRegex(dast.ScanError, "model fields found"):
            dast.with_scan_alias("paths: {}\n")
        with self.assertRaisesRegex(dast.ScanError, "no chat messages field"):
            dast.with_scan_alias(spec_text.replace("messages: {type: array, minItems: 1, items: {type: object}}", "messages: {type: array}"))
        # The scan's key and its team's policy are widened, or the scan refuses.
        text, widened = dast.enable_scopes(shipped_config(), lambda candidate: '"route:video"' not in candidate)
        self.assertEqual(len(widened), 2)
        for scopes in widened:
            self.assertIn("route:embeddings", scopes)
            self.assertNotIn("route:video", scopes)
        self.assertEqual(text.count('"route:embeddings"'), 2)
        # A team policy holds 16 scopes: the routes the scan must reach keep
        # theirs whatever capabilities come first (route:moderations was
        # pushed out once, and its route answered 403).
        capped = lambda candidate: all(line.count('"') <= 32 for line in candidate.splitlines())  # noqa: E731
        _, widened = dast.enable_scopes(shipped_config(), capped)
        for scopes in widened:
            self.assertLessEqual(len(scopes), 16)
            for scope in dast.PROVIDER_SCOPES:
                self.assertIn(scope, scopes)
        with self.assertRaisesRegex(dast.ScanError, "route:moderations"):
            dast.enable_scopes(shipped_config(), lambda candidate: '"route:moderations"' not in candidate)
        self.assertEqual({route.split(" ")[1] for route in dast.REACHES_PROVIDER},
                         {"/v1/chat/completions", "/v1/messages", "/v1/embeddings", "/v1/moderations",
                          "/v1/images/generations", "/v1/audio/speech", "/v1/decisions"})
        with self.assertRaisesRegex(dast.ScanError, "shipped scopes line"):
            dast.enable_scopes(shipped_config().replace('"route:*"]', '"route:chat"]'), lambda candidate: True)
        # The capability names are the gateway's own.
        source = (ROOT / "internal/config/inference.go").read_text(encoding="utf-8")
        declared = re.findall(r'(?m)^\t"([a-z_]+)":\s+"[a-z_]+",', source.split("InferenceCapabilityFlags = map[string]string{")[1].split("\n}")[0])
        self.assertEqual(sorted(declared), sorted(dast.CAPABILITIES))
        shipped = (ROOT / dast.CONFIG).read_text(encoding="utf-8")
        text, kept = dast.enable_capabilities(shipped, lambda candidate: "video" not in candidate.split("capabilities: [")[1].split("]")[0])
        self.assertNotIn("video", kept)
        self.assertIn(f"  - id: chat-default\n    capabilities: [{', '.join(kept)}]\n", text)
        self.assertEqual(len(kept), len(dast.CAPABILITIES) - 1)
        with self.assertRaisesRegex(dast.ScanError, "does not validate with the chat capability"):
            dast.enable_capabilities(shipped, lambda candidate: False)
        with self.assertRaisesRegex(dast.ScanError, "not declared once"):
            dast.enable_capabilities(shipped.replace("  - id: chat-default\n", "  - id: other\n"), lambda candidate: True)

    def test_two_passes_cover_the_contract_once_inference_first(self):
        spec_text = dast.without_stops((ROOT / dast.OPENAPI).read_text(encoding="utf-8"))
        (first, inference), (second, admin) = dast.passes(spec_text)
        self.assertEqual((first, second), ("inference", "admin"))
        self.assertEqual(dast.operations(inference) + dast.operations(admin), dast.operations(spec_text))
        self.assertNotIn("\n  /api/v1/admin/", inference)
        self.assertIn("\n  /v1/chat/completions:\n", inference)
        self.assertEqual(set(re.findall(r"(?m)^  (/[^:]*):", admin)) - {p for p in re.findall(r"(?m)^  (/[^:]*):", admin) if p.startswith("/api/v1/admin/")}, set())
        for part in (inference, admin):
            self.assertIn("\ncomponents:\n", part)
            self.assertTrue(part.startswith(spec_text[:200]))
        with self.assertRaisesRegex(dast.ScanError, "no path for the admin pass"):
            dast.passes("openapi: 3.0.3\npaths:\n  /v1/models:\n    get: {}\ncomponents: {}\n")
        with self.assertRaisesRegex(dast.ScanError, "no paths block"):
            dast.passes("openapi: 3.0.3\n")
        # The scan leaves the plan flag off, and says why.
        self.assertIn("plan_entitlements", dast.ALL_FLAGS_LEFT_OFF)
        _, on, off = dast.enable_flags("features:\n  plan_entitlements: false\n  other: false\nlisten: x\n", lambda candidate: True)
        self.assertEqual((on, off), (["other"], []))

    def test_every_flag_that_validates_is_turned_on_whatever_the_order(self):
        text = "features:\n  needs_b: false # comment\n  a: true\n  b: false\n  needs_service: false\nlisten: x\n  later: false\n"

        def valid(candidate):
            on = set(re.findall(r"(?m)^  ([a-z_]+): true", candidate.split("listen:")[0]))
            return "needs_service" not in on and ("needs_b" not in on or "b" in on)
        result, on, off = dast.enable_flags(text, valid)
        self.assertEqual((sorted(on), off), (["b", "needs_b"], ["needs_service"]))
        self.assertIn("  needs_b: true # comment\n", result)
        # Only the features block is touched.
        self.assertIn("listen: x\n  later: false\n", result)
        with self.assertRaisesRegex(dast.ScanError, "no features block"):
            dast.enable_flags("listen: x\n", valid)

    def test_coverage_floor_fails_a_scan_that_was_refused_before_the_handlers(self):
        line = lambda route, status: json.dumps({"msg": "request", "route": route, "status": status})  # noqa: E731
        log = "\n".join([line("POST /v1/chat/completions", 403), line("POST /v1/chat/completions", 200), line("GET /v1/models", 200),
                         line("POST /v1/embeddings", 403), line("GET /api/v1/admin/keys", 401), line("GET /x", 404), "noise",
                         json.dumps({"msg": "request_failed", "route": "GET /y", "status": 500})])
        routes = dast.coverage(log)
        self.assertEqual(routes, {"POST /v1/chat/completions": {403, 200}, "GET /v1/models": {200}, "POST /v1/embeddings": {403},
                                  "GET /api/v1/admin/keys": {401}, "GET /x": {404}})
        floors, musts = dast.MIN_ROUTES_REACHED, dast.MUST_ANSWER_2XX
        dast.MIN_ROUTES_REACHED = {"shipped": 0.4, "all-flags": 0.5}
        dast.MUST_ANSWER_2XX = {"shipped": ("POST /v1/chat/completions",), "all-flags": ("POST /v1/chat/completions", "POST /v1/embeddings", "POST /v1/rerank")}
        try:
            self.assertEqual(dast.coverage_failures(routes, "shipped", 3), ([], 2, 5))
            failures, _, _ = dast.coverage_failures(routes, "all-flags", 3)
            self.assertEqual(len(failures), 3)
            self.assertIn("only 2 of 5 routes answered anything but 401, 403, 404, 405 (at least 50% required in the all-flags profile)", failures[0])
            self.assertIn("POST /v1/embeddings never answered 2xx (it answered [403])", failures[1])
            self.assertIn("POST /v1/rerank never answered 2xx (it answered nothing)", failures[2])
            # A replacer that sent no credential: every answer is 401.
            refused = {route: {401} for route in routes}
            failures, reached, _ = dast.coverage_failures(refused, "shipped", 0)
            self.assertEqual(reached, 0)
            self.assertEqual(len(failures), 3)
            self.assertIn("no request reached the stand-in provider", failures[2])
            self.assertIn("only 0 of 0 routes", dast.coverage_failures({}, "shipped", 1)[0][0])
        finally:
            dast.MIN_ROUTES_REACHED, dast.MUST_ANSWER_2XX = floors, musts
        # The floors of the repository are real ones, and every profile has both.
        for profile in dast.PROFILES:
            self.assertGreater(dast.MIN_ROUTES_REACHED[profile], 0.05, profile)
            self.assertIn("POST /v1/chat/completions", dast.MUST_ANSWER_2XX[profile], profile)
        self.assertGreater(dast.MIN_ROUTES_REACHED["all-flags"], dast.MIN_ROUTES_REACHED["shipped"])

    def test_a_profile_s_floors_are_judged_over_its_two_passes(self):
        """A CI job runs one pass; one job then judges the profile's floors
        (503 share, routes reached, 2xx routes, the provider, imported
        operations, stale accepted entries) over both passes' reports."""
        import tempfile
        line = lambda route, status: json.dumps({"msg": "request", "route": route, "status": status})  # noqa: E731
        found = alert("40018", 3, ("PUT", "/api/v1/admin/price-book"))
        with tempfile.TemporaryDirectory() as temporary:
            def write(name, profile, name_of_pass, log, provider, *alerts_, imported=500, declared=500):
                directory = Path(temporary) / name
                directory.mkdir()
                (directory / "scan.json").write_text(json.dumps({"profile": profile, "passes": [name_of_pass], "imported": imported,
                                                                 "declared": declared, "provider_reached": provider}))
                (directory / "zap-report.json").write_text(json.dumps(report(*alerts_)))
                (directory / "gateway.log").write_text("\n".join(log))
                return directory
            # The inference pass alone is under the floors (most of its
            # routes refused, 503s over 1%); with the admin pass it holds.
            inference = write("i", "all-flags", "inference", [line("POST /v1/chat/completions", 200)] * 2
                              + [line(f"GET /v1/x{n}", 404) for n in range(4)] + [line("POST /v1/chat/completions", 503)], 3)
            admin = write("a", "all-flags", "admin", [line(f"GET /api/v1/admin/r{n}", 200) for n in range(400)]
                          + [line("GET /api/v1/admin/keys", 200)], 0, found)
            quiet = write("q", "all-flags", "admin", [line(f"GET /api/v1/admin/r{n}", 200) for n in range(400)], 0)
            shipped = write("s", "shipped", "admin", [line("GET /api/v1/admin/keys", 200)], 0, found)
            original, floors, musts = dast.EXCEPTIONS, dast.MIN_ROUTES_REACHED, dast.MUST_ANSWER_2XX
            (Path(temporary) / "exceptions.yaml").write_text(ACCEPTED)
            dast.EXCEPTIONS = str(Path(temporary) / "exceptions.yaml")
            dast.MIN_ROUTES_REACHED = {"shipped": 0.1, "all-flags": 0.55}
            dast.MUST_ANSWER_2XX = {"shipped": (), "all-flags": ("POST /v1/chat/completions", "GET /api/v1/admin/keys")}
            try:
                dast.judge_reports([inference, admin])
                with self.assertRaisesRegex(dast.ScanError, "is accepted but ZAP did not report it"):
                    dast.judge_reports([inference, quiet])
                with self.assertRaisesRegex(dast.ScanError, "only"):
                    dast.judge_reports([inference, write("few", "all-flags", "admin", [line("GET /api/v1/admin/keys", 200)], 0, found)])
                with self.assertRaisesRegex(dast.ScanError, "imported"):
                    dast.judge_reports([inference, write("short", "all-flags", "admin", [line(f"GET /api/v1/admin/r{n}", 200) for n in range(400)]
                                                         + [line("GET /api/v1/admin/keys", 200)], 0, found, imported=10)])
                for directories in ([admin], [admin, admin], [inference, shipped]):
                    with self.assertRaisesRegex(dast.ScanError, "not both passes of one profile"):
                        dast.judge_reports(directories)
            finally:
                dast.EXCEPTIONS, dast.MIN_ROUTES_REACHED, dast.MUST_ANSWER_2XX = original, floors, musts

    def test_coverage_and_panic_evidence(self):
        self.assertEqual(dast.imported("Number of Imported URLs: 964\nTotal of 964 URLs"), 964)
        self.assertEqual(dast.imported("Number of Imported URLs: 201\nx\nNumber of Imported URLs: 748\n"), 949)
        self.assertIsNone(dast.imported("ZAP failed to import"))
        # A pass that imported nothing is not hidden by the other.
        self.assertIsNone(dast.imported("Number of Imported URLs: 201\nNumber of Imported URLs: 0\n"))
        for line in ('{"level":"ERROR","msg":"panic in request","error":"index out of range"}', "x\npanic: runtime error\n", "goroutine 17 [running]:"):
            self.assertTrue(dast.PANIC.search(line), line)
        # The emergency stop is a feature named panic, not a crash.
        self.assertIsNone(dast.PANIC.search('{"msg":"audit","action":"panic.engage"} gateway_panic'))

    def test_database_must_be_the_owned_one_on_loopback(self):
        database = dast.Database("postgres://gateway:secret@127.0.0.1:55432/gateway?sslmode=disable", "abc123")
        self.assertEqual(database.url, "postgres://gateway:secret@127.0.0.1:55432/dast_abc123?sslmode=disable")
        for url in ("postgres://u:p@db.example.com:5432/gateway", "mysql://u:p@127.0.0.1:3306/x", "postgres://u:p@127.0.0.1/gateway"):
            with self.assertRaisesRegex(dast.ScanError, "owned PostgreSQL on loopback"):
                dast.Database(url, "abc123")


if __name__ == "__main__":
    unittest.main()
