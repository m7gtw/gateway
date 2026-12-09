"""A scratch repository for the parameter gates' tests.

CLEAN is a small tree in which every source of truth agrees: each YAML key,
GATEWAY_* variable, Helm value, admin route and query parameter is explained
in a published page, exists in the API contract and the console, and each
feature flag is documented and runtime mutable. Every check passes on it; a
test reintroduces one gap with an edit and expects the gate to name it.
"""
import json
from pathlib import Path
import shutil
import tempfile

FLAGS = [(f"flag_{i}", "Group", f"Flag {i} capability") for i in range(100)] + [
    ("ui", "Console", "Boot: the console"),
    ("semantic_cache", "Cache", "Semantic cache with an \\\"embedding\\\" model"),
]

CONFIG_GO = '''package config

// Config is the YAML root.
type Config struct {
	Server   ServerConfig    `yaml:"server" json:"server"`
	Models   []Model         `yaml:"models"`
	Features map[string]bool `yaml:"features"`
	Cache    *CacheConfig    `yaml:"cache_backend"`
	Inline   `yaml:",inline"`
	hidden   int    `yaml:"hidden"`
	Skip     string `yaml:"-"`
	Untagged string
}

type (
	ServerConfig struct {
		ReadTimeout string `yaml:"read_timeout"` // a comment with a } brace
	}
	Model struct {
		ID      string `yaml:"id"`
		Routing struct {
			Strategy string `yaml:"strategy"`
		} `yaml:"routing"`
	}
)

type Inline struct {
	Branding string `yaml:"branding"`
}

/* A block comment with type Ghost struct { X int `yaml:"x"` } in it. */
type CacheConfig struct {
	URLEnv string `yaml:"url_env"`
}

const configEnv = "GATEWAY_CONFIG"

// FeatureCatalog is the flag registry.
var FeatureCatalog = []struct{ ID, Group, Description string }{
''' + "".join(f'\t{{"{i}", "{g}", "{d}"}},\n' for i, g, d in FLAGS) + '''}

func KnownFeature(name string) bool { return name != "" }

// RuntimeMutableFeature excludes boot flags.
func RuntimeMutableFeature(name string) bool {
	return KnownFeature(name)
}
'''

ADMIN_GO = '''package gateway

func (s *Server) featureCatalogView(c *config.Config, overrides map[string]bool) []map[string]any {
	out := make([]map[string]any, 0, len(config.FeatureCatalog))
	for _, f := range config.FeatureCatalog {
		out = append(out, map[string]any{"id": f.ID, "group": f.Group, "enabled": c.FeatureOn(f.ID), "runtime_mutable": config.RuntimeMutableFeature(f.ID)})
	}
	return out
}
'''

PAGES_TSX = '''export function ConfigurationPage({ config }: { config: Config | null }) {
  const features = (config?.feature_catalog || []).filter((f) => matches(f));
  async function changeFeature(id: string, enabled?: boolean) {
    await api(
      `/features/${encodeURIComponent(id)}`,
      { method: enabled === undefined ? "DELETE" : "PUT" },
    );
  }
  return (
    <div>
      {features.map((feature) => (
        <div key={feature.id}>
          {feature.runtime_mutable && (
            <button onClick={() => void changeFeature(feature.id, !feature.enabled)}>Toggle</button>
          )}
        </div>
      ))}
    </div>
  );
}
'''

OPENAPI = '''openapi: 3.1.0
info: {title: Gateway, version: '1'}
paths:
  /api/v1/admin/features/{id}:
    parameters:
      - {name: id, in: path, required: true, schema: {type: string}}
    put:
      operationId: setFeature
      description: Override a runtime-mutable feature.
      parameters: [{$ref: '#/components/parameters/CSRFToken'}]
      requestBody:
        content:
          application/json:
            schema:
              type: object
              properties:
                enabled: {type: boolean}
      responses:
        '200': {description: "ok"}
  /api/v1/admin/models:
    get:
      operationId: listModels
      description: |
        Lists the models: the
        caller's view.
      parameters:
        - name: team
          in: query
          schema: {type: string}
        - {name: limit, in: query, description: "At most this many models, the server's cap applies", schema: {type: integer}}
      responses:
        '200':
          description: The models
          content:
            application/json:
              schema:
                type: object
                properties:
                  models:
                    type: array
                    items: {$ref: '#/components/schemas/Model'}
components:
  parameters:
    CSRFToken: {name: X-CSRF-Token, in: header, required: true, schema: {type: string}}
  schemas:
    Model:
      type: object
      properties:
        id: {type: string, description: 'The alias: what clients call'}
        routing:
          type: object
          properties:
            strategy: {type: string, enum: [ordered, weighted]}
    ConfigView:
      type: object
      properties:
        features: {type: object, additionalProperties: {type: boolean}}
        branding: {type: string}
        cache_backend:
          allOf:
            - {$ref: '#/components/schemas/CacheView'}
    CacheView:
      type: object
      properties:
        url_env: {type: string}
'''

HELM_SCHEMA = {
    "type": "object",
    "properties": {
        "replicaCount": {"type": "integer"},
        "rollout": {"type": "object", "properties": {"maxSurge": {"type": "integer"}}},
    },
}

GUIDE = '''# Configuration

| Key | Default | What it does |
| --- | --- | --- |
| `server.read_timeout` | `30s` | How long the gateway waits for a request body |
| `models[].id` | none | The alias clients call |
| `features` | catalog defaults | Turns the gateway's capabilities on or off |
| `branding` | none | The product name the console shows |
| `cache_backend.url_env` | none | Names the variable that holds the cache URL |

Each model routes its calls:

```yaml
models:
  - id: chat
    routing:
      strategy: ordered
```

- `strategy` picks how the gateway orders the targets.

`GATEWAY_CONFIG` is the path of the YAML file the gateway reads at startup.
Set `GATEWAY_CACHE_URL` to the address of the cache the gateway shares.

With Helm, `replicaCount` sets how many gateway Pods run, and
`rollout.maxSurge` bounds the extra Pods during a rolling upgrade.

`GET /api/v1/admin/models` lists the models; `?team=` narrows the list to one team.
`PUT /api/v1/admin/features/semantic_cache` overrides one flag from the console or a script.
'''

FEATURES_PAGE = "# Feature flags\n\n| Flag | What it enables |\n| --- | --- |\n" + "".join(
    f"| `{i}` | Turns on the {d.lower()} for every team |\n" for i, _, d in FLAGS)

NAVIGATION = '''// What the site publishes.
export const navigation = [
  { label: "Get started", slug: "start", items: ["configuration"] },
  // a comment with "ignored" in quotes
  { label: "Reference", slug: "reference", groups: [{ label: "Flags", items: ["feature-flags"] }] },
];

export function pages() { return ["not-a-page"]; }
'''

CLEAN = {
    "internal/config/config.go": CONFIG_GO,
    "internal/config/config_test.go": 'package config\n\ntype TestOnly struct {\n\tX int `yaml:"x"`\n}\n\nconst e = "GATEWAY_FROM_A_TEST"\n',
    "internal/gateway/admin.go": ADMIN_GO,
    "cmd/gateway/main.go": 'package main\n\n// GATEWAY_IN_A_COMMENT is prose.\nvar test = "GATEWAY_TEST_DATABASE_URL"\nvar config = os.Getenv("GATEWAY_CONFIG")\n',
    "config/gateway.yaml": "cache_backend:\n  url_env: GATEWAY_CACHE_URL\n  # key_env: GATEWAY_COMMENTED_OUT\n",
    "deploy/helm/gateway/values.schema.json": json.dumps(HELM_SCHEMA),
    "api/openapi.yaml": OPENAPI,
    "docs-site/navigation.mjs": NAVIGATION,
    "docs/configuration.md": GUIDE,
    "docs/feature-flags.md": FEATURES_PAGE,
    "docs/records.md": "# Records\n\n`server.idle_timeout` is explained here, but the site does not publish this page.\n",
    "web/src/parameterCatalog.generated.json": json.dumps({"version": 1, "parameters": [{"key": "server.read_timeout", "group": "server"}]}),
    "web/src/ModelEditor.tsx": "export function ModelEditor({ model }) {\n  return <input value={model.routing.strategy} name={model.id} />;\n}\nconst models = [];\n",
    "web/src/settings.ts": "export type Settings = { features: Record<string, boolean>; branding?: string; cache_backend?: { url_env: string } };\n"
    "export function parseSettings(raw: Settings) {\n  return { features: raw.features, branding: raw.branding, url: raw.cache_backend?.url_env };\n}\n",
    "web/src/settings.test.ts": "const onlyInATest = { server: { idle_timeout: 1 } };\n",
    "web/src/pages.tsx": PAGES_TSX,
}


def tree(test, changes=None):
    """Writes CLEAN with changes ({path: edit(text) -> text or None to
    delete}) into a scratch directory removed after the test."""
    root = Path(tempfile.mkdtemp(prefix="parameter-gates-"))
    test.addCleanup(shutil.rmtree, root)
    files = dict(CLEAN)
    for rel, edit in (changes or {}).items():
        text = edit(files.get(rel, ""))
        if text is None:
            files.pop(rel, None)
        else:
            files[rel] = text
    for rel, text in files.items():
        (root / rel).parent.mkdir(parents=True, exist_ok=True)
        (root / rel).write_text(text, encoding="utf-8")
    return root


def append(text):
    return lambda old: old + text


def replace(old, new):
    def edit(text):
        assert old in text, old
        return text.replace(old, new)
    return edit
