package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"github.com/m7gtw/gateway/internal/telemetry"
)

type modelRateSpy struct {
	quotarepo.Repository
	mu     sync.Mutex
	groups [][]config.RatePolicy
	refuse string
}

func (m *modelRateSpy) AdmitModelRates(ctx context.Context, policies []config.RatePolicy) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.groups = append(m.groups, append([]config.RatePolicy(nil), policies...))
	for _, p := range policies {
		if p.ModelRateAlias() == m.refuse {
			return &quotarepo.RateLimitExceeded{PolicyID: p.ID, RetryAfter: 17}
		}
	}
	return nil
}
func (m *modelRateSpy) aliases() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []string{}
	for _, p := range m.groups {
		out = append(out, p[0].ModelRateAlias())
	}
	return out
}
func installModelRateSpy(s *Server, aliases ...string) *modelRateSpy {
	c := s.config.Load()
	c.Features["rate_limits"], c.Features["model_rate_limits"], c.Features["key_model_rate_limits"], c.Features["long_window_rate_limits"] = true, true, true, true
	for _, alias := range aliases {
		c.RatePolicies = append(c.RatePolicies, config.RatePolicy{ID: "rate_" + alias, Subject: "model", SubjectID: alias, RequestsPerWindow: 2}, config.RatePolicy{ID: "key_" + alias, Subject: "key_model", SubjectID: c.Keys[0].ID, ModelID: alias, RequestsPerWindow: 3, Window: "1d"})
	}
	spy := &modelRateSpy{}
	s.SetQuotaRepository(spy)
	return spy
}

func TestModelRateIngressAliasCanonicalizationAndRejectionBeforeProvider(t *testing.T) {
	for _, route := range []struct{ path, cap, protocol, body string }{
		{"/v1/chat/completions", "chat", "openai", `{"model":"public","messages":[{"role":"user","content":"hello"}]}`},
		{"/v1/embeddings", "embeddings", "openai", `{"model":"public","input":"hello"}`},
		{"/v1/messages", "messages", "openai", `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"hello"}]}`},
		{"/v1beta/models/public:generateContent", "generate_content", "gemini", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`},
		{"/v1/messages/count_tokens", "messages", "anthropic", `{"model":"public","messages":[{"role":"user","content":"hello"}]}`},
	} {
		t.Run(route.path, func(t *testing.T) {
			calls := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; w.WriteHeader(500) }))
			defer upstream.Close()
			s := fixture(t, upstream.URL)
			c := s.config.Load()
			c.Providers[0].Protocol = route.protocol
			c.Models[0].Capabilities = []string{route.cap}
			c.Features["anthropic_messages"], c.Features["gemini_generate_content"], c.Features["ingress_translation"] = true, true, true
			spy := installModelRateSpy(s, "public")
			spy.refuse = "public"
			got := retryCall(s, route.path, route.body)
			if got.Code != 429 || got.Header().Get("Retry-After") != "17" || calls != 0 {
				t.Fatalf("late refusal %d calls%d %s", got.Code, calls, got.Body.String())
			}
			if a := spy.aliases(); len(a) != 1 || a[0] != "public" || len(spy.groups[0]) != 2 {
				t.Fatalf("matching group not atomic/profile incomplete: %v", a)
			}
		})
	}
	// Canonicalization precedes per-request dedupe. A caller-controlled alias
	// cannot get a separate counter or evade the canonical policy.
	s := fixture(t, "http://unused.invalid")
	c := s.config.Load()
	c.Models = append(c.Models, config.Model{ID: "alternate", AliasOf: "public"})
	c.Features["model_aliases"] = true
	spy := installModelRateSpy(s, "public")
	u := &usageState{}
	r := httptest.NewRequest("POST", "/", nil).WithContext(context.WithValue(context.Background(), usageContextKey{}, u))
	for _, alias := range []string{"alternate", "public", "alternate"} {
		if !s.admitModelRate(httptest.NewRecorder(), r, &c.Keys[0], alias) {
			t.Fatal("canonical admission denied")
		}
	}
	if len(spy.aliases()) != 1 {
		t.Fatal("alias-of double counted")
	}
}

func TestModelRateAutoSelectedAliasAndPerOperationDedupe(t *testing.T) {
	s, _, _ := autoRouteFixture(t)
	spy := installModelRateSpy(s, "auto", "coder")
	got := autoChat(s, "write a python function")
	if got.Code != 200 {
		t.Fatalf("auto request: %d %s", got.Code, got.Body.String())
	}
	if a := spy.aliases(); len(a) != 2 || a[0] != "auto" || a[1] != "coder" {
		t.Fatalf("auto bypassed selected model: %v", a)
	}
	spy.refuse = "coder"
	got = autoChat(s, "write a python function")
	if got.Code != 429 {
		t.Fatalf("selected destination bypassed: %d %s", got.Code, got.Body.String())
	}
	if a := spy.aliases(); len(a) != 4 || a[2] != "auto" || a[3] != "coder" {
		t.Fatal("new operation inherited old dedupe state")
	}
}

func TestModelRateConcurrentDedupeMarksOnlySuccessfulAdmission(t *testing.T) {
	s := fixture(t, "http://unused.invalid")
	spy := installModelRateSpy(s, "public")
	c := s.config.Load()
	u := &usageState{}
	r := httptest.NewRequest("POST", "/", nil).WithContext(context.WithValue(context.Background(), usageContextKey{}, u))
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !s.admitModelRate(httptest.NewRecorder(), r, &c.Keys[0], "public") {
				t.Error("admission failed")
			}
		}()
	}
	wg.Wait()
	if len(spy.aliases()) != 1 {
		t.Fatal("concurrent operation double counted")
	}
	u = &usageState{}
	r = r.WithContext(context.WithValue(r.Context(), usageContextKey{}, u))
	spy.refuse = "public"
	if s.admitModelRate(httptest.NewRecorder(), r, &c.Keys[0], "public") {
		t.Fatal("refusal accepted")
	}
	spy.refuse = ""
	if !s.admitModelRate(httptest.NewRecorder(), r, &c.Keys[0], "public") || u.modelRates.count != 1 {
		t.Fatal("failed admission poisoned dedupe")
	}
}

func TestModelRateRealtimeFreshResponsesAndLateEnforcement(t *testing.T) {
	s := fixture(t, "http://unused.invalid")
	spy := installModelRateSpy(s, "public")
	c := s.config.Load()
	key := &c.Keys[0]
	// Calling the group represents a new response; it deliberately does not
	// consult the shared session usage's per-HTTP-request dedupe set.
	for i := 0; i < 2; i++ {
		if err := s.admitModelRateGroup(context.Background(), c, key, "public", nil); err != nil {
			t.Fatal(err)
		}
	}
	if len(spy.aliases()) != 2 {
		t.Fatal("second realtime response bypassed admission")
	}
	c.Features["model_rate_limits"], c.Features["key_model_rate_limits"] = false, false
	rs := &rtSession{s: s, key: key, r: httptest.NewRequest("GET", "/v1/realtime?model=public", nil), usage: &usageState{model: "public"}}
	if rs.isEnforced() {
		t.Fatal("disabled model policies changed WS profile")
	}
	c.Features["model_rate_limits"] = true
	if !rs.isEnforced() {
		t.Fatal("newly activated model policy left unreadable stream permissive")
	}
	end := rs.unreadable("client", errors.New("synthetic malformed frame"))
	if !end.fail {
		t.Fatal("enforced model-only stream did not fail closed")
	}
}

func TestModelRateDenialJourneyAttributionAndNoMatchBaseline(t *testing.T) {
	s, _, _ := autoRouteFixture(t)
	spy := installModelRateSpy(s, "coder")
	spy.refuse = "coder"
	var output bytes.Buffer
	s.log = slog.New(telemetry.NewContextHandler(slog.NewJSONHandler(&output, nil)))
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"write a python function"}]}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("X-Request-Id", "model-denial-request")
	r.Header.Set("traceparent", "00-1234567890abcdef1234567890abcdef-1234567890abcdef-01")
	got := httptest.NewRecorder()
	s.Handler().ServeHTTP(got, r)
	if got.Code != 429 {
		t.Fatalf("expected selected-alias refusal: %d %s", got.Code, got.Body.String())
	}
	found := false
	for _, line := range strings.Split(strings.TrimSpace(output.String()), "\n") {
		var event map[string]any
		if json.Unmarshal([]byte(line), &event) != nil {
			t.Fatal("invalid structured log")
		}
		if event["msg"] != "request" || event["request_id"] != "model-denial-request" {
			continue
		}
		found = true
		if event["model"] != "coder" || event["requested_model"] != "auto" || event["trace_id"] != "1234567890abcdef1234567890abcdef" || event["key_id"] != "test" {
			t.Fatal("canonical denial lost identity/model/request journey")
		}
	}
	if !found {
		t.Fatal("request denial missing structured event")
	}
	for _, enabled := range []bool{false, true} {
		c := s.config.Load()
		c.Features["model_rate_limits"] = enabled
		u := &usageState{model: "baseline"}
		req := httptest.NewRequest("POST", "/", nil).WithContext(context.WithValue(context.Background(), usageContextKey{}, u))
		if !s.admitModelRate(httptest.NewRecorder(), req, &c.Keys[0], "public") || u.model != "baseline" || u.requestedModel != "" {
			t.Fatal("flag-off/no-match changed existing attribution")
		}
	}
}
