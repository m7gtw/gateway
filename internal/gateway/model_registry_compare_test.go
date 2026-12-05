package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func compareModels(t *testing.T) []registryModel {
	t.Helper()
	models, e := parseRegistryCostMap([]byte(`{"lab/Exact Text":{"litellm_provider":"lab","mode":"chat","input_cost_per_token":1e-18,"supports_function_calling":false,"max_input_tokens":128000},"lab/exact text":{"litellm_provider":"lab","mode":"chat"},"lab/Exact Text-2026":{"litellm_provider":"lab","mode":"chat"},"lab/Image":{"litellm_provider":"lab","mode":"image_generation","output_cost_per_image":0.04},"lab/Unknown":{"litellm_provider":"lab"}}`))
	if e != nil {
		t.Fatal(e)
	}
	return models
}
func comparedID(t *testing.T, models []registryModel, label, mode string) string {
	t.Helper()
	for _, m := range models {
		if m.ModelID == label && m.Mode == mode {
			return m.ID
		}
	}
	t.Fatal("missing model", label)
	return ""
}
func TestRegistryCompareOrderedSelectionExplicitFactsAndExactECI(t *testing.T) {
	models := compareModels(t)
	ids := []string{comparedID(t, models, "Image", "image_generation"), comparedID(t, models, "Exact Text", "chat"), comparedID(t, models, "exact text", "chat"), comparedID(t, models, "Exact Text-2026", "chat"), comparedID(t, models, "Unknown", "")}
	snapshot := registryResearchSnapshot{Models: models, Sources: []registrySource{{Source: "cost_map", DataSHA256: strings.Repeat("a", 64)}}, Warnings: []string{"source-warning"}}
	out, known := selectRegistryComparison(snapshot, registryCompareQuery{IDs: ids, IncludeGeneralECI: true})
	if !known || len(out.Models) != 5 {
		t.Fatal("selection")
	}
	source := modelRankingsSnapshot{Source: "epoch_eci", Unit: "eci_points", DataSHA256: strings.Repeat("b", 64), Models: []modelRanking{{Rank: 17, Model: "Exact Text", Name: "Published display", Score: "52.250", CILow: "50", CIHigh: "55", SourceDate: "2026-01-01"}}, Warnings: []string{"general_capability_only"}}
	applyRegistryGeneralECI(&out, source)
	for i, id := range ids {
		if out.Models[i].Model.ID != id {
			t.Fatal("selection reordered")
		}
	}
	if out.Models[0].GeneralECI.Status != "not_applicable" || out.Models[4].GeneralECI.Status != "not_applicable" {
		t.Fatal("nontext/unknown mode got benchmark")
	}
	match := out.Models[1]
	if match.GeneralECI.Status != "matched" || match.GeneralECI.Result.Rank != 17 || match.GeneralECI.Result.Score != "52.250" || out.GeneralECISource.Unit != "eci_points" {
		t.Fatal("source original rank/score changed")
	}
	if out.Models[2].GeneralECI.Status != "unmatched" || out.Models[3].GeneralECI.Status != "unmatched" {
		t.Fatal("fuzzy/case/date join")
	}
	if value, known := match.Model.Offers[0].Features["supports_function_calling"]; !known || value {
		t.Fatal("published false lost")
	}
	if (*match.Model.Columns)["input_price"].Value != "0.000000000000000001" {
		t.Fatal("summary precision")
	}
	out.Models[1].Model.Offers[0].Features["supports_function_calling"] = true
	out.Sources[0].DataSHA256 = "changed"
	out.GeneralECISource.Warnings[0] = "changed"
	if snapshot.Sources[0].DataSHA256 == "changed" || source.Warnings[0] == "changed" {
		t.Fatal("source metadata shallow copied")
	}
	for _, m := range models {
		if m.ID == ids[1] && m.Offers[0].Features["supports_function_calling"] {
			t.Fatal("source facts mutated")
		}
	}
	off, _ := selectRegistryComparison(snapshot, registryCompareQuery{IDs: ids})
	for _, m := range off.Models {
		if m.GeneralECI.Status != "not_requested" || m.GeneralECI.Result != nil {
			t.Fatal("benchmark requested implicitly")
		}
	}
	if _, known := selectRegistryComparison(snapshot, registryCompareQuery{IDs: []string{"m_" + strings.Repeat("f", 64)}}); known {
		t.Fatal("unknown selected ID dropped")
	}
}
func TestRegistryCompareQueryCanonicalBounds(t *testing.T) {
	id := "m_" + strings.Repeat("a", 64)
	other := "m_" + strings.Repeat("b", 64)
	for _, q := range []string{"", "?models=", "?models=alias", "?models=" + id + "," + id, "?models=" + id + "&models=" + other, "?models=" + strings.Join([]string{id, other, "m_" + strings.Repeat("c", 64), "m_" + strings.Repeat("d", 64), "m_" + strings.Repeat("e", 64), "m_" + strings.Repeat("f", 64), "m_" + strings.Repeat("0", 64)}, ","), "?models=" + id + "&include_general_eci=TRUE", "?models=" + id + "&url=https://evil", "?models=" + id + "&include_general_eci=true&include_general_eci=false"} {
		if _, e := parseRegistryCompareQuery(httptest.NewRequest("GET", "/"+q, nil)); e == nil {
			t.Fatal("invalid compare query", q)
		}
	}
	got, e := parseRegistryCompareQuery(httptest.NewRequest("GET", "/?models="+other+","+id+"&include_general_eci=true", nil))
	if e != nil || !slices.Equal(got.IDs, []string{other, id}) || !got.IncludeGeneralECI {
		t.Fatal("valid selection lost order")
	}
}
func TestRegistryCompareHTTPIndependentFlagOptionalSourceAndPrivacy(t *testing.T) {
	s := registryGateway(t)
	c := s.config.Load()
	c.Features["model_registry_compare"] = true
	c.Features["model_rankings"] = false
	c.Features["external_model_catalog"] = false
	c.Features["model_registry_filters"] = false
	c.Features["model_registry_providers"] = false
	c.Models[0].ID = "private-alias-canary"
	models := compareModels(t)
	exact := comparedID(t, models, "Exact Text", "chat")
	image := comparedID(t, models, "Image", "image_generation")
	var epochCalls atomic.Int32
	offline := false
	epoch := rankingsArchive(t, rankingRow("Exact Text", "52.25", "50", "55"))
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("X-Request-Id") == "" || r.Header.Get("traceparent") == "" {
			t.Error("source privacy/IDs")
		}
		if r.URL.String() == epochRankingsURL {
			epochCalls.Add(1)
			if offline {
				return nil, errors.New("secret-upstream-canary")
			}
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(epoch))}, nil
		}
		if r.URL.String() != registryCostMapURL {
			t.Error("unapproved source")
		}
		raw, _ := json.Marshal(map[string]map[string]any{"lab/Exact Text": {"litellm_provider": "lab", "mode": "chat", "input_cost_per_token": 1e-18, "supports_function_calling": false, "max_input_tokens": 128000}, "lab/Image": {"litellm_provider": "lab", "mode": "image_generation"}})
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(raw))}, nil
	})
	get := func(ids, selector string) *httptest.ResponseRecorder {
		return adminGet(s, "/v1/registry/compare?models="+ids+selector, "")
	}
	off := get(exact, "")
	if off.Code != 200 || epochCalls.Load() != 0 || !strings.Contains(off.Body.String(), `"status":"not_requested"`) {
		t.Fatal("include-off fetched benchmark", off.Code)
	}
	nontext := get(image, "&include_general_eci=true")
	if nontext.Code != 200 || epochCalls.Load() != 0 || !strings.Contains(nontext.Body.String(), `"status":"not_applicable"`) {
		t.Fatal("nontext fetched benchmark")
	}
	unknown := get("m_"+strings.Repeat("f", 64), "&include_general_eci=true")
	if unknown.Code != 404 || epochCalls.Load() != 0 {
		t.Fatal("unknown selection fetched benchmark")
	}
	matched := get(image+","+exact, "&include_general_eci=true")
	var body registryComparison
	if matched.Code != 200 || json.Unmarshal(matched.Body.Bytes(), &body) != nil || body.Models[1].GeneralECI.Status != "matched" || body.GeneralECISource == nil || epochCalls.Load() != 1 {
		t.Fatal("public exact benchmark", matched.Code, matched.Body.String())
	}
	if strings.Contains(matched.Body.String(), "private-alias-canary") {
		t.Fatal("private configuration disclosed")
	}
	s.catalogMu.Lock()
	s.rankingsCache = nil
	s.catalogMu.Unlock()
	offline = true
	partial := get(exact, "&include_general_eci=true")
	if partial.Code != 200 || !strings.Contains(partial.Body.String(), `"status":"unavailable"`) || !strings.Contains(partial.Body.String(), "general_eci_unavailable") || strings.Contains(partial.Body.String(), "secret-upstream-canary") {
		t.Fatal("optional outage lost safe source model facts")
	}
	c.Features["model_registry_compare"] = false
	if get(exact, "").Code != 404 || !strings.Contains(adminGet(s, "/v1/registry/models", "").Body.String(), `"compare_enabled":false`) {
		t.Fatal("comparison flag boundary")
	}
}
func TestRegistryCompareSharedBudgetKeepsStaleRankingsButCallerCancellationWins(t *testing.T) {
	s := registryGateway(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["model_registry_compare"] = true })
	stamp := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	old := modelRankingsSnapshot{Source: "epoch_eci", DataSHA256: strings.Repeat("c", 64), FetchedAt: stamp, Warnings: []string{"original"}, Models: []modelRanking{{Model: "Exact Text", Score: "2"}}}
	s.rankingsCache = &old
	sem := make(chan struct{}, 1)
	sem <- struct{}{}
	s.catalogFetchMu.Store("rankings:epoch_eci", sem)
	operation, expire := context.WithCancelCause(context.Background())
	expire(context.DeadlineExceeded)
	got, e := s.lookupModelRankings(context.Background(), operation, time.Second, time.Minute)
	if e != nil || !got.Stale || got.DataSHA256 != old.DataSHA256 || !got.FetchedAt.Equal(stamp) {
		t.Fatal("expired admission budget lost original ECI", e)
	}
	caller, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e = s.lookupModelRankings(caller, operation, time.Second, time.Minute); !errors.Is(e, context.Canceled) {
		t.Fatal("caller cancellation became stale success")
	}
	if old.Stale || slices.Contains(old.Warnings, "source_refresh_failed") {
		t.Fatal("fallback mutated original source")
	}
	s.rankingsCache = nil
	if _, e = s.lookupModelRankings(context.Background(), operation, time.Second, time.Minute); e == nil {
		t.Fatal("missing source became empty success")
	}
}

func TestRegistryCompareOneOuterDeadlineAcrossSources(t *testing.T) {
	s := registryGateway(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["model_registry_compare"] = true })
	models := compareModels(t)
	id := comparedID(t, models, "Exact Text", "chat")
	zip := rankingsArchive(t, rankingRow("Exact Text", "2", "1", "3"))
	var primaryDeadline time.Time
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		deadline, known := r.Context().Deadline()
		if !known {
			t.Error("source missing operation deadline")
		}
		body := []byte(`{"lab/Exact Text":{"litellm_provider":"lab","mode":"chat"}}`)
		if r.URL.String() == registryCostMapURL {
			primaryDeadline = deadline
		} else if r.URL.String() == epochRankingsURL {
			if !deadline.Equal(primaryDeadline) {
				t.Error("optional source reset outer operation deadline")
			}
			body = zip
		} else {
			t.Error("unexpected source")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body))}, nil
	})
	got := adminGet(s, "/v1/registry/compare?models="+id+"&include_general_eci=true", "")
	if got.Code != 200 || primaryDeadline.IsZero() {
		t.Fatal("comparison common operation budget", got.Code)
	}
}
