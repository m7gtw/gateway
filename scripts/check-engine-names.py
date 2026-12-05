#!/usr/bin/env python3
"""Infrastructure parameters are named by function, not by engine.

AGENTS.md rule 6: the gateway's infrastructure parameters (database,
analytics store, cache) name what they do, so replacing or adding an engine
changes a value, never a name: storage.database with engine: postgres, not
storage.postgres. This check fails when a parameter NAME carries an engine or
product name, in the sources of truth for names:

  go-tag      yaml/json struct tags of the Go code (configuration and API types)
  go-key      string map keys of Go composite literals ("database_settings": ...)
  env         GATEWAY_* variable names the Go code reads (non-test files)
  registry    parameter registry keys and groups (web/src/parameterCatalog.generated.json)
  feature     feature flag ids (FeatureCatalog in internal/config/config.go)
  helm        key paths of deploy/helm/gateway/values.schema.json
  openapi     mapping keys of api/openapi.yaml (properties, components, parameters)
  flag        Go CLI flag names (flag.String("x", ...), fs.BoolVar(&v, "x", ...)
              on the receivers flag, flags, fs, f, set, flagSet) and the
              "--name" literals of cmd/gateway, which parses its flags by hand
  deploy      deploy/** (YAML, Helm templates, JSON, .mjs, .py, .sh, .tf, .ps1;
              not *-evidence directories) and config/*.yaml: every
              GATEWAY_* name outside comments (Helm env name:/secret key:,
              Compose environment keys and ${...} references, Kustomize secret
              keys; GATEWAY_TEST_* is the test harness), Compose profiles:
              names, and the variable named by every *_env: key

Values are never checked: engine: clickhouse, read_store.source: clickhouse,
cache_backend.backend: redis and circuit scope postgres are typed values and
are meant to name engines; nor are switch case labels (case "redis": is a
value), so a key dispatched by hand through a switch is left to review. A name is split into
words (snake_case, dots, dashes, camelCase) and fails when a word is an
engine name.

Limits, by design: names built by string concatenation, environment
variables read through a computed name, console labels and other prose are
not seen; they are covered by review. So are engine images' own variables
(POSTGRES_PASSWORD, CLICKHOUSE_DB), which are the engine's interface.

Out of scope names are allowed by ALLOWED below, each with its reason; an
entry that no longer matches anything fails too, so the list cannot rot.
Static and offline: it reads files, runs nothing, and takes well under a
second. scripts/test_check_engine_names.py proves it fails on a reintroduced
engine name.
"""
import json
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

# Engine and product names of infrastructure a parameter must not carry.
ENGINES = frozenset("""
postgres postgresql pg pgsql mysql mariadb sqlite sqlite3 mssql sqlserver oracle cockroach cockroachdb
clickhouse duckdb snowflake bigquery redshift druid pinot timescale timescaledb influx influxdb
redis valkey memcached memcache keydb dragonfly
mongo mongodb cassandra scylla dynamodb couchbase elasticsearch opensearch etcd
kafka redpanda rabbitmq nats pulsar sqs
prometheus
""".split())

# (source, name regex, file regex, reason). The name regex is matched against
# the whole name (fullmatch) as the check reports it: a key path for helm and
# openapi keys, the bare name elsewhere. The file regex is matched against the
# repository-relative path: an entry allows a name only in the files listed.
ALLOWED = [
    # Refusal of names renamed: only the files that refuse an old
    # name may name it, so the same name anywhere else still fails.
    ("env", r"GATEWAY_POSTGRES_AUTO_MIGRATE", r"internal/config/storage\.go", "retired name, refused naming GATEWAY_DATABASE_AUTO_MIGRATE"),
    ("env", r"GATEWAY_CLICKHOUSE_(USER|PASSWORD)", r"internal/config/retired_names\.go", "retired variable names, refused in analytics_store.*_env naming GATEWAY_ANALYTICS_STORE_*"),
    ("go-key", r"GATEWAY_CLICKHOUSE_(USER|PASSWORD)", r"internal/config/retired_names\.go", "the same retired names as keys of the table that refuses them"),
    ("go-key", r"clickhouse_analytics|clickhouse_request_logs|prometheus_metrics", r"internal/config/retired_names\.go", "retired feature ids, the table that refuses them naming the new ids"),
    ("deploy", r"GATEWAY_POSTGRES_PASSWORD|GATEWAY_CLICKHOUSE_PASSWORD", r"deploy/docker/compose\.yaml", "named in the Compose refusal messages so an older .env file is told what to rename"),
    ("deploy", r"GATEWAY_POSTGRES_AUTO_MIGRATE", r"deploy/helm/gateway/templates/_helpers\.tpl", "named in the chart's extraEnv refusal"),
    ("helm", r"postgresql", r"deploy/helm/gateway/values\.schema\.json", "retired Helm value, accepted by the schema only so the chart refuses it naming database.bundled"),
    ("helm", r"clickhouse", r"deploy/helm/gateway/values\.schema\.json", "retired Helm value, accepted by the schema only so the chart refuses it naming analyticsStore.bundled"),
    # Integrations with an external system the operator runs, named after
    # that system's product like a provider: not an engine behind one of the
    # gateway's own functions.
    ("helm", r"keda\.prometheus", r"deploy/helm/gateway/values\.schema\.json", "KEDA's Prometheus scaler trigger: the address of the operator's Prometheus server, which the scaler queries"),
    # Provider names keep theirs (rule 5): a provider that shares a word with
    # a database product is still a provider.
    ("go-key", r"snowflake_cortex", r"internal/gateway/pricing_sources\.go", "the Snowflake Cortex model provider of the price catalog sources"),
    # Test variables keep their names (rule 5); this checker of the tests
    # lists the fixture's, on which no test may skip.
    ("env", r"GATEWAY_TEST_(CLICKHOUSE_(ADDRESS|USER|PASSWORD)|REDIS_URL|MEMCACHED_ADDRESS)", r"internal/testhygiene/check\.go", "the owned test fixture's variables, which the test hygiene check refuses a test to skip on"),
]

GO_DIRS = ("internal", "cmd")
# Internal engine packages implement one engine and may name it.
GO_EXCLUDED_DIRS = ("internal/clickhousestore", "internal/cachebackend")

TAG = re.compile(r'`[^`]*`')
TAG_NAME = re.compile(r'\b(?:yaml|json):"([^",]*)')
MAP_KEY = re.compile(r'"([A-Za-z][A-Za-z0-9_.\-]*)"\s*:\s*[^=]')
CASE_LABEL = re.compile(r'\bcase\b[^:\n]*:')
# Go CLI flags: flag.String("name", ...), fs.BoolVar(&v, "name", ...) on the
# usual receivers of a FlagSet (not slog.String or attribute.String).
FLAG_RECEIVER = r'\b(?:flag|flags|fs|f|set|flagSet)\.'
FLAG = re.compile(FLAG_RECEIVER + r'(?:String|Bool|Int|Int64|Uint|Uint64|Duration|Float64|Func|BoolFunc)\(\s*"([^"]+)"')
FLAG_VAR = re.compile(FLAG_RECEIVER + r'(?:StringVar|BoolVar|IntVar|Int64Var|UintVar|Uint64Var|DurationVar|Float64Var|TextVar|Var)\([^,()]+,\s*"([^"]+)"')
HAND_FLAG = re.compile(r'"--([a-z][a-z0-9-]*)=?"')
DEPLOY_SUFFIXES = {".yaml", ".yml", ".tpl", ".json", ".mjs", ".py", ".sh", ".tf", ".ps1"}
DEPLOY_ENV = re.compile(r'\b(GATEWAY_[A-Z0-9_]+)')
PROFILES = re.compile(r'\bprofiles:\s*\[([^\]]*)\]')
ENV_KEY_VALUE = re.compile(r'(?m)^\s*[a-z_]+_env:\s*["\']?([A-Za-z_][A-Za-z0-9_]*)')
ENV = re.compile(r'"(GATEWAY_[A-Z0-9_]+)"')
FEATURE = re.compile(r'^\t\{"([a-z0-9_]+)", "[A-Z][^"]*", "', re.M)
YAML_KEY = re.compile(r'^(\s*)(?:- )?([A-Za-z_$][\w.\-$]*|\'[^\']+\'|"[^"]+"):(?:\s|$)')
FLOW_KEY = re.compile(r'[{,]\s*([A-Za-z_][\w\-]*):\s')


def words(name):
    spaced = re.sub(r"([a-z0-9])([A-Z])", r"\1 \2", name)
    return {w for w in re.split(r"[^A-Za-z0-9]+", spaced.lower()) if w}


def engine_word(name):
    found = words(name) & ENGINES
    return sorted(found)[0] if found else None


def test_support_packages(root):
    """The test-support packages (scripts/test-support-packages.txt):
    test code that had to be importable, so its test variables are named
    like a _test.go file's (rule 6: test variables keep their names;
    internal/testservices reads GATEWAY_TEST_CLICKHOUSE_*). Only test files
    may import them (internal/testdatabase checks it)."""
    listed = root / "scripts" / "test-support-packages.txt"
    if not listed.exists():
        return ()
    lines = (line.strip() for line in listed.read_text(encoding="utf-8").splitlines())
    return tuple(line for line in lines if line and not line.startswith("#"))


def go_files(root):
    support = test_support_packages(root)
    for top in GO_DIRS:
        for path in sorted((root / top).rglob("*.go")):
            rel = path.relative_to(root).as_posix()
            if (rel.endswith("_test.go") or any(rel.startswith(d + "/") for d in GO_EXCLUDED_DIRS)
                    or any(rel.startswith(d + "/") and "/" not in rel[len(d) + 1:] for d in support)):
                continue
            yield rel, path.read_text(encoding="utf-8")


def strip_go_comments(text):
    # Line comments only: struct tags and keys never sit in them, and block
    # comments are not used for code in this repository.
    return re.sub(r"(?m)//.*$", "", text)


def names_from_go(root):
    for rel, text in go_files(root):
        code = strip_go_comments(text)
        for tag in TAG.findall(code):
            for name in TAG_NAME.findall(tag):
                if name and name != "-":
                    yield "go-tag", name, rel
        # A switch case label ("case \"redis\":") is a typed value, not a key.
        for name in MAP_KEY.findall(CASE_LABEL.sub("", code)):
            yield "go-key", name, rel
        for name in ENV.findall(code):
            yield "env", name, rel
        for name in FLAG.findall(code) + FLAG_VAR.findall(code):
            yield "flag", name, rel
        # The gateway binary parses its own subcommand flags by hand
        # (--expect, --plan, --file=...): its "--name" literals are flags.
        if rel.startswith("cmd/gateway/"):
            for name in HAND_FLAG.findall(code):
                yield "flag", name, rel


def strip_deploy_comments(text, suffix=".yaml"):
    """Comments: # (YAML, shell, Python, Terraform, PowerShell) at line start
    or after a space, // in JavaScript, and Helm template comments; quoted
    values, such as a refusal message, are kept."""
    text = re.sub(r"\{\{-?\s*/\*.*?\*/\s*-?\}\}", "", text, flags=re.S)
    if suffix == ".mjs":
        return re.sub(r"(?m)(^|\s)//.*$", r"\1", text)
    return re.sub(r"(?m)(^|\s)#.*$", r"\1", text)


def names_from_deploy(root):
    """Names in the deployment files and the gateway YAML: every GATEWAY_*
    variable or Secret key they name (Helm env name:/secret key:, Compose
    environment keys and ${...} references, Kustomize secret keys), Compose
    profile names and the variable names of *_env: keys. GATEWAY_TEST_* is the
    test harness, out of scope."""
    files = [p for p in sorted((root / "deploy").rglob("*")) if p.suffix in DEPLOY_SUFFIXES and p.is_file()]
    files += sorted((root / "config").glob("*.yaml"))
    for path in files:
        rel = path.relative_to(root).as_posix()
        # Recorded evidence of past runs (a *-evidence directory of logs and
        # reports) is not a deployment input.
        if any(part.endswith("-evidence") for part in path.relative_to(root).parts):
            continue
        text = strip_deploy_comments(path.read_text(encoding="utf-8"), path.suffix)
        for name in DEPLOY_ENV.findall(text):
            if not name.startswith("GATEWAY_TEST_"):
                yield "deploy", name, rel
        for profiles in PROFILES.findall(text):
            for name in re.split(r"[\s,]+", profiles.strip()):
                if name:
                    yield "deploy", "profile " + name.strip("'\""), rel
        for name in ENV_KEY_VALUE.findall(text):
            yield "deploy", name, rel


def names_from_registry(root):
    rel = "web/src/parameterCatalog.generated.json"
    catalog = json.loads((root / rel).read_text(encoding="utf-8"))
    for parameter in catalog["parameters"]:
        yield "registry", parameter["key"], rel
        yield "registry", parameter["group"], rel


def names_from_features(root):
    rel = "internal/config/config.go"
    text = (root / rel).read_text(encoding="utf-8")
    ids = FEATURE.findall(text)
    if len(ids) < 100:
        raise SystemExit(f"engine names: only {len(ids)} feature ids found in {rel}; the FeatureCatalog format changed")
    for name in ids:
        yield "feature", name, rel


def names_from_helm(root):
    rel = "deploy/helm/gateway/values.schema.json"
    schema = json.loads((root / rel).read_text(encoding="utf-8"))

    def walk(node, prefix):
        if not isinstance(node, dict):
            return
        for key, child in (node.get("properties") or {}).items():
            path = prefix + key
            yield "helm", path, rel
            yield from walk(child, path + ".")
        for keyword in ("items", "additionalProperties"):
            if isinstance(node.get(keyword), dict):
                yield from walk(node[keyword], prefix)

    yield from walk(schema, "")


def names_from_openapi(root):
    """Mapping keys of the OpenAPI document, as dotted paths, without a YAML
    library (the system Python of a developer machine may lack PyYAML).
    Block keys come from indentation, flow-style keys from their braces;
    scalar values, enum members and descriptions are never keys."""
    rel = "api/openapi.yaml"
    stack = []
    block_scalar = None
    for line in (root / rel).read_text(encoding="utf-8").splitlines():
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        indent = len(line) - len(line.lstrip())
        if block_scalar is not None:
            if indent > block_scalar:
                continue
            block_scalar = None
        match = YAML_KEY.match(line)
        if not match:
            item = line.lstrip()
            if item.startswith("- {"):
                # A flow mapping as a list item: its keys and, for a
                # parameter, its name value.
                flow_text = re.sub(r"'[^']*'|\"[^\"]*\"", "''", item[2:])
                parent = ".".join(k for level, k in stack if level < indent)
                for flow in FLOW_KEY.findall(flow_text):
                    yield "openapi", parent + "[]." + flow, rel
                parameter = re.search(r"\bname:\s*([A-Za-z_][\w\-]*),\s*in:\s*(?:query|path|header)\b", flow_text)
                if parameter:
                    yield "openapi", parent + "[].name=" + parameter.group(1), rel
            continue
        key = match.group(2).strip("'\"")
        level = len(match.group(1)) + (2 if line.lstrip().startswith("- ") else 0)
        while stack and stack[-1][0] >= level:
            stack.pop()
        path = ".".join([k for _, k in stack] + [key])
        stack.append((level, key))
        if not key.startswith("/"):
            yield "openapi", path, rel
        rest = line[match.end():].strip()
        if rest[:1] in ("|", ">"):
            block_scalar = indent
        elif rest.startswith("{"):
            flow_text = re.sub(r"'[^']*'|\"[^\"]*\"", "''", rest)
            for flow in FLOW_KEY.findall(flow_text):
                yield "openapi", path + "." + flow, rel
            # A query, path or header parameter's name is a value of name:.
            parameter = re.search(r"\bname:\s*([A-Za-z_][\w\-]*),\s*in:\s*(?:query|path|header)\b", flow_text)
            if parameter:
                yield "openapi", path + ".name=" + parameter.group(1), rel
        elif key == "name" and stack[:-1] and rest and not rest.startswith(("'", '"')):
            # Block style: "- name: x" followed by "in: query" on its own line.
            yield "openapi", path + "=" + rest, rel


SOURCES = (names_from_go, names_from_deploy, names_from_registry, names_from_features, names_from_helm, names_from_openapi)


def check(root=ROOT, allowed=None):
    """Returns (violations, stale allowlist entries)."""
    allowed = ALLOWED if allowed is None else allowed
    compiled = [(source, re.compile(pattern), re.compile(path), reason) for source, pattern, path, reason in allowed]
    used = [False] * len(compiled)
    violations = []
    seen = set()
    for source_fn in SOURCES:
        for source, name, rel in source_fn(root):
            # Helm and OpenAPI yield every ancestor key as its own path, so
            # only the last key is new; other names are checked whole.
            word = engine_word(name.rsplit(".", 1)[-1] if source in ("helm", "openapi") else name)
            if word is None:
                continue
            allowed_here = False
            for i, (src, rx, path, _) in enumerate(compiled):
                if src == source and rx.fullmatch(name) and path.fullmatch(rel):
                    used[i] = True
                    allowed_here = True
            if not allowed_here and (source, name, rel) not in seen:
                seen.add((source, name, rel))
                violations.append(f"{rel}: {source} name {name!r} carries the engine name {word!r}")
    stale = [f"{src} {rx.pattern!r} in {path.pattern!r} ({reason})" for (src, rx, path, reason), hit in zip(compiled, used) if not hit]
    return violations, stale


def main():
    violations, stale = check()
    for v in violations:
        print(v, file=sys.stderr)
    for s in stale:
        print(f"stale allowlist entry, matches nothing: {s}", file=sys.stderr)
    if violations or stale:
        print("engine names: name infrastructure parameters by function (AGENTS.md rule 5): "
              "storage.database with engine: postgres, not storage.postgres; allow an out-of-scope "
              "name in scripts/check-engine-names.py with its reason", file=sys.stderr)
        return 1
    print("engine names: no infrastructure parameter is named after an engine")
    return 0


if __name__ == "__main__":
    sys.exit(main())
