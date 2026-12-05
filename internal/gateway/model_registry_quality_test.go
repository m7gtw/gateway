package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func qualityFixture(t *testing.T) []byte {
	a, b, c := rankingRow("literal/a", "1.000000000000000000001", "1", "2"), rankingRow("literal/b", "1", "", ""), rankingRow("literal/c", "-2", "-3", "-1")
	a[6] = "Zed"
	b[6] = "Alpha"
	c[6] = ""
	return rankingsArchive(t, a, b, c)
}
func TestRegistryQualityGlobalRanksFullFacetsAndExactUnknownFacts(t *testing.T) {
	rows, e := parseEpochRankings(qualityFixture(t))
	if e != nil {
		t.Fatal(e)
	}
	snapshot := modelRankingsSnapshot{Source: "epoch_eci", Unit: "eci_points", Models: rows, Warnings: []string{"sample_counts_unpublished"}}
	out := projectRegistryQuality(snapshot, registryQualityQuery{Organization: "Alpha", Limit: 50})
	if out.Total != 1 || len(out.Rows) != 1 || out.Rows[0].Rank != 2 || out.Rows[0].Score != "1" || out.Rows[0].CILow != "" || !slices.Equal(out.Facets.Organizations, []string{"Alpha", "Zed"}) {
		t.Fatal("lost globalrank/fullfacet/unknown", out)
	}
	out = projectRegistryQuality(snapshot, registryQualityQuery{Limit: 1, Offset: 2})
	if out.Rows[0].Model != "literal/c" || out.Rows[0].Rank != 3 || out.Rows[0].Organization != "" || out.Rows[0].Score != "-2" || out.Rows[0].CILow != "-3" {
		t.Fatal("invented org/score semantics", out)
	}
	out = projectRegistryQuality(snapshot, registryQualityQuery{Q: "LITERAL/A", Limit: 50})
	if out.Total != 1 || out.Rows[0].Score != "1.000000000000000000001" {
		t.Fatal("rounded score or case search", out)
	}
	out = projectRegistryQuality(snapshot, registryQualityQuery{Q: "private-alias-canary", Limit: 50})
	if out.Total != 0 || len(out.Rows) != 0 || len(out.Facets.Organizations) != 2 {
		t.Fatal("empty source query or facets")
	}
}
func TestRegistryQualityStrictQuery(t *testing.T) {
	for _, raw := range []string{"q=x&q=y", "organization=", "organization=%20Lab", "q=trailing%20", "q=%00", "limit=01", "limit=201", "offset=-1", "offset=10001", "source=epoch_eci", "url=https://evil", "q=" + url.QueryEscape(strings.Repeat("é", 129)), "organization=" + strings.Repeat("x", 4097)} {
		if _, e := parseRegistryQualityQuery(httptest.NewRequest("GET", "/?"+raw, nil)); e == nil {
			t.Fatal("unsafe query", raw)
		}
	}
	q, e := parseRegistryQualityQuery(httptest.NewRequest("GET", "/?organization=Lab&limit=1&offset=2", nil))
	if e != nil || q.Limit != 1 || q.Offset != 2 || q.Organization != "Lab" {
		t.Fatal(q, e)
	}
}
func qualityWire(t *testing.T, s *Server) *atomic.Int32 {
	t.Helper()
	body := qualityFixture(t)
	var calls atomic.Int32
	s.catalogClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.URL.String() != epochRankingsURL || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Request-Id") == "" || r.Header.Get("traceparent") == "" {
			t.Error("private/catalog/credential or missingcorrelation", r.URL)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
	})}
	return &calls
}
func TestRegistryQualityPublicAuthorityAndHubAvailability(t *testing.T) {
	s := registryGateway(t)
	calls := qualityWire(t, s)
	c := s.config.Load()
	c.Features["model_rankings"] = false
	c.Features["external_model_catalog"] = false
	c.Features["public_model_hub"] = false
	c.Features["model_registry_general_benchmarks"] = false
	c.Models[0].ID = "private-alias-canary"
	if got := adminGet(s, "/v1/registry/quality", ""); got.Code != 404 || calls.Load() != 0 {
		t.Fatal("disabled quality fetched source")
	}
	c.Features["model_registry_general_benchmarks"] = true
	got := adminGet(s, "/v1/registry/quality?organization=Alpha", "")
	var out registryQualityResponse
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil || !out.GeneralBenchmarksEnabled || out.HubEnabled || out.Total != 1 || out.Rows[0].Rank != 2 || calls.Load() != 1 || got.Header().Get("Cache-Control") != "no-store" || strings.Contains(got.Body.String(), "private-alias-canary") {
		t.Fatal("public ECI boundary", got.Code, got.Body.String())
	}
	if got := adminGet(s, "/api/v1/admin/model-rankings", ""); got.Code == 200 {
		t.Fatal("public quality authorized private endpoint")
	}
	c.Features["public_model_hub"] = true
	got = adminGet(s, "/v1/registry/quality", "")
	out = registryQualityResponse{}
	if json.Unmarshal(got.Body.Bytes(), &out) != nil || !out.HubEnabled || calls.Load() != 1 {
		t.Fatal("safe Hub flag/cache metadata", got.Code)
	}
}
func TestRegistryQualityAdmissionCancellationAndSourceFailure(t *testing.T) {
	s := registryGateway(t)
	calls := qualityWire(t, s)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["model_registry_general_benchmarks"] = true })
	for i := 0; i < cap(s.heavyLimit); i++ {
		s.heavyLimit <- struct{}{}
	}
	if got := adminGet(s, "/v1/registry/quality", ""); got.Code != 503 || calls.Load() != 0 {
		t.Fatal("saturatedquality egress")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequest("GET", "/v1/registry/quality", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 499 || calls.Load() != 0 {
		t.Fatal("caller priority", w.Code)
	}
	for i := 0; i < cap(s.heavyLimit); i++ {
		<-s.heavyLimit
	}
	if got := adminGet(s, "/v1/registry/quality", ""); got.Code != 200 || len(s.heavyLimit) != 0 {
		t.Fatal("slot leak")
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.ModelRegistry.CacheTTL = "1m" })
	s.catalogMu.Lock()
	s.rankingsCache.FetchedAt = time.Unix(1, 0).UTC()
	oldHash, oldTime := s.rankingsCache.DataSHA256, s.rankingsCache.FetchedAt
	s.catalogMu.Unlock()
	s.catalogClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("private-transport-canary") })
	got := adminGet(s, "/v1/registry/quality", "")
	var out registryQualityResponse
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil || !out.Source.Stale || out.Source.DataSHA256 != oldHash || !out.Source.FetchedAt.Equal(oldTime) || got.Header().Get("Warning") == "" || strings.Contains(got.Body.String(), "private-transport-canary") {
		t.Fatal("stale source failure provenance", got.Code, got.Body.String())
	}
}

func TestRegistryQualityNavigationRespectsDisclosureFlags(t *testing.T) {
	s := registryGateway(t)
	c := s.config.Load()
	c.Features["public_model_hub"] = false
	c.Features["model_registry_general_benchmarks"] = false
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != registryCostMapURL {
			t.Fatal("navigation fetched unrelated source", r.URL)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(registryFixture))}, nil
	})
	// The documentation link needs a site to point at.
	c.DocsSite.URL = "https://docs.example.com/"
	for _, enabled := range []bool{false, true} {
		c.Features["docs_site"] = enabled
		c.Features["public_model_hub"] = enabled
		c.Features["model_registry_general_benchmarks"] = enabled
		got := adminGet(s, "/v1/registry/models", "")
		var out map[string]json.RawMessage
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
			t.Fatal(got.Code)
		}
		for _, field := range []string{"hub_enabled", "general_benchmarks_enabled", "docs_enabled"} {
			var value bool
			if json.Unmarshal(out[field], &value) != nil || value != enabled {
				t.Fatal("misleading disclosure link", field, enabled, string(out[field]))
			}
		}
		if enabled && !strings.Contains(got.Body.String(), `"docs_site_url":"https://docs.example.com/"`) {
			t.Fatal("documentation root missing", got.Body.String()[:200])
		}
	}
	// The flag alone, with no published address or local build, links nowhere.
	c.DocsSite.URL = ""
	got := adminGet(s, "/v1/registry/models", "")
	if !strings.Contains(got.Body.String(), `"docs_enabled":false`) || !strings.Contains(got.Body.String(), `"docs_site_url":""`) {
		t.Fatal("documentation link without a site")
	}
}
