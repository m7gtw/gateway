#!/usr/bin/env python3
"""scripts/parameter_sources.py reads the sources of truth correctly.

The three parameter gates are only as good as their readers. These tests pin
the Go type reader to the configuration inventory's own Go extractor (the
same key count on the real structs as configuration_inventory_test.go
asserts), the walk's rules on a synthetic package, the YAML subset reader on
the constructs api/openapi.yaml uses, and the guide's notion of an explaining
line. Offline, a fraction of a second.
"""
from pathlib import Path
import re
import sys
import unittest

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "scripts"))
import parameter_gate_fixture as fx  # noqa: E402
import parameter_sources as ps  # noqa: E402


class GoStructs(unittest.TestCase):
    def test_the_real_walk_matches_the_inventory_extractor(self):
        # configuration_inventory_test.go fails unless its Go AST walk of
        # internal/config yields this many keys; the Python walk must agree.
        go = (ROOT / "internal/config/configuration_inventory_test.go").read_text(encoding="utf-8")
        expected = int(re.search(r"len\(current\) != (\d+)", go).group(1))
        keys = ps.yaml_paths()
        self.assertEqual(len(keys), expected)
        self.assertEqual(len({k.path for k in keys}), expected)
        self.assertIn("storage.database.auto_migrate", {k.path for k in keys})

    def test_walk_rules(self):
        keys = {k.path: k for k in ps.yaml_paths(fx.tree(self))}
        self.assertEqual(sorted(keys), ["branding", "cache_backend", "cache_backend.url_env", "features", "models", "models[].id",
                                        "models[].routing", "models[].routing.strategy", "server", "server.read_timeout"])
        # Inline embedding flattens; unexported, untagged and yaml:"-" fields,
        # test files and types inside comments are not keys.
        self.assertEqual(keys["branding"].owner, "Inline")
        self.assertTrue(keys["features"].terminal)
        self.assertFalse(keys["models[].routing"].terminal)
        self.assertEqual((keys["models[].id"].owner, keys["models[].id"].file), ("Model", "internal/config/config.go"))

    def test_an_embedded_field_without_inline_and_a_multi_name_field(self):
        root = fx.tree(self, {"internal/config/config.go": fx.replace(
            "\tInline   `yaml:\",inline\"`\n",
            "\tInline   `yaml:\",inline\"`\n\tCacheConfig\n\tA, B string `yaml:\"pair\"`\n\tMeta map[string][]*Model `yaml:\"meta\"`\n")})
        paths = [k.path for k in ps.yaml_paths(root)]
        self.assertNotIn("url_env", paths)
        self.assertEqual(paths.count("pair"), 1)
        self.assertIn("meta{}[].routing.strategy", paths)

    def test_a_recursive_type_stops_the_walk(self):
        root = fx.tree(self, {"internal/config/config.go": fx.replace("\tBranding string `yaml:\"branding\"`\n", "\tSelf *Inline `yaml:\"self\"`\n")})
        with self.assertRaises(SystemExit):
            ps.yaml_paths(root)


class YAMLSubset(unittest.TestCase):
    def test_the_constructs_of_the_openapi_document(self):
        text = """\
# a comment
a: 1
'quoted key': "x: y"
/v1beta/models/{model}:generateContent:
  get: {summary: 'it''s', tags: [A, "B, C"], nested: {x: [1, {y: 2}]}}
list:
- name: first
  in: query
- {name: second, in: path}
- plain
block: |
  line one
  line two
folded: >-
  one
  two
flow: {description: The source's own units, ok: true,
  more: [a, b]}
anchored: &id001
- one
- two
alias: *id001
plain: a value
  that continues
empty:
after: 'single
  quoted over lines'
"""
        doc = ps.read_yaml(text)
        self.assertEqual(doc["a"], "1")
        self.assertEqual(doc["quoted key"], "x: y")
        self.assertEqual(doc["/v1beta/models/{model}:generateContent"]["get"],
                         {"summary": "it's", "tags": ["A", "B, C"], "nested": {"x": ["1", {"y": "2"}]}})
        self.assertEqual(doc["list"], [{"name": "first", "in": "query"}, {"name": "second", "in": "path"}, "plain"])
        self.assertEqual(doc["block"], "line one line two")
        self.assertEqual(doc["folded"], "one two")
        self.assertEqual(doc["flow"], {"description": "The source's own units", "ok": "true", "more": ["a", "b"]})
        self.assertEqual(doc["alias"], ["one", "two"])
        self.assertEqual(doc["plain"], "a value that continues")
        self.assertIsNone(doc["empty"])
        self.assertEqual(doc["after"], "single quoted over lines")

    def test_the_real_openapi_document(self):
        doc = ps.openapi()
        self.assertGreater(len(ps.admin_operations(doc)), 400)
        feature = doc["paths"]["/api/v1/admin/features/{id}"]
        self.assertEqual(feature["put"]["operationId"], "setFeatureOverride")
        self.assertEqual(feature["parameters"][0]["in"], "path")


class Guide(unittest.TestCase):
    def test_an_explaining_line(self):
        text = "\n".join([
            "| `a.b` | `1s` | How long it waits |",
            "| `c.d` | `1s` |",
            "- `e`",
            "```yaml",
            "`f` is in a fence, with words around it",
            "```",
            "`g=1` sets [the g link](x.md) for every team.",
            "~~~",
            "`h` in a tilde fence with words",
            "~~~",
        ])
        spans = [s for s, _ in ps.explained_spans(text)]
        self.assertEqual(spans, ["a.b", "1s", "g=1"])
        self.assertEqual(ps.span_names("g=1"), {"g=1", "g"})
        self.assertEqual(ps.span_names("?team="), {"?team=", "?team", "team"})
        self.assertEqual(ps.span_names("rollout.maxSurge/maxUnavailable"),
                         {"rollout.maxSurge/maxUnavailable", "rollout.maxSurge", "rollout.maxUnavailable"})
        self.assertEqual(ps.span_names("/api/v1/admin/a/b"), {"/api/v1/admin/a/b"})

    def test_key_forms_a_page_may_use(self):
        guide = ps.Guide({"docs/a.md": "\n".join([
            "| `ingress.hosts[].paths[].pathType` | `Prefix` | `Prefix` or `Exact` |",
            "| `cost.margins.<provider>.percent` | `0` | Margin added after the discount |",
            "| `<queue>.max_attempts` | `5` | Attempts before the dead letter |",
        ])})
        self.assertTrue(guide.key_documented("ingress.hosts.paths.pathType"))
        self.assertTrue(guide.key_documented("cost.margins{}.percent"))
        self.assertTrue(guide.key_documented("durable_queues.log_delivery.max_attempts"))
        self.assertFalse(guide.key_documented("cost.margins{}.fixed_usd"))
        self.assertFalse(guide.key_documented("ingress.hosts.paths.path"))

    def test_a_fence_closes_only_without_an_info_string(self):
        # CommonMark: ```text inside a ``` fence is content, and a fence
        # closes with the same character, at least as long.
        text = "\n".join([
            "```",
            "```text",
            "`a` is still inside the fence, with words",
            "## Not a heading",
            "```",
            "`b` is outside the fence, with words",
            "````md",
            "```",
            "`c` is inside the longer fence, with words",
            "~~~",
            "`d` is inside, a tilde does not close backticks",
            "`````",
            "`e` is outside again, with words",
        ])
        self.assertEqual([s for s, _ in ps.explained_spans(text)], ["b", "e"])
        self.assertEqual(max(ps.page_sections(text)), 0)
        self.assertEqual((ps.fence_marker("```yaml", None), ps.fence_marker("```yaml", "```"), ps.fence_marker("```", "```")), ("```", False, None))

    def test_block_heads_come_from_headings_first_cells_and_yaml(self):
        def documented(lines, path, tail=1):
            return ps.Guide({"docs/a.md": "\n".join(lines)}).key_documented(path, tail)
        row = "| `mode` | `on` | How the block behaves |"
        self.assertTrue(documented(["## The `cache` block", "", row], "cache.mode"))
        self.assertTrue(documented(["## Cache", "", "| `cache.size` | `1` | How many entries fit |", row], "cache.mode"))
        self.assertTrue(documented(["## Cache", "", "```yaml", "cache:", "  mode: on", "```", "", "- `mode` sets how the block behaves."], "cache.mode"))
        # A block named in prose or in another section names nothing here.
        self.assertFalse(documented(["## Cache", "", "Keys of `cache`:", "", row], "cache.mode"))
        self.assertFalse(documented(["## The `cache` block", "", "## Other", "", row], "cache.mode"))
        # A shared parent name: the gate asks for its dotted tail.
        self.assertEqual(ps.parent_tail_lengths(["quotas.policies[].disabled", "content_capture.policies[].mode", "models[].id"]),
                         {"quotas.policies[].disabled": 2, "content_capture.policies[].mode": 2, "models[].id": 1})
        self.assertFalse(documented(["## The `policies` block", "", row], "quotas.policies[].mode", 2))
        self.assertFalse(documented(["| `policies.mode` | `on` | How the block behaves |"], "quotas.policies[].mode", 2))
        self.assertTrue(documented(["| `quotas.policies.mode` | `on` | How the block behaves |"], "quotas.policies[].mode", 2))
        self.assertTrue(documented(["| `policies.mode` | `on` | How the block behaves |"], "content.policies[].mode"))
        self.assertTrue(documented(["## The `quotas.policies[]` block", "", row], "quotas.policies[].mode", 2))
        self.assertTrue(documented(["## Policies", "", "| `quotas.policies[].tpm` | none | Tokens per minute for the subject |", row], "quotas.policies[].mode", 2))
        # A top-level block shares its name with the tail of a nested one
        # (agents and public_hub.agents): only a chain that names it from
        # the top documents it; a nested block still takes a longer chain.
        id_row = "| `id` | none | The entry's identifier |"
        nested = ["## Hub", "", "```yaml", "public_hub:", "  agents:", "    - id: a", "```", "", id_row]
        self.assertFalse(documented(nested, "agents[].id"))
        self.assertFalse(documented(["## The `public_hub.agents[]` block", "", id_row], "agents[].id"))
        self.assertFalse(documented(["## The `public_hub.agents[]` block", "", id_row], "public.agents[].id", 2))
        self.assertTrue(documented(["## The `agents[]` block", "", id_row], "agents[].id"))
        self.assertTrue(documented(["## Agents", "", "```yaml", "agents:", "  - id: a", "```", "", id_row], "agents[].id"))
        self.assertTrue(documented(nested, "public_hub.agents[].id"))
        self.assertTrue(documented(["## The `x.models.routing` block", "", row], "models[].routing.mode"))

    def test_only_published_pages(self):
        pages = ps.guide_pages(fx.tree(self))
        self.assertEqual(sorted(pages), ["docs/configuration.md", "docs/feature-flags.md"])
        self.assertGreater(len(ps.guide_pages()), 150)

    def test_exceptions(self):
        gaps = {("yaml", "a"): {}, ("yaml", "b"): {}}
        open_gaps, stale = ps.apply_exceptions(gaps, [("yaml", ["a", "c"], "why")])
        self.assertEqual(list(open_gaps), [("yaml", "b")])
        self.assertEqual(len(stale), 1)
        self.assertIn("'c'", stale[0])


if __name__ == "__main__":
    unittest.main()
