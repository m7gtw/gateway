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
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
)

// customerFixture is a PostgreSQL gateway with the customer portal, named
// console users and a mock provider that reports 2 input and 1 output
// tokens per answer.
type customerFixture struct {
	s            *Server
	db           *store.Store
	url          string
	cookie, csrf string
	team         string
	calls        *atomic.Int32
	conn         *pgx.Conn
}

func newCustomerFixture(t *testing.T, extra ...string) customerFixture {
	t.Helper()
	db, url := isolatedPostgresStore(t)
	calls := &atomic.Int32{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"` + body.Model + `","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`))
	}))
	t.Cleanup(upstream.Close)
	s, cookie := adminFixture(t)
	s.base.Providers[0].ID = "provider"
	s.base.Providers[0].BaseURL = upstream.URL + "/v1"
	s.base.Models[0].Targets[0].Provider = "provider"
	// A cheaper alias for per-model allowance fallbacks.
	cheap := s.base.Models[0]
	cheap.ID, cheap.Targets = "cheap", []config.Target{{Provider: "provider", Model: "cheap-model"}}
	s.base.Models = append(s.base.Models, cheap)
	s.base.Keys[0].AllowedModels = append(s.base.Keys[0].AllowedModels, "cheap")
	for _, flag := range append([]string{"budget_limits", "tpm_limits", "quota_management", "durable_usage", "usage_analytics", "customer_portal", "customer_portal_credentials", "identity_management", "team_management", "console_users", "team_scoped_console", "team_admin_console", "granular_rbac"}, extra...) {
		s.base.Features[flag] = true
	}
	s.base.Storage.DatabaseURLEnv = "TEST_CUSTOMER_DB"
	t.Setenv("TEST_CUSTOMER_DB", url)
	s.base.Quotas = config.QuotaConfig{Rates: []config.QuotaRate{{ProviderID: "provider", Model: "upstream-model", Connection: config.QuotaConnection(s.base.Providers[0]), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "customer_v1"}, {ProviderID: "provider", Model: "cheap-model", Connection: config.QuotaConnection(s.base.Providers[0]), InputUSDPerMillion: "0.1", OutputUSDPerMillion: "0.1", Revision: "customer_v1"}}}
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
	conn, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return customerFixture{s: s, db: db, url: url, cookie: cookie, csrf: strings.Split(cookie, ".")[1], team: s.base.Keys[0].Team, calls: calls, conn: conn}
}

func (f customerFixture) admin(method, path, body string) *httptest.ResponseRecorder {
	return adminProviderRequest(f.s, method, "/api/v1/admin/customer-portal"+path, f.cookie, f.csrf, body)
}

// bearer calls an admin route with a scoped customer credential.
func credentialCall(s *Server, method, path, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

// newTeam creates an operator team and returns its ID.
func (f customerFixture) newTeam(t *testing.T, name string) string {
	t.Helper()
	w := adminProviderRequest(f.s, "POST", "/api/admin/teams", f.cookie, f.csrf, `{"name":"`+name+`"}`)
	var team store.Team
	if w.Code != 201 && w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &team) != nil || team.ID == "" {
		t.Fatal("team", w.Code, w.Body.String())
	}
	return team.ID
}

func (f customerFixture) credential(t *testing.T, cookie, csrf, team, access string) (string, string) {
	t.Helper()
	w := adminProviderRequest(f.s, "POST", "/api/v1/admin/customer-portal/credentials", cookie, csrf, `{"team":"`+team+`","name":"backend","access":"`+access+`"}`)
	var out struct {
		Credential store.CustomerCredential `json:"credential"`
		Secret     string                   `json:"secret"`
	}
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &out) != nil || !strings.HasPrefix(out.Secret, "gwcp_") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("credential", w.Code, w.Body.String())
	}
	return out.Credential.ID, out.Secret
}

// A team administrator manages only its own team's customers;
// a scoped credential reaches only customer routes of its team, read-only
// when issued so, is audited under its own ID and stops at revocation or
// expiry. Every refusal also holds in the store transaction.
func TestCustomerTeamScopedAdministrationPostgres(t *testing.T) {
	f := newCustomerFixture(t)
	other := f.newTeam(t, "Other team")
	if w := f.admin("PUT", "/organizations/"+other+"/rival", `{"name":"Rival"}`); w.Code != 200 {
		t.Fatal("admin creates in any team", w.Code, w.Body.String())
	}
	_, teamAdmin := namedConsoleUser(t, f.s, f.cookie, f.csrf, "team_admin", f.team)
	taCSRF := strings.Split(strings.SplitN(teamAdmin, "=", 2)[1], ".")[2]
	ta := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(f.s, method, "/api/v1/admin/customer-portal"+path, teamAdmin, taCSRF, body)
	}
	if w := ta("PUT", "/organizations/"+f.team+"/own-co", `{"name":"Own"}`); w.Code != 200 {
		t.Fatal("team admin creates in its team", w.Code, w.Body.String())
	}
	for name, w := range map[string]*httptest.ResponseRecorder{
		"create other":   ta("PUT", "/organizations/"+other+"/x", `{}`),
		"member other":   ta("PUT", "/organizations/"+other+"/rival/members/m", `{}`),
		"delete other":   ta("DELETE", "/organizations/"+other+"/rival?version=1", ``),
		"read other":     ta("GET", "/organizations/"+other+"/rival", ``),
		"usage other":    ta("GET", "/usage?team="+other, ``),
		"list other":     ta("GET", "/organizations?team="+other, ``),
		"cred other":     adminProviderRequest(f.s, "POST", "/api/v1/admin/customer-portal/credentials", teamAdmin, taCSRF, `{"team":"`+other+`","name":"x"}`),
		"creds of other": ta("GET", "/credentials?team="+other, ``),
	} {
		if w.Code != 403 || !strings.Contains(w.Body.String(), "team_forbidden") {
			t.Fatal(name, w.Code, w.Body.String())
		}
	}
	if w := ta("GET", "/organizations", ``); w.Code != 200 || strings.Contains(w.Body.String(), "rival") || !strings.Contains(w.Body.String(), "own-co") {
		t.Fatal("team admin listing must be scoped before the page", w.Code, w.Body.String())
	}
	// The store refuses the same write on its own, whatever the handler did.
	ctx := store.WithAuditActor(context.Background(), "nobody")
	if _, err := f.db.PutCustomerRecord(ctx, store.CustomerRecord{TeamID: other, OrgID: "y", Kind: store.CustomerKindOrg, ID: "y"}, nil, "r"); err != store.ErrTeamForbidden {
		t.Fatal("store must refuse an unknown actor", err)
	}

	credID, manage := f.credential(t, teamAdmin, taCSRF, f.team, "manage")
	_, read := f.credential(t, f.cookie, f.csrf, f.team, "read")
	if w := credentialCall(f.s, "PUT", "/api/v1/admin/customer-portal/organizations/"+f.team+"/own-co/members/alice", manage, `{}`); w.Code != 200 {
		t.Fatal("credential manages its team", w.Code, w.Body.String())
	}
	var actor string
	if err := f.conn.QueryRow(context.Background(), `SELECT actor FROM gateway_control_audit WHERE action='customer.member.put' ORDER BY id DESC LIMIT 1`).Scan(&actor); err != nil || actor != credID {
		t.Fatal("credential write must be audited under its own ID", actor, err)
	}
	for name, w := range map[string]*httptest.ResponseRecorder{
		"other team":       credentialCall(f.s, "PUT", "/api/v1/admin/customer-portal/organizations/"+other+"/rival/members/m", manage, `{}`),
		"other team read":  credentialCall(f.s, "GET", "/api/v1/admin/customer-portal/organizations/"+other+"/rival", manage, ``),
		"read-only writes": credentialCall(f.s, "PUT", "/api/v1/admin/customer-portal/organizations/"+f.team+"/own-co/members/bob", read, `{}`),
	} {
		if w.Code != 403 {
			t.Fatal(name, w.Code, w.Body.String())
		}
	}
	if w := credentialCall(f.s, "GET", "/api/v1/admin/customer-portal/organizations/"+f.team+"/own-co", read, ``); w.Code != 200 {
		t.Fatal("read credential reads", w.Code)
	}
	// Outside the customer routes a credential is no session at all.
	for _, path := range []string{"/api/v1/admin/config", "/api/v1/admin/teams", "/api/v1/admin/customer-portal/credentials"} {
		if w := credentialCall(f.s, "GET", path, manage, ``); w.Code != 401 {
			t.Fatal("credential reached", path, w.Code)
		}
	}
	if w := credentialCall(f.s, "PUT", "/api/v1/admin/customer-portal/trusted-keys/"+f.s.base.Keys[0].ID, manage, `{}`); w.Code != 401 {
		t.Fatal("credential must not change trust", w.Code)
	}
	if w := credentialCall(f.s, "POST", "/api/v1/admin/customer-portal/credentials", manage, `{"team":"`+f.team+`","name":"x"}`); w.Code != 401 {
		t.Fatal("credential must not mint credentials", w.Code)
	}
	if w := credentialCall(f.s, "GET", "/api/v1/admin/customer-portal/organizations", "gwcp_"+strings.Repeat("0", 48), ``); w.Code != 401 {
		t.Fatal("unknown credential", w.Code)
	}
	// Wrong guesses from the same address never lock the right credential
	// out.
	for i := 0; i < 12; i++ {
		credentialCall(f.s, "GET", "/api/v1/admin/customer-portal/organizations", "gwcp_"+strings.Repeat("1", 48), ``)
	}
	if w := credentialCall(f.s, "GET", "/api/v1/admin/customer-portal/organizations", manage, ``); w.Code != 200 {
		t.Fatal("a valid credential was locked out by wrong guesses", w.Code)
	}
	// Revocation takes effect on the next call; the tombstone stays.
	if w := ta("POST", "/credentials/"+credID+"/revoke", ``); w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"revoked"`) {
		t.Fatal("revoke", w.Code, w.Body.String())
	}
	if w := credentialCall(f.s, "GET", "/api/v1/admin/customer-portal/organizations", manage, ``); w.Code != 401 {
		t.Fatal("revoked credential still works", w.Code)
	}
	if _, err := f.db.PutCustomerRecord(store.WithAuditActor(context.Background(), credID), store.CustomerRecord{TeamID: f.team, OrgID: "own-co", Kind: store.CustomerKindMember, ID: "z"}, nil, "r"); err != store.ErrTeamForbidden {
		t.Fatal("store must refuse a revoked credential", err)
	}
	// A credential dies with its issuer's administration of the team:
	// checked live on every use, revoked and audited
	// on the spot, and swept for credentials nobody presents.
	issuerID, issuer := namedConsoleUser(t, f.s, f.cookie, f.csrf, "team_admin", f.team)
	issuerCSRF := strings.Split(strings.SplitN(issuer, "=", 2)[1], ".")[2]
	_, presented := f.credential(t, issuer, issuerCSRF, f.team, "manage")
	idle, _ := f.credential(t, issuer, issuerCSRF, f.team, "manage")
	if w := credentialCall(f.s, "GET", "/api/v1/admin/customer-portal/organizations", presented, ``); w.Code != 200 {
		t.Fatal("live issuer", w.Code)
	}
	if _, err := f.conn.Exec(context.Background(), `DELETE FROM gateway_console_user_teams WHERE user_id=$1`, issuerID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.PutCustomerRecord(store.WithAuditActor(context.Background(), idle), store.CustomerRecord{TeamID: f.team, OrgID: "own-co", Kind: store.CustomerKindMember, ID: "orphan"}, nil, "r"); err != store.ErrTeamForbidden {
		t.Fatal("store must refuse a credential whose issuer left the team", err)
	}
	if w := credentialCall(f.s, "GET", "/api/v1/admin/customer-portal/organizations", presented, ``); w.Code != 401 {
		t.Fatal("credential outlived its issuer's membership", w.Code)
	}
	if n, err := f.db.RevokeOrphanedCustomerCredentials(context.Background(), false); err != nil || n != 1 {
		t.Fatal("sweep must revoke the idle credential", n, err)
	}
	var lost, lostAudit int
	if err := f.conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_customer_credentials WHERE revoked_by='system:issuer-lost'`).Scan(&lost); err != nil || lost != 2 {
		t.Fatal("issuer-lost revocations", lost, err)
	}
	if err := f.conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_control_audit WHERE action='customer.credential.revoke_issuer_lost' AND actor='system:customer-credentials'`).Scan(&lostAudit); err != nil || lostAudit != 2 {
		t.Fatal("issuer-lost audit", lostAudit, err)
	}
	// A disabled or demoted issuer, the same.
	disabledID, disabled := namedConsoleUser(t, f.s, f.cookie, f.csrf, "team_admin", f.team)
	disabledCSRF := strings.Split(strings.SplitN(disabled, "=", 2)[1], ".")[2]
	_, fromDisabled := f.credential(t, disabled, disabledCSRF, f.team, "read")
	_, fromDemoted := f.credential(t, disabled, disabledCSRF, f.team, "read")
	if _, err := f.conn.Exec(context.Background(), `UPDATE gateway_console_users SET role='team_viewer' WHERE id=$1`, disabledID); err != nil {
		t.Fatal(err)
	}
	if w := credentialCall(f.s, "GET", "/api/v1/admin/customer-portal/organizations", fromDemoted, ``); w.Code != 401 {
		t.Fatal("credential outlived its issuer's role", w.Code)
	}
	if _, err := f.conn.Exec(context.Background(), `UPDATE gateway_console_users SET role='team_admin',disabled_at=now() WHERE id=$1`, disabledID); err != nil {
		t.Fatal(err)
	}
	if w := credentialCall(f.s, "GET", "/api/v1/admin/customer-portal/organizations", fromDisabled, ``); w.Code != 401 {
		t.Fatal("credential outlived its disabled issuer", w.Code)
	}
	// Expiry by the database clock.
	if _, err := f.conn.Exec(context.Background(), `UPDATE gateway_customer_credentials SET created_at=now()-interval '2 hours',expires_at=now()-interval '1 hour' WHERE access='read'`); err != nil {
		t.Fatal(err)
	}
	if w := credentialCall(f.s, "GET", "/api/v1/admin/customer-portal/organizations", read, ``); w.Code != 401 {
		t.Fatal("expired credential still works", w.Code)
	}
	if w := ta("GET", "/credentials", ``); w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"expired"`) || strings.Contains(w.Body.String(), "gwcp_") {
		t.Fatal("listing", w.Code, w.Body.String())
	}
	// A team viewer and a viewer cannot issue credentials.
	_, viewer := namedConsoleUser(t, f.s, f.cookie, f.csrf, "viewer")
	vCSRF := strings.Split(strings.SplitN(viewer, "=", 2)[1], ".")[2]
	if w := adminProviderRequest(f.s, "POST", "/api/v1/admin/customer-portal/credentials", viewer, vCSRF, `{"team":"`+f.team+`","name":"x"}`); w.Code != 403 {
		t.Fatal("viewer issued a credential", w.Code)
	}
	// Flag off: credentials are no session and the routes are hidden.
	_, live := f.credential(t, f.cookie, f.csrf, f.team, "manage")
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Features["customer_portal_credentials"] = false })
	if w := credentialCall(f.s, "GET", "/api/v1/admin/customer-portal/organizations", live, ``); w.Code != 401 {
		t.Fatal("flag off must refuse credentials", w.Code)
	}
	if w := ta("GET", "/credentials", ``); w.Code != 404 {
		t.Fatal("flag off must hide credentials", w.Code)
	}
}

// TestCustomerCredentialStorageStallAnswers503Postgres: a scoped customer
// credential whose lookup outlasts its bound answers 503, never the 401 a
// backend reads as a revoked credential; an unknown credential stays 401.
func TestCustomerCredentialStorageStallAnswers503Postgres(t *testing.T) {
	f := newCustomerFixture(t)
	_, secret := f.credential(t, f.cookie, f.csrf, f.team, "read")
	path := "/api/v1/admin/customer-portal/organizations/" + f.team + "/own-co"
	if w := credentialCall(f.s, "GET", path, secret, ``); w.Code != 200 && w.Code != 404 {
		t.Fatal("credential before the stall", w.Code, w.Body.String())
	}
	f.s.databaseBounds.admission.Store(int64(250 * time.Millisecond))
	release := lockTables(t, f.url, "gateway_customer_credentials")
	if w := credentialCall(f.s, "GET", path, secret, ``); w.Code != 503 || !strings.Contains(w.Body.String(), `"storage_unavailable"`) {
		t.Fatalf("stalled credential = %d %s, want 503 storage_unavailable", w.Code, w.Body.String())
	}
	release()
	if w := credentialCall(f.s, "GET", path, "gwcp_"+strings.Repeat("0", 48), ``); w.Code != 401 {
		t.Fatal("unknown credential", w.Code)
	}
	if w := credentialCall(f.s, "GET", path, secret, ``); w.Code != 200 && w.Code != 404 {
		t.Fatal("credential after the stall", w.Code, w.Body.String())
	}
}
