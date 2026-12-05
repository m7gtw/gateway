package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Settle-on-disconnect per key and per alias. End to end against
// PostgreSQL over real connections, as TestStreamSettleOnDisconnectWithPostgres:
// the client reads the first event and closes. The key's value wins over
// the alias's, the alias's over the global flag; an off key cuts the
// provider at once even with the global flag on. The request log row and
// the stream_usage log line name the setting that applied.
func TestStreamSettleOverridesPrecedenceWithPostgres(t *testing.T) {
	type settleCase struct {
		name                string
		overrides, global   bool
		key, alias          string
		settles             bool
		record, value, from string
	}
	cases := []settleCase{
		{name: "key on, global off", overrides: true, key: "on", settles: true, record: "on:key"},
		{name: "key off, global on", overrides: true, global: true, key: "off", settles: false, record: "off:key"},
		{name: "key off over alias on", overrides: true, key: "off", alias: "on", settles: false, record: "off:key"},
		{name: "key on over alias off", overrides: true, key: "on", alias: "off", settles: true, record: "on:key"},
		{name: "alias on, key inherit", overrides: true, key: "inherit", alias: "on", settles: true, record: "on:alias"},
		{name: "alias off, global on", overrides: true, global: true, alias: "off", settles: false, record: "off:alias"},
		{name: "inherit follows global on", overrides: true, global: true, settles: true, record: "on:global"},
		{name: "overrides flag off ignores key on", key: "on", alias: "on", settles: false, record: "off:global"},
	}
	parts := drainFixtures()["chat"]
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, url := isolatedPostgresStore(t)
			upstream := newDrainUpstream(t, parts, false)
			s, _ := adminFixture(t)
			var logs syncBuffer
			s.log = slog.New(slog.NewJSONHandler(&logs, nil))
			s.base.Providers[0].ID = "provider"
			s.base.Models[0].Targets[0].Provider = "provider"
			s.base.Providers[0].Protocol = "openai"
			s.base.Providers[0].BaseURL = upstream.srv.URL + "/v1"
			s.base.Models[0].Capabilities = []string{"chat"}
			s.base.Models[0].Targets[0].Paths = map[string]string{"chat": "/chat"}
			s.base.Models[0].StreamSettleOnDisconnect = tc.alias
			s.base.Keys[0].Scopes = []string{"route:*"}
			s.base.Keys[0].StreamSettleOnDisconnect = tc.key
			for _, flag := range []string{"budget_limits", "tpm_limits", "durable_usage", "quota_streaming", "stream_usage", "usage_analytics"} {
				s.base.Features[flag] = true
			}
			s.base.Features[streamSettleOnDisconnectFlag] = tc.global
			s.base.Features[config.StreamSettleOverridesFlag] = tc.overrides
			s.base.Storage.DatabaseURLEnv = "TEST_STREAM_SETTLE_DB"
			t.Setenv("TEST_STREAM_SETTLE_DB", url)
			s.base.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "team_limit", Subject: "team", SubjectID: "platform", TPM: 100000, BudgetUSD: "1", BudgetPeriod: "day"}}, Rates: []config.QuotaRate{{ProviderID: "provider", Model: "upstream-model", Connection: config.QuotaConnection(s.base.Providers[0]), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "settle_v1"}}}
			if err := s.base.Validate(); err != nil {
				t.Fatal(err)
			}
			s.SetStore(db, 0)
			if err := db.EnsureDeclaredTeams(context.Background(), s.base.Keys); err != nil {
				t.Fatal(err)
			}
			if err := s.RefreshControl(context.Background()); err != nil {
				t.Fatal(err)
			}
			gateway := httptest.NewServer(s.Handler())
			defer gateway.Close()
			ctx, hangUp := context.WithCancel(context.Background())
			defer hangUp()
			req, _ := http.NewRequestWithContext(ctx, "POST", gateway.URL+"/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}],"max_tokens":8,"stream":true,"stream_options":{"include_usage":true}}`))
			req.Header.Set("Authorization", "Bearer "+testToken)
			req.Header.Set("Content-Type", "application/json")
			client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != 200 {
				raw, _ := io.ReadAll(resp.Body)
				t.Fatalf("status %d %s", resp.StatusCode, raw)
			}
			<-upstream.first
			if _, err := resp.Body.Read(make([]byte, 64)); err != nil {
				t.Fatal(err)
			}
			hangUp()
			resp.Body.Close()
			close(upstream.left)
			var completed bool
			select {
			case completed = <-upstream.finished:
			case <-time.After(10 * time.Second):
				t.Fatal("the provider call never ended")
			}
			if completed != tc.settles {
				t.Fatalf("provider answer read to its end: %v, want %v", completed, tc.settles)
			}
			want := "unknown"
			if tc.settles {
				want = "settled"
			}
			var ledger []store.QuotaReservation
			deadline := time.Now().Add(10 * time.Second)
			for {
				ledger, err = db.QuotaLedger(context.Background(), 10, 0)
				if err != nil {
					t.Fatal(err)
				}
				if len(ledger) == 1 && ledger[0].State == want || time.Now().After(deadline) {
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
			if len(ledger) != 1 || ledger[0].State != want {
				t.Fatalf("ledger %+v", ledger)
			}
			conn, err := pgx.Connect(context.Background(), url)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(context.Background())
			var recorded string
			for deadline := time.Now().Add(10 * time.Second); ; {
				err = conn.QueryRow(context.Background(), `SELECT coalesce(stream_settle,'') FROM gateway_usage_events ORDER BY id DESC LIMIT 1`).Scan(&recorded)
				if err == nil || time.Now().After(deadline) {
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
			if err != nil || recorded != tc.record {
				t.Fatalf("request log stream_settle %q (%v), want %q", recorded, err, tc.record)
			}
			value, from, _ := strings.Cut(tc.record, ":")
			var line struct {
				Settle struct{ Value, Source string } `json:"settle_on_disconnect"`
			}
			found := false
			for deadline := time.Now().Add(5 * time.Second); !found && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
				for _, raw := range strings.Split(logs.String(), "\n") {
					if strings.Contains(raw, `"msg":"stream_usage"`) && json.Unmarshal([]byte(raw), &line) == nil {
						found = true
					}
				}
			}
			if !found || line.Settle.Value != value || line.Settle.Source != from {
				t.Fatalf("stream_usage line settle %+v (found %v), want %s from %s", line.Settle, found, value, from)
			}
		})
	}
}

// A managed key's override: versioned and audited, read by the same query
// that authenticates the key (bearer and JWT), YAML keys read-only, and a
// team administrator sees and changes only keys of the teams it
// administers; a key of another team answers 404 as if it did not exist.
func TestKeyStreamSettleOverrideAPIWithPostgres(t *testing.T) {
	s, db, admin := ownershipFixture(t, "http://localhost:1/v1")
	defer s.CloseIdleConnections()
	ctx := context.Background()
	digest := sha256.Sum256([]byte("declared-settle-key"))
	editLiveConfig(s, func(cfg *config.Config) {
		cfg.Keys = append(s.config.Load().Keys, config.Key{ID: "declared", Principal: "declared", Kind: "service_account", SHA256: fmt.Sprintf("%x", digest), Team: "platform", StreamSettleOnDisconnect: "on"})
	})
	csrf := strings.Split(admin, ".")[1]
	request := func(cookie, token, method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, cookie, token, body)
	}
	got := adminGet(s, "/api/v1/admin/keys/declared/stream-settle", admin)
	var view keyStreamSettleView
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &view) != nil || view.Source != "yaml" || view.StreamSettleOnDisconnect != "on" {
		t.Fatal("declared key view", got.Code, got.Body.String())
	}
	if got := request(admin, csrf, "PUT", "/api/v1/admin/keys/declared/stream-settle", `{"version":0,"stream_settle_on_disconnect":"off"}`); got.Code != 409 {
		t.Fatal("declared key became writable", got.Code)
	}
	teams := map[string]store.Team{}
	keys := map[string]store.ManagedKey{}
	secrets := map[string]string{}
	for _, name := range []string{"agents", "others"} {
		var team store.Team
		got := request(admin, csrf, "POST", "/api/v1/admin/teams", fmt.Sprintf(`{"name":"Settle %s"}`, name))
		if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &team) != nil {
			t.Fatal("team create", got.Code)
		}
		teams[name] = team
		var created struct {
			Key    store.ManagedKey `json:"key"`
			Secret string           `json:"secret"`
		}
		got = request(admin, csrf, "POST", "/api/v1/admin/keys", fmt.Sprintf(`{"alias":"%s key","kind":"virtual","principal":"app","team":%q,"allowed_models":["public"],"scopes":["route:chat"]}`, name, team.ID))
		if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &created) != nil {
			t.Fatal("key create", got.Code, got.Body.String())
		}
		keys[name], secrets[name] = created.Key, created.Secret
	}
	path := "/api/v1/admin/keys/" + keys["agents"].ID + "/stream-settle"
	got = adminGet(s, path, admin)
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &view) != nil || view.Source != "console" || view.StreamSettleOnDisconnect != "inherit" || view.Version != 0 || view.Enabled {
		t.Fatal("new key view", got.Code, got.Body.String())
	}
	for _, body := range []string{`{"version":0}`, `{"version":0,"stream_settle_on_disconnect":"yes"}`, `{"version":0,"stream_settle_on_disconnect":""}`, `{"version":-1,"stream_settle_on_disconnect":"on"}`, `{"version":0,"stream_settle_on_disconnect":"on","extra":1}`} {
		if got := request(admin, csrf, "PUT", path, body); got.Code != 400 {
			t.Fatal("invalid body accepted", body, got.Code)
		}
	}
	if got := request(admin, "wrong", "PUT", path, `{"version":0,"stream_settle_on_disconnect":"on"}`); got.Code != 403 {
		t.Fatal("override bypassed CSRF", got.Code)
	}
	if got := request(admin, csrf, "PUT", path, `{"version":0,"stream_settle_on_disconnect":"on"}`); got.Code != 200 {
		t.Fatal("override update", got.Code, got.Body.String())
	}
	if got := request(admin, csrf, "PUT", path, `{"version":0,"stream_settle_on_disconnect":"off"}`); got.Code != 409 {
		t.Fatal("stale version accepted", got.Code)
	}
	keyDigest := sha256.Sum256([]byte(secrets["agents"]))
	for name, lookup := range map[string]func() (*config.Key, error){"bearer": func() (*config.Key, error) { return db.LookupManagedKey(ctx, keyDigest[:]) }, "jwt": func() (*config.Key, error) {
		return db.LookupJWTIdentity(ctx, strings.Repeat("a", 64), "subject", keys["agents"].ID)
	}} {
		k, err := lookup()
		if err != nil || k == nil || k.StreamSettleOnDisconnect != "on" {
			t.Fatal(name, "lookup lost the override", err)
		}
	}
	otherDigest := sha256.Sum256([]byte(secrets["others"]))
	if k, err := db.LookupManagedKey(ctx, otherDigest[:]); err != nil || k == nil || k.StreamSettleOnDisconnect != "" {
		t.Fatal("another key took the override", err)
	}
	var member struct {
		User   store.ConsoleUser `json:"user"`
		Secret string            `json:"secret"`
	}
	got = request(admin, csrf, "POST", "/api/v1/admin/users", fmt.Sprintf(`{"name":"Agents admin","role":"team_admin","team_ids":[%q]}`, teams["agents"].ID))
	if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &member) != nil {
		t.Fatal("team admin create", got.Code)
	}
	login := adminProviderRequest(s, "POST", "/api/v1/admin/login", "", "", fmt.Sprintf(`{"token":%q}`, member.Secret))
	if login.Code != 200 {
		t.Fatal("team admin login", login.Code)
	}
	cookie := login.Result().Cookies()[0].String()
	memberCSRF := strings.Split(cookie, ".")[2]
	// Its own team's key: read and set back to inherit.
	if got := adminGet(s, path, cookie); got.Code != 200 {
		t.Fatal("team admin read", got.Code)
	}
	if got := request(cookie, memberCSRF, "PUT", path, `{"version":1,"stream_settle_on_disconnect":"inherit"}`); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &view) != nil || view.StreamSettleOnDisconnect != "inherit" || view.Version != 2 {
		t.Fatal("team admin update", got.Code, got.Body.String())
	}
	// Another team's key does not exist for it, and a YAML key of another
	// team neither.
	other := "/api/v1/admin/keys/" + keys["others"].ID + "/stream-settle"
	if got := adminGet(s, other, cookie); got.Code != 404 {
		t.Fatal("foreign key visible", got.Code)
	}
	if got := request(cookie, memberCSRF, "PUT", other, `{"version":0,"stream_settle_on_disconnect":"on"}`); got.Code != 404 {
		t.Fatal("foreign key writable", got.Code)
	}
	if got := adminGet(s, "/api/v1/admin/keys/declared/stream-settle", cookie); got.Code != 404 {
		t.Fatal("foreign declared key visible", got.Code)
	}
	if k, err := db.LookupManagedKey(ctx, otherDigest[:]); err != nil || k == nil || k.StreamSettleOnDisconnect != "" {
		t.Fatal("foreign key changed", err)
	}
	// A demoted administrator loses the writer at once.
	if _, err := db.UpdateConsoleUser(ctx, member.User.ID, "Demoted", "team_viewer", []string{teams["agents"].ID}, member.User.Version, "bootstrap_admin", "settle-demote"); err != nil {
		t.Fatal(err)
	}
	if got := request(cookie, memberCSRF, "PUT", path, `{"version":2,"stream_settle_on_disconnect":"on"}`); got.Code != 403 {
		t.Fatal("demoted team admin kept the writer", got.Code)
	}
}
