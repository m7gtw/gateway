#!/usr/bin/env python3
"""scripts/check-engine-names.py fails on an engine-named parameter.

Each source of names gets a scratch tree with one engine-named parameter
reintroduced (the retired names among them) and must fail naming it; the same
tree with function names passes; typed values never fail; a stale allowlist
entry fails; and the real repository passes. Offline, a fraction of a second.
"""
import importlib.util
import json
from pathlib import Path
import shutil
import tempfile
import time
import unittest

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("check_engine_names", ROOT / "scripts/check-engine-names.py")
engine_names = importlib.util.module_from_spec(spec)
spec.loader.exec_module(engine_names)

FEATURES = "".join(f'\t{{"flag_{i}", "Group", "Flag {i}"}},\n' for i in range(120))

CLEAN = {
    "internal/config/config.go": "package config\n\nvar FeatureCatalog = []FeatureDefinition{\n" + FEATURES
    + '\t{"analytics_store_usage", "Observability", "Usage reads the analytics store"},\n'
    + '\t{"metrics_endpoint", "Observability", "GET /metrics"},\n}\n',
    "internal/config/storage.go": 'package config\n\ntype Storage struct {\n\tDatabase DatabaseConfig `yaml:"database"`\n\t// postgres in a comment is prose\n}\n\n'
    'const engine = "postgres"\n\nvar engines = map[DatabaseEngine]int{DatabaseEnginePostgres: 1}\n\nconst env = "GATEWAY_DATABASE_AUTO_MIGRATE"\n',
    "internal/gateway/cache.go": 'package gateway\n\ntype view struct {\n\tEndpoint string `json:"endpoint,omitempty"`\n\tURL string `json:"url_configured"`\n}\n\nvar body = map[string]any{"database_settings": 1, "source": "clickhouse"}\n',
    "internal/config/storage_test.go": 'package config\n\nconst testEnv = "GATEWAY_TEST_CLICKHOUSE_ADDRESS"\n',
    "internal/clickhousestore/store.go": 'package clickhousestore\n\ntype Settings struct {\n\tX int `json:"clickhouse_x"`\n}\n',
    # A switch on a typed value and a log attribute are not names.
    "internal/gateway/kind.go": 'package gateway\n\nfunc kind(b string) int {\n\tswitch b {\n\tcase "redis":\n\t\treturn 1\n\t}\n\tslog.String("postgres_error", "x")\n\treturn 0\n}\n',
    "cmd/tool/main.go": 'package main\n\nvar url = flag.String("database-url", "", "the database")\nvar quiet = flag.BoolVar(&q, "quiet", false, "")\n',
    "cmd/gateway/migrate.go": 'package main\n\nfunc parse(arg string) bool { return arg == "--plan" || strings.HasPrefix(arg, "--file=") }\n',
    "deploy/helm/gateway/templates/gateway.yaml": "{{/* GATEWAY_POSTGRES_PASSWORD in a template comment is prose */}}\nenv:\n"
    "  - {name: GATEWAY_ANALYTICS_STORE_USER, value: gateway}\n  - name: POSTGRES_PASSWORD # the engine image's own variable\n"
    "    valueFrom:\n      secretKeyRef: {name: gateway-secrets, key: GATEWAY_DATABASE_PASSWORD}\n",
    "deploy/docker/compose.yaml": "services:\n  gateway:\n    environment:\n      GATEWAY_ANALYTICS_STORE_USER: ${GATEWAY_ANALYTICS_STORE_USER:-gateway}\n"
    "  clickhouse:\n    profiles: [analytics-store]\n    environment:\n      CLICKHOUSE_PASSWORD: ${GATEWAY_ANALYTICS_STORE_PASSWORD:-}\n",
    "deploy/validation/test-services/compose.yaml": "x: ${GATEWAY_TEST_POSTGRES_IMAGE}\n",
    "config/gateway.yaml": "storage:\n  database_url_env: GATEWAY_DATABASE_URL # not GATEWAY_POSTGRES_URL\nanalytics_store:\n  engine: clickhouse\n  username_env: ANALYTICS_STORE_USER\n",
    "web/src/parameterCatalog.generated.json": json.dumps({"version": 1, "parameters": [
        {"key": "storage.database.max_connections", "group": "database"}]}),
    "deploy/helm/gateway/values.schema.json": json.dumps({"type": "object", "properties": {
        "database": {"type": "object", "properties": {"engine": {"type": "string", "enum": ["postgres"]}}},
        "analyticsStore": {"type": "object", "properties": {"bundled": {"type": "object", "properties": {"enabled": {"type": "boolean"}}}}}}}),
    "api/openapi.yaml": "openapi: 3.1.0\npaths:\n  /api/v1/admin/cache-backend:\n    get:\n      parameters:\n"
    "        - {name: from, in: query, schema: {type: string}}\n      description: 'reads redis_url: never'\n"
    "      responses:\n        '200':\n          description: |\n            postgres: prose in a block scalar\n"
    "components:\n  schemas:\n    CacheBackendView:\n      properties:\n        url: {type: string, description: 'redis:// URL'}\n"
    "        source: {type: string, enum: [clickhouse, postgresql]}\n",
}


class CheckEngineNames(unittest.TestCase):
    def tree(self, changes=None):
        root = Path(tempfile.mkdtemp(prefix="engine-names-"))
        self.addCleanup(shutil.rmtree, root)
        files = dict(CLEAN)
        for rel, edit in (changes or {}).items():
            files[rel] = edit(files.get(rel, ""))
        for rel, text in files.items():
            (root / rel).parent.mkdir(parents=True, exist_ok=True)
            (root / rel).write_text(text, encoding="utf-8")
        (root / "cmd").mkdir(exist_ok=True)
        return root

    def violations(self, changes=None, allowed=()):
        violations, stale = engine_names.check(self.tree(changes), list(allowed))
        return violations, stale

    def test_function_names_and_typed_values_pass(self):
        self.assertEqual(self.violations(), ([], []))

    def test_a_test_support_package_keeps_its_test_variable_names(self):
        # Internal/testservices is test code (only tests import it)
        # and reads GATEWAY_TEST_CLICKHOUSE_*, like a _test.go file may.
        source = 'package testservices\n\nconst address = "GATEWAY_TEST_CLICKHOUSE_ADDRESS"\n'
        listed = {"scripts/test-support-packages.txt": lambda _: "# comment\ninternal/testservices\n",
                  "internal/testservices/testservices.go": lambda _: source}
        self.assertEqual(self.violations(listed), ([], []))
        # The same file in a package that is not listed, or in a listed
        # package's subdirectory, still fails.
        for rel in ("internal/other/other.go", "internal/testservices/sub/sub.go"):
            with self.subTest(rel=rel):
                violations, _ = self.violations({**listed, rel: lambda _: source})
                self.assertTrue(any(rel in v for v in violations), violations)

    def test_a_reintroduced_engine_name_fails_in_every_source(self):
        cases = {
            "yaml tag (retired storage.postgres)": ("internal/config/storage.go", lambda t: t.replace('yaml:"database"', 'yaml:"postgres"'), "'postgres'"),
            "yaml tag (retired clickhouse block)": ("internal/config/storage.go", lambda t: t.replace('yaml:"database"', 'yaml:"clickhouse"'), "'clickhouse'"),
            "json tag (retired redis_url_configured)": ("internal/gateway/cache.go", lambda t: t.replace("url_configured", "redis_url_configured"), "redis_url_configured"),
            "map key (retired postgres_settings)": ("internal/gateway/cache.go", lambda t: t.replace('"database_settings"', '"postgres_settings"'), "postgres_settings"),
            "environment variable": ("internal/config/storage.go", lambda t: t.replace("GATEWAY_DATABASE_AUTO_MIGRATE", "GATEWAY_MYSQL_AUTO_MIGRATE"), "GATEWAY_MYSQL_AUTO_MIGRATE"),
            "feature id (retired prometheus_metrics)": ("internal/config/config.go", lambda t: t.replace('"metrics_endpoint"', '"prometheus_metrics"'), "prometheus_metrics"),
            "registry key": ("web/src/parameterCatalog.generated.json", lambda t: t.replace("storage.database.max", "storage.pg.max"), "storage.pg.max_connections"),
            "registry group": ("web/src/parameterCatalog.generated.json", lambda t: t.replace('"group": "database"', '"group": "duckdb"'), "'duckdb'"),
            "helm value (retired clickhouse)": ("deploy/helm/gateway/values.schema.json", lambda t: t.replace("analyticsStore", "clickhouse"), "'clickhouse'"),
            "helm nested camelCase": ("deploy/helm/gateway/values.schema.json", lambda t: t.replace('"enabled"', '"redisEnabled"'), "analyticsStore.bundled.redisEnabled"),
            "openapi property (retired redis_url)": ("api/openapi.yaml", lambda t: t.replace("        url: {", "        redis_url: {"), "redis_url"),
            "openapi flow key": ("api/openapi.yaml", lambda t: t.replace("{type: string, enum: [clickhouse", "{type: string, valkey_mode: x, enum: [clickhouse"), "valkey_mode"),
            "openapi component": ("api/openapi.yaml", lambda t: t.replace("CacheBackendView", "RedisCacheView"), "RedisCacheView"),
            "openapi query parameter": ("api/openapi.yaml", lambda t: t.replace("{name: from,", "{name: kafka_topic,"), "kafka_topic"),
            "helm secret key (retired GATEWAY_POSTGRES_PASSWORD)": ("deploy/helm/gateway/templates/gateway.yaml", lambda t: t.replace("key: GATEWAY_DATABASE_PASSWORD", "key: GATEWAY_POSTGRES_PASSWORD"), "GATEWAY_POSTGRES_PASSWORD"),
            "helm env name": ("deploy/helm/gateway/templates/gateway.yaml", lambda t: t.replace("{name: GATEWAY_ANALYTICS_STORE_USER", "{name: GATEWAY_CLICKHOUSE_USER"), "GATEWAY_CLICKHOUSE_USER"),
            "compose profile (retired clickhouse)": ("deploy/docker/compose.yaml", lambda t: t.replace("profiles: [analytics-store]", "profiles: [clickhouse]"), "profile clickhouse"),
            "compose environment key": ("deploy/docker/compose.yaml", lambda t: t.replace("      GATEWAY_ANALYTICS_STORE_USER: ${GATEWAY_ANALYTICS_STORE_USER:-gateway}", "      GATEWAY_REDIS_URL: x"), "GATEWAY_REDIS_URL"),
            "gateway yaml *_env value": ("config/gateway.yaml", lambda t: t.replace("username_env: ANALYTICS_STORE_USER", "username_env: CLICKHOUSE_USER"), "CLICKHOUSE_USER"),
            "go cli flag (postgres-url)": ("cmd/tool/main.go", lambda t: t.replace('"database-url"', '"postgres-url"'), "postgres-url"),
            "go cli flag var": ("cmd/tool/main.go", lambda t: t.replace('"quiet"', '"redis-quiet"'), "redis-quiet"),
            "gateway hand-parsed flag": ("cmd/gateway/migrate.go", lambda t: t.replace('"--plan"', '"--postgres-plan"'), "postgres-plan"),
        }
        for label, (rel, edit, named) in cases.items():
            with self.subTest(label):
                violations, _ = self.violations({rel: edit})
                self.assertEqual(len(violations), 1, violations)
                self.assertIn(named, violations[0])

    def test_tests_and_engine_packages_are_out_of_scope(self):
        violations, _ = self.violations({"internal/config/storage_test.go": lambda t: t + 'type T struct{ A int `yaml:"postgres"` }\n'})
        self.assertEqual(violations, [])

    def test_allowlist_entries_need_a_match_in_their_files(self):
        changes = {"internal/config/storage.go": lambda t: t.replace("GATEWAY_DATABASE_AUTO_MIGRATE", "GATEWAY_POSTGRES_AUTO_MIGRATE")}
        allowed = [("env", r"GATEWAY_POSTGRES_AUTO_MIGRATE", r"internal/config/storage\.go", "retired"), ("helm", r"memcached", r".*", "stale")]
        violations, stale = self.violations(changes, allowed)
        self.assertEqual(violations, [])
        self.assertEqual(len(stale), 1)
        self.assertIn("memcached", stale[0])
        # The same name in another file is not allowed by that entry.
        changes["internal/gateway/cache.go"] = lambda t: t + 'const other = "GATEWAY_POSTGRES_AUTO_MIGRATE"\n'
        violations, _ = self.violations(changes, allowed)
        self.assertEqual(len(violations), 1)
        self.assertIn("internal/gateway/cache.go", violations[0])

    def test_regressions_fail_with_the_real_allowlist(self):
        """The repository's own allowlist, scoped by file, still refuses a
        retired name reintroduced anywhere but the file that refuses it."""
        real = engine_names.ALLOWED
        violations, _ = self.violations(allowed=real)
        self.assertEqual(violations, [])
        cases = {
            "helm template Secret key": ("deploy/helm/gateway/templates/gateway.yaml", lambda t: t.replace("key: GATEWAY_DATABASE_PASSWORD", "key: GATEWAY_POSTGRES_PASSWORD"), "GATEWAY_POSTGRES_PASSWORD"),
            "go os.Getenv of a retired variable": ("internal/gateway/cache.go", lambda t: t + 'var p = os.Getenv("GATEWAY_CLICKHOUSE_PASSWORD")\n', "GATEWAY_CLICKHOUSE_PASSWORD"),
            "go map keyed by a retired flag id": ("internal/gateway/cache.go", lambda t: t.replace('"database_settings": 1', '"prometheus_metrics": 1'), "prometheus_metrics"),
            "compose env key outside the refusal message": ("deploy/docker/compose.yaml", lambda t: t.replace("      GATEWAY_ANALYTICS_STORE_USER: ${GATEWAY_ANALYTICS_STORE_USER:-gateway}", "      GATEWAY_CLICKHOUSE_USER: x"), "GATEWAY_CLICKHOUSE_USER"),
            "kustomize secret key": ("deploy/base/secret.yaml", lambda t: "stringData:\n  GATEWAY_POSTGRES_PASSWORD: x\n", "GATEWAY_POSTGRES_PASSWORD"),
        }
        for label, (rel, edit, named) in cases.items():
            with self.subTest(label):
                violations, _ = self.violations({rel: edit}, allowed=real)
                self.assertEqual(len(violations), 1, violations)
                self.assertIn(named, violations[0])

    def test_evidence_directories_are_skipped_and_scripts_are_read(self):
        violations, _ = self.violations({"deploy/validation/engine-evidence/run.log.json": lambda t: '{"env": "GATEWAY_POSTGRES_URL"}'})
        self.assertEqual(violations, [])
        violations, _ = self.violations({"deploy/validation/probe/run.sh": lambda t: '# GATEWAY_REDIS_URL in a comment\nexport GATEWAY_REDIS_URL=x\n'})
        self.assertEqual(len(violations), 1)
        self.assertIn("GATEWAY_REDIS_URL", violations[0])

    def test_words(self):
        self.assertEqual(engine_names.words("analyticsStore.bundled"), {"analytics", "store", "bundled"})
        self.assertIsNone(engine_names.engine_word("pgx_pool"))
        self.assertIsNone(engine_names.engine_word("upgrade_page"))
        self.assertEqual(engine_names.engine_word("RedisURL"), "redis")

    def test_the_repository_passes_quickly(self):
        started = time.monotonic()
        violations, stale = engine_names.check()
        self.assertEqual((violations, stale), ([], []))
        self.assertLess(time.monotonic() - started, 5)


if __name__ == "__main__":
    unittest.main()
