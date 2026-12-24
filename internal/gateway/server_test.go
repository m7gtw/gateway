package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"github.com/m7gtw/gateway/internal/testservices"
)

func addTestTextPrices(c *config.Config, provider string, models ...string) {
	gatewaytest.AddTextPrices(c, provider, models...)
}

func addTestMediaPrices(c *config.Config, provider, unit string, models ...string) {
	c.Features["manual_price_catalog"] = true
	for _, model := range models {
		price := gatewaytest.ManualTextPrice(provider, model)
		if i := slices.IndexFunc(c.PriceBook, func(p config.ManualPrice) bool {
			return p.ProviderID == provider && p.ModelID == model
		}); i >= 0 {
			c.PriceBook = slices.Delete(c.PriceBook, i, i+1)
		}
		price.InputPerMillion, price.OutputPerMillion = "", ""
		price.Unit, price.UnitPrice = unit, "0.01"
		c.PriceBook = append(c.PriceBook, price)
	}
}

func call(s *Server, method, path, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func TestChatFallbackBeforeResponse(t *testing.T) {
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429) }))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer upstream-secret" {
			t.Error("upstream credential missing")
		}
		var request map[string]any
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if request["model"] != "upstream-model" {
			t.Errorf("model = %v", request["model"])
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer second.Close()
	s := fixture(t, first.URL, second.URL)
	if got := call(s, "POST", "/v1/chat/completions", "", `{"model":"public","messages":[{"role":"user","content":"x"}]}`); got.Code != 401 {
		t.Fatalf("unauthorized status = %d", got.Code)
	}
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"x"}]}`)
	if got.Code != 200 || got.Header().Get("X-Gateway-Provider") != "b" || !bytes.Contains(got.Body.Bytes(), []byte(`"ok":true`)) {
		t.Fatalf("response = %d %s", got.Code, got.Body.String())
	}
}

func TestMCPRegistryVisibility(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	got := call(s, "GET", "/v1/mcp/servers", testToken, "")
	if got.Code != 200 {
		t.Fatalf("status = %d", got.Code)
	}
	if !strings.Contains(got.Body.String(), `"id":"open"`) || strings.Contains(got.Body.String(), `"id":"private"`) {
		t.Fatalf("visibility = %s", got.Body.String())
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["mcp_registry"] = false })
	if got := call(s, "GET", "/v1/mcp/servers", testToken, ""); got.Code != 404 {
		t.Fatalf("disabled status = %d", got.Code)
	}
}

func TestStreamIsForwarded(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"delta\":\"hello\"}\n\n"))
		_ = http.NewResponseController(w).Flush()
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"x"}],"stream":true}`)
	if got.Code != 200 || got.Header().Get("Content-Type") != "text/event-stream" || !strings.Contains(got.Body.String(), "data: [DONE]") {
		t.Fatalf("stream = %d %q", got.Code, got.Body.String())
	}
}

func TestRequestJourneyCorrelatesResponseUpstreamLogsAndSpans(t *testing.T) {
	var logs bytes.Buffer
	collectorPayload := make(chan map[string]any, 1)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		collectorPayload <- payload
	}))
	defer collector.Close()
	tracer, err := telemetry.NewTracer(collector.URL+"/v1/traces", telemetry.ProtocolJSON)
	if err != nil {
		t.Fatal(err)
	}
	const traceID = "0123456789abcdef0123456789abcdef"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Request-Id") != "client-123" {
			t.Errorf("request ID = %q", r.Header.Get("X-Request-Id"))
		}
		got := r.Header.Get("traceparent")
		trace, _, _, ok := telemetry.ParseTraceparent(got)
		if !ok || trace != traceID {
			t.Errorf("upstream traceparent = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	s.log = slog.New(slog.NewJSONHandler(&logs, nil))
	s.SetTelemetry(nil, tracer)
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"x"}]}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("X-Request-Id", "client-123")
	r.Header.Set("traceparent", "00-"+traceID+"-0123456789abcdef-01")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 || w.Header().Get("X-Request-Id") != "client-123" {
		t.Fatalf("response = %d %v", w.Code, w.Header())
	}
	if got := w.Header().Get("traceparent"); !strings.Contains(got, traceID) {
		t.Fatalf("response traceparent = %s", got)
	}
	if !strings.Contains(logs.String(), `"correlation_id":"client-123"`) || !strings.Contains(logs.String(), `"trace_id":"`+traceID+`"`) || !strings.Contains(logs.String(), `"key_id":"test"`) || !strings.Contains(logs.String(), `"upstream_attempt"`) {
		t.Fatalf("logs = %s", logs.String())
	}
	metrics := httptest.NewRecorder()
	s.Handler().ServeHTTP(metrics, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(metrics.Body.String(), `gateway_upstream_attempts_total{provider="a",model="public",result="response"} 1`) {
		t.Fatalf("metrics = %s", metrics.Body.String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := tracer.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case payload := <-collectorPayload:
		spans := payload["resourceSpans"].([]any)[0].(map[string]any)["scopeSpans"].([]any)[0].(map[string]any)["spans"].([]any)
		if len(spans) != 2 {
			t.Fatalf("span count = %d", len(spans))
		}
		if spans[0].(map[string]any)["traceId"] != spans[1].(map[string]any)["traceId"] {
			t.Fatal("trace IDs differ")
		}
	default:
		t.Fatal("no trace export")
	}
}

func TestCapabilityRoutesForwardConfiguredPaths(t *testing.T) {
	seen := map[string]bool{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen[r.URL.Path] = true
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body["model"] != "upstream-model" {
			t.Errorf("model for %s = %v", r.URL.Path, body["model"])
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	editLiveConfig(s, func(cfg *config.Config) {
		cfg.Models[0].Capabilities = []string{"embeddings", "images", "audio_speech", "video", "rerank", "decisions", "moderations"}
	})
	s.config.Load().Models[0].Targets[0].Paths = map[string]string{"video": "/video", "rerank": "/rerank", "decisions": "/decide"}
	for _, path := range []string{"/v1/embeddings", "/v1/images/generations", "/v1/audio/speech", "/v1/videos/generations", "/v1/rerank", "/v1/decisions", "/v1/moderations"} {
		unit := map[string]string{"/v1/images/generations": "per_image", "/v1/audio/speech": "per_character", "/v1/videos/generations": "per_video_second"}[path]
		editLiveConfig(s, func(c *config.Config) {
			c.PriceBook = nil
			if unit == "" {
				addTestTextPrices(c, "a", "upstream-model")
			} else {
				addTestMediaPrices(c, "a", unit, "upstream-model")
			}
		})
		body := `{"model":"public","input":"example"}`
		if path == "/v1/decisions" {
			body = `{"model":"public","input":"example","questions":[{"type":"predicate","name":"valid","instructions":"Is the input valid?"}]}`
		}
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Errorf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
	if len(seen) != 7 {
		t.Fatalf("upstream paths = %v", seen)
	}
}

func TestDecisionContractRejectsMalformedQuestions(t *testing.T) {
	for _, payload := range []string{
		`{"model":"public","input":"example"}`,
		`{"model":"public","input":"example","questions":[]}`,
		`{"model":"public","input":"example","questions":[{"type":"choice","instructions":"Pick","choices":[{"value":"a"},{"value":"a"}]}]}`,
		`{"model":"public","input":"example","questions":[{"type":"score","instructions":"Rate","levels":[{"label":"one"}]}]}`,
	} {
		var body map[string]json.RawMessage
		if err := json.Unmarshal([]byte(payload), &body); err != nil {
			t.Fatal(err)
		}
		if validDecision(body) {
			t.Fatalf("accepted malformed decision: %s", payload)
		}
	}
	var good map[string]json.RawMessage
	_ = json.Unmarshal([]byte(`{"input":"example","questions":[{"type":"choice","instructions":"Pick","choices":[{"value":"a"},{"value":"b"}]}]}`), &good)
	if !validDecision(good) {
		t.Fatal("rejected valid choice decision")
	}
	if got := call(fixture(t, "http://localhost:12345/v1"), "POST", "/v1/classifications", testToken, `{"model":"public"}`); got.Code != 404 {
		t.Fatalf("removed classification route = %d", got.Code)
	}
}

func TestMultipartAudioRewritesModelAndPreservesFile(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
		}
		if r.FormValue("model") != "upstream-model" {
			t.Errorf("model = %s", r.FormValue("model"))
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
		} else {
			defer file.Close()
			b, _ := io.ReadAll(file)
			if string(b) != "audio-bytes" {
				t.Errorf("file = %s", b)
			}
		}
		w.WriteHeader(200)
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	editLiveConfig(s, func(cfg *liveConfig) {
		cfg.Models[0].Capabilities = []string{"audio_transcriptions"}
		addTestMediaPrices(cfg, "a", "per_audio_second", "upstream-model")
	})
	var body bytes.Buffer
	m := multipart.NewWriter(&body)
	_ = m.WriteField("model", "public")
	f, _ := m.CreateFormFile("file", "clip.wav")
	_, _ = f.Write([]byte("audio-bytes"))
	_ = m.Close()
	r := httptest.NewRequest("POST", "/v1/audio/transcriptions", &body)
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", m.FormDataContentType())
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("status = %d %s", w.Code, w.Body.String())
	}
}

func TestUsageAnalyticsWithPostgres(t *testing.T) {
	url := testservices.Database(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// A database of its own (internal/testdatabase), not the shared one.
	db, cloned := isolatedPostgresStore(t)
	url = cloned
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"usage":{"prompt_tokens":7,"completion_tokens":3}}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["usage_analytics"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Keys[0].Team = "platform" })
	if err := db.EnsureDeclaredTeams(ctx, s.config.Load().Keys); err != nil {
		t.Fatal(err)
	}
	s.SetStore(db, 0)
	id := "usage-test-" + requestID("")
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		conn, err := pgx.Connect(cleanupCtx, url)
		if err != nil {
			t.Errorf("usage cleanup connection: %v", err)
			return
		}
		defer conn.Close(cleanupCtx)
		if _, err := conn.Exec(cleanupCtx, `DELETE FROM gateway_usage_events WHERE request_id=$1`, id); err != nil {
			t.Errorf("usage cleanup: %v", err)
		}
	})
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"integration"}]}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("X-Request-Id", id)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("status = %d %s", w.Code, w.Body.String())
	}
	report, err := db.Analytics(ctx, store.Filter{From: time.Now().Add(-time.Minute), To: time.Now().Add(time.Minute), Principal: "app", Model: "public", Team: "platform"})
	if err != nil {
		t.Fatal(err)
	}
	hasBreakdown := func(items []store.Breakdown, name string) bool {
		for _, item := range items {
			if item.Name == name && item.Requests >= 1 {
				return true
			}
		}
		return false
	}
	if !hasBreakdown(report.ByKey, "test") {
		t.Fatalf("key breakdown missing recorded request: %+v", report.ByKey)
	}
	if !hasBreakdown(report.ByOperation, "chat") {
		t.Fatalf("operation breakdown missing recorded request: %+v", report.ByOperation)
	}
	for _, e := range report.Recent {
		if e.RequestID == id {
			if e.TraceID == "" || e.Team != "platform" || e.Provider != "a" || e.InputTokens == nil || *e.InputTokens != 7 || e.OutputTokens == nil || *e.OutputTokens != 3 {
				t.Fatalf("record = %+v", e)
			}
			found, err := db.Request(ctx, id)
			if err != nil || found.TraceID != e.TraceID {
				t.Fatalf("request lookup = %+v, %v", found, err)
			}
			page, err := db.ListUsage(ctx, store.LogFilter{Filter: store.Filter{From: time.Now().Add(-time.Minute), To: time.Now().Add(time.Minute), Team: "platform"}, RequestID: id, TraceID: e.TraceID, Status: "success", Limit: 1})
			if err != nil || len(page.Items) != 1 || page.Items[0].RequestID != id || page.HasMore {
				t.Fatalf("logs page = %+v, %v", page, err)
			}
			return
		}
	}
	t.Fatalf("request %q not found in analytics", id)
}

func TestAdminSessionAndCSRF(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	const adminToken = "gw_admin_test_token_with_enough_entropy"
	hash := sha256.Sum256([]byte(adminToken))
	t.Setenv("TEST_ADMIN_HASH", hex.EncodeToString(hash[:]))
	t.Setenv("TEST_SESSION_KEY", strings.Repeat("x", 40))
	editLiveConfig(s, func(cfg *config.Config) {
		cfg.Admin = config.Admin{TokenSHA256Env: "TEST_ADMIN_HASH", SessionKeyEnv: "TEST_SESSION_KEY", AllowInsecureHTTP: true}
	})
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["ui"] = true })
	h := s.Handler()
	ui := httptest.NewRecorder()
	h.ServeHTTP(ui, httptest.NewRequest("GET", "/ui", nil))
	if ui.Code != 200 || !strings.Contains(ui.Body.String(), "m7gtw Console") || ui.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("UI = %d", ui.Code)
	}
	login := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/v1/admin/login", strings.NewReader(`{"token":"`+adminToken+`"}`))
	r.Header.Set("Origin", "http://example.com")
	h.ServeHTTP(loginBodyRecorder{ResponseRecorder: login}, r)
	if login.Code != 200 {
		t.Fatalf("login = %d %s", login.Code, login.Body.String())
	}
	cookies := login.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatal("session cookie security attributes missing")
	}
	var session struct {
		CSRF string `json:"csrf_token"`
	}
	if err := json.Unmarshal(login.Body.Bytes(), &session); err != nil || session.CSRF == "" {
		t.Fatal("CSRF token missing")
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["manual_price_catalog"] = true })
	s.config.Load().PriceBook = []config.ManualPrice{{ProviderID: "a", ModelID: "upstream-model", InputPerMillion: "0.10", OutputPerMillion: "0.20", EffectiveFrom: "2026-10-23T00:00:00Z", SourceURL: "https://example.org/pricing"}}
	configReq := httptest.NewRequest("GET", "/api/v1/admin/config", nil)
	configReq.AddCookie(cookies[0])
	configResponse := httptest.NewRecorder()
	h.ServeHTTP(configResponse, configReq)
	if configResponse.Code != 200 || strings.Contains(configResponse.Body.String(), "SHA256") || strings.Contains(configResponse.Body.String(), "TEST_PROVIDER_KEY") {
		t.Fatalf("config leaked secrets: %s", configResponse.Body.String())
	}
	if !strings.Contains(configResponse.Body.String(), `"input_per_million":"0.10"`) {
		t.Fatalf("manual price missing: %s", configResponse.Body.String())
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["manual_price_catalog"] = false })
	legacy := httptest.NewRequest("GET", "/api/admin/config", nil)
	legacy.AddCookie(cookies[0])
	legacyResponse := httptest.NewRecorder()
	h.ServeHTTP(legacyResponse, legacy)
	if legacyResponse.Code != 200 || strings.Contains(legacyResponse.Body.String(), `"input_per_million"`) {
		t.Fatalf("legacy alias or price flag failed: %d %s", legacyResponse.Code, legacyResponse.Body.String())
	}
	logoutReq := httptest.NewRequest("POST", "/api/admin/logout", nil)
	logoutReq.AddCookie(cookies[0])
	logoutReq.Header.Set("Origin", "http://example.com")
	logout := httptest.NewRecorder()
	h.ServeHTTP(logout, logoutReq)
	if logout.Code != 403 {
		t.Fatalf("missing CSRF = %d", logout.Code)
	}
	logoutReq.Header.Set("X-CSRF-Token", session.CSRF)
	logout = httptest.NewRecorder()
	h.ServeHTTP(logout, logoutReq)
	if logout.Code != 204 {
		t.Fatalf("logout = %d", logout.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["ui"] = false })
	ui = httptest.NewRecorder()
	h.ServeHTTP(ui, httptest.NewRequest("GET", "/ui", nil))
	if ui.Code != 404 {
		t.Fatalf("disabled UI = %d", ui.Code)
	}
}

func TestAPIReferenceIsSelfHostedUnderItsOwnPolicy(t *testing.T) {
	s := fixture(t)
	for _, path := range []string{"/docs/swagger/", "/favicon.ico"} {
		if got := call(s, "GET", path, "", ""); got.Code != 404 {
			t.Fatal("without ui", path, got.Code)
		}
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["ui"] = true })
	got := call(s, "GET", "/docs/swagger/", "", "")
	if got.Code != 200 || !strings.Contains(got.Body.String(), "/ui/swagger-") || strings.Contains(got.Body.String(), "https://") {
		t.Fatal(got.Code, got.Body.String())
	}
	if !strings.Contains(got.Body.String(), `<link rel="icon" href="/favicon.ico">`) {
		t.Fatal("swagger page without the brand icon")
	}
	icon := call(s, "GET", "/favicon.ico", "", "")
	if icon.Code != 200 || icon.Header().Get("Content-Type") != "image/x-icon" || !bytes.HasPrefix(icon.Body.Bytes(), []byte{0, 0, 1, 0}) {
		t.Fatal("favicon", icon.Code, icon.Header().Get("Content-Type"))
	}
	csp := got.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "unsafe-eval") || strings.Contains(csp, "script-src 'self' 'unsafe-inline'") {
		t.Fatal(csp)
	}
}
