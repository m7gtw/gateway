package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestOperationalAlertEventsPostgres(t *testing.T) {
	receiver := &alertReceiver{}
	hook := httptest.NewServer(receiver)
	defer hook.Close()
	s, _, _ := ownershipFixture(t, "http://localhost:12345/v1")
	t.Setenv("TEST_EVENT_HOOK", hook.URL+"/events")
	ch := config.AlertChannel{ID: "ops", Name: "Ops", Kind: "webhook", URLEnv: "TEST_EVENT_HOOK", Events: []string{"guardrail_blocked", "mcp_health_failed"}}
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
		c.Alerting = config.AlertingConfig{AllowLoopbackHTTP: true, Channels: []config.AlertChannel{ch}}
		c.Features["alert_channels"] = true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s.runAlertDispatch(ctx) // pins the cursor
	time.Sleep(5 * time.Millisecond)
	for i := 0; i < 3; i++ { // a burst in one bucket becomes one event
		if err := s.store.RecordAlertEvent(ctx, "guardrail_blocked", "secrets", map[string]string{"model": "public"}, "guardrail_blocked:secrets:bucket"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.store.RecordAlertEvent(ctx, "mcp_health_failed", "internal", map[string]string{"error_class": "timeout"}, "mcp:internal:bucket"); err != nil {
		t.Fatal(err)
	}
	if err := s.store.RecordAlertEvent(ctx, "quota_budget_threshold_unrelated", "x", map[string]string{}, ""); err != nil {
		t.Fatal(err)
	}
	s.runAlertDispatch(ctx)
	if receiver.count() != 2 {
		t.Fatal("deliveries", receiver.count())
	}
	bodies := string(receiver.bodies[0]) + string(receiver.bodies[1])
	for _, want := range []string{`"event":"guardrail_blocked"`, `"event":"mcp_health_failed"`, "guardrail secrets blocked a request (model public)", "MCP server internal failed its health check (timeout)", `"operational_event"`} {
		if !strings.Contains(bodies, want) {
			t.Fatal("missing", want, bodies)
		}
	}
	var p struct {
		Alert any `json:"alert"`
	}
	if json.Unmarshal(receiver.bodies[0], &p) != nil || p.Alert != nil {
		t.Fatal("operational event must not carry a quota alert")
	}
	// The hook only records when a channel subscribes to the event.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Alerting.Channels[0].Events = []string{"mcp_health_failed"} })
	s.recordAlertEvent(s.config.Load(), "guardrail_blocked", "pii", map[string]string{}, time.Minute)
	time.Sleep(200 * time.Millisecond)
	s.runAlertDispatch(ctx)
	if receiver.count() != 2 {
		t.Fatal("unsubscribed event recorded or delivered", receiver.count())
	}
	// Subscribed: the asynchronous hook records once per bucket.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Alerting.Channels[0].Events = []string{"guardrail_blocked"} })
	s.recordAlertEvent(s.config.Load(), "guardrail_blocked", "pii", map[string]string{"model": "public"}, time.Minute)
	s.recordAlertEvent(s.config.Load(), "guardrail_blocked", "pii", map[string]string{"model": "public"}, time.Minute)
	deadline := time.Now().Add(3 * time.Second)
	for receiver.count() < 3 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		s.runAlertDispatch(ctx)
	}
	if receiver.count() != 3 {
		t.Fatal("hook did not deliver exactly once", receiver.count())
	}
}

func TestKeyLifecycleAlertEventsPostgres(t *testing.T) {
	receiver := &alertReceiver{}
	hook := httptest.NewServer(receiver)
	defer hook.Close()
	s, _, admin := ownershipFixture(t, "http://localhost:12345/v1")
	csrf := strings.Split(admin, ".")[1]
	t.Setenv("TEST_KEY_HOOK", hook.URL+"/keys")
	ch := config.AlertChannel{ID: "keys", Name: "Keys", Kind: "webhook", URLEnv: "TEST_KEY_HOOK", Events: []string{"key_created", "key_revoked", "key_deleted"}}
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Alerting = config.AlertingConfig{AllowLoopbackHTTP: true, Channels: []config.AlertChannel{ch}}
		c.Features["alert_channels"], c.Features["key_deletion"] = true, true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s.runAlertDispatch(ctx)
	time.Sleep(5 * time.Millisecond)
	var team struct{ ID string }
	created := adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Event team"}`)
	if json.Unmarshal(created.Body.Bytes(), &team) != nil {
		t.Fatal(created.Body.String())
	}
	var key struct {
		Key    struct{ ID string } `json:"key"`
		Secret string              `json:"secret"`
	}
	k := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, `{"alias":"evt-key","kind":"virtual","principal":"evt","team":"`+team.ID+`","allowed_models":["public"],"scopes":["route:models"]}`)
	if k.Code != 201 || json.Unmarshal(k.Body.Bytes(), &key) != nil {
		t.Fatal(k.Code, k.Body.String())
	}
	if got := adminProviderRequest(s, "POST", "/api/admin/keys/"+key.Key.ID+"/revoke", admin, csrf, ""); got.Code != 204 {
		t.Fatal(got.Code)
	}
	if got := adminProviderRequest(s, "DELETE", "/api/admin/keys/"+key.Key.ID, admin, csrf, ""); got.Code != 204 {
		t.Fatal(got.Code)
	}
	deadline := time.Now().Add(3 * time.Second)
	for receiver.count() < 3 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		s.runAlertDispatch(ctx)
	}
	receiver.mu.Lock()
	defer receiver.mu.Unlock()
	all := ""
	for _, b := range receiver.bodies {
		all += string(b)
	}
	if len(receiver.bodies) != 3 || !strings.Contains(all, "evt-key") || !strings.Contains(all, "was revoked by") || !strings.Contains(all, "was deleted by") {
		t.Fatal("lifecycle events", len(receiver.bodies), all)
	}
	if strings.Contains(all, key.Secret) {
		t.Fatal("key secret leaked into an alert")
	}
}
