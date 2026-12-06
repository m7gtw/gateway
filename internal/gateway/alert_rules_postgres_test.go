package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// alertLab is the two-organization lab with alert rules on and three
// channels: one open to every scope a global rule has, one opened to the
// Acme organization and one opened to the Globex team.
type alertLab struct {
	*tenantLab
	viewer, viewerCSRF string
}

func newAlertLab(t *testing.T) *alertLab {
	t.Helper()
	up := &recordingUpstream{}
	l := &alertLab{tenantLab: newTenantLab(t, up.serve(t))}
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"alert_rules", "alert_channels"} {
			c.Features[f] = true
		}
		c.Alerting.Channels = []config.AlertChannel{
			{ID: "ops", Name: "Operations", Kind: "webhook", URLEnv: "TEST_ALERT_URL", Events: []string{config.AlertRuleEvent}},
			{ID: "acme", Name: "Acme on-call", Kind: "webhook", URLEnv: "TEST_ALERT_URL", Events: []string{config.AlertRuleEvent}, RuleOrganizations: []string{l.acme}},
			{ID: "globex", Name: "Globex on-call", Kind: "webhook", URLEnv: "TEST_ALERT_URL", Events: []string{config.AlertRuleEvent}, RuleTeams: []string{l.globTeam}},
			{ID: "budget", Name: "Budget only", Kind: "webhook", URLEnv: "TEST_ALERT_URL", Events: []string{"quota_budget_threshold"}},
		}
	})
	_, secret := l.user(`{"name":"Reader","role":"viewer"}`)
	l.viewer, l.viewerCSRF = l.login(secret)
	return l
}

type alertRuleOut struct {
	ID        string `json:"id"`
	Version   int64  `json:"version"`
	Scope     string `json:"scope"`
	Source    string `json:"source"`
	CanManage bool   `json:"can_manage"`
	State     struct {
		Outcome    string     `json:"outcome"`
		MutedUntil *time.Time `json:"muted_until"`
	} `json:"state"`
}

func (l *alertLab) createRule(cookie, csrf, body string) alertRuleOut {
	l.t.Helper()
	got := l.do(cookie, csrf, "POST", "/api/v1/admin/alert-rules", body)
	var out alertRuleOut
	if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &out) != nil || out.ID == "" {
		l.t.Fatal("create rule", got.Code, got.Body.String())
	}
	return out
}

func (l *alertLab) ruleIDs(cookie string) []string {
	l.t.Helper()
	got := l.do(cookie, "", "GET", "/api/v1/admin/alert-rules", "")
	var out struct {
		Rules struct {
			Tick  string         `json:"tick"`
			Items []alertRuleOut `json:"items"`
		} `json:"alert_rules"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil || out.Rules.Tick != "30s" {
		l.t.Fatal("list rules", got.Code, got.Body.String())
	}
	ids := []string{}
	for _, r := range out.Rules.Items {
		ids = append(ids, r.ID)
	}
	return ids
}

type alertListOut struct {
	Data      []store.Alert `json:"data"`
	CanManage []bool        `json:"can_manage"`
	Counts    struct {
		Open, Acknowledged, Resolved int64
	} `json:"counts"`
	NextCursor string `json:"next_cursor"`
}

func (l *alertLab) alerts(cookie, query string) alertListOut {
	l.t.Helper()
	got := l.do(cookie, "", "GET", "/api/v1/admin/alerts"+query, "")
	var out alertListOut
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
		l.t.Fatal("list alerts", got.Code, got.Body.String())
	}
	return out
}

func sameIDs(got []string, want ...string) bool {
	if len(got) != len(want) {
		return false
	}
	seen := map[string]bool{}
	for _, id := range got {
		seen[id] = true
	}
	for _, id := range want {
		if !seen[id] {
			return false
		}
	}
	return true
}

// seedUsage writes n request log rows for a team, ending at the given time.
func (l *alertLab) seedUsage(team, model string, status int, n int, at time.Time) {
	l.t.Helper()
	for i := 0; i < n; i++ {
		e := store.UsageEvent{At: at.Add(-time.Duration(i+1) * time.Second), RequestID: fmt.Sprintf("seed-%s-%d-%d-%d", team, status, at.Unix(), i), TraceID: fmt.Sprintf("%032x", at.UnixNano()+int64(i)), Principal: "seed", KeyID: "seed", Team: team,
			Operation: "chat", Model: model, Provider: "a", Status: status, DurationMS: 100 + int64(i)}
		if err := l.db.Record(context.Background(), e); err != nil {
			l.t.Fatal(err)
		}
	}
}

// Every read and write of rules and alerts is confined to the caller's
// teams and organization; global rules are for gateway administrators.
func TestAlertRulesIsolationPostgres(t *testing.T) {
	l := newAlertLab(t)
	ctx := context.Background()

	// The flag gates every route.
	editLiveConfig(l.s, func(c *config.Config) { c.Features["alert_rules"] = false })
	for _, path := range []string{"/api/v1/admin/alerts", "/api/v1/admin/alert-rules"} {
		if got := l.asAdmin("GET", path, ""); got.Code != 404 || !strings.Contains(got.Body.String(), "feature_disabled") {
			t.Fatal("flag off", path, got.Code, got.Body.String())
		}
	}
	if got := l.asAdmin("POST", "/api/v1/admin/alert-rules", `{}`); got.Code != 404 {
		t.Fatal("flag off create", got.Code)
	}
	if _, err := l.s.RaiseAlertSignal(ctx, AlertSignal{Source: "evaluation_monitor", MonitorID: "m1", Name: "m", TeamID: l.acmeTeam, Severity: "warning", Title: "x"}); err != ErrAlertRulesDisabled {
		t.Fatal("signal with the flag off", err)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features["alert_rules"] = true })

	realtime := func(scope, owner, name string) string {
		return `{"name":"` + name + `","scope":"` + scope + `",` + owner + `"mode":"realtime","signal":"requests","filters":[{"field":"status","op":"gte","values":["500"]}],"severity":"critical"}`
	}
	global := l.createRule(l.admin, l.csrf, realtime("global", "", "Global 5xx"))
	acmeOrg := l.createRule(l.orgAdmin, l.orgAdminCSRF, realtime("organization", `"organization_id":"`+l.acme+`",`, "Acme org 5xx"))
	acmeTeam := l.createRule(l.acmeUser, l.acmeUserCSRF, realtime("team", `"team_id":"`+l.acmeTeam+`",`, "Acme team 5xx"))
	globTeam := l.createRule(l.globexUser, l.globexUserCSRF, realtime("team", `"team_id":"`+l.globTeam+`",`, "Globex team 5xx"))
	if !strings.HasPrefix(global.ID, "ar_") || global.Source != "console" {
		t.Fatal("rule identity", global)
	}

	// Writes outside the session's scope.
	for name, tc := range map[string]struct{ cookie, csrf, body string }{
		"team admin, global":            {l.acmeUser, l.acmeUserCSRF, realtime("global", "", "x")},
		"team admin, own organization":  {l.acmeUser, l.acmeUserCSRF, realtime("organization", `"organization_id":"`+l.acme+`",`, "x")},
		"team admin, other team":        {l.acmeUser, l.acmeUserCSRF, realtime("team", `"team_id":"`+l.globTeam+`",`, "x")},
		"org admin, global":             {l.orgAdmin, l.orgAdminCSRF, realtime("global", "", "x")},
		"org admin, other organization": {l.orgAdmin, l.orgAdminCSRF, realtime("organization", `"organization_id":"`+l.globex+`",`, "x")},
		"org admin, other org's team":   {l.orgAdmin, l.orgAdminCSRF, realtime("team", `"team_id":"`+l.globTeam+`",`, "x")},
	} {
		if got := l.do(tc.cookie, tc.csrf, "POST", "/api/v1/admin/alert-rules", tc.body); got.Code != 403 || !strings.Contains(got.Body.String(), "scope_forbidden") {
			t.Fatal(name, got.Code, got.Body.String())
		}
		if got := l.do(tc.cookie, tc.csrf, "POST", "/api/v1/admin/alert-rules/preview", tc.body); got.Code != 403 {
			t.Fatal(name, "preview", got.Code, got.Body.String())
		}
	}
	// A reader cannot write at all, and the org admin can write its teams.
	if got := l.do(l.viewer, l.viewerCSRF, "POST", "/api/v1/admin/alert-rules", realtime("global", "", "x")); got.Code != 403 || !strings.Contains(got.Body.String(), "role_forbidden") {
		t.Fatal("viewer write", got.Code, got.Body.String())
	}
	orgTeam := l.createRule(l.orgAdmin, l.orgAdminCSRF, realtime("team", `"team_id":"`+l.acmeTeam+`",`, "Acme team by org admin"))

	// Reads: each session lists exactly its scope.
	if ids := l.ruleIDs(l.admin); !sameIDs(ids, global.ID, acmeOrg.ID, acmeTeam.ID, globTeam.ID, orgTeam.ID) {
		t.Fatal("admin rules", ids)
	}
	if ids := l.ruleIDs(l.viewer); !sameIDs(ids, global.ID, acmeOrg.ID, acmeTeam.ID, globTeam.ID, orgTeam.ID) {
		t.Fatal("viewer rules", ids)
	}
	if ids := l.ruleIDs(l.orgAdmin); !sameIDs(ids, acmeOrg.ID, acmeTeam.ID, orgTeam.ID) {
		t.Fatal("org admin rules", ids)
	}
	if ids := l.ruleIDs(l.acmeUser); !sameIDs(ids, acmeTeam.ID, orgTeam.ID) {
		t.Fatal("acme member rules: an organization rule aggregates other teams", ids)
	}
	if ids := l.ruleIDs(l.globexUser); !sameIDs(ids, globTeam.ID) {
		t.Fatal("globex member rules", ids)
	}

	// Cross-tenant update, delete and mute answer 404, as a missing rule.
	edit := func(id string, version int64, scope, owner string) string {
		return `{"version":` + itoa64(version) + `,"rule":` + realtime(scope, owner, "Renamed") + `}`
	}
	for name, tc := range map[string]struct{ cookie, csrf, id string }{
		"globex on acme team": {l.globexUser, l.globexUserCSRF, acmeTeam.ID},
		"globex on acme org":  {l.globexUser, l.globexUserCSRF, acmeOrg.ID},
		"acme on globex team": {l.acmeUser, l.acmeUserCSRF, globTeam.ID},
		"org admin on globex": {l.orgAdmin, l.orgAdminCSRF, globTeam.ID},
		"acme on global":      {l.acmeUser, l.acmeUserCSRF, global.ID},
		"acme member on org":  {l.acmeUser, l.acmeUserCSRF, acmeOrg.ID},
	} {
		if got := l.do(tc.cookie, tc.csrf, "PUT", "/api/v1/admin/alert-rules/"+tc.id, edit(tc.id, 1, "", "")); got.Code != 404 {
			t.Fatal(name, "update", got.Code, got.Body.String())
		}
		if got := l.do(tc.cookie, tc.csrf, "DELETE", "/api/v1/admin/alert-rules/"+tc.id+"?version=1", ""); got.Code != 404 {
			t.Fatal(name, "delete", got.Code, got.Body.String())
		}
		if got := l.do(tc.cookie, tc.csrf, "POST", "/api/v1/admin/alert-rules/"+tc.id+"/mute", `{"duration":"1h"}`); got.Code != 404 {
			t.Fatal(name, "mute", got.Code, got.Body.String())
		}
	}
	if n := l.count(`SELECT count(*) FROM gateway_alert_rules`); n != 5 {
		t.Fatal("a refused write changed the rules", n)
	}

	// Own update: version check, and the scope never moves.
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "PUT", "/api/v1/admin/alert-rules/"+acmeTeam.ID, edit(acmeTeam.ID, 9, "team", `"team_id":"`+l.acmeTeam+`",`)); got.Code != 409 {
		t.Fatal("stale version", got.Code, got.Body.String())
	}
	if got := l.do(l.orgAdmin, l.orgAdminCSRF, "PUT", "/api/v1/admin/alert-rules/"+acmeTeam.ID, edit(acmeTeam.ID, 1, "organization", `"organization_id":"`+l.acme+`",`)); got.Code != 400 {
		t.Fatal("scope move", got.Code, got.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "PUT", "/api/v1/admin/alert-rules/"+acmeTeam.ID, edit(acmeTeam.ID, 1, "team", `"team_id":"`+l.acmeTeam+`",`)); got.Code != 200 || !strings.Contains(got.Body.String(), `"version":2`) {
		t.Fatal("own update", got.Code, got.Body.String())
	}

	// Channels: a rule takes only channels open to its scope, and a
	// channel of another tenant answers like a missing one.
	withChannel := func(scope, owner, channel string) string {
		return `{"name":"With channel","scope":"` + scope + `",` + owner + `"mode":"realtime","signal":"requests","filters":[{"field":"status","op":"gte","values":["500"]}],"channels":["` + channel + `"]}`
	}
	for name, tc := range map[string]struct {
		cookie, csrf, body string
		code               int
	}{
		"globex team, acme channel":    {l.globexUser, l.globexUserCSRF, withChannel("team", `"team_id":"`+l.globTeam+`",`, "acme"), 422},
		"globex team, global channel":  {l.globexUser, l.globexUserCSRF, withChannel("team", `"team_id":"`+l.globTeam+`",`, "ops"), 422},
		"globex team, missing channel": {l.globexUser, l.globexUserCSRF, withChannel("team", `"team_id":"`+l.globTeam+`",`, "nope"), 422},
		"acme team, globex channel":    {l.acmeUser, l.acmeUserCSRF, withChannel("team", `"team_id":"`+l.acmeTeam+`",`, "globex"), 422},
		"admin, channel without event": {l.admin, l.csrf, withChannel("global", "", "budget"), 422},
		"globex team, own channel":     {l.globexUser, l.globexUserCSRF, withChannel("team", `"team_id":"`+l.globTeam+`",`, "globex"), 201},
		"acme team, org channel":       {l.acmeUser, l.acmeUserCSRF, withChannel("team", `"team_id":"`+l.acmeTeam+`",`, "acme"), 201},
		"acme org, org channel":        {l.orgAdmin, l.orgAdminCSRF, withChannel("organization", `"organization_id":"`+l.acme+`",`, "acme"), 201},
		"admin global, any channel":    {l.admin, l.csrf, withChannel("global", "", "acme"), 201},
	} {
		if got := l.do(tc.cookie, tc.csrf, "POST", "/api/v1/admin/alert-rules", tc.body); got.Code != tc.code {
			t.Fatal(name, got.Code, got.Body.String())
		}
	}
	// The channel choices name only the caller's own scopes.
	choices := l.do(l.globexUser, "", "GET", "/api/v1/admin/alert-rules", "").Body.String()
	if !strings.Contains(choices, `"id":"globex"`) || strings.Contains(choices, `"id":"acme"`) || strings.Contains(choices, `"id":"ops"`) || strings.Contains(choices, l.acme) || strings.Contains(choices, l.acmeTeam) {
		t.Fatal("channel choices leak another tenant", choices)
	}

	// Alerts: raised for each scope, read and changed only inside it.
	raise := func(rule alertRuleOut, scope, org, team string) store.Alert {
		t.Helper()
		out, err := l.db.RaiseAlert(ctx, store.AlertRaise{RuleID: rule.ID, RuleName: "r", Scope: scope, OrganizationID: org, Team: team, Severity: "critical", Title: "5xx", Detail: map[string]any{"value": 1}, Cooldown: time.Minute})
		if err != nil || !out.Opened {
			t.Fatal(err, out)
		}
		return out.Alert
	}
	aGlobal := raise(global, "global", "", "")
	aAcmeOrg := raise(acmeOrg, "organization", l.acme, "")
	aAcmeTeam := raise(acmeTeam, "team", "", l.acmeTeam)
	aGlobTeam := raise(globTeam, "team", "", l.globTeam)
	ids := func(list alertListOut) []string {
		out := []string{}
		for _, a := range list.Data {
			out = append(out, a.ID)
		}
		return out
	}
	if got := l.alerts(l.admin, ""); !sameIDs(ids(got), aGlobal.ID, aAcmeOrg.ID, aAcmeTeam.ID, aGlobTeam.ID) || got.Counts.Open != 4 {
		t.Fatal("admin alerts", ids(got), got.Counts)
	}
	if got := l.alerts(l.viewer, ""); !sameIDs(ids(got), aGlobal.ID, aAcmeOrg.ID, aAcmeTeam.ID, aGlobTeam.ID) || got.CanManage[0] {
		t.Fatal("viewer alerts", ids(got), got.CanManage)
	}
	if got := l.alerts(l.orgAdmin, ""); !sameIDs(ids(got), aAcmeOrg.ID, aAcmeTeam.ID) || got.Counts.Open != 2 {
		t.Fatal("org admin alerts", ids(got), got.Counts)
	}
	if got := l.alerts(l.acmeUser, ""); !sameIDs(ids(got), aAcmeTeam.ID) || got.Counts.Open != 1 || !got.CanManage[0] {
		t.Fatal("acme member alerts", ids(got), got.Counts)
	}
	if got := l.alerts(l.globexUser, ""); !sameIDs(ids(got), aGlobTeam.ID) || got.Counts.Open != 1 {
		t.Fatal("globex member alerts", ids(got), got.Counts)
	}
	// A filter never widens the scope.
	if got := l.alerts(l.globexUser, "?team="+l.acmeTeam); len(got.Data) != 0 {
		t.Fatal("team filter widened the scope", ids(got))
	}
	if got := l.alerts(l.globexUser, "?scope=global"); len(got.Data) != 0 {
		t.Fatal("scope filter widened the scope", ids(got))
	}
	if got := l.alerts(l.globexUser, "?rule_id="+acmeTeam.ID); len(got.Data) != 0 {
		t.Fatal("rule filter widened the scope", ids(got))
	}
	for name, tc := range map[string]struct{ cookie, csrf, id string }{
		"globex on acme team alert": {l.globexUser, l.globexUserCSRF, aAcmeTeam.ID},
		"acme on globex alert":      {l.acmeUser, l.acmeUserCSRF, aGlobTeam.ID},
		"acme member on org alert":  {l.acmeUser, l.acmeUserCSRF, aAcmeOrg.ID},
		"org admin on global alert": {l.orgAdmin, l.orgAdminCSRF, aGlobal.ID},
		"org admin on globex alert": {l.orgAdmin, l.orgAdminCSRF, aGlobTeam.ID},
	} {
		if got := l.do(tc.cookie, "", "GET", "/api/v1/admin/alerts/"+tc.id, ""); got.Code != 404 {
			t.Fatal(name, "read", got.Code, got.Body.String())
		}
		for _, action := range []string{"acknowledge", "resolve", "mute", "unmute"} {
			body := `{}`
			if action == "mute" {
				body = `{"duration":"1h"}`
			}
			if got := l.do(tc.cookie, tc.csrf, "POST", "/api/v1/admin/alerts/"+tc.id+"/"+action, body); got.Code != 404 {
				t.Fatal(name, action, got.Code, got.Body.String())
			}
		}
	}
	if got := l.do(l.viewer, l.viewerCSRF, "POST", "/api/v1/admin/alerts/"+aGlobal.ID+"/acknowledge", `{}`); got.Code != 403 {
		t.Fatal("viewer acknowledges", got.Code, got.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_alerts WHERE state<>'open' OR muted_until IS NOT NULL`); n != 0 {
		t.Fatal("a refused action changed an alert", n)
	}

	// Own actions, with their audit rows.
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/alerts/"+aAcmeTeam.ID+"/acknowledge", `{}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"state":"acknowledged"`) {
		t.Fatal("acknowledge", got.Code, got.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/alerts/"+aAcmeTeam.ID+"/acknowledge", `{}`); got.Code != 409 {
		t.Fatal("acknowledge twice", got.Code)
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/alerts/"+aAcmeTeam.ID+"/mute", `{"duration":"2h"}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"muted_until"`) {
		t.Fatal("mute", got.Code, got.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/alerts/"+aAcmeTeam.ID+"/mute", `{"duration":"5s"}`); got.Code != 400 {
		t.Fatal("mute bound", got.Code)
	}
	if got := l.do(l.orgAdmin, l.orgAdminCSRF, "POST", "/api/v1/admin/alerts/"+aAcmeTeam.ID+"/resolve", `{}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"state":"resolved"`) {
		t.Fatal("resolve by the org admin", got.Code, got.Body.String())
	}
	if got := l.alerts(l.acmeUser, "?state=open,acknowledged"); len(got.Data) != 0 || got.Counts.Resolved != 1 {
		t.Fatal("state filter", ids(got), got.Counts)
	}
	if n := l.count(`SELECT count(*) FROM gateway_identity_audit WHERE action IN('alert.acknowledge','alert.mute','alert.resolve') AND target_id=$1`, aAcmeTeam.ID); n != 3 {
		t.Fatal("alert audit rows", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_identity_audit WHERE action LIKE 'alert_rule.%'`); n < 6 {
		t.Fatal("rule audit rows", n)
	}

	// Rule mute and delete inside the scope; delete resolves its alerts.
	if got := l.do(l.globexUser, l.globexUserCSRF, "POST", "/api/v1/admin/alert-rules/"+globTeam.ID+"/mute", `{"duration":"1h"}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"muted_until"`) {
		t.Fatal("rule mute", got.Code, got.Body.String())
	}
	if got := l.do(l.globexUser, l.globexUserCSRF, "DELETE", "/api/v1/admin/alert-rules/"+globTeam.ID+"?version=1", ""); got.Code != 204 {
		t.Fatal("rule delete", got.Code, got.Body.String())
	}
	if got := l.alerts(l.globexUser, "?state=resolved"); len(got.Data) != 1 || got.Data[0].ResolvedBy != "rule_deleted" {
		t.Fatal("alerts of a deleted rule", got.Data)
	}

	// The hook: a monitor's alert is a team alert like any other.
	sig := AlertSignal{Source: "evaluation_monitor", MonitorID: "mon_1", Name: "Helpfulness pass rate", TeamID: l.globTeam, Group: "evaluator-1", Severity: "warning", Title: "Pass rate 0.4 below 0.8", Detail: map[string]any{"metric": "pass_rate", "value": 0.4}, Channels: []string{"globex", "acme"}}
	raised, err := l.s.RaiseAlertSignal(ctx, sig)
	if err != nil || raised.Source != "evaluation_monitor" || raised.TeamID != l.globTeam || raised.Scope != "team" {
		t.Fatal("signal", err, raised)
	}
	if got := l.alerts(l.globexUser, "?state=open"); len(got.Data) != 1 || got.Data[0].ID != raised.ID {
		t.Fatal("globex does not see its monitor alert", ids(got))
	}
	if got := l.alerts(l.acmeUser, "?state=open"); len(got.Data) != 0 {
		t.Fatal("acme sees a globex monitor alert", ids(got))
	}
	// Only the channel open to the Globex team was queued, never Acme's.
	if n := l.count(`SELECT count(*) FROM gateway_alert_deliveries WHERE event='alert_rule' AND channel_id='globex'`); n != 1 {
		t.Fatal("monitor delivery", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_alert_deliveries WHERE event='alert_rule' AND channel_id='acme'`); n != 0 {
		t.Fatal("a globex alert was queued for the acme channel", n)
	}
	if err := l.s.ResolveAlertSignal(ctx, sig, nil); err != nil {
		t.Fatal(err)
	}
	if got := l.alerts(l.globexUser, "?state=open"); len(got.Data) != 0 {
		t.Fatal("monitor alert not resolved", ids(got))
	}
	if _, err := l.s.RaiseAlertSignal(ctx, AlertSignal{Source: "rule", MonitorID: "x", Name: "x", TeamID: l.globTeam, Severity: "warning", Title: "x"}); err == nil {
		t.Fatal("a signal took the rule source")
	}
}

// Effective permissions, not role names, decide the scope; a custom role
// narrows them as a ceiling.
func TestAlertAccessFromPermissions(t *testing.T) {
	c := &config.Config{Features: map[string]bool{}}
	admin := alertAccessOf(c, adminSession{Role: "admin"})
	if !admin.read.All || !admin.manage.All || !admin.canManage {
		t.Fatal("admin", admin)
	}
	viewer := alertAccessOf(c, adminSession{Role: "viewer"})
	if !viewer.read.All || viewer.canManage || viewer.manage.All || viewer.manage.Allows("team", "", "t1") {
		t.Fatal("viewer", viewer)
	}
	operator := alertAccessOf(c, adminSession{Role: "operator"})
	if !operator.read.All || operator.canManage {
		t.Fatal("operator", operator)
	}
	teamAdmin := alertAccessOf(c, adminSession{Role: "team_admin", TeamIDs: []string{"t1"}})
	if teamAdmin.read.All || !teamAdmin.read.Allows("team", "", "t1") || teamAdmin.read.Allows("team", "", "t2") || teamAdmin.read.Allows("global", "", "") || teamAdmin.read.Allows("organization", "o1", "") || !teamAdmin.manage.Allows("team", "", "t1") {
		t.Fatal("team admin", teamAdmin)
	}
	orgAdmin := alertAccessOf(c, adminSession{Role: "team_admin", TeamIDs: []string{"t1"}, OrganizationID: "o1"})
	if !orgAdmin.read.Allows("organization", "o1", "") || orgAdmin.read.Allows("organization", "o2", "") || !orgAdmin.manage.Allows("organization", "o1", "") || orgAdmin.manage.Allows("global", "", "") {
		t.Fatal("org admin", orgAdmin)
	}
	for _, role := range []string{"team_viewer", "user"} {
		member := alertAccessOf(c, adminSession{Role: role, TeamIDs: []string{"t1"}})
		if !member.read.Allows("team", "", "t1") || member.canManage || member.manage.Allows("team", "", "t1") {
			t.Fatal(role, member)
		}
	}
	// Custom roles: a custom team admin only reads (a custom role never
	// holds a :manage permission); a
	// viewer without alert_rules:global sees no global object; one
	// without alert_rules:read sees nothing.
	reader := alertAccessOf(c, adminSession{Role: "team_admin", TeamIDs: []string{"t1"}, CustomRoleID: "r", CustomPermissions: []string{"alert_rules:read"}})
	if !reader.read.Allows("team", "", "t1") || reader.canManage || reader.manage.Allows("team", "", "t1") {
		t.Fatal("custom reader", reader)
	}
	narrowed := alertAccessOf(c, adminSession{Role: "viewer", CustomRoleID: "r", CustomPermissions: []string{"alert_rules:read"}})
	if narrowed.read.All || narrowed.read.Allows("global", "", "") || narrowed.read.Allows("team", "", "t1") {
		t.Fatal("custom viewer without global", narrowed)
	}
	none := alertAccessOf(c, adminSession{Role: "viewer", CustomRoleID: "r", CustomPermissions: []string{"logs:read"}})
	if none.read.All || none.read.Allows("team", "", "t1") {
		t.Fatal("custom viewer without read", none)
	}
	// A custom role is a read ceiling: no base role can be granted the write.
	for _, base := range []string{"viewer", "operator", "user", "team_viewer", "team_admin"} {
		if config.CustomRolePermissionAllowed(base, "alert_rules:manage") || !config.CustomRolePermissionAllowed(base, "alert_rules:read") {
			t.Fatal("custom grants of alert rules", base)
		}
	}
	if config.CustomRolePermissionAllowed("team_admin", "alert_rules:global") || !config.CustomRolePermissionAllowed("viewer", "alert_rules:global") {
		t.Fatal("custom grant of alert_rules:global")
	}
}

// A realtime rule opens an alert from live traffic of its own team only,
// folds repeats into it, notifies once per cooldown and honors mutes.
func TestAlertRulesRealtimePostgres(t *testing.T) {
	l := newAlertLab(t)
	ctx, stop := context.WithCancel(context.Background())
	done := l.s.StartAlertRules(ctx)
	t.Cleanup(func() { stop(); <-done })
	rule := func(team, channel string) string {
		return `{"name":"Chat on public","scope":"team","team_id":"` + team + `","mode":"realtime","signal":"requests","filters":[{"field":"model","values":["public"]},{"field":"status","op":"lt","values":["300"]}],"group_by":"model","severity":"warning","cooldown":"1h","channels":["` + channel + `"]}`
	}
	acme := l.createRule(l.acmeUser, l.acmeUserCSRF, rule(l.acmeTeam, "acme"))
	globex := l.createRule(l.globexUser, l.globexUserCSRF, rule(l.globTeam, "globex"))
	l.waitFor("the realtime rules to load", func() bool {
		set := l.s.alertRules.realtime.Load()
		return set != nil && len(set.requests) == 2
	})
	chat := func(token, id string) {
		t.Helper()
		if got := l.send(token, "POST", "/v1/chat/completions", id, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 {
			t.Fatal(id, got.Code, got.Body.String())
		}
	}
	chat(testToken, "rt-acme-1")
	l.waitFor("the acme alert", func() bool { return len(l.alerts(l.acmeUser, "").Data) == 1 })
	got := l.alerts(l.acmeUser, "").Data[0]
	if got.RuleID != acme.ID || got.TeamID != l.acmeTeam || got.Group != "public" || got.Severity != "warning" || got.State != "open" || got.Notifications != 1 || !strings.Contains(string(got.Detail), "rt-acme-1") || !strings.Contains(string(got.Detail), `"kind":"realtime"`) {
		t.Fatalf("acme alert %+v %s", got, got.Detail)
	}
	if n := len(l.alerts(l.globexUser, "").Data); n != 0 {
		t.Fatal("acme traffic raised a globex alert", n)
	}
	// Repeats add to the same alert and do not notify again in the cooldown.
	for i := 0; i < 3; i++ {
		chat(testToken, fmt.Sprintf("rt-acme-r%d", i))
	}
	l.waitFor("the repeats", func() bool { a := l.alerts(l.acmeUser, "").Data; return len(a) == 1 && a[0].Occurrences == 4 })
	if a := l.alerts(l.acmeUser, "").Data[0]; a.Notifications != 1 || a.ID != got.ID {
		t.Fatal("repeat notified again or opened another alert", a)
	}
	if n := l.count(`SELECT count(*) FROM gateway_alert_deliveries WHERE event='alert_rule'`); n != 1 {
		t.Fatal("deliveries", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_alert_deliveries d JOIN gateway_alert_events e ON e.id=d.alert_id WHERE d.channel_id='acme' AND e.detail->>'alert_id'=$1 AND e.detail->>'state'='firing' AND e.detail->>'team'=$2`, got.ID, l.acmeTeam); n != 1 {
		t.Fatal("acme delivery", n)
	}
	// Globex traffic raises the globex alert, to the globex channel only.
	chat(globexToken, "rt-globex-1")
	l.waitFor("the globex alert", func() bool { return len(l.alerts(l.globexUser, "").Data) == 1 })
	if a := l.alerts(l.globexUser, "").Data[0]; a.RuleID != globex.ID || a.TeamID != l.globTeam || strings.Contains(string(a.Detail), "rt-acme") {
		t.Fatalf("globex alert %+v %s", a, a.Detail)
	}
	if n := l.count(`SELECT count(*) FROM gateway_alert_deliveries WHERE event='alert_rule' AND channel_id='globex'`); n != 1 {
		t.Fatal("globex delivery", n)
	}
	// The dispatcher never fans a rule alert out to subscribed channels.
	if n, err := l.db.EnqueueAlertDeliveries(ctx, "ops", []string{config.AlertRuleEvent}); err != nil || n != 0 {
		t.Fatal("fan-out of a rule alert", n, err)
	}
	// Resolve, then a new match opens a new alert, silent inside the cooldown.
	if r := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/alerts/"+got.ID+"/resolve", `{}`); r.Code != 200 {
		t.Fatal(r.Code, r.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_alert_deliveries d JOIN gateway_alert_events e ON e.id=d.alert_id WHERE d.channel_id='acme' AND e.detail->>'state'='resolved'`); n != 1 {
		t.Fatal("resolved delivery", n)
	}
	chat(testToken, "rt-acme-again")
	l.waitFor("the reopened alert", func() bool { return l.alerts(l.acmeUser, "?state=open").Counts.Open == 1 })
	if a := l.alerts(l.acmeUser, "?state=open").Data[0]; a.ID == got.ID || a.Notifications != 0 {
		t.Fatal("a new alert inside the cooldown notified", a)
	}
	// The alert is telemetry too: a metric sample per transition.
	rec := httptest.NewRecorder()
	l.s.metrics.Write(rec)
	for _, want := range []string{`gateway_alert_rule_alerts_total{transition="opened",severity="warning",scope="team",source="rule"} 3`, `transition="notified",severity="warning",scope="team",source="rule"} 2`, `transition="repeated"`, `transition="resolved"`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatal("metrics miss", want)
		}
	}
}

// A scheduled rule scans its window on one replica at a time, fires per
// group, resolves when the condition clears and never reads another team.
func TestAlertRulesScheduledPostgres(t *testing.T) {
	l := newAlertLab(t)
	ctx := context.Background()
	now := time.Now()
	l.seedUsage(l.acmeTeam, "public", 500, 6, now)
	l.seedUsage(l.acmeTeam, "public", 200, 2, now)
	l.seedUsage(l.globTeam, "public", 500, 40, now)
	scheduled := func(team string, threshold int, channel string) string {
		return fmt.Sprintf(`{"name":"5xx burst","scope":"team","team_id":"%s","mode":"scheduled","signal":"requests","filters":[{"field":"status","op":"gte","values":["500"]}],"metric":"count","operator":"gte","threshold":%d,"window":"10m","every":"1m","group_by":"model","severity":"critical","cooldown":"30m","channels":["%s"]}`, team, threshold, channel)
	}
	acme := l.createRule(l.acmeUser, l.acmeUserCSRF, scheduled(l.acmeTeam, 5, "acme"))

	// The backtest: what the rule would have matched, from the same scan.
	preview := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/alert-rules/preview", scheduled(l.acmeTeam, 5, "acme"))
	var p alertPreview
	if preview.Code != 200 || json.Unmarshal(preview.Body.Bytes(), &p) != nil || p.Matches != 6 || p.Fired < 1 || len(p.Samples) != 6 || p.ReadStore != "database" || p.BucketSeconds != 600 {
		t.Fatal("preview", preview.Code, preview.Body.String())
	}
	for _, sample := range p.Samples {
		if sample.Team != l.acmeTeam || sample.Status != 500 {
			t.Fatal("the backtest read another team or status", sample)
		}
	}
	if n := l.count(`SELECT count(*) FROM gateway_alerts`); n != 0 {
		t.Fatal("a backtest raised an alert", n)
	}

	// One lease per rule: a second claim finds it taken.
	if _, err := l.db.ClaimAlertRule(ctx, acme.ID, strings.Repeat("a", 32), time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := l.db.ClaimAlertRule(ctx, acme.ID, strings.Repeat("b", 32), time.Minute); err != store.ErrAlertRuleNotDue {
		t.Fatal("two replicas hold one rule", err)
	}
	l.s.runAlertRules(ctx, l.s.config.Load())
	if n := l.count(`SELECT count(*) FROM gateway_alerts`); n != 0 {
		t.Fatal("a leased rule was scanned", n)
	}
	// A scan that lost its lease records nothing.
	if err := l.db.FinishAlertRule(ctx, acme.ID, strings.Repeat("b", 32), store.AlertRuleScan{Outcome: "ok", NextDue: now}); err != store.ErrConflict {
		t.Fatal("finish without the lease", err)
	}
	if err := l.db.FinishAlertRule(ctx, acme.ID, strings.Repeat("a", 32), store.AlertRuleScan{Outcome: "ok", NextDue: now.Add(-time.Second)}); err != nil {
		t.Fatal(err)
	}

	l.s.runAlertRules(ctx, l.s.config.Load())
	list := l.alerts(l.acmeUser, "")
	if len(list.Data) != 1 {
		t.Fatal("scheduled alert", list.Data)
	}
	a := list.Data[0]
	var detail struct {
		Value   float64             `json:"value"`
		Rows    int64               `json:"rows"`
		Group   string              `json:"group"`
		Samples []store.AlertSample `json:"samples"`
	}
	if err := json.Unmarshal(a.Detail, &detail); err != nil || a.RuleID != acme.ID || a.Group != "public" || detail.Value != 6 || detail.Rows != 6 || len(detail.Samples) != alertRuleSamples || a.Notifications != 1 || a.Severity != "critical" {
		t.Fatalf("alert %+v %s", a, a.Detail)
	}
	for _, sample := range detail.Samples {
		if sample.Team != l.acmeTeam {
			t.Fatal("a sample of another team", sample)
		}
	}
	if n := len(l.alerts(l.globexUser, "").Data); n != 0 {
		t.Fatal("globex sees the acme alert", n)
	}
	// Not due again until its interval passes; then the alert repeats
	// without a second notification.
	l.s.runAlertRules(ctx, l.s.config.Load())
	if a := l.alerts(l.acmeUser, "").Data[0]; a.Occurrences != 1 {
		t.Fatal("scanned before due", a.Occurrences)
	}
	l.exec(`UPDATE gateway_alert_rule_state SET next_due_at=clock_timestamp()-interval '1 second' WHERE rule_id=$1`, acme.ID)
	l.s.runAlertRules(ctx, l.s.config.Load())
	if a := l.alerts(l.acmeUser, "").Data[0]; a.Occurrences != 2 || a.Notifications != 1 {
		t.Fatal("repeat", a.Occurrences, a.Notifications)
	}
	if n := l.count(`SELECT count(*) FROM gateway_alert_deliveries WHERE event='alert_rule' AND channel_id='acme'`); n != 1 {
		t.Fatal("deliveries", n)
	}
	var outcome string
	if err := l.sql.QueryRow(ctx, `SELECT outcome FROM gateway_alert_rule_state WHERE rule_id=$1`, acme.ID).Scan(&outcome); err != nil || outcome != "firing" {
		t.Fatal("state", outcome, err)
	}
	// A muted rule records but does not notify.
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/alert-rules/"+acme.ID+"/mute", `{"duration":"1h"}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	// The condition clears: the rule's threshold rises, the alert resolves
	// as the system and the resolution is delivered.
	edit := `{"version":1,"rule":` + scheduled(l.acmeTeam, 100, "acme") + `}`
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "PUT", "/api/v1/admin/alert-rules/"+acme.ID, edit); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	l.s.runAlertRules(ctx, l.s.config.Load())
	resolved := l.alerts(l.acmeUser, "?state=resolved")
	if len(resolved.Data) != 1 || resolved.Data[0].ResolvedBy != "system" {
		t.Fatal("auto-resolve", resolved.Data)
	}
	if n := l.count(`SELECT count(*) FROM gateway_alert_deliveries d JOIN gateway_alert_events e ON e.id=d.alert_id WHERE d.channel_id='acme' AND e.detail->>'state'='resolved'`); n != 1 {
		t.Fatal("resolved delivery", n)
	}

	// An organization rule covers its teams only; a global rule covers all.
	org := l.createRule(l.orgAdmin, l.orgAdminCSRF, `{"name":"Org errors","scope":"organization","organization_id":"`+l.acme+`","mode":"scheduled","signal":"requests","metric":"error_rate","operator":"gte","threshold":0.5,"min_samples":5,"window":"10m","every":"1m"}`)
	global := l.createRule(l.admin, l.csrf, `{"name":"All errors by team","scope":"global","mode":"scheduled","signal":"requests","metric":"error_count","operator":"gte","threshold":5,"window":"10m","every":"1m","group_by":"team"}`)
	l.s.runAlertRules(ctx, l.s.config.Load())
	all := l.alerts(l.admin, "?state=open")
	byRule := map[string][]store.Alert{}
	for _, a := range all.Data {
		byRule[a.RuleID] = append(byRule[a.RuleID], a)
	}
	if len(byRule[org.ID]) != 1 || !strings.Contains(string(byRule[org.ID][0].Detail), `"value":0.75`) || byRule[org.ID][0].OrganizationID != l.acme {
		t.Fatalf("organization rule: 6 of 8 acme requests failed %+v", byRule[org.ID])
	}
	if len(byRule[global.ID]) != 2 {
		t.Fatalf("global rule fires for both teams %+v", byRule[global.ID])
	}
	// The organization admin sees its organization's alert, never the
	// global ones (which name the other tenant's team).
	for _, a := range l.alerts(l.orgAdmin, "?state=open").Data {
		if a.RuleID == global.ID {
			t.Fatal("an organization admin sees a global alert", a)
		}
	}
	if got := l.alerts(l.acmeUser, "?state=open"); len(got.Data) != 0 {
		t.Fatal("a team member sees organization or global alerts", got.Data)
	}

	// A span rule without the span store reports why, per scan.
	spans := l.createRule(l.admin, l.csrf, `{"name":"Span errors","scope":"global","mode":"scheduled","signal":"spans","filters":[{"field":"status","values":["error"]}],"every":"1m"}`)
	l.s.runAlertRules(ctx, l.s.config.Load())
	var class string
	if err := l.sql.QueryRow(ctx, `SELECT coalesce(error_class,'') FROM gateway_alert_rule_state WHERE rule_id=$1`, spans.ID).Scan(&class); err != nil || class != "span_store_disabled" {
		t.Fatal("span rule without the span store", class, err)
	}
	if got := l.asAdmin("POST", "/api/v1/admin/alert-rules/preview", `{"name":"Span errors","scope":"global","mode":"scheduled","signal":"spans"}`); got.Code != 409 || !strings.Contains(got.Body.String(), "span_store_disabled") {
		t.Fatal("span preview", got.Code, got.Body.String())
	}

	// YAML rules are listed read-only and scanned like stored ones.
	editLiveConfig(l.s, func(c *config.Config) {
		c.Alerting.Rules.Items = []config.AlertRule{{ID: "yaml-globex", Name: "Globex 5xx", Scope: "team", TeamID: l.globTeam, Mode: "scheduled", Signal: "requests", Filters: []config.AlertRuleFilter{{Field: "status_class", Values: []string{"5xx"}}}, Window: "10m", Channels: []string{"globex"}}}
	})
	l.s.runAlertRules(ctx, l.s.config.Load())
	yaml := l.alerts(l.globexUser, "?rule_id=yaml-globex")
	if len(yaml.Data) != 1 || !strings.Contains(string(yaml.Data[0].Detail), `"value":40`) {
		t.Fatal("yaml rule", yaml.Data)
	}
	listed := l.do(l.globexUser, "", "GET", "/api/v1/admin/alert-rules", "").Body.String()
	if !strings.Contains(listed, `"id":"yaml-globex"`) || !strings.Contains(listed, `"source":"yaml"`) {
		t.Fatal("yaml rule not listed", listed)
	}
	if got := l.asAdmin("PUT", "/api/v1/admin/alert-rules/yaml-globex", `{"version":1,"rule":{"name":"x","mode":"realtime","signal":"requests","filters":[{"field":"status","values":["500"]}]}}`); got.Code != 409 || !strings.Contains(got.Body.String(), "yaml_owned") {
		t.Fatal("yaml rule edit", got.Code, got.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/alert-rules/yaml-globex/mute", `{"duration":"1h"}`); got.Code != 404 {
		t.Fatal("another tenant mutes a yaml rule", got.Code)
	}
	if got := l.do(l.globexUser, l.globexUserCSRF, "POST", "/api/v1/admin/alert-rules/yaml-globex/mute", `{"duration":"1h"}`); got.Code != 200 {
		t.Fatal("own yaml rule mute", got.Code, got.Body.String())
	}
	rec := httptest.NewRecorder()
	l.s.metrics.Write(rec)
	for _, want := range []string{`gateway_alert_rule_scans_total{outcome="firing"}`, `gateway_alert_rule_scans_total{outcome="error"} 1`, `transition="resolved",severity="critical",scope="team",source="rule"} 1`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatal("metrics miss", want, rec.Body.String())
		}
	}
}

// The built-in rules: a daily spike against the baseline, and deprecated
// models with their last 30 days, each within the rule's scope.
func TestAlertRulesBuiltinPostgres(t *testing.T) {
	l := newAlertLab(t)
	ctx := context.Background()
	now := time.Now()
	// Acme: 5 requests a day for a week, then 60 in the last day. Globex:
	// a steady 30 a day, which must not fire and must not feed Acme's rule.
	for day := 1; day <= 7; day++ {
		at := now.Add(-time.Duration(day)*24*time.Hour - time.Hour)
		l.seedUsage(l.acmeTeam, "public", 200, 5, at)
		l.seedUsage(l.globTeam, "public", 200, 30, at)
	}
	l.seedUsage(l.acmeTeam, "public", 200, 60, now)
	l.seedUsage(l.globTeam, "public", 200, 30, now)
	spike := func(scope, owner string) string {
		return `{"name":"Traffic spike","scope":"` + scope + `",` + owner + `"builtin":"traffic_spike","multiplier":3,"minimum_increase":20,"every":"1m"}`
	}
	// Built-in rules are off until someone creates one.
	if n := l.count(`SELECT count(*) FROM gateway_alert_rules`); n != 0 {
		t.Fatal("a built-in rule exists by default", n)
	}
	l.s.runAlertRules(ctx, l.s.config.Load())
	if n := l.count(`SELECT count(*) FROM gateway_alerts`); n != 0 {
		t.Fatal("a built-in rule ran by default", n)
	}
	acme := l.createRule(l.acmeUser, l.acmeUserCSRF, spike("team", `"team_id":"`+l.acmeTeam+`",`))
	globex := l.createRule(l.globexUser, l.globexUserCSRF, spike("team", `"team_id":"`+l.globTeam+`",`))
	preview := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/alert-rules/preview", spike("team", `"team_id":"`+l.acmeTeam+`",`))
	if preview.Code != 200 || !strings.Contains(preview.Body.String(), `"baseline":5`) || !strings.Contains(preview.Body.String(), `"value":60`) {
		t.Fatal("spike preview", preview.Code, preview.Body.String())
	}
	l.s.runAlertRules(ctx, l.s.config.Load())
	got := l.alerts(l.admin, "")
	if len(got.Data) != 1 || got.Data[0].RuleID != acme.ID {
		t.Fatalf("spike alerts %+v", got.Data)
	}
	var detail struct {
		Kind     string  `json:"kind"`
		Value    float64 `json:"value"`
		Baseline float64 `json:"baseline"`
		Series   []struct {
			Value *float64 `json:"value"`
			Rows  int64    `json:"rows"`
		} `json:"series"`
	}
	if err := json.Unmarshal(got.Data[0].Detail, &detail); err != nil || detail.Kind != "spike" || detail.Value != 60 || detail.Baseline != 5 || len(detail.Series) != 8 || detail.Series[7].Rows != 60 {
		t.Fatalf("spike detail %s", got.Data[0].Detail)
	}
	var outcome string
	if err := l.sql.QueryRow(ctx, `SELECT outcome FROM gateway_alert_rule_state WHERE rule_id=$1`, globex.ID).Scan(&outcome); err != nil || outcome != "ok" {
		t.Fatal("steady traffic", outcome, err)
	}

	// Deprecated models: the declared upstream model covers the gateway
	// model that targets it; only the rule's team is counted.
	deprecated := `{"name":"Deprecated models","scope":"team","team_id":"` + l.globTeam + `","builtin":"deprecated_model_traffic","deprecated_models":[{"model":"upstream-model","date":"2026-12-31"},{"model":"never-used"}],"every":"1m"}`
	rule := l.createRule(l.globexUser, l.globexUserCSRF, deprecated)
	l.s.runAlertRules(ctx, l.s.config.Load())
	found := l.alerts(l.globexUser, "?rule_id="+rule.ID)
	if len(found.Data) != 1 || found.Data[0].Group != "public" {
		t.Fatalf("deprecated alerts %+v", found.Data)
	}
	var dep struct {
		Value    int64  `json:"value"`
		Date     string `json:"deprecation_date"`
		Upstream string `json:"upstream_model"`
		Source   string `json:"deprecation_source"`
		Registry string `json:"registry"`
		Series   []struct {
			Day      string `json:"day"`
			Requests int64  `json:"requests"`
		} `json:"series"`
	}
	if err := json.Unmarshal(found.Data[0].Detail, &dep); err != nil || dep.Value != 240 || dep.Date != "2026-12-31" || dep.Upstream != "upstream-model" || dep.Source != "declared" || dep.Registry != "off" || len(dep.Series) < 30 {
		t.Fatalf("deprecated detail %s", found.Data[0].Detail)
	}
	var total int64
	for _, day := range dep.Series {
		total += day.Requests
	}
	if total != 240 {
		t.Fatal("the 30-day series counts another team", total)
	}
	if n := len(l.alerts(l.acmeUser, "?rule_id="+rule.ID).Data); n != 0 {
		t.Fatal("acme sees the globex deprecation alert", n)
	}
}

// With an analytics store the scans read it: requests from the copy, spans
// from the span table (here the span engine itself), each restricted to
// the rule's teams; a realtime span rule matches the spans the writer keeps.
func TestAlertRulesAnalyticsStoreClickHouse(t *testing.T) {
	conf := clickhouseTestConfig(t)
	l := newAlertLab(t)
	withClickHouse(t, l.s, conf)
	l.s.base.Spans.Engine = config.SpanEngineAnalyticsStore
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"span_store", "request_journey", "analytics_store_usage"} {
			c.Features[f] = true
		}
	})
	l.s.spans = newSpanWriter(l.s, l.s.newSpanSink(l.db), config.SpanStoreWriter{QueueSize: 1024, BatchSize: 100, Flush: 20 * time.Millisecond, MaxConnections: 2})
	l.s.spans.start()
	ctx, stop := context.WithCancel(context.Background())
	done := l.s.StartAlertRules(ctx)
	t.Cleanup(func() {
		stop()
		<-done
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = l.s.spans.shutdown(sctx)
	})
	// A realtime span rule for Acme: every request span of its team.
	realtime := l.createRule(l.acmeUser, l.acmeUserCSRF, `{"name":"Acme request spans","scope":"team","team_id":"`+l.acmeTeam+`","mode":"realtime","signal":"spans","filters":[{"field":"kind","values":["request"]}]}`)
	l.waitFor("the realtime span rule", func() bool {
		set := l.s.alertRules.realtime.Load()
		return set != nil && len(set.spans) == 1
	})
	for i := 0; i < 3; i++ {
		for token, prefix := range map[string]string{testToken: "al-acme-", globexToken: "al-globex-"} {
			if got := l.send(token, "POST", "/v1/chat/completions", prefix+itoa64(int64(i)), `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 {
				t.Fatal(got.Code, got.Body.String())
			}
		}
	}
	l.waitFor("the spans in the analytics store", func() bool {
		rows, err := l.s.analyticsStore.AlertScan(ctx, store.AlertScan{Signal: "spans", From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Minute), Metric: "count", Filters: []config.AlertRuleFilter{{Field: "kind", Values: []string{"request"}}}})
		return err == nil && len(rows) == 1 && rows[0].Rows == 6
	})
	drainCopy(t, l.s, l.db)
	l.waitFor("the realtime span alert", func() bool {
		a := l.alerts(l.acmeUser, "?rule_id="+realtime.ID).Data
		return len(a) == 1 && a[0].Occurrences == 3
	})
	span := l.alerts(l.acmeUser, "?rule_id="+realtime.ID).Data[0]
	if !strings.Contains(string(span.Detail), `"span_id"`) || !strings.Contains(string(span.Detail), "al-acme-") || strings.Contains(string(span.Detail), "al-globex-") {
		t.Fatalf("realtime span alert %s", span.Detail)
	}
	if n := len(l.alerts(l.globexUser, "").Data); n != 0 {
		t.Fatal("globex sees an alert of acme spans", n)
	}

	requests := l.createRule(l.acmeUser, l.acmeUserCSRF, `{"name":"Acme requests","scope":"team","team_id":"`+l.acmeTeam+`","mode":"scheduled","signal":"requests","window":"10m","every":"1m","group_by":"model"}`)
	spans := l.createRule(l.globexUser, l.globexUserCSRF, `{"name":"Globex slow spans","scope":"team","team_id":"`+l.globTeam+`","mode":"scheduled","signal":"spans","filters":[{"field":"kind","values":["request"]}],"metric":"p95_latency_ms","operator":"gt","threshold":0,"window":"10m","every":"1m"}`)
	l.waitFor("both scheduled scans", func() bool {
		return len(l.alerts(l.acmeUser, "?rule_id="+requests.ID).Data) == 1 && len(l.alerts(l.globexUser, "?rule_id="+spans.ID).Data) == 1
	})
	byRequests := l.alerts(l.acmeUser, "?rule_id="+requests.ID).Data[0]
	if !strings.Contains(string(byRequests.Detail), `"read_store":"analytics_store"`) || !strings.Contains(string(byRequests.Detail), `"value":3`) || strings.Contains(string(byRequests.Detail), "al-globex-") || !strings.Contains(string(byRequests.Detail), "al-acme-") {
		t.Fatalf("requests from the copy %s", byRequests.Detail)
	}
	bySpans := l.alerts(l.globexUser, "?rule_id="+spans.ID).Data[0]
	if !strings.Contains(string(bySpans.Detail), `"read_store":"analytics_store"`) || !strings.Contains(string(bySpans.Detail), `"rows":3`) || strings.Contains(string(bySpans.Detail), "al-acme-") || !strings.Contains(string(bySpans.Detail), "al-globex-") {
		t.Fatalf("spans from the analytics store %s", bySpans.Detail)
	}
	// Spend stays on the database even with the copy readable.
	if _, readStore, err := l.s.alertScan(ctx, l.s.config.Load(), store.AlertScan{Signal: "requests", From: time.Now().Add(-time.Hour), To: time.Now(), Metric: "spend_usd", Teams: []string{l.acmeTeam}}); err != nil || readStore != "database" {
		t.Fatal("spend scan", readStore, err)
	}
	// The backtest reads the same engine, inside the same scope.
	preview := l.do(l.globexUser, l.globexUserCSRF, "POST", "/api/v1/admin/alert-rules/preview", `{"name":"p","scope":"team","team_id":"`+l.globTeam+`","mode":"realtime","signal":"spans","filters":[{"field":"kind","values":["request"]}]}`)
	var p alertPreview
	if preview.Code != 200 || json.Unmarshal(preview.Body.Bytes(), &p) != nil || p.ReadStore != "analytics_store" || p.Matches != 3 || p.Fired != 3 || len(p.Samples) != 3 {
		t.Fatal("span preview", preview.Code, preview.Body.String())
	}
	for _, sample := range p.Samples {
		if sample.Team != l.globTeam || sample.SpanID == "" {
			t.Fatal("span preview sample", sample)
		}
	}
}

// Regressions.
func TestAlertRulesRegressionsPostgres(t *testing.T) {
	l := newAlertLab(t)
	ctx := context.Background()
	now := time.Now()

	// An anonymous caller is refused before it learns the flag's state.
	editLiveConfig(l.s, func(c *config.Config) { c.Features["alert_rules"] = false })
	if got := l.do("", "", "GET", "/api/v1/admin/alerts", ""); got.Code != 401 {
		t.Fatal("anonymous with the flag off", got.Code)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features["alert_rules"] = true })

	// One owner's rules are capped, and the cap leaves the others room.
	rule := func(team string) config.AlertRule {
		id, _ := store.NewAlertRuleID()
		return config.AlertRule{ID: id, Name: "r", Scope: "team", TeamID: team, Mode: "realtime", Signal: "requests", Filters: []config.AlertRuleFilter{{Field: "status", Values: []string{"599"}}}}
	}
	for i := 0; i < store.MaxAlertRulesPerOwner; i++ {
		if _, err := l.db.CreateAlertRule(ctx, rule(l.acmeTeam), "req"); err != nil {
			t.Fatal(i, err)
		}
	}
	if _, err := l.db.CreateAlertRule(ctx, rule(l.acmeTeam), "req"); err != store.ErrAlertRuleLimit {
		t.Fatal("one team past its cap", err)
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/alert-rules", `{"name":"x","scope":"team","team_id":"`+l.acmeTeam+`","mode":"realtime","signal":"requests","filters":[{"field":"status","values":["500"]}]}`); got.Code != 409 || !strings.Contains(got.Body.String(), "rule_limit") {
		t.Fatal("cap over the API", got.Code, got.Body.String())
	}
	kept, err := l.db.CreateAlertRule(ctx, rule(l.globTeam), "req")
	if err != nil {
		t.Fatal("another team was blocked by acme's rules", err)
	}

	// A finding of a deleted stored rule is discarded, not reopened.
	if _, err := l.db.RaiseAlert(ctx, store.AlertRaise{RuleID: kept.ID, RuleName: "r", Scope: "team", Team: l.globTeam, Severity: "warning", Title: "t", RequireRule: true}); err != nil {
		t.Fatal(err)
	}
	if err := l.db.DeleteAlertRule(ctx, kept.ID, 1, store.AlertVisibility{All: true}, "req"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.db.RaiseAlert(ctx, store.AlertRaise{RuleID: kept.ID, RuleName: "r", Scope: "team", Team: l.globTeam, Severity: "warning", Title: "t", RequireRule: true}); err != store.ErrIdentityNotFound {
		t.Fatal("a deleted rule raised an alert", err)
	}
	if n := l.count(`SELECT count(*) FROM gateway_alerts WHERE rule_id=$1 AND state<>'resolved'`, kept.ID); n != 0 {
		t.Fatal("an alert of a deleted rule is active", n)
	}

	// More groups fire than one scan raises: the ones past the cap keep
	// their alerts instead of being resolved while they still fire.
	for i := 0; i < alertRuleFiring+5; i++ {
		l.seedUsage(l.globTeam, fmt.Sprintf("model-%02d", i), 500, 2+i, now)
	}
	many := l.createRule(l.globexUser, l.globexUserCSRF, `{"name":"Errors by model","scope":"team","team_id":"`+l.globTeam+`","mode":"scheduled","signal":"requests","metric":"error_count","operator":"gte","threshold":2,"window":"10m","every":"1m","group_by":"model"}`)
	// The lowest group already has an alert from an earlier scan.
	if _, err := l.db.RaiseAlert(ctx, store.AlertRaise{RuleID: many.ID, RuleName: "Errors by model", Scope: "team", Team: l.globTeam, Group: "model-00", Severity: "warning", Title: "earlier"}); err != nil {
		t.Fatal(err)
	}
	l.s.runAlertRules(ctx, l.s.config.Load())
	if n := l.count(`SELECT count(*) FROM gateway_alerts WHERE rule_id=$1 AND state<>'resolved'`, many.ID); n != alertRuleFiring+1 {
		t.Fatal("alerts of a scan with more firing groups than its cap", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_alerts WHERE rule_id=$1 AND group_key='model-00' AND state='open'`, many.ID); n != 1 {
		t.Fatal("a group still firing past the cap was resolved", n)
	}

	// A "below" rule judges the lowest groups first.
	rows, _, err := l.s.alertScan(ctx, l.s.config.Load(), alertRuleScan(config.AlertRule{ID: "x", Name: "x", Scope: "team", TeamID: l.globTeam, Mode: "scheduled", Signal: "requests", Metric: "count", Operator: "lt", Threshold: 5, Window: "10m", GroupBy: "model"}.Applied(), store.AlertScan{Teams: []string{l.globTeam}, Current: store.TeamOrganizations{l.globTeam: l.globex}}, now.Add(-10*time.Minute), now))
	if err != nil || len(rows) == 0 || rows[0].Group != "model-00" || *rows[0].Value != 2 {
		t.Fatal("a below rule does not start at the lowest group", rows, err)
	}

	// The backtest judges windows without any row: a no-traffic rule
	// fires there, as its real scan does.
	preview := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/alert-rules/preview", `{"name":"quiet","scope":"team","team_id":"`+l.acmeTeam+`","mode":"scheduled","signal":"requests","metric":"count","operator":"lte","threshold":0,"window":"1h"}`)
	var p alertPreview
	if preview.Code != 200 || json.Unmarshal(preview.Body.Bytes(), &p) != nil || len(p.Windows) != 24 || p.Fired != 24 {
		t.Fatal("no-traffic backtest", preview.Code, len(p.Windows), p.Fired)
	}

	// The API refuses what would always fire or never run.
	for name, body := range map[string]string{
		"gte zero":        `{"name":"x","scope":"team","team_id":"` + l.globTeam + `","mode":"scheduled","signal":"requests","metric":"error_count"}`,
		"impossible cron": `{"name":"x","scope":"team","team_id":"` + l.globTeam + `","mode":"scheduled","signal":"requests","schedule":"0 0 30 2 *"}`,
	} {
		if got := l.do(l.globexUser, l.globexUserCSRF, "POST", "/api/v1/admin/alert-rules", body); got.Code != 422 {
			t.Fatal(name, got.Code, got.Body.String())
		}
	}
	// A YAML rule inside the session's scope can be muted and says so; an
	// administrator gets each channel's owner lists, a tenant never.
	editLiveConfig(l.s, func(c *config.Config) {
		c.Alerting.Rules.Items = []config.AlertRule{{ID: "yaml-acme", Name: "Acme", Scope: "team", TeamID: l.acmeTeam, Mode: "realtime", Signal: "requests", Filters: []config.AlertRuleFilter{{Field: "status", Values: []string{"599"}}}}}
	})
	listed := l.do(l.orgAdmin, "", "GET", "/api/v1/admin/alert-rules", "").Body.String()
	if !strings.Contains(listed, `"id":"yaml-acme"`) || !strings.Contains(listed, `"can_manage":false,"can_mute":true`) || strings.Contains(listed, "rule_teams") || strings.Contains(listed, l.globTeam) {
		t.Fatal("yaml rule view for its organization admin", listed)
	}
	if all := l.asAdmin("GET", "/api/v1/admin/alert-rules", "").Body.String(); !strings.Contains(all, `"rule_teams":["`+l.globTeam+`"]`) {
		t.Fatal("administrator channel choices", all)
	}
}

// The backtest covers the last 24 hours up to the moment it runs: a
// request recorded earlier in the same second is matched. The clock is
// fixed 700 ms into a second and the request recorded 400 ms before it,
// so a range ending on the last whole second would leave it out.
func TestAlertRulePreviewReadsUpToNowPostgres(t *testing.T) {
	l := newAlertLab(t)
	now := time.Now().UTC().Truncate(time.Second).Add(700 * time.Millisecond)
	l.s.alertRules.now = func() time.Time { return now }
	recorded := store.UsageEvent{At: now.Add(-400 * time.Millisecond), RequestID: "preview-current-second", TraceID: fmt.Sprintf("%032x", now.UnixNano()), Principal: "seed", KeyID: "seed", Team: l.acmeTeam,
		Operation: "chat", Model: "public", Provider: "a", Status: 599, DurationMS: 100}
	if err := l.db.Record(context.Background(), recorded); err != nil {
		t.Fatal(err)
	}
	preview := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/alert-rules/preview", `{"name":"p","scope":"team","team_id":"`+l.acmeTeam+`","mode":"realtime","signal":"requests","filters":[{"field":"status","values":["599"]}]}`)
	var p alertPreview
	if preview.Code != 200 || json.Unmarshal(preview.Body.Bytes(), &p) != nil {
		t.Fatal("preview", preview.Code, preview.Body.String())
	}
	if !p.To.Equal(now) || p.Matches != 1 || p.Fired != 1 || len(p.Samples) != 1 || p.Samples[0].RequestID != recorded.RequestID {
		t.Fatal("a request recorded in the backtest's own second", preview.Body.String())
	}
}

// The prompt-cache built-ins: Acme's hit rate falls from 85% to 15%
// (prompt_cache_hit_drop fires), Globex sits at 5% (prompt_cache_low_hit_rate
// fires) and each team's rule sees only its own requests.
func TestAlertRulesPromptCachePostgres(t *testing.T) {
	l := newAlertLab(t)
	ctx := context.Background()
	now := time.Now()
	for day := 1; day <= 7; day++ {
		at := now.Add(-time.Duration(day)*24*time.Hour - time.Hour)
		l.seedUsage(l.acmeTeam, "public", 200, 60, at)
		l.seedUsage(l.globTeam, "public", 200, 60, at)
	}
	l.seedUsage(l.acmeTeam, "public", 200, 60, now)
	l.seedUsage(l.globTeam, "public", 200, 60, now)
	if _, err := l.sql.Exec(ctx, `UPDATE gateway_usage_events SET measured_input_tokens=1000,cache_read_tokens=CASE WHEN team=$1 AND occurred_at < now()-interval '20 hours' THEN 850 WHEN team=$1 THEN 150 ELSE 50 END,cache_write_tokens=0,cache_write_1h_tokens=0`, l.acmeTeam); err != nil {
		t.Fatal(err)
	}
	drop := `{"name":"Cache drop","scope":"team","team_id":"` + l.acmeTeam + `","builtin":"prompt_cache_hit_drop","group_by":"model","every":"1m"}`
	low := `{"name":"Cache low","scope":"team","team_id":"` + l.globTeam + `","builtin":"prompt_cache_low_hit_rate","group_by":"model","every":"1m"}`
	if r := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/alert-rules/preview", `{"name":"x","scope":"team","team_id":"`+l.acmeTeam+`","builtin":"prompt_cache_low_hit_rate","minimum_increase":0.5,"every":"1m"}`); r.Code != 422 && r.Code != 400 {
		t.Fatal("the floor built-in takes no minimum_increase", r.Code, r.Body.String())
	}
	acme := l.createRule(l.acmeUser, l.acmeUserCSRF, drop)
	globex := l.createRule(l.globexUser, l.globexUserCSRF, low)
	acmeLow := l.createRule(l.acmeUser, l.acmeUserCSRF, `{"name":"Acme low","scope":"team","team_id":"`+l.acmeTeam+`","builtin":"prompt_cache_low_hit_rate","every":"1m"}`)
	l.s.runAlertRules(ctx, l.s.config.Load())
	var d struct {
		Kind     string  `json:"kind"`
		Value    float64 `json:"value"`
		Baseline float64 `json:"baseline"`
		Below    float64 `json:"below"`
	}
	a := l.alerts(l.admin, "?rule_id="+acme.ID)
	if len(a.Data) != 1 || json.Unmarshal(a.Data[0].Detail, &d) != nil || d.Kind != "spike" || math.Abs(d.Value-0.15) > 1e-9 || math.Abs(d.Baseline-0.85) > 1e-9 {
		t.Fatalf("drop alerts %+v %s", a.Data, func() string {
			if len(a.Data) > 0 {
				return string(a.Data[0].Detail)
			}
			return ""
		}())
	}
	g := l.alerts(l.admin, "?rule_id="+globex.ID)
	d = struct {
		Kind     string  `json:"kind"`
		Value    float64 `json:"value"`
		Baseline float64 `json:"baseline"`
		Below    float64 `json:"below"`
	}{}
	if len(g.Data) != 1 || json.Unmarshal(g.Data[0].Detail, &d) != nil || d.Kind != "floor" || math.Abs(d.Value-0.05) > 1e-9 || d.Below != 0.2 {
		t.Fatalf("low alerts %+v", g.Data)
	}
	// Acme's last day is at 15%: under the floor too; its own rule sees
	// only Acme's requests (Globex at 5% would make no difference here).
	if n := len(l.alerts(l.admin, "?rule_id="+acmeLow.ID).Data); n != 1 {
		t.Fatal("acme low", n)
	}
	if n := len(l.alerts(l.acmeUser, "?rule_id="+globex.ID).Data); n != 0 {
		t.Fatal("acme sees the globex alert", n)
	}
}
