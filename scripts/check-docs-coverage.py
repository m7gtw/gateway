#!/usr/bin/env python3
"""Every operator parameter has a documented entry in the guide.

The documentation site is the user guide: whoever runs the gateway finds each
parameter there with what it is and how and where to use it. This check reads
the sources of truth and the published pages (docs-site/navigation.mjs; ADRs,
task records and other files the site does not publish never count) and fails
on a parameter the guide does not explain:

  yaml       every terminal YAML key reachable from config.Config through yaml
             struct tags (scripts/parameter_sources.py: the same walk as the
             configuration inventory's Go extractor, so the current structs,
             not the frozen inventory JSON, which stops at its 2026-10
             baseline of 439 terminal paths)
  env        the GATEWAY_* variables the gateway reads: string literals of the
             non-test Go code (GATEWAY_TEST_* is the test harness) and the
             variables the shipped config/gateway.yaml names in *_env keys
  helm       leaf key paths of deploy/helm/gateway/values.schema.json
  api        admin API routes (/api/v1/admin/...): the OpenAPI reference (the
             site's Swagger page) describes each operation, and a guide page
             names each method of the route (`GET /api/v1/admin/x`; a route
             named without a method counts for all of them); a path parameter
             never matches a sibling route's literal segment
  api-query  query parameters of admin operations: a description (of the
             parameter or its schema) in the
             OpenAPI reference, or the name explained on a guide page that
             names the route

"Documented" (parameter_sources.explained_spans): the name appears in inline
code on a line of a guide page that explains it, i.e. outside fenced code (a
fence closes only on a line without an info string, as in CommonMark) and
with at least three words of prose beside the code (a table row's other
cells count). A YAML example or a bare list of names shows a key without
saying what it is. A YAML or Helm key counts when that line names its whole
path (with or without []/{} marks), a dotted tail (routing.strategy), or its
own key in a section whose heading, table first cells or YAML example name
the block that holds it (the per-block tables of the guide: `strategy` under
`models[].routing`); prose names no block. When several blocks share the
parent's name (quotas.policies, content_capture.policies), the tail and the
block must carry enough of the parent's path to tell them apart
(parameter_sources.parent_tail_lengths). A variable or route must appear
whole.

Feature flags are scripts/check-feature-flags.py's: it checks their entries
and their console control. Request and response body fields of the admin API
are described by the OpenAPI reference itself (Swagger on the site) and mirror
the YAML keys checked here, so they are not listed again.

An undocumented parameter that must stay so sits in EXCEPTIONS with the
statement of why; an entry that no longer matches a gap fails, so the list
cannot rot. --report prints every gap and exits 0. Static and offline: reads
files, runs nothing, well under a second; the built-in self-test
proves each surface fails on a reintroduced gap.
"""
import re
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import parameter_sources as ps  # noqa: E402

# What each source held when the gate was written, far above zero: less
# means a source changed format (require_floors).
FLOORS = {"yaml": 900, "env": 10, "helm": 100, "api": 350, "api-query": 300}
SURFACES = ("yaml", "env", "helm", "api", "api-query")

# (surface, [exact names as the report prints them], statement of why).
PROTOCOL_STATEMENT = ("called by the identity provider, not by an operator or the console: the OpenID Connect "
                      "Back-Channel Logout, OAuth 2.0 (RFC 6749) and SAML HTTP-Redirect binding specifications fix "
                      "what is sent; the guide page of the protocol explains the flow and the OpenAPI reference "
                      "(Swagger) describes the operation")
EXCEPTIONS = [
    ("api", ["/api/v1/admin/auth/oidc/backchannel-logout"],
     "The OpenID Connect Back-Channel Logout endpoint: " + PROTOCOL_STATEMENT),
    ("api-query", ["GET /api/v1/admin/auth/oidc/{id}/callback ?code", "GET /api/v1/admin/auth/oidc/{id}/callback ?state",
                   "GET /api/v1/admin/mcp/oauth/callback ?code", "GET /api/v1/admin/mcp/oauth/callback ?error",
                   "GET /api/v1/admin/saml/slo ?RelayState", "GET /api/v1/admin/saml/slo ?SigAlg",
                   "GET /api/v1/admin/saml/slo ?Signature"],
     "Parameters of the OAuth 2.0 and SAML redirect callbacks: " + PROTOCOL_STATEMENT),
    ("env", ["GATEWAY_CLICKHOUSE_PASSWORD", "GATEWAY_CLICKHOUSE_USER", "GATEWAY_POSTGRES_AUTO_MIGRATE"],
     "Retired names: the gateway refuses each at load with the new name in the message. No public release "
     "used them, so the reader pages do not list them (no internal history in the public docs)."),
]


METHODS_BEFORE = re.compile(r"((?:\b(?:GET|PUT|POST|PATCH|DELETE)\b[\s`,|/]*(?:(?:and|or)[\s`]+)?)+)[\s`]*$")


def route_pattern(path):
    """/api/v1/admin/features/{id} -> a pattern matching it on a line, a
    path parameter standing for any segment (`/api/v1/admin/features/ui`)."""
    out = ""
    for part in re.split(r"(\{[^}]+\})", path):
        out += r"[^/\s`?]+" if part.startswith("{") else re.escape(part)
    return re.compile(r"(?<![A-Za-z0-9_{}/-])" + out + r"(?![A-Za-z0-9_{}/-])")


def route_mentions(routes, lines):
    """{path: {method or None: {page}}}: which explaining lines name each
    route, and with which methods: the ones written right before the path
    (`PUT|DELETE /x`, `GET`, `PUT` and `DELETE /x`); None, a route named
    without a method, counts for every method. A concrete path that is
    itself another route (/keys/search) names that route, never a parameter
    of a sibling (/keys/{id})."""
    literal = {p for p in routes if "{" not in p}
    out = {}
    for path in routes:
        rx = route_pattern(path)
        named = out.setdefault(path, {})
        literal_prefix = path.split("{", 1)[0]
        for rel, line in lines:
            if literal_prefix not in line:
                continue
            for m in rx.finditer(line):
                if m.group() != path and m.group() in literal:
                    continue
                before = METHODS_BEFORE.search(line[max(0, m.start() - 80):m.start()])
                methods = re.findall(r"GET|PUT|POST|PATCH|DELETE", before.group(1)) if before else [None]
                for method in methods:
                    named.setdefault(method, set()).add(rel)
    return out


def resource(path):
    return path[len(ps.ADMIN_PREFIX):].split("/", 1)[0]


def gaps_of(root, guide=None):
    guide = guide or ps.Guide(ps.guide_pages(root))
    gaps, checked = {}, {}

    keys = [k for k in ps.yaml_paths(root) if k.terminal]
    checked["yaml"] = len(keys)
    tails = ps.parent_tail_lengths([k.path for k in keys])
    for key in keys:
        if not guide.key_documented(key.path, tails[key.path]):
            gaps[("yaml", key.path)] = {"group": re.split(r"[.\[{]", key.path)[0], "note": f"{key.owner}, {key.file}:{key.line}"}

    env = {name: files for name, files in ps.env_vars(root).items() if name.startswith("GATEWAY_")}
    checked["env"] = len(env)
    for name, files in env.items():
        if not guide.names(name):
            gaps[("env", name)] = {"group": files[0], "note": ", ".join(files[1:]) if len(files) > 1 else ""}

    helm = ps.helm_paths(root)
    checked["helm"] = len(helm)
    helm_tails = ps.parent_tail_lengths(helm)
    for path in helm:
        if not guide.key_documented(path, helm_tails[path]):
            gaps[("helm", path)] = {"group": path.split(".")[0]}

    doc = ps.openapi(root)
    ops = ps.admin_operations(doc)
    routes = {}
    for method, path, op in ops:
        routes.setdefault(path, []).append((method, op))
    lines = [(rel, line) for rel, items in guide.lines.items() for line in items if ps.ADMIN_PREFIX in line]
    mentions = route_mentions(routes, lines)
    named = {path: set().union(*by_method.values()) if by_method else set() for path, by_method in mentions.items()}
    checked["api"] = len(routes)
    for path, methods in routes.items():
        undescribed = [m for m, op in methods if not (op.get("description") or op.get("summary"))]
        by_method = mentions[path]
        unnamed = [m for m, _ in methods if not (by_method.get(None) or by_method.get(m))]
        problems = []
        if unnamed:
            problems.append("no guide page names " + ", ".join(unnamed))
        if undescribed:
            problems.append("no description in the reference for " + ", ".join(undescribed))
        if problems:
            gaps[("api", path)] = {"group": resource(path), "note": "; ".join(problems) + " (" + ", ".join(m for m, _ in methods) + ")"}

    query = ps.admin_query_parameters(doc)
    checked["api-query"] = len(query)
    for (method, path, name), param in query.items():
        schema = param.get("schema") if isinstance(param.get("schema"), dict) else {}
        if param.get("description") or schema.get("description"):
            continue
        if any(name in guide.explained[rel] or "?" + name in guide.explained[rel] for rel in named[path]):
            continue
        gaps[("api-query", f"{method} {path} ?{name}")] = {"group": resource(path)}
    return gaps, checked


def check(root=ps.ROOT, exceptions=None):
    """Returns (open gaps, stale exceptions, checked counts)."""
    gaps, checked = gaps_of(root)
    if root == ps.ROOT:
        ps.require_floors("docs coverage", checked, FLOORS)
    open_gaps, stale = ps.apply_exceptions(gaps, EXCEPTIONS if exceptions is None else exceptions)
    return open_gaps, stale, checked


def main(argv):
    return ps.gate_main(argv, "docs coverage", check, SURFACES,
                        "docs coverage: document each parameter in a published guide page (inline code on a line "
                        "that says what it is, how and where to use it), or add it to EXCEPTIONS in "
                        "scripts/check-docs-coverage.py with the statement of why")


def _self_test():
    import sys
    import unittest
    import parameter_gate_fixture as fx  # noqa: E402

    coverage = sys.modules[__name__]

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

    suite = unittest.TestSuite([
        CheckDocsCoverage('test_a_documented_tree_passes'),
        CheckDocsCoverage('test_each_surface_reports_its_undocumented_parameter'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    sys.exit(main(sys.argv[1:]))
