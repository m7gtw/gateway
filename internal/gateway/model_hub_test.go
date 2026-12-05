package gateway

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestPublicModelHubSafePublicationAndFlagBoundaries(t *testing.T) {
	s, _ := adminFixture(t)
	c := s.config.Load()
	c.Features["public_model_hub"] = true
	c.Features["chat_completions"] = true
	c.Features["embeddings"] = false
	c.Models = []config.Model{
		{ID: "visible", Capabilities: []string{"chat", "embeddings"}, Targets: []config.Target{{Provider: "private-provider", Model: "secret-upstream"}}, Hub: &config.ModelHubPublication{Published: true, Tags: []string{"tag"}}},
		{ID: "private", Hub: nil},
		{ID: "unpublished", Hub: &config.ModelHubPublication{Published: false}},
		{ID: "disabled", Disabled: true, Hub: &config.ModelHubPublication{Published: true}},
		{ID: "wild/*", Hub: &config.ModelHubPublication{Published: true}},
		{ID: "inactive", Capabilities: []string{"embeddings"}, Hub: &config.ModelHubPublication{Published: true}},
	}
	got := adminGet(s, "/v1/hub/models", "")
	var out struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil || len(out.Data) != 1 {
		t.Fatal("publication projection", got.Code, got.Body.String())
	}
	if len(out.Data[0]) != 5 || string(out.Data[0]["title"]) != `"visible"` || string(out.Data[0]["capabilities"]) != `["chat"]` {
		t.Fatal("unsafe/nonactive projection", got.Body.String())
	}
	if got.Header().Get("Cache-Control") != "no-store" || got.Header().Get("X-Request-Id") == "" {
		t.Fatal("public response lacks cache/correlation boundary")
	}
	if r := adminGet(s, "/v1/models", ""); r.Code != http.StatusUnauthorized {
		t.Fatal("publication granted inference discovery", r.Code)
	}
	c.Models[0].Hub.Published = false
	if r := adminGet(s, "/v1/hub/models", ""); r.Code != 200 || r.Body.String() != "{\"data\":[]}\n" {
		t.Fatal("revocation not reflected", r.Code, r.Body.String())
	}
	c.Features["public_model_hub"] = false
	for _, path := range []string{"/v1/hub/models", "/hub"} {
		if r := adminGet(s, path, ""); r.Code != 404 || r.Header().Get("Cache-Control") != "no-store" || r.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatal("flagoff exposed hub", path, r.Code)
		}
	}
	c.Features["public_model_hub"] = true
	c.Features["ui"] = false
	if r := adminGet(s, "/v1/hub/models", ""); r.Code != 404 {
		t.Fatal("UI dependency not enforced")
	}
}

func TestPublicModelHubPageUsesVerifiedEmbeddedBundle(t *testing.T) {
	s, _ := adminFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["public_model_hub"] = true })
	if unexpected := adminGet(s, "/hub/unexpected", ""); unexpected.Code != 404 {
		t.Fatal("unknown public path served administration shell", unexpected.Code)
	}
	if trailing := adminGet(s, "/hub/", ""); trailing.Code != 200 {
		t.Fatal("exact trailing slash page", trailing.Code)
	}
	r := adminGet(s, "/hub", "")
	// The page is the console's shell, the same for every visitor; with
	// console_revalidation on (its default) it revalidates by ETag.
	if r.Code != 200 || r.Header().Get("Content-Security-Policy") == "" || r.Header().Get("Cache-Control") != "no-cache" || r.Header().Get("ETag") == "" {
		t.Fatal("public page", r.Code, r.Header())
	}
}
