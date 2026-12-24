#!/usr/bin/env python3
"""scripts/check-config-parity.py fails on a YAML key the API or the console lacks.

A scratch tree (scripts/parameter_gate_fixture.py) where every YAML key is in
the API contract and the console passes; a new key in neither is reported on
both sides; each way of being present (registry definition, the OpenAPI
schema named as the Go struct, a property under the same parent key, a
console file naming the key with its parent) is proven alone; tests and
names out of context do not count; exceptions accept exact gaps and fail
when stale; the real repository is read fast. Offline.
"""
import contextlib
import importlib.util
import io
import json
import shutil
import subprocess
from pathlib import Path
import sys
import tempfile
import time
import unittest

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "scripts"))
import parameter_gate_fixture as fx  # noqa: E402

spec = importlib.util.spec_from_file_location("check_config_parity", ROOT / "scripts/check-config-parity.py")
parity = importlib.util.module_from_spec(spec)
spec.loader.exec_module(parity)

CONFIG = "internal/config/config.go"
# A new key of the cache block, cache_backend.pool_size (CacheConfig).
NEW_KEY = fx.replace('URLEnv string `yaml:"url_env"`', 'URLEnv string `yaml:"url_env"`\n\tPoolSize int `yaml:"pool_size"`')
GAPS = [("api", "cache_backend.pool_size"), ("console", "cache_backend.pool_size")]


class CheckConfigParity(unittest.TestCase):
    def gaps(self, changes=None, exceptions=()):
        gaps, stale, _ = parity.check(fx.tree(self, changes), list(exceptions), environ={})
        return sorted(gaps), stale

    def test_a_tree_in_parity_passes(self):
        self.assertEqual(self.gaps(), ([], []))

    def test_a_key_in_neither_side_is_reported_on_both(self):
        self.assertEqual(self.gaps({CONFIG: NEW_KEY}), (GAPS, []))

    def test_each_way_of_being_present(self):
        api_by_owner = {"api/openapi.yaml": fx.append("    CacheConfig:\n      type: object\n      properties:\n        pool_size: {type: integer}\n")}
        api_by_parent = {"api/openapi.yaml": fx.replace("        url_env: {type: string}\n", "        url_env: {type: string}\n        pool_size: {type: integer}\n")}
        console = {"web/src/settings.ts": fx.append("export const pool = (s: Settings) => s.cache_backend?.pool_size;\n")}
        registry = {"web/src/parameterCatalog.generated.json": lambda _: json.dumps({"version": 1, "parameters": [
            {"key": "server.read_timeout", "group": "server"}, {"key": "cache_backend.pool_size", "group": "cache"}]})}
        api_by_role = {"api/openapi.yaml": fx.append("    CacheEnvelope:\n      type: object\n      properties:\n        effective:\n          type: object\n          properties:\n            pool_size: {type: integer}\n")}
        api_by_other_name = {"api/openapi.yaml": fx.append("    Cachet:\n      type: object\n      properties:\n        pool_size: {type: integer}\n")}
        cases = {
            "OpenAPI schema named as the Go struct": (api_by_owner, [GAPS[1]]),
            "OpenAPI schema named as the Go struct with a role, nested": (api_by_role, [GAPS[1]]),
            "OpenAPI schema whose name only starts with the same letters": (api_by_other_name, GAPS),
            "OpenAPI property under the same parent key": (api_by_parent, [GAPS[1]]),
            "console file naming the key and its parent": (console, [GAPS[0]]),
            "typed registry definition (both sides)": (registry, []),
        }
        for label, (changes, expected) in cases.items():
            with self.subTest(label):
                self.assertEqual(self.gaps({CONFIG: NEW_KEY, **changes}), (expected, []))

    def test_names_out_of_context_do_not_count(self):
        cases = {
            # The console names the key, but never with the block that holds it.
            "console key without its parent": {"web/src/Other.tsx": fx.append("const pool_size = 4;\n")},
            # Only a console test names it.
            "console test file": {"web/src/settings.test.ts": fx.append("const x = { cache_backend: { pool_size: 1 } };\n")},
            # The API has the key under another block.
            "API property under another parent": {"api/openapi.yaml": fx.replace("            strategy: {type: string, enum: [ordered, weighted]}\n",
                                                                                 "            strategy: {type: string, enum: [ordered, weighted]}\n            pool_size: {type: integer}\n")},
        }
        for label, changes in cases.items():
            with self.subTest(label):
                self.assertEqual(self.gaps({CONFIG: NEW_KEY, **changes}), (GAPS, []))

    def test_the_console_must_use_the_field(self):
        # Declarations, examples, comments and strings name a key without
        # reading or writing it: each leaves the console gap open.
        cases = {
            "a TypeScript type": {"web/src/Pool.tsx": fx.append("type Pool = { cache_backend: { pool_size: number } };\nexport const cache_backend = 1;\n")},
            "an interface": {"web/src/Pool.tsx": fx.append("interface Pool { pool_size: number }\nexport const cache_backend = 1;\n")},
            "a comment": {"web/src/Pool.tsx": fx.append("// cache_backend.pool_size is set in YAML\nexport const x = 1;\n")},
            "a string literal": {"web/src/Pool.tsx": fx.append("export const help = 'cache_backend: {pool_size: 4}';\n")},
            "the API types": {"web/src/api.ts": fx.append("export const read = (c: any) => c.cache_backend.pool_size;\n")},
            "the endpoint explorer's examples": {"web/src/endpointReference.ts": fx.append("export const ex = (c: any) => c.cache_backend.pool_size;\n")},
            "a *Types.ts module": {"web/src/CacheTypes.ts": fx.append("export const ex = (c: any) => c.cache_backend.pool_size;\n")},
        }
        for label, changes in cases.items():
            with self.subTest(label):
                self.assertEqual(self.gaps({CONFIG: NEW_KEY, **changes}), (GAPS, []))
        used = {"web/src/Pool.tsx": fx.append("export const pool = (c: any) => c.cache_backend?.pool_size;\n")}
        self.assertEqual(self.gaps({CONFIG: NEW_KEY, **used}), ([GAPS[0]], []))
        form = {"web/src/Pool.tsx": fx.append("export const body = (cache_backend: any, n: number) => ({ ...cache_backend, pool_size: n });\n")}
        self.assertEqual(self.gaps({CONFIG: NEW_KEY, **form}), ([GAPS[0]], []))

    def test_a_key_is_found_through_the_struct_that_embeds_it(self):
        # Keys of an inline-embedded struct are matched through the
        # embedding struct's schema family as well (NamedOIDCProvider ->
        # NamedOIDCTrust in the real contract).
        embed = {CONFIG: fx.replace("type Inline struct {\n\tBranding string `yaml:\"branding\"`\n}",
                                    "type Inline struct {\n\tBranding string `yaml:\"branding\"`\n\tPolicy `yaml:\",inline\"`\n}\n\ntype Policy struct {\n\tMotto string `yaml:\"motto\"`\n}"),
                 "web/src/settings.ts": fx.append("export const motto = (c: any) => c.motto;\n")}
        self.assertEqual(self.gaps(embed), ([("api", "motto")], []))
        schema = {"api/openapi.yaml": fx.append("    InlineView:\n      type: object\n      properties:\n        motto: {type: string}\n")}
        self.assertEqual(self.gaps({**embed, **schema}), ([], []))

    def test_a_list_element_key_is_found_through_its_struct_schema(self):
        # models[].id: the Model schema (named as the Go struct) has id.
        new = fx.replace('ID      string `yaml:"id"`', 'ID      string `yaml:"id"`\n\t\tWeight int `yaml:"weight"`')
        self.assertEqual(self.gaps({CONFIG: new}), ([("api", "models[].weight"), ("console", "models[].weight")], []))
        schema = fx.replace("        id: {type: string, description: 'The alias: what clients call'}\n",
                            "        id: {type: string, description: 'The alias: what clients call'}\n        weight: {type: integer}\n")
        self.assertEqual(self.gaps({CONFIG: new, "api/openapi.yaml": schema}), ([("console", "models[].weight")], []))

    def test_exceptions_accept_exact_gaps_and_fail_when_stale(self):
        accepted = [("console", ["cache_backend.pool_size"], "a test reason"), ("api", ["cache_backend.pool_size"], "a test reason")]
        self.assertEqual(self.gaps({CONFIG: NEW_KEY}, accepted), ([], []))
        _, stale = self.gaps({}, accepted)
        self.assertEqual(len(stale), 2)
        gaps, stale = self.gaps({CONFIG: NEW_KEY}, [("api", ["cache_backend"], "a container is not a gap")])
        self.assertEqual(gaps, GAPS)
        self.assertEqual(len(stale), 1)

    def test_the_baseline_is_a_ratchet(self):
        root = fx.tree(self, {CONFIG: NEW_KEY})
        known = {"api": ["cache_backend.pool_size"], "console": ["cache_backend.pool_size"]}
        # Listed gaps pass.
        self.assertEqual(parity.check(root, [], known, environ={})[:2], ({}, []))
        # A gap not listed fails.
        gaps, stale, _ = parity.check(root, [], {"api": ["cache_backend.pool_size"]}, environ={})
        self.assertEqual(sorted(gaps), [GAPS[1]])
        # A listed path that is no longer a gap fails: the list only shrinks.
        _, stale, _ = parity.check(fx.tree(self), [], known, environ={})
        self.assertEqual(len(stale), 2)
        self.assertTrue(all("only shrinks" in s for s in stale), stale)
        # An excepted gap listed in the baseline too is stale there.
        _, stale, _ = parity.check(root, [("api", ["cache_backend.pool_size"], "why")], known, environ={})
        self.assertEqual(len(stale), 1)

    ONE = '{\n "api": [\n  "cache_backend.pool_size"\n ],\n "console": [\n  "cache_backend.pool_size"\n ]\n}\n'
    TWO = ONE.replace('"cache_backend.pool_size"\n ],\n "console"', '"cache_backend.pool_size",\n  "cache_backend.weight"\n ],\n "console"')

    def repo(self, files, subdir=None):
        """A scratch git repository holding the fixture tree, committed once;
        with subdir, the tree sits in that directory of the repository, as
        a gateway/ directory of a monorepo would, and that directory is returned."""
        root = fx.tree(self, files)
        top = root
        if subdir:
            top = Path(tempfile.mkdtemp())
            self.addCleanup(shutil.rmtree, top, True)
            shutil.copytree(root, top / subdir)
            root = top / subdir
        self.git = ["git", "-C", str(top), "-c", "user.name=t", "-c", "user.email=t@example.invalid"]
        for args in (["init", "-q"], ["add", "-A"], ["commit", "-q", "-m", "base"]):
            subprocess.run(self.git + args, check=True, capture_output=True)
        return root

    def commit(self, message):
        subprocess.run(self.git + ["add", "-A"], check=True, capture_output=True)
        subprocess.run(self.git + ["commit", "-q", "-m", message], check=True, capture_output=True)
        return subprocess.run(self.git + ["rev-parse", "HEAD"], check=True, capture_output=True, text=True).stdout.strip()

    def grow(self, root):
        # A second gap and its baseline line, the line the ratchet refuses.
        (root / CONFIG).write_text((root / CONFIG).read_text().replace(
            'PoolSize int `yaml:"pool_size"`', 'PoolSize int `yaml:"pool_size"`\n\tWeight int `yaml:"weight"`'))
        (root / parity.BASELINE).write_text(self.TWO)

    def test_the_baseline_cannot_grow_since_the_base_commit(self):
        root = self.repo({CONFIG: NEW_KEY, parity.BASELINE: lambda _: self.ONE})
        base = subprocess.run(self.git + ["rev-parse", "HEAD"], check=True, capture_output=True, text=True).stdout.strip()
        self.grow(root)
        self.commit("add weight")
        env = {"GATEWAY_PARITY_BASE_REF": base, "GITHUB_ACTIONS": "true"}
        gaps, problems, _ = parity.check(root, [], environ=env)
        self.assertEqual(sorted(gaps), [("console", "cache_backend.weight")])
        self.assertEqual(len(problems), 1)
        self.assertIn("'cache_backend.weight' was added", problems[0])

    def test_the_ratchet_reads_its_own_directory_of_a_monorepo(self):
        # The gate runs in gateway/: the base's baseline must be found there,
        # or the ratchet would note "absent" and compare nothing.
        root = self.repo({CONFIG: NEW_KEY, parity.BASELINE: lambda _: self.ONE}, subdir="gateway")
        base = subprocess.run(self.git + ["rev-parse", "HEAD"], check=True, capture_output=True, text=True).stdout.strip()
        self.grow(root)
        self.commit("add weight")
        env = {"GATEWAY_PARITY_BASE_REF": base, "GITHUB_ACTIONS": "true"}
        _, problems, _ = parity.check(root, [], environ=env)
        self.assertEqual(len(problems), 1, problems)
        self.assertIn("'cache_backend.weight' was added", problems[0])
        self.assertFalse(any("absent" in n for n in parity.check.notes), parity.check.notes)
        subprocess.run(self.git + ["commit", "-q", "--amend", "-m", "add weight\n\nParity-Baseline-Growth: a stricter matcher"], check=True, capture_output=True)
        self.assertEqual(parity.check(root, [], environ=env)[1], [])
        self.assertTrue(any("stricter matcher" in n for n in parity.check.notes), parity.check.notes)

    def test_a_growth_trailer_lets_lines_in_and_prints_them(self):
        root = self.repo({CONFIG: NEW_KEY, parity.BASELINE: lambda _: self.ONE})
        base = subprocess.run(self.git + ["rev-parse", "HEAD"], check=True, capture_output=True, text=True).stdout.strip()
        self.grow(root)
        self.commit("re-measure\n\nParity-Baseline-Growth: the console matcher no longer reads type literals")
        _, problems, _ = parity.check(root, [], environ={"GATEWAY_PARITY_BASE_REF": base, "GITHUB_ACTIONS": "true"})
        self.assertEqual([p for p in problems if "weight" in p], [])
        self.assertTrue(any("api cache_backend.weight" in n and "type literals" in n for n in parity.check.notes), parity.check.notes)
        # A trailer covers only its own commit's lines: a later commit
        # without one cannot add another.
        (root / CONFIG).write_text((root / CONFIG).read_text().replace(
            'Weight int `yaml:"weight"`', 'Weight int `yaml:"weight"`\n\tDepth int `yaml:"depth"`'))
        (root / parity.BASELINE).write_text(self.TWO.replace('"cache_backend.weight"\n', '"cache_backend.weight"\n').replace(
            '  "cache_backend.weight"\n ],\n "console"', '  "cache_backend.weight"\n ],\n "console"').replace(
            '"api": [\n  "cache_backend.pool_size",', '"api": [\n  "cache_backend.depth",\n  "cache_backend.pool_size",'))
        self.commit("add depth, no trailer")
        _, problems, _ = parity.check(root, [], environ={"GATEWAY_PARITY_BASE_REF": base, "GITHUB_ACTIONS": "true"})
        self.assertEqual([p for p in problems if "was added" in p and "depth" in p and "weight" not in p], [p for p in problems if "was added" in p])
        self.assertEqual(len([p for p in problems if "was added" in p]), 1, problems)
        # A matcher edit alone is no longer an escape.
        root2 = self.repo({CONFIG: NEW_KEY, parity.BASELINE: lambda _: self.ONE, "scripts/check-config-parity.py": lambda _: "# matcher\n"})
        base2 = subprocess.run(self.git + ["rev-parse", "HEAD"], check=True, capture_output=True, text=True).stdout.strip()
        self.grow(root2)
        (root2 / "scripts/check-config-parity.py").write_text("# matcher, stricter\n")
        self.commit("stricter matcher, no trailer")
        _, problems, _ = parity.check(root2, [], environ={"GATEWAY_PARITY_BASE_REF": base2})
        self.assertTrue(any("was added" in p for p in problems), problems)

    def test_the_base_must_resolve_under_ci(self):
        root = self.repo({CONFIG: NEW_KEY, parity.BASELINE: lambda _: self.ONE})
        head = subprocess.run(self.git + ["rev-parse", "HEAD"], check=True, capture_output=True, text=True).stdout.strip()
        cases = {
            "an explicit ref that does not resolve": {"GATEWAY_PARITY_BASE_REF": "no-such-ref"},
            "no base under GitHub Actions": {"GITHUB_ACTIONS": "true"},
            "a base equal to HEAD under CI": {"GATEWAY_PARITY_BASE_REF": head, "GITHUB_ACTIONS": "true"},
            "a base equal to HEAD, explicit": {"GATEWAY_PARITY_BASE_REF": head},
        }
        for label, env in cases.items():
            with self.subTest(label):
                _, problems, _ = parity.check(root, [], environ=env)
                self.assertEqual(len(problems), 1, problems)
        # Locally, with no base at all, the gate notes it and passes.
        self.assertEqual(parity.check(root, [], environ={})[:2], ({}, []))
        self.assertTrue(any("no base" in n for n in parity.check.notes), parity.check.notes)
        # Not a git checkout under CI: refused.
        _, problems, _ = parity.check(fx.tree(self, {CONFIG: NEW_KEY}), [], environ={"GITHUB_ACTIONS": "true"})
        self.assertEqual(len(problems), 1)

    def test_the_base_tree_is_read_strictly(self):
        # Absent from the base tree: its introduction, nothing to compare.
        root = self.repo({CONFIG: NEW_KEY})
        base = subprocess.run(self.git + ["rev-parse", "HEAD"], check=True, capture_output=True, text=True).stdout.strip()
        (root / parity.BASELINE).parent.mkdir(parents=True, exist_ok=True)
        (root / parity.BASELINE).write_text(self.ONE)
        self.commit("introduce the baseline")
        self.assertEqual(parity.check(root, [], environ={"GATEWAY_PARITY_BASE_REF": base, "GITHUB_ACTIONS": "true"})[:2], ({}, []))
        self.assertTrue(any("absent at the base" in n for n in parity.check.notes))
        # git failing on the base tree (a blob given as the base) fails.
        ratchet = parity.Ratchet(root, {}, base="0123456789abcdef0123456789abcdef01234567")
        ratchet.compare(parity.read_baseline(root))
        self.assertEqual(len(ratchet.failures), 1, ratchet.failures)
        self.assertIn("could not read the tree", ratchet.failures[0])

    def rev(self, ref="HEAD"):
        return subprocess.run(self.git + ["rev-parse", ref], check=True, capture_output=True, text=True).stdout.strip()

    def test_a_base_before_the_baseline_compares_from_its_introduction(self):
        # A push before the first release tag that holds the file: the tag
        # predates it, so the commit that introduced it is the base.
        root = self.repo({CONFIG: NEW_KEY})
        tag = self.rev()
        (root / parity.BASELINE).parent.mkdir(parents=True, exist_ok=True)
        (root / parity.BASELINE).write_text(self.ONE)
        intro = self.commit("introduce the baseline")
        self.grow(root)
        self.commit("add weight, no trailer")
        env = {"GATEWAY_PARITY_BASE_REF": tag, "GITHUB_ACTIONS": "true"}
        _, problems, _ = parity.check(root, [], environ=env)
        self.assertEqual(len(problems), 1, problems)
        self.assertIn(intro[:12], problems[0])
        self.assertTrue(any("which introduced it" in n for n in parity.check.notes), parity.check.notes)

    def test_a_trailer_never_covers_a_later_re_addition(self):
        root = self.repo({CONFIG: NEW_KEY, parity.BASELINE: lambda _: self.ONE})
        base = self.rev()
        env = {"GATEWAY_PARITY_BASE_REF": base, "GITHUB_ACTIONS": "true"}
        self.grow(root)
        self.commit("re-measure\n\nParity-Baseline-Growth: a stricter matcher")
        (root / parity.BASELINE).write_text(self.ONE)
        self.commit("drop weight")
        (root / parity.BASELINE).write_text(self.TWO)
        self.commit("weight again, no trailer")
        _, problems, _ = parity.check(root, [], environ=env)
        self.assertEqual(len(problems), 1, problems)
        self.assertIn("'cache_backend.weight' was added", problems[0])
        # Nor can a line of the base come back without one once removed.
        root = self.repo({CONFIG: NEW_KEY, parity.BASELINE: lambda _: self.TWO})
        env = {"GATEWAY_PARITY_BASE_REF": self.rev(), "GITHUB_ACTIONS": "true"}
        (root / parity.BASELINE).write_text(self.ONE)
        self.commit("weight fixed")
        (root / parity.BASELINE).write_text(self.TWO)
        self.commit("weight back, no trailer")
        _, problems, _ = parity.check(root, [], environ=env)
        # (weight is no gap in this tree, so that line is also stale.)
        added = [p for p in problems if "was added" in p]
        self.assertEqual(len(added), 1, problems)
        self.assertIn("'cache_backend.weight'", added[0])

    def test_main_and_the_full_suite_compare_with_the_latest_tag(self):
        # On main the merge base with origin/main is HEAD: the base is the
        # latest release tag (the one before HEAD's own), with no variable.
        root = self.repo({CONFIG: NEW_KEY, parity.BASELINE: lambda _: self.ONE})
        subprocess.run(self.git + ["tag", "v0.0.1-rc.1"], check=True, capture_output=True)
        self.grow(root)
        self.commit("add weight, no trailer")
        subprocess.run(self.git + ["update-ref", "refs/remotes/origin/main", "HEAD"], check=True, capture_output=True)
        for tagged in (False, True):
            with self.subTest(tagged_head=tagged):
                if tagged:
                    subprocess.run(self.git + ["tag", "v0.0.1-rc.2"], check=True, capture_output=True)
                _, problems, _ = parity.check(root, [], environ={"GITHUB_ACTIONS": "true"})
                self.assertEqual(len(problems), 1, problems)
                self.assertIn("'cache_backend.weight' was added", problems[0])

    def test_the_baseline_file_is_read_strictly(self):
        good = '{\n "api": [\n  "cache_backend.pool_size"\n ],\n "console": [\n  "cache_backend.pool_size"\n ]\n}\n'
        root = fx.tree(self, {CONFIG: NEW_KEY, parity.BASELINE: lambda _: good})
        self.assertEqual(parity.check(root, [], environ={})[:2], ({}, []))
        for label, text in {"unsorted": '{"api": ["b", "a"]}', "duplicated": '{"api": ["a", "a"]}',
                            "unknown surface": '{"yaml": []}', "not a list": '{"api": "a"}'}.items():
            with self.subTest(label), self.assertRaises(SystemExit):
                parity.check(fx.tree(self, {parity.BASELINE: lambda _, t=text: t}), [], environ={})

    def test_report_mode_never_fails_and_the_gate_does(self):
        root = fx.tree(self, {CONFIG: NEW_KEY})
        original = parity.check
        parity.check = lambda: original(root, [], environ={})
        self.addCleanup(setattr, parity, "check", original)
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            self.assertEqual(parity.main(["--report"]), 0)
            self.assertEqual(parity.main([]), 1)
        self.assertIn("cache_backend.pool_size  -- CacheConfig, internal/config/config.go", out.getvalue())
        self.assertIn("[console] 1 gap(s) of 7 checked", err.getvalue())

    def test_a_source_that_reads_little_stops_the_gate(self):
        # The gate itself checks, on the real repository, that every source
        # still reads about what it held; less means a format change.
        low = {surface: 0 for surface in parity.FLOORS}
        with self.assertRaises(SystemExit):
            parity.ps.require_floors("test", low, parity.FLOORS)
        parity.ps.require_floors("test", dict(parity.FLOORS), parity.FLOORS)


if __name__ == "__main__":
    unittest.main()
