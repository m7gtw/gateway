package gateway

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"github.com/m7gtw/gateway/internal/telemetry"
	"github.com/m7gtw/gateway/internal/testwait"
)

func passthroughFixture(t *testing.T, origin string, policy *config.PassthroughPolicy) *Server {
	t.Helper()
	s := fixture(t, origin)
	c := s.config.Load()
	c.Features["provider_passthrough"] = true
	c.Models[0].Capabilities = []string{"passthrough"}
	c.Models[0].Passthrough = policy
	t.Cleanup(s.CloseIdleConnections)
	return s
}
func TestPassthroughOpaqueBytesAuthAndVersionPath(t *testing.T) {
	raw := []byte{0, 255, 1, 2, 3, '{', 'x', '}'}
	var seen atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Add(1)
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("Content-Encoding") != "custom-opaque" || !bytes.Equal(body, raw) || r.URL.Path != "/base/native/child" || r.URL.RawQuery != "alt=sse" || (r.Header.Get("Authorization") != "Bearer upstream-secret" && r.Header.Get("X-Api-Key") != "upstream-secret" && r.Header.Get("X-Goog-Api-Key") != "upstream-secret") || r.Header.Get("Accept-Encoding") != "identity" || r.Header.Get("X-Request-Id") == "" || r.Header.Get("traceparent") == "" {
			t.Error("opaque/auth/path/trace mismatch")
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Set-Cookie", "never=forward")
		w.Header().Set("X-Secret", "never")
		w.WriteHeader(201)
		w.Write(raw)
	}))
	defer origin.Close()
	s := passthroughFixture(t, origin.URL+"/base", &config.PassthroughPolicy{Method: "PATCH", UpstreamPath: "/native", IncludeSubpath: true, AllowedQueryParams: []string{"alt"}})
	for _, protocol := range []string{"openai", "anthropic", "gemini"} {
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Providers[0].Protocol = protocol })
		r := httptest.NewRequest("PATCH", "/v1/passthrough/public/child?alt=sse", bytes.NewReader(raw))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/octet-stream")
		r.Header.Set("Content-Encoding", "custom-opaque")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 201 || !bytes.Equal(w.Body.Bytes(), raw) || w.Header().Get("Set-Cookie") != "" || w.Header().Get("X-Secret") != "" {
			t.Fatal("opaque relay", protocol, w.Code, w.Body.String())
		}
	}
	if seen.Load() != 3 {
		t.Fatal("retry/dispatch count")
	}
}
func TestPassthroughCompressedBinaryAndHEAD(t *testing.T) {
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	gz.Write([]byte("opaque response"))
	gz.Close()
	var seen atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Add(1)
		body, _ := io.ReadAll(r.Body)
		if len(body) != 0 || len(r.TransferEncoding) != 0 {
			t.Error("empty raw action acquired a body/framing")
		}
		if r.Header.Get("Accept-Encoding") != "identity" {
			t.Error("transparent decoding permitted")
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Encoding", "gzip")
		w.Write(compressed.Bytes())
	}))
	defer origin.Close()
	s := passthroughFixture(t, origin.URL, &config.PassthroughPolicy{Method: "POST", UpstreamPath: "/native"})
	w := call(s, "POST", "/v1/passthrough/public", testToken, "")
	if w.Code != 200 || w.Header().Get("Content-Encoding") != "gzip" || !bytes.Equal(w.Body.Bytes(), compressed.Bytes()) {
		t.Fatal("compressed bytes changed", w.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Models[0].Passthrough.Method = "HEAD" })
	w = call(s, "HEAD", "/v1/passthrough/public", testToken, "")
	if w.Code != 200 || w.Body.Len() != 0 || seen.Load() != 2 {
		t.Fatal("HEAD body or retries")
	}
}
func TestPassthroughRefusalsBeforeSend(t *testing.T) {
	var sends atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sends.Add(1); io.WriteString(w, "ok") }))
	defer origin.Close()
	s := passthroughFixture(t, origin.URL, &config.PassthroughPolicy{Method: "POST", UpstreamPath: "/native", AllowedQueryParams: []string{"alt"}})
	for _, tc := range []struct {
		method, path string
		status       int
	}{{"GET", "/v1/passthrough/public", 405}, {"POST", "/v1/passthrough/public/child", 404}, {"POST", "/v1/passthrough/public?alt=x&alt=y", 400}, {"POST", "/v1/passthrough/public?api_key=x", 400}, {"POST", "/v1/passthrough/public?alt=%zz", 400}, {"POST", "/v1/passthrough/public/../public", 400}, {"POST", "/v1/passthrough/public/%2f", 400}, {"POST", "/v1/passthrough//public", 400}} {
		w := call(s, tc.method, tc.path, testToken, "")
		if w.Code != tc.status || w.Header().Get("Location") != "" {
			t.Fatal("refusal", tc.path, w.Code, w.Body.String())
		}
	}
	c := s.config.Load()
	c.Features["provider_passthrough"] = false
	if call(s, "POST", "/v1/passthrough/public", testToken, "").Code != 404 {
		t.Fatal("flag off")
	}
	c.Features["provider_passthrough"] = true
	c.Models[0].Passthrough.UsageProfile = "openai_chat"
	if call(s, "POST", "/v1/passthrough/public", testToken, "").Code != 503 {
		t.Fatal("meter flag off")
	}
	c.Models[0].Passthrough.UsageProfile = "none"
	c.Features["guardrails"] = true
	c.Guardrails = []config.Guardrail{{ID: "required", Mode: "block", Detectors: []string{"email"}}}
	if call(s, "POST", "/v1/passthrough/public", testToken, "").Code != 422 {
		t.Fatal("guardrail bypass")
	}
	c.Features["guardrails"] = false
	c.PriceBook = nil
	if got := call(s, "POST", "/v1/passthrough/public", testToken, ""); got.Code != 422 || !strings.Contains(got.Body.String(), "model_price_required") {
		t.Fatalf("unpriced alias: %d %s", got.Code, got.Body.String())
	}
	if sends.Load() != 0 {
		t.Fatal("refused request dispatched")
	}
}
func TestPassthroughOptionalJSONAndSSEUsage(t *testing.T) {
	for _, tc := range []struct {
		profile, protocol, body string
		in, out                 int64
	}{{"openai_chat", "openai", `{"usage":{"prompt_tokens":3,"completion_tokens":4}}`, 3, 4}, {"openai_responses", "openai", `{"usage":{"input_tokens":5,"output_tokens":6}}`, 5, 6}, {"anthropic_messages", "anthropic", `{"usage":{"input_tokens":7,"output_tokens":8}}`, 7, 8}, {"gemini_generate_content", "gemini", `{"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":10}}`, 9, 10}} {
		t.Run(tc.profile, func(t *testing.T) {
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, tc.body)
			}))
			defer origin.Close()
			s := passthroughFixture(t, origin.URL, &config.PassthroughPolicy{Method: "POST", UpstreamPath: "/raw", UsageProfile: tc.profile})
			c := s.config.Load()
			c.Providers[0].Protocol = tc.protocol
			c.Features["provider_passthrough_usage"] = true
			observer := &providerNetworkUsageObserver{Handler: slog.NewJSONHandler(io.Discard, nil)}
			s.log = slog.New(observer)
			w := call(s, "POST", "/v1/passthrough/public", testToken, "")
			if w.Code != 200 || w.Body.String() != tc.body {
				t.Fatal("meter changed response")
			}
			if len(observer.states) != 1 || observer.states[0].inputTokens == nil || observer.states[0].outputTokens == nil || *observer.states[0].inputTokens != tc.in || *observer.states[0].outputTokens != tc.out {
				t.Fatal("native reported counters lost")
			}
		})
	}
}
func TestPassthroughQueryBoundsAndCanceled(t *testing.T) {
	p := &config.PassthroughPolicy{AllowedQueryParams: []string{"alt"}}
	for _, raw := range []string{"alt=" + strings.Repeat("a", 1025), "alt=x&&alt=y", "alt=x;alt=y", "alt=%00"} {
		if _, err := passthroughQuery(raw, p); err == nil {
			t.Fatal("unsafe query")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := passthroughFixture(t, "http://127.0.0.1:1", &config.PassthroughPolicy{Method: "POST", UpstreamPath: "/raw"})
	r := httptest.NewRequest("POST", "/v1/passthrough/public", nil).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer "+testToken)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code < 400 {
		t.Fatal("cancel admitted")
	}
}

func TestPassthroughSSEBytesNoKeepaliveAndUsage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := passthroughFixture(t, "http://origin.invalid", &config.PassthroughPolicy{Method: "POST", UpstreamPath: "/raw", UsageProfile: "openai_chat"})
		c := s.config.Load()
		c.Features["provider_passthrough_usage"] = true
		c.Features["stream_usage"] = true
		c.Network.ClientKeepaliveInterval = "1s"
		s.limits.Enabled = true
		s.limits.StreamReservationBytes = 1024
		s.streams = newStreamGate(1, 1<<20)
		raw := "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":13,\"completion_tokens\":21}}\n\ndata: [DONE]\n\n"
		s.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rd, wr := io.Pipe()
			go func() {
				time.Sleep(3 * time.Second)
				expected := int64(1024)
				if c.Features["stream_usage"] {
					expected += 2 * streamUsageMaxEventBytes
				}
				open, room, _ := s.streams.snapshot()
				if open != 1 || room != expected {
					t.Error("observer buffer omitted from stream-room admission", open, room, expected)
				}
				_, _ = io.WriteString(wr, raw)
				_ = wr.Close()
			}()
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: rd, Request: r}, nil
		})}
		observer := &providerNetworkUsageObserver{Handler: slog.NewJSONHandler(io.Discard, nil)}
		s.log = slog.New(observer)
		w := call(s, "POST", "/v1/passthrough/public", testToken, "")
		if w.Code != 200 || w.Body.String() != raw {
			t.Fatal("opaque SSE modified", w.Code, w.Body.String())
		}
		if len(observer.states) != 1 {
			t.Fatalf("expected one SSE usage observation, got %d", len(observer.states))
		}
		u := observer.states[0]
		if u.inputTokens == nil || u.outputTokens == nil || *u.inputTokens != 13 || *u.outputTokens != 21 {
			t.Fatal("SSE usage not metered")
		}
		c.Features["stream_usage"] = false
		w = call(s, "POST", "/v1/passthrough/public", testToken, "")
		if w.Code != 200 || w.Body.String() != raw || len(observer.states) != 2 ||
			observer.states[1].inputTokens != nil || observer.states[1].outputTokens != nil {
			t.Fatal("flag-off fabricated counters or changed bytes")
		}
	})
}

type passthroughQuotaProbe struct {
	quotarepo.Repository
	admissions []quotarepo.QuotaAdmission
	denied     bool
}

func (q *passthroughQuotaProbe) ReserveQuota(_ context.Context, _ config.QuotaConfig, a quotarepo.QuotaAdmission) (*quotarepo.QuotaReservation, error) {
	q.admissions = append(q.admissions, a)
	if q.denied {
		return nil, quotarepo.ErrQuotaProfile
	}
	return nil, nil
}
func TestPassthroughQuotaPrimaryAndNotSent(t *testing.T) {
	var sent atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		if r.Header.Get("Authorization") != "Bearer primary-secret" {
			t.Error("did not use primary")
		}
		io.WriteString(w, "opaque")
	}))
	defer origin.Close()
	s := passthroughFixture(t, origin.URL, &config.PassthroughPolicy{Method: "POST", UpstreamPath: "/raw"})
	c := s.config.Load()
	c.Features["budget_limits"] = true
	c.Features["tpm_limits"] = true
	c.Features["global_budget_limits"] = true
	c.Features["provider_budget_limits"] = true
	c.Features["provider_credential_pools"] = true
	c.Features["provider_credential_cooldowns"] = true
	c.Features["durable_usage"] = true
	c.Features["usage_analytics"] = true
	c.Providers[0].PrimaryCredentialID = "primary"
	c.Providers[0].Credentials = []config.ProviderCredential{{ID: "primary", APIKey: "primary-secret"}, {ID: "secondary", APIKey: "other-secret"}}
	q := &passthroughQuotaProbe{denied: true}
	s.SetQuotaRepository(q)
	writer := &usageWriterFixture{}
	s.SetUsageRepository(writer)
	observer := &providerNetworkUsageObserver{Handler: slog.NewJSONHandler(io.Discard, nil)}
	s.log = slog.New(observer)
	w := call(s, "POST", "/v1/passthrough/public", testToken, "not json")
	if w.Code != 422 || sent.Load() != 0 || len(q.admissions) != 1 {
		t.Fatal("raw quota bypass", w.Code)
	}
	a := q.admissions[0]
	if a.ProviderID != "a" || a.Model != "public" || a.KeyID != "test" || a.ProfileError == "" || !a.EnforceBudget || !a.EnforceTPM || !a.GlobalBudgetsEnabled || !a.ProviderBudgetsEnabled {
		t.Fatal("incomplete raw admission identity")
	}
	if len(observer.states) != 1 || observer.states[0].attempts != 0 || observer.states[0].sends != 0 {
		t.Fatalf("incorrect quota-refused observations: %+v", observer.states)
	}
	if writer.record != 1 || writer.begin != 0 || writer.finalize != 0 {
		t.Fatalf("quota refusal should record usage before any dispatch receipt: %+v", writer)
	}
	q.denied = false
	w = call(s, "POST", "/v1/passthrough/public", testToken, "not json")
	if w.Code != 200 || sent.Load() != 1 || writer.record != 1 || writer.begin != 1 || writer.finalize != 1 || len(observer.states) != 2 {
		t.Fatal("no applicable quota must not block", w.Code, writer.begin, writer.finalize)
	}
	u := observer.states[1]
	if u.inputTokens != nil || u.outputTokens != nil || u.attempts != 1 || u.sends != 1 || u.durable == nil || !u.durable.complete() {
		t.Fatal("opaque completion fabricated measurement or lost receipt")
	}
	if u.valuation == nil || u.valuation.tokens != nil || u.valuation.reason != "answer_not_measured" || u.durable.recoveryEstimate == nil {
		t.Fatal("opaque send lost its pricing evidence or acquired provider counters")
	}
	c.Providers[0].Network = &config.ProviderNetwork{}
	w = call(s, "POST", "/v1/passthrough/public", testToken, "opaque")
	if w.Code != 503 || sent.Load() != 1 || len(observer.states) != 3 || observer.states[2].attempts != 0 || observer.states[2].sends != 0 {
		t.Fatal("unavailable transport counted as dispatched", w.Code)
	}
	c.Providers[0].Network = nil
	c.Providers[0].Credentials[0].Disabled = true
	w = call(s, "POST", "/v1/passthrough/public", testToken, "opaque")
	if w.Code != 503 || sent.Load() != 1 {
		t.Fatal("disabled primary fell to another account", w.Code)
	}
}
func TestPassthroughAliasScopeConditionsAndCancellation(t *testing.T) {
	started, stopped := make(chan struct{}), make(chan struct{})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(started); testwait.Gone(t, r); close(stopped) }))
	defer origin.Close()
	s := passthroughFixture(t, origin.URL, &config.PassthroughPolicy{Method: "POST", UpstreamPath: "/raw"})
	c := s.config.Load()
	c.Features["model_aliases"] = true
	c.Models = append(c.Models, config.Model{ID: "alternate", AliasOf: "public"})
	c.Keys[0].AllowedModels = append(c.Keys[0].AllowedModels, "alternate")
	c.Keys[0].Scopes = []string{"route:chat"}
	if w := call(s, "POST", "/v1/passthrough/alternate", testToken, ""); w.Code != 403 {
		t.Fatal("route grant bypass", w.Code)
	}
	c.Keys[0].Scopes = []string{"route:passthrough"}
	c.Models[0].Targets[0].When = &config.TargetWhen{KeyIDs: []string{"other"}}
	c.Features["conditional_routing"] = true
	if w := call(s, "POST", "/v1/passthrough/alternate", testToken, ""); w.Code != 403 {
		t.Fatal("conditional target bypass", w.Code)
	}
	c.Models[0].Targets[0].When = nil
	ctx, cancel := context.WithCancel(context.Background())
	r := httptest.NewRequest("POST", "/v1/passthrough/alternate", nil).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer "+testToken)
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { s.Handler().ServeHTTP(w, r); close(done) }()
	<-started
	cancel()
	<-done
	<-stopped
	if w.Code != 499 {
		t.Fatal("client cancellation changed", w.Code)
	}
}

func TestPassthroughNoReplayAfterUncertainEmptyGET(t *testing.T) {
	for _, tc := range []struct{ method, header string }{{"GET", ""}, {"HEAD", ""}, {"POST", "Idempotency-Key"}, {"PUT", "X-Idempotency-Key"}, {"PATCH", "Idempotency-Key"}, {"DELETE", "X-Idempotency-Key"}} {
		t.Run(tc.method, func(t *testing.T) {
			var calls atomic.Int32
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				body, _ := io.ReadAll(r.Body)
				if len(body) != 0 || (tc.header == "" && len(r.TransferEncoding) != 0) {
					t.Error("empty application body/framing changed")
				}
				if tc.header != "" && r.Header.Get(tc.header) != "synthetic-idempotency" {
					t.Error("configured header lost")
				}
				if n == 2 {
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					_ = conn.Close()
					return
				}
				io.WriteString(w, "accepted")
			}))
			defer origin.Close()
			s := passthroughFixture(t, origin.URL, &config.PassthroughPolicy{Method: tc.method, UpstreamPath: "/native"})
			if tc.header != "" {
				editLiveConfig(s, func(cfg *config.Config) {
					cfg.Providers[0].Headers = map[string]string{tc.header: "synthetic-idempotency"}
				})
			}
			if w := call(s, tc.method, "/v1/passthrough/public", testToken, ""); w.Code != 200 {
				t.Fatal("warm connection failed", w.Code)
			}
			w := call(s, tc.method, "/v1/passthrough/public", testToken, "")
			if w.Code != 502 || calls.Load() != 2 {
				t.Fatal("uncertain opaque action replayed", w.Code, calls.Load())
			}
		})
	}
}

func TestPassthroughExplicitEncodingHeaderAuth(t *testing.T) {
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	gz.Write([]byte("opaque encoded response"))
	gz.Close()
	var seen atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Add(1)
		if r.Header.Get("Accept-Encoding") != "upstream-secret" || r.Header.Get("Authorization") != "" {
			t.Error("accepted explicit header authentication overwritten")
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Encoding", "gzip")
		w.Write(compressed.Bytes())
	}))
	defer origin.Close()
	s := passthroughFixture(t, origin.URL, &config.PassthroughPolicy{Method: "GET", UpstreamPath: "/native"})
	p := &s.config.Load().Providers[0]
	p.Auth = &config.ProviderAuth{Type: "header", Header: "Accept-Encoding"}
	if err := config.ValidateProviderAuthOptions(*p); err != nil {
		t.Fatal("invalid authentication fixture", err)
	}
	w := call(s, "GET", "/v1/passthrough/public", testToken, "")
	if w.Code != 200 || w.Header().Get("Content-Encoding") != "gzip" || !bytes.Equal(w.Body.Bytes(), compressed.Bytes()) || seen.Load() != 1 {
		t.Fatal("explicit header credential/opaque response mismatch", w.Code)
	}
}

type passthroughCloseBody struct {
	io.Reader
	closed bool
}

func (b *passthroughCloseBody) Close() error { b.closed = true; return nil }
func TestPassthroughUnexpectedUpgradeCauseAndReceiptClosure(t *testing.T) {
	s := passthroughFixture(t, "http://origin.invalid", &config.PassthroughPolicy{Method: "POST", UpstreamPath: "/native"})
	c := s.config.Load()
	c.Features["durable_usage"] = true
	c.Features["usage_analytics"] = true
	writer := &usageWriterFixture{}
	s.SetUsageRepository(writer)
	body := &passthroughCloseBody{Reader: strings.NewReader("private-upgrade-bytes")}
	s.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 101, Header: http.Header{"Upgrade": []string{"private-upgrade-header"}}, Body: body, Request: r}, nil
	})}
	var logs bytes.Buffer
	observer := &providerNetworkUsageObserver{Handler: slog.NewJSONHandler(&logs, nil)}
	s.log = slog.New(telemetry.NewContextHandler(observer))
	w := call(s, "POST", "/v1/passthrough/public", testToken, "")
	if w.Code != 502 || !strings.Contains(w.Body.String(), "passthrough_protocol_unsupported") || !body.closed || writer.begin != 1 || writer.finalize != 1 {
		t.Fatal("upgrade refusal/closure missing", w.Code, body.closed, writer.begin, writer.finalize)
	}
	if len(observer.states) != 1 || observer.states[0].durable == nil || !observer.states[0].durable.indeterminate() || observer.states[0].attempts != 1 {
		t.Fatal("unexpected upgrade fabricated a complete provider receipt")
	}
	failures := 0
	for _, line := range bytes.Split(bytes.TrimSpace(logs.Bytes()), []byte{'\n'}) {
		var record map[string]any
		if json.Unmarshal(line, &record) != nil {
			t.Fatal("invalid log")
		}
		if record["msg"] == "request_failed" {
			failures++
			if record["error"] != "unexpected provider protocol upgrade" || record["request_id"] != w.Header().Get("X-Request-Id") || record["trace_id"] == "" || record["span_id"] == "" {
				t.Fatal("missing correlated finite cause")
			}
		}
	}
	if failures != 1 || strings.Contains(logs.String(), "private-upgrade") || strings.Contains(w.Body.String(), "private-upgrade") {
		t.Fatal("unowned or unsafe upgrade diagnostics")
	}
}

// methodOverrideHeaders are the headers some servers read to run another
// method than the request line's. The provider receives the alias's pinned
// method and none of them, and the gateway itself never reads them.
var methodOverrideHeaders = []string{"X-HTTP-Method-Override", "X-HTTP-Method", "X-Method-Override"}

func TestPassthroughNeverForwardsMethodOverrideHeaders(t *testing.T) {
	var sends atomic.Int32
	var seenMethod, leaked atomic.Value
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		seenMethod.Store(r.Method)
		for _, name := range methodOverrideHeaders {
			if len(r.Header.Values(name)) > 0 {
				leaked.Store(name)
			}
		}
		io.WriteString(w, "ok")
	}))
	defer origin.Close()
	s := passthroughFixture(t, origin.URL, &config.PassthroughPolicy{Method: "POST", UpstreamPath: "/native"})
	r := httptest.NewRequest("POST", "/v1/passthrough/public", strings.NewReader("{}"))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	for _, name := range methodOverrideHeaders {
		r.Header.Set(name, "DELETE")
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 || sends.Load() != 1 {
		t.Fatalf("relay: %d %s, %d sends", w.Code, w.Body.String(), sends.Load())
	}
	if got, _ := seenMethod.Load().(string); got != "POST" {
		t.Fatalf("the provider received method %q", got)
	}
	if name, _ := leaked.Load().(string); name != "" {
		t.Fatalf("the provider received %s", name)
	}
	// An override never turns a refused method into the alias's one.
	for _, name := range methodOverrideHeaders {
		r := httptest.NewRequest("PATCH", "/v1/passthrough/public", strings.NewReader("{}"))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set(name, "POST")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 405 || w.Header().Get("Allow") != "POST" {
			t.Fatalf("PATCH with %s: POST: %d %s", name, w.Code, w.Body.String())
		}
	}
	if sends.Load() != 1 {
		t.Fatal("a refused method reached the provider")
	}
}
