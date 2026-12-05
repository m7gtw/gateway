package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func multiBudgetMembers(t *testing.T, w *httptest.ResponseRecorder) []string {
	t.Helper()
	var detail store.CustomerOrganizationDetail
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &detail) != nil {
		t.Fatal(w.Code, w.Body.String())
	}
	ids := []string{}
	for _, m := range detail.Members {
		ids = append(ids, m.ID)
	}
	return ids
}

// Through the HTTP surface: budget windows behind their flag (writes
// and requests), the refusal naming the window, usage by model, member
// search and sort, and another team's administrator kept out of all of it.
func TestCustomerWindowsEndToEndWithPostgres(t *testing.T) {
	f := newCustomerFixture(t)
	// The scenario counts requests against a day window of the database
	// clock.
	var left float64
	if err := f.conn.QueryRow(context.Background(), `SELECT extract(epoch FROM (date_trunc('day',clock_timestamp() AT TIME ZONE 'UTC')+interval '1 day')-(clock_timestamp() AT TIME ZONE 'UTC'))`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left < 120 {
		t.Skip("within two minutes of UTC midnight: the day window would change under the scenario")
	}
	request := `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":8}`
	if w := f.admin("PUT", "/trusted-keys/"+f.s.base.Keys[0].ID, `{"require_identity":false}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	org := "/organizations/" + f.team + "/acme"
	if w := f.admin("PUT", org, `{"name":"Acme"}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	// What one request reserves, measured on a member with room: the day
	// window below is that plus 0.000004 USD (rounded up to six places), so
	// it admits two requests (each settles at 0.000003 USD) and refuses
	// the third.
	if w := f.admin("PUT", org+"/members/probe", `{"budget_usd":"3"}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := customerCall(f.s, testToken, request, map[string]string{config.CustomerOrgHeader: "acme", config.CustomerMemberHeader: "probe"}); w.Code != 200 {
		t.Fatal("probe", w.Code, w.Body.String())
	}
	var reserved int64
	if err := f.conn.QueryRow(context.Background(), `SELECT reserved_units FROM gateway_quota_reservations ORDER BY created_at DESC LIMIT 1`).Scan(&reserved); err != nil || reserved <= 0 {
		t.Fatal(reserved, err)
	}
	dayUnits := (reserved+999_999)/1_000_000*1_000_000 + 4_000_000
	dayUSD := config.QuotaUSD(dayUnits)
	windows := `{"name":"Alice","budgets":[{"budget_usd":"1","budget_period":"month"},{"budget_usd":"` + dayUSD + `","budget_period":"day"}]}`
	// Several windows need the flag; one window (either spelling) does not.
	if w := f.admin("PUT", org+"/members/alice", windows); w.Code != 422 || !strings.Contains(w.Body.String(), "customer_budget_windows") {
		t.Fatal("windows with the flag off", w.Code, w.Body.String())
	}
	if w := f.admin("PUT", org+"/members/zoe", `{"name":"Zoe","budgets":[{"budget_usd":"3","budget_period":"month"}]}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"budget_usd":"3"`) {
		t.Fatal("one window", w.Code, w.Body.String())
	}
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Features["customer_budget_windows"] = true })
	for name, body := range map[string]string{
		"duplicate period": `{"budgets":[{"budget_usd":"1","budget_period":"day"},{"budget_usd":"2","budget_period":"day"}]}`,
		"five windows":     `{"budgets":[{"budget_usd":"1","budget_period":"day"},{"budget_usd":"1","budget_period":"month"},{"budget_usd":"1","budget_period":"week"},{"budget_usd":"1","budget_period":"quarter"},{"budget_usd":"1","budget_period":"year"}]}`,
	} {
		if w := f.admin("PUT", org+"/members/bad", body); w.Code != 422 {
			t.Fatal(name, w.Code, w.Body.String())
		}
	}
	// week needs calendar_budget_periods, exactly as a single budget does.
	if w := f.admin("PUT", org+"/members/bad", `{"budgets":[{"budget_usd":"1","budget_period":"day"},{"budget_usd":"2","budget_period":"week"}]}`); w.Code != 422 || !strings.Contains(w.Body.String(), "calendar_budget_periods") {
		t.Fatal("period flag", w.Code, w.Body.String())
	}
	created := f.admin("PUT", org+"/members/alice", windows)
	if created.Code != 200 || !strings.Contains(created.Body.String(), `"budgets":[{"budget_usd":"`+dayUSD+`","budget_period":"day"},{"budget_usd":"1","budget_period":"month"}]`) || !strings.Contains(created.Body.String(), `"budget_period":"day"`) {
		t.Fatal("create", created.Code, created.Body.String())
	}
	alice := map[string]string{config.CustomerOrgHeader: "acme", config.CustomerMemberHeader: "alice"}
	// The day window runs out first and the refusal names it.
	admitted := 0
	var refusal *httptest.ResponseRecorder
	for i := 0; i < 60; i++ {
		w := customerCall(f.s, testToken, request, alice)
		if w.Code == 200 {
			admitted++
			continue
		}
		refusal = w
		break
	}
	if admitted != 2 || refusal == nil || refusal.Code != 429 || refusal.Header().Get("X-Gateway-Quota-Policy") != "customer:member:day" || refusal.Header().Get("X-Gateway-Quota-Dimension") != "day" || !strings.Contains(refusal.Body.String(), "customer:member:day") {
		t.Fatal("day window refusal", admitted, refusal)
	}
	calls := f.calls.Load()
	var day, month int64
	if err := f.conn.QueryRow(context.Background(), `SELECT coalesce(sum(used) FILTER (WHERE dimension='day'),0),coalesce(sum(used) FILTER (WHERE dimension='month'),0) FROM gateway_quota_counters WHERE subject='customer_member' AND subject_id=$1`, f.team+"/acme/alice").Scan(&day, &month); err != nil || day != month || day > dayUnits || day != int64(admitted)*3_000_000 {
		t.Fatal("both windows hold the settled spend, under the day ceiling", day, month, admitted, err)
	}
	// The detail lists both windows with their committed spend.
	detail := f.admin("GET", org, ``)
	if !strings.Contains(detail.Body.String(), `"windows":[{"budget_usd":"`+dayUSD+`","budget_period":"day","committed_usd":"0.000006"`) || !strings.Contains(detail.Body.String(), `"budget_usd":"1","budget_period":"month","committed_usd":"`) {
		t.Fatal(detail.Body.String())
	}
	// An override names the window it replaces: raising the day window
	// admits again, and an unknown period is refused.
	if w := f.admin("PUT", org+"/members/alice/override", `{"version":1,"budget_usd":"0.5","budget_period":"hour","expires_at":"2099-01-01T00:00:00Z"}`); w.Code != 422 {
		t.Fatal("invalid override period", w.Code, w.Body.String())
	}
	var soon string
	if err := f.conn.QueryRow(context.Background(), `SELECT to_char((clock_timestamp()+interval '1 hour') AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS"Z"')`).Scan(&soon); err != nil {
		t.Fatal(err)
	}
	if w := f.admin("PUT", org+"/members/alice/override", `{"version":1,"budget_usd":"0.5","budget_period":"lifetime","expires_at":"`+soon+`"}`); w.Code != 422 {
		t.Fatal("an override for a window the member does not have", w.Code, w.Body.String())
	}
	if w := f.admin("PUT", org+"/members/alice/override", `{"version":1,"budget_usd":"0.5","budget_period":"day","expires_at":"`+soon+`","reason":"launch"}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"budget_period":"day"`) {
		t.Fatal("override", w.Code, w.Body.String())
	}
	if w := customerCall(f.s, testToken, request, alice); w.Code != 200 {
		t.Fatal("the overridden day window must admit", w.Code, w.Body.String())
	}
	admitted++
	calls = f.calls.Load()
	// With the flag off again the stored windows are not reduced to one:
	// the request is refused before the provider.
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Features["customer_budget_windows"] = false })
	if w := customerCall(f.s, testToken, request, alice); w.Code != 422 || !strings.Contains(w.Body.String(), "customer_budget_windows_disabled") || f.calls.Load() != calls {
		t.Fatal("flag off with stored windows", w.Code, w.Body.String(), f.calls.Load(), calls)
	}
	// A member with one window is unaffected.
	if w := customerCall(f.s, testToken, request, map[string]string{config.CustomerOrgHeader: "acme", config.CustomerMemberHeader: "zoe"}); w.Code != 200 {
		t.Fatal("single window with the flag off", w.Code, w.Body.String())
	}
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Features["customer_budget_windows"] = true })

	// Member search and sort.
	for id, body := range map[string]string{"bob": `{"name":"Bob Stone","budget_usd":"9"}`, "carl": `{"name":"alina"}`} {
		if w := f.admin("PUT", org+"/members/"+id, body); w.Code != 200 {
			t.Fatal(id, w.Code, w.Body.String())
		}
	}
	for query, want := range map[string]string{
		"":                                      "alice,bob,carl,probe,zoe",
		"?member_q=ali":                         "alice,carl", // ID or name, case-insensitive
		"?member_q=STONE":                       "bob",
		"?member_sort=budget&member_order=desc": "bob,probe,zoe,alice,carl", // no budget last
		"?member_sort=budget":                   "alice,probe,zoe,bob,carl",
		"?member_sort=committed&member_order=desc":   "alice,probe,zoe,bob,carl",
		"?member_sort=utilization&member_order=desc": "alice,probe,zoe,bob,carl",
		"?member_sort=name":                          "alice,carl,bob,zoe,probe",
		"?member_sort=id&member_order=desc":          "zoe,probe,carl,bob,alice",
		"?member_q=nobody":                           "",
	} {
		if got := strings.Join(multiBudgetMembers(t, f.admin("GET", org+query, ``)), ","); got != want {
			t.Fatalf("%q: got %s want %s", query, got, want)
		}
	}
	for _, query := range []string{"?member_sort=secret", "?member_order=up", "?member_q=" + strings.Repeat("x", 121)} {
		if w := f.admin("GET", org+query, ``); w.Code != 400 {
			t.Fatal(query, w.Code)
		}
	}

	// Usage by model, JSON and CSV. The rows count every usage event of
	// the customer: the answered requests (alice's, the probe's and zoe's)
	// and the two refusals above, which carry no tokens.
	usage := f.admin("GET", "/usage?team="+f.team+"&by=model", ``)
	var report store.CustomerUsageReport
	if usage.Code != 200 || json.Unmarshal(usage.Body.Bytes(), &report) != nil || len(report.Rows) != 1 || report.Rows[0].Model != "public" || report.Rows[0].Org != "acme" || report.Rows[0].Requests != int64(admitted)+4 || report.Rows[0].InputTokens != (int64(admitted)+2)*2 {
		t.Fatal("by=model", usage.Code, usage.Body.String())
	}
	daily := f.admin("GET", "/usage?team="+f.team+"&org=acme&by=day,model&format=csv", ``)
	if daily.Code != 200 || !strings.HasPrefix(daily.Body.String(), "org,customer_team,member,day,model,requests,") || !strings.Contains(daily.Body.String(), ",public,") {
		t.Fatal("by=day,model csv", daily.Code, daily.Body.String())
	}
	if w := f.admin("GET", "/usage?team="+f.team+"&by=member&format=csv", ``); !strings.HasPrefix(w.Body.String(), "org,customer_team,member,day,requests,") {
		t.Fatal("the other exports keep their columns", w.Body.String())
	}
	if w := f.admin("GET", "/usage?team="+f.team+"&by=model,day", ``); w.Code != 400 {
		t.Fatal("unknown grouping", w.Code)
	}

	// Isolation: an administrator of another team reads none of it.
	other := f.newTeam(t, "Other team")
	_, outsider := namedConsoleUser(t, f.s, f.cookie, f.csrf, "team_admin", other)
	for _, path := range []string{org + "?member_q=ali", "/usage?team=" + f.team + "&by=model", "/usage?team=" + f.team + "&org=acme&by=day,model&format=csv"} {
		if w := adminProviderRequest(f.s, "GET", "/api/v1/admin/customer-portal"+path, outsider, "", ""); w.Code != 403 {
			t.Fatal("another team's administrator read", path, w.Code, w.Body.String())
		}
	}
	// Its own team has no customer usage and no such organization.
	if w := adminProviderRequest(f.s, "GET", "/api/v1/admin/customer-portal/usage?team="+other+"&by=model", outsider, "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"rows":[]`) {
		t.Fatal("own team", w.Code, w.Body.String())
	}
	if w := adminProviderRequest(f.s, "GET", "/api/v1/admin/customer-portal/organizations/"+other+"/acme", outsider, "", ""); w.Code != 404 {
		t.Fatal("the same organization ID under another team", w.Code)
	}
}

// A trusted key naming an unknown organization registers it with
// the default profile, only when the request then resolves, under the cap,
// and never from an untrusted key.
func TestAutoRegisterOrganizationsEndToEndWithPostgres(t *testing.T) {
	f := newCustomerFixture(t)
	request := `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":8}`
	named := func(org, team, member string) map[string]string {
		h := map[string]string{config.CustomerOrgHeader: org}
		if team != "" {
			h[config.CustomerTeamHeader] = team
		}
		if member != "" {
			h[config.CustomerMemberHeader] = member
		}
		return h
	}
	exists := func(org string) bool {
		return f.admin("GET", "/organizations/"+f.team+"/"+org, ``).Code == 200
	}
	editLiveConfig(f.s, func(cfg *liveConfig) {
		cfg.CustomerPortal.AutoRegisterOrganizations = true
		cfg.CustomerPortal.MaxAutoOrganizations = 2
		cfg.CustomerPortal.AutoOrganizationProfile = config.CustomerAutoProfile{ID: "trial", BudgetUSD: "2", BudgetPeriod: "day", OrganizationBudgetUSD: "50"}
	})
	// Untrusted: refused, nothing registered.
	if w := customerCall(f.s, testToken, request, named("new-co", "", "")); w.Code != 403 || exists("new-co") {
		t.Fatal("untrusted key registered an organization", w.Code)
	}
	if w := f.admin("PUT", "/trusted-keys/"+f.s.base.Keys[0].ID, `{"require_identity":false}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	// A request that would still not resolve registers nothing: a customer
	// team (a new organization has none), or a member while members do
	// not auto-register.
	calls := f.calls.Load()
	for name, h := range map[string]map[string]string{"team": named("new-co", "eng", ""), "member": named("new-co", "", "dora")} {
		if w := customerCall(f.s, testToken, request, h); w.Code != 422 || !strings.Contains(w.Body.String(), "customer_unknown") || exists("new-co") || f.calls.Load() != calls {
			t.Fatal(name, w.Code, w.Body.String())
		}
	}
	if w := customerCall(f.s, testToken, request, named("new-co", "", "")); w.Code != 200 {
		t.Fatal("auto-registered organization", w.Code, w.Body.String())
	}
	detail := f.admin("GET", "/organizations/"+f.team+"/new-co", ``)
	// The organization has its own ceiling from the first request.
	var registered store.CustomerOrganizationDetail
	if err := json.Unmarshal(detail.Body.Bytes(), &registered); err != nil || registered.Organization.BudgetUSD != "50" || registered.Organization.BudgetPeriod != "month" || registered.Organization.SoftBudget {
		t.Fatal("an auto-registered organization must carry its ceiling", detail.Body.String())
	}
	if !strings.Contains(detail.Body.String(), `"auto_registered":true`) || !strings.Contains(detail.Body.String(), `"profile_id":"trial"`) || !strings.Contains(detail.Body.String(), `"id":"trial"`) {
		t.Fatal(detail.Body.String())
	}
	// With member auto-registration too, organization and member register
	// in one request and the member follows the default profile.
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.CustomerPortal.AutoRegisterMembers = true })
	if w := customerCall(f.s, testToken, request, named("second-co", "", "dora")); w.Code != 200 {
		t.Fatal("organization and member", w.Code, w.Body.String())
	}
	if w := f.admin("GET", "/organizations/"+f.team+"/second-co", ``); !strings.Contains(w.Body.String(), `"id":"dora"`) || !strings.Contains(w.Body.String(), `"source":"profile"`) {
		t.Fatal(w.Body.String())
	}
	// The cap of two: the third stays unknown and reaches no provider.
	calls = f.calls.Load()
	if w := customerCall(f.s, testToken, request, named("third-co", "", "")); w.Code != 422 || !strings.Contains(w.Body.String(), "customer_unknown") || exists("third-co") || f.calls.Load() != calls {
		t.Fatal("cap", w.Code, w.Body.String())
	}
	var audits int
	if err := f.conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_control_audit WHERE action='customer.org.auto_register' AND actor='system:customer-auto-register'`).Scan(&audits); err != nil || audits != 2 {
		t.Fatal("audit", audits, err)
	}
	// The settings are reported with their effective values.
	if w := f.admin("GET", "", ``); !strings.Contains(w.Body.String(), `"auto_register_organizations":true`) || !strings.Contains(w.Body.String(), `"max_auto_organizations":2`) || !strings.Contains(w.Body.String(), `"auto_organization_profile":{"id":"trial","budget_usd":"2","budget_period":"day","organization_budget_usd":"50","organization_budget_period":"month"}`) || !strings.Contains(w.Body.String(), `"max_budget_windows":4`) {
		t.Fatal(w.Body.String())
	}
	// Off again: unknown stays unknown.
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.CustomerPortal.AutoRegisterOrganizations = false })
	if w := customerCall(f.s, testToken, request, named("fourth-co", "", "")); w.Code != 422 || exists("fourth-co") {
		t.Fatal(w.Code)
	}
}

// The configuration bounds.
func TestCustomerPortalConfigValidation(t *testing.T) {
	valid := config.CustomerPortalConfig{AutoRegisterOrganizations: true, AutoOrganizationProfile: config.CustomerAutoProfile{BudgetUSD: "5", OrganizationBudgetUSD: "100"}}
	if err := config.ValidateCustomerPortal(valid); err != nil {
		t.Fatal(err)
	}
	if p := valid.AutoProfile(); p.ID != "default" || p.BudgetPeriod != "month" || p.OrganizationBudgetPeriod != "month" || valid.MaxAutoOrganizationsOrDefault() != 100 {
		t.Fatal(p, valid.MaxAutoOrganizationsOrDefault())
	}
	for name, c := range map[string]config.CustomerPortalConfig{
		"auto-register without a budget": {AutoRegisterOrganizations: true},
		"zero budget":                    {AutoRegisterOrganizations: true, AutoOrganizationProfile: config.CustomerAutoProfile{BudgetUSD: "0", OrganizationBudgetUSD: "100"}},
		// No organization ceiling, with member auto-registration
		// on or off, refuses the configuration.
		"no organization budget":                                     {AutoRegisterOrganizations: true, AutoOrganizationProfile: config.CustomerAutoProfile{BudgetUSD: "5"}},
		"no organization budget, members on":                         {AutoRegisterOrganizations: true, AutoRegisterMembers: true, AutoOrganizationProfile: config.CustomerAutoProfile{BudgetUSD: "5"}},
		"zero organization budget":                                   {AutoRegisterOrganizations: true, AutoOrganizationProfile: config.CustomerAutoProfile{BudgetUSD: "5", OrganizationBudgetUSD: "0"}},
		"bad organization period":                                    {AutoOrganizationProfile: config.CustomerAutoProfile{OrganizationBudgetPeriod: "hour"}},
		"organization budget without the switch must still be valid": {AutoOrganizationProfile: config.CustomerAutoProfile{OrganizationBudgetUSD: "-1"}},
		"bad profile id":                                             {AutoOrganizationProfile: config.CustomerAutoProfile{ID: "a/b"}},
		"bad period":                                                 {AutoOrganizationProfile: config.CustomerAutoProfile{BudgetPeriod: "hour"}},
		"cap too large":                                              {MaxAutoOrganizations: 10001},
		"negative cap":                                               {MaxAutoOrganizations: -1},
	} {
		if err := config.ValidateCustomerPortal(c); err == nil {
			t.Fatal(name, "must be refused")
		}
	}
	if err := config.ValidateCustomerPortal(config.CustomerPortalConfig{}); err != nil {
		t.Fatal("the defaults are valid", err)
	}
	// The whole configuration (startup and every apply go through
	// Validate) refuses auto-registration without an organization ceiling.
	s, _ := adminFixture(t)
	// Validation only needs the database URL to be set; nothing connects.
	t.Setenv("MULTI_BUDGET_CONFIG_DB", "postgres://validation.invalid/gateway")
	for _, members := range []bool{false, true} {
		cfg := testConfigCopy(s.base)
		cfg.Storage.DatabaseURLEnv = "MULTI_BUDGET_CONFIG_DB"
		for _, flag := range []string{"budget_limits", "durable_usage", "usage_analytics", "customer_portal"} {
			cfg.Features[flag] = true
		}
		cfg.CustomerPortal = config.CustomerPortalConfig{AutoRegisterOrganizations: true, AutoRegisterMembers: members, AutoOrganizationProfile: config.CustomerAutoProfile{BudgetUSD: "5"}}
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "organization_budget_usd") {
			t.Fatal("a configuration that would register uncapped organizations must be refused", members, err)
		}
		cfg.CustomerPortal.AutoOrganizationProfile.OrganizationBudgetUSD = "100"
		if err := cfg.Validate(); err != nil {
			t.Fatal(members, err)
		}
	}
}
