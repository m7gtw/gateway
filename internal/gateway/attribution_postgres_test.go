package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// Managed teams and keys keep their requirements in PostgreSQL: the team's
// binds keys issued before it was set, and a key can only add to it.
func TestAttributionRequirementsManagedTeamsAndKeysPostgres(t *testing.T) {
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s, db, admin := ownershipFixture(t, upstream.URL+"/v1")
	csrf := strings.Split(admin, ".")[1]
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		for _, flag := range []string{"attribution_requirements", "end_user_tracking", "usage_tags", "batches"} {
			c.Features[flag] = true
		}
		c.UsageTags = config.UsageTagPolicy{AllowedValues: map[string][]string{"project": {"apollo"}}}
	}
	request := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	var team struct {
		ID      string
		Version int64
	}
	if got := request("POST", "/api/admin/teams", `{"name":"Attributed"}`); json.Unmarshal(got.Body.Bytes(), &team) != nil || team.ID == "" {
		t.Fatal(got.Code, got.Body.String())
	}
	type createdKey struct {
		Key struct {
			ID             string
			RequireVersion int64                         `json:"require_version"`
			Require        config.AttributionRequirement `json:"require"`
		} `json:"key"`
		Secret string `json:"secret"`
	}
	newKey := func(alias, require string) createdKey {
		t.Helper()
		var k createdKey
		got := request("POST", "/api/admin/keys", `{"alias":"`+alias+`","kind":"virtual","principal":"app","team":"`+team.ID+`","allowed_models":["public"],"scopes":["route:chat","batches:write"]`+require+`}`)
		if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &k) != nil {
			t.Fatal(got.Code, got.Body.String())
		}
		return k
	}
	older := newKey("older", "")
	tagged := newKey("tagged", `,"require":{"tags":["project"]}`)
	if strings.Join(tagged.Key.Require.Tags, ",") != "project" || tagged.Key.Require.EndUser || older.Key.Require.Tags == nil {
		t.Fatal("created requirement", tagged.Key.Require, older.Key.Require)
	}
	chat := func(secret, endUser, tags string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
		r.Header.Set("Authorization", "Bearer "+secret)
		r.Header.Set("Content-Type", "application/json")
		if endUser != "" {
			r.Header.Set(endUserHeader, endUser)
		}
		if tags != "" {
			r.Header.Set("X-Gateway-Tags", tags)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	if got := chat(older.Secret, "", ""); got.Code != 200 {
		t.Fatal("no requirement yet", got.Code, got.Body.String())
	}
	before := calls.Load()
	assertMissing(t, "key only (stored)", chat(tagged.Secret, "", ""), &calls, before, "usage tag project (required by the key policy)")

	// A requirement nobody could meet is refused when written.
	for _, body := range []string{`{"require":{"tags":["unknown"]},"version":0}`, `{"require":{"end_user":true,"tags":[],"extra":1},"version":0}`, `{"version":0}`} {
		if got := request("PUT", "/api/admin/teams/"+team.ID+"/require", body); got.Code != 400 {
			t.Fatal("invalid team requirement accepted", body, got.Code, got.Body.String())
		}
	}
	if got := request("PUT", "/api/admin/teams/"+team.ID+"/require", `{"require":{"end_user":true,"tags":[]},"version":`+jsonInt(team.Version+1)+`}`); got.Code != 409 {
		t.Fatal("stale team version", got.Code, got.Body.String())
	}
	set := request("PUT", "/api/admin/teams/"+team.ID+"/require", `{"require":{"end_user":true,"tags":[]},"version":`+jsonInt(team.Version)+`}`)
	var updated struct {
		Version int64
		Require config.AttributionRequirement
	}
	if set.Code != 200 || json.Unmarshal(set.Body.Bytes(), &updated) != nil || !updated.Require.EndUser || updated.Version != team.Version+1 {
		t.Fatal("team requirement", set.Code, set.Body.String())
	}

	// Team only: binds the key issued before it, at its next request.
	before = calls.Load()
	assertMissing(t, "team binds an older key", chat(older.Secret, "", ""), &calls, before, "X-Gateway-End-User header (required by the team policy)")
	if got := chat(older.Secret, "alice", ""); got.Code != 200 {
		t.Fatal("team requirement met", got.Code, got.Body.String())
	}
	// A YAML key that names the console team is bound by its stored
	// requirement too.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Keys[0].Team = team.ID })
	assertMissing(t, "YAML key of a console team", chat(testToken, "", ""), &calls, calls.Load(), "required by the team policy")
	if got := chat(testToken, "alice", ""); got.Code != 200 {
		t.Fatal("YAML key, team requirement met", got.Code, got.Body.String())
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Keys[0].Team = "" })
	// Both: the union.
	assertMissing(t, "union, end user only", chat(tagged.Secret, "alice", ""), &calls, calls.Load(), "usage tag project (required by the key policy)")
	assertMissing(t, "union, tags only", chat(tagged.Secret, "", `{"project":"apollo"}`), &calls, calls.Load(), "required by the team policy")
	if got := chat(tagged.Secret, "alice", `{"project":"apollo"}`); got.Code != 200 {
		t.Fatal("union met", got.Code, got.Body.String())
	}

	// A key cannot relax its team: clearing its own block leaves the team's.
	if got := request("PUT", "/api/admin/keys/"+tagged.Key.ID+"/require", `{"require":{"end_user":false,"tags":[]},"version":1}`); got.Code != 409 {
		t.Fatal("stale key version", got.Code, got.Body.String())
	}
	cleared := request("PUT", "/api/admin/keys/"+tagged.Key.ID+"/require", `{"require":{"end_user":false,"tags":[]},"version":0}`)
	if cleared.Code != 200 || !strings.Contains(cleared.Body.String(), `"require_version":1`) {
		t.Fatal("key requirement", cleared.Code, cleared.Body.String())
	}
	assertMissing(t, "key relaxing the team", chat(tagged.Secret, "", ""), &calls, calls.Load(), "required by the team policy")
	if got := chat(tagged.Secret, "alice", ""); got.Code != 200 {
		t.Fatal("cleared key tag requirement still applies", got.Code, got.Body.String())
	}

	// A batch line cannot carry an end user, so such a key's batch is refused.
	r := httptest.NewRequest("POST", "/v1/batches", strings.NewReader(`{"input_file_id":"file_x","endpoint":"/v1/chat/completions","completion_window":"24h"}`))
	r.Header.Set("Authorization", "Bearer "+older.Secret)
	r.Header.Set("Content-Type", "application/json")
	batch := httptest.NewRecorder()
	s.Handler().ServeHTTP(batch, r)
	if batch.Code != 400 || !strings.Contains(batch.Body.String(), "batch lines cannot declare") {
		t.Fatal("batch of a key that requires an end user", batch.Code, batch.Body.String())
	}

	// Views: the team's stored requirement, a YAML team's entry; YAML teams
	// are not edited from the API.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.EnsureDeclaredTeams(ctx, []config.Key{{Team: "yaml-team"}}); err != nil {
		t.Fatal(err)
	}
	editLiveConfig(s, func(cfg *config.Config) {
		cfg.TeamRequirements = []config.TeamRequirement{{Team: "yaml-team", Require: config.AttributionRequirement{EndUser: true}}}
	})
	if got := request("PUT", "/api/admin/teams/yaml-team/require", `{"require":{"end_user":false,"tags":[]},"version":0}`); got.Code != 409 || !strings.Contains(got.Body.String(), "yaml_owned") {
		t.Fatal("YAML team edited", got.Code, got.Body.String())
	}
	teams := request("GET", "/api/admin/teams", "")
	if !strings.Contains(teams.Body.String(), `"require":{"end_user":true,"tags":[]}`) || !strings.Contains(teams.Body.String(), `"yaml_require":{"end_user":true,"tags":[]}`) {
		t.Fatal("team views", teams.Body.String())
	}
	keys := request("GET", "/api/admin/keys", "")
	if !strings.Contains(keys.Body.String(), `"require":{"end_user":false,"tags":[]},"require_version":1`) {
		t.Fatal("key views", keys.Body.String())
	}
	page := request("GET", "/api/admin/keys/page?limit=10", "")
	if !strings.Contains(page.Body.String(), `"require_version":1`) {
		t.Fatal("key inventory", page.Code, page.Body.String())
	}
}
