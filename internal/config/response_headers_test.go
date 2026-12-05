package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// server.response_headers.body_cost is off unless set, is read from
// YAML, and is refused without cost, like stream_cost.
func TestResponseHeadersBodyCostRequiresCost(t *testing.T) {
	t.Setenv("RESPONSE_HEADERS_TEST_KEY", "synthetic-key")
	load := func(headers string) (*Config, error) {
		raw := `version: 1
listen: ":8080"
server: {response_headers: ` + headers + `}
features: {chat_completions: true}
providers: [{id: p, protocol: openai, base_url: "https://example.com/v1", api_key_env: RESPONSE_HEADERS_TEST_KEY}]
models: [{id: public, capabilities: [chat], targets: [{provider: p, model: upstream}]}]
keys: [{id: k, principal: app, team: platform, kind: service_account, scopes: ["route:chat"], sha256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", allowed_models: [public]}]
`
		path := filepath.Join(t.TempDir(), "gateway.yaml")
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}
	c, err := load(`{cost: true}`)
	if err != nil || c.Server.ResponseHeaders.BodyCost {
		t.Fatalf("default: %v %+v", err, c)
	}
	if c, err = load(`{cost: true, body_cost: true}`); err != nil || !c.Server.ResponseHeaders.BodyCost {
		t.Fatalf("on: %v", err)
	}
	if _, err = load(`{body_cost: true}`); err == nil || !strings.Contains(err.Error(), "server.response_headers.body_cost requires server.response_headers.cost") {
		t.Fatalf("without cost: %v", err)
	}
}
