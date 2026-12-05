package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
)

// rateRefusalRepository refuses the legacy RPM group and the model rate
// group with a fully described policy, as the PostgreSQL store does.
type rateRefusalRepository struct {
	quotarepo.Repository
	rpm, model *quotarepo.RateLimitExceeded
}

func (q *rateRefusalRepository) AdmitRPM(context.Context, []config.RatePolicy) error {
	if q.rpm != nil {
		return q.rpm
	}
	return nil
}
func (q *rateRefusalRepository) AdmitModelRates(context.Context, []config.RatePolicy) error {
	if q.model != nil {
		return q.model
	}
	return nil
}

var rateReset = time.Date(2026, 11, 26, 15, 4, 0, 0, time.UTC)

func rateFixture(t *testing.T, upstream string, q *rateRefusalRepository) *Server {
	t.Helper()
	s := fixture(t, upstream)
	c := s.config.Load()
	c.Features["rate_limits"], c.Features["model_rate_limits"], c.Features["long_window_rate_limits"] = true, true, true
	c.Features["anthropic_messages"], c.Features["gemini_generate_content"], c.Features["ingress_translation"] = true, true, true
	c.Features["openai_responses"] = true
	c.RatePolicies = []config.RatePolicy{
		{ID: "team-minute", Subject: "key", SubjectID: c.Keys[0].ID, RPM: 5},
		{ID: "public-hour", Subject: "model", SubjectID: "public", RequestsPerWindow: 100, Window: "1h"},
	}
	s.SetQuotaRepository(q)
	return s
}

// TestRateRefusalNamesPolicyOnEveryRoute: each 429 rate_limit_exceeded,
// from the legacy RPM group and from the model rate group, names the policy,
// its limit, window and reset, with Retry-After unchanged and no provider
// call, on chat and the other inference routes.
func TestRateRefusalNamesPolicyOnEveryRoute(t *testing.T) {
	routes := []struct{ path, cap, protocol, body string }{
		{"/v1/chat/completions", "chat", "openai", `{"model":"public","messages":[{"role":"user","content":"hello"}]}`},
		{"/v1/embeddings", "embeddings", "openai", `{"model":"public","input":"hello"}`},
		{"/v1/messages", "messages", "openai", `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"hello"}]}`},
		{"/v1beta/models/public:generateContent", "generate_content", "gemini", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`},
		{"/v1/messages/count_tokens", "messages", "anthropic", `{"model":"public","messages":[{"role":"user","content":"hello"}]}`},
		{"/v1/responses", "responses", "openai", `{"model":"public","input":"hello","store":false}`},
		{"/v1/passthrough/public", "passthrough", "openai", `{"opaque":true}`},
	}
	groups := []struct {
		name string
		q    *rateRefusalRepository
		want string
		wait string
	}{
		{"legacy", &rateRefusalRepository{rpm: &quotarepo.RateLimitExceeded{PolicyID: "team-minute", RetryAfter: 23, Limit: 5, Window: "1m", ResetsAt: rateReset}},
			"Inference request limit exceeded: policy team-minute allows 5 requests per minute; it resets at 2026-11-26T15:04:00Z", "23"},
		{"model", &rateRefusalRepository{model: &quotarepo.RateLimitExceeded{PolicyID: "public-hour", RetryAfter: 1800, Limit: 100, Window: "1h", ResetsAt: rateReset}},
			"Inference request limit exceeded: policy public-hour allows 100 requests per hour; it resets at 2026-11-26T15:04:00Z", "1800"},
	}
	for _, group := range groups {
		for _, route := range routes {
			t.Run(group.name+route.path, func(t *testing.T) {
				calls := 0
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; w.WriteHeader(500) }))
				defer upstream.Close()
				s := rateFixture(t, upstream.URL, group.q)
				c := s.config.Load()
				c.Providers[0].Protocol = route.protocol
				c.Models[0].Capabilities = []string{route.cap}
				if route.cap == "passthrough" {
					c.Features["provider_passthrough"] = true
					c.Models[0].Passthrough = &config.PassthroughPolicy{Method: "POST", UpstreamPath: "/native"}
				}
				got := retryCall(s, route.path, route.body)
				if got.Code != 429 || got.Header().Get("Retry-After") != group.wait || calls != 0 {
					t.Fatalf("refusal %d Retry-After %q calls %d: %s", got.Code, got.Header().Get("Retry-After"), calls, got.Body.String())
				}
				body := got.Body.String()
				if !strings.Contains(body, "rate_limit_exceeded") || !strings.Contains(body, group.want) {
					t.Fatalf("refusal does not name the policy: %s", body)
				}
			})
		}
	}
}

// TestRealtimeRateRefusalNamesPolicy: both Realtime refusal paths (the
// legacy group and the model group) carry the same named message and
// Retry-After into the error event.
func TestRealtimeRateRefusalNamesPolicy(t *testing.T) {
	for _, tc := range []struct {
		q    *rateRefusalRepository
		want string
	}{
		{&rateRefusalRepository{rpm: &quotarepo.RateLimitExceeded{PolicyID: "team-minute", RetryAfter: 23, Limit: 1, Window: "1m", ResetsAt: rateReset}},
			"Inference request limit exceeded: policy team-minute allows 1 request per minute; it resets at 2026-11-26T15:04:00Z"},
		{&rateRefusalRepository{model: &quotarepo.RateLimitExceeded{PolicyID: "public-hour", RetryAfter: 23, Limit: 100, Window: "1d", ResetsAt: rateReset}},
			"Inference request limit exceeded: policy public-hour allows 100 requests per UTC day; it resets at 2026-11-26T15:04:00Z"},
	} {
		s := rateFixture(t, "http://unused.invalid", tc.q)
		c := s.config.Load()
		rs := &rtSession{s: s, r: httptest.NewRequest(http.MethodGet, "/v1/realtime?model=public", nil), cfg: c, key: &c.Keys[0], usage: &usageState{keyID: c.Keys[0].ID, model: "public", operation: "realtime"}}
		resp, refusal := rs.admit(nil, false, "event")
		if resp != nil || refusal == nil || refusal.code != "rate_limit_exceeded" || refusal.retryAfter != 23 || refusal.message != tc.want {
			t.Fatalf("realtime refusal %+v", refusal)
		}
	}
}

// TestRateRefusalMessageWithoutDetails: a repository that reports only
// the policy ID still names it, and one that reports nothing keeps the old
// text; nothing else is invented.
func TestRateRefusalMessageWithoutDetails(t *testing.T) {
	if got := rateRefusalMessage(&quotarepo.RateLimitExceeded{PolicyID: "p", RetryAfter: 3}); got != "Inference request limit exceeded: policy p" {
		t.Fatal(got)
	}
	if got := rateRefusalMessage(&quotarepo.RateLimitExceeded{RetryAfter: 3}); got != "Inference request limit exceeded" {
		t.Fatal(got)
	}
	// An end-user policy says the limit is each end user's, never which one.
	if got := rateRefusalMessage(&quotarepo.RateLimitExceeded{PolicyID: "team-users", Limit: 5, Window: "1m", PerEndUser: true}); got != "Inference request limit exceeded: policy team-users (per end user) allows 5 requests per minute" {
		t.Fatal(got)
	}
	// The body stays a well-formed problem whose message is the named text.
	w := httptest.NewRecorder()
	problem(w, 429, "rate_limit_exceeded", rateRefusalMessage(&quotarepo.RateLimitExceeded{PolicyID: `p"x`, Limit: 2, Window: "1m"}))
	var parsed struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &parsed); err != nil || parsed.Error.Code != "rate_limit_exceeded" || parsed.Error.Message != `Inference request limit exceeded: policy p"x allows 2 requests per minute` {
		t.Fatal(err, w.Body.String())
	}
}
