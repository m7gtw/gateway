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
)

// TestRequestCeilingsAdminPostgres: ceilings set through the admin
// API apply to the next request on this replica; the organization's own
// ceiling is the global admin's; an organization admin sets its teams' and
// keys' ceilings and sees nothing of another organization; versions guard
// every write, and removing a stored ceiling returns to the YAML.
func TestRequestCeilingsAdminPostgres(t *testing.T) {
	var mu sync.Mutex
	var last map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		_ = json.Unmarshal(raw, &last)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	t.Cleanup(upstream.Close)
	l := newOrgAdminLabWith(t, upstream.URL)
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features[config.RequestCeilingsFlag] = true
		c.Keys[0].Team = l.acmeTeam
		c.RequestCeilings = []config.RequestCeiling{{Key: "test", MaxOutputTokens: 4000}}
	})
	sent := func() map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return last
	}
	chatCall := func() {
		t.Helper()
		if got := call(l.s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_tokens":9000,"reasoning_effort":"high"}`); got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
	}
	orgPath := "/api/admin/organizations/" + l.acme + "/request-ceiling"
	teamPath := "/api/admin/teams/" + l.acmeTeam + "/request-ceiling"
	// The YAML key ceiling alone.
	chatCall()
	if got := sent(); got["max_tokens"] != 4000.0 || got["reasoning_effort"] != "high" {
		t.Fatalf("yaml ceiling %v", got)
	}
	if got := l.asAdmin("PUT", orgPath, `{"version":0,"max_output_tokens":500}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"source":"stored"`) {
		t.Fatal("organization ceiling", got.Code, got.Body.String())
	}
	if got := l.asAdmin("PUT", orgPath, `{"version":0,"max_output_tokens":400}`); got.Code != 409 {
		t.Fatal("stale version", got.Code)
	}
	if got := l.asAdmin("PUT", orgPath, `{"version":1,"reasoning_effort":"extreme"}`); got.Code != 400 {
		t.Fatal("invalid effort", got.Code)
	}
	chatCall()
	if got := sent(); got["max_tokens"] != 500.0 {
		t.Fatalf("the organization's tighter ceiling wins: %v", got)
	}

	_, secret := l.user(`{"name":"Acme admin","role":"org_admin","organization_id":"` + l.acme + `"}`)
	cookie, csrf := l.login(secret)
	// Its own organization: read, never written.
	if got := l.do(cookie, csrf, "GET", orgPath, ""); got.Code != 200 || !strings.Contains(got.Body.String(), `"max_output_tokens":500`) {
		t.Fatal("own organization read", got.Code, got.Body.String())
	}
	if got := l.do(cookie, csrf, "PUT", orgPath, `{"version":1,"max_output_tokens":90000}`); got.Code != 403 {
		t.Fatal("an organization admin loosened its organization", got.Code, got.Body.String())
	}
	// Another organization and its team do not exist for it.
	if got := l.do(cookie, csrf, "GET", "/api/admin/organizations/"+l.globex+"/request-ceiling", ""); got.Code != 404 {
		t.Fatal("other organization", got.Code, got.Body.String())
	}
	if got := l.do(cookie, csrf, "PUT", "/api/admin/teams/"+l.globTeam+"/request-ceiling", `{"version":0,"reasoning_effort":"low"}`); got.Code != 404 {
		t.Fatal("other organization's team", got.Code, got.Body.String())
	}
	if got := l.do(cookie, csrf, "PUT", teamPath, `{"version":0,"reasoning_effort":"low","max_output_tokens":800}`); got.Code != 200 {
		t.Fatal("own team", got.Code, got.Body.String())
	}
	var view ceilingView
	got := l.do(cookie, csrf, "GET", "/api/admin/keys/test/request-ceiling", "")
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &view) != nil || view.Source != "yaml" || view.Effective == nil || view.Effective.MaxOutputTokens != 500 || view.Effective.ReasoningEffort != "low" || len(view.Effective.Levels) != 3 {
		t.Fatal("effective key view", got.Code, got.Body.String())
	}
	chatCall()
	if got := sent(); got["max_tokens"] != 500.0 || got["reasoning_effort"] != "low" {
		t.Fatalf("team effort and organization limit: %v", got)
	}
	// An end user of the team.
	endUserPath := "/api/admin/teams/" + l.acmeTeam + "/end-users/alice/request-ceiling"
	if got := l.do(cookie, csrf, "PUT", endUserPath, `{"version":0,"max_output_tokens":50}`); got.Code != 200 {
		t.Fatal("end user", got.Code, got.Body.String())
	}
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}],"user":"alice"}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	editLiveConfig(l.s, func(c *config.Config) { c.Features["end_user_tracking"] = true })
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	if w.Code != 200 || sent()["max_completion_tokens"] != 50.0 {
		t.Fatalf("end user ceiling %d %v", w.Code, sent())
	}
	// Removing the stored team ceiling: the YAML and the organization stay.
	if got := l.do(cookie, csrf, "DELETE", teamPath+"?version=2", ""); got.Code != 409 {
		t.Fatal("delete with a stale version", got.Code)
	}
	if got := l.do(cookie, csrf, "DELETE", teamPath+"?version=1", ""); got.Code != 200 || !strings.Contains(got.Body.String(), `"source":"none"`) {
		t.Fatal("delete", got.Code, got.Body.String())
	}
	chatCall()
	if got := sent(); got["max_tokens"] != 500.0 || got["reasoning_effort"] != "high" {
		t.Fatalf("after the team ceiling was removed: %v", got)
	}
	// Flag off: the routes answer 404 and nothing is capped.
	editLiveConfig(l.s, func(c *config.Config) { c.Features[config.RequestCeilingsFlag] = false })
	if got := l.asAdmin("GET", orgPath, ""); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
}
