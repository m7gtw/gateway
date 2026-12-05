package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func latencyFixture(t *testing.T) (*Server, *config.Config, map[string]json.RawMessage) {
	t.Helper()
	s := fixture(t, "https://one.example/v1", "https://two.example/v1")
	c := s.config.Load()
	c.Features["latency_routing"] = true
	c.Models[0].Capabilities = []string{"chat"}
	c.Models[0].LatencyRouting = &config.LatencyRoutingPolicy{MaxAge: "1m", ProbeEvery: 10}
	var body map[string]json.RawMessage
	_ = json.Unmarshal([]byte(`{"model":"public","messages":[{"role":"user","content":"test"}]}`), &body)
	return s, c, body
}
func TestLatencyRoutingEWMAExpiryPenaltiesAndCanceledSamples(t *testing.T) {
	s, c, body := latencyFixture(t)
	model := &c.Models[0]
	now := time.Date(2026, 10, 23, 18, 0, 0, 0, time.UTC)
	s.latency.now = func() time.Time { return now }
	sample := func(target int, duration time.Duration, status int, err error) {
		finish := s.startLatencyAttempt(context.Background(), c, model, "chat", body, target)
		now = now.Add(duration)
		finish(&http.Response{StatusCode: status}, err)
	}
	sample(0, 100*time.Millisecond, 200, nil)
	sample(1, 10*time.Millisecond, 200, nil)
	order := s.latencyTargetOrder(c, model, "chat", body, []int{0, 1})
	if order[0] != 1 {
		t.Fatal("faster target was not selected")
	}
	sample(1, 110*time.Millisecond, 200, nil)
	rows := s.latencyStatuses(c)
	if got := *rows[0].Targets[1].HeaderLatencyMS; got != 30 {
		t.Fatalf("EWMA=%v", got)
	}
	// Caller errors never update the score, failures get a bounded fixed penalty.
	sample(1, time.Millisecond, 400, nil)
	if got := *s.latencyStatuses(c)[0].Targets[1].HeaderLatencyMS; got != 30 {
		t.Fatalf("4xx changed score %v", got)
	}
	sample(1, time.Millisecond, 429, nil)
	if got := *s.latencyStatuses(c)[0].Targets[1].HeaderLatencyMS; got < 6000 {
		t.Fatalf("failure penalty absent %v", got)
	}
	before := s.latencyStatuses(c)[0].Targets[0].Samples
	streamFinish := s.startLatencyAttempt(context.Background(), c, model, "chat", body, 0)
	streamFinish(&http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream; charset=utf-8"}}}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	finish := s.startLatencyAttempt(ctx, c, model, "chat", body, 0)
	cancel()
	now = now.Add(time.Second)
	finish(nil, context.Canceled)
	sample(0, time.Millisecond, 0, context.DeadlineExceeded)
	if s.latencyStatuses(c)[0].Targets[0].Samples != before {
		t.Fatal("cancellation became latency sample")
	}
	now = now.Add(2 * time.Minute)
	for _, item := range s.latencyStatuses(c)[0].Targets {
		if item.Known || item.HeaderLatencyMS != nil || item.ObservedAt != nil {
			t.Fatal("stale score represented as current/zero")
		}
	}
	sample(0, 5*time.Millisecond, 200, nil)
	if got := *s.latencyStatuses(c)[0].Targets[0].HeaderLatencyMS; got != 5 {
		t.Fatalf("stale EWMA not restarted %v", got)
	}
}
func TestLatencyRoutingAtomicRoundRobinAndProbeFrequency(t *testing.T) {
	s, c, body := latencyFixture(t)
	model := &c.Models[0]
	var wg sync.WaitGroup
	counts := [2]int{}
	var mu sync.Mutex
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			order := s.latencyTargetOrder(c, model, "chat", body, []int{0, 1})
			mu.Lock()
			counts[order[0]]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if counts != [2]int{50, 50} {
		t.Fatalf("unknown targets not balanced %v", counts)
	}
	// Establish a huge known difference without sleeps. Every tenth selection is
	// still a round-robin probe; neither probe creates any request of its own.
	now := time.Now()
	s.latency.now = func() time.Time { return now }
	for i, d := range []time.Duration{time.Millisecond, time.Second} {
		finish := s.startLatencyAttempt(context.Background(), c, model, "chat", body, i)
		now = now.Add(d)
		finish(&http.Response{StatusCode: 200}, nil)
	}
	counts = [2]int{}
	for i := 0; i < 100; i++ {
		order := s.latencyTargetOrder(c, model, "chat", body, []int{0, 1})
		counts[order[0]]++
	}
	if counts != [2]int{95, 5} {
		t.Fatalf("probe frequency/cursor %v", counts)
	}
}
func TestLatencyRoutingSnapshotAndCredentialResetDropsInflight(t *testing.T) {
	s, c, body := latencyFixture(t)
	model := &c.Models[0]
	finish := s.startLatencyAttempt(context.Background(), c, model, "chat", body, 0)
	c2 := *c
	c2.Models = append([]config.Model(nil), c.Models...)
	s.config.Store(&c2)
	finish(&http.Response{StatusCode: 200}, nil)
	if rows := s.latencyStatuses(&c2); rows[0].Targets[0].Known {
		t.Fatal("old snapshot sample revived")
	}
	if got := s.latencyTargetOrder(c, model, "chat", body, []int{0, 1}); got[0] != 0 {
		t.Fatal("stale snapshot adaptively selected")
	}
	model = &c2.Models[0]
	t.Setenv("LATENCY_TEST_KEY", "first")
	c2.Providers[0].APIKeyEnv = "LATENCY_TEST_KEY"
	c2.Providers[0].APIKey = ""
	finish = s.startLatencyAttempt(context.Background(), &c2, model, "chat", body, 0)
	t.Setenv("LATENCY_TEST_KEY", "rotated")
	finish(&http.Response{StatusCode: 200}, nil)
	if s.latencyStatuses(&c2)[0].Targets[0].Known {
		t.Fatal("rotated credential inherited sample")
	}
	finish = s.startLatencyAttempt(context.Background(), &c2, model, "chat", body, 0)
	finish(&http.Response{StatusCode: 200}, nil)
	finish(&http.Response{StatusCode: 200}, nil)
	if s.latencyStatuses(&c2)[0].Targets[0].Samples != 1 {
		t.Fatal("attempt counted twice")
	}
	c2.Features["latency_routing"] = false
	if len(s.latencyStatuses(&c2)) != 0 {
		t.Fatal("disabled status exposed scores")
	}
}
func TestLatencyRoutingPayloadProfileAndFlagDoNotAddPermission(t *testing.T) {
	s, c, body := latencyFixture(t)
	for _, input := range []struct {
		cap, payload string
		want         bool
	}{
		{"chat", `{"messages":[{"role":"user","content":"ok"}],"stream":false}`, true},
		{"chat", `{"messages":[{"role":"user","content":"ok"}],"stream":true}`, false},
		{"chat", `{"messages":[{"role":"user","content":"ok"}],"tools":[]}`, false},
		{"chat", `{"messages":[{"role":"tool","content":"ok"}]}`, false},
		{"chat", `{"messages":[{"role":"user","content":[{"type":"image_url"}]}]}`, false},
		{"chat", `{"messages":[{"role":"user","content":"ok"}],"future_extension":false}`, false},
		{"embeddings", `{"input":["one","two"]}`, true},
		{"embeddings", `{"input":[null]}`, false},
		{"chat", `{"messages":[{"role":"user","content":null}],"stream":false}`, false},
		{"chat", `{"messages":[{"role":"user","content":"text"}],"stream":null}`, false}, {"embeddings", `{"input":[[1,2]]}`, false},
		{"moderations", `{"input":[{"type":"image_url"}]}`, false}, {"rerank", `{"query":"q","documents":["d"]}`, true},
		{"responses", `{"input":"text"}`, false}, {"messages", `{"messages":[]}`, false},
	} {
		var b map[string]json.RawMessage
		_ = json.Unmarshal([]byte(input.payload), &b)
		if got := latencyRequestEligible(input.cap, b); got != input.want {
			t.Errorf("%s %s eligible=%v", input.cap, input.payload, got)
		}
	}
	c.Features["latency_routing"] = false
	if got := s.latencyTargetOrder(c, &c.Models[0], "chat", body, []int{1, 0}); got[0] != 1 {
		t.Fatal("disabled changed prior strategy")
	}
	c.Features["latency_routing"] = true
	c.Models[0].Capabilities = []string{"chat"}
	calls := 0
	s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) { calls++; return nil, errors.New("unexpected") })
	for _, token := range []string{"invalid", testToken} {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"forbidden","messages":[{"role":"user","content":"test"}]}`))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code == 200 {
			t.Fatal("flag added permission")
		}
	}
	if calls != 0 || len(s.latency.entries) != 0 {
		t.Fatal("unauthorized requests trained/called upstream")
	}
}
func TestLatencyRoutingRealForwardsMeasureFallbackAndExcludeStreams(t *testing.T) {
	s, c, _ := latencyFixture(t)
	calls := []string{}
	s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.URL.Host)
		status := 200
		if r.URL.Host == "one.example" {
			status = 503
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))}, nil
	})
	send := func(stream bool) *httptest.ResponseRecorder {
		payload := `{"model":"public","messages":[{"role":"user","content":"test"}]}`
		if stream {
			payload = `{"model":"public","messages":[{"role":"user","content":"test"}],"stream":true}`
		}
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(payload))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	if w := send(false); w.Code != 200 {
		t.Fatalf("chat %d %s", w.Code, w.Body.String())
	}
	rows := s.latencyStatuses(c)
	if len(calls) != 2 || rows[0].Targets[0].Samples != 1 || rows[0].Targets[1].Samples != 1 {
		t.Fatalf("not each actual send measured: calls%v rows%+v", calls, rows)
	}
	if *rows[0].Targets[0].HeaderLatencyMS < 30000 {
		t.Fatal("fallback failure lacks penalty")
	}
	if w := send(true); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if s.latencyStatuses(c)[0].Targets[0].Samples != 1 || s.latencyStatuses(c)[0].Targets[1].Samples != 1 {
		t.Fatal("stream trained latency")
	}
}

func TestLatencyRoutingPolicyPersistsAndValidatesWholeSnapshotWithPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, databaseURL := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	s.base.Features["admin_model_editor"] = true
	t.Setenv("LATENCY_DATABASE_URL", databaseURL)
	s.base.Storage.DatabaseURLEnv = "LATENCY_DATABASE_URL"
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	model := s.config.Load().Models[0]
	model.Capabilities = []string{"chat"}
	model.Targets = append(append([]config.Target(nil), model.Targets...), config.Target{Provider: model.Targets[0].Provider, Model: "second-model"})
	model.LatencyRouting = &config.LatencyRoutingPolicy{MaxAge: "30s", ProbeEvery: 5}
	csrf := strings.Split(cookie, ".")[1]
	request := func(m config.Model, version int64) *httptest.ResponseRecorder {
		payload, _ := json.Marshal(map[string]any{"version": version, "model": m})
		return adminProviderRequest(s, "PUT", "/api/v1/admin/models/"+m.ID, cookie, csrf, string(payload))
	}
	version := s.version.Load()
	if got := request(model, version); got.Code != 200 {
		t.Fatalf("write %d %s", got.Code, got.Body.String())
	}
	replica := New(s.base, s.log)
	replica.SetStore(db, 0)
	if err := replica.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	p := replica.config.Load().Models[0].LatencyRouting
	if p == nil || p.MaxAge != "30s" || p.ProbeEvery != 5 {
		t.Fatalf("policy lost %+v", p)
	}
	if got := request(model, version); got.Code != 409 {
		t.Fatalf("stale write %d", got.Code)
	}
	bad := model
	bad.LatencyRouting = &config.LatencyRoutingPolicy{MaxAge: "30s", ProbeEvery: 1}
	if got := request(bad, s.version.Load()); got.Code != 422 {
		t.Fatalf("invalid latent policy %d %s", got.Code, got.Body.String())
	}
	got := adminGet(s, "/api/v1/admin/config", cookie)
	if !strings.Contains(got.Body.String(), `"latency_routing":{"max_age":"30s","probe_every":5}`) {
		t.Fatalf("API lacks saved policy %s", got.Body.String())
	}
}

func TestLatencyRoutingManagedRevocationStillPrecedesSelectionWithPostgres(t *testing.T) {
	f := newRotationFixture(t)
	s := f.server
	c := s.config.Load()
	c.Features["latency_routing"] = true
	c.Models[0].Capabilities = []string{"chat"}
	c.Models[0].Targets = append(c.Models[0].Targets, config.Target{Provider: c.Models[0].Targets[0].Provider, Model: "second"})
	c.Models[0].LatencyRouting = &config.LatencyRoutingPolicy{MaxAge: "1m", ProbeEvery: 10}
	key := f.issue(t, "service_account", "platform")
	sends := 0
	s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		sends++
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"choices":[]}`))}, nil
	})
	payload := `{"model":"public","messages":[{"role":"user","content":"test"}]}`
	if got := call(s, "POST", "/v1/chat/completions", key.Secret, payload); got.Code != 200 {
		t.Fatalf("allowed %d %s", got.Code, got.Body.String())
	}
	selections := s.latencyStatuses(c)[0].Selections
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/keys/"+key.Key.ID+"/revoke", f.cookie, f.csrf, ""); got.Code != 204 {
		t.Fatalf("revoke %d", got.Code)
	}
	if got := call(s, "POST", "/v1/chat/completions", key.Secret, payload); got.Code != 401 {
		t.Fatalf("revoked key reused score %d", got.Code)
	}
	if sends != 1 || s.latencyStatuses(c)[0].Selections != selections {
		t.Fatal("cached observations bypassed live authorization")
	}
}

func TestLatencyRoutingStateCapacityPreservesPriorOrderAndNoObservation(t *testing.T) {
	s, c, body := latencyFixture(t)
	for i := 0; i < config.MaxRoutingOwners; i++ {
		s.latency.entries[string(rune(i))] = &latencyOwner{}
	}
	s.latency.snapshot = c
	order := s.latencyTargetOrder(c, &c.Models[0], "chat", body, []int{1, 0})
	if order[0] != 1 || len(s.latency.entries) != config.MaxRoutingOwners {
		t.Fatal("capacity expanded or prior strategy lost")
	}
	finish := s.startLatencyAttempt(context.Background(), c, &c.Models[0], "chat", body, 0)
	finish(&http.Response{StatusCode: 200}, nil)
	if len(s.latency.entries) != config.MaxRoutingOwners {
		t.Fatal("observation bypassed capacity")
	}
}
