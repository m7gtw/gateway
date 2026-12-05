package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Prompt variants in the Playground and a
// request reopened with its template and variables, on
// PostgreSQL with the two-organization lab: any readable revision renders
// for the session, published or not; a request's variables come back from
// its captured content, audited; nothing of another organization is
// rendered or read, and the flag off answers 404.
func TestPlaygroundPromptVariantsPostgres(t *testing.T) {
	t.Run("evaluation captures", func(t *testing.T) { runPlaygroundPromptVariants(t, false) })
	t.Run("content store", func(t *testing.T) { runPlaygroundPromptVariants(t, true) })
}

func runPlaygroundPromptVariants(t *testing.T, contentStore bool) {
	l := &evaluatorLab{tracingLab: newTracingLab(t, false, false)}
	t.Setenv("TEST_VARIANTS_CONTENT_KEY", strings.Repeat("5c", 32))
	editLiveConfig(l.s, func(c *config.Config) {
		// The content store, which the evaluation capture
		// policies fold into, or the evaluation captures of before.
		if contentStore {
			c.Storage.ContentEncryptionKeyEnv = "TEST_VARIANTS_CONTENT_KEY"
		}
		c.Features["content_capture"] = contentStore
		c.Features["content_capture_evaluation"] = contentStore
		for _, f := range []string{"prompt_registry", "prompt_management", "prompt_api", "prompt_api_render", "prompt_scoped_read", "playground", "playground_prompts", config.PromptTrackingFlag} {
			c.Features[f] = true
		}
		for i := range c.Keys {
			c.Keys[i].Scopes = append(c.Keys[i].Scopes, "prompts:read", "prompts:render")
		}
	})
	if contentStore {
		for _, team := range []string{l.acmeTeam, l.globTeam} {
			if got := l.asAdmin("PUT", "/api/v1/admin/content-capture/policies/"+team, `{"capture":"both","purposes":["audit","evaluation"]}`); got.Code != 200 {
				t.Fatal("content policy", got.Code, got.Body.String())
			}
		}
	}
	r := &resultsLab{l.tenantLab}
	v := r.savePrompt("support", l.acmeTeam, "Question: {{question}}", 0)
	v = r.publishPrompt("support", v, 1)
	// Revision 2 is a draft, never published: the Playground still
	// renders it.
	r.savePrompt("support", l.acmeTeam, "Q: {{question}}", v)
	gv := r.savePrompt("gsupport", l.globTeam, "Globex: {{question}}", 0)
	r.publishPrompt("gsupport", gv, 1)

	vars := `{"variables":{"question":"Where is my order?","context":"Orders ship in 2 days."}}`
	renderPath := func(id, rev string) string { return "/api/v1/admin/prompts/" + id + "/versions/" + rev + "/render" }
	// The flag off: 404, for the render and for the variables.
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", renderPath("support", "2"), vars); got.Code != 404 {
		t.Fatal("render with the flag off", got.Code, got.Body.String())
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[playgroundVariantsFlag] = true })

	rendered := func(cookie, csrf, id, rev string) (int, string) {
		t.Helper()
		got := l.do(cookie, csrf, "POST", renderPath(id, rev), vars)
		var out struct {
			Team     string `json:"team"`
			Revision int    `json:"revision"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(got.Body.Bytes(), &out)
		text := ""
		for _, m := range out.Messages {
			text += m.Content + "|"
		}
		return got.Code, text
	}
	for rev, want := range map[string]string{"1": "Question: Where is my order?", "2": "Q: Where is my order?"} {
		for name, s := range map[string][2]string{"admin": {l.admin, l.csrf}, "acme team admin": {l.acmeUser, l.acmeUserCSRF}} {
			code, text := rendered(s[0], s[1], "support", rev)
			if code != 200 || !strings.Contains(text, want) || !strings.Contains(text, "Orders ship in 2 days.") {
				t.Fatalf("%s renders revision %s: %d %q", name, rev, code, text)
			}
		}
	}
	// Globex's team administrator renders neither revision of Acme's
	// prompt, and Acme's renders none of Globex's.
	for _, rev := range []string{"1", "2"} {
		if code, text := rendered(l.globexUser, l.globexUserCSRF, "support", rev); code != 404 || text != "" {
			t.Fatal("Globex renders Acme's revision", rev, code, text)
		}
	}
	if code, _ := rendered(l.acmeUser, l.acmeUserCSRF, "gsupport", "1"); code != 404 {
		t.Fatal("Acme renders Globex's prompt", code)
	}
	// A revision that does not exist, a bad revision, an unknown field
	// and a missing CSRF token.
	if code, _ := rendered(l.admin, l.csrf, "support", "3"); code != 404 {
		t.Fatal("revision 3", code)
	}
	if code, _ := rendered(l.admin, l.csrf, "support", "01"); code != 400 {
		t.Fatal("revision 01", code)
	}
	if got := l.do(l.admin, l.csrf, "POST", renderPath("support", "1"), `{"variables":{},"model":"x"}`); got.Code != 400 {
		t.Fatal("unknown field", got.Code)
	}
	if got := l.do(l.admin, "", "POST", renderPath("support", "1"), vars); got.Code != 403 {
		t.Fatal("no CSRF", got.Code)
	}

	// A request rendered from revision 1 reopens with its
	// variables.
	token, messages := r.render(testToken, "support", map[string]string{"question": "Where is my order?", "context": "Orders ship in 2 days."})
	send := func(token, requestID string, msgs []map[string]string, headers map[string]string, team string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"model": "public", "messages": msgs})
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(string(raw)))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Request-Id", requestID)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatal(requestID, w.Code, w.Body.String())
		}
		l.waitFor("the capture of "+requestID, func() bool {
			_, err := l.db.GetCapture(t.Context(), team, requestID, false, []string{team})
			return err == nil
		})
		l.waitFor("the usage row of "+requestID, func() bool {
			return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id=$1`, requestID) == 1
		})
	}
	send(testToken, "pg-follows", messages, map[string]string{promptRenderHeader: token}, l.acmeTeam)
	send(testToken, "pg-edited", []map[string]string{{"role": "user", "content": "Something else"}}, map[string]string{promptIDHeader: "support", promptRevisionHeader: "1"}, l.acmeTeam)
	send(testToken, "pg-plain", []map[string]string{{"role": "user", "content": "hi"}}, nil, l.acmeTeam)
	// Globex's claim about Acme's prompt stays Globex's.
	send(globexToken, "pg-g-claim", messages, map[string]string{promptIDHeader: "support", promptRevisionHeader: "1"}, l.globTeam)

	type varsAnswer struct {
		Revision  int               `json:"revision"`
		Source    string            `json:"source"`
		Team      string            `json:"team"`
		Variables map[string]string `json:"variables"`
		Missing   string            `json:"missing"`
	}
	read := func(cookie, id, requestID string) (varsAnswer, int) {
		t.Helper()
		got := adminGet(l.s, "/api/v1/admin/prompts/"+id+"/requests/"+requestID+"/variables", cookie)
		var a varsAnswer
		_ = json.Unmarshal(got.Body.Bytes(), &a)
		return a, got.Code
	}
	audits := func() int {
		return l.count(`SELECT count(*) FROM gateway_control_audit WHERE action='content_capture.read' AND target_id LIKE '%request:pg-follows %'`)
	}
	before := audits()
	for name, cookie := range map[string]string{"admin": l.admin, "acme team admin": l.acmeUser, "acme organization admin": l.orgAdmin} {
		a, code := read(cookie, "support", "pg-follows")
		if code != 200 || a.Revision != 1 || a.Source != "rendered" || a.Team != l.acmeTeam || a.Variables["question"] != "Where is my order?" || a.Variables["context"] != "Orders ship in 2 days." || a.Missing != "" {
			t.Fatalf("%s reads the request's variables: %d %+v", name, code, a)
		}
	}
	if n := audits() - before; n != 3 {
		t.Fatal("audited reads", n)
	}
	if contentStore {
		if n := l.count(`SELECT count(*) FROM gateway_content_captures WHERE request_id='pg-follows'`); n != 1 {
			t.Fatal("the content store holds the request", n)
		}
	}
	// A request that does not follow the template, or names no prompt.
	if a, code := read(l.admin, "support", "pg-edited"); code != 200 || len(a.Variables) != 0 || !strings.Contains(a.Missing, "template") {
		t.Fatalf("the edited request: %d %+v", code, a)
	}
	if _, code := read(l.admin, "support", "pg-plain"); code != 404 {
		t.Fatal("a request without the prompt", code)
	}
	// Globex reads nothing of Acme's request; Acme reads nothing of
	// Globex's claim, and its claim does not reopen Acme's prompt.
	before = audits()
	if a, code := read(l.globexUser, "support", "pg-follows"); code != 404 || len(a.Variables) != 0 {
		t.Fatal("Globex reads Acme's request", code, a)
	}
	if audits() != before {
		t.Fatal("a refused read was audited")
	}
	if _, code := read(l.acmeUser, "support", "pg-g-claim"); code != 404 {
		t.Fatal("Acme reads Globex's request", code)
	}
	if _, code := read(l.globexUser, "support", "pg-g-claim"); code != 404 {
		t.Fatal("Globex's claim reopens Acme's prompt", code)
	}
	// Without prompt_tracking, 404.
	editLiveConfig(l.s, func(c *config.Config) { c.Features[config.PromptTrackingFlag] = false })
	if _, code := read(l.admin, "support", "pg-follows"); code != 404 {
		t.Fatal("prompt_tracking off", code)
	}
}
