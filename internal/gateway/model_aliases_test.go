package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
)

const aliasOnlyToken = "gw_alias_only_test_token"

// aliasFixture serves "public" and its alias "public-legacy"; the test key
// is allowed the canonical model and a second key only the alias.
func aliasFixture(t *testing.T, upstream string) (*Server, *bytes.Buffer) {
	t.Helper()
	s := fixture(t, upstream)
	var logs bytes.Buffer
	var mu sync.Mutex
	s.log = slog.New(slog.NewJSONHandler(gatewaytest.LockedWriter{Mu: &mu, W: &logs}, nil))
	c := s.config.Load()
	c.Features["model_aliases"] = true
	c.Models = append(c.Models, config.Model{ID: "public-legacy", AliasOf: "public"})
	hash := sha256.Sum256([]byte(aliasOnlyToken))
	c.Keys = append(c.Keys, config.Key{ID: "alias-only", Team: "platform", Principal: "legacy-app", Kind: "service_account", SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"public-legacy"}, Scopes: []string{"route:*"}})
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return s, &logs
}

func listedModels(t *testing.T, s *Server, token string) []string {
	t.Helper()
	got := call(s, "GET", "/v1/models", token, "")
	var page struct {
		Data []map[string]any `json:"data"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &page) != nil {
		t.Fatal(got.Code, got.Body.String())
	}
	var ids []string
	for _, m := range page.Data {
		if m["object"] != "model" || m["owned_by"] != "m7gtw" {
			t.Fatalf("model shape %v", m)
		}
		ids = append(ids, m["id"].(string))
	}
	return ids
}

func TestModelAliasAccessListingAndUsageNames(t *testing.T) {
	var upstreamModels []string
	var mu sync.Mutex
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		upstreamModels = append(upstreamModels, body["model"].(string))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s, logs := aliasFixture(t, upstream.URL)
	chat := func(token, model string) *httptest.ResponseRecorder {
		return call(s, "POST", "/v1/chat/completions", token, `{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`)
	}
	// A key allowed the canonical model calls its alias, served by the same target.
	if got := chat(testToken, "public-legacy"); got.Code != 200 {
		t.Fatal("canonical key through the alias", got.Code, got.Body.String())
	}
	if len(upstreamModels) != 1 || upstreamModels[0] != "upstream-model" {
		t.Fatal("upstream", upstreamModels)
	}
	if ids := listedModels(t, s, testToken); strings.Join(ids, ",") != "public,public-legacy" {
		t.Fatal("canonical key listing", ids)
	}
	if got := call(s, "GET", "/v1/models/public-legacy", testToken, ""); got.Code != 200 || !strings.Contains(got.Body.String(), `"id":"public-legacy"`) {
		t.Fatal("retrieve alias", got.Code, got.Body.String())
	}
	// The request line keeps the canonical model and the name the client sent.
	line := lastRequestLog(t, logs)
	if line["model"] != "public" || line["requested_model"] != "public-legacy" {
		t.Fatal("request log", line)
	}
	if got := chat(testToken, "public"); got.Code != 200 {
		t.Fatal(got.Code)
	}
	if line := lastRequestLog(t, logs); line["model"] != "public" || line["requested_model"] != nil {
		t.Fatal("a canonical request carries no requested_model", line)
	}
	// A key allowed only the alias calls the alias, never the canonical model.
	if got := chat(aliasOnlyToken, "public-legacy"); got.Code != 200 {
		t.Fatal("alias-only key through the alias", got.Code, got.Body.String())
	}
	if got := chat(aliasOnlyToken, "public"); got.Code != 403 || !strings.Contains(got.Body.String(), "model_forbidden") {
		t.Fatal("alias grant reached the canonical model", got.Code, got.Body.String())
	}
	if ids := listedModels(t, s, aliasOnlyToken); strings.Join(ids, ",") != "public-legacy" {
		t.Fatal("alias-only listing", ids)
	}
	if got := call(s, "GET", "/v1/models/public", aliasOnlyToken, ""); got.Code != 404 {
		t.Fatal("canonical model visible to an alias-only key", got.Code)
	}
	// Embeddings and other operations resolve the alias the same way.
	c := s.config.Load()
	c.Models[0].Capabilities = []string{"chat", "embeddings"}
	if got := jsonCallAs(s, "/v1/embeddings", aliasOnlyToken, `{"model":"public-legacy","input":"hi"}`); got.Code != 200 {
		t.Fatal("embeddings through the alias", got.Code, got.Body.String())
	}
	if line := lastRequestLog(t, logs); line["operation"] != "embeddings" || line["model"] != "public" || line["requested_model"] != "public-legacy" {
		t.Fatal("embeddings request log", line)
	}
	c.Models[0].Capabilities = nil
	// A disabled canonical model disables its alias; a disabled alias only itself.
	c.Models[0].Disabled = true
	if got := chat(aliasOnlyToken, "public-legacy"); got.Code != 404 {
		t.Fatal("alias of a disabled model", got.Code)
	}
	c.Models[0].Disabled = false
	c.Models[1].Disabled = true
	if got := chat(aliasOnlyToken, "public-legacy"); got.Code != 404 || chat(testToken, "public").Code != 200 {
		t.Fatal("disabled alias")
	}
	if ids := listedModels(t, s, testToken); strings.Join(ids, ",") != "public" {
		t.Fatal("disabled alias listed", ids)
	}
	c.Models[1].Disabled = false
	// Flag off: the alias is neither granted through the canonical model nor served.
	c.Features["model_aliases"] = false
	if got := chat(testToken, "public-legacy"); got.Code != 403 {
		t.Fatal("flag off, canonical key", got.Code)
	}
	if got := chat(aliasOnlyToken, "public-legacy"); got.Code != 404 {
		t.Fatal("flag off, alias key", got.Code)
	}
	if ids := listedModels(t, s, aliasOnlyToken); len(ids) != 0 {
		t.Fatal("flag off listing", ids)
	}
}

func jsonCallAs(s *Server, path, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func lastRequestLog(t *testing.T, logs *bytes.Buffer) map[string]any {
	t.Helper()
	var last map[string]any
	for _, raw := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var line map[string]any
		if json.Unmarshal([]byte(raw), &line) == nil && line["msg"] == "request" && line["operation"] != "" {
			last = line
		}
	}
	if last == nil {
		t.Fatal("no request log line")
	}
	return last
}

// Policies keyed by model name apply to the alias through its canonical
// model: a guardrail scoped to "public" blocks a request for "public-legacy".
func TestModelAliasInheritsCanonicalGuardrails(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer upstream.Close()
	s, _ := aliasFixture(t, upstream.URL)
	c := s.config.Load()
	c.Features["guardrails"] = true
	c.Guardrails = []config.Guardrail{{ID: "secrets", Name: "Secrets", Mode: "block", Detectors: []string{"secret_key"}, Models: []string{"public"}}}
	got := call(s, "POST", "/v1/chat/completions", aliasOnlyToken, `{"model":"public-legacy","messages":[{"role":"user","content":"use sk-abcdefghijklmnopqrstuvwxyz0123"}]}`)
	if got.Code != 400 || !strings.Contains(got.Body.String(), "guardrail_blocked") || calls != 0 {
		t.Fatal("alias bypassed the canonical guardrail", got.Code, got.Body.String(), calls)
	}
	// A guardrail cannot name the alias itself: it would never match.
	c.Guardrails[0].Models = []string{"public-legacy"}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "canonical model") {
		t.Fatal("guardrail on an alias accepted", err)
	}
}

// Team policies, organization ceilings and stored usage, on PostgreSQL.
func TestModelAliasScopesAndUsagePostgres(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s, db, admin := ownershipFixture(t, upstream.URL)
	csrf := strings.Split(admin, ".")[1]
	write := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	c := s.config.Load()
	s.base.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	c.Features["model_aliases"] = true
	c.Models = append(c.Models, config.Model{ID: "public-legacy", AliasOf: "public"})
	s.base.Models = c.Models
	s.base.Features["model_aliases"] = true
	var team store.Team
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Alias team"}`).Body.Bytes(), &team)
	key := func(models string) string {
		resp := write("POST", "/api/admin/keys", `{"alias":"k`+corekit.RandomHex(4)+`","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":`+models+`,"scopes":["route:chat"]}`)
		if resp.Code != 201 {
			t.Fatal(resp.Code, resp.Body.String())
		}
		var k struct{ Secret string }
		json.Unmarshal(resp.Body.Bytes(), &k)
		return k.Secret
	}
	chat := func(secret, model string) int {
		return call(s, "POST", "/v1/chat/completions", secret, `{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`).Code
	}
	canonicalKey, aliasKey := key(`["public"]`), key(`["public-legacy"]`)
	if chat(canonicalKey, "public") != 200 || chat(canonicalKey, "public-legacy") != 200 || chat(aliasKey, "public-legacy") != 200 || chat(aliasKey, "public") != 403 {
		t.Fatal("key grants")
	}
	// Creating a key republishes the configuration, so later edits go to the
	// base and to the published snapshot, not to the pointer read at setup.
	set := func(edit func(*config.Config)) {
		edit(s.base)
		edit(s.config.Load())
	}
	// Team policy: the canonical model on the team covers the alias; the
	// alias alone on the team removes the canonical model from every key.
	set(func(c *config.Config) {
		c.Features["team_policy_enforcement"] = true
		c.TeamPolicies = []config.TeamPolicy{{Team: team.ID, AllowedModels: []string{"public"}, Scopes: []string{"route:chat"}}}
	})
	if chat(canonicalKey, "public-legacy") != 200 || chat(aliasKey, "public-legacy") != 200 || chat(aliasKey, "public") != 403 {
		t.Fatal("team policy with the canonical model")
	}
	set(func(c *config.Config) {
		c.TeamPolicies = []config.TeamPolicy{{Team: team.ID, AllowedModels: []string{"public-legacy"}, Scopes: []string{"route:chat"}}}
	})
	if chat(canonicalKey, "public-legacy") != 200 || chat(canonicalKey, "public") != 403 || chat(aliasKey, "public-legacy") != 200 {
		t.Fatal("team policy with only the alias")
	}
	// A new key under that team cannot ask for the canonical model.
	if resp := write("POST", "/api/admin/keys", `{"alias":"outside","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["public"],"scopes":["route:chat"]}`); resp.Code != 403 {
		t.Fatal("key outside the alias-only team policy", resp.Code, resp.Body.String())
	}
	set(func(c *config.Config) {
		c.Features["team_policy_enforcement"] = false
		c.TeamPolicies = nil
		// Organization ceiling, both directions.
		c.Features["organizations"], c.Features["organization_management"] = true, true
	})
	ceiling := func(models string) {
		created := write("POST", "/api/admin/organizations", `{"name":"Org `+corekit.RandomHex(3)+`","allowed_models":`+models+`}`)
		var org store.Organization
		json.Unmarshal(created.Body.Bytes(), &org)
		if created.Code != 201 {
			t.Fatal(created.Code, created.Body.String())
		}
		current, _ := db.ListTeams(context.Background())
		for _, existing := range current {
			if existing.ID == team.ID {
				team = existing
			}
		}
		moved := write("PUT", "/api/admin/teams/"+team.ID+"/organization", `{"organization_id":"`+org.ID+`","version":`+corekit.Itoa(int(team.Version))+`}`)
		if moved.Code != 200 {
			t.Fatal(moved.Code, moved.Body.String())
		}
	}
	ceiling(`["public"]`)
	if chat(canonicalKey, "public-legacy") != 200 || chat(aliasKey, "public-legacy") != 200 {
		t.Fatal("organization ceiling with the canonical model")
	}
	ceiling(`["public-legacy"]`)
	if chat(canonicalKey, "public") != 403 || chat(canonicalKey, "public-legacy") != 200 || chat(aliasKey, "public-legacy") != 200 {
		t.Fatal("organization ceiling with only the alias")
	}
	// Stored usage and the request log keep both names.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	page, err := db.ListUsage(ctx, store.LogFilter{Filter: store.Filter{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)}, Status: "all", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	aliased, plain := 0, 0
	for _, e := range page.Items {
		if e.Status != 200 {
			continue
		}
		if e.Model != "public" {
			t.Fatal("usage model must be the canonical one", e.Model)
		}
		switch e.RequestedModel {
		case "public-legacy":
			aliased++
		case "":
			plain++
		default:
			t.Fatal("requested model", e.RequestedModel)
		}
	}
	if aliased == 0 || plain == 0 {
		t.Fatal("usage", aliased, plain)
	}
	logs := adminGet(s, "/api/admin/logs?from="+time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), admin)
	if logs.Code != 200 || !strings.Contains(logs.Body.String(), `"requested_model":"public-legacy"`) {
		t.Fatal("request log", logs.Code, logs.Body.String())
	}
	set(func(c *config.Config) { c.Features["request_log_export"] = true })
	export := adminGet(s, "/api/admin/logs/export?from="+time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), admin)
	records, err := csv.NewReader(export.Body).ReadAll()
	if export.Code != 200 || err != nil || len(records) < 2 {
		t.Fatalf("export status %d, records %v, error %v", export.Code, records, err)
	}
	canonicalColumn := slices.Index(records[0], "model")
	requestedColumn := slices.Index(records[0], "requested_model")
	if canonicalColumn < 0 || requestedColumn < 0 {
		t.Fatalf("export missing model columns: %v", records[0])
	}
	if !slices.ContainsFunc(records[1:], func(row []string) bool {
		return row[canonicalColumn] == "public" && row[requestedColumn] == "public-legacy"
	}) {
		t.Fatalf("export missing canonical and requested model pair: %v", records[1:])
	}
	// The console reads the alias as declared, so its editor can show it.
	view := adminGet(s, "/api/admin/config", admin)
	var cfgView struct {
		Models []map[string]any `json:"models"`
	}
	json.Unmarshal(view.Body.Bytes(), &cfgView)
	found := false
	for _, m := range cfgView.Models {
		found = found || m["id"] == "public-legacy" && m["alias_of"] == "public"
	}
	if view.Code != 200 || !found {
		t.Fatal("admin config view lacks alias_of", view.Code, cfgView.Models)
	}
	// Deleting the canonical model while an alias names it is refused.
	if got := write("DELETE", "/api/admin/models/public", `{"version":`+corekit.Itoa(int(s.version.Load()))+`}`); got.Code == 204 {
		t.Fatal("canonical model deleted under its alias")
	}
}

// A gateway-built answer names the model the client sent: a key allowed
// only the alias never learns the canonical name from the response body.
func TestModelAliasTranslatedAnswerNamesTheAlias(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer upstream.Close()
	s, logs := aliasFixture(t, upstream.URL)
	c := s.config.Load()
	c.Features["anthropic_messages"] = true
	c.Models[0].Capabilities = []string{"messages"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	got := jsonCallAs(s, "/v1/messages", aliasOnlyToken, `{"model":"public-legacy","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`)
	var answer map[string]any
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &answer) != nil || answer["model"] != "public-legacy" || strings.Contains(got.Body.String(), `"public"`) {
		t.Fatal("translated answer", got.Code, got.Body.String())
	}
	if line := lastRequestLog(t, logs); line["model"] != "public" || line["requested_model"] != "public-legacy" {
		t.Fatal("request log", line)
	}
}

// A semantic cache entry is shared by a model and its aliases: each reader
// gets the name it sent, while a provider's own model name stays as stored.
func TestModelAliasSemanticHitNamesTheReader(t *testing.T) {
	s, _ := aliasFixture(t, "http://127.0.0.1:1")
	hit := func(stored, requested string) string {
		r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
		r = r.WithContext(context.WithValue(r.Context(), usageContextKey{}, &usageState{requestedModel: requested}))
		w := httptest.NewRecorder()
		s.serveSemanticHit(w, r, &semanticSession{alias: "public", hit: []byte(`{"object":"chat.completion","model":"` + stored + `","choices":[]}`), exact: true}, false, false)
		var answer map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &answer)
		return answer["model"].(string)
	}
	if got := hit("public", "public-legacy"); got != "public-legacy" {
		t.Fatal("alias reader of a canonical entry", got)
	}
	if got := hit("public-legacy", ""); got != "public" {
		t.Fatal("canonical reader of an alias entry", got)
	}
	if got := hit("gpt-provider-name", "public-legacy"); got != "gpt-provider-name" {
		t.Fatal("provider model name rewritten", got)
	}
}

// Conversation items are filtered by the guardrails of every model a key
// can reach the provider through; an alias counts as its canonical model.
func TestModelAliasConversationGuardrailScope(t *testing.T) {
	c := &config.Config{Features: map[string]bool{"model_aliases": true}, Providers: []config.Provider{{ID: "p", Protocol: "openai"}}, Models: []config.Model{
		{ID: "public", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "p", Model: "m"}}},
		{ID: "cheap", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "p", Model: "n"}}},
		{ID: "public-legacy", AliasOf: "public"},
	}}
	k := &config.Key{AllowedModels: []string{"cheap", "public-legacy"}}
	if got := conversationAliases(c, k, "p"); strings.Join(got, ",") != "cheap,public" {
		t.Fatal("conversation aliases", got)
	}
	c.Features["model_aliases"] = false
	if got := conversationAliases(c, k, "p"); strings.Join(got, ",") != "cheap" {
		t.Fatal("flag off", got)
	}
}

// A realtime client secret minted for an alias by a key allowed the
// canonical model is honored; an alias-only key cannot reach the canonical.
func TestModelAliasEphemeralRealtimeScope(t *testing.T) {
	c := &config.Config{Features: map[string]bool{"model_aliases": true}, Models: []config.Model{{ID: "public"}, {ID: "public-legacy", AliasOf: "public"}}}
	canonical := &config.Key{AllowedModels: []string{"public"}, Scopes: []string{"route:*"}}
	if k := restrictToEphemeral(c, canonical, ephemeralClaims{Model: "public-legacy"}); k == nil || strings.Join(k.AllowedModels, ",") != "public-legacy" {
		t.Fatal("canonical key token for the alias", k)
	}
	aliasOnly := &config.Key{AllowedModels: []string{"public-legacy"}, Scopes: []string{"route:*"}}
	if k := restrictToEphemeral(c, aliasOnly, ephemeralClaims{Model: "public"}); k != nil {
		t.Fatal("alias-only key token reached the canonical model")
	}
	c.Features["model_aliases"] = false
	if k := restrictToEphemeral(c, canonical, ephemeralClaims{Model: "public-legacy"}); k != nil {
		t.Fatal("flag off still grants the alias")
	}
}
