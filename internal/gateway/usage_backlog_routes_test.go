package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The usage backlog's refusal is one check where a
// key-authenticated route is admitted (callerFor), so every route that can
// reach a provider is refused before it, not only the ones that call
// beginDurableUsage. Token counting and voice listings record a usage row
// that carries a charge (a provider send); before, they reached the
// provider with the backlog full and added to it.
func TestUsageBacklogRefusesEveryProviderRoute(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/voices" {
			_, _ = io.WriteString(w, `{"voices":[]}`)
			return
		}
		_, _ = io.WriteString(w, `{"input_tokens":19}`)
	}))
	defer upstream.Close()
	count := fixture(t, upstream.URL+"/v1")
	c := count.config.Load()
	c.Features["anthropic_messages"] = true
	c.Providers[0].Protocol, c.Providers[0].APIVersion = "anthropic", "2023-06-01"
	c.Models[0].Capabilities = []string{"messages"}
	voices := speechFixture(t, upstream.URL)
	v := voices.config.Load()
	v.Features["speech_voices"] = true
	v.Providers[0].Protocol = "elevenlabs"
	v.Providers[0].Auth = &config.ProviderAuth{Type: "header", Header: "xi-api-key"}

	for _, s := range []*Server{count, voices} {
		answer := fillUsageBacklog(s)
		defer answer()
	}
	if got := callAs(count, testToken, "POST", "/v1/messages/count_tokens", `{"model":"public","messages":[{"role":"user","content":"x"}]}`); got.Code != 503 || !strings.Contains(got.Body.String(), "storage_unavailable") {
		t.Fatal("token count with the backlog full", got.Code, got.Body.String())
	}
	if got := callAs(voices, testToken, "GET", "/v1/audio/voices", ""); got.Code != 503 || !strings.Contains(got.Body.String(), "storage_unavailable") {
		t.Fatal("voice listing with the backlog full", got.Code, got.Body.String())
	}
	if n := calls.Load(); n != 0 {
		t.Fatal("a provider was called with the backlog full", n)
	}
	// A route that reaches no provider is still served.
	if got := callAs(count, testToken, "GET", "/v1/models", ""); got.Code != 200 {
		t.Fatal("model list with the backlog full", got.Code, got.Body.String())
	}
}

// Each response of an open realtime session is new inference: while the
// usage backlog is full a response.create is refused with an error event,
// the provider never sees it, and the session stays open. Before, only the
// session's upgrade was checked.
func TestRealtimeResponseRefusedWhileUsageBacklogIsFull(t *testing.T) {
	provider := newRTProvider(t)
	s, addr := rtTestServer(t, provider)
	client, upstream, status := rtConnect(t, addr, provider)
	if client == nil {
		t.Fatal("session refused", status)
	}
	upstream.send(map[string]any{"type": "session.created", "session": map[string]any{}})
	client.expect("session.created")
	answer := fillUsageBacklog(s)
	defer answer()
	client.send(map[string]any{"type": "response.create", "event_id": "c1"})
	e := client.expect("error")
	if detail := e["error"].(map[string]any); detail["code"] != "storage_unavailable" || detail["event_id"] != "c1" {
		t.Fatal("refusal", e)
	}
	upstream.quiet(150 * time.Millisecond)
	// The session is still open: other events reach the provider.
	client.send(map[string]any{"type": "input_audio_buffer.append", "audio": "AAAA"})
	upstream.expect("input_audio_buffer.append")
}

// flakyUsageRepo is a usage repository that does not answer the first
// failures writes of the events it is told to fail, then records each
// internal ID once.
type flakyUsageRepo struct {
	mu       sync.Mutex
	failures int
	fail     func(store.UsageEvent) bool
	events   map[string]store.UsageEvent
}

func (f *flakyUsageRepo) write(e store.UsageEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failures > 0 && f.fail(e) {
		f.failures--
		return context.DeadlineExceeded
	}
	if f.events == nil {
		f.events = map[string]store.UsageEvent{}
	}
	f.events[e.RequestID+"/"+e.InternalID] = e
	return nil
}

func (f *flakyUsageRepo) recorded(match func(store.UsageEvent) bool) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, e := range f.events {
		if match(e) {
			n++
		}
	}
	return n
}

func (f *flakyUsageRepo) Record(_ context.Context, e store.UsageEvent) error { return f.write(e) }
func (f *flakyUsageRepo) RecordValuedUsage(_ context.Context, id string, e store.UsageEvent, _ store.UsageValuation) error {
	e.InternalID = id
	return f.write(e)
}
func (f *flakyUsageRepo) BeginDurableUsage(context.Context, string, store.UsageEvent, *store.UsageValuation) error {
	return errNoStorage
}
func (f *flakyUsageRepo) FinalizeDurableUsage(context.Context, string, store.UsageEvent, *store.UsageValuation, bool) error {
	return errNoStorage
}
func (f *flakyUsageRepo) RenewDurableUsage(context.Context, []string) (int64, error) { return 0, nil }
func (f *flakyUsageRepo) ReconcileDurableUsage(context.Context, int) (int64, error)  { return 0, nil }

// A realtime response's usage write that the database does not take in
// time goes to the deferred writer, like every other request's, and is
// written once it answers. Before, it was logged and lost.
func TestRealtimeResponseUsageIsRetriedNotLost(t *testing.T) {
	provider := newRTProvider(t)
	repo := &flakyUsageRepo{failures: 2, fail: func(e store.UsageEvent) bool { return e.Operation == "realtime" && e.Status == 200 }}
	s, addr := rtTestServer(t, provider, func(s *Server) {
		s.usageWriter = repo
		s.config.Load().Features["usage_analytics"] = true
	})
	client, upstream, status := rtConnect(t, addr, provider)
	if client == nil {
		t.Fatal("session refused", status)
	}
	upstream.send(map[string]any{"type": "session.created", "session": map[string]any{}})
	client.expect("session.created")
	client.send(map[string]any{"type": "response.create", "event_id": "c1"})
	upstream.expect("response.create")
	upstream.send(rtCreated("r1"))
	upstream.send(rtDone("r1", "completed", rtUsageBlock(30, 0, 0, 20, 0)))
	client.expect("response.created")
	client.expect("response.done")
	answered := func(e store.UsageEvent) bool {
		return e.Operation == "realtime" && e.Status == 200 && e.InputTokens != nil && *e.InputTokens == 30 && e.OutputTokens != nil && *e.OutputTokens == 20
	}
	waitUntil(t, "the deferred realtime usage write", time.Minute, func() bool { return repo.recorded(answered) == 1 })
	client.conn.Close()
	rtSessionsDone(t, s)
	if err := s.FlushUsageRetries(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := repo.recorded(answered); n != 1 {
		t.Fatal("realtime usage rows", n)
	}
}

// The realtime alert rules see a request once, when its usage is first
// recorded, not once per attempt of the deferred writer. Before, each retry
// matched the rules again.
func TestDeferredUsageWriteReportsTheRequestOnce(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"x","object":"chat.completion","model":"upstream-model","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	repo := &flakyUsageRepo{failures: 3, fail: func(store.UsageEvent) bool { return true }}
	s.usageWriter = repo
	s.config.Load().Features["usage_analytics"] = true
	rule := config.AlertRule{ID: "every", Name: "every", Scope: config.AlertScopeGlobal, Mode: config.AlertModeRealtime, Signal: config.AlertSignalRequests}
	s.alertRules.realtime.Store(&alertRuleSet{requests: []*compiledAlertRule{compileAlertRule(rule.Applied(), nil, time.Time{})}})
	if got := callAs(s, testToken, "POST", "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	waitUntil(t, "the deferred usage write", time.Minute, func() bool { return repo.recorded(func(store.UsageEvent) bool { return true }) == 1 })
	if n := len(s.alertRules.matches); n != 1 {
		t.Fatal("alert matches for one request", n)
	}
	_ = s.FlushUsageRetries(context.Background())
}
