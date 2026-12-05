package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
)

// improveUpstream answers the Improve helper's calls with the queued
// content and anything else with "ok".
type improveUpstream struct {
	mu      sync.Mutex
	content string
	bodies  []string
}

func (u *improveUpstream) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		content := "ok"
		if strings.Contains(string(raw), "You improve prompt templates") {
			u.mu.Lock()
			content = u.content
			u.bodies = append(u.bodies, string(raw))
			u.mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "c1", "object": "chat.completion", "model": "upstream-model", "choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": content}, "finish_reason": "stop"}}, "usage": map[string]int{"prompt_tokens": 40, "completion_tokens": 20, "total_tokens": 60}})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// Improve, on PostgreSQL with the
// two-organization lab: the alias is the team's own choice (no default),
// set only by a team's administrator; the suggestion keeps the prompt's
// variables and roles, is never saved by itself, and its call is a helper
// call of the prompt's team, priced like the others; nothing of another
// organization is improved or read.
func TestPromptImprovePostgres(t *testing.T) {
	up := &improveUpstream{}
	l := newResultsLabWith(t, false, up.serve(t))
	editLiveConfig(l.s, func(c *config.Config) {
		// evaluation_tracing records the origin links: the helper kind and
		// the parent request.
		for _, f := range []string{"prompt_registry", "prompt_management", "prompt_scoped_read", "prompt_scoped_write", "usage_valuation", "manual_price_catalog", evaltypes.EvaluationTracingFlag} {
			c.Features[f] = true
		}
		c.PriceBook = []config.ManualPrice{{ProviderID: "a", ModelID: "upstream-model", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
	})
	v := l.savePrompt("support", l.acmeTeam, "Question: {{question}}", 0)
	l.publishPrompt("support", v, 1)
	gv := l.savePrompt("gsupport", l.globTeam, "Globex: {{question}}", 0)
	l.publishPrompt("gsupport", gv, 1)
	improve := func(cookie, csrf, id string) *httptest.ResponseRecorder {
		return l.do(cookie, csrf, "POST", "/api/v1/admin/prompts/"+id+"/versions/1/improve", `{"note":"Be more specific."}`)
	}
	setModel := func(cookie, csrf, team, model string) int {
		return l.do(cookie, csrf, "PUT", "/api/v1/admin/prompt-improve/"+team, `{"model":"`+model+`"}`).Code
	}
	// The flag off: 404.
	if got := improve(l.admin, l.csrf, "support"); got.Code != 404 {
		t.Fatal("improve with the flag off", got.Code, got.Body.String())
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[promptImproveFlag] = true })
	// No default: a team without a choice has no Improve.
	if got := improve(l.admin, l.csrf, "support"); got.Code != 409 || !strings.Contains(got.Body.String(), "improve_not_configured") {
		t.Fatal("improve without a choice", got.Code, got.Body.String())
	}
	// Acme's administrator chooses Acme's alias, never Globex's; an alias
	// that is not an enabled chat alias is refused.
	if code := setModel(l.acmeUser, l.acmeUserCSRF, l.globTeam, "public"); code != 403 {
		t.Fatal("Acme chooses Globex's alias", code)
	}
	if code := setModel(l.acmeUser, l.acmeUserCSRF, l.acmeTeam, "nope"); code != 400 {
		t.Fatal("an unknown alias", code, l.do(l.acmeUser, l.acmeUserCSRF, "PUT", "/api/v1/admin/prompt-improve/"+l.acmeTeam, `{"model":"nope"}`).Body.String())
	}
	if code := setModel(l.acmeUser, l.acmeUserCSRF, l.acmeTeam, "public"); code != 200 {
		t.Fatal("Acme chooses its alias", code)
	}
	if n := l.count(`SELECT count(*) FROM gateway_identity_audit WHERE action='prompt_improve.set' AND target_id=$1`, "team:"+l.acmeTeam+" model:public"); n != 1 {
		t.Fatal("the choice was not audited", n)
	}
	settings := func(cookie string) []map[string]any {
		t.Helper()
		got := adminGet(l.s, "/api/v1/admin/prompt-improve", cookie)
		if got.Code != 200 {
			t.Fatal("settings", got.Code, got.Body.String())
		}
		var out struct{ Items []map[string]any }
		_ = json.Unmarshal(got.Body.Bytes(), &out)
		return out.Items
	}
	if items := settings(l.acmeUser); len(items) != 1 || items[0]["team"] != l.acmeTeam || items[0]["model"] != "public" {
		t.Fatal("Acme reads its choice", items)
	}
	if items := settings(l.globexUser); len(items) != 0 {
		t.Fatal("Globex reads Acme's choice", items)
	}

	// A suggestion that keeps the variables and roles.
	revisionsBefore := l.count(`SELECT count(*) FROM gateway_prompt_revisions WHERE prompt_id='support'`)
	up.mu.Lock()
	up.content = "```json\n" + `{"messages":[{"role":"system","content":"Answer only from this context, and say so when it does not hold the answer: {{context}}"},{"role":"user","content":"The customer asks: {{question}}"}],"rationale":"Grounding is explicit."}` + "\n```"
	up.mu.Unlock()
	// Without the delegated right to write the prompt, a member improves
	// nothing: the suggestion is billed to the team.
	if got := improve(l.acmeUser, l.acmeUserCSRF, "support"); got.Code != 403 || !strings.Contains(got.Body.String(), "prompt_action_forbidden") {
		t.Fatal("improve without a write delegation", got.Code, got.Body.String())
	}
	// (The delegated right itself is store.PromptWriteAccess, the one the
	// save uses; a global administrator improves any prompt.)
	got := improve(l.admin, l.csrf, "support")
	if got.Code != 200 {
		t.Fatal("improve", got.Code, got.Body.String())
	}
	var s struct {
		Team      string                 `json:"team"`
		Revision  int                    `json:"revision"`
		Model     string                 `json:"model"`
		RequestID string                 `json:"request_id"`
		Messages  []config.PromptMessage `json:"messages"`
		Rationale string                 `json:"rationale"`
	}
	_ = json.Unmarshal(got.Body.Bytes(), &s)
	if s.Team != l.acmeTeam || s.Revision != 1 || s.Model != "public" || len(s.Messages) != 2 || !strings.Contains(s.Messages[1].Content, "{{question}}") || s.Rationale != "Grounding is explicit." {
		t.Fatalf("the suggestion %+v", s)
	}
	// The helper read the revision's template and the note.
	up.mu.Lock()
	sent := strings.Join(up.bodies, "\n")
	up.mu.Unlock()
	if !strings.Contains(sent, "Question: {{question}}") || !strings.Contains(sent, "Be more specific.") {
		t.Fatal("the helper call did not carry the revision", sent)
	}
	// Nothing was saved or published by the suggestion.
	if n := l.count(`SELECT count(*) FROM gateway_prompt_revisions WHERE prompt_id='support'`); n != revisionsBefore {
		t.Fatal("a suggestion made a revision", revisionsBefore, n)
	}
	// The call is a helper call of Acme's team, recorded and priced.
	defer func() {
		if t.Failed() {
			r, _ := l.sql.Query(t.Context(), `SELECT request_id,coalesce(origin,''),coalesce(helper_kind,''),coalesce(team,''),coalesce(parent_request_id,''),status FROM gateway_usage_events ORDER BY occurred_at DESC LIMIT 5`)
			for r.Next() {
				var a, b, c, d, e string
				var st int
				_ = r.Scan(&a, &b, &c, &d, &e, &st)
				t.Log(a, b, c, d, e, st, s.RequestID)
			}
			r.Close()
		}
	}()
	l.waitFor("the Improve call's usage row", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id=$1 AND origin='helper' AND helper_kind='prompt_improve' AND team=$2 AND parent_request_id IS NOT NULL`, s.RequestID, l.acmeTeam) == 1
	})
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id=$1 AND input_tokens=40 AND output_tokens=20`, s.RequestID); n != 1 {
		t.Fatal("the helper call's tokens", n)
	}
	l.waitFor("the Improve call's known cost", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.request_id=$1 AND v.state='known'`, s.RequestID) == 1
	})

	// Globex improves nothing of Acme's, even with its own alias chosen.
	if code := setModel(l.globexUser, l.globexUserCSRF, l.globTeam, "public"); code != 200 {
		t.Fatal("Globex chooses its alias", code)
	}
	if got := improve(l.globexUser, l.globexUserCSRF, "support"); got.Code != 404 {
		t.Fatal("Globex improves Acme's prompt", got.Code, got.Body.String())
	}
	if got := improve(l.acmeUser, l.acmeUserCSRF, "gsupport"); got.Code != 404 {
		t.Fatal("Acme improves Globex's prompt", got.Code)
	}

	// A suggestion that drops a variable, adds one or changes the roles is
	// refused, not shown.
	for name, content := range map[string]string{
		"drops a variable": `{"messages":[{"role":"system","content":"Answer."},{"role":"user","content":"{{question}}"}]}`,
		"adds a variable":  `{"messages":[{"role":"system","content":"{{context}} {{tone}}"},{"role":"user","content":"{{question}}"}]}`,
		"changes roles":    `{"messages":[{"role":"user","content":"{{context}}"},{"role":"user","content":"{{question}}"}]}`,
		"not JSON":         "I cannot help with that.",
	} {
		up.mu.Lock()
		up.content = content
		up.mu.Unlock()
		if got := improve(l.admin, l.csrf, "support"); got.Code != 422 {
			t.Fatal(name, got.Code, got.Body.String())
		}
	}
	// Removing the choice removes Improve.
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "DELETE", "/api/v1/admin/prompt-improve/"+l.acmeTeam, ""); got.Code != 204 {
		t.Fatal("delete", got.Code, got.Body.String())
	}
	if got := improve(l.admin, l.csrf, "support"); got.Code != 409 {
		t.Fatal("improve after the choice was removed", got.Code)
	}
	// Removing nothing is not a removal: 404, and no audit row.
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "DELETE", "/api/v1/admin/prompt-improve/"+l.acmeTeam, ""); got.Code != 404 {
		t.Fatal("delete again", got.Code)
	}
	if n := l.count(`SELECT count(*) FROM gateway_identity_audit WHERE action='prompt_improve.delete' AND target_id=$1`, "team:"+l.acmeTeam+" model:"); n != 1 {
		t.Fatal("removals audited", n)
	}
}
