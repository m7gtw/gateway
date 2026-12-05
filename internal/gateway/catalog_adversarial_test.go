package gateway

import (
	"encoding/json"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// A stale account snapshot is never evidence of the account visible to a new
// credential. Failed rotation must fail closed rather than return old models.
func TestCatalogIndependentStaleCredentialRotationCannotReusePriorAccount(t *testing.T) {
	s, cookie := adminFixture(t)
	c := s.config.Load()
	c.Features["external_model_catalog"] = true
	c.Features["authenticated_provider_catalog"] = true
	c.Providers = append(c.Providers, config.Provider{ID: "independent-account", Protocol: "openai", BaseURL: "https://api.openai.com/v1", APIKey: "synthetic-account-before"})
	calls := 0
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		status, body := 200, `{"data":[{"id":"prior-account-only"}]}`
		if r.Header.Get("Authorization") != "Bearer synthetic-account-before" {
			status, body = 401, `{}`
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	path := "/api/v1/admin/catalog/models?source=openai&provider_id=independent-account"
	first := adminGet(s, path, cookie)
	var body map[string]json.RawMessage
	if first.Code != 200 || json.Unmarshal(first.Body.Bytes(), &body) != nil || string(body["stale"]) != "false" {
		t.Fatal("fresh account snapshot missing explicit state", first.Code)
	}
	s.catalogMu.Lock()
	old := s.catalogCache["openai:independent-account"]
	old.FetchedAt = time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	s.catalogCache["openai:independent-account"] = old
	s.catalogMu.Unlock()
	c.Providers[len(c.Providers)-1].APIKey = "synthetic-account-after"
	second := adminGet(s, path, cookie)
	if second.Code != 503 || calls != 2 || strings.Contains(second.Body.String(), "prior-account-only") || second.Header().Get("Warning") != "" {
		t.Fatal("failed rotated credential reused old account", second.Code, calls)
	}
	// The failed read cannot overwrite the previous source's own cache entry.
	s.catalogMu.Lock()
	retained := s.catalogCache["openai:independent-account"]
	s.catalogMu.Unlock()
	if retained.CredentialDigest != old.CredentialDigest || retained.Stale || !retained.FetchedAt.Equal(old.FetchedAt) {
		t.Fatal("failed rotated read mutated old successful snapshot")
	}
}

// Raw publication preserves an unparseable date instead of declaring retirement
// or changing the model ID. Consumers must not invent lifecycle from absence.
func TestCatalogIndependentPublishedDatesStayAdvisory(t *testing.T) {
	models, err := parseCatalog("openrouter", []byte(`{"data":[{"id":"old/model","expiration_date":"unparseable-provider-date","replaced_by":"new/model","deprecated":false},{"id":"unknown/model"}]}`))
	if err != nil || len(models) != 2 || models[0].ExpirationDate != "unparseable-provider-date" || models[0].ReplacedBy != "new/model" || models[0].ID != "old/model" || models[0].Active != nil || models[1].ExpirationDate != "" {
		t.Fatal("advisory publication changed availability or identity", err)
	}
}

// The published mode is not supplied by models.dev. Audio/image catalog rows
// must not become Chat solely because this is an LLM-oriented gateway.
func TestCatalogIndependentModelsDevDoesNotInventChatMode(t *testing.T) {
	rows := map[string]any{}
	for i := 0; i < 100; i++ {
		rows[fmt.Sprintf("audio-%03d", i)] = map[string]any{"name": "Audio", "modalities": map[string]any{"input": []string{"text"}, "output": []string{"audio"}}, "cost": map[string]any{"input": 0.1, "output": 0.2}}
	}
	providers := map[string]any{}
	for i := 0; i < 20; i++ {
		providers[fmt.Sprintf("provider-%03d", i)] = map[string]any{"models": rows}
	}
	raw, _ := json.Marshal(providers)
	models, err := parseCatalog("modelsdev", raw)
	if err != nil || len(models) != 2000 {
		t.Fatal("valid modelsdev fixture rejected", err)
	}
	for _, m := range models {
		if m.Mode != "" || len(m.OutputModalities) != 1 || m.OutputModalities[0] != "audio" {
			t.Fatal("source mode invented or modality lost", m.ID, m.Mode)
		}
	}
}
