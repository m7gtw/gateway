package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// A key adds selectable guardrails to one request; it never
// removes one, never adds one its team may not select, and the header is
// refused (not ignored) with the flag off.
func TestRequestGuardrailsAddOnlySelectableChecks(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	c := s.config.Load()
	c.Features["guardrails"] = true
	c.Features["request_guardrails"] = true
	off := false
	c.Guardrails = []config.Guardrail{
		{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, DefaultOn: &off, SelectableTeams: []string{"team-a"}},
		{ID: "any", Name: "Any team", Mode: "block", Detectors: []string{"private_key"}, DefaultOn: &off, SelectableTeams: []string{"*"}},
		{ID: "locked", Name: "Not selectable", Mode: "mask", Detectors: []string{"cpf"}, DefaultOn: &off},
		{ID: "other-model", Name: "Other model", Mode: "mask", Detectors: []string{"cpf"}, DefaultOn: &off, SelectableTeams: []string{"*"}, Models: []string{"elsewhere"}},
		{ID: "always", Name: "Always", Mode: "mask", Detectors: []string{"phone"}},
	}
	run := func(team, header string) (*httptest.ResponseRecorder, string, bool) {
		t.Helper()
		var body map[string]json.RawMessage
		_ = json.Unmarshal([]byte(`{"messages":[{"role":"user","content":"mail ana@example.com"}]}`), &body)
		r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
		if header != "" {
			r.Header.Set(requestGuardrailsHeader, header)
		}
		r = r.WithContext(context.WithValue(r.Context(), usageContextKey{}, &usageState{team: team}))
		w := httptest.NewRecorder()
		ok := s.applyGuardrails(w, r, "public", "chat", body)
		encoded, _ := json.Marshal(body)
		return w, string(encoded), ok
	}
	// Without the header the opt-in guardrail does not run.
	if _, body, ok := run("team-a", ""); !ok || !strings.Contains(body, "ana@example.com") {
		t.Fatal("pii ran without being added", body)
	}
	// Added by its team: it runs, next to the always-on one.
	w, body, ok := run("team-a", "pii")
	if !ok || strings.Contains(body, "ana@example.com") || !strings.Contains(w.Header().Get("X-Gateway-Guardrails"), "pii=1") {
		t.Fatal("selected guardrail did not run", body, w.Header())
	}
	// Another team, a non-selectable guardrail, one for another model, an
	// unknown ID and a key without a team are refused before any check.
	for _, tc := range []struct{ team, header string }{
		{"team-b", "pii"}, {"team-a", "locked"}, {"team-a", "other-model"}, {"team-a", "missing"}, {"", "any"},
	} {
		w, body, ok := run(tc.team, tc.header)
		if ok || w.Code != 403 || !strings.Contains(w.Body.String(), "guardrail_not_selectable") || !strings.Contains(body, "ana@example.com") {
			t.Fatal("not refused", tc, w.Code, w.Body.String())
		}
	}
	// "*" admits any team.
	if w, _, ok := run("team-b", " any "); !ok || w.Code != 200 {
		t.Fatal("wildcard refused", w.Code)
	}
	// Malformed headers.
	for _, header := range []string{",", "pii,pii", "PII", "a,b,c,d,e,f,g,h,i"} {
		if w, _, ok := run("team-a", header); ok || w.Code != 400 {
			t.Fatal("malformed header admitted", header, w.Code)
		}
	}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	r.Header.Add(requestGuardrailsHeader, "pii")
	r.Header.Add(requestGuardrailsHeader, "any")
	if _, present, ok := requestedGuardrailIDs(r); !present || ok {
		t.Fatal("repeated header admitted")
	}
	// The flag off refuses the header instead of ignoring it.
	c.Features["request_guardrails"] = false
	if w, _, ok := run("team-a", "pii"); ok || w.Code != 400 || !strings.Contains(w.Body.String(), "request_guardrails_disabled") {
		t.Fatal("flag off ignored the header", w.Code, w.Body.String())
	}
	if added := s.requestAddedGuardrails(r, c, []string{"public"}); added != nil {
		t.Fatal("flag off still adds", added)
	}
}

func TestRequestGuardrailsAddToOutputAndPolicies(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	c := s.config.Load()
	c.Features["guardrails"] = true
	c.Features["request_guardrails"] = true
	c.Features["guardrail_policies"] = true
	off := false
	c.Guardrails = []config.Guardrail{{ID: "out", Name: "Out", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"output"}, DefaultOn: &off, SelectableTeams: []string{"team-a"}}}
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	r = r.WithContext(context.WithValue(r.Context(), usageContextKey{}, &usageState{team: "team-a"}))
	if len(s.outputGuardrails(r, "public")) != 0 {
		t.Fatal("output guardrail without header")
	}
	r.Header.Set(requestGuardrailsHeader, "out")
	if got := s.outputGuardrails(r, "public"); len(got) != 1 || got[0].ID != "out" {
		t.Fatal("added output guardrail missing", got)
	}
}

func TestGuardrailSelectableTeamsValidation(t *testing.T) {
	g := config.Guardrail{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, SelectableTeams: []string{"team-a", "*"}}
	if err := g.Validate(nil); err != nil {
		t.Fatal(err)
	}
	for _, teams := range [][]string{{"bad team"}, {"team-a", "team-a"}, {""}} {
		g.SelectableTeams = teams
		if g.Validate(nil) == nil {
			t.Fatal("accepted", teams)
		}
	}
	g.SelectableTeams = []string{"team-a"}
	if g.SelectableBy("") || g.SelectableBy("team-b") || !g.SelectableBy("team-a") {
		t.Fatal("selectable rule")
	}
	g.Disabled = true
	if g.SelectableBy("team-a") {
		t.Fatal("disabled selectable")
	}
}

func TestPlaygroundRequestOptionsView(t *testing.T) {
	c := &config.Config{Features: map[string]bool{"playground": true, "playground_request_options": true, "guardrails": true, "request_guardrails": true, "usage_tags": true}}
	c.UsageTags.AllowedValues = map[string][]string{"env": {"prod", "dev"}}
	c.Guardrails = []config.Guardrail{
		{ID: "a", Name: "A", SelectableTeams: []string{"team-a"}},
		{ID: "b", Name: "B", SelectableTeams: []string{"*"}},
		{ID: "c", Name: "C"},
	}
	ids := func(view map[string]any) []string {
		out := []string{}
		for _, g := range view["guardrails"].([]map[string]any) {
			out = append(out, g["id"].(string))
		}
		return out
	}
	if got := ids(playgroundRequestOptionsView(c, adminSession{Role: "admin"})); strings.Join(got, ",") != "a,b" {
		t.Fatal("admin", got)
	}
	if got := ids(playgroundRequestOptionsView(c, adminSession{Role: "user", TeamIDs: []string{"team-b"}})); strings.Join(got, ",") != "b" {
		t.Fatal("team-b sees another team's guardrail", got)
	}
	if tags := playgroundRequestOptionsView(c, adminSession{Role: "user"})["tags"].(map[string][]string); len(tags["env"]) != 2 {
		t.Fatal("tags", tags)
	}
	c.Features["playground_request_options"] = false
	if playgroundRequestOptionsView(c, adminSession{Role: "admin"}) != nil {
		t.Fatal("view with flag off")
	}
}

// Regressions: added guardrails run after the configured ones, and a
// semantic fallback carries the header so the destination admits it again.
func TestRequestGuardrailsRunLastAndFollowFallbacks(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	c := s.config.Load()
	c.Features["guardrails"] = true
	c.Features["request_guardrails"] = true
	off := false
	c.Guardrails = []config.Guardrail{
		{ID: "added", Name: "Added", Mode: "mask", Detectors: []string{"email"}, DefaultOn: &off, SelectableTeams: []string{"*"}},
		{ID: "configured", Name: "Configured", Mode: "block", Detectors: []string{"email"}},
	}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	r.Header.Set(requestGuardrailsHeader, "added")
	r = r.WithContext(context.WithValue(r.Context(), usageContextKey{}, &usageState{team: "team-a"}))
	order := s.guardrailOrder(r, c, []string{"public"})
	if order[0].ID != "configured" || order[1].ID != "added" {
		t.Fatal("order", order)
	}
	var body map[string]json.RawMessage
	_ = json.Unmarshal([]byte(`{"messages":[{"role":"user","content":"mail ana@example.com"}]}`), &body)
	w := httptest.NewRecorder()
	// The configured block sees the text before the added mask could hide it.
	if s.applyGuardrails(w, r, "public", "chat", body) || w.Code != 400 {
		t.Fatal("added mask pre-empted a configured block", w.Code)
	}
	found := false
	for _, h := range fallbackClientHeaders {
		found = found || h == requestGuardrailsHeader
	}
	if !found {
		t.Fatal("fallbacks drop the added guardrails")
	}
}
