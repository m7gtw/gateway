#!/usr/bin/env python3
"""scripts/check-docs-coverage.py fails on an undocumented parameter.

A scratch tree (scripts/parameter_gate_fixture.py) where every parameter is
explained passes; each surface then gets one parameter the guide does not
explain and must report exactly it; showing a key only in a YAML example, in
a bare list or on a page the site does not publish is not documenting it;
an exception accepts a gap and fails once stale; --report never fails; and
the real repository is read in well under the fast gate's budget. Offline.
"""
import contextlib
import importlib.util
import io
from pathlib import Path
import sys
import time
import unittest

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "scripts"))
import parameter_gate_fixture as fx  # noqa: E402

spec = importlib.util.spec_from_file_location("check_docs_coverage", ROOT / "scripts/check-docs-coverage.py")
coverage = importlib.util.module_from_spec(spec)
spec.loader.exec_module(coverage)

GUIDE = "docs/configuration.md"
CONFIG = "internal/config/config.go"
NEW_KEY = fx.replace('ReadTimeout string `yaml:"read_timeout"`', 'ReadTimeout string `yaml:"read_timeout"`\n\t\tIdleTimeout string `yaml:"idle_timeout"`')


class CheckDocsCoverage(unittest.TestCase):
    def gaps(self, changes=None, exceptions=()):
        gaps, stale, _ = coverage.check(fx.tree(self, changes), list(exceptions))
        return sorted(gaps), stale

    def test_a_documented_tree_passes(self):
        self.assertEqual(self.gaps(), ([], []))

    def test_each_surface_reports_its_undocumented_parameter(self):
        cases = {
            "yaml key": ({CONFIG: NEW_KEY}, ("yaml", "server.idle_timeout")),
            "yaml key of a list element": ({CONFIG: fx.replace('ID      string `yaml:"id"`', 'ID      string `yaml:"id"`\n\t\tTimeout string `yaml:"timeout"`')},
                                           ("yaml", "models[].timeout")),
            "variable read by the code": ({"cmd/gateway/main.go": fx.append('var drain = os.Getenv("GATEWAY_DRAIN_DELAY")\n')}, ("env", "GATEWAY_DRAIN_DELAY")),
            "variable named by the shipped YAML": ({"config/gateway.yaml": fx.append("  key_env: GATEWAY_CACHE_KEY\n")}, ("env", "GATEWAY_CACHE_KEY")),
            "digit-bearing key in a list item": ({"config/gateway.yaml": fx.append("keys:\n  - id: app\n    sha256_env: GATEWAY_APP_SHA256\n")}, ("env", "GATEWAY_APP_SHA256")),
            "flow mapping": ({"config/gateway.yaml": fx.append("keys: [{id: app, sha256_env: GATEWAY_FLOW_SHA256}]\n")}, ("env", "GATEWAY_FLOW_SHA256")),
            "the Helm copy of the YAML": ({"deploy/helm/gateway/files/gateway.yaml": lambda _: "admin:\n  scim_token_sha256_env: GATEWAY_SCIM_HASH\n"}, ("env", "GATEWAY_SCIM_HASH")),
            "the offline bundle's YAML": ({"deploy/offline/gateway.yaml": lambda _: "providers:\n  - api_key_env: GATEWAY_OFFLINE_KEY\n"}, ("env", "GATEWAY_OFFLINE_KEY")),
            "helm value": ({"deploy/helm/gateway/values.schema.json": fx.replace('"maxSurge": {"type": "integer"}', '"maxSurge": {"type": "integer"}, "maxUnavailable": {"type": "integer"}')},
                           ("helm", "rollout.maxUnavailable")),
            "admin route": ({"api/openapi.yaml": fx.replace("components:\n", "  /api/v1/admin/teams:\n    get:\n      description: Lists the teams.\n      responses:\n        '200': {description: ok}\ncomponents:\n", )},
                            ("api", "/api/v1/admin/teams")),
            "admin query parameter": ({"api/openapi.yaml": fx.replace("        - name: team\n", "        - {name: cursor, in: query, schema: {type: string}}\n        - name: team\n")},
                                      ("api-query", "GET /api/v1/admin/models ?cursor")),
        }
        for label, (changes, gap) in cases.items():
            with self.subTest(label):
                self.assertEqual(self.gaps(changes), ([gap], []))

    def test_an_explaining_line_is_required(self):
        # The key appears, but nothing says what it is.
        shown = {
            "only in a YAML example": "```yaml\nserver:\n  idle_timeout: 1m\n```\n",
            "in a bare list": "- `server.idle_timeout`\n",
            "in a table row of names only": "| `server.idle_timeout` | `1m` |\n",
            "as a value in a reference row": "| `server.read_timeout` | `1m` | `server.idle_timeout` |\n",
            "on a page the site does not publish": "",
        }
        for label, text in shown.items():
            with self.subTest(label):
                self.assertEqual(self.gaps({CONFIG: NEW_KEY, GUIDE: fx.append(text)}), ([("yaml", "server.idle_timeout")], []))
        explained = {
            "whole path": "`server.idle_timeout` closes an idle keep-alive connection.\n",
            "path with list marks": "`server.idle_timeout: 1m` closes an idle keep-alive connection.\n",
            "own key in a section that names its block": "\n## The `server` block\n\n| `idle_timeout` | `1m` | Closes an idle keep-alive connection |\n",
            "reference row: key, default and range": "| `server.idle_timeout` | `1m` | `1s`–`30m` |\n",
            "placeholder for the block": "| `<block>.idle_timeout` | `1m` | Closes an idle keep-alive connection |\n",
            "sibling shorthand": "`server.read_timeout/idle_timeout` bound the request read and an idle connection.\n",
        }
        for label, text in explained.items():
            with self.subTest(label):
                self.assertEqual(self.gaps({CONFIG: NEW_KEY, GUIDE: fx.append(text)}), ([], []))

    def test_a_bare_key_needs_its_block_in_the_same_section(self):
        # `strategy` is explained in the section whose YAML example shows
        # `routing:`; anywhere else the same bare key documents nothing.
        cases = {
            "on another page": {GUIDE: fx.replace("- `strategy` picks how the gateway orders the targets.\n", ""),
                                "docs/feature-flags.md": fx.append("\n- `strategy` picks how the gateway orders the targets.\n")},
            "under another heading of the same page": {GUIDE: fx.replace("- `strategy` picks how the gateway orders the targets.\n",
                                                                         "## Elsewhere\n\n- `strategy` picks how the gateway orders the targets.\n")},
            # A block named in prose names no block: only headings, table
            # first cells and YAML examples do.
            "parent only in prose": {GUIDE: fx.replace("- `strategy` picks how the gateway orders the targets.\n", ""),
                                     "docs/feature-flags.md": fx.append("\n## Routing\n\nKeys of `models[].routing`:\n\n- `strategy` picks how the gateway orders the targets.\n")},
            "parent only as a value in prose": {GUIDE: fx.replace("- `strategy` picks how the gateway orders the targets.\n", ""),
                                                "docs/feature-flags.md": fx.append("\n## Events\n\nThe event carries `routing` and more.\n\n- `strategy` picks how the gateway orders the targets.\n")},
        }
        for label, changes in cases.items():
            with self.subTest(label):
                self.assertEqual(self.gaps(changes), ([("yaml", "models[].routing.strategy")], []))
        named = {
            "heading": "\n## The `models[].routing` block\n\n- `strategy` picks how the gateway orders the targets.\n",
            "table first cell": "\n## Routing\n\n| Key | What it does |\n| --- | --- |\n| `models[].routing.weights` | Shares of traffic per target |\n| `strategy` | Picks how the gateway orders the targets |\n",
            "YAML example": "\n## Routing\n\n```yaml\nmodels:\n  - routing:\n      strategy: ordered\n```\n\n- `strategy` picks how the gateway orders the targets.\n",
        }
        for label, text in named.items():
            with self.subTest("named by " + label):
                changes = {GUIDE: fx.replace("- `strategy` picks how the gateway orders the targets.\n", ""), "docs/feature-flags.md": fx.append(text)}
                self.assertEqual(self.gaps(changes), ([], []))

    def test_a_shared_parent_name_needs_its_dotted_tail(self):
        # Two blocks end in `limits`: a bare `burst` line under a heading
        # naming just `limits` cannot say which one it explains.
        both = fx.replace('ID      string `yaml:"id"`', 'ID      string `yaml:"id"`\n\t\tLimits  struct {\n\t\t\tBurst int `yaml:"burst"`\n\t\t} `yaml:"limits"`')
        server = fx.replace('ReadTimeout string `yaml:"read_timeout"`', 'ReadTimeout string `yaml:"read_timeout"`\n\t\tLimits      struct {\n\t\t\tBurst int `yaml:"burst"`\n\t\t} `yaml:"limits"`')
        config = lambda t: server(both(t))
        explained = "`models[].limits.burst` caps a model's burst of requests.\n"
        vague = {CONFIG: config, GUIDE: fx.append(explained + "\n## The `limits` block\n\n- `burst` caps the burst of requests.\n")}
        self.assertEqual(self.gaps(vague), ([("yaml", "server.limits.burst")], []))
        dotted = {CONFIG: config, GUIDE: fx.append(explained + "\n## The `server.limits` block\n\n- `burst` caps the burst of requests.\n")}
        self.assertEqual(self.gaps(dotted), ([], []))

    def test_a_meta_page_credits_nothing(self):
        # configuration-parity.md and parameter-registry.md list parameters
        # across domains; a key only they explain is not documented.
        nav = fx.replace('items: ["configuration"]', 'items: ["configuration", "configuration-parity"]')
        meta = {"docs-site/navigation.mjs": nav, CONFIG: NEW_KEY,
                "docs/configuration-parity.md": lambda _: "# Where\n\n| `server.idle_timeout` | YAML | Boot setting with a rollout |\n"}
        self.assertEqual(self.gaps(meta), ([("yaml", "server.idle_timeout")], []))

    def test_routes_are_named_per_method_and_literals_stay_literal(self):
        # A route with GET and PUT named only with GET misses PUT.
        two = {"api/openapi.yaml": fx.replace("  /api/v1/admin/models:\n    get:\n",
                                              "  /api/v1/admin/models:\n    put:\n      description: Replaces the models.\n      responses:\n        '200': {description: ok}\n    get:\n")}
        gaps, _ = self.gaps(two)
        self.assertEqual(gaps, [("api", "/api/v1/admin/models")])
        listed = dict(two, **{GUIDE: fx.append("`GET`, `PUT` and `DELETE /api/v1/admin/models` read and replace the list of models.\n")})
        self.assertEqual(self.gaps(listed), ([], []))
        # /features/{id} named only as the literal sibling route /features/search.
        sibling = {"api/openapi.yaml": fx.replace("  /api/v1/admin/models:\n",
                                                  "  /api/v1/admin/features/search:\n    get:\n      description: Searches flags.\n      responses:\n        '200': {description: ok}\n  /api/v1/admin/models:\n"),
                   GUIDE: lambda t: t.replace("`PUT /api/v1/admin/features/semantic_cache` overrides one flag from the console or a script.\n",
                                              "`GET /api/v1/admin/features/search` searches the flags from the console or a script.\n")}
        gaps, _ = self.gaps(sibling)
        self.assertEqual(gaps, [("api", "/api/v1/admin/features/{id}")])

    def test_a_route_without_a_reference_description_is_reported(self):
        gaps, _ = self.gaps({"api/openapi.yaml": fx.replace("      description: Override a runtime-mutable feature.\n", "")})
        self.assertEqual(gaps, [("api", "/api/v1/admin/features/{id}")])
        open_gaps, _, _ = coverage.check(fx.tree(self, {"api/openapi.yaml": fx.replace("      description: Override a runtime-mutable feature.\n", "")}), [])
        self.assertIn("no description in the reference for PUT", open_gaps[("api", "/api/v1/admin/features/{id}")]["note"])

    def test_a_query_parameter_counts_only_on_a_page_naming_its_route(self):
        moved = {GUIDE: fx.replace("`GET /api/v1/admin/models` lists the models; `?team=` narrows the list to one team.\n",
                                    "`GET /api/v1/admin/models` lists the models for the console.\n"),
                 "docs/feature-flags.md": fx.append("\n`?team=` narrows a list to one team.\n")}
        self.assertEqual(self.gaps(moved), ([("api-query", "GET /api/v1/admin/models ?team")], []))

    def test_tests_comments_and_the_test_harness_are_not_parameters(self):
        # GATEWAY_FROM_A_TEST (a _test.go file), GATEWAY_IN_A_COMMENT,
        # GATEWAY_TEST_* and a commented-out *_env key are in the clean tree.
        self.assertEqual(self.gaps(), ([], []))

    def test_exceptions_accept_exact_gaps_and_fail_when_stale(self):
        accepted = [("yaml", ["server.idle_timeout"], "a test reason")]
        self.assertEqual(self.gaps({CONFIG: NEW_KEY}, accepted), ([], []))
        _, stale = self.gaps({}, accepted)
        self.assertEqual(len(stale), 1)
        self.assertIn("server.idle_timeout", stale[0])
        _, stale = self.gaps({CONFIG: NEW_KEY}, [("yaml", ["server.idle_timeout"], " ")])
        self.assertTrue(any("without a statement" in s for s in stale), stale)
        # An exception of another surface does not accept the gap.
        gaps, stale = self.gaps({CONFIG: NEW_KEY}, [("helm", ["server.idle_timeout"], "wrong surface")])
        self.assertEqual(gaps, [("yaml", "server.idle_timeout")])
        self.assertEqual(len(stale), 1)

    def test_report_mode_never_fails_and_the_gate_does(self):
        root = fx.tree(self, {CONFIG: NEW_KEY})
        original = coverage.check
        coverage.check = lambda: original(root, [])
        self.addCleanup(setattr, coverage, "check", original)
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            self.assertEqual(coverage.main(["--report"]), 0)
            self.assertEqual(coverage.main([]), 1)
            self.assertEqual(coverage.main(["--bogus"]), 2)
            self.assertEqual(coverage.main(["--summary"]), 2)
            self.assertEqual(coverage.main(["--report", "--summary"]), 0)
        self.assertIn("docs coverage (report only): 1 gap(s): yaml 1/7, env 0/2, helm 0/2, api 0/2, api-query 0/2", out.getvalue())
        self.assertIn("server.idle_timeout", out.getvalue())
        self.assertIn("[yaml] 1 gap(s) of 7 checked", out.getvalue())
        self.assertIn("server.idle_timeout", err.getvalue())

    def test_a_source_that_reads_little_stops_the_gate(self):
        # The gate itself checks, on the real repository, that every source
        # still reads about what it held; less means a format change.
        low = {surface: 0 for surface in coverage.FLOORS}
        with self.assertRaises(SystemExit):
            coverage.ps.require_floors("test", low, coverage.FLOORS)
        coverage.ps.require_floors("test", dict(coverage.FLOORS), coverage.FLOORS)


if __name__ == "__main__":
    unittest.main()
