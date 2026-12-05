package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// The UI reads JSON rather than Warning headers. A refresh failure must keep
// the original successful timestamp and cannot mark the stored snapshot stale.
func TestCatalogFreshnessSurvivesHTTPAndRecovers(t *testing.T) {
	for _, source := range []string{"public", "connection"} {
		t.Run(source, func(t *testing.T) {
			s, cookie := adminFixture(t)
			c := s.config.Load()
			c.Features["external_model_catalog"] = true
			c.Features["provider_model_discovery"] = true
			path, cacheKey := "/api/v1/admin/catalog/models?source=openrouter", "openrouter"
			if source == "connection" {
				path = "/api/v1/admin/catalog/models?source=connection&provider_id=" + c.Providers[0].ID
				cacheKey = "connection:" + c.Providers[0].ID
			}
			fail, calls := false, 0
			s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				status, body := 200, `{"data":[{"id":"lab/catalog-model"}]}`
				if fail {
					status, body = 503, `{}`
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
			})
			read := func(wantStale bool) catalogSnapshot {
				t.Helper()
				r := adminGet(s, path, cookie)
				var out catalogSnapshot
				var raw map[string]json.RawMessage
				if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &out) != nil || json.Unmarshal(r.Body.Bytes(), &raw) != nil {
					t.Fatal("catalog response", r.Code)
				}
				if string(raw["stale"]) != map[bool]string{true: "true", false: "false"}[wantStale] || out.Stale != wantStale {
					t.Fatal("missing or incorrect explicit freshness", string(raw["stale"]))
				}
				if strings.Contains(r.Header().Get("Warning"), "stale") != wantStale || len(out.Models) != 1 {
					t.Fatal("header/body freshness differs", r.Header(), len(out.Models))
				}
				return out
			}
			read(false)
			original := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
			s.catalogMu.Lock()
			saved := s.catalogCache[cacheKey]
			saved.FetchedAt = original
			s.catalogCache[cacheKey] = saved
			s.catalogMu.Unlock()
			fail = true
			stale := read(true)
			if stale.FetchedAt != original || calls != 2 {
				t.Fatal("refresh failure changed source time", stale.FetchedAt, calls)
			}
			s.catalogMu.Lock()
			cached := s.catalogCache[cacheKey]
			s.catalogMu.Unlock()
			if cached.Stale || cached.FetchedAt != original {
				t.Fatal("returned annotation mutated successful cache")
			}
			fail = false
			fresh := read(false)
			if fresh.FetchedAt == original || calls != 3 {
				t.Fatal("source recovery kept stale annotation", calls)
			}
			c.Features["external_model_catalog"] = false
			if r := adminGet(s, path, cookie); r.Code != 404 || calls != 3 {
				t.Fatal("disabled catalog fetched/exposed data", r.Code, calls)
			}
		})
	}
}

func TestCatalogPreservesPublishedLifecycleWithoutRetargeting(t *testing.T) {
	models, err := parseCatalog("openrouter", []byte(`{"data":[{"id":"lab/old","expiration_date":"2026-12-15","replaced_by":"lab/new","supported_parameters":["tools"]},{"id":"lab/unpublished","expiration_date":null}]}`))
	if err != nil || len(models) != 2 || models[0].ID != "lab/old" || models[0].ExpirationDate != "2026-12-15" || models[0].ReplacedBy != "lab/new" || models[0].Parameters[0] != "tools" || models[1].ExpirationDate != "" {
		t.Fatal("published lifecycle metadata lost or inferred", models, err)
	}
	if _, err = parseCatalog("openrouter", []byte(`{"data":[{"id":"lab/model","expiration_date":{"invalid":true}}]}`)); err == nil {
		t.Fatal("malformed lifecycle field accepted")
	}
	// This is advisory inventory: no active flag or configured target is
	// invented when a provider publishes a retirement/replacement date.
	if models[0].Active != nil || len(models[0].Deprecated) != 0 {
		t.Fatal("expiry was converted into invented availability")
	}
}

func TestModelsDevCatalogDoesNotInventModelMode(t *testing.T) {
	snapshot := modelsDevFixture(t, "0.59")
	text, image := false, false
	for _, model := range snapshot.Models {
		if model.Mode != "" {
			t.Fatal("invented mode without a published source field", model.ID, model.Mode)
		}
		if model.ID == "groq/llama-3.3-70b-versatile" {
			input, output, ok := textTokenRates(model)
			if !ok || input != "0.59" || output != "0.79" {
				t.Fatal("removing invented mode changed text rate resolution", input, output, ok)
			}
			text = true
		}
		if model.ID == "groq/image-only" {
			if _, _, ok := textTokenRates(model); ok || len(model.OutputModalities) != 1 || model.OutputModalities[0] != "image" {
				t.Fatal("image publication became text pricing")
			}
			image = true
		}
	}
	if !text || !image {
		t.Fatal("fixture did not cover text and image")
	}
}
