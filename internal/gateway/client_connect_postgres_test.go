package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

// The read behind the console's "Connect a coding client" dialog, on
// PostgreSQL: what is missing, which plan aliases a team and a key may call,
// that only a request through a plan connection shows the key as
// connected, and that a member reads only the keys and teams of its own
// teams.
func TestClientConnectPostgres(t *testing.T) {
	upstream := newPlanUpstream(t)
	s, _, admin := ownershipFixture(t, upstream.server.URL+"/v1")
	pinToFake(s, upstream)
	csrf := strings.Split(admin, ".")[1]
	editLiveConfig(s, func(c *config.Config) {
		planConfig(c)
		// The "user" role, a member.
		c.Features["granular_rbac"] = true
		c.Features["team_policy_management"] = true
		c.Features["team_policy_enforcement"] = true
		c.Features["openai_responses"] = true
		c.Providers = append(c.Providers, config.Provider{ID: "chatgpt-plan", Protocol: "openai", BaseURL: "https://chatgpt.com/backend-api/codex", Auth: &config.ProviderAuth{Type: config.AuthClientSubscription}})
		c.Models = append(c.Models, config.Model{ID: "gpt-plan", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "chatgpt-plan", Model: "gpt-plan"}}})
		c.Features["google_code_assist"] = true
		c.Providers = append(c.Providers, config.Provider{ID: "antigravity-plan", Protocol: "code_assist", BaseURL: "https://daily-cloudcode-pa.googleapis.com", Auth: &config.ProviderAuth{Type: config.AuthClientSubscription}})
		c.Models = append(c.Models, config.Model{ID: "gemini-plan", Capabilities: []string{"code_assist"}, Targets: []config.Target{{Provider: "antigravity-plan", Model: "gemini-plan"}}})
		// The release the Antigravity setup installs the executable of.
		// An exported service.version override is not the release.
		c.Telemetry.OTLP.ServiceVersion = "prod"
		c.Telemetry = c.Telemetry.CaptureResource("9.8.7", func(string) string { return "" })
	})
	if err := s.config.Load().Validate(); err != nil {
		t.Fatal(err)
	}
	read := func(query, cookie string) (clientConnectView, *httptest.ResponseRecorder) {
		t.Helper()
		w := adminGet(s, "/api/v1/admin/client-connect"+query, cookie)
		var view clientConnectView
		if w.Code == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
				t.Fatal(err)
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("cache control", w.Header())
			}
		}
		return view, w
	}

	view, w := read("", admin)
	if w.Code != 200 || !view.SubscriptionPassthrough || view.Team != nil || view.Key != nil {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, client := range []string{"claude_code", "codex", "antigravity"} {
		if got := view.Clients[client]; !got.RouteEnabled || !got.Connection {
			t.Fatalf("%s: %+v", client, got)
		}
	}
	if view.GatewayVersion != "9.8.7" {
		t.Fatalf("gateway_version = %q", view.GatewayVersion)
	}

	var team struct{ ID string }
	json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Coders"}`).Body.Bytes(), &team)
	var other struct{ ID string }
	json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Others"}`).Body.Bytes(), &other)
	if team.ID == "" || other.ID == "" {
		t.Fatal("teams not created")
	}
	// Team policies are enforced: a key gets what its team allows.
	if got := adminProviderRequest(s, "PUT", "/api/admin/teams/"+team.ID+"/policy", admin, csrf, `{"version":0,"allowed_models":["`+s.config.Load().Models[0].ID+`","claude-plan","gpt-plan"],"scopes":["route:messages","route:models","route:responses"]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	view, w = read("?team_id="+team.ID, admin)
	if w.Code != 200 || view.Team == nil || !slices.Equal(view.Team.Aliases["claude_code"], []string{"claude-plan"}) || !slices.Equal(view.Team.Aliases["codex"], []string{"gpt-plan"}) {
		t.Fatal(w.Code, w.Body.String())
	}

	created := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, `{"alias":"Claude Code","kind":"virtual","principal":"alex","team":"`+team.ID+`","allowed_models":["claude-plan"],"scopes":["route:messages","route:models"]}`)
	var key struct {
		Secret string
		Key    struct{ ID string }
	}
	json.Unmarshal(created.Body.Bytes(), &key)
	if created.Code != 201 || key.Secret == "" {
		t.Fatal(created.Code, created.Body.String())
	}
	view, w = read("?key_id="+key.Key.ID, admin)
	if w.Code != 200 || view.Key == nil || view.Key.Status != "active" || view.Key.Requests != "available" {
		t.Fatal(w.Code, w.Body.String())
	}
	if got := view.Key.Clients["claude_code"]; !got.Route || !slices.Equal(got.Aliases, []string{"claude-plan"}) || got.Last != nil {
		t.Fatalf("claude_code before a request: %+v", got)
	}
	if got := view.Key.Clients["codex"]; got.Route || len(got.Aliases) != 0 || got.Last != nil {
		t.Fatalf("codex: %+v", got)
	}

	// A request through the plan, with the key in X-Gateway-Key.
	before := time.Now().UTC().Add(-time.Second)
	if got := serve(s, planRequest("/v1/messages?beta=true", planBody, key.Secret, planTokenAlex)); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	var last *clientConnectLastRequest
	for deadline := time.Now().Add(5 * time.Second); last == nil && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		view, _ = read("?key_id="+key.Key.ID, admin)
		last = view.Key.Clients["claude_code"].Last
	}
	if last == nil || last.Status != 200 || last.Model != "claude-plan" || last.At.Before(before) {
		t.Fatalf("claude_code after a request: %+v", last)
	}
	if view.Key.Clients["codex"].Last != nil {
		t.Fatal("a Claude Code request shown as Codex")
	}
	// The plan credential is nowhere in the answer.
	if _, w = read("?key_id="+key.Key.ID, admin); strings.Contains(w.Body.String(), planTokenAlex) || strings.Contains(w.Body.String(), key.Secret) {
		t.Fatal("credential in the answer")
	}

	// A request of the same key through a connection with a key is not a
	// plan request: a second key that may call both shows no plan request.
	keyed := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, `{"alias":"Keyed","kind":"virtual","principal":"alex","team":"`+team.ID+`","allowed_models":["*"],"scopes":["route:*"]}`)
	var second struct {
		Secret string
		Key    struct{ ID string }
	}
	json.Unmarshal(keyed.Body.Bytes(), &second)
	r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(strings.Replace(planBody, "claude-plan", s.config.Load().Models[0].ID, 1)))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+second.Secret)
	if got := serve(s, r); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	// Wait for the keyed request's row, so its absence below means something.
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	rows := 0
	for deadline := time.Now().Add(5 * time.Second); rows == 0 && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		_ = conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_usage_events WHERE key_id=$1`, second.Key.ID).Scan(&rows)
	}
	if rows != 1 {
		t.Fatal("keyed request rows", rows)
	}
	view, _ = read("?key_id="+second.Key.ID, admin)
	if got := view.Key.Clients["claude_code"]; got.Last != nil || !got.Route || !slices.Equal(got.Aliases, []string{"claude-plan"}) {
		t.Fatalf("keyed request: %+v", got)
	}
	if got := view.Key.Clients["codex"]; !got.Route || !slices.Equal(got.Aliases, []string{"gpt-plan"}) {
		t.Fatalf("wildcard key: %+v", got)
	}
	// The keyed request is the key's latest request of any kind.
	if latest := view.Key.Latest; latest == nil || latest.Status != 200 || latest.Model != s.config.Load().Models[0].ID {
		t.Fatalf("latest: %+v", latest)
	}

	// A member reads its own team's key and team, and nothing of another
	// team: both read as missing.
	_, member := namedConsoleUser(t, s, admin, csrf, "user", team.ID)
	if view, w = read("?key_id="+key.Key.ID, member); w.Code != 200 || view.Key.Clients["claude_code"].Last == nil {
		t.Fatal(w.Code, w.Body.String())
	}
	_, outsider := namedConsoleUser(t, s, admin, csrf, "user", other.ID)
	for _, query := range []string{"?key_id=" + key.Key.ID, "?team_id=" + team.ID} {
		if _, w = read(query, outsider); w.Code != 404 {
			t.Fatal(query, w.Code, w.Body.String())
		}
	}
	// A member's team without a policy offers no alias: the console
	// offers a team-scoped issuer the policy's models only.
	if view, w = read("?team_id="+other.ID, outsider); w.Code != 200 || len(view.Team.Aliases["claude_code"]) != 0 {
		t.Fatal(w.Code, w.Body.String())
	}
	// With a policy that allows the plan alias, it is offered.
	if got := adminProviderRequest(s, "PUT", "/api/admin/teams/"+other.ID+"/policy", admin, csrf, `{"version":0,"allowed_models":["claude-plan"],"scopes":["route:messages","route:models"]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if view, w = read("?team_id="+other.ID, outsider); w.Code != 200 || !slices.Equal(view.Team.Aliases["claude_code"], []string{"claude-plan"}) || len(view.Team.Aliases["codex"]) != 0 {
		t.Fatal(w.Code, w.Body.String())
	}
	// The team ceiling narrows a key's routes as the request path does: a
	// key with every route, in a team whose policy allows Messages only,
	// does not fit Codex.
	wide := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, `{"alias":"Wide","kind":"virtual","principal":"sam","team":"`+other.ID+`","allowed_models":["claude-plan"],"scopes":["route:*"]}`)
	var wideKey struct{ Key struct{ ID string } }
	json.Unmarshal(wide.Body.Bytes(), &wideKey)
	if wide.Code != 201 {
		t.Fatal(wide.Code, wide.Body.String())
	}
	if view, w = read("?key_id="+wideKey.Key.ID, admin); w.Code != 200 || !view.Key.Clients["claude_code"].Route || view.Key.Clients["codex"].Route || len(view.Key.Clients["codex"].Aliases) != 0 || view.Key.Latest != nil {
		t.Fatal(w.Code, w.Body.String())
	}

	// What is missing: a route turned off, no plan alias for a client.
	editLiveConfig(s, func(c *config.Config) {
		c.Features["openai_responses"] = false
		c.Models = slices.DeleteFunc(c.Models, func(m config.Model) bool { return m.ID == "claude-plan" })
	})
	view, _ = read("", admin)
	if got := view.Clients["codex"]; got.RouteEnabled || !got.Connection {
		t.Fatalf("codex route off: %+v", got)
	}
	if got := view.Clients["claude_code"]; !got.RouteEnabled || got.Connection {
		t.Fatalf("no Claude plan alias: %+v", got)
	}

	for _, query := range []string{"?key_id=../x", "?team_id=a&team_id=b", "?other=1", "?key_id=" + strings.Repeat("k", 200)} {
		if _, w = read(query, admin); w.Code != 400 {
			t.Fatal(query, w.Code, w.Body.String())
		}
	}
	if _, w = read("", ""); w.Code != 401 {
		t.Fatal("no session", w.Code)
	}
	if _, w = read("?key_id=vk_missing", admin); w.Code != 404 {
		t.Fatal("missing key", w.Code)
	}
}

// Two organizations: an organization administrator reads the keys and teams
// of its own organization, and a member of another organization reads
// nothing of them; both read as missing.
func TestClientConnectOrganizationsPostgres(t *testing.T) {
	upstream := newPlanUpstream(t)
	l := newTenantLab(t, upstream.server.URL+"/v1")
	pinToFake(l.s, upstream)
	editLiveConfig(l.s, func(c *config.Config) {
		c.Providers[0].ID = "up-main"
		c.Models[0].Targets[0].Provider = "up-main"
		planConfig(c)
	})
	if err := l.s.config.Load().Validate(); err != nil {
		t.Fatal(err)
	}
	key := func(team string) string {
		created := adminProviderRequest(l.s, "POST", "/api/admin/keys", l.admin, l.csrf, `{"alias":"Claude Code","kind":"virtual","principal":"dev","team":"`+team+`","allowed_models":["claude-plan"],"scopes":["route:messages","route:models"]}`)
		var out struct{ Key struct{ ID string } }
		json.Unmarshal(created.Body.Bytes(), &out)
		if created.Code != 201 {
			t.Fatal(created.Code, created.Body.String())
		}
		return out.Key.ID
	}
	acmeKey, globexKey := key(l.acmeTeam), key(l.globTeam)
	read := func(query, cookie string) *httptest.ResponseRecorder {
		return adminGet(l.s, "/api/v1/admin/client-connect"+query, cookie)
	}
	for _, c := range []struct {
		who, cookie, query string
		code               int
	}{
		{"Acme's organization admin, its key", l.orgAdmin, "?key_id=" + acmeKey, 200},
		{"Acme's organization admin, its team", l.orgAdmin, "?team_id=" + l.acmeTeam, 200},
		{"Acme's organization admin, Globex's key", l.orgAdmin, "?key_id=" + globexKey, 404},
		{"Acme's organization admin, Globex's team", l.orgAdmin, "?team_id=" + l.globTeam, 404},
		{"Acme's member, its key", l.acmeUser, "?key_id=" + acmeKey, 200},
		{"Acme's member, Globex's key", l.acmeUser, "?key_id=" + globexKey, 404},
		{"Globex's member, Acme's key", l.globexUser, "?key_id=" + acmeKey, 404},
		{"Globex's member, Acme's team", l.globexUser, "?team_id=" + l.acmeTeam, 404},
		{"Globex's member, its key", l.globexUser, "?key_id=" + globexKey, 200},
	} {
		got := read(c.query, c.cookie)
		if got.Code != c.code {
			t.Errorf("%s: %d %s", c.who, got.Code, got.Body.String())
		}
		if got.Code == 404 && (strings.Contains(got.Body.String(), "claude-plan") || strings.Contains(got.Body.String(), "Claude Code")) {
			t.Errorf("%s: the refusal names what it hides: %s", c.who, got.Body.String())
		}
	}
	aliases := func(query, cookie string) []string {
		t.Helper()
		got := read(query, cookie)
		var view clientConnectView
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &view) != nil {
			t.Fatal(query, got.Code, got.Body.String())
		}
		if view.Key != nil {
			return view.Key.Clients["claude_code"].Aliases
		}
		return view.Team.Aliases["claude_code"]
	}
	if got := aliases("?team_id="+l.acmeTeam, l.admin); !slices.Equal(got, []string{"claude-plan"}) {
		t.Fatal("before the ceiling", got)
	}
	// An organization ceiling without the plan's model: neither Acme's team
	// nor its key is offered it, so the dialog never creates a key that
	// cannot be used. Globex is unchanged.
	if got := adminProviderRequest(l.s, "PUT", "/api/admin/organizations/"+l.acme, l.admin, l.csrf, `{"name":"Acme","allowed_models":["`+l.s.config.Load().Models[0].ID+`"],"version":0}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	for _, query := range []string{"?team_id=" + l.acmeTeam, "?key_id=" + acmeKey} {
		for _, cookie := range []string{l.admin, l.orgAdmin} {
			if got := aliases(query, cookie); len(got) != 0 {
				t.Errorf("%s: %v", query, got)
			}
		}
	}
	if got := aliases("?team_id="+l.globTeam, l.admin); !slices.Equal(got, []string{"claude-plan"}) {
		t.Error("Globex's team", got)
	}
	if got := aliases("?key_id="+globexKey, l.admin); !slices.Equal(got, []string{"claude-plan"}) {
		t.Error("Globex's key", got)
	}
}
