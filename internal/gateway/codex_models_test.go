package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// codexFixture: "public" (chat only, the fixture default), "coder" and
// "coder-alias" (responses, alias_of), "secret" (responses, not in the key)
// and "off" (responses, disabled).
func codexFixture(t *testing.T) *Server {
	t.Helper()
	s := fixture(t, "http://localhost:1/v1")
	c := s.config.Load()
	c.Features["openai_responses"] = true
	c.Features["model_aliases"] = true
	target := []config.Target{{Provider: "a", Model: "upstream-model", MaxInputTokens: 128000}}
	c.Models = append(c.Models,
		config.Model{ID: "coder", Capabilities: []string{"chat", "responses"}, Targets: append(target, config.Target{Provider: "a", Model: "upstream-two", MaxInputTokens: 64000})},
		config.Model{ID: "coder-alias", AliasOf: "coder"},
		config.Model{ID: "secret", Capabilities: []string{"responses"}, Targets: target},
		config.Model{ID: "off", Disabled: true, Capabilities: []string{"responses"}, Targets: target},
		config.Model{ID: "unknown-window", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "a", Model: "upstream-model"}}},
	)
	c.Keys[0].AllowedModels = []string{"public", "coder", "coder-alias", "off", "unknown-window"}
	return s
}

func listModels(s *Server, query string, header map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", "/v1/models"+query, nil)
	r.Header.Set("Authorization", "Bearer "+testToken)
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func TestCodexModelCatalogShapeAndAllowedAliases(t *testing.T) {
	s := codexFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["codex_model_catalog"] = true })
	for _, version := range []string{"0.163.0", "0.99.1", "1.0.0-alpha.3"} {
		got := listModels(s, "?client_version="+version, map[string]string{"originator": "codex_exec"})
		var out struct {
			Models []map[string]any `json:"models"`
		}
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil || got.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(version, got.Code, got.Body.String())
		}
		var slugs []string
		for _, m := range out.Models {
			slugs = append(slugs, m["slug"].(string))
		}
		// Only Responses aliases the key may call, in declaration order:
		// never the chat-only, unlisted or disabled ones.
		if strings.Join(slugs, ",") != "coder,coder-alias,unknown-window" {
			t.Fatal(version, slugs, got.Body.String())
		}
		first := out.Models[0]
		for field, want := range map[string]any{"display_name": "coder", "shell_type": "default", "visibility": "list", "supported_in_api": true, "priority": float64(0), "base_instructions": codexVendoredPrompt, "support_verbosity": false, "context_window": float64(64000)} {
			if first[field] != want {
				t.Fatal(version, field, first[field])
			}
		}
		// Every field the client requires is present, unknown ones neutral.
		for _, field := range []string{"description", "default_reasoning_level", "supported_reasoning_levels", "truncation_policy", "experimental_supported_tools"} {
			if _, ok := first[field]; !ok {
				t.Fatal(version, "missing", field)
			}
		}
		if out.Models[1]["priority"] != float64(1) || out.Models[1]["context_window"] != float64(64000) {
			t.Fatal("alias entry", out.Models[1])
		}
		if _, ok := out.Models[2]["context_window"]; ok {
			t.Fatal("an undeclared window must be omitted, not guessed", out.Models[2])
		}
		for _, leak := range []string{"secret", `"off"`, "public", "localhost", "upstream"} {
			if strings.Contains(got.Body.String(), leak) {
				t.Fatal("catalog exposes", leak, got.Body.String())
			}
		}
	}
}

func TestCodexModelCatalogRespectsRouteScopeAndResponsesFlag(t *testing.T) {
	s := codexFixture(t)
	c := s.config.Load()
	c.Features["codex_model_catalog"] = true
	c.Keys[0].Scopes = []string{"route:models", "route:chat"}
	if got := listModels(s, "?client_version=0.163.0", nil); got.Code != 200 || got.Body.String() != "{\"models\":[]}\n" {
		t.Fatal("key without route:responses", got.Code, got.Body.String())
	}
	c.Keys[0].Scopes = []string{"route:models", "route:responses"}
	c.Features["openai_responses"] = false
	got := listModels(s, "?client_version=0.163.0", nil)
	if got.Code != 200 || got.Body.String() != "{\"models\":[]}\n" {
		t.Fatal("responses disabled", got.Code, got.Body.String())
	}
	if got := listModels(s, "?client_version=0.163.0", map[string]string{"Authorization": "Bearer wrong"}); got.Code != 401 {
		t.Fatal("unauthenticated catalog", got.Code)
	}
}

// The standard answer stays byte for byte what it was: with the flag off
// (even for the client), and with the flag on for any other request.
func TestCodexModelCatalogLeavesStandardListUnchanged(t *testing.T) {
	s := codexFixture(t)
	c := s.config.Load()
	want := `{"data":[{"created":0,"id":"public","object":"model","owned_by":"m7gtw"},{"created":0,"id":"coder","object":"model","owned_by":"m7gtw"},{"created":0,"id":"coder-alias","object":"model","owned_by":"m7gtw"},{"created":0,"id":"unknown-window","object":"model","owned_by":"m7gtw"}],"object":"list"}` + "\n"
	codexHeaders := map[string]string{"originator": "codex_cli_rs", "User-Agent": "codex_cli_rs/0.163.0 (Mac OS 26.6.2; arm64) unknown"}
	check := func(name, query string, header map[string]string) {
		t.Helper()
		got := listModels(s, query, header)
		if got.Code != 200 || !bytes.Equal(got.Body.Bytes(), []byte(want)) || got.Header().Get("Cache-Control") != "" {
			t.Fatal(name, got.Code, got.Body.String(), got.Header())
		}
	}
	c.Features["codex_model_catalog"] = false
	check("flag off, plain", "", nil)
	check("flag off, client", "?client_version=0.163.0", codexHeaders)
	c.Features["codex_model_catalog"] = true
	check("flag on, plain", "", nil)
	check("flag on, client headers without version", "", codexHeaders)
	for _, bad := range []string{"", "latest", "0.163", "0.163.0;drop", strings.Repeat("9", 7) + ".0.0"} {
		check("flag on, invalid version "+bad, "?client_version="+bad, codexHeaders)
	}
}

// Regressions: the team plan must grant responses itself (another
// capability of the same model is not enough), a wildcard pattern is never a
// callable slug, and route:* or * cover the responses route.
func TestCodexModelCatalogPlanScopesAndWildcardPattern(t *testing.T) {
	c := &config.Config{Features: map[string]bool{"openai_responses": true, "chat_completions": true, "feature_plan_entitlements": true}}
	model := config.Model{ID: "coder", Capabilities: []string{"chat", "responses"}}
	wildcard := config.Model{ID: "openai/*", Capabilities: []string{"responses"}}
	listed := []listedModel{{id: "openai/*", model: wildcard}, {id: "coder", model: model}, {id: "openai/gpt-x", model: wildcard}}
	slugs := func(k *config.Key, rights map[string]bool) string {
		t.Helper()
		r := httptest.NewRequest("GET", "/v1/models?client_version=0.163.0", nil)
		if rights != nil {
			r = r.WithContext(context.WithValue(r.Context(), featureAdmissionKey{}, &featureAdmission{team: "platform", rights: rights}))
		}
		w := httptest.NewRecorder()
		writeCodexModels(w, r, c, k, listed)
		var out struct {
			Models []struct {
				Slug string `json:"slug"`
			} `json:"models"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, m := range out.Models {
			ids = append(ids, m.Slug)
		}
		return strings.Join(ids, ",")
	}
	all := &config.Key{Scopes: []string{"*"}}
	if got := slugs(all, map[string]bool{"chat_completions": true}); got != "" {
		t.Fatal("plan without openai_responses lists", got)
	}
	if got := slugs(all, nil); got != "" {
		t.Fatal("no plan admission lists", got)
	}
	if got := slugs(all, map[string]bool{"openai_responses": true}); got != "coder,openai/gpt-x" {
		t.Fatal("plan with openai_responses", got)
	}
	c.Features["feature_plan_entitlements"] = false
	for _, scopes := range [][]string{{"*"}, {"route:*"}, {"route:models", "route:responses"}} {
		if got := slugs(&config.Key{Scopes: scopes}, nil); got != "coder,openai/gpt-x" {
			t.Fatal(scopes, got)
		}
	}
	if got := slugs(&config.Key{Scopes: []string{"route:models", "route:chat"}}, nil); got != "" {
		t.Fatal("route:chat only lists", got)
	}
}
