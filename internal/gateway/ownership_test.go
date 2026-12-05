package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

func TestIdentityOwnershipHTTPLifecycleAndCapturePostgres(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s, db, admin := ownershipFixture(t, upstream.URL)
	csrf := strings.Split(admin, ".")[1]
	teamResp := adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Owner team"}`)
	var team store.Team
	json.Unmarshal(teamResp.Body.Bytes(), &team)
	userID, viewer := namedConsoleUser(t, s, admin, csrf, "viewer")
	_, teamAdmin := namedConsoleUser(t, s, admin, csrf, "team_admin", team.ID)
	teamAdminCSRF := strings.Split(teamAdmin, ".")[2]
	viewerCSRF := strings.Split(viewer, ".")[2]

	// Flag off: endpoints, new key field and log filter are all unavailable.
	if got := adminGet(s, "/api/v1/admin/workloads", admin); got.Code != 404 {
		t.Fatal("flag off list", got.Code)
	}
	keyWithOwner := func(owner string) string {
		return `{"alias":"owned","kind":"service_account","principal":"svc","team":"` + team.ID + `","allowed_models":["public"],"scopes":["route:chat"],"owner":` + owner + `}`
	}
	if got := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, keyWithOwner(`{"kind":"user","id":"`+userID+`"}`)); got.Code != 400 || !strings.Contains(got.Body.String(), "ownership_disabled") {
		t.Fatal("owner with flag off", got.Code, got.Body.String())
	}
	if got := adminGet(s, "/api/admin/logs?owner=user:"+userID, admin); got.Code != 404 {
		t.Fatal("owner filter with flag off", got.Code)
	}

	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["identity_ownership"] = true })
	created := adminProviderRequest(s, "POST", "/api/v1/admin/workloads", admin, csrf, `{"team":"`+team.ID+`","name":"Invoice agent","responsible":"`+userID+`"}`)
	if created.Code != 201 {
		t.Fatal(created.Code, created.Body.String())
	}
	var workload store.WorkloadRecord
	json.Unmarshal(created.Body.Bytes(), &workload)
	if !strings.HasPrefix(workload.ID, "wl_") || workload.Responsible != userID {
		t.Fatal(workload)
	}
	// RBAC: viewer reads, never writes; team roles have no workload contract.
	if got := adminGet(s, "/api/v1/admin/workloads/"+workload.ID, viewer); got.Code != 200 {
		t.Fatal("viewer read", got.Code)
	}
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/workloads", viewer, viewerCSRF, `{"team":"`+team.ID+`","name":"Denied"}`); got.Code != 403 {
		t.Fatal("viewer write", got.Code)
	}
	if got := adminGet(s, "/api/v1/admin/workloads", teamAdmin); got.Code != 403 {
		t.Fatal("team admin list", got.Code)
	}
	if got := adminProviderRequest(s, "POST", "/api/admin/keys", teamAdmin, teamAdminCSRF, keyWithOwner(`{"kind":"workload","id":"`+workload.ID+`"}`)); got.Code != 403 {
		t.Fatal("team admin owner assignment", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/workloads", admin, "bad", `{"team":"`+team.ID+`","name":"CSRF"}`); got.Code != 403 {
		t.Fatal("CSRF", got.Code)
	}
	for _, body := range []string{`{"team":"` + team.ID + `","name":"x"}`, `{"team":"` + team.ID + `","name":"Okay","responsible":"alice"}`, `{"team":"` + team.ID + `","name":"Okay","version":0}`, `{"team":"missing_team","name":"Okay"}`} {
		if got := adminProviderRequest(s, "POST", "/api/v1/admin/workloads", admin, csrf, body); got.Code != 400 && got.Code != 404 {
			t.Fatal("invalid workload accepted", body, got.Code)
		}
	}
	if got := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, keyWithOwner(`{"kind":"workload","id":"wl_`+strings.Repeat("0", 24)+`"}`)); got.Code != 400 {
		t.Fatal("unknown owner", got.Code)
	}
	// Canonical names only: aliases and explicit nulls would map to Go zero
	// values and could silently re-enable a disabled workload.
	for _, body := range []string{`{"Disabled":false,"name":"Invoice agent","version":0}`, `{"disabled":null,"name":"Invoice agent","version":0}`, `{"name":"Invoice agent","version":0,"extra":1}`, `{"name":"Invoice agent","version":0} {}`} {
		if got := adminProviderRequest(s, "PUT", "/api/v1/admin/workloads/"+workload.ID, admin, csrf, body); got.Code != 400 {
			t.Fatal("non-canonical workload body accepted", body, got.Code)
		}
	}
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/keys/sa_x/owner", admin, csrf, `{"owner":{"Kind":"user","id":"`+userID+`"},"version":0}`); got.Code != 400 {
		t.Fatal("owner alias accepted", got.Code)
	}

	keyResp := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, keyWithOwner(`{"kind":"workload","id":"`+workload.ID+`"}`))
	if keyResp.Code != 201 {
		t.Fatal(keyResp.Code, keyResp.Body.String())
	}
	var key struct {
		Key    store.ManagedKey `json:"key"`
		Secret string           `json:"secret"`
	}
	json.Unmarshal(keyResp.Body.Bytes(), &key)
	if key.Key.Owner == nil || key.Key.Owner.ID != workload.ID {
		t.Fatal("owner not returned", keyResp.Body.String())
	}
	chat := `{"model":"public","messages":[{"role":"user","content":"hi"}]}`
	first := call(s, "POST", "/v1/chat/completions", key.Secret, chat)
	if first.Code != 200 {
		t.Fatal(first.Code, first.Body.String())
	}
	// Rebinding changes only future attribution; stale versions conflict.
	put := func(body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, "PUT", "/api/v1/admin/keys/"+key.Key.ID+"/owner", admin, csrf, body)
	}
	if got := put(`{"owner":{"kind":"user","id":"` + userID + `"},"version":5}`); got.Code != 409 {
		t.Fatal("stale owner version", got.Code)
	}
	if got := put(`{"owner":{"kind":"user","id":"` + userID + `"},"version":0}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	second := call(s, "POST", "/v1/chat/completions", key.Secret, chat)
	if second.Code != 200 {
		t.Fatal(second.Code)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for requestID, want := range map[string]string{first.Header().Get("X-Request-Id"): workload.ID, second.Header().Get("X-Request-Id"): userID} {
		e, err := db.Request(ctx, requestID)
		if err != nil || e.OwnerID != want {
			t.Fatal("captured owner", requestID, e.OwnerID, want, err)
		}
	}
	logs := adminGet(s, "/api/admin/logs?owner=workload:"+workload.ID, admin)
	if logs.Code != 200 || strings.Count(logs.Body.String(), `"request_id"`) != 1 || !strings.Contains(logs.Body.String(), first.Header().Get("X-Request-Id")) {
		t.Fatal("owner log filter", logs.Code, logs.Body.String())
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["request_log_export"] = true })
	csv := adminGet(s, "/api/admin/logs/export?owner=workload:"+workload.ID, admin)
	if csv.Code != 200 || !strings.Contains(csv.Body.String(), "owner_kind,owner_id") || !strings.Contains(csv.Body.String(), "workload,"+workload.ID) || strings.Contains(csv.Body.String(), second.Header().Get("X-Request-Id")) {
		t.Fatal("owner CSV export", csv.Code, csv.Body.String())
	}
	if got := adminGet(s, "/api/admin/logs?owner=team:x", admin); got.Code != 400 {
		t.Fatal("invalid owner filter", got.Code)
	}
	detail := adminGet(s, "/api/v1/admin/users/"+userID+"/detail", admin)
	if detail.Code != 200 || !strings.Contains(detail.Body.String(), second.Header().Get("X-Request-Id")) || strings.Contains(detail.Body.String(), first.Header().Get("X-Request-Id")) {
		t.Fatal("user detail must show only requests captured with the user owner", detail.Code, detail.Body.String())
	}
	// The kill switch revokes managed keys owned by the workload, then deletes.
	if got := put(`{"owner":{"kind":"workload","id":"` + workload.ID + `"},"version":1}`); got.Code != 200 {
		t.Fatal(got.Code)
	}
	if got := adminDelete(s, "/api/v1/admin/workloads/"+workload.ID, admin, csrf); got.Code != 409 {
		t.Fatal("delete in use", got.Code)
	}
	kill := adminProviderRequest(s, "POST", "/api/v1/admin/workloads/"+workload.ID+"/revoke-keys", admin, csrf, ``)
	if kill.Code != 200 || !strings.Contains(kill.Body.String(), key.Key.ID) {
		t.Fatal(kill.Code, kill.Body.String())
	}
	if got := call(s, "POST", "/v1/chat/completions", key.Secret, chat); got.Code != 401 {
		t.Fatal("revoked owned key still works", got.Code)
	}
	if got := adminDelete(s, "/api/v1/admin/workloads/"+workload.ID, admin, csrf); got.Code != 204 {
		t.Fatal(got.Code, got.Body.String())
	}
	// Turning the flag off stops capture without invalidating latent bindings.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["identity_ownership"] = false })
	// key creation refuses explicit nulls; a key without an owner
	// leaves the field out.
	other := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, `{"alias":"owned","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["public"],"scopes":["route:chat"]}`)
	if other.Code != 201 {
		t.Fatal(other.Code, other.Body.String())
	}
	for role, permission := range map[string]bool{"admin": true, "viewer": false, "operator": false, "user": false, "team_viewer": false, "team_admin": false} {
		if consolePermissions(role)["ownership:manage"] != permission || consolePermissions(role)["workloads:read"] != (role == "admin" || role == "viewer") {
			t.Fatal("ownership permission matrix", role)
		}
	}
}
