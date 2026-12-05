package gateway

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// An organization exported from one team imports into another
// unchanged (round trip), all or nothing and only into a team the session
// manages; unknown members are registered from the default profile only
// when configured; a member erasure clears it from usage rows, deletes its
// record and is reserved to global administrators.
func TestCustomerImportExportAutoRegisterAndErasurePostgres(t *testing.T) {
	f := newCustomerFixture(t, "end_user_deletion", "customer_self_service")
	other := f.newTeam(t, "Other team")
	doc := `{"format":"customer-portal/v1","team":"ignored","organization":{"id":"acme","name":"Acme","budget_usd":"50","budget_period":"month","profile_id":"starter"},
	 "profiles":[{"id":"starter","budget_usd":"5","model_allowances":[{"model":"public","budget_usd":"1","fallback_model":"cheap"}]}],
	 "teams":[{"id":"eng","name":"Engineering"}],
	 "members":[{"id":"alice","customer_team":"eng"},{"id":"bob","budget_usd":"2","tpm":5000}]}`
	w := f.admin("POST", "/organizations/"+f.team+"/import?mode=create", doc)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"created":5`) {
		t.Fatal("import", w.Code, w.Body.String())
	}
	if w := f.admin("POST", "/organizations/"+f.team+"/import?mode=create", doc); w.Code != 409 {
		t.Fatal("create mode must refuse existing records", w.Code, w.Body.String())
	}
	if w := f.admin("POST", "/organizations/"+f.team+"/import?mode=merge", doc); w.Code != 200 || !strings.Contains(w.Body.String(), `"replaced":5`) {
		t.Fatal("merge", w.Code, w.Body.String())
	}
	bad := strings.Replace(doc, `"id":"bob"`, `"id":"bad/id"`, 1)
	if w := f.admin("POST", "/organizations/"+other+"/import?mode=create", bad); w.Code != 422 {
		t.Fatal("invalid document", w.Code, w.Body.String())
	}
	if w := f.admin("GET", "/organizations/"+other+"/acme", ``); w.Code != 404 {
		t.Fatal("a refused import must write nothing", w.Code)
	}
	exported := f.admin("GET", "/organizations/"+f.team+"/acme/export", ``)
	if exported.Code != 200 {
		t.Fatal("export", exported.Code, exported.Body.String())
	}
	if w := f.admin("POST", "/organizations/"+other+"/import", exported.Body.String()); w.Code != 200 || !strings.Contains(w.Body.String(), `"created":5`) {
		t.Fatal("round trip import", w.Code, w.Body.String())
	}
	normalize := func(raw []byte) string {
		var d store.CustomerExport
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatal(err)
		}
		d.Team, d.ExportedAt = "", time.Time{}
		for _, list := range [][]store.CustomerRecord{{d.Organization}, d.Profiles, d.Teams, d.Members} {
			for i := range list {
				list[i].TeamID = ""
			}
		}
		d.Organization.TeamID = ""
		out, _ := json.Marshal(d)
		return string(out)
	}
	again := f.admin("GET", "/organizations/"+other+"/acme/export", ``)
	if normalize(exported.Body.Bytes()) != normalize(again.Body.Bytes()) {
		t.Fatal("round trip differs", exported.Body.String(), again.Body.String())
	}
	_, teamAdmin := namedConsoleUser(t, f.s, f.cookie, f.csrf, "team_admin", f.team)
	taCSRF := strings.Split(strings.SplitN(teamAdmin, "=", 2)[1], ".")[2]
	if w := adminProviderRequest(f.s, "POST", "/api/v1/admin/customer-portal/organizations/"+other+"/import", teamAdmin, taCSRF, doc); w.Code != 403 {
		t.Fatal("team admin imported into another team", w.Code)
	}
	if w := adminProviderRequest(f.s, "GET", "/api/v1/admin/customer-portal/organizations/"+other+"/acme/export", teamAdmin, "", ""); w.Code != 403 {
		t.Fatal("team admin exported another team", w.Code)
	}

	// Auto-registration: off by default, then from the default profile.
	if w := f.admin("PUT", "/trusted-keys/"+f.s.base.Keys[0].ID, `{}`); w.Code != 200 {
		t.Fatal(w.Code)
	}
	request := `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":8}`
	carol := map[string]string{config.CustomerOrgHeader: "acme", config.CustomerMemberHeader: "carol"}
	if w := customerCall(f.s, testToken, request, carol); w.Code != 422 || !strings.Contains(w.Body.String(), "customer_unknown") {
		t.Fatal("unknown member without auto-registration", w.Code, w.Body.String())
	}
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.CustomerPortal.AutoRegisterMembers = true })
	if w := customerCall(f.s, testToken, request, carol); w.Code != 200 {
		t.Fatal("auto-registered member", w.Code, w.Body.String())
	}
	if w := f.admin("GET", "/organizations/"+f.team+"/acme", ``); !strings.Contains(w.Body.String(), `"id":"carol"`) || !strings.Contains(w.Body.String(), `"profile_id":"starter"`) {
		t.Fatal("registered member must follow the default profile", w.Body.String())
	}
	if w := f.admin("PUT", "/organizations/"+f.team+"/bare", `{}`); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := customerCall(f.s, testToken, request, map[string]string{config.CustomerOrgHeader: "bare", config.CustomerMemberHeader: "dave"}); w.Code != 422 {
		t.Fatal("an organization without a default profile must not register members", w.Code)
	}

	// carol's view link dies with the erasure.
	viewW := f.admin("POST", "/organizations/"+f.team+"/acme/view-tokens", `{"member":"carol"}`)
	var carolView struct {
		Token string `json:"token"`
	}
	if viewW.Code != 201 || json.Unmarshal(viewW.Body.Bytes(), &carolView) != nil {
		t.Fatal("view token", viewW.Code, viewW.Body.String())
	}
	// Erasure of carol, through the end-user deletion API.
	erase := func(cookie, csrf, body string) (int, string) {
		w := adminProviderRequest(f.s, "POST", "/api/v1/admin/end-user-deletions", cookie, csrf, body)
		return w.Code, w.Body.String()
	}
	if code, body := erase(teamAdmin, taCSRF, `{"team":"`+f.team+`","customer_org":"acme","customer_member":"carol","dry_run":true}`); code != 403 {
		t.Fatal("team admin erasure", code, body)
	}
	code, body := erase(f.cookie, f.csrf, `{"team":"`+f.team+`","customer_org":"acme","customer_member":"carol","dry_run":true}`)
	if code != 200 || !strings.Contains(body, `"usage_events":1`) || !strings.Contains(body, `"customer_records":1`) {
		t.Fatal("dry run", code, body)
	}
	if code, _ := erase(f.cookie, f.csrf, `{"team":"`+f.team+`","customer_org":"acme","customer_member":"carol","end_user":"x","confirm":true}`); code != 400 {
		t.Fatal("two subjects accepted", code)
	}
	code, body = erase(f.cookie, f.csrf, `{"team":"`+f.team+`","customer_org":"acme","customer_member":"carol","confirm":true}`)
	if code != 201 || !strings.Contains(body, `"subject":"customer_member"`) || strings.Contains(body, "carol") {
		t.Fatal("erase", code, body)
	}
	var left, bobRows, counters int
	if err := f.conn.QueryRow(context.Background(), `SELECT count(*) FILTER (WHERE customer_member='carol'),count(*) FILTER (WHERE customer_org='acme' AND customer_member IS NULL) FROM gateway_usage_events`).Scan(&left, &bobRows); err != nil || left != 0 || bobRows != 1 {
		t.Fatal("usage rows still name the member", left, bobRows, err)
	}
	if err := f.conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_quota_counters WHERE subject='customer_member' AND subject_id=$1`, f.team+"/acme/carol").Scan(&counters); err != nil || counters == 0 {
		t.Fatal("financial counters are retained", counters, err)
	}
	if w := f.admin("GET", "/organizations/"+f.team+"/acme", ``); strings.Contains(w.Body.String(), `"id":"carol"`) {
		t.Fatal("member record survived erasure")
	}
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.CustomerPortal.AutoRegisterMembers = false })
	if w := customerCall(f.s, testToken, request, carol); w.Code != 422 {
		t.Fatal("an erased member is unknown", w.Code)
	}
	var tokens int
	if err := f.conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_customer_view_tokens WHERE member='carol'`).Scan(&tokens); err != nil || tokens != 0 {
		t.Fatal("the erased member's view link survived", tokens, err)
	}
	// Deleting an organization removes its view links: a later
	// organization reusing the ID never inherits them.
	orgView := f.admin("POST", "/organizations/"+f.team+"/bare/view-tokens", `{}`)
	if orgView.Code != 201 {
		t.Fatal(orgView.Code, orgView.Body.String())
	}
	if w := f.admin("DELETE", "/organizations/"+f.team+"/bare?version=1", ``); w.Code != 204 {
		t.Fatal("delete", w.Code, w.Body.String())
	}
	if err := f.conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_customer_view_tokens WHERE org_id='bare'`).Scan(&tokens); err != nil || tokens != 0 {
		t.Fatal("a deleted organization's view link survived", tokens, err)
	}
}
