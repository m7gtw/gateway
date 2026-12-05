package gateway

import (
	"context"
	"encoding/json"
	"encoding/xml"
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

const historyBefore = `{"provider/Model":{"litellm_provider":"provider","mode":"chat","input_cost_per_token":1e-6,"supports_vision":false,"supported_modalities":["text","image"]},"gone":{"litellm_provider":"old","mode":"chat"}}`
const historyAfter = `{"provider/Model":{"litellm_provider":"new","mode":"chat","input_cost_per_token":0.000002,"supports_vision":true,"deprecation_date":"2027-01-01","successor_model":"Next"},"new/Added":{"litellm_provider":"new","mode":"chat","input_cost_per_token":0}}`

func historyModels(t *testing.T, raw string) []registryModel {
	t.Helper()
	v, e := parseRegistryCostMap([]byte(raw))
	if e != nil {
		t.Fatal(e)
	}
	return v
}
func testHistoryCommit() historyCommit {
	return historyCommit{strings.Repeat("a", 40), strings.Repeat("b", 40), time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)}
}
func TestHistoryCanonicalFactsAndOriginalListingIdentity(t *testing.T) {
	old := historyModels(t, historyBefore)
	equivalent := strings.Replace(historyBefore, "1e-6", "0.000001", 1)
	equivalent = strings.Replace(equivalent, `["text","image"]`, `["image","text"]`, 1)
	if events := diffRegistryHistory(old, historyModels(t, equivalent), testHistoryCommit()); len(events) != 0 {
		t.Fatal("notation/order fabricated change", events)
	}
	events := diffRegistryHistory(old, historyModels(t, historyAfter), testHistoryCommit())
	if len(events) != 3 {
		t.Fatal(events)
	}
	for _, e := range events {
		switch e.OfferID {
		case "provider/Model":
			for _, kind := range []string{"provider_changed", "provider_added", "price_changed", "capability_changed", "lifecycle_changed", "metadata_changed"} {
				if !slices.Contains(e.Kinds, kind) {
					t.Fatal("missing change", kind, e)
				}
			}
			if slices.Contains(e.Kinds, "listing_added") || e.Before.ID != e.After.ID || e.Before.Prices[0].Amount != "0.000001" || e.After.Prices[0].Amount != "0.000002" {
				t.Fatal("changed group manufactured addition", e)
			}
		case "gone":
			if e.After != nil || !slices.Equal(e.Kinds, []string{"listing_removed"}) {
				t.Fatal("removal falsely claims deprecation", e)
			}
		case "new/Added":
			if e.Before != nil || !slices.Contains(e.Kinds, "listing_added") {
				t.Fatal(e)
			}
		}
	}
}
func TestHistoryOriginalParentAndStrictWindowQueries(t *testing.T) {
	c, e := parseHistoryCommits([]byte(`[{"sha":"` + strings.Repeat("a", 40) + `","parents":[{"sha":"` + strings.Repeat("f", 40) + `"},{"sha":"` + strings.Repeat("e", 40) + `"}],"commit":{"committer":{"date":"2026-11-01T00:00:00Z"}}},{"sha":"` + strings.Repeat("b", 40) + `","parents":[{"sha":"` + strings.Repeat("c", 40) + `"}],"commit":{"committer":{"date":"2026-10-31T00:00:00Z"}}}]`))
	if e != nil || c[0].Parent != strings.Repeat("f", 40) {
		t.Fatal("assumed adjacent commit ancestry", c, e)
	}
	for _, query := range []string{"page=0", "page=1001", "page=01", "kind=retired", "kind=all&kind=listing_added", "provider=%20private", "source_url=https://evil", "q=" + strings.Repeat("x", 257)} {
		if _, e := parseRegistryHistoryQuery(httptest.NewRequest("GET", "/?"+query, nil), false); e == nil {
			t.Fatal(query)
		}
	}
	if _, e := parseRegistryHistoryQuery(httptest.NewRequest("GET", "/?page=1", nil), true); e == nil {
		t.Fatal("lifecycle fetched history page")
	}
	next := `<https://api.github.com/repos/BerriAI/litellm/commits?path=model_prices_and_context_window.json&per_page=8&page=2>; rel="next"`
	if more, e := historyHasMore(next, 1); e != nil || !more {
		t.Fatal(more, e)
	}
	if _, e := historyHasMore(strings.Replace(next, "api.github.com", "evil.example", 1), 1); e == nil {
		t.Fatal("untrusted next link")
	}
}
func historyWire(t *testing.T, s *Server, badParentLicense bool) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	s.catalogClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("traceparent") == "" {
			t.Error("private credential or missing outbound trace")
		}
		body := ""
		if r.URL.Host == "api.github.com" {
			body = `[{"sha":"` + a + `","parents":[{"sha":"` + b + `"}],"commit":{"committer":{"date":"2026-11-01T00:00:00Z"}}}]`
		} else if strings.HasSuffix(r.URL.Path, "/LICENSE") {
			body = registryMITNotices["cost_map"]
			if badParentLicense && strings.Contains(r.URL.Path, b) {
				body = "different license"
			}
		} else if strings.Contains(r.URL.Path, a) {
			body = historyAfter
		} else if strings.Contains(r.URL.Path, b) {
			body = historyBefore
		} else {
			t.Error("unexpected source", r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})}
	return &calls
}
func TestHistoryCacheExactPageAtomicLicenseAndCancellation(t *testing.T) {
	s := registryGateway(t)
	calls := historyWire(t, s, false)
	ctx := context.Background()
	snapshot, e := s.cachedRegistryHistory(ctx, ctx, 1, time.Second, time.Hour)
	if e != nil || len(snapshot.Events) != 3 || calls.Load() != 5 {
		t.Fatal(e, calls.Load())
	}
	hash, at := snapshot.Source.DataSHA256, snapshot.Source.FetchedAt
	snapshot.Events[0].Kinds[0] = "mutated"
	snapshot.Window.Commits[0] = "mutated"
	if snapshot.Events[0].Before != nil {
		snapshot.Events[0].Before.Features["injected"] = true
	}
	warm, e := s.cachedRegistryHistory(ctx, ctx, 1, time.Second, time.Hour)
	if e != nil || warm.Events[0].Kinds[0] == "mutated" || warm.Window.Commits[0] == "mutated" {
		t.Fatal("cache mutation")
	}
	historyWire(t, s, true)
	stale, e := s.cachedRegistryHistory(ctx, ctx, 1, time.Second, -time.Hour)
	if e != nil || !stale.Source.Stale || stale.Source.DataSHA256 != hash || !stale.Source.FetchedAt.Equal(at) {
		t.Fatal("non-atomic ancestor license failure", e)
	}
	if _, e := s.cachedRegistryHistory(ctx, ctx, 2, time.Second, -time.Hour); e == nil {
		t.Fatal("wrong page stale substitute")
	}
	expired, cancel := context.WithCancel(ctx)
	cancel()
	if v, e := s.cachedRegistryHistory(ctx, expired, 1, time.Second, time.Hour); e != nil || !v.Source.Stale {
		t.Fatal("internal budget discarded known source", e)
	}
	if _, e := s.cachedRegistryHistory(expired, expired, 1, time.Second, time.Hour); !errors.Is(e, context.Canceled) {
		t.Fatal("caller cancellation lost", e)
	}
}
func TestHistoryRSSOriginalURLsTrustedDescriptionAndGUID(t *testing.T) {
	e := registryHistoryEvent{ID: "e_" + strings.Repeat("a", 64), OfferID: `<img src=x onerror=alert(1)> & Model`, SourceURL: "https://github.com/BerriAI/litellm/commit/" + strings.Repeat("a", 40), SourceTimestamp: testHistoryCommit().At, Kinds: []string{"price_changed"}}
	raw, err := registryHistoryRSS(registryHistoryResponse{Source: registryHistorySource{FetchedAt: testHistoryCommit().At}, Events: []registryHistoryEvent{e}})
	if err != nil {
		t.Fatal(err)
	}
	var feed registryRSS
	if err = xml.Unmarshal(raw, &feed); err != nil {
		t.Fatal(err)
	}
	item := feed.Channel.Items[0]
	if item.Title != e.OfferID+" — price_changed" || item.GUID.IsPermaLink != "false" || item.GUID.Value != e.ID || strings.ContainsAny(item.Description, "<>&") || item.Link != e.SourceURL || feed.Channel.Copyright != historyLicense {
		t.Fatal("RSS source text/HTML/rights boundary", item)
	}
}
func TestLifecycleSourceDateReplacementAndUnknownStatus(t *testing.T) {
	raw := `{"a":{"litellm_provider":"one","deprecation_date":"2026-11-01"},"b":{"litellm_provider":"one","deprecation_date":"2026-11-02"},"c":{"litellm_provider":"two","successor_model":"Next"},"d":{"litellm_provider":"two","deprecation_source":"https://example.com/notice"}}`
	capture := time.Date(2026, 11, 1, 23, 59, 0, 0, time.FixedZone("west", -5*3600))
	snapshot := registryResearchSnapshot{Models: historyModels(t, raw), Sources: []registrySource{{Source: "cost_map", FetchedAt: capture}}}
	q := registryHistoryQuery{State: "all", Limit: 50}
	out := projectRegistryLifecycle(snapshot, q)
	if len(out.Rows) != 4 || out.Rows[0].Status != "effective_date_passed" || out.Rows[1].Status != "effective_date_passed" || out.Rows[2].Status != "date_unpublished" {
		t.Fatal("source UTC capture basis", out.Rows)
	}
	q.State = "replacement"
	if got := projectRegistryLifecycle(snapshot, q); len(got.Rows) != 1 || got.Rows[0].Offer.ID != "c" {
		t.Fatal("invented replacement")
	}
}
func TestHistoryHTTPIndependentFlagsAndNoPrivateProjection(t *testing.T) {
	s := registryGateway(t)
	calls := historyWire(t, s, false)
	c := s.config.Load()
	c.Features["model_registry_history"] = true
	c.Features["model_registry_rss"] = false
	c.Features["model_registry_lifecycle"] = false
	if got := adminGet(s, "/v1/registry/history.rss", ""); got.Code != 404 || calls.Load() != 0 {
		t.Fatal("disabled RSS source access")
	}
	got := adminGet(s, "/v1/registry/history", "")
	var out registryHistoryResponse
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil || len(out.Events) != 3 || out.RSSEnabled || out.LifecycleEnabled || got.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(got.Code, got.Body.String())
	}
	c.Features["model_registry_history"] = false
	c.Features["model_registry_lifecycle"] = true
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != registryCostMapURL {
			t.Fatal("lifecycle fetched history", r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(historyAfter)), Header: http.Header{}}, nil
	})
	if got := adminGet(s, "/v1/registry/lifecycle", ""); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
}

func TestHistoryBoundedAdmissionRejectsBeforeSourceAndReleases(t *testing.T) {
	s := registryGateway(t)
	calls := historyWire(t, s, false)
	c := s.config.Load()
	c.Features["model_registry_history"] = true
	for i := 0; i < cap(s.heavyLimit); i++ {
		s.heavyLimit <- struct{}{}
	}
	got := adminGet(s, "/v1/registry/history", "")
	if got.Code != 503 || calls.Load() != 0 {
		t.Fatal("saturated history egress", got.Code, calls.Load())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequest("GET", "/v1/registry/history", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 499 || calls.Load() != 0 {
		t.Fatal("canceled admission", w.Code, calls.Load())
	}
	for i := 0; i < cap(s.heavyLimit); i++ {
		<-s.heavyLimit
	}
	got = adminGet(s, "/v1/registry/history", "")
	if got.Code != 200 || len(s.heavyLimit) != 0 {
		t.Fatal("history slot leaked", got.Code, len(s.heavyLimit))
	}
}

func TestHistoryOriginalScopedMITProfileAndCanonicalRepositoryLink(t *testing.T) {
	s := registryGateway(t)
	historyWire(t, s, false)
	legacy, e := s.fetchRegistryHistory(context.Background(), 1, time.Second)
	if e != nil {
		t.Fatal(e)
	}
	transport := s.catalogClient.Transport
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		resp, e := transport.RoundTrip(r)
		if e == nil && strings.HasSuffix(r.URL.Path, "/LICENSE") {
			resp.Body.Close()
			resp.Body = io.NopCloser(strings.NewReader(historyLicense))
		}
		return resp, e
	})
	scoped, e := s.fetchRegistryHistory(context.Background(), 1, time.Second)
	if e != nil || scoped.Source.LicenseNotice != historyLicense || scoped.Source.DataSHA256 == legacy.Source.DataSHA256 {
		t.Fatal("actual license identity/profile not preserved", e)
	}
	link := `<https://api.github.com/repositories/671269505/commits?path=model_prices_and_context_window.json&per_page=8&page=2>; rel="next"`
	if more, e := historyHasMore(link, 1); e != nil || !more {
		t.Fatal("rejected actual original source pagination", more, e)
	}
	if _, e := historyHasMore(strings.Replace(link, "671269505", "671269506", 1), 1); e == nil {
		t.Fatal("accepted a different repository")
	}
}

func TestHistoryEmptyPageRejectsContradictoryNextLinkAtomically(t *testing.T) {
	s := registryGateway(t)
	historyWire(t, s, false)
	ctx := context.Background()
	retained, e := s.cachedRegistryHistory(ctx, ctx, 1, time.Second, time.Hour)
	if e != nil {
		t.Fatal(e)
	}
	next := false
	s.catalogClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.github.com" {
			t.Fatal("empty history page fetched unexpected snapshot", r.URL)
		}
		headers := http.Header{}
		if next {
			headers.Set("Link", `<https://api.github.com/repositories/671269505/commits?path=model_prices_and_context_window.json&per_page=8&page=2>; rel="next"`)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`[]`)), Header: headers}, nil
	})}
	empty, e := s.fetchRegistryHistory(ctx, 1, time.Second)
	if e != nil || empty.Window.CommitCount != 0 || empty.Window.HasMore || len(empty.Window.Commits) != 0 || empty.Window.OldestTimestamp != nil || empty.Window.NewestTimestamp != nil || len(empty.Events) != 0 {
		t.Fatal("valid exhausted source page rejected", empty, e)
	}
	next = true
	if _, e := s.fetchRegistryHistory(ctx, 1, time.Second); e == nil {
		t.Fatal("contradictory empty page published")
	}
	stale, e := s.cachedRegistryHistory(ctx, ctx, 1, time.Second, -time.Hour)
	if e != nil || !stale.Source.Stale || stale.Source.DataSHA256 != retained.Source.DataSHA256 || !stale.Source.FetchedAt.Equal(retained.Source.FetchedAt) || len(stale.Events) != len(retained.Events) {
		t.Fatal("contradiction replaced retained window", e)
	}
}
