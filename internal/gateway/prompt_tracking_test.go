package gateway

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Without a database: the render token, the headers with the
// flag off, the evaluator paths and the realtime rules of the prompt
// events.

func TestPromptRenderToken(t *testing.T) {
	s := fixture(t, "http://127.0.0.1:9")
	c := s.config.Load()
	now := time.Now()
	// Without a session key no token is issued: a process key would be
	// unknown to the other replicas and after a restart.
	if token, _ := s.mintPromptRender(c, "team-a", "support", 3, "", now); token != "" {
		t.Fatal("a token without a session key")
	}
	t.Setenv("TEST_PROMPT_SESSION_KEY", strings.Repeat("k", 40))
	s.base.Admin.SessionKeyEnv = "TEST_PROMPT_SESSION_KEY"
	token, exp := s.mintPromptRender(c, "team-a", "support", 3, "", now)
	if !strings.HasPrefix(token, promptRenderPrefix) || exp.Sub(now) > time.Hour+time.Second {
		t.Fatal(token, exp)
	}
	claims, reason := s.verifyPromptRender(token, now)
	if reason != "" || claims.Team != "team-a" || claims.Prompt != "support" || claims.Revision != 3 {
		t.Fatal(claims, reason)
	}
	if _, reason := s.verifyPromptRender(token, now.Add(2*time.Hour)); reason != "expired" {
		t.Fatal("past its lifetime", reason)
	}
	body, sig, _ := strings.Cut(strings.TrimPrefix(token, promptRenderPrefix), ".")
	other, _ := s.mintPromptRender(c, "team-b", "support", 3, "", now)
	otherBody, _, _ := strings.Cut(strings.TrimPrefix(other, promptRenderPrefix), ".")
	for name, forged := range map[string]string{"another body": promptRenderPrefix + otherBody + "." + sig, "no prefix": body + "." + sig, "no signature": promptRenderPrefix + body, "too long": token + strings.Repeat("a", maxPromptRenderToken)} {
		if _, reason := s.verifyPromptRender(forged, now); reason == "" {
			t.Fatal(name, "accepted")
		}
	}
	// Two tokens of one render differ (a nonce), and a second server with
	// the same session key verifies them; one with another key does not.
	again, _ := s.mintPromptRender(c, "team-a", "support", 3, "", now)
	if again == token {
		t.Fatal("tokens repeat")
	}
	replica := fixture(t, "http://127.0.0.1:9")
	replica.base.Admin.SessionKeyEnv = "TEST_PROMPT_SESSION_KEY"
	if _, reason := replica.verifyPromptRender(token, now); reason != "" {
		t.Fatal("another replica with the same session key", reason)
	}
	t.Setenv("TEST_PROMPT_OTHER_KEY", strings.Repeat("z", 40))
	replica.base.Admin.SessionKeyEnv = "TEST_PROMPT_OTHER_KEY"
	if _, reason := replica.verifyPromptRender(token, now); reason != "invalid_signature" {
		t.Fatal("a replica with another session key", reason)
	}
}

func TestPromptHeadersWithTheFlagOff(t *testing.T) {
	s := fixture(t, "http://127.0.0.1:9")
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{}`))
	r.Header.Set(promptRenderHeader, "not-a-token")
	w := httptest.NewRecorder()
	if !s.captureHeaderPrompt(w, r, &config.Key{Team: "t"}) || w.Code != 200 {
		t.Fatal("headers read with prompt_tracking off", w.Code)
	}
	if (&usageState{}).promptRecord() != (promptRecord{}) {
		t.Fatal("a record without a prompt")
	}
	u := &usageState{promptID: "sys", promptRevision: 2}
	if p := u.promptRecord(); p.id != "sys" || p.source != config.PromptSourceSystem {
		t.Fatal("system prompt", p)
	}
	u.tracked = &trackedPrompt{id: "app", revision: 4, source: config.PromptSourceRendered}
	if p := u.promptRecord(); p.id != "app" || p.systemID != "sys" || p.systemRev != 2 {
		t.Fatal("a named prompt keeps the system prompt apart", p)
	}
	var e store.UsageEvent
	applyPromptRevision(&e, s.config.Load(), u)
	if e.PromptID != "" {
		t.Fatal("stamped with the flag off")
	}
	c := s.config.Load()
	c.Features["prompt_registry"], c.Features[config.PromptTrackingFlag] = true, true
	applyPromptRevision(&e, c, u)
	if e.PromptID != "app" || e.PromptRevision != 4 || e.PromptSource != config.PromptSourceRendered {
		t.Fatal(e.PromptID, e.PromptRevision, e.PromptSource)
	}
}

func TestPromptEventRules(t *testing.T) {
	s := fixture(t, "http://127.0.0.1:9")
	rule := func(id string, teams []string) *compiledAlertRule {
		r := config.AlertRule{ID: id, Name: id, Scope: config.AlertScopeTeam, TeamID: "acme", Mode: config.AlertModeRealtime, Signal: config.AlertSignalPrompts, Filters: []config.AlertRuleFilter{{Field: "event", Values: []string{config.PromptPublishedEvent}}}}
		return compileAlertRule(r.Applied(), teams, time.Time{})
	}
	set := &alertRuleSet{prompts: []*compiledAlertRule{rule("acme", []string{"acme"}), rule("all", nil)}}
	s.alertRules.realtime.Store(set)
	s.observeAlertPromptEvent(store.PromptEvent{Event: config.PromptPublishedEvent, PromptID: "p", Team: "globex", Revision: 2})
	s.observeAlertPromptEvent(store.PromptEvent{Event: config.PromptCreatedEvent, PromptID: "p", Team: "acme"})
	s.observeAlertPromptEvent(store.PromptEvent{Event: config.PromptPublishedEvent, PromptID: "p", Team: "acme", Revision: 3})
	got := map[string]int{}
	for len(s.alertRules.matches) > 0 {
		m := <-s.alertRules.matches
		got[m.rule.rule.ID]++
	}
	if got["acme"] != 1 || got["all"] != 2 {
		t.Fatal("matches", got)
	}
	text := promptEventText("GW", config.PromptPublishedEvent, "p", map[string]string{"team": "acme", "organization": "o", "revision": "3", "previous_revision": "2", "path": "api", "actor": "bob"})
	if !strings.Contains(text, "published revision 3 (previously revision 2) through api by bob") || !strings.Contains(text, "organization o") {
		t.Fatal(text)
	}
}
