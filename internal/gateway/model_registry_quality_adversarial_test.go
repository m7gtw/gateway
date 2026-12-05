package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestIndependentPublicQualityGlobalScaleAndProjectionIsolation(t *testing.T) {
	a, b, z := rankingRow("same/A", "0.000000000000000000001", "0", "1"), rankingRow("same/B", "0", "", ""), rankingRow("same/Z", "-1", "-2", "0")
	a[6] = "Other"
	b[6] = "Exact Org"
	z[6] = ""
	rows, e := parseEpochRankings(rankingsArchive(t, a, b, z))
	if e != nil {
		t.Fatal(e)
	}
	original := modelRankingsSnapshot{Models: rows, Warnings: []string{"sample_counts_unpublished"}, Unit: "eci_points"}
	out := projectRegistryQuality(original, registryQualityQuery{Organization: "Exact Org", Limit: 50})
	if out.Total != 1 || out.Rows[0].Rank != 2 || out.Rows[0].Score != "0" || out.Rows[0].CILow != "" || !slices.Equal(out.Facets.Organizations, []string{"Exact Org", "Other"}) {
		t.Fatal("filtered rerank, zero/unknown confusion, or filtered facets", out)
	}
	out.Rows[0].Score = "99"
	out.Warnings[0] = "changed"
	if original.Models[1].Score != "0" || original.Warnings[0] != "sample_counts_unpublished" {
		t.Fatal("public projection aliases shared cache")
	}
	unknown := projectRegistryQuality(original, registryQualityQuery{Limit: 1, Offset: 2})
	if unknown.Rows[0].Rank != 3 || unknown.Rows[0].Organization != "" || unknown.Rows[0].Score != "-1" || unknown.Source.Unit != "eci_points" {
		t.Fatal("invented percent/popularity/organization", unknown)
	}
}

func TestIndependentPublicQualityAuthorityAdmissionAndPrivateBoundary(t *testing.T) {
	s := registryGateway(t)
	calls := qualityWire(t, s)
	c := s.config.Load()
	c.Features["external_model_catalog"] = false
	c.Features["model_rankings"] = false
	c.Features["model_registry_general_benchmarks"] = false
	c.Features["public_model_hub"] = false
	c.Features["docs_site"] = false
	c.Models[0].ID = "private-alias-review-canary"
	if got := adminGet(s, "/v1/registry/quality", ""); got.Code != 404 || calls.Load() != 0 {
		t.Fatal("operator flag bypass")
	}
	c.Features["model_registry_general_benchmarks"] = true
	for i := 0; i < cap(s.heavyLimit); i++ {
		s.heavyLimit <- struct{}{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest("GET", "/v1/registry/quality", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != 499 || calls.Load() != 0 {
		t.Fatal("canceled public request consumed source", w.Code)
	}
	for i := 0; i < cap(s.heavyLimit); i++ {
		<-s.heavyLimit
	}
	for _, q := range []string{"alias=private-alias-review-canary", "url=https://private.invalid", "q=x&q=y"} {
		if got := adminGet(s, "/v1/registry/quality?"+q, ""); got.Code != 400 || calls.Load() != 0 {
			t.Fatal("private selector/URL accepted", q, got.Code)
		}
	}
	got := adminGet(s, "/v1/registry/quality?organization=Alpha", "")
	var body registryQualityResponse
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &body) != nil || body.Rows[0].Rank != 2 || body.HubEnabled || body.DocsEnabled || strings.Contains(got.Body.String(), "private-alias-review-canary") {
		t.Fatal("public source confused with private authorization or metadata", got.Code, got.Body.String())
	}
	if got := adminGet(s, "/api/v1/admin/model-rankings", ""); got.Code == 200 {
		t.Fatal("public disclosure authorized admin")
	}
	before := calls.Load()
	c.Features["model_registry_general_benchmarks"] = false
	if got := adminGet(s, "/v1/registry/quality", ""); got.Code != 404 || calls.Load() != before {
		t.Fatal("warm cache bypassed withdrawn publication")
	}
}
