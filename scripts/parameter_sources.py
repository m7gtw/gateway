"""Sources of truth for the operator parameters, read statically.

Shared by scripts/check-docs-coverage.py, check-config-parity.py and
check-feature-flags.py. Standard library only (the system Python of a
developer machine has no PyYAML): the Go configuration structs are read by a
small Go type parser, the OpenAPI document by a small YAML subset reader, the
Helm schema as JSON. Nothing runs; every function reads files under a root
given by the caller, so the tests point it at a scratch tree.

  yaml_paths       every YAML key path reachable from config.Config through
                   yaml struct tags, the same walk as the frozen inventory's
                   extractor (internal/config/configuration_inventory_test.go):
                   [] marks a list element, {} a map value
  env_vars         GATEWAY_* names the Go code names (non-test internal/, cmd/)
                   and the variables the shipped gateway YAML files point to
                   through *_env keys
  helm_paths       leaf key paths of deploy/helm/gateway/values.schema.json
  openapi          api/openapi.yaml as a tree; admin_operations() and
                   admin_query_parameters() read the admin API from it
  feature_catalog  FeatureCatalog of internal/config/config.go and the
                   boot-only set of RuntimeMutableFeature
  guide_pages      the docs pages the documentation site publishes
                   (docs-site/navigation.mjs), the user guide
  documented       the inline-code names a guide page explains (see below)
  exceptions       the exception-list rule shared by the three gates
"""
import json
import re
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent


# ---------------------------------------------------------------- Go structs

_GO_TOKEN = re.compile(r"""
    (?P<raw>`[^`]*`)
  | (?P<str>"(?:\\.|[^"\\\n])*")
  | (?P<rune>'(?:\\.|[^'\\\n])+')
  | (?P<block>/\*.*?\*/)
  | (?P<line>//[^\n]*)
  | (?P<nl>\n)
  | (?P<ws>[ \t\r]+)
  | (?P<ident>[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)?)
  | (?P<num>[0-9][0-9A-Za-z_.]*)
  | (?P<op>[{}()\[\],;*:=<>!&|^%+\-/.~])
""", re.S | re.X)


def _go_tokens(text):
    out = []
    for m in _GO_TOKEN.finditer(text):
        kind = m.lastgroup
        if kind in ("ws", "line"):
            continue
        if kind == "block":
            if "\n" in m.group():
                out.append(("nl", "\n"))
            continue
        out.append((kind, m.group()))
    return out


class _GoTypes:
    """Type declarations of one Go package: name -> type node, where a node
    is ("ptr", n), ("list", n), ("map", n), ("struct", fields), ("name", id)
    or ("other",); a field is (name or None if embedded, node, tag, line)."""

    def __init__(self):
        self.types = {}
        self.sources = {}

    def add_file(self, rel, text):
        toks = _go_tokens(text)
        line_of = []
        line = 1
        for kind, value in toks:
            line_of.append(line)
            if kind == "nl":
                line += 1
            elif kind in ("raw", "str"):
                line += value.count("\n")
        self._toks, self._lines, self._rel = toks, line_of, rel
        i, depth = 0, 0
        while i < len(toks):
            kind, value = toks[i]
            if value in ("{", "(", "["):
                depth += 1
            elif value in ("}", ")", "]"):
                depth -= 1
            elif kind == "ident" and value == "type" and depth == 0:
                i = self._type_decl(i + 1)
                continue
            i += 1

    def _skip_nl(self, i):
        while i < len(self._toks) and self._toks[i][0] == "nl":
            i += 1
        return i

    def _type_decl(self, i):
        toks = self._toks
        if toks[i][1] == "(":
            i += 1
            while True:
                i = self._skip_nl(i)
                if toks[i][1] == ")":
                    return i + 1
                if toks[i][1] == ";":
                    i += 1
                    continue
                i = self._type_spec(i)
        return self._type_spec(i)

    def _type_spec(self, i):
        name = self._toks[i][1]
        i += 1
        if self._toks[i][1] == "=":
            i += 1
        node, i = self._type(i)
        if name in self.types:
            raise ValueError(f"duplicate Go type {name} in {self._rel}")
        self.types[name] = node
        self.sources[name] = self._rel
        return i

    def _balanced(self, i, open_, close):
        depth = 0
        while i < len(self._toks):
            if self._toks[i][1] == open_:
                depth += 1
            elif self._toks[i][1] == close:
                depth -= 1
                if depth == 0:
                    return i + 1
            i += 1
        raise ValueError(f"unbalanced {open_} in {self._rel}")

    def _type(self, i):
        toks = self._toks
        kind, value = toks[i]
        if value == "*":
            node, i = self._type(i + 1)
            return ("ptr", node), i
        if value == "[":
            j = i + 1
            while toks[j][1] != "]":
                j += 1
            node, i = self._type(j + 1)
            return ("list", node), i
        if value == "(":
            node, i = self._type(i + 1)
            return node, i + 1
        if kind == "ident" and value == "map":
            j = self._balanced(i + 1, "[", "]")
            node, i = self._type(j)
            return ("map", node), i
        if kind == "ident" and value == "struct":
            return self._struct(i + 1)
        if kind == "ident" and value in ("interface",):
            return ("other",), self._balanced(i + 1, "{", "}")
        if kind == "ident" and value == "chan":
            node, i = self._type(i + 1)
            return ("other",), i
        if kind == "ident" and value == "func":
            i = self._balanced(i + 1, "(", ")")
            if toks[i][1] == "(":
                i = self._balanced(i, "(", ")")
            elif toks[i][0] == "ident" or toks[i][1] in ("*", "["):
                _, i = self._type(i)
            return ("other",), i
        if kind == "ident":
            i += 1
            if i < len(toks) and toks[i][1] == "[" and toks[i + 1][1] != "]":
                # A generic instantiation (Name[T]) is opaque here.
                i = self._balanced(i, "[", "]")
                return ("other",), i
            return ("name", value), i
        raise ValueError(f"unexpected Go token {value!r} in {self._rel} line {self._lines[i]}")

    def _struct(self, i):
        toks = self._toks
        assert toks[i][1] == "{"
        i += 1
        fields = []
        while True:
            i = self._skip_nl(i)
            if toks[i][1] == ";":
                i += 1
                continue
            if toks[i][1] == "}":
                return ("struct", fields), i + 1
            line = self._lines[i]
            names = []
            nxt = toks[i + 1]
            if toks[i][1] == "*" or (toks[i][0] == "ident" and (nxt[0] in ("nl", "raw", "str") or nxt[1] in ("}", ";"))):
                node, i = self._type(i)
                names = [None]
            else:
                names.append(toks[i][1])
                i += 1
                while toks[i][1] == ",":
                    names.append(toks[i + 1][1])
                    i += 2
                node, i = self._type(i)
            tag = ""
            if toks[i][0] in ("raw", "str"):
                tag = toks[i][1][1:-1]
                i += 1
            # One row per declaration, as the inventory's Go extractor reads
            # it (A, B T `yaml:"x"` is one key x, named by its first field).
            fields.append((names[0], node, tag, line, self._rel))


def _tag_value(tag, key):
    m = re.search(r'(?:^|\s)' + key + r':"([^"]*)"', tag)
    return m.group(1) if m else None


def go_types(root, package="internal/config"):
    types = _GoTypes()
    for path in sorted((root / package).glob("*.go")):
        if path.name.endswith("_test.go"):
            continue
        types.add_file(path.relative_to(root).as_posix(), path.read_text(encoding="utf-8"))
    return types


class YAMLKey(tuple):
    """One YAML key path: path, terminal (no key below it), owner (the Go
    struct type that declares it), file, line and owners: the owner and the
    types that embed it inline at the same YAML level, nearest first
    (admin.oidc_providers[].issuer_url: OIDC, then NamedOIDCProvider)."""
    __slots__ = ()
    path = property(lambda self: self[0])
    terminal = property(lambda self: self[1])
    owner = property(lambda self: self[2])
    file = property(lambda self: self[3])
    line = property(lambda self: self[4])
    owners = property(lambda self: self[5])


def yaml_paths(root=ROOT, package="internal/config", start="Config"):
    """[YAMLKey] sorted by path, the walk of extractConfigurationContract:
    only tagged exported fields, an embedded field only with
    yaml:",inline", yaml:"-" skipped."""
    types = go_types(root, package).types
    if start not in types:
        raise SystemExit(f"parameter sources: type {start} not found in {package}")
    rows = []

    def walk(node, path, owner, seen, chain=()):
        kind = node[0]
        if kind == "ptr":
            walk(node[1], path, owner, seen, chain)
        elif kind == "list":
            walk(node[1], path + "[]", owner, seen, chain)
        elif kind == "map":
            walk(node[1], path + "{}", owner, seen, chain)
        elif kind == "name" and node[1] in types:
            if node[1] in seen:
                raise SystemExit(f"parameter sources: recursive Go type {node[1]}")
            walk(types[node[1]], path, node[1], seen | {node[1]}, (node[1],) + chain)
        elif kind == "struct":
            for name, child, tag, line, rel in node[1]:
                if not tag or (name is not None and not name[:1].isupper()):
                    continue
                value = _tag_value(tag, "yaml")
                if value is None:
                    continue
                parts = value.split(",")
                key = parts[0]
                if key == "" and "inline" in parts:
                    walk(child, path, owner, seen, chain)
                    continue
                if key in ("", "-"):
                    continue
                p = path + "." + key if path else key
                rows.append([p, True, owner, rel, line, chain or (owner,)])
                walk(child, p, owner, seen, ())

    walk(("name", start), "", start, frozenset())
    rows.sort(key=lambda r: r[0])
    paths = sorted(r[0] for r in rows)
    below = set()
    for p in paths:
        for i, c in enumerate(p):
            if c in ".[{" and i:
                below.add(p[:i])
    for row in rows:
        row[1] = row[0] not in below
    return [YAMLKey(r) for r in rows]


def parent_tail_lengths(paths):
    """{path: n}: how many trailing keys of its parent block tell that block
    from every other parent block of paths: 1 for a unique parent name
    (routing), 2 or more when several blocks share it (quotas.policies,
    content_capture.policies)."""
    parents = {tuple(plain_path(p).split(".")[:-1]) for p in paths}
    out = {}
    for p in paths:
        parent = tuple(plain_path(p).split(".")[:-1])
        n = 1
        while n < len(parent) and sum(1 for q in parents if q[-n:] == parent[-n:]) > 1:
            n += 1
        out[p] = max(1, min(n, len(parent))) if parent else 1
    return out


def plain_path(path):
    """models[].routing.strategy -> models.routing.strategy."""
    return path.replace("[]", "").replace("{}", "")


# -------------------------------------------------------------- environment

ENV_LITERAL = re.compile(r'"(GATEWAY_[A-Z0-9_]*[A-Z0-9])"')
# A *_env key names a variable: block (key_env: X), list item (- sha256_env: X)
# or flow mapping ({sha256_env: X}); key names may hold digits (sha256_env).
ENV_KEY = re.compile(r'(?:^|[\s{,])[a-z][a-z0-9_]*_env:\s*["\']?([A-Z][A-Z0-9_]*)', re.M)
# The gateway YAML files the project ships: the base profile, the Helm chart's
# copy and the offline bundle's.
SHIPPED_YAML = ("config/gateway.yaml", "deploy/helm/gateway/files/gateway.yaml", "deploy/offline/gateway.yaml")


def env_vars(root=ROOT):
    """{name: [file, ...]}: GATEWAY_* string literals of non-test Go code in
    internal/ and cmd/ (GATEWAY_TEST_* is the test harness), and the
    variables the shipped gateway YAML files name through *_env keys (the
    docs gate keeps the GATEWAY_* ones)."""
    found = {}
    for top in ("internal", "cmd"):
        for path in sorted((root / top).rglob("*.go")):
            if path.name.endswith("_test.go"):
                continue
            rel = path.relative_to(root).as_posix()
            code = re.sub(r"(?m)//.*$", "", path.read_text(encoding="utf-8"))
            for name in ENV_LITERAL.findall(code):
                if not name.startswith("GATEWAY_TEST_"):
                    found.setdefault(name, []).append(rel)
    for rel in SHIPPED_YAML:
        shipped = root / rel
        if shipped.is_file():
            text = re.sub(r"(?m)(^|\s)#.*$", r"\1", shipped.read_text(encoding="utf-8"))
            for name in ENV_KEY.findall(text):
                found.setdefault(name, []).append(rel)
    return {k: sorted(set(v)) for k, v in sorted(found.items())}


# --------------------------------------------------------------------- Helm

def helm_paths(root=ROOT):
    """Leaf key paths of the Helm values schema (a key with no properties of
    its own); list items and map values keep their parent's path."""
    rel = "deploy/helm/gateway/values.schema.json"
    schema = json.loads((root / rel).read_text(encoding="utf-8"))
    out = []

    def children(node):
        if not isinstance(node, dict):
            return {}
        props = dict(node.get("properties") or {})
        for keyword in ("items", "additionalProperties"):
            sub = node.get(keyword)
            if isinstance(sub, dict):
                props.update(children(sub))
        return props

    def walk(node, prefix):
        for key, child in children(node).items():
            path = prefix + key
            if children(child):
                walk(child, path + ".")
            else:
                out.append(path)

    walk(schema, "")
    return sorted(set(out))


# ------------------------------------------------------------------ OpenAPI

class _YAML:
    """The subset of YAML the OpenAPI document uses: block mappings and
    sequences, flow mappings and sequences, quoted and plain scalars, block
    scalars (| and >), comments. Scalars stay strings."""

    def __init__(self, text):
        self.lines = []
        for raw in text.splitlines():
            stripped = raw.strip()
            if not stripped or stripped.startswith("#"):
                self.lines.append(None)
                continue
            self.lines.append(raw.rstrip())
        self.i = 0
        self.anchors = {}

    @staticmethod
    def indent(line):
        return len(line) - len(line.lstrip(" "))

    def next_line(self):
        while self.i < len(self.lines) and self.lines[self.i] is None:
            self.i += 1
        return self.lines[self.i] if self.i < len(self.lines) else None

    def parse(self):
        line = self.next_line()
        if line is None:
            return None
        return self.block(self.indent(line))

    def block(self, indent):
        line = self.next_line()
        if line.lstrip().startswith("- ") or line.strip() == "-":
            return self.sequence(indent)
        return self.mapping(indent)

    def sequence(self, indent):
        out = []
        while True:
            line = self.next_line()
            if line is None or self.indent(line) != indent or not (line.lstrip().startswith("- ") or line.strip() == "-"):
                return out
            rest = line.lstrip()[1:].lstrip()
            if not rest:
                self.i += 1
                nxt = self.next_line()
                out.append(self.block(self.indent(nxt)) if nxt is not None and self.indent(nxt) > indent else None)
                continue
            if self.is_key(rest):
                # "- key: value" opens a mapping whose keys sit two columns in.
                self.lines[self.i] = " " * (indent + 2) + rest
                out.append(self.mapping(indent + 2))
                continue
            self.i += 1
            out.append(self.scalar_or_flow(rest, indent))

    # A plain key may hold ":" not followed by a space (/v1beta/models/{model}:generateContent).
    KEY = re.compile(r"""^('[^']*'|"(?:\\.|[^"\\])*"|[^\s'"{\[#](?:[^:\s]|[ \t]+(?!#)|:(?!\s|$))*):(?:\s+|$)""")

    def is_key(self, text):
        return bool(self.KEY.match(text)) and not text.startswith(("{", "["))

    def mapping(self, indent):
        out = {}
        while True:
            line = self.next_line()
            if line is None or self.indent(line) != indent:
                return out
            text = line.strip()
            m = self.KEY.match(text)
            if not m:
                raise ValueError(f"openapi: line {self.i + 1}: not a mapping key: {text[:60]}")
            key = self.unquote(m.group(1))
            rest = text[m.end():].strip()
            # An anchor (&id001) names the value an alias (*id001) repeats.
            anchor = re.match(r"&(\S+)\s*", rest)
            if anchor:
                rest = rest[anchor.end():]
            self.i += 1
            if not rest or rest.startswith("#"):
                nxt = self.next_line()
                if nxt is not None and (self.indent(nxt) > indent or (self.indent(nxt) == indent and nxt.lstrip().startswith("- "))):
                    out[key] = self.block(self.indent(nxt))
                else:
                    out[key] = None
            elif rest[0] in "|>":
                out[key] = self.block_scalar(indent)
            elif re.fullmatch(r"\*\S+", rest) and rest[1:] in self.anchors:
                out[key] = self.anchors[rest[1:]]
            else:
                out[key] = self.scalar_or_flow(rest, indent)
            if anchor:
                self.anchors[anchor.group(1)] = out[key]

    def block_scalar(self, indent):
        parts = []
        while self.i < len(self.lines):
            line = self.lines[self.i]
            if line is not None and self.indent(line) <= indent:
                break
            parts.append((line or "").strip())
            self.i += 1
        return " ".join(p for p in parts if p)

    def scalar_or_flow(self, text, indent):
        if text[0] in "{[":
            # A flow collection may continue on the next lines.
            while not self.flow_closed(text):
                text += " " + self.lines[self.i].strip()
                self.i += 1
            value, _ = self.flow(text, 0)
            return value
        if text[0] in "'\"":
            # A quoted scalar may continue on the next lines.
            while not self.quote_closed(text):
                text += " " + (self.lines[self.i] or "").strip()
                self.i += 1
            return self.unquote(text.split(" #")[0].strip() if text[0] == "'" else text)
        # A plain scalar may continue on more-indented lines.
        while self.i < len(self.lines):
            nxt = self.lines[self.i]
            if nxt is None or self.indent(nxt) <= indent or self.is_key(nxt.strip()) or nxt.lstrip().startswith("- "):
                break
            text += " " + nxt.strip()
            self.i += 1
        return re.sub(r"\s+#.*$", "", text)

    @staticmethod
    def quote_closed(text):
        q = text[0]
        i = 1
        while i < len(text):
            if q == '"' and text[i] == "\\":
                i += 2
                continue
            if text[i] == q:
                if q == "'" and i + 1 < len(text) and text[i + 1] == "'":
                    i += 2
                    continue
                return True
            i += 1
        return False

    @staticmethod
    def flow_closed(text):
        depth, quote, i, last = 0, None, 0, "{"
        while i < len(text):
            c = text[i]
            if quote:
                if quote == '"' and c == "\\":
                    i += 2
                    continue
                if c == quote:
                    quote = None
                i += 1
                continue
            if c != " ":
                # A quote opens a scalar only where a scalar starts (an
                # apostrophe inside a plain scalar is text: source's units).
                opens = last in "{[,:"
                last = c
                if c in "'\"" and opens:
                    quote = c
                    i += 1
                    continue
            if c in "'\"":
                pass
            elif c in "{[":
                depth += 1
            elif c in "}]":
                depth -= 1
                if depth == 0:
                    return True
            i += 1
        return False

    @staticmethod
    def unquote(text):
        text = text.strip()
        if len(text) >= 2 and text[0] == text[-1] == "'":
            return text[1:-1].replace("''", "'")
        if len(text) >= 2 and text[0] == text[-1] == '"':
            try:
                return json.loads(text)
            except ValueError:
                return text[1:-1]
        return text

    def flow(self, text, i):
        """Parses a flow value at text[i]; returns (value, next index)."""
        while text[i] == " ":
            i += 1
        c = text[i]
        if c == "{":
            out = {}
            i += 1
            while True:
                while text[i] in " ,":
                    i += 1
                if text[i] == "}":
                    return out, i + 1
                key, i = self.flow_scalar(text, i, key=True)
                while text[i] == " ":
                    i += 1
                if text[i] == ":":
                    value, i = self.flow(text, i + 1)
                else:
                    value = None
                out[key] = value
        if c == "[":
            out = []
            i += 1
            while True:
                while text[i] in " ,":
                    i += 1
                if text[i] == "]":
                    return out, i + 1
                value, i = self.flow(text, i)
                out.append(value)
        return self.flow_scalar(text, i)

    def flow_scalar(self, text, i, key=False):
        if text[i] in "'\"":
            q = text[i]
            j = i + 1
            while True:
                if q == '"' and text[j] == "\\":
                    j += 2
                    continue
                if text[j] == q:
                    if q == "'" and j + 1 < len(text) and text[j + 1] == "'":
                        j += 2
                        continue
                    break
                j += 1
            return self.unquote(text[i:j + 1]), j + 1
        j = i
        while j < len(text) and text[j] not in ",}]" and not (text[j] == ":" and (key or j + 1 == len(text) or text[j + 1] == " ")):
            j += 1
        return text[i:j].strip(), j


def read_yaml(text):
    return _YAML(text).parse()


def openapi(root=ROOT):
    return read_yaml((root / "api/openapi.yaml").read_text(encoding="utf-8"))


METHODS = ("get", "put", "post", "patch", "delete")
ADMIN_PREFIX = "/api/v1/admin/"


def _resolve(doc, node):
    seen = 0
    while isinstance(node, dict) and "$ref" in node and seen < 20:
        ref = node["$ref"]
        if not ref.startswith("#/"):
            return {}
        target = doc
        for part in ref[2:].split("/"):
            part = part.replace("~1", "/").replace("~0", "~")
            if isinstance(target, list):
                target = target[int(part)] if part.isdigit() and int(part) < len(target) else {}
            else:
                target = (target or {}).get(part, {})
        node = target
        seen += 1
    return node if isinstance(node, dict) else {}


def admin_operations(doc):
    """[(method, path, operation)] of the admin API, sorted."""
    out = []
    for path, item in sorted((doc.get("paths") or {}).items()):
        if not path.startswith(ADMIN_PREFIX) or not isinstance(item, dict):
            continue
        for method in METHODS:
            if isinstance(item.get(method), dict):
                out.append((method.upper(), path, item[method]))
    return out


def admin_query_parameters(doc):
    """{(method, path, name): parameter} for the query parameters of each
    admin operation (path-level parameters included, $ref resolved). Path
    parameters are part of the route; header parameters are the session's
    CSRF token and caching headers, the same on every operation."""
    out = {}
    for method, path, op in admin_operations(doc):
        item = doc["paths"][path]
        params = list(item.get("parameters") or []) + list(op.get("parameters") or [])
        for p in params:
            p = _resolve(doc, p)
            if p.get("in") == "query" and p.get("name"):
                out[(method, path, p["name"])] = p
    return out


def schema_properties(doc, schema, depth=0):
    """{name: subschema} of a schema, following $ref, allOf/oneOf/anyOf,
    items and additionalProperties (the element's properties)."""
    schema = _resolve(doc, schema)
    out = {}
    if depth > 12 or not isinstance(schema, dict):
        return out
    for name, sub in (schema.get("properties") or {}).items():
        out[name] = sub
    for keyword in ("allOf", "oneOf", "anyOf"):
        for sub in schema.get(keyword) or []:
            out.update(schema_properties(doc, sub, depth + 1))
    for keyword in ("items", "additionalProperties"):
        if isinstance(schema.get(keyword), dict):
            out.update(schema_properties(doc, schema[keyword], depth + 1))
    return out


def property_pairs(doc):
    """Every (parent property, child property) and every property name of
    every schema in the document, $ref followed: the shape of the API
    fields, used to find a YAML key in the API."""
    names, pairs = set(), set()
    visited = set()

    def visit(schema, parent, depth):
        schema = _resolve(doc, schema) if isinstance(schema, dict) else {}
        key = (id(schema), parent)
        if depth > 8 or key in visited:
            return
        visited.add(key)
        for name, sub in schema_properties(doc, schema).items():
            names.add(name)
            if parent:
                pairs.add((parent, name))
            visit(sub, name, depth + 1)

    for name, schema in ((doc.get("components") or {}).get("schemas") or {}).items():
        visit(schema, None, 0)

    def bodies(node, depth=0):
        if depth > 12:
            return
        if isinstance(node, dict):
            if "schema" in node and isinstance(node["schema"], dict):
                visit(node["schema"], None, 0)
            for value in node.values():
                bodies(value, depth + 1)
        elif isinstance(node, list):
            for value in node:
                bodies(value, depth + 1)

    bodies(doc.get("paths") or {})
    return names, pairs


# ------------------------------------------------------------ feature flags

FEATURE = re.compile(r'^\t\{"([a-z0-9_]+)", "([A-Z][^"]*)", "((?:\\.|[^"\\])*)"\},?$', re.M)
BOOT_ONLY = re.compile(r'name != "([a-z0-9_]+)"')


def feature_catalog(root=ROOT):
    """([(id, group, description)], boot-only ids) from internal/config/config.go."""
    rel = "internal/config/config.go"
    text = (root / rel).read_text(encoding="utf-8")
    start = text.find("var FeatureCatalog = ")
    end = text.find("\n}\n", start)
    if start < 0 or end < 0:
        raise SystemExit(f"parameter sources: FeatureCatalog not found in {rel}")
    block = text[start:end]
    flags = FEATURE.findall(block)
    rows = len(re.findall(r'^\t\{"', block, re.M))
    if rows != len(flags):
        raise SystemExit(f"parameter sources: {rows} FeatureCatalog rows but {len(flags)} read in {rel}; the row format changed")
    body = re.search(r"func RuntimeMutableFeature\(name string\) bool \{(.*?)\n\}", text, re.S)
    if not body:
        raise SystemExit(f"parameter sources: RuntimeMutableFeature not found in {rel}")
    return flags, set(BOOT_ONLY.findall(body.group(1)))


# --------------------------------------------------------------- the guide

def guide_pages(root=ROOT):
    """{docs/<file>.md: text} for every page docs-site/navigation.mjs
    publishes, the user guide; engineering records outside it never count."""
    nav = (root / "docs-site/navigation.mjs").read_text(encoding="utf-8")
    nav = nav.split("export function", 1)[0]
    nav = re.sub(r"(?m)^\s*//.*$", "", nav)
    files = []
    for items in re.findall(r"items:\s*\[([^\]]*)\]", nav):
        files += re.findall(r'"([^"]+)"', items)
    pages = {}
    for file in files:
        rel = f"docs/{file}.md"
        path = root / rel
        if path.is_file():
            pages[rel] = path.read_text(encoding="utf-8")
    if not pages:
        raise SystemExit("parameter sources: no published page found through docs-site/navigation.mjs")
    return pages


CODE_SPAN = re.compile(r"(`+)(.+?)\1")
WORD = re.compile(r"[A-Za-z][A-Za-z'-]+")
# How many words of prose a line needs beside its code to explain it.
MIN_WORDS = 3


def explained_spans(text):
    """Yields (code span, line number) for each inline code span on a line
    that explains something, outside fenced code blocks:
      - a line with at least MIN_WORDS words of prose once code spans,
        links' targets and Markdown marks are removed (a table row's other
        cells count), or
      - the first cell of a reference table row with at least two more
        non-empty cells (| `totp.digits` | `6` | `6` or `8` |: the key, its
        default and its range); the other cells' code are values.
    A YAML example or a bare list of names shows a key; it does not say what
    it is."""
    fence = None
    for number, line in enumerate(text.splitlines(), 1):
        stripped = line.lstrip()
        marker = fence_marker(stripped, fence)
        if marker is not False:
            fence = marker
            continue
        if fence is not None or "`" not in line:
            continue
        spans = [s for _, s in CODE_SPAN.findall(line)]
        if not spans:
            continue
        prose = CODE_SPAN.sub(" ", line)
        prose = re.sub(r"\]\([^)]*\)", "]", prose)
        if len(WORD.findall(prose)) >= MIN_WORDS:
            for span in spans:
                yield span.strip(), number
            continue
        if stripped.startswith("|"):
            # Cells split on | outside code spans (a code span may hold |).
            cells = [c.strip() for c in CODE_SPAN.sub(lambda m: m.group().replace("|", "\0"), stripped.strip("|")).split("|")]
            if len([c for c in cells if c]) >= 3 and cells[0]:
                for _, span in CODE_SPAN.findall(cells[0].replace("\0", "|")):
                    yield span.strip(), number


def span_names(span):
    """The names a code span can document: the span itself, its first word,
    and the part before =, : or a space (`GATEWAY_X=1`, `server.listen: :8080`,
    `?team=` and `features.ui: true` name GATEWAY_X, server.listen, team and
    features.ui)."""
    out = {span}
    head = re.split(r"[\s=:]", span, maxsplit=1)[0]
    out.add(head)
    out.add(head.lstrip("?&").rstrip(",;"))
    # The guide's shorthand for sibling keys: `rollout.maxSurge/maxUnavailable`
    # names rollout.maxSurge and rollout.maxUnavailable (a route starts with /).
    siblings = re.fullmatch(r"([A-Za-z_][\w\-\[\]{}]*(?:\.[A-Za-z_][\w\-\[\]{}]*)*\.)([A-Za-z_]\w*(?:/[A-Za-z_]\w*)+)", head)
    if siblings:
        out |= {siblings.group(1) + leaf for leaf in siblings.group(2).split("/")}
    return {n for n in out if n}


# Reference pages that list parameters across domains (where each is set,
# which registry definition it has). They point to the guide; a key, variable
# or flag that only they name is not explained anywhere.
META_PAGES = frozenset({"docs/configuration-parity.md", "docs/parameter-registry.md"})
def fence_marker(stripped, fence):
    """False when the line is not a fence line; otherwise the fence open
    after it (None once closed). A fence opens with three or more ` or ~ and
    an optional info string; it closes only with the same character, at least
    as many, and nothing else on the line (CommonMark)."""
    m = re.match(r"(`{3,}|~{3,})(.*)$", stripped)
    if not m:
        return False
    if fence is None:
        return m.group(1)
    if m.group(1)[0] == fence[0] and len(m.group(1)) >= len(fence) and not m.group(2).strip():
        return None
    return False


HEADING = re.compile(r"^#{1,6}\s")


def page_sections(text):
    """[section index] per line (1-based list): a section runs from one
    heading to the next, outside fenced code."""
    out, section, fence = [0], 0, None
    for line in text.splitlines():
        stripped = line.lstrip()
        marker = fence_marker(stripped, fence)
        if marker is not False:
            fence = marker
        elif fence is None and HEADING.match(line):
            section += 1
        out.append(section)
    return out


class Guide:
    """What the guide explains, page by page and section by section.

    explained[page]  names an explaining line of the page carries in inline
                     code (explained_spans, span_names)
    spans[page]      the explaining spans themselves
    lines[page]      the explaining lines, whole (for routes and their methods)
    The pages of META_PAGES are read but credit nothing: an entry must be on a
    page of the guide proper.
    """

    def __init__(self, pages, meta=META_PAGES):
        self.pages = pages
        self.explained, self.spans, self.lines = {}, {}, {}
        self.anywhere = {}
        self.placeholders = []
        # (page, section) -> names explained there, keys its code names as
        # a block, and (parent, child) keys of its YAML examples.
        self.section_explained, self.section_heads = {}, {}
        for rel, text in pages.items():
            if rel in meta:
                self.explained[rel], self.spans[rel], self.lines[rel] = set(), [], []
                continue
            sections = page_sections(text)
            names = set()
            spans = []
            text_lines = text.splitlines()
            explaining = []
            for span, number in explained_spans(text):
                spans.append(span)
                if not explaining or explaining[-1][0] != number:
                    explaining.append((number, text_lines[number - 1]))
                found = span_names(span)
                # `ingress.hosts[].paths[].pathType` also names the schema
                # path ingress.hosts.paths.pathType, which has no list marks.
                found |= {plain_path(n) for n in found if "[]" in n or "{}" in n}
                names |= found
                self.section_explained.setdefault((rel, sections[number]), set()).update(found)
            self.spans[rel] = spans
            self.lines[rel] = [line for _, line in explaining]
            self.explained[rel] = names
            for name in names:
                self.anywhere.setdefault(name, set()).add(rel)
                # A placeholder key (`<queue>.job_timeout_seconds`) stands
                # for every key in its place.
                if re.search(r"<[A-Za-z_][\w-]*>", name) and "." in name:
                    pattern = re.escape(name)
                    pattern = re.sub(r"<[A-Za-z_][\w-]*>", r"[^.\\[\\]{}]+", pattern.replace(r"\<", "<").replace(r"\>", ">"))
                    self.placeholders.append((re.compile(pattern), rel))
            self._blocks(rel, text, sections)
        # name -> the sections that explain it, for the bare-key rule.
        self.leaf_sections = {}
        for where, names in self.section_explained.items():
            for name in names:
                self.leaf_sections.setdefault(name, []).append(where)

    def _blocks(self, rel, text, sections):
        """Records, per section, the block paths it names: the key paths in
        inline code of its headings and of its tables' first cells (each
        with its prefixes: `content_capture.policies[]` names
        content_capture and content_capture.policies), and the key chains
        of its fenced YAML examples (models.routing). Values and code in
        prose name no block."""
        fence, stack = None, []
        for number, line in enumerate(text.splitlines(), 1):
            where = (rel, sections[number])
            stripped = line.lstrip()
            marker = fence_marker(stripped, fence)
            if marker is not False:
                fence, stack = marker, []
                continue
            if fence is not None:
                key = re.match(r"^(\s*)(- )?([A-Za-z_][A-Za-z0-9_-]*):", line)
                if key:
                    indent = len(key.group(1)) + (2 if key.group(2) else 0)
                    while stack and stack[-1][0] >= indent:
                        stack.pop()
                    stack.append((indent, key.group(3)))
                    self.section_heads.setdefault(where, set()).add(".".join(k for _, k in stack))
                continue
            if HEADING.match(line):
                cells = [line]
            elif stripped.startswith("|"):
                cells = [stripped.strip("|").split("|")[0]] if "`" in stripped else []
            else:
                cells = []
            for cell in cells:
                for _, span in CODE_SPAN.findall(cell):
                    head = re.split(r"[\s=:]", span.strip(), maxsplit=1)[0]
                    if re.fullmatch(r"[a-z_][\w.\[\]{}<>-]*", head) and not head.startswith(("/", ".")):
                        keys = plain_path(head).split(".")
                        for i in range(1, len(keys) + 1):
                            self.section_heads.setdefault(where, set()).add(".".join(keys[:i]))

    def names(self, name):
        """The pages that explain name."""
        return self.anywhere.get(name, set())

    def key_documented(self, path, parent_keys=1):
        """A key path (models[].routing.strategy, rollout.maxSurge) is
        documented when an explaining line of a guide page names it in inline
        code as
          - its whole path, with or without the [] and {} marks, or a
            dotted tail that holds the leaf and the parent's last
            parent_keys keys (routing.strategy; quotas.policies.disabled,
            since policies.disabled is ambiguous), or
          - its own key (strategy), in a section (heading to heading) that
            names the block holding it: a key path in a heading, in a
            table's first cell or as the key chain of a YAML example (see
            _blocks), the per-block tables of the guide. The block is matched
            by its last parent_keys keys: the gate asks for two or more when
            several blocks share the parent's name (quotas.policies and
            content_capture.policies). When those keys are the parent's
            whole path (a top-level block such as agents, or every key of
            a nested one), the block must be named from the top: the tail
            of a longer path (public_hub.agents) is another block. A bare
            key elsewhere on the page, a parent named in another section or
            in prose does not count.
        A <placeholder> key stands for any key in its place
        (`<queue>.job_timeout_seconds`). A top-level key needs its own name
        explained. Returns the pages."""
        marked = path.split(".")
        plain = plain_path(path).split(".")
        found = set()
        tails = {path}
        for keys in (marked, plain):
            for i in range(max(1, len(keys) - parent_keys)):
                tails.add(".".join(keys[i:]))
        # A map value's key is a placeholder too: margins{}.percent is
        # margins.<provider>.percent.
        keyed = path.replace("{}", ".<key>").split(".")
        placeholder_tails = tails | {".".join(keyed[i:]) for i in range(len(keyed))}
        for tail in tails:
            found |= self.names(tail)
        for tail in placeholder_tails:
            for pattern, rel in self.placeholders:
                if pattern.fullmatch(tail):
                    found.add(rel)
        if len(plain) > 1:
            leaf = plain[-1]
            tail = ".".join(plain[-1 - parent_keys:-1])
            # A tail that is the parent's whole path (agents, models.routing)
            # names it from the top: public_hub.agents is another block.
            whole = parent_keys >= len(plain) - 1
            for where in self.leaf_sections.get(leaf, ()):
                heads = self.section_heads.get(where, ())
                if tail in heads or (not whole and any(h.endswith("." + tail) for h in heads)):
                    found.add(where[0])
        return found


def documented(pages):
    """{name: {page, ...}} for every name an explaining line of a guide page
    carries in inline code (explained_spans)."""
    return Guide(pages).anywhere


# --------------------------------------------------------------- exceptions

def apply_exceptions(gaps, exceptions):
    """gaps: {(surface, name): detail}; exceptions: [(surface, [names],
    statement)]. Returns (open gaps, stale entries). An exception names exact
    gaps: a listed name that is not a gap (now covered, renamed or gone) is
    stale and fails, so the list cannot rot; an entry without a statement
    fails too."""
    excepted = set()
    stale = []
    for surface, names, statement in exceptions:
        if not statement or not statement.strip():
            stale.append(f"{surface}: an exception without a statement of why: {', '.join(names)}")
        for name in names:
            if (surface, name) in gaps:
                excepted.add((surface, name))
            else:
                stale.append(f"{surface} {name!r} is not a gap (covered, renamed or gone): remove it from the exceptions ({statement})")
    open_gaps = {k: v for k, v in gaps.items() if k not in excepted}
    return open_gaps, stale


def require_floors(name, checked, floors):
    """A source that suddenly reads far less than it held when its gate was
    written changed format; reading nothing would pass silently. Raises
    SystemExit naming each surface under its floor."""
    low = [f"{surface} read {checked.get(surface, 0)} (at least {least} expected)" for surface, least in floors.items()
           if checked.get(surface, 0) < least]
    if low:
        raise SystemExit(f"{name}: a source of truth changed format: " + "; ".join(low))


def print_gaps(title, gaps, stale, surfaces, checked, out):
    """Prints the gaps grouped by surface and group (a root key, a file, an
    API resource), with counts; checked is {surface: items checked}."""
    print(f"{title}: {len(gaps)} gap(s), {len(stale)} other problem(s)", file=out)
    for surface in surfaces:
        items = sorted((name, detail) for (s, name), detail in gaps.items() if s == surface)
        print(f"\n[{surface}] {len(items)} gap(s) of {checked.get(surface, 0)} checked", file=out)
        groups = {}
        for name, detail in items:
            groups.setdefault(detail.get("group", ""), []).append((name, detail))
        for group in sorted(groups):
            rows = groups[group]
            if group:
                print(f"  {group} ({len(rows)})", file=out)
            for name, detail in rows:
                note = detail.get("note")
                print(f"    {name}" + (f"  -- {note}" if note else ""), file=out)
    for s in stale:
        print(f"problem: {s}", file=out)


def gate_main(argv, name, run, surfaces, advice, note=None):
    """The command line every gate shares: --report prints every gap and
    exits 0 (the measuring mode, which never turns the gate red), and with
    --summary only the counts per surface (how the quality gate runs it
    while a gate only measures); without --report the gate lists open gaps and
    stale exceptions on stderr and fails on any. run() returns (gaps,
    stale, checked)."""
    import sys
    if [a for a in argv if a not in ("--report", "--summary")] or ("--summary" in argv and "--report" not in argv):
        print(f"usage: {name} [--report [--summary]]", file=sys.stderr)
        return 2
    gaps, stale, checked = run()
    if "--summary" in argv:
        counts = ", ".join(f"{s} {sum(1 for (x, _) in gaps if x == s)}/{checked.get(s, 0)}" for s in surfaces)
        print(f"{name} (report only): {len(gaps)} gap(s): {counts}; {len(stale)} other problem(s)")
        return 0
    if "--report" in argv:
        print_gaps(name, gaps, stale, surfaces, checked, sys.stdout)
        return 0
    if gaps or stale:
        print_gaps(name, gaps, stale, surfaces, checked, sys.stderr)
        print(advice, file=sys.stderr)
        return 1
    extra = f"; {note()}" if note else ""
    print(f"{name}: no gap ({', '.join(f'{checked.get(s, 0)} {s}' for s in surfaces)} checked){extra}")
    return 0


def _self_test():
    import sys
    import unittest
    import parameter_gate_fixture as fx  # noqa: E402

    ps = sys.modules[__name__]

    class GoStructs(unittest.TestCase):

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

        def test_a_recursive_type_stops_the_walk(self):
            root = fx.tree(self, {"internal/config/config.go": fx.replace("\tBranding string `yaml:\"branding\"`\n", "\tSelf *Inline `yaml:\"self\"`\n")})
            with self.assertRaises(SystemExit):
                ps.yaml_paths(root)

    suite = unittest.TestSuite([
        GoStructs('test_a_recursive_type_stops_the_walk'),
        GoStructs('test_walk_rules'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())
