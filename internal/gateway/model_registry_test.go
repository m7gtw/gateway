package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/telemetry"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const registryFixture = `{"sample_spec":{},"vendor/a":{"litellm_provider":"vendor","mode":"chat","max_input_tokens":200000,"max_output_tokens":0,"supports_vision":false,"supports_function_calling":true,"supported_modalities":["text","image"],"input_cost_per_token":1e-24,"output_cost_per_token":0.0000025,"input_dbu_cost_per_token":0.01,"search_context_cost_per_query":{"search_context_size_low":0.0003,"arbitrary-private-key":42},"source":"https://example.com/pricing","credential":"secret-canary","supports_arbitrary_secret":true},"other/a":{"litellm_provider":"other","mode":"chat","supports_vision":true},"vendor/a-2026-01-02":{"litellm_provider":"vendor","mode":"chat"},"vendor/us/a":{"litellm_provider":"vendor","mode":"chat"},"vendor/a-q4":{"litellm_provider":"vendor","mode":"chat"},"vendor/A":{"litellm_provider":"vendor","mode":"chat"},"z/a":{"litellm_provider":"z","mode":"embedding"},"unknown":{"litellm_provider":"vendor"},"tool":{"litellm_provider":"vendor","mode":"search"}}`

func TestRegistryExactIdentityOffersAndUnknownFacts(t *testing.T) {
	models, e := parseRegistryCostMap([]byte(registryFixture))
	if e != nil {
		t.Fatal(e)
	}
	if len(models) != 8 {
		t.Fatal("conflated variants", len(models))
	}
	var group registryModel
	for _, m := range models {
		if m.ModelID == "a" && m.Mode == "chat" {
			group = m
		}
		if !registryIDPattern.MatchString(m.ID) {
			t.Fatal("unsafe identity")
		}
	}
	if group.OfferCount != 2 || len(group.Offers) != 2 || !slices.Equal(group.Providers, []string{"other", "vendor"}) {
		t.Fatal("lost original offers", group)
	}
	var o registryOffer
	for _, offer := range group.Offers {
		if offer.ID == "vendor/a" {
			o = offer
		}
	}
	if value, known := o.Features["supports_vision"]; !known || value {
		t.Fatal("explicit false lost")
	}
	if _, known := o.Features["supports_reasoning"]; known {
		t.Fatal("absent capability invented")
	}
	if len(o.InputModalities) != 2 || len(group.Offers[0].InputModalities) != 0 {
		t.Fatal("invented aggregate modalities")
	}
	if o.Limits["max_input_tokens"] != 200000 || o.Limits["max_output_tokens"] != 0 {
		t.Fatal("exact limits")
	}
	amounts := map[string]registryPrice{}
	for _, price := range o.Prices {
		amounts[price.Parameter] = price
	}
	if amounts["input_cost_per_token"].Amount != "0.000000000000000000000001" || amounts["output_cost_per_token"].Amount != "0.0000025" || amounts["input_dbu_cost_per_token"].Currency != "DBU" || amounts["search_context_cost_per_query"].Condition != "search_context_size_low" {
		t.Fatal("exact price unit/conditions", amounts)
	}
	raw, _ := json.Marshal(models)
	if bytes.Contains(raw, []byte("secret")) || bytes.Contains(raw, []byte("arbitrary-private")) {
		t.Fatal("unsafe source field disclosure")
	}
	again, e := parseRegistryCostMap([]byte(registryFixture))
	if e != nil || again[0].ID != models[0].ID {
		t.Fatal("unstable identity")
	}
}
func TestRegistryRejectsAmbiguousOrUnboundedSourceNumbers(t *testing.T) {
	for _, raw := range []string{`{}`, `{"x":null}`, `{"x":{},"x":{}}`, strings.Replace(registryFixture, `"supports_vision":false`, `"supports_vision":"false"`, 1), strings.Replace(registryFixture, `1e-24`, `-0.01`, 1), strings.Replace(registryFixture, `1e-24`, `"0.01"`, 1), strings.Replace(registryFixture, `1e-24`, `1e1000000`, 1), strings.Replace(registryFixture, `1e-24`, `1e999`, 1), registryFixture + `{}`} {
		if _, e := parseRegistryCostMap([]byte(raw)); e == nil {
			t.Fatal("invalid source accepted")
		}
	}
	for _, value := range []string{"1e-18", "1e-100", "0", "0.00000000000000000001"} {
		amount, ok := registryAmount(json.RawMessage(value))
		if !ok || amount == "" {
			t.Fatal("bounded exact number", value)
		}
	}
	for _, value := range []string{"NaN", "1e1000000", "-1", "1/3", `"1"`} {
		if _, ok := registryAmount(json.RawMessage(value)); ok {
			t.Fatal("unbounded/non-numeric price", value)
		}
	}
	raw := strings.Replace(registryFixture, `"supports_vision":false`, `"supports_vision":null`, 1)
	models, e := parseRegistryCostMap([]byte(raw))
	if e != nil {
		t.Fatal(e)
	}
	for _, m := range models {
		for _, o := range m.Offers {
			if o.ID == "vendor/a" {
				if _, known := o.Features["supports_vision"]; known {
					t.Fatal("null capability became false")
				}
			}
		}
	}
	for _, url := range []string{`"http://example.com"`, `"https://user:secret@example.com/x"`, `"https://example.com/?token=secret"`, `"https://example.com/#secret"`} {
		if registryURL(json.RawMessage(url)) != "" {
			t.Fatal("unsafe source URL")
		}
	}
}
func registryGateway(t *testing.T) *Server {
	t.Helper()
	s, _ := adminFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["model_registry"] = true })
	return s
}
func TestRegistryPublicBoundaryProjectionPaginationAndPolicyIsolation(t *testing.T) {
	s := registryGateway(t)
	c := s.config.Load()
	c.Models[0].ID = "private-alias-canary"
	c.Providers[0].ID = "private-provider-canary"
	c.Features["manual_price_catalog"] = true
	var calls atomic.Int32
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Request-Id") == "" || r.Header.Get("traceparent") == "" {
			t.Error("credential propagation/trace IDs")
		}
		body := registryFixture
		if r.URL.String() == registryModelsDevURL {
			body = `{"vendor":{"models":{"a":{"name":"Verified source display","release_date":"2026-01-01"}}},"vendor-alias":{"models":{"a":{"name":"Wrong alias"}}}}`
		} else if r.URL.String() != registryCostMapURL {
			t.Error("arbitrary source URL")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	get := func(path string) *httptest.ResponseRecorder { return adminGet(s, path, "") }
	first := get("/v1/registry/models?limit=1&offset=0&q=a")
	var listed struct {
		Sources []registrySource `json:"sources"`
		Models  []registryModel  `json:"models"`
		Total   int              `json:"total"`
		Limit   int              `json:"limit"`
	}
	if first.Code != 200 || json.Unmarshal(first.Body.Bytes(), &listed) != nil || len(listed.Models) != 1 || listed.Total != 6 || listed.Limit != 1 {
		t.Fatal("public pagination", first.Code, first.Body.String())
	}
	sum := sha256.Sum256([]byte(registryFixture))
	if len(listed.Sources) != 1 || listed.Sources[0].DataSHA256 != hex.EncodeToString(sum[:]) || !strings.Contains(listed.Sources[0].LicenseNotice, "Permission is hereby granted") {
		t.Fatal("original provenance/license")
	}
	for _, canary := range []string{"private-alias-canary", "private-provider-canary", "secret-canary"} {
		if strings.Contains(first.Body.String(), canary) {
			t.Fatal("private config projection")
		}
	}
	path := "/v1/registry/models/" + listed.Models[0].ID
	if got := get(path); got.Code != 200 {
		t.Fatal("detail", got.Code)
	}
	if got := get(path + "?q=a"); got.Code != 400 {
		t.Fatal("detail accepts filters")
	}
	if got := get("/v1/registry/models/not-safe"); got.Code != 404 {
		t.Fatal("unsafe ID")
	}
	for _, q := range []string{"?limit=0", "?limit=201", "?limit=01", "?offset=-1", "?offset=10001", "?q=a&q=b", "?source=https://evil", "?q=%00"} {
		if got := get("/v1/registry/models" + q); got.Code != 400 {
			t.Fatal("unsafe query", q, got.Code)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("cache miss for unchanged source")
	}
	c.ModelRegistry.Sources = &config.ModelRegistrySources{CostMap: true, ModelsDev: true}
	enriched := get("/v1/registry/models?q=a")
	if enriched.Code != 200 || !strings.Contains(enriched.Body.String(), "Verified source display") || strings.Contains(enriched.Body.String(), "Wrong alias") {
		t.Fatal("exact metadata match")
	}
	c.ModelRegistry.Sources.ModelsDev = false
	disabled := get("/v1/registry/models?q=a")
	if strings.Contains(disabled.Body.String(), "Verified source display") || strings.Contains(disabled.Body.String(), "release_date") {
		t.Fatal("disabled enrichment survives cache")
	}
	// Caller cannot mutate deeply owned cached facts.
	models, _, _, e := s.registryProjection(httptest.NewRequest("GET", "/", nil))
	if e != nil {
		t.Fatal(e)
	}
	for i := range models {
		for j := range models[i].Offers {
			models[i].Offers[j].Features["supports_vision"] = true
			models[i].Offers[j].Limits["max_input_tokens"] = 999
			if len(models[i].Offers[j].Prices) > 0 {
				models[i].Offers[j].Prices[0].Amount = "999"
			}
		}
	}
	again := get("/v1/registry/models?q=a")
	if strings.Contains(again.Body.String(), `"max_input_tokens":999`) {
		t.Fatal("mutable cached models")
	}
	c.Features["model_registry"] = false
	if get("/v1/registry/models").Code != 404 || get("/registry").Code != 404 {
		t.Fatal("flag did not guard public surfaces")
	}
}
func TestRegistryCacheStaleFailureCancellationAndImmutableSnapshots(t *testing.T) {
	s := registryGateway(t)
	s.catalogClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(registryFixture))}, nil
	})
	ctx := context.Background()
	snap, e := s.cachedRegistrySource(ctx, ctx, "cost_map", time.Second, time.Minute)
	if e != nil {
		t.Fatal(e)
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, e := s.cachedRegistrySource(ctx, ctx, "cost_map", time.Second, time.Minute); e != nil {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	s.catalogMu.Lock()
	old := s.registryCache["cost_map"]
	old.Source.FetchedAt = old.Source.FetchedAt.Add(-time.Hour)
	s.registryCache["cost_map"] = old
	s.catalogMu.Unlock()
	operation, expire := context.WithCancelCause(ctx)
	defer expire(nil)
	s.catalogClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		expire(context.DeadlineExceeded)
		return nil, errors.New("provider-secret-canary")
	})
	stale, e := s.cachedRegistrySource(ctx, operation, "cost_map", time.Second, time.Minute)
	if e != nil || !stale.Source.Stale || stale.Source.DataSHA256 != snap.Source.DataSHA256 || !stale.Source.FetchedAt.Equal(old.Source.FetchedAt) {
		t.Fatal("source timeout stale provenance", e)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, e := s.cachedRegistrySource(cancelled, cancelled, "cost_map", time.Second, time.Minute); !errors.Is(e, context.Canceled) {
		t.Fatal("caller cancellation lost")
	}
	if s.registryCache["cost_map"].Source.Stale {
		t.Fatal("stale mutation published")
	}
	s.catalogClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{"https://evil"}}, Body: io.NopCloser(strings.NewReader("secret"))}, nil
	})
	if _, e := s.fetchRegistrySource(ctx, "cost_map", time.Second); e == nil || strings.Contains(e.Error(), "secret") {
		t.Fatal("redirect/disclosure")
	}
}

func TestRegistryOTLPJourneyAndPrivacy(t *testing.T) {
	payloads := make(chan []byte, 10)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, e := io.ReadAll(r.Body)
		if e != nil {
			t.Error(e)
		}
		payloads <- b
	}))
	defer collector.Close()
	tracer, e := telemetry.NewTracer(collector.URL+"/v1/traces", telemetry.ProtocolJSON)
	if e != nil {
		t.Fatal(e)
	}
	s, cookie := adminFixture(t)
	s.SetTelemetry(nil, tracer)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["model_registry"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["external_model_catalog"] = true })
	archive := []byte(strings.ReplaceAll(registryFixture, "vendor/a", "private-payload-canary"))
	var childTrace string
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		childTrace = r.Header.Get("traceparent")
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			t.Error("credential forwarded")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(archive))}, nil
	})
	const trace = "0123456789abcdef0123456789abcdef"
	r := httptest.NewRequest("GET", "/v1/registry/models", nil)
	r.Header.Set("Cookie", cookie)
	r.Header.Set("X-Request-Id", "rankings-otlp-journey")
	r.Header.Set("traceparent", "00-"+trace+"-0123456789abcdef-01")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	// A separate failed transport proves no external error/header/body enters spans.
	s.catalogClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("authorization-secret-canary") })
	parent := telemetry.FromContext(context.Background()).Child()
	if _, err := s.fetchRegistrySource(telemetry.ContextWithSpan(context.Background(), parent), "cost_map", time.Second); err == nil {
		t.Fatal("missing controlled transport failure")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if e := tracer.Shutdown(ctx); e != nil {
		t.Fatal(e)
	}
	close(payloads)
	all := []map[string]any{}
	for b := range payloads {
		text := string(b)
		for _, secret := range []string{"private-payload-canary", "authorization-secret-canary", cookie, "gen_ai."} {
			if strings.Contains(text, secret) {
				t.Fatal("OTLP disclosure", secret)
			}
		}
		var payload map[string]any
		if json.Unmarshal(b, &payload) != nil {
			t.Fatal("invalid OTLP")
		}
		for _, resource := range payload["resourceSpans"].([]any) {
			for _, scope := range resource.(map[string]any)["scopeSpans"].([]any) {
				for _, span := range scope.(map[string]any)["spans"].([]any) {
					all = append(all, span.(map[string]any))
				}
			}
		}
	}
	var root, child map[string]any
	failed := false
	for _, span := range all {
		if span["name"] == "GET catalog.model_registry" {
			if span["traceId"] == trace {
				child = span
			} else {
				failed = span["status"] != nil
			}
		} else if span["traceId"] == trace {
			root = span
		}
	}
	if root == nil || child == nil || child["parentSpanId"] != root["spanId"] || child["traceId"] != root["traceId"] || child["kind"] != float64(3) || !failed {
		t.Fatal("missing linked outbound/failure spans")
	}
	_, id, _, ok := telemetry.ParseTraceparent(childTrace)
	if !ok || child["spanId"] != id {
		t.Fatal("outbound header does not match recorded child")
	}
}

func TestModelRegistryGlobalSettingsRolePolicy(t *testing.T) {
	for _, role := range []string{"admin", "viewer", "operator", "user", "team_viewer", "team_admin"} {
		for _, method := range []string{"GET", "PUT", "DELETE"} {
			r := httptest.NewRequest(method, "/", nil)
			r.Pattern = method + " /api/admin/model-registry/settings"
			want := role == "admin" || role == "operator" || method == "GET" && role == "viewer"
			if consoleRouteAllowed(role, r) != want {
				t.Fatal("global-only settings role", role, method)
			}
		}
	}
}

func TestRegistryExpiredAdmissionBudgetRetainsSnapshotButNotCanceledCaller(t *testing.T) {
	s := registryGateway(t)
	stamp := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.registryCache = map[string]registrySourceSnapshot{"cost_map": {Source: registrySource{Source: "cost_map", DataSHA256: strings.Repeat("b", 64), FetchedAt: stamp}, Models: []registryModel{{ID: "retained"}}}}
	sem := make(chan struct{}, 1)
	sem <- struct{}{}
	s.catalogFetchMu.Store("registry:cost_map", sem)
	operation, expire := context.WithCancelCause(context.Background())
	expire(context.DeadlineExceeded)
	got, e := s.cachedRegistrySource(context.Background(), operation, "cost_map", time.Second, time.Minute)
	if e != nil || !got.Source.Stale || got.Source.DataSHA256 != strings.Repeat("b", 64) || !got.Source.FetchedAt.Equal(stamp) {
		t.Fatal("admission budget lost original snapshot", e)
	}
	caller, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e = s.cachedRegistrySource(caller, operation, "cost_map", time.Second, time.Minute); !errors.Is(e, context.Canceled) {
		t.Fatal("caller cancellation bypassed by cached source")
	}
	if s.registryCache["cost_map"].Source.Stale {
		t.Fatal("fallback mutated source")
	}
}
