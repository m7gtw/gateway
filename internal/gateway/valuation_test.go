package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func valuationRate() *store.RateSnapshot {
	return &store.RateSnapshot{ProviderID: "test", ModelID: "upstream", Connection: "originrevision", Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "1.25", OutputPerMillion: "2.5", Source: "manual", SourceURL: "https://example.com/pricing", EffectiveFrom: "2026-01-01T00:00:00Z", Manual: true}
}
func valuationEvent(team string) store.UsageEvent {
	input, output := int64(100), int64(20)
	return store.UsageEvent{At: time.Now().UTC(), RequestID: "repeatable-client-id", TraceID: "trace", Principal: "test", KeyID: "key", Team: team, Operation: "chat", Model: "public", Provider: "test", Status: 200, InputTokens: &input, OutputTokens: &output}
}

func TestUsageValuationAtomicIdempotentHistoryWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	event := valuationEvent("platform")
	rate := valuationRate()
	v := store.EvaluateUsage(event, rate, "")
	id := corekit.RandomHex(16)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- db.RecordValuedUsage(ctx, id, event, v) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	// X-Request-Id is not an idempotency token. A second ingress with the same
	// header must remain a separate usage event.
	second := event
	second.Team = "foreign"
	if err := db.RecordValuedUsage(ctx, corekit.RandomHex(16), second, v); err != nil {
		t.Fatal(err)
	}
	changed := event
	changed.Status = 500
	if err := db.RecordValuedUsage(ctx, id, changed, v); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("ID reuse=%v", err)
	}
	legacy := event
	legacy.KeyID = "legacy"
	if err := db.Record(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	report, err := db.UsageValuations(ctx, store.Filter{From: event.At.Add(-time.Hour), To: event.At.Add(time.Hour), Team: "platform"}, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if report.Coverage.Events != 2 || report.Coverage.Known != 1 || report.Coverage.Unvalued != 1 || len(report.Items) != 2 || report.KnownAmountUSD == nil {
		t.Fatalf("coverage=%+v", report.Coverage)
	}
	if report.Items[1].Rate == nil || report.Items[1].Rate.InputPerMillion != "1.25" {
		t.Fatal("snapshot missing")
	}
	// A new consulted rate produces a new snapshot, without rewriting event 1.
	rate2 := *rate
	rate2.InputPerMillion = "100"
	newEvent := event
	newEvent.At = newEvent.At.Add(time.Millisecond)
	if err = db.RecordValuedUsage(ctx, corekit.RandomHex(16), newEvent, store.EvaluateUsage(newEvent, &rate2, "")); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var snapshots int
	if err = conn.QueryRow(ctx, `SELECT count(*) FROM gateway_usage_rate_snapshots`).Scan(&snapshots); err != nil || snapshots != 2 {
		t.Fatalf("snapshots=%d err=%v", snapshots, err)
	}
	// Invalid valuation rolls back its event and snapshot in the same transaction.
	invalid := v
	invalid.State = "untrusted"
	if err = db.RecordValuedUsage(ctx, corekit.RandomHex(16), event, invalid); err == nil {
		t.Fatal("invalid state accepted")
	}
	var events int
	if err = conn.QueryRow(ctx, `SELECT count(*) FROM gateway_usage_events`).Scan(&events); err != nil || events != 4 {
		t.Fatalf("partial commit=%d %v", events, err)
	}
}

func TestValuationProfilesRejectUnprovenBilling(t *testing.T) {
	for name, payload := range map[string]string{
		"hosted tool":   `{"messages":[{"content":"hi"}],"tools":[{"type":"web_search"}]}`,
		"empty tools":   `{"messages":[{"content":"hi"}],"tools":[]}`,
		"legacy call":   `{"messages":[{"content":"hi"}],"functions":[{"name":"f"}]}`,
		"string stream": `{"messages":[{"content":"hi"}],"stream":"yes"}`,
		"image":         `{"messages":[{"content":[{"type":"image_url","image_url":{"url":"x"}}]}]}`,
		// A cache mark the answer cannot price by category.
		"cache ttl":  `{"messages":[{"content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral","ttl":"24h"}}]}]}`,
		"cache type": `{"messages":[{"content":[{"type":"text","text":"hi","cache_control":{"type":"persistent"}}]}]}`,
		"cache key":  `{"messages":[{"content":"hi","cache_control":{"type":"ephemeral","scope":"org"}}]}`,
		"tier":       `{"messages":[{"content":"hi"}],"service_tier":7}`,
		"state":      `{"input":"hi","previous_response_id":"resp_old"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if valuationRequestProfile("chat", []byte(payload), false) == "" {
				t.Fatal("unproven request valued")
			}
		})
	}
	if reason := valuationRequestProfile("chat", []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false}`), false); reason != "" {
		t.Fatalf("text profile=%s", reason)
	}
	// Five-minute and one-hour cache marks price as cache writes
	// and reads, which the answer reports by category: on a part, a
	// message, a tool, an image part and a Messages block.
	for _, body := range []string{
		`{"messages":[{"role":"system","content":[{"type":"text","text":"rules","cache_control":{"type":"ephemeral"}}]},{"role":"user","content":"hi"}]}`,
		`{"messages":[{"role":"user","content":"hi","cache_control":{"type":"ephemeral","ttl":"1h"}}]}`,
		`{"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f"},"cache_control":{"type":"ephemeral","ttl":"5m"}}]}`,
	} {
		if reason := valuationRequestProfile("chat", []byte(body), false); reason != "" {
			t.Fatalf("cache mark profile=%s for %s", reason, body)
		}
	}
	if reason := valuationRequestProfile("chat", []byte(`{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.org/a.png"},"cache_control":{"type":"ephemeral"}}]}]}`), true); reason != "" {
		t.Fatalf("marked image profile=%s", reason)
	}
	if reason := valuationRequestProfile("messages", []byte(`{"max_tokens":9,"system":[{"type":"text","text":"rules","cache_control":{"type":"ephemeral","ttl":"1h"}}],"messages":[{"role":"user","content":"hi"}]}`), false); reason != "" {
		t.Fatalf("Messages cache mark profile=%s", reason)
	}
	// A requested tier is not a price category: the answer's tier prices
	// the request. Other dialects keep refusing it.
	if reason := valuationRequestProfile("chat", []byte(`{"messages":[{"role":"user","content":"hi"}],"service_tier":"flex"}`), false); reason != "" {
		t.Fatalf("tiered chat profile=%s", reason)
	}
	if valuationRequestedTier("chat", []byte(`{"messages":[],"service_tier":"priority"}`)) != "priority" {
		t.Fatal("requested tier not recorded")
	}
	if valuationRequestProfile("messages", []byte(`{"messages":[{"role":"user","content":"hi"}],"service_tier":"standard_only"}`), false) == "" {
		t.Fatal("Messages tier valued")
	}
	// A stream and function tools are valued from the proven answer; the
	// request only has to stay inside the text profile.
	for _, body := range []string{
		`{"messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":{"include_usage":true}}`,
		agentChat,
		`{"model":"m","max_tokens":8,"tools":[{"name":"weather","input_schema":{"type":"object","properties":{"image":{"type":"string"}}}}],"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"x"}]}]}`,
		`{"contents":[{"parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f"}]}]}`,
	} {
		if reason := valuationRequestProfile("chat", []byte(body), false); reason != "" {
			t.Fatalf("agent profile=%s: %s", reason, body)
		}
	}
	for _, body := range []string{`{"usage":{"prompt_tokens_details":{"cached_tokens":1}}}`, `{"usage":{"completion_tokens_details":{"audio_tokens":5}}}`, `{"choices":[{"message":{"tool_calls":[]}}]}`, `{"usage":{"input_tokens":100},"service_tier":"priority"}`, `{"usage":`} {
		state := &usageState{valuation: &valuationAttempt{}}
		markValuationResponse(state, []byte(body))
		if state.valuation.reason == "" {
			t.Fatal("unproven response valued")
		}
	}
	state := &usageState{valuation: &valuationAttempt{}}
	markValuationResponse(state, []byte(`{"usage":{"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":0}}}`))
	if state.valuation.reason != "" {
		t.Fatal("zero specialized usage should preserve text estimate")
	}
}

func TestUsageValuationEndpointScopeWithPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	s.base.Features["usage_valuation"] = true
	s.base.Features["usage_analytics"] = true
	s.SetStore(db, 0)
	event := valuationEvent("platform")
	if err := db.RecordValuedUsage(context.Background(), corekit.RandomHex(16), event, store.EvaluateUsage(event, valuationRate(), "")); err != nil {
		t.Fatal(err)
	}
	got := adminGet(s, "/api/v1/admin/valuation", cookie)
	if got.Code != 200 {
		t.Fatalf("valuation=%d %s", got.Code, got.Body.String())
	}
	var report store.ValuationReport
	if err := json.Unmarshal(got.Body.Bytes(), &report); err != nil || report.Coverage.Known != 1 {
		t.Fatalf("report=%+v %v", report, err)
	}
	if got.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal("valuation must not be cached")
	}
	if got := adminGet(s, "/api/v1/admin/valuation?offset=-1", cookie); got.Code != 400 {
		t.Fatal("negative offset accepted")
	}
	s.base.Features["usage_valuation"] = false
	s.config.Store(s.base)
	if got := adminGet(s, "/api/v1/admin/valuation", cookie); got.Code != 404 {
		t.Fatal("disabled valuation exposed")
	}
}

func TestUsageValuationScopedReadDoesNotRevealRatesWithPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s, bootstrap := adminFixture(t)
	s.SetStore(db, 0)
	for _, flag := range []string{"usage_valuation", "console_users", "team_scoped_console", "team_admin_console", "team_management", "identity_management", "granular_rbac"} {
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features[flag] = true })
	}
	ctx := context.Background()
	if err := db.EnsureDeclaredTeams(ctx, s.config.Load().Keys); err != nil {
		t.Fatal(err)
	}
	for _, team := range []string{"platform", "foreign"} {
		event := valuationEvent(team)
		if err := db.RecordValuedUsage(ctx, corekit.RandomHex(16), event, store.EvaluateUsage(event, valuationRate(), "")); err != nil {
			t.Fatal(err)
		}
	}
	parts := strings.Split(bootstrap, ".")
	if len(parts) < 2 {
		t.Fatal("bootstrap session cookie has no CSRF token")
	}
	csrf := parts[1]
	for _, role := range []string{"team_viewer", "team_admin", "user", "operator", "viewer"} {
		body := map[string]any{"name": "Valuation " + role, "role": role}
		if corekit.ScopedConsoleRole(role) {
			body["team_ids"] = []string{"platform"}
		}
		raw, _ := json.Marshal(body)
		created := adminProviderRequest(s, "POST", "/api/v1/admin/users", bootstrap, csrf, string(raw))
		if created.Code != 201 {
			t.Fatalf("create %s=%d %s", role, created.Code, created.Body.String())
		}
		var user struct {
			Secret string `json:"secret"`
		}
		_ = json.Unmarshal(created.Body.Bytes(), &user)
		login := adminProviderRequest(s, "POST", "/api/v1/admin/login", "", "", `{"token":"`+user.Secret+`"}`)
		if login.Code != 200 {
			t.Fatalf("login=%d", login.Code)
		}
		cookies := login.Result().Cookies()
		if len(cookies) == 0 {
			t.Fatal("login returned no session cookie")
		}
		cookie := cookies[0].String()
		got := adminGet(s, "/api/v1/admin/valuation", cookie)
		if role == "operator" {
			if got.Code != 403 {
				t.Fatal("operator gained analytics")
			}
			continue
		}
		if got.Code != 200 {
			t.Fatalf("%s read=%d %s", role, got.Code, got.Body.String())
		}
		var report store.ValuationReport
		if err := json.Unmarshal(got.Body.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		if corekit.ScopedConsoleRole(role) {
			if report.Coverage.Events != 1 || len(report.Items) != 1 || report.Items[0].Team != "platform" {
				t.Fatal("cross-team valuation leak")
			}
			for _, forbidden := range []string{`"rate":`, `"source_url":`, `"input_per_million":`, `"model_id":`, `"foreign"`} {
				if strings.Contains(got.Body.String(), forbidden) {
					t.Fatalf("scoped leaked %s", forbidden)
				}
			}
			if report.Items[0].RateSnapshotID == nil || report.KnownAmountUSD == nil {
				t.Fatal("scope should preserve amount/coverage/hash")
			}
			if got := adminGet(s, "/api/v1/admin/valuation?team=foreign", cookie); got.Code != 403 {
				t.Fatal("explicit foreign team accepted")
			}
		} else if report.Coverage.Events != 2 || len(report.Items) != 2 || report.Items[0].Rate == nil {
			t.Fatal("global viewer provenance unavailable")
		}
	}
}

func TestValuationCaptureUsesRequestSnapshotWithoutNetwork(t *testing.T) {
	s, _ := adminFixture(t)
	c := s.config.Load()
	c.Features["usage_valuation"] = true
	c.Features["manual_price_catalog"] = true
	c.Features["automatic_price_catalog"] = true
	c.Features["external_model_catalog"] = true
	c.PriceBook = []config.ManualPrice{{ProviderID: "a", ModelID: "upstream-model", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/rates"}}
	s.catalogClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("inference attempted price fetch")
		return nil, errors.New("unexpected")
	})
	u := &usageState{model: "public"}
	ctx := context.WithValue(context.Background(), usageContextKey{}, u)
	ctx = context.WithValue(ctx, configContextKey{}, c)
	current := *c
	current.PriceBook = append([]config.ManualPrice(nil), c.PriceBook...)
	current.PriceBook[0].InputPerMillion = "99"
	s.config.Store(&current)
	payload := []byte(`{"messages":[{"role":"user","content":"hello"}]}`)
	s.captureValuation(ctx, "a", "upstream-model", "chat", payload)
	if u.valuation == nil || u.valuation.rate == nil || u.valuation.rate.InputPerMillion != "1" {
		t.Fatal("rate changed to newer global config")
	}
	s.captureValuation(ctx, "a", "upstream-model", "chat", payload)
	if len(u.chargeLines) != 1 || u.chargeLines[0].State != "estimated" ||
		u.chargeLines[0].AmountUSD == nil || *u.chargeLines[0].AmountUSD != "0.000001000000000000000000" ||
		len(u.chargeLines[0].Basis) == 0 {
		t.Fatalf("unobserved earlier send lost its estimate: %+v", u.chargeLines)
	}
}

func TestValuationRefreshOnlyNeededSourcesAndCancellation(t *testing.T) {
	s, _ := adminFixture(t)
	c := s.config.Load()
	for _, flag := range []string{"usage_valuation", "automatic_price_catalog", "external_model_catalog"} {
		c.Features[flag] = true
	}
	c.Providers = []config.Provider{{ID: "a", Protocol: "openai", BaseURL: "https://api.deepinfra.com/v1/openai"}, {ID: "unused", Protocol: "openai", BaseURL: "https://openrouter.ai/api/v1"}}
	requested := make(chan string, 16)
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requested <- r.URL.Host
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`[{"model_name":"upstream-model","type":"text-generation","pricing":{"type":"tokens","cents_per_input_token":0.0001,"cents_per_output_token":0.0002}}]`))}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := s.StartValuationRefresh(ctx)
	// The used connection's direct feed and its community votes are warmed;
	// the unused provider's feed never is.
	deadline := time.After(time.Second)
	seenDirect := false
	for !seenDirect {
		select {
		case host := <-requested:
			if host == "openrouter.ai" {
				t.Fatal("unused feed fetched")
			}
			seenDirect = seenDirect || host == "api.deepinfra.com"
		case <-deadline:
			t.Fatal("prewarm did not run")
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("worker did not stop")
	}
	close(requested)
	for host := range requested {
		if host == "openrouter.ai" {
			t.Fatal("unneeded provider feed fetched")
		}
	}
}

func TestValuationActualRouteAndFallbackWithPostgres(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		t.Run(fmt.Sprintf("fallback=%t", fallback), func(t *testing.T) {
			db, _ := isolatedPostgresStore(t)
			success := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"hello"}}],"usage":{"prompt_tokens":100,"completion_tokens":20}}`))
			}))
			defer success.Close()
			urls := []string{success.URL}
			if fallback {
				failure := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(429) }))
				defer failure.Close()
				urls = []string{failure.URL, success.URL}
			}
			s := fixture(t, urls...)
			s.SetStore(db, 0)
			c := s.config.Load()
			c.Features["usage_analytics"] = true
			c.Features["usage_valuation"] = true
			c.Features["manual_price_catalog"] = true
			c.PriceBook = nil
			for _, p := range c.Providers {
				c.PriceBook = append(c.PriceBook, config.ManualPrice{ProviderID: p.ID, ModelID: "upstream-model", InputPerMillion: "1.25", OutputPerMillion: "2.5", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"})
			}
			for range 2 {
				r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
				r.Header.Set("Authorization", "Bearer "+testToken)
				r.Header.Set("X-Request-Id", "same-correlation")
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, r)
				if w.Code != 200 {
					t.Fatalf("route=%d %s", w.Code, w.Body.String())
				}
			}
			report, err := db.UsageValuations(context.Background(), store.Filter{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)}, 0, 50)
			if err != nil {
				t.Fatal(err)
			}
			if report.Coverage.Events != 2 || len(report.Items) != 2 || report.Items[0].EventID == report.Items[1].EventID {
				t.Fatal("ingress IDs merged client correlation IDs")
			}
			for _, item := range report.Items {
				// An earlier 429 proves a zero-cost refusal. The measured answer
				// costs the same with or without that refusal.
				if item.State != "known" || item.Rate == nil || item.AmountUSD == nil || *item.AmountUSD != "0.000175000000000000000000" {
					t.Fatalf("route unvalued=%+v", item.UsageValuation)
				}
			}
		})
	}
}

// A manual price book entry wins over a fresh cached catalog rate
// and says so; without one the catalog values; a stale or
// future catalog alone values nothing.
func TestValuationCachedManualPrecedenceAndUnknown(t *testing.T) {
	for _, tc := range []struct {
		name               string
		age                time.Duration
		manual             bool
		want               string
		isManual, override bool
	}{
		{"fresh catalog and manual", time.Minute, true, "99", true, true},
		{"fresh catalog only", time.Minute, false, "1", false, false},
		{"stale catalog, manual only", time.Hour, true, "99", true, false},
		{"stale unknown", time.Hour, false, "", false, false},
		{"future unknown", -time.Hour, false, "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := adminFixture(t)
			c := s.config.Load()
			for _, flag := range []string{"usage_valuation", "automatic_price_catalog", "external_model_catalog"} {
				c.Features[flag] = true
			}
			c.Features["manual_price_catalog"] = tc.manual
			c.Providers[0].BaseURL = "https://api.deepinfra.com/v1/openai"
			c.PriceBook = []config.ManualPrice{{ProviderID: "a", ModelID: "upstream-model", InputPerMillion: "99", OutputPerMillion: "99", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
			models, _ := parseCatalog("deepinfra", []byte(`[{"model_name":"upstream-model","type":"text-generation","pricing":{"type":"tokens","cents_per_input_token":0.0001,"cents_per_output_token":0.0002}}]`))
			s.catalogCache["deepinfra"] = catalogSnapshot{Source: "deepinfra", SourceURL: catalogURLs["deepinfra"], FetchedAt: time.Now().Add(-tc.age), Models: models}
			s.catalogClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				t.Fatal("capture made network call")
				return nil, errors.New("network")
			})
			u := &usageState{model: "public"}
			ctx := context.WithValue(context.Background(), usageContextKey{}, u)
			ctx = context.WithValue(ctx, configContextKey{}, c)
			s.captureValuation(ctx, "a", "upstream-model", "chat", []byte(`{"messages":[{"role":"user","content":"hi"}]}`))
			if tc.want == "" {
				if u.valuation.rate != nil {
					t.Fatal("unusable cached rate valued")
				}
			} else if r := u.valuation.rate; r == nil || r.InputPerMillion != tc.want || r.Manual != tc.isManual || r.Override != tc.override || tc.isManual != (r.Source == "manual") {
				t.Fatalf("automatic/manual precedence: %+v", r)
			}
		})
	}
	state := &usageState{valuation: &valuationAttempt{rate: valuationRate()}}
	markValuationResponse(state, []byte(`{"model":"different-upstream","usage":{"input_tokens":1,"output_tokens":1}}`))
	if state.valuation.reason != "response_model_mismatch" {
		t.Fatal("provider model substitution got requested model rate")
	}
}

func TestValuationPublishedCacheRatesRequireExplicitZeroCounters(t *testing.T) {
	read, write := valuationCacheRequirements(json.RawMessage(`{"input_cache_read":"0.0001","input_cache_write":"0.0002","prompt":"0.0003","completion":"0.0004"}`))
	if !read || !write {
		t.Fatal("cache pricing categories lost")
	}
	rate := valuationRate()
	rate.CacheReadCounterRequired = true
	rate.CacheWriteCounterRequired = true
	cases := []struct {
		body  string
		known bool
	}{
		{`{"usage":{"input_tokens":100,"output_tokens":20}}`, false},
		{`{"usage":{"input_tokens":100,"output_tokens":20,"input_tokens_details":{"cached_tokens":0}}}`, false},
		{`{"usage":{"input_tokens":100,"output_tokens":20,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":0}}}`, true},
		{`{"usage":{"input_tokens":100,"output_tokens":20,"input_tokens_details":{"cached_tokens":1,"cache_write_tokens":0}}}`, false},
		{`{"usage":{"input_tokens":100,"output_tokens":20,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}`, true},
	}
	for _, tc := range cases {
		state := &usageState{valuation: &valuationAttempt{rate: rate}}
		markValuationResponse(state, []byte(tc.body))
		if (state.valuation.reason == "") != tc.known {
			t.Fatalf("cache counter proof=%q for%s", state.valuation.reason, tc.body)
		}
	}
}

// Z.ai: models.dev publishes cache_write 0 and the cost map
// cache_creation_input_token_cost 0 for every GLM model, and Z.ai reports
// only prompt_tokens_details.cached_tokens. A zero write price asks for no
// write counter, so the answer is valued; a nonzero one still does.
func TestValuationZeroCacheWritePriceNeedsNoWriteCounter(t *testing.T) {
	for _, tc := range []struct {
		published   string
		read, write bool
	}{
		{`{"input":0.07,"output":0.4,"cache_read":0.01,"cache_write":0}`, true, false},
		{`{"cache_creation_input_token_cost":0,"cache_read_input_token_cost":0,"input_cost_per_token":0,"output_cost_per_token":0}`, true, false},
		{`{"input_cache_read":"0.0001","input_cache_write":"0","prompt":"0.0003"}`, true, false},
		{`{"input_cache_read":"0.0001","input_cache_write":"0.0002","prompt":"0.0003"}`, true, true},
		{`{"cache_creation_input_token_cost":3.75e-06,"cache_read_input_token_cost":3e-07}`, true, true},
		{`{"cache_write":{"5m":0}}`, false, true},
	} {
		read, write := valuationCacheRequirements(json.RawMessage(tc.published))
		if read != tc.read || write != tc.write {
			t.Fatalf("%s: read=%v write=%v, want %v %v", tc.published, read, write, tc.read, tc.write)
		}
	}
	rate := valuationRate()
	rate.CacheReadCounterRequired, rate.CacheWriteCounterRequired = valuationCacheRequirements(json.RawMessage(`{"input":0.07,"output":0.4,"cache_read":0.01,"cache_write":0}`))
	// The usage of the real glm-4.7-flashx answer.
	body := `{"model":"upstream","usage":{"completion_tokens":164,"completion_tokens_details":{"reasoning_tokens":161},"prompt_tokens":10,"prompt_tokens_details":{"cached_tokens":2},"total_tokens":174}}`
	state := &usageState{valuation: &valuationAttempt{rate: rate, profile: "chat"}}
	markValuationResponse(state, []byte(body))
	if state.valuation.reason != "" {
		t.Fatalf("Z.ai answer not valued: %q", state.valuation.reason)
	}
	state = &usageState{valuation: &valuationAttempt{rate: rate, profile: "chat"}}
	markValuationResponse(state, []byte(`{"model":"upstream","usage":{"completion_tokens":164,"prompt_tokens":10,"total_tokens":174}}`))
	if state.valuation.reason != "cache_usage_unreported" {
		t.Fatalf("missing read counter accepted: %q", state.valuation.reason)
	}
}

func TestUnpriceableCustomModelRefusedBeforeDispatch(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unpriceable target reached its upstream")
		w.WriteHeader(500)
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	editLiveConfig(s, func(c *config.Config) { c.PriceBook = nil })
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	for _, want := range []string{"model_price_required", "public", "price_book"} {
		if w.Code != 422 || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("expected %q in refusal, got %d %s", want, w.Code, w.Body.String())
		}
	}
}
