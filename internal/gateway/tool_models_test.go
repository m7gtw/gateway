package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
)

// toolModelUpstream records every body it gets and answers in the
// dialect of the path: a Message for /messages, a Response otherwise.
type toolModelUpstream struct {
	srv   *httptest.Server
	calls atomic.Int64
	mu    sync.Mutex
	last  []byte
}

func newToolModelUpstream(t *testing.T) *toolModelUpstream {
	u := &toolModelUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.calls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.last = raw
		u.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/messages") {
			_, _ = w.Write([]byte(`{"type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"output_tokens":1}}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"resp_1","object":"response","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`))
	}))
	t.Cleanup(u.srv.Close)
	return u
}

// sentTool is tools[i] of the last body the provider got.
func (u *toolModelUpstream) sentTool(t *testing.T, i int) map[string]any {
	t.Helper()
	u.mu.Lock()
	defer u.mu.Unlock()
	var body struct {
		Tools []map[string]any `json:"tools"`
	}
	if err := json.Unmarshal(u.last, &body); err != nil || len(body.Tools) <= i {
		t.Fatalf("provider body: %s", u.last)
	}
	return body.Tools[i]
}

func (u *toolModelUpstream) lastBody() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return string(u.last)
}

// toolModelFixture: "public" is a cheap Messages alias at provider a,
// "opus" an expensive one at a and b, "opus-legacy" an alias of it,
// "elsewhere" a Messages model only at b, "painter" an image model at a.
func toolModelFixture(t *testing.T) (*Server, *toolModelUpstream) {
	t.Helper()
	u := newToolModelUpstream(t)
	s := fixture(t, u.srv.URL+"/v1", u.srv.URL+"/v1")
	c := s.config.Load()
	c.Features["anthropic_messages"], c.Features["openai_responses"], c.Features["model_aliases"] = true, true, true
	for i := range c.Providers {
		c.Providers[i].Protocol, c.Providers[i].APIVersion = "anthropic", "2023-06-01"
	}
	c.Models = []config.Model{
		{ID: "public", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "a", Model: "claude-cheap"}}},
		{ID: "opus", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "a", Model: "claude-opus-upstream"}, {Provider: "b", Model: "claude-opus-b"}}},
		{ID: "opus-legacy", AliasOf: "opus"},
		{ID: "elsewhere", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "b", Model: "claude-b-only"}}},
		{ID: "painter", Capabilities: []string{"images"}, Targets: []config.Target{{Provider: "a", Model: "gpt-image-upstream"}}},
	}
	addTestMediaPrices(c, "a", "per_image", "gpt-image-upstream")
	gatewaytest.PriceModels(c)
	c.Keys[0].AllowedModels = []string{"public"}
	return s, u
}

func messagesWithTool(tool string) string {
	return `{"model":"public","max_tokens":64,"messages":[{"role":"user","content":"x"}],"tools":[{"name":"lookup","input_schema":{"type":"object"}},` + tool + `]}`
}

func postJSON(s *Server, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

// The advisor tool names a second model; a key limited to a cheap
// model cannot reach another one through it, and an allowed one is sent as
// the provider names it.
func TestAdvisorToolModelAdmission(t *testing.T) {
	s, up := toolModelFixture(t)
	c := s.config.Load()
	advisor := func(model string) string {
		return messagesWithTool(`{"type":"advisor_20260301","name":"advisor","model":` + model + `,"max_uses":2}`)
	}
	refused := []struct {
		name, body, allowedModels string
		status                    int
		code                      string
	}{
		{"model outside the key", advisor(`"opus"`), "public", 403, "model_forbidden"},
		{"canonical model with an alias-only key", advisor(`"opus"`), "public,opus-legacy", 403, "model_forbidden"},
		{"unknown model", advisor(`"ghost"`), "public,ghost", 404, "model_not_found"},
		{"model is not a name", advisor(`5`), "public", 400, "invalid_request"},
		{"empty model", advisor(`""`), "public", 400, "invalid_request"},
		{"tool type the gateway cannot price", messagesWithTool(`{"type":"future_tool_20270101","name":"x","model":"opus"}`), "public,opus", 422, "tool_model_unsupported"},
		{"no target at the request's provider", advisor(`"elsewhere"`), "public,elsewhere", 422, "tool_model_unavailable"},
		{"model without the capability", advisor(`"painter"`), "public,painter", 422, "capability_unsupported"},
		// A repeated member: the gateway checks the last name and sends only
		// the one it checked.
		{"repeated model member", messagesWithTool(`{"type":"advisor_20260301","name":"advisor","model":"public","model":"opus"}`), "public", 403, "model_forbidden"},
	}
	for _, tc := range refused {
		c.Keys[0].AllowedModels = strings.Split(tc.allowedModels, ",")
		before := up.calls.Load()
		got := postJSON(s, "/v1/messages", tc.body)
		if got.Code != tc.status || !strings.Contains(got.Body.String(), tc.code) {
			t.Fatalf("%s: %d %s", tc.name, got.Code, got.Body.String())
		}
		if tc.status == 403 && !strings.Contains(got.Body.String(), "advisor_20260301") {
			t.Fatalf("%s: the refusal does not name the tool: %s", tc.name, got.Body.String())
		}
		if up.calls.Load() != before {
			t.Fatalf("%s: a refused request reached the provider", tc.name)
		}
	}

	c.Keys[0].AllowedModels = []string{"public", "opus"}
	if got := postJSON(s, "/v1/messages", advisor(`"opus"`)); got.Code != 200 {
		t.Fatalf("allowed advisor: %d %s", got.Code, got.Body.String())
	}
	if tool := up.sentTool(t, 1); tool["model"] != "claude-opus-upstream" || tool["name"] != "advisor" || tool["max_uses"] != 2.0 {
		t.Fatalf("advisor sent as %v", tool)
	}
	if tool := up.sentTool(t, 0); tool["name"] != "lookup" {
		t.Fatalf("client tool changed: %v", tool)
	}
	// An alias resolves like a top-level one.
	c.Keys[0].AllowedModels = []string{"public", "opus-legacy"}
	if got := postJSON(s, "/v1/messages", advisor(`"opus-legacy"`)); got.Code != 200 || up.sentTool(t, 1)["model"] != "claude-opus-upstream" {
		t.Fatalf("alias advisor: %d %s %s", got.Code, got.Body.String(), up.lastBody())
	}
	// The repeated member the other way round: only the checked name leaves.
	c.Keys[0].AllowedModels = []string{"public"}
	if got := postJSON(s, "/v1/messages", messagesWithTool(`{"type":"advisor_20260301","name":"advisor","model":"opus","model":"public"}`)); got.Code != 200 {
		t.Fatalf("repeated member, allowed last: %d %s", got.Code, got.Body.String())
	}
	if body := up.lastBody(); strings.Contains(body, "opus") || up.sentTool(t, 1)["model"] != "claude-cheap" {
		t.Fatalf("an unchecked name reached the provider: %s", body)
	}
	// A target's request policy that drops the tools wins: the rewrite reads
	// the attempt's body and adds nothing back.
	c.Features["request_parameter_policy"] = true
	c.Keys[0].AllowedModels = []string{"public", "opus"}
	c.Models[0].Targets[0].DropParameters = []string{"tools"}
	if got := postJSON(s, "/v1/messages", advisor(`"opus"`)); got.Code != 200 || strings.Contains(up.lastBody(), `"tools"`) {
		t.Fatalf("dropped tools came back: %d %s", got.Code, up.lastBody())
	}
	c.Models[0].Targets[0].DropParameters = nil
	// A request without such a tool is untouched.
	if got := postJSON(s, "/v1/messages", messagesWithTool(`{"name":"other","input_schema":{"type":"object"}}`)); got.Code != 200 || strings.Contains(up.lastBody(), "claude-opus") {
		t.Fatalf("plain tools: %d %s", got.Code, got.Body.String())
	}
}

// The request ceilings bound the advisor's own output; a ceiling the
// tool cannot honour refuses the request before the send.
func TestAdvisorToolModelCeilings(t *testing.T) {
	s, up := toolModelFixture(t)
	c := s.config.Load()
	c.Features[config.RequestCeilingsFlag] = true
	c.Keys[0].AllowedModels = []string{"public", "opus"}
	advisor := func(extra string) string {
		return messagesWithTool(`{"type":"advisor_20260301","name":"advisor","model":"opus"` + extra + `}`)
	}
	c.RequestCeilings = []config.RequestCeiling{{Key: "test", MaxOutputTokens: 2000}}
	if got := postJSON(s, "/v1/messages", advisor("")); got.Code != 200 || up.sentTool(t, 1)["max_tokens"] != 2000.0 {
		t.Fatalf("filled advisor limit: %d %s %s", got.Code, got.Body.String(), up.lastBody())
	}
	if got := postJSON(s, "/v1/messages", advisor(`,"max_tokens":8000`)); got.Code != 200 || up.sentTool(t, 1)["max_tokens"] != 2000.0 {
		t.Fatalf("capped advisor limit: %d %s", got.Code, up.lastBody())
	}
	if got := postJSON(s, "/v1/messages", advisor(`,"max_tokens":1500`)); got.Code != 200 || up.sentTool(t, 1)["max_tokens"] != 1500.0 {
		t.Fatalf("a lower advisor limit is kept: %d %s", got.Code, up.lastBody())
	}
	before := up.calls.Load()
	for _, ceiling := range []config.RequestCeiling{{Key: "test", MaxOutputTokens: 500}, {Key: "test", ReasoningEffort: "low"}} {
		c.RequestCeilings = []config.RequestCeiling{ceiling}
		if got := postJSON(s, "/v1/messages", advisor("")); got.Code != 422 || !strings.Contains(got.Body.String(), "request_ceiling_unsupported") {
			t.Fatalf("ceiling %+v: %d %s", ceiling, got.Code, got.Body.String())
		}
	}
	if up.calls.Load() != before {
		t.Fatal("a refused request reached the provider")
	}
}

// The Responses image_generation tool names an image model: the same check.
func TestImageGenerationToolModelAdmission(t *testing.T) {
	s, up := toolModelFixture(t)
	c := s.config.Load()
	for i := range c.Providers {
		c.Providers[i].Protocol = "openai"
	}
	c.Models = append(c.Models, config.Model{ID: "resp", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "a", Model: "gpt-upstream"}}})
	addTestTextPrices(c, "a", "gpt-upstream")
	c.Keys[0].AllowedModels = []string{"resp"}
	body := `{"model":"resp","input":"draw","stream":false,"tools":[{"type":"image_generation","model":"painter","quality":"low"}]}`
	before := up.calls.Load()
	if got := postJSON(s, "/v1/responses", body); got.Code != 403 || !strings.Contains(got.Body.String(), "model_forbidden") || !strings.Contains(got.Body.String(), "image_generation") {
		t.Fatalf("image model outside the key: %d %s", got.Code, got.Body.String())
	}
	if up.calls.Load() != before {
		t.Fatal("a refused request reached the provider")
	}
	c.Keys[0].AllowedModels = []string{"resp", "painter"}
	if got := postJSON(s, "/v1/responses", body); got.Code != 200 {
		t.Fatalf("allowed image model: %d %s", got.Code, got.Body.String())
	}
	if tool := up.sentTool(t, 0); tool["model"] != "gpt-image-upstream" || tool["quality"] != "low" {
		t.Fatalf("image tool sent as %v", tool)
	}
	// An advisor tool has no meaning on Responses: refused, not forwarded.
	if got := postJSON(s, "/v1/responses", strings.Replace(body, `"image_generation"`, `"advisor_20260301"`, 1)); got.Code != 422 || !strings.Contains(got.Body.String(), "tool_model_unsupported") {
		t.Fatalf("advisor on Responses: %d %s", got.Code, got.Body.String())
	}
	// A request ceiling cannot cap an image tool.
	c.Features[config.RequestCeilingsFlag] = true
	c.RequestCeilings = []config.RequestCeiling{{Key: "test", MaxOutputTokens: 2000}}
	if got := postJSON(s, "/v1/responses", body); got.Code != 422 || !strings.Contains(got.Body.String(), "request_ceiling_unsupported") {
		t.Fatalf("image tool under a ceiling: %d %s", got.Code, got.Body.String())
	}
}

// Chat Completions and Gemini have no tool that names a model: one that does
// is refused, not forwarded to a model nothing checked.
func TestToolModelRefusedOnOtherRoutes(t *testing.T) {
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(500)
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	got := postJSON(s, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"x"}],"tools":[{"type":"advisor_20260301","name":"advisor","model":"public"}]}`)
	if got.Code != 422 || !strings.Contains(got.Body.String(), "tool_model_unsupported") {
		t.Fatalf("chat: %d %s", got.Code, got.Body.String())
	}
	c.Features["gemini_generate_content"] = true
	c.Providers[0].Protocol = "gemini"
	c.Models[0].Capabilities = []string{"generate_content"}
	r := httptest.NewRequest("POST", "/v1beta/models/public:generateContent", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"tools":[{"model":"public"}]}`))
	r.Header.Set("x-goog-api-key", testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 422 || !strings.Contains(w.Body.String(), "tool_model_unsupported") {
		t.Fatalf("gemini: %d %s", w.Code, w.Body.String())
	}
	if calls.Load() != 0 {
		t.Fatal("a refused request reached the provider")
	}
}

// Passthrough forwards bytes it cannot rewrite or price: a tool that names a
// model is refused on every passthrough alias, whatever the key allows.
func TestPassthroughToolModelRefused(t *testing.T) {
	var calls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer origin.Close()
	s := passthroughFixture(t, origin.URL, &config.PassthroughPolicy{Method: "POST", UpstreamPath: "/v1/messages"})
	editLiveConfig(s, func(cfg *liveConfig) {
		cfg.Providers[0].Protocol = "anthropic"
		cfg.Keys[0].AllowedModels = []string{"*"}
	})
	send := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/passthrough/public", bytes.NewReader([]byte(body)))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	advisor := `{"type":"advisor_20260301","name":"advisor","model":"claude-opus"}`
	for _, body := range []string{
		`{"model":"claude-cheap","max_tokens":5,"messages":[],"tools":[` + advisor + `]}`,
		// The first of two tools members, which a last-wins decoder misses.
		`{"model":"claude-cheap","tools":[` + advisor + `],"tools":[]}`,
		`{"tools":[{"type":"image_generation","model":"gpt-image-1"}]}`,
	} {
		if got := send(body); got.Code != 422 || !strings.Contains(got.Body.String(), "tool_model_unsupported") {
			t.Fatalf("passthrough %s: %d %s", body, got.Code, got.Body.String())
		}
	}
	if calls.Load() != 0 {
		t.Fatal("a refused passthrough reached the provider")
	}
	for _, body := range []string{`{"model":"claude-cheap","tools":[{"name":"x","input_schema":{}}]}`, `not json`, `{"tools":"model"}`} {
		if got := send(body); got.Code != 200 {
			t.Fatalf("passthrough %s: %d %s", body, got.Code, got.Body.String())
		}
	}
}

// A batch line is checked when the file is created, like its top-level
// model; it runs later through /v1/messages, where the admission above holds.
func TestBatchLineToolModel(t *testing.T) {
	c := &config.Config{Models: []config.Model{
		{ID: "public", Capabilities: []string{"messages", "chat"}},
		{ID: "opus", Capabilities: []string{"messages"}},
	}}
	k := &config.Key{ID: "k", AllowedModels: []string{"public"}}
	line := func(tool string) []byte {
		return []byte(`{"custom_id":"a","method":"POST","url":"/v1/messages","body":{"model":"public","max_tokens":5,"messages":[],"tools":[` + tool + `]}}`)
	}
	parse := func(k *config.Key, l []byte) error {
		p := newBatchFileParser(c, k, "/v1/messages", false)
		p.messages = true
		return p.line(l)
	}
	advisor := `{"type":"advisor_20260301","name":"advisor","model":"opus"}`
	if err := parse(k, line(advisor)); err == nil || !strings.Contains(err.Error(), "advisor_20260301") {
		t.Fatalf("forbidden advisor line: %v", err)
	}
	if err := parse(k, line(`{"type":"future_20270101","model":"public"}`)); err == nil {
		t.Fatal("unpriceable tool line accepted")
	}
	allowedKey := &config.Key{ID: "k", AllowedModels: []string{"public", "opus"}}
	if err := parse(allowedKey, line(advisor)); err != nil {
		t.Fatalf("allowed advisor line: %v", err)
	}
}

// The tool's model is checked against the team policy and the organization
// ceiling of the caller, on PostgreSQL: two organizations with different
// ceilings, the same advisor request.
func TestAdvisorToolModelOrganizationsPostgres(t *testing.T) {
	up := newToolModelUpstream(t)
	s, db, admin := ownershipFixture(t, up.srv.URL+"/v1")
	csrf := strings.Split(admin, ".")[1]
	write := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	editLiveConfig(s, func(c *liveConfig) {
		c.Features["anthropic_messages"] = true
		c.Providers[0].Protocol, c.Providers[0].APIVersion = "anthropic", "2023-06-01"
		c.Models = []config.Model{
			{ID: "public", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "a", Model: "claude-cheap"}}},
			{ID: "opus", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "a", Model: "claude-opus-upstream"}}},
		}
		addTestTextPrices(c, "a", "claude-cheap", "claude-opus-upstream")
	})
	newTeam := func(name string) store.Team {
		var team store.Team
		json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"`+name+`"}`).Body.Bytes(), &team)
		if team.ID == "" {
			t.Fatal("team", name)
		}
		return team
	}
	newKey := func(team store.Team) string {
		resp := write("POST", "/api/admin/keys", `{"alias":"k`+corekit.RandomHex(4)+`","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["public","opus"],"scopes":["route:messages"]}`)
		var k struct{ Secret string }
		json.Unmarshal(resp.Body.Bytes(), &k)
		if k.Secret == "" {
			t.Fatal(resp.Code, resp.Body.String())
		}
		return k.Secret
	}
	teamA, teamB := newTeam("Advisor A"), newTeam("Advisor B")
	keyA, keyB := newKey(teamA), newKey(teamB)
	advisor := messagesWithTool(`{"type":"advisor_20260301","name":"advisor","model":"opus"}`)
	send := func(secret string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(advisor))
		r.Header.Set("Authorization", "Bearer "+secret)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	if a, b := send(keyA), send(keyB); a.Code != 200 || b.Code != 200 {
		t.Fatalf("no ceiling: %d %d %s", a.Code, b.Code, b.Body.String())
	}
	editLiveConfig(s, func(c *liveConfig) {
		c.Features["organizations"], c.Features["organization_management"] = true, true
	})
	place := func(team store.Team, models string) {
		created := write("POST", "/api/admin/organizations", `{"name":"Org `+corekit.RandomHex(3)+`","allowed_models":`+models+`}`)
		var org store.Organization
		json.Unmarshal(created.Body.Bytes(), &org)
		if created.Code != 201 {
			t.Fatal(created.Code, created.Body.String())
		}
		teams, _ := db.ListTeams(context.Background())
		for _, existing := range teams {
			if existing.ID == team.ID {
				team = existing
			}
		}
		if moved := write("PUT", "/api/admin/teams/"+team.ID+"/organization", `{"organization_id":"`+org.ID+`","version":`+corekit.Itoa(int(team.Version))+`}`); moved.Code != 200 {
			t.Fatal(moved.Code, moved.Body.String())
		}
	}
	place(teamA, `["public","opus"]`)
	place(teamB, `["public"]`)
	before := up.calls.Load()
	if got := send(keyB); got.Code != 403 || !strings.Contains(got.Body.String(), "model_forbidden") || !strings.Contains(got.Body.String(), "advisor_20260301") {
		t.Fatalf("organization B reached the advisor: %d %s", got.Code, got.Body.String())
	}
	if up.calls.Load() != before {
		t.Fatal("a refused request reached the provider")
	}
	if got := send(keyA); got.Code != 200 || up.sentTool(t, 1)["model"] != "claude-opus-upstream" {
		t.Fatalf("organization A: %d %s", got.Code, got.Body.String())
	}
	// The team policy of A excludes the advisor model: refused, and the
	// refusal says the team policy is why.
	editLiveConfig(s, func(c *liveConfig) {
		c.Features["team_policy_enforcement"] = true
		c.TeamPolicies = []config.TeamPolicy{{Team: teamA.ID, AllowedModels: []string{"public"}, Scopes: []string{"route:messages"}}}
	})
	if got := send(keyA); got.Code != 403 || !strings.Contains(got.Body.String(), "team policy") {
		t.Fatalf("team policy: %d %s", got.Code, got.Body.String())
	}
}
