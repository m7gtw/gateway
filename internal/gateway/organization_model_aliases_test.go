package gateway

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/store"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Organization model aliases resolve only for keys of their
// organization, before the gateway-wide aliases, on chat completions,
// Messages, Responses and the model listing; they grant nothing and never
// reach another organization or a key without one.
func TestOrganizationModelAliasesPostgres(t *testing.T) {
	var mu sync.Mutex
	last := ""
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		last = body.Model
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/responses") {
			_, _ = w.Write([]byte(`{"id":"resp_1","object":"response","status":"completed","model":"` + body.Model + `","output":[{"type":"message","id":"m","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok","annotations":[]}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","model":"` + body.Model + `","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	t.Cleanup(upstream.Close)
	served := func() string {
		mu.Lock()
		defer mu.Unlock()
		v := last
		last = ""
		return v
	}
	l := newOrgAdminLab(t)
	provider := l.s.config.Load().Providers[0].ID
	editLiveConfig(l.s, func(c *config.Config) {
		for _, flag := range []string{"model_aliases", "organization_model_aliases", "chat_completions", "anthropic_messages", "openai_responses", "model_info"} {
			c.Features[flag] = true
		}
		c.Providers[0].BaseURL = upstream.URL
		for _, id := range []string{"model-a", "model-b", "model-c"} {
			c.Models = append(c.Models, config.Model{ID: id, Capabilities: []string{"chat", "messages", "responses"}, Targets: []config.Target{{Provider: provider, Model: "up-" + id}}})
			addTestTextPrices(c, provider, "up-"+id)
		}
		c.Models = append(c.Models, config.Model{ID: "shared", AliasOf: "model-a"})
		c.Keys[0].AllowedModels = []string{"model-a", "model-b"}
	})
	l.exec(`UPDATE gateway_organizations SET allowed_models=ARRAY['model-a','model-b'] WHERE id=$1`, l.acme)
	_, acmeKey := l.managedKey(l.acmeTeam, "model-a", "model-b")
	_, acmeNarrow := l.managedKey(l.acmeTeam, "model-a")
	_, acmeShared := l.managedKey(l.acmeTeam, "shared")
	_, globexKey := l.managedKey(l.globTeam, "model-a", "model-b")
	_, secret := l.user(`{"name":"Acme admin","role":"org_admin","organization_id":"` + l.acme + `"}`)
	oa, oaCSRF := l.login(secret)
	path := func(org, alias string) string { return "/api/admin/organizations/" + org + "/model-aliases/" + alias }

	// Writes: its own organization, existing canonical models inside the
	// ceiling, never a gateway model's name.
	if got := l.do(oa, oaCSRF, "PUT", path(l.acme, "fast"), `{"alias_of":"model-b"}`); got.Code != 201 {
		t.Fatal("create", got.Code, got.Body.String())
	}
	if got := l.do(oa, oaCSRF, "PUT", path(l.acme, "shared"), `{"alias_of":"model-b"}`); got.Code != 201 || !strings.Contains(got.Body.String(), `"shadows":"model-a"`) {
		t.Fatal("shadow", got.Code, got.Body.String())
	}
	for alias, body := range map[string]string{
		"outside": `{"alias_of":"model-c"}`,
		"chain":   `{"alias_of":"shared"}`,
		"model-a": `{"alias_of":"model-b"}`,
		"ghost":   `{"alias_of":"missing"}`,
		"a*b":     `{"alias_of":"model-b"}`,
	} {
		if got := l.do(oa, oaCSRF, "PUT", path(l.acme, alias), body); got.Code != 422 {
			t.Fatal("invalid alias", alias, got.Code, got.Body.String())
		}
	}
	for _, call := range []struct{ method, path, body string }{
		{"PUT", path(l.globex, "fast"), `{"alias_of":"model-b"}`},
		{"DELETE", path(l.globex, "fast"), `{"version":1}`},
		{"GET", "/api/admin/organizations/" + l.globex + "/model-aliases", ""},
	} {
		if got := l.do(oa, oaCSRF, call.method, call.path, call.body); got.Code != 404 {
			t.Fatal("another organization", call.method, call.path, got.Code, got.Body.String())
		}
	}
	if got := l.asAdmin("PUT", path(l.globex, "slow"), `{"alias_of":"model-a"}`); got.Code != 201 {
		t.Fatal("global admin writes any organization", got.Code, got.Body.String())
	}

	chat := func(secret, model string) int {
		return call(l.s, "POST", "/v1/chat/completions", secret, `{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`).Code
	}
	// A refusal never reaches the upstream: 403 for a name outside the key,
	// 404 for one it may name that serves nothing.
	refused := func(code int) bool { return (code == 403 || code == 404) && served() == "" }
	// Request path: chat completions, Messages, Responses and the listing.
	if code := chat(acmeKey, "fast"); code != 200 || served() != "up-model-b" {
		t.Fatal("org alias on chat", code)
	}
	if got := callJSON(l.s, "/v1/messages", acmeKey, `{"model":"fast","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 || served() != "up-model-b" || !strings.Contains(got.Body.String(), `"fast"`) {
		t.Fatal("org alias on messages", got.Code, got.Body.String())
	}
	if got := callJSON(l.s, "/v1/responses", acmeKey, `{"model":"fast","input":"hi"}`); got.Code != 200 || served() != "up-model-b" {
		t.Fatal("org alias on responses", got.Code, got.Body.String())
	}
	if code := chat(acmeKey, "shared"); code != 200 || served() != "up-model-b" {
		t.Fatal("org alias shadows the gateway alias", code)
	}
	listing := func(secret string) string { return call(l.s, "GET", "/v1/models", secret, "").Body.String() }
	if got := listing(acmeKey); !strings.Contains(got, `"fast"`) || !strings.Contains(got, `"shared"`) {
		t.Fatal("org listing", got)
	}
	if got := call(l.s, "GET", "/v1/models/fast", acmeKey, ""); got.Code != 200 {
		t.Fatal("org model detail", got.Code)
	}
	// Model info reads the configuration after the caller, so it shows the
	// organization alias, never the shadowed gateway one.
	if got := call(l.s, "GET", "/v1/model/info", acmeKey, "").Body.String(); !strings.Contains(got, `"fast"`) {
		t.Fatal("model info", got)
	}
	if got := call(l.s, "GET", "/v1/model/info", globexKey, "").Body.String(); strings.Contains(got, `"fast"`) {
		t.Fatal("another organization model info", got)
	}
	// Other organizations and keys without one never resolve them.
	if code := chat(globexKey, "fast"); !refused(code) {
		t.Fatal("another organization resolved fast", code)
	}
	if code := chat(globexKey, "slow"); code != 200 || served() != "up-model-a" {
		t.Fatal("globex resolves its own alias", code)
	}
	if code := chat(acmeKey, "slow"); !refused(code) {
		t.Fatal("acme resolved globex's alias", code)
	}
	if code := chat(globexKey, "shared"); code != 200 || served() != "up-model-a" {
		t.Fatal("another organization keeps the gateway alias", code)
	}
	if code := chat(testToken, "fast"); !refused(code) {
		t.Fatal("a key without organization resolved fast", code)
	}
	if got := callJSON(l.s, "/v1/messages", globexKey, `{"model":"fast","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`); !refused(got.Code) {
		t.Fatal("another organization on messages", got.Code)
	}
	if got := callJSON(l.s, "/v1/responses", testToken, `{"model":"fast","input":"hi"}`); !refused(got.Code) {
		t.Fatal("no organization on responses", got.Code)
	}
	if got := listing(globexKey); strings.Contains(got, `"fast"`) {
		t.Fatal("another organization lists fast", got)
	}
	if got := call(l.s, "GET", "/v1/models/fast", globexKey, ""); got.Code != 404 {
		t.Fatal("another organization model detail", got.Code)
	}
	// The alias grants nothing: a key without its target cannot call it,
	// even one that names the shadowed gateway alias literally.
	if code := chat(acmeNarrow, "fast"); code != 403 {
		t.Fatal("alias granted its target", code)
	}
	if code := chat(acmeShared, "shared"); code != 403 {
		t.Fatal("a literal grant of the shadowed name reached the org target", code)
	}
	if got := listing(acmeShared); strings.Contains(got, `"shared"`) {
		t.Fatal("listed an ungranted alias", got)
	}

	// Another replica's write applies to the next request (no cache).
	l.exec(`INSERT INTO gateway_organization_model_aliases(organization_id,alias,alias_of) VALUES($1,'direct','model-a')`, l.acme)
	if code := chat(acmeKey, "direct"); code != 200 || served() != "up-model-a" {
		t.Fatal("write from another replica", code)
	}
	// Disabled, deleted, or with the flag off, it serves nothing.
	list := func(cookie, org string) []testAliasView {
		got := adminGet(l.s, "/api/admin/organizations/"+org+"/model-aliases", cookie)
		var v struct{ Items []testAliasView }
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &v) != nil {
			t.Fatal("list", got.Code, got.Body.String())
		}
		return v.Items
	}
	version := func(items []testAliasView, id string) string {
		for _, a := range items {
			if a.ID == id {
				return strconv.FormatInt(a.Version, 10)
			}
		}
		t.Fatal("missing alias", id)
		return ""
	}
	own := list(oa, l.acme)
	if len(own) != 3 || len(list(l.admin, l.acme)) != 3 || len(list(l.admin, l.globex)) != 1 {
		t.Fatal("lists", own)
	}
	if got := l.do(oa, oaCSRF, "PUT", path(l.acme, "fast"), `{"alias_of":"model-b","disabled":true,"version":`+version(own, "fast")+`}`); got.Code != 200 {
		t.Fatal("disable", got.Code, got.Body.String())
	}
	if code := chat(acmeKey, "fast"); !refused(code) {
		t.Fatal("disabled alias served", code)
	}
	if got := l.do(oa, oaCSRF, "PUT", path(l.acme, "fast"), `{"alias_of":"model-b","version":1}`); got.Code != 409 {
		t.Fatal("stale version", got.Code, got.Body.String())
	}
	if got := l.asAdmin("DELETE", path(l.acme, "direct"), `{"version":`+version(own, "direct")+`}`); got.Code != 204 {
		t.Fatal("admin delete", got.Code, got.Body.String())
	}
	if code := chat(acmeKey, "direct"); !refused(code) {
		t.Fatal("deleted alias served", code)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features["organization_model_aliases"] = false })
	if code := chat(acmeKey, "shared"); code != 200 || served() != "up-model-a" {
		t.Fatal("flag off keeps the gateway alias", code)
	}
	if got := adminGet(l.s, "/api/admin/organizations/"+l.acme+"/model-aliases", oa); got.Code != 404 {
		t.Fatal("flag off API", got.Code)
	}
	// The organization admin's audit view shows its aliases only.
	audit := adminGet(l.s, "/api/admin/audit", oa).Body.String()
	if !strings.Contains(audit, "organization.model_alias.upsert") || !strings.Contains(audit, l.acme+"/fast") || strings.Contains(audit, l.globex+"/slow") {
		t.Fatal("audit", audit)
	}
}

func callJSON(s *Server, path, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("anthropic-version", "2023-06-01")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

// YAML organization aliases validate like console ones.
func TestOrganizationModelAliasValidation(t *testing.T) {
	c := &config.Config{Features: map[string]bool{"organizations": true, "model_aliases": true, "organization_model_aliases": true}, Models: []config.Model{{ID: "m", Targets: []config.Target{{Provider: "p", Model: "u"}}}, {ID: "g", AliasOf: "m"}, {ID: "w/*", Targets: []config.Target{{Provider: "p", Model: "*"}}}}}
	for _, tc := range []struct {
		alias config.OrganizationModelAlias
		ok    bool
	}{
		{config.OrganizationModelAlias{ID: "fast", AliasOf: "m"}, true},
		{config.OrganizationModelAlias{ID: "g", AliasOf: "m"}, true},
		{config.OrganizationModelAlias{ID: "m", AliasOf: "m"}, false},
		{config.OrganizationModelAlias{ID: "x/y", AliasOf: "m"}, false},
		{config.OrganizationModelAlias{ID: "fast", AliasOf: "g"}, false},
		{config.OrganizationModelAlias{ID: "fast", AliasOf: "w/*"}, false},
	} {
		if err := c.ValidateOrganizationModelAlias(tc.alias, false, nil); (err == nil) != tc.ok {
			t.Fatal(tc.alias, err)
		}
	}
	if err := c.ValidateOrganizationModelAlias(config.OrganizationModelAlias{ID: "fast", AliasOf: "m"}, true, []string{"g"}); err == nil {
		t.Fatal("a ceiling of only the alias does not allow its canonical model")
	}
	derived := c.WithOrganizationModelAliases([]config.OrganizationModelAlias{{ID: "g", AliasOf: "m"}, {ID: "bad", AliasOf: "missing"}})
	if derived == c || len(derived.Models) != len(c.Models) || c.Models[1].Source == "organization" {
		t.Fatal("derived configuration", derived.Models)
	}
	// It stands for the published snapshot in every liveness check.
	if derived.Snapshot() != c || c.Snapshot() != c || !derived.IsOrganizationAliasName("g") || c.IsOrganizationAliasName("g") {
		t.Fatal("snapshot identity")
	}
}

// testAliasView is the API's alias view (ee/orgmodelaliases), as the
// test reads it.
type testAliasView struct {
	store.OrganizationModelAlias
	Shadows string `json:"shadows,omitempty"`
	Serving bool   `json:"serving"`
	Problem string `json:"problem,omitempty"`
}
