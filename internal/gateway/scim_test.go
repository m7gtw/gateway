package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/corekit"
)

func TestSCIMProvisioningWithPostgres(t *testing.T) {
	s, db, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	const token = "scim_provisioning_token_with_entropy"
	hash := sha256.Sum256([]byte(token))
	t.Setenv("TEST_SCIM_HASH", hex.EncodeToString(hash[:]))
	if w := gatewaytest.SCIMRequest(s, "GET", "/scim/v2/Users", token, ""); w.Code != 404 {
		t.Fatalf("disabled flag must hide SCIM: %d", w.Code)
	}
	c := s.config.Load()
	c.Admin.SCIMSHA256Env = "TEST_SCIM_HASH"
	c.Features["scim"], c.Features["granular_rbac"] = true, true
	for _, bad := range []string{"", "wrong", "gw_admin_test_token_with_enough_entropy"} {
		if w := gatewaytest.SCIMRequest(s, "GET", "/scim/v2/Users", bad, ""); w.Code != 401 || !strings.Contains(w.Body.String(), "scim:api:messages:2.0:Error") {
			t.Fatalf("token %q must be refused: %d %s", bad, w.Code, w.Body)
		}
	}
	if w := gatewaytest.SCIMRequest(s, "GET", "/scim/v2/ServiceProviderConfig", token, ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"patch":{"supported":true}`) {
		t.Fatal(w.Code, w.Body)
	}
	created := gatewaytest.SCIMRequest(s, "POST", "/scim/v2/Users", token, `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"ana@example.com","externalId":"idp-sub-ana","active":true,"roles":[{"value":"admin"}],"groups":[{"value":"platform"}]}`)
	if created.Code != 201 || created.Header().Get("Location") == "" {
		t.Fatal(created.Code, created.Body)
	}
	var user struct {
		ID     string `json:"id"`
		Active bool   `json:"active"`
	}
	json.Unmarshal(created.Body.Bytes(), &user)
	console, err := db.GetActiveConsoleUser(context.Background(), user.ID)
	if err != nil || console.Role != "user" || len(console.TeamIDs) != 0 || !user.Active {
		t.Fatalf("SCIM must create an active minimal user without teams: %+v %v", console, err)
	}
	if id, err := db.SCIMUserIDByExternalID(context.Background(), "idp-sub-ana"); err != nil || id != user.ID {
		t.Fatalf("externalId link missing: %q %v", id, err)
	}
	if w := gatewaytest.SCIMRequest(s, "POST", "/scim/v2/Users", token, `{"userName":"ana@example.com"}`); w.Code != 409 || !strings.Contains(w.Body.String(), "uniqueness") {
		t.Fatalf("replayed create must conflict: %d %s", w.Code, w.Body)
	}
	if w := gatewaytest.SCIMRequest(s, "POST", "/scim/v2/Users", token, `{"userName":"other@example.com","externalId":"idp-sub-ana"}`); w.Code != 409 {
		t.Fatalf("reused externalId must conflict: %d", w.Code)
	}
	if w := gatewaytest.SCIMRequest(s, "POST", "/scim/v2/Users", token, `{"userName":" padded"}`); w.Code != 400 {
		t.Fatalf("invalid userName accepted: %d", w.Code)
	}
	list := gatewaytest.SCIMRequest(s, "GET", `/scim/v2/Users?filter=userName+eq+%22ana@example.com%22`, token, "")
	if list.Code != 200 || !strings.Contains(list.Body.String(), `"totalResults":1`) {
		t.Fatal(list.Code, list.Body)
	}
	if w := gatewaytest.SCIMRequest(s, "GET", `/scim/v2/Users?filter=externalId+eq+%22nobody%22`, token, ""); !strings.Contains(w.Body.String(), `"totalResults":0`) {
		t.Fatal(w.Body)
	}
	if w := gatewaytest.SCIMRequest(s, "GET", `/scim/v2/Users?filter=userName+co+%22ana%22`, token, ""); w.Code != 400 || !strings.Contains(w.Body.String(), "invalidFilter") {
		t.Fatalf("unsupported filter must not match everyone: %d %s", w.Code, w.Body)
	}
	// Both the plain list and the paginated inventory feed the same row.
	for _, path := range []string{"/api/admin/users", "/api/admin/users/page?limit=25&offset=0&sort=created_at&order=desc"} {
		if users := adminProviderRequest(s, "GET", path, admin, csrf, ""); !strings.Contains(users.Body.String(), `"provisioning":"scim"`) {
			t.Fatalf("%s must show who owns the lifecycle: %s", path, users.Body)
		}
	}
	// Profile attributes are dropped: none of them can grant a role.
	if w := gatewaytest.SCIMRequest(s, "PATCH", "/scim/v2/Users/"+user.ID, token, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","value":{"title":"admin","roles":[{"value":"admin"}]}}]}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"active":true`) {
		t.Fatal(w.Code, w.Body)
	}
	if console, _ = db.GetActiveConsoleUser(context.Background(), user.ID); console.Role != "user" {
		t.Fatalf("PATCH changed the role: %s", console.Role)
	}
	if w := gatewaytest.SCIMRequest(s, "PATCH", "/scim/v2/Users/"+user.ID, token, `{"Operations":[{"op":"remove","path":"active"}]}`); w.Code != 400 {
		t.Fatalf("remove must be refused: %d", w.Code)
	}
	// Entra ID sends booleans as strings.
	if w := gatewaytest.SCIMRequest(s, "PATCH", "/scim/v2/Users/"+user.ID, token, `{"Operations":[{"op":"Replace","path":"active","value":"False"}]}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"active":false`) {
		t.Fatal(w.Code, w.Body)
	}
	if _, err = db.GetActiveConsoleUser(context.Background(), user.ID); err == nil {
		t.Fatal("disabled SCIM user is still active")
	}
	// Entra ID and Okta reactivate the same resource.
	if w := gatewaytest.SCIMRequest(s, "PATCH", "/scim/v2/Users/"+user.ID, token, `{"Operations":[{"op":"replace","path":"active","value":true}]}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"active":true`) {
		t.Fatalf("SCIM must undo its own disable: %d %s", w.Code, w.Body)
	}
	if w := gatewaytest.SCIMRequest(s, "PATCH", "/scim/v2/Users/"+user.ID, token, `{"Operations":[{"op":"replace","path":"active","value":false}]}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	if w := gatewaytest.SCIMRequest(s, "PUT", "/scim/v2/Users/"+user.ID, token, `{"userName":"renamed@example.com","active":false}`); w.Code != 400 {
		t.Fatalf("userName must be immutable: %d", w.Code)
	}
	second := gatewaytest.SCIMRequest(s, "POST", "/scim/v2/Users", token, `{"userName":"bia@example.com"}`)
	var bia struct{ ID string }
	json.Unmarshal(second.Body.Bytes(), &bia)
	if w := gatewaytest.SCIMRequest(s, "DELETE", "/scim/v2/Users/"+bia.ID, token, ""); w.Code != 204 {
		t.Fatal(w.Code, w.Body)
	}
	if w := gatewaytest.SCIMRequest(s, "DELETE", "/scim/v2/Users/"+bia.ID, token, ""); w.Code != 204 {
		t.Fatalf("DELETE must be idempotent: %d", w.Code)
	}
	if w := gatewaytest.SCIMRequest(s, "GET", "/scim/v2/Users/usr_missing", token, ""); w.Code != 404 {
		t.Fatal(w.Code)
	}
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var audits int
	if err = conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_identity_audit WHERE actor='scim' AND action IN ('console_user.create','console_user.disable')`).Scan(&audits); err != nil || audits != 5 {
		t.Fatalf("SCIM audit rows = %d, %v", audits, err)
	}
	page := gatewaytest.SCIMRequest(s, "GET", "/scim/v2/Users?startIndex=2&count=1", token, "")
	if !strings.Contains(page.Body.String(), `"totalResults":2`) || !strings.Contains(page.Body.String(), `"itemsPerPage":1`) || !strings.Contains(page.Body.String(), "bia@example.com") {
		t.Fatal(page.Body)
	}
}

// The IdP undoes only its own disable; role, teams and owned keys
// come back, while sessions from before the disable, keys an administrator
// revoked and users an administrator disabled stay dead.
func TestSCIMReactivationRestoresOnlyWhatSCIMDisabledPostgres(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s, db, admin := ownershipFixture(t, upstream.URL)
	csrf := strings.Split(admin, ".")[1]
	const token = "scim_reactivation_token_with_entropy"
	hash := sha256.Sum256([]byte(token))
	t.Setenv("TEST_SCIM_HASH", hex.EncodeToString(hash[:]))
	c := s.config.Load()
	c.Admin.SCIMSHA256Env = "TEST_SCIM_HASH"
	for _, flag := range []string{"scim", "granular_rbac", "identity_ownership"} {
		c.Features[flag] = true
	}
	ctx := context.Background()
	var team store.Team
	json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"IdP team"}`).Body.Bytes(), &team)
	provision := func(name string) string {
		t.Helper()
		w := gatewaytest.SCIMRequest(s, "POST", "/scim/v2/Users", token, `{"userName":"`+name+`","externalId":"sub-`+name+`"}`)
		var u struct{ ID string }
		json.Unmarshal(w.Body.Bytes(), &u)
		if w.Code != 201 {
			t.Fatal(w.Code, w.Body)
		}
		// The administrator, never the IdP, grants the team.
		if got := adminProviderRequest(s, "PUT", "/api/admin/users/"+u.ID, admin, csrf, `{"name":"`+name+`","role":"user","team_ids":["`+team.ID+`"],"version":0}`); got.Code != 200 {
			t.Fatal(got.Code, got.Body)
		}
		return u.ID
	}
	ana := provision("ana")
	ownedKey := func() (string, string) {
		t.Helper()
		w := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, `{"alias":"ana-key","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["public"],"scopes":["route:chat"],"owner":{"kind":"user","id":"`+ana+`"}}`)
		var k struct {
			Key    store.ManagedKey `json:"key"`
			Secret string           `json:"secret"`
		}
		json.Unmarshal(w.Body.Bytes(), &k)
		if w.Code != 201 {
			t.Fatal(w.Code, w.Body)
		}
		return k.Key.ID, k.Secret
	}
	_, keep := ownedKey()
	revokedID, revoked := ownedKey()
	if got := adminProviderRequest(s, "POST", "/api/admin/keys/"+revokedID+"/revoke", admin, csrf, ""); got.Code != 200 && got.Code != 204 {
		t.Fatal("admin revoke", got.Code, got.Body)
	}
	chat := `{"model":"public","messages":[{"role":"user","content":"hi"}]}`
	session := func(expiry int64) string {
		payload := fmt.Sprintf("%d.%s.%s", expiry, ana, "csrf-"+corekit.RandomHex(8))
		return adminCookie + "=" + s.signSession(payload, c)
	}
	before := session(time.Now().Add(8 * time.Hour).Unix())
	if got := adminGet(s, "/api/admin/session", before); got.Code != 200 {
		t.Fatal("session before disable", got.Code, got.Body)
	}
	if got := call(s, "POST", "/v1/chat/completions", keep, chat); got.Code != 200 {
		t.Fatal("owned key before disable", got.Code)
	}
	patch := func(id, active string) *httptest.ResponseRecorder {
		return gatewaytest.SCIMRequest(s, "PATCH", "/scim/v2/Users/"+id, token, `{"Operations":[{"op":"replace","path":"active","value":`+active+`}]}`)
	}
	if got := patch(ana, "false"); got.Code != 200 {
		t.Fatal(got.Code, got.Body)
	}
	if got := call(s, "POST", "/v1/chat/completions", keep, chat); got.Code != 401 {
		t.Fatal("key owned by a SCIM-disabled user must be refused", got.Code)
	}
	if got := adminGet(s, "/api/admin/session", before); got.Code == 200 {
		t.Fatal("session survived the disable")
	}
	// A replay without the provisioning token changes nothing.
	if got := gatewaytest.SCIMRequest(s, "PATCH", "/scim/v2/Users/"+ana, "forged", `{"Operations":[{"op":"replace","path":"active","value":true}]}`); got.Code != 401 {
		t.Fatal("forged reactivation", got.Code)
	}
	if got := patch(ana, "true"); got.Code != 200 || !strings.Contains(got.Body.String(), `"active":true`) {
		t.Fatal(got.Code, got.Body)
	}
	user, err := db.GetActiveConsoleUser(ctx, ana)
	if err != nil || user.Role != "user" || len(user.TeamIDs) != 1 || user.TeamIDs[0] != team.ID {
		t.Fatalf("role and team must come back: %+v %v", user, err)
	}
	if got := call(s, "POST", "/v1/chat/completions", keep, chat); got.Code != 200 {
		t.Fatal("owned key must work again", got.Code)
	}
	if got := call(s, "POST", "/v1/chat/completions", revoked, chat); got.Code != 401 {
		t.Fatal("an administrator's revocation must survive the reactivation", got.Code)
	}
	if got := adminGet(s, "/api/admin/session", before); got.Code == 200 {
		t.Fatal("a cookie issued before the disable must stay dead")
	}
	// A fresh sign-in after the reactivation works. Expiry is pushed 30s so its
	// derived issue time is clearly after the disable despite second rounding.
	if got := adminGet(s, "/api/admin/session", session(time.Now().Add(8*time.Hour).Unix()+30)); got.Code != 200 {
		t.Fatal("new session after reactivation", got.Code, got.Body)
	}
	// Disabling the owner from the console blocks the key too; only the
	// origin of the disable decides who may undo it.
	if got := adminProviderRequest(s, "DELETE", "/api/admin/users/"+ana, admin, csrf, ""); got.Code != 200 && got.Code != 204 {
		t.Fatal("console disable of ana", got.Code, got.Body)
	}
	if got := call(s, "POST", "/v1/chat/completions", keep, chat); got.Code != 401 {
		t.Fatal("key owned by a console-disabled user must be refused", got.Code)
	}
	if got := patch(ana, "true"); got.Code != 400 {
		t.Fatal("IdP undid a console disable", got.Code, got.Body)
	}
	// A console administrator's disable is not the IdP's to undo.
	bia := provision("bia")
	if got := adminProviderRequest(s, "DELETE", "/api/admin/users/"+bia, admin, csrf, ""); got.Code != 200 && got.Code != 204 {
		t.Fatal("console disable", got.Code, got.Body)
	}
	if got := patch(bia, "true"); got.Code != 400 || !strings.Contains(got.Body.String(), "console administrator") {
		t.Fatal("IdP reactivated a console disable", got.Code, got.Body)
	}
	if _, err := db.GetActiveConsoleUser(ctx, bia); err == nil {
		t.Fatal("console-disabled user is active")
	}
	conn, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var reactivations int
	if err = conn.QueryRow(ctx, `SELECT count(*) FROM gateway_identity_audit WHERE action='console_user.reactivate' AND actor='scim'`).Scan(&reactivations); err != nil || reactivations != 1 {
		t.Fatalf("reactivation audit = %d, %v", reactivations, err)
	}
}
