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
	"github.com/m7gtw/gateway/internal/corekit"
)

func TestEndUserAndTimingCapturePostgres(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(20 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s, db, admin := ownershipFixture(t, upstream.URL)
	chat := func(header, user string) *httptest.ResponseRecorder {
		body := `{"model":"public","messages":[{"role":"user","content":"hi"}]` + user + `}`
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		if header != "" {
			req.Header.Set(endUserHeader, header)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		s.awaitAfterResponse(context.Background())
		return w
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	event := func(w *httptest.ResponseRecorder) (string, *int64) {
		t.Helper()
		e, err := db.Request(ctx, w.Header().Get("X-Request-Id"))
		if err != nil {
			t.Fatal(err)
		}
		return e.EndUser, e.TTFBMS
	}
	// Flags off: the header is ignored and nothing is recorded.
	off := chat("alice", "")
	if off.Code != 200 {
		t.Fatal(off.Code, off.Body.String())
	}
	if u, ttfb := event(off); u != "" || ttfb != nil {
		t.Fatal("captured with flags off", u, ttfb)
	}
	c := s.config.Load()
	c.Features["end_user_tracking"], c.Features["request_timing"] = true, true
	if got := chat("bad\x01id", ""); got.Code != 400 {
		t.Fatal("control character accepted", got.Code)
	}
	if got := chat(strings.Repeat("x", 129), ""); got.Code != 400 {
		t.Fatal("oversized end user accepted", got.Code)
	}
	header := chat("alice", `,"user":"bob"`)
	if u, ttfb := event(header); u != "alice" || ttfb == nil || *ttfb < 20 {
		t.Fatal("header must win and TTFB must cover the upstream wait", u, ttfb)
	}
	body := chat("", `,"user":"bob"`)
	if u, _ := event(body); u != "bob" {
		t.Fatal("OpenAI user field not captured", u)
	}
	// An unusable body value is forwarded but leaves the end user unknown.
	odd := chat("", `,"user":42`)
	if odd.Code != 200 {
		t.Fatal(odd.Code)
	}
	if u, _ := event(odd); u != "" {
		t.Fatal("non-string user captured", u)
	}
	logs := adminGet(s, "/api/admin/logs?end_user=alice", admin)
	if logs.Code != 200 || strings.Count(logs.Body.String(), `"end_user":"alice"`) != 1 || strings.Contains(logs.Body.String(), `"end_user":"bob"`) {
		t.Fatal("log filter", logs.Code, logs.Body.String())
	}
	report := adminGet(s, "/api/admin/analytics?end_user=bob", admin)
	var r struct {
		Summary   struct{ Requests int64 } `json:"summary"`
		ByEndUser []struct{ Name string }  `json:"by_end_user"`
	}
	if report.Code != 200 || json.Unmarshal(report.Body.Bytes(), &r) != nil || r.Summary.Requests != 1 || len(r.ByEndUser) != 1 || r.ByEndUser[0].Name != "bob" {
		t.Fatal("analytics filter and ranking", report.Code, report.Body.String())
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["request_log_export"] = true })
	csv := adminGet(s, "/api/admin/logs/export?end_user=alice", admin)
	if csv.Code != 200 || !strings.Contains(csv.Body.String(), "end_user,ttfb_ms") || !strings.Contains(csv.Body.String(), ",alice,") {
		t.Fatal("CSV", csv.Code, csv.Body.String())
	}
	// Flag off rejects the filter rather than silently ignoring it.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["end_user_tracking"] = false })
	for _, path := range []string{"/api/admin/logs?end_user=alice", "/api/admin/analytics?end_user=alice"} {
		if got := adminGet(s, path, admin); got.Code != 400 {
			t.Fatal("filter accepted with flag off", path, got.Code)
		}
	}
}

func TestSessionTrackingPostgres(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s, _, admin := ownershipFixture(t, upstream.URL)
	chat := func(session string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		if session != "" {
			req.Header.Set(corekit.SessionHeader, session)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		s.awaitAfterResponse(context.Background())
		return w
	}
	// Flag off: header ignored, filter refused.
	if got := chat("run-1"); got.Code != 200 {
		t.Fatal(got.Code)
	}
	if got := adminGet(s, "/api/admin/logs?session_id=run-1", admin); got.Code != 400 {
		t.Fatal("filter with flag off", got.Code)
	}
	c := s.config.Load()
	c.Features["session_tracking"], c.Features["request_log_export"] = true, true
	if got := chat("bad\nid"); got.Code != 400 {
		t.Fatal("control character accepted", got.Code)
	}
	for _, id := range []string{"run-2", "run-2", "other", ""} {
		if got := chat(id); got.Code != 200 {
			t.Fatal(got.Code)
		}
	}
	logs := adminGet(s, "/api/admin/logs?session_id=run-2", admin)
	if logs.Code != 200 || strings.Count(logs.Body.String(), `"session_id":"run-2"`) != 2 || strings.Contains(logs.Body.String(), "other") {
		t.Fatal(logs.Code, logs.Body.String())
	}
	if strings.Contains(adminGet(s, "/api/admin/logs?session_id=run-1", admin).Body.String(), "run-1") {
		t.Fatal("session recorded while the flag was off")
	}
	summary := adminGet(s, "/api/admin/sessions/run-2", admin)
	var sum struct {
		Requests  int64    `json:"requests"`
		Models    []string `json:"models"`
		Providers []string `json:"providers"`
		Keys      int64    `json:"keys"`
		FirstAt   *string  `json:"first_at"`
	}
	if summary.Code != 200 || json.Unmarshal(summary.Body.Bytes(), &sum) != nil || sum.Requests != 2 || len(sum.Models) != 1 || sum.Models[0] != "public" || len(sum.Providers) != 1 || sum.Keys != 1 || sum.FirstAt == nil {
		t.Fatal("summary", summary.Code, summary.Body.String())
	}
	if other := adminGet(s, "/api/admin/sessions/run-2?team=other-team", admin); other.Code != 200 || !strings.Contains(other.Body.String(), `"requests":0`) {
		t.Fatal("team scope", other.Code, other.Body.String())
	}
	if bad := adminGet(s, "/api/admin/sessions/bad%0Aid", admin); bad.Code != 400 {
		t.Fatal("invalid session id", bad.Code)
	}
	csv := adminGet(s, "/api/admin/logs/export?session_id=run-2", admin)
	if csv.Code != 200 || !strings.Contains(csv.Body.String(), ",session_id") || strings.Count(csv.Body.String(), ",run-2") != 2 {
		t.Fatal("CSV", csv.Code, csv.Body.String())
	}
}

func TestEndUserRateLimitsPostgres(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer upstream.Close()
	s, db, _ := ownershipFixture(t, upstream.URL)
	c := s.config.Load()
	team := c.Keys[0].Team
	if team == "" {
		team = "platform"
		c.Keys[0].Team = team
	}
	c.RatePolicies = []config.RatePolicy{{ID: "per-user", Subject: "end_user", SubjectID: team, RPM: 2}}
	for _, f := range []string{"rate_limits", "end_user_tracking", "end_user_rate_limits"} {
		c.Features[f] = true
	}
	chat := func(user string) int {
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		if user != "" {
			req.Header.Set(endUserHeader, user)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		s.awaitAfterResponse(context.Background())
		return w.Code
	}
	// The RPM window is the database clock's minute: three requests prove
	// the limit only inside one window. When the minute turns between the
	// first and the third, the sequence runs again in the new window (the
	// fresh window is the limit's documented behaviour, not a flake).
	minute := func() time.Time {
		now, err := db.DatabaseNow(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return now.UTC().Truncate(time.Minute)
	}
	for attempt := 0; ; attempt++ {
		start := minute()
		a, b, third := chat("alice"), chat("alice"), chat("alice")
		if minute() != start && attempt == 0 {
			continue
		}
		if a != 200 || b != 200 {
			t.Fatal("within limit", a, b)
		}
		if third != 429 {
			t.Fatal("third alice request", third)
		}
		break
	}
	if got := chat("bob"); got != 200 {
		t.Fatal("bob shares alice's counter", got)
	}
	for i := 0; i < 3; i++ {
		if got := chat(""); got != 200 {
			t.Fatal("undeclared end user counted", got)
		}
	}
	c.Features["end_user_rate_limits"] = false
	if got := chat("alice"); got != 200 {
		t.Fatal("flag off still limits", got)
	}
	bad, _ := cloneConfig(c)
	bad.Features["end_user_tracking"] = false
	if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "end_user") {
		t.Fatal("end_user policy without its flags accepted", err)
	}
}

func TestRequestAttemptsPostgres(t *testing.T) {
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(503)
	}))
	defer failing.Close()
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer healthy.Close()
	s, db, admin := ownershipFixture(t, failing.URL)
	c := s.config.Load()
	c.Providers = append(c.Providers, config.Provider{ID: "b", Protocol: "openai", BaseURL: healthy.URL, APIKeyEnv: "TEST_PROVIDER_KEY"})
	c.Models[0].Targets = append(c.Models[0].Targets, config.Target{Provider: "b", Model: "upstream-model"})
	addTestTextPrices(c, "b", "upstream-model")
	chat := func() string {
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		s.awaitAfterResponse(context.Background())
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		return w.Header().Get("X-Request-Id")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	off := chat()
	if e, err := db.Request(ctx, off); err != nil || e.Attempts != nil {
		t.Fatal("attempts recorded with the flag off", err, e.Attempts)
	}
	c.Features["request_attempts"], c.Features["request_log_export"] = true, true
	on := chat()
	e, err := db.Request(ctx, on)
	if err != nil || e.Attempts == nil || *e.Attempts != 2 {
		t.Fatal("fallback attempts", err, e.Attempts)
	}
	csv := adminGet(s, "/api/admin/logs/export?request_id="+on, admin)
	if !strings.Contains(csv.Body.String(), ",attempts") || !strings.Contains(csv.Body.String(), ",2") {
		t.Fatal("CSV", csv.Body.String())
	}
}
