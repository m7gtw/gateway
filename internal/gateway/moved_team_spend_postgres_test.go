package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Past spend stays with the organization it was recorded in. A team keeps
// its ID when it moves, so every total, rollup, cost report, request log
// page, budget window, alert scan and audit view must tell what the team
// spent under its former organization from what it spends in the new one:
// the former organization keeps the first and never sees the second, the
// new organization is never charged for the first, and the team's own
// budget runs across the move.

func TestMovedTeamSpendPostgres(t *testing.T)           { runMovedTeamSpend(t, false) }
func TestMovedTeamSpendPostgresClickHouse(t *testing.T) { runMovedTeamSpend(t, true) }

func runMovedTeamSpend(t *testing.T, analyticsStore bool) {
	l := newLadderLab(t, analyticsStore)
	ctx := context.Background()
	team := l.team("Movable", l.acme)
	_, token := l.managedKey(team, "public")
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"usage_valuation", "analytics_rollups", "budget_limits", "tpm_limits", "quota_management", "alert_rules", "audit_explorer", "request_log_export", "budget_charge_reports", traceExplorerFlag} {
			c.Features[f] = true
		}
		// A rate names its provider by an ID of two characters or more.
		c.Providers[0].ID = "upstream"
		for i := range c.Models {
			for j := range c.Models[i].Targets {
				c.Models[i].Targets[j].Provider = "upstream"
			}
		}
		// A budget of each organization and one of the team itself: 8
		// tokens a request at 1 USD per million is 8,000,000 units.
		c.Quotas = config.QuotaConfig{
			Policies: []config.QuotaPolicy{
				{ID: "acme-budget", Subject: config.TenantSubject, SubjectID: l.acme, BudgetUSD: "100", BudgetPeriod: "month"},
				{ID: "globex-budget", Subject: config.TenantSubject, SubjectID: l.globex, BudgetUSD: "100", BudgetPeriod: "month"},
				{ID: "team-budget", Subject: "team", SubjectID: team, BudgetUSD: "100", BudgetPeriod: "month"},
			},
			Rates: []config.QuotaRate{{ProviderID: "upstream", Model: "upstream-model", Connection: config.QuotaConnection(c.Providers[0]), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "moved_v1"}},
		}
	})
	if err := l.s.base.Validate(); err != nil {
		t.Fatal(err)
	}
	// The lab opened its quota state under a base with no policy; this
	// test's base replaces it before any request is admitted.
	l.exec(`DELETE FROM gateway_quota_state`)
	if err := l.s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	used := func(subject, id string) int64 {
		t.Helper()
		var n int64
		if err := l.sql.QueryRow(ctx, `SELECT coalesce(sum(used),0) FROM gateway_quota_counters WHERE subject=$1 AND subject_id=$2 AND dimension='month'`, subject, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// live sends one request with the team's key and waits for its row.
	live := func(when, trace string) {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"a question"}],"max_completion_tokens":8}`))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", "sp-live-"+when)
		r.Header.Set("traceparent", "00-"+trace+"-00f067aa0ba902b7-01")
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal(when, w.Code, w.Body.String())
		}
		l.waitFor("the usage event of "+when, func() bool {
			return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id=$1`, "sp-live-"+when) == 1
		})
	}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	// seed writes n request log rows of one team as they would have been
	// recorded in organization at that moment (empty: none recorded).
	seed := func(name, team, organization string, at time.Time, n int) {
		t.Helper()
		for i := range n {
			e := store.UsageEvent{At: at.Add(time.Duration(i) * time.Second), RequestID: fmt.Sprintf("sp-%s-%d-%d", name, at.Unix(), i), TraceID: fmt.Sprintf("%032x", at.UnixNano()+int64(i)), Principal: "seed", KeyID: "seed", Team: team, Organization: organization, Operation: "chat", Model: "public", Provider: "a", Status: 200, DurationMS: 100}
			in, out := int64(5), int64(3)
			e.InputTokens, e.OutputTokens = &in, &out
			if err := l.db.Record(ctx, e); err != nil {
				t.Fatal(err)
			}
		}
	}
	const afterTrace = "4bf92f3577b34da6a3ce929d0e0e4902"
	// recent is a moment ago, still today (UTC): the whole days below are
	// read from rollups, today never is.
	recent := func() time.Time {
		at := time.Now().Add(-20 * time.Second)
		if at.Before(today) {
			at = today
		}
		return at
	}
	// --- Under Acme: three whole days and a few minutes ago, plus one
	// real request. ---
	for d := 6; d >= 4; d-- {
		seed("before", team, l.acme, today.Add(-time.Duration(d)*24*time.Hour+10*time.Hour), 2)
	}
	seed("before-recent", team, l.acme, recent(), 2)
	// The trace ID of the later request was first seen under Acme.
	if err := l.db.Record(ctx, store.UsageEvent{At: today.Add(-6*24*time.Hour + 11*time.Hour), RequestID: "sp-before-shared-trace", TraceID: afterTrace, Principal: "seed", KeyID: "seed", Team: team, Organization: l.acme, Operation: "chat", Model: "public", Provider: "a", Status: 200, DurationMS: 100}); err != nil {
		t.Fatal(err)
	}
	// Rows with no organization recorded stay with the team.
	seed("none", team, "", today.Add(-5*24*time.Hour+12*time.Hour), 2)
	// Each organization's own team.
	seed("acme-own", l.acmeTeam, l.acme, today.Add(-5*24*time.Hour+9*time.Hour), 3)
	seed("globex-own", l.globTeam, l.globex, today.Add(-3*24*time.Hour+9*time.Hour), 2)
	live("before", "4bf92f3577b34da6a3ce929d0e0e4901")
	if a, g, tm := used(config.TenantSubject, l.acme), used(config.TenantSubject, l.globex), used("team", team); a != 8_000_000 || g != 0 || tm != 8_000_000 {
		t.Fatalf("budget windows before the move: acme=%d globex=%d team=%d", a, g, tm)
	}

	if got := l.asAdmin("PUT", "/api/admin/teams/"+team+"/organization", `{"organization_id":"`+l.globex+`","version":`+l.teamVersion(team)+`}`); got.Code != 200 {
		t.Fatal("move", got.Code, got.Body.String())
	}

	// --- Under Globex: two whole days and a few minutes ago, plus one
	// real request with the same key. ---
	for d := 3; d >= 2; d-- {
		seed("after", team, l.globex, today.Add(-time.Duration(d)*24*time.Hour+10*time.Hour), 2)
	}
	seed("after-recent", team, l.globex, recent(), 3)
	live("after", afterTrace)
	_, secret := l.user(`{"name":"Globex reader","role":"team_admin","organization_id":"` + l.globex + `","team_ids":["` + team + `"]}`)
	reader, _ := l.login(secret)
	// The new organization's administrator, and the administrator of an
	// organization with no team at all.
	_, secret = l.user(`{"name":"Globex admin","role":"org_admin","organization_id":"` + l.globex + `"}`)
	globexAdmin, _ := l.login(secret)
	_, secret = l.user(`{"name":"Initech admin","role":"org_admin","organization_id":"` + l.org("Initech") + `"}`)
	emptyAdmin, _ := l.login(secret)
	// A second administrator of the former organization under a custom
	// role that keeps the request log and leaves the totals out.
	limitedID, secret := l.user(`{"name":"Acme limited","role":"org_admin","organization_id":"` + l.acme + `"}`)
	limited, _ := l.login(secret)
	l.s.SetIdentityRepository(&ceilingRepository{Repository: l.s.identityRepository(), ceilings: map[string][]string{limitedID: {"session:read", "config:read", "logs:read"}}}, 4)

	// What each side holds, in requests.
	const (
		beforeRows = 3*2 + 2 + 1 + 1 // seeded days, recent, the shared trace, the real request
		afterRows  = 2*2 + 3 + 1
		noneRows   = 2
		acmeOwn    = 3
		globexOwn  = 2
	)

	// --- The request path: the key now charges Globex, never Acme. ---
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='sp-live-before' AND organization_id=$1`, l.acme); n != 1 {
		t.Error("the request before the move is not recorded in the former organization")
	}
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='sp-live-after' AND organization_id=$1`, l.globex); n != 1 {
		t.Error("the request after the move is not recorded in the new organization: the key still charges the former one")
	}
	// --- Budget windows. The former organization keeps what was spent
	// there and is not freed; the new one counts from the move; the
	// team's own budget runs across it. ---
	if a, g, tm := used(config.TenantSubject, l.acme), used(config.TenantSubject, l.globex), used("team", team); a != 8_000_000 || g != 8_000_000 || tm != 16_000_000 {
		t.Errorf("budget windows after the move: acme=%d (want 8000000, kept) globex=%d (want 8000000, from the move) team=%d (want 16000000, across the move)", a, g, tm)
	}

	// Nine days back to now: longer than a week, so a report is by day.
	window := "from=" + today.Add(-9*24*time.Hour).Format(time.RFC3339) + "&to=" + time.Now().UTC().Add(30*time.Second).Format(time.RFC3339)
	type report struct {
		Summary struct {
			Requests int64 `json:"requests"`
		} `json:"summary"`
		ByTeam []struct {
			Name     string `json:"name"`
			Requests int64  `json:"requests"`
		} `json:"by_team"`
		RollupCoverage *struct {
			Days int `json:"days"`
		} `json:"rollup_coverage"`
		ReadStore *struct {
			Source string `json:"source"`
		} `json:"read_store"`
	}
	analytics := func(cookie, query string) (int, report) {
		t.Helper()
		got := adminGet(l.s, "/api/admin/analytics?"+window+"&"+query, cookie)
		var v report
		_ = json.Unmarshal(got.Body.Bytes(), &v)
		return got.Code, v
	}
	teamQ := "team=" + team
	// totals checks every reader of the totals; source says where they
	// must have come from.
	totals := func(mode string, check func(report)) {
		t.Helper()
		cases := []struct {
			name, cookie, query string
			code                int
			requests            int64
		}{
			{"the team's reader in the new organization", reader, teamQ, 200, afterRows + noneRows},
			{"the former organization's administrator, the team", l.orgAdmin, teamQ, 200, beforeRows},
			{"the former organization's administrator, its organization", l.orgAdmin, "organization=" + l.acme, 200, beforeRows + acmeOwn},
			{"the former organization's administrator, a team of the other organization", l.orgAdmin, "team=" + l.globTeam, 200, 0},
			{"the former organization's administrator, the other organization", l.orgAdmin, "organization=" + l.globex, 403, 0},
			{"the new organization's administrator, the team", globexAdmin, teamQ, 200, afterRows + noneRows},
			{"the new organization's administrator, its organization", globexAdmin, "organization=" + l.globex, 200, afterRows + noneRows + globexOwn},
			{"the new organization's administrator, a team of the former organization", globexAdmin, "team=" + l.acmeTeam, 200, 0},
			{"the new organization's administrator, the former organization", globexAdmin, "organization=" + l.acme, 403, 0},
			{"the administrator of an organization with no team", emptyAdmin, "", 200, 0},
			{"the administrator of an organization with no team, the moved team", emptyAdmin, teamQ, 200, 0},
			{"the former organization's administrator under a custom role without the totals", limited, teamQ, 403, 0},
			{"a team role of the former organization", l.acmeUser, teamQ, 403, 0},
			{"a team role of the new organization's other team", l.globexUser, teamQ, 403, 0},
			{"the global administrator, the team", l.admin, teamQ, 200, afterRows + noneRows},
			{"the global administrator, the former organization", l.admin, "organization=" + l.acme, 200, beforeRows + acmeOwn},
			{"the global administrator, the new organization", l.admin, "organization=" + l.globex, 200, afterRows + noneRows + globexOwn},
			{"the global administrator, everything", l.admin, "", 200, beforeRows + afterRows + noneRows + acmeOwn + globexOwn},
		}
		for _, c := range cases {
			code, v := analytics(c.cookie, c.query)
			if code != c.code || code == 200 && v.Summary.Requests != c.requests {
				t.Errorf("%s totals, %s: status %d (want %d), requests %d (want %d)", mode, c.name, code, c.code, v.Summary.Requests, c.requests)
			}
			if code == 200 {
				check(v)
			}
		}
		// The organization's own view names the team that left, with what
		// it spent there and nothing of what it spends now.
		_, v := analytics(l.orgAdmin, "organization="+l.acme)
		found := false
		for _, b := range v.ByTeam {
			if b.Name == team {
				found = b.Requests == beforeRows
			}
		}
		if !found {
			t.Errorf("%s totals: the former organization's by-team ranking does not hold the moved team's %d requests: %+v", mode, beforeRows, v.ByTeam)
		}
	}
	totals("request log", func(v report) {
		if v.RollupCoverage != nil {
			t.Error("rollups read with the flag off")
		}
	})

	// --- Rollups: the same totals with the whole days answered from the
	// daily rollups. ---
	if err := l.db.BuildRollups(ctx, today.Add(-9*24*time.Hour), today.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	// A day is trusted once its rollup was built ten minutes after it
	// ended, which every one of these was.
	editLiveConfig(l.s, func(c *config.Config) { c.Features["analytics_rollup_reads"] = true })
	totals("rollup", func(v report) {
		if v.RollupCoverage == nil || v.RollupCoverage.Days < 5 {
			t.Errorf("the report did not read the rollups: %+v", v.RollupCoverage)
		}
	})
	rollupDays := func(cookie, query string) (int, int64) {
		t.Helper()
		got := adminGet(l.s, "/api/admin/analytics/rollups?from="+today.Add(-9*24*time.Hour).Format("2006-01-02")+"&to="+today.Add(-24*time.Hour).Format("2006-01-02")+"&"+query, cookie)
		var v struct {
			Days []struct {
				Requests int64 `json:"requests"`
			} `json:"days"`
		}
		_ = json.Unmarshal(got.Body.Bytes(), &v)
		var n int64
		for _, d := range v.Days {
			n += d.Requests
		}
		return got.Code, n
	}
	// Whole days only: the recent rows and the real requests are today's.
	for _, c := range []struct {
		name, cookie, query string
		requests            int64
	}{
		{"the team's reader in the new organization", reader, teamQ, 2*2 + noneRows},
		{"the former organization's administrator", l.orgAdmin, teamQ, 3*2 + 1},
		{"the global administrator, the team", l.admin, teamQ, 2*2 + noneRows},
	} {
		if code, n := rollupDays(c.cookie, c.query); code != 200 || n != c.requests {
			t.Errorf("rollup days, %s: status %d, requests %d (want %d)", c.name, code, n, c.requests)
		}
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features["analytics_rollup_reads"] = false })

	// --- Cost report: the events it covers follow the same rule. ---
	valued := func(cookie, query string) (int, int64) {
		t.Helper()
		got := adminGet(l.s, "/api/admin/valuation?"+window+"&"+query, cookie)
		var v struct {
			Coverage struct {
				Events int64 `json:"events"`
			} `json:"coverage"`
		}
		_ = json.Unmarshal(got.Body.Bytes(), &v)
		return got.Code, v.Coverage.Events
	}
	for _, c := range []struct {
		name, cookie, query string
		events              int64
	}{
		{"the team's reader in the new organization", reader, teamQ, afterRows + noneRows},
		{"the former organization's administrator", l.orgAdmin, teamQ, beforeRows},
		{"the global administrator, the former organization", l.admin, "organization=" + l.acme, beforeRows + acmeOwn},
	} {
		if code, n := valued(c.cookie, c.query); code != 200 || n != c.events {
			t.Errorf("cost report, %s: status %d, events %d (want %d)", c.name, code, n, c.events)
		}
		// The budget charge comparison covers the same events.
		got := adminGet(l.s, "/api/admin/valuation/consistency?"+window+"&"+c.query, c.cookie)
		var v struct {
			Totals struct {
				Events int64 `json:"events"`
			} `json:"totals"`
		}
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &v) != nil || v.Totals.Events != c.events {
			t.Errorf("charge consistency, %s: status %d, events %d (want %d)", c.name, got.Code, v.Totals.Events, c.events)
		}
	}

	// --- The usage query: an organization is the one a request was
	// recorded in, as a dimension and as a filter. ---
	query := adminGet(l.s, "/api/admin/analytics/query?metrics=calls&group_by=organization&"+window, l.admin)
	var table struct {
		Rows [][]any `json:"rows"`
	}
	_ = json.Unmarshal(query.Body.Bytes(), &table)
	byOrganization := map[string]float64{}
	for _, row := range table.Rows {
		if len(row) == 2 {
			name, _ := row[0].(string)
			byOrganization[name], _ = row[1].(float64)
		}
	}
	if query.Code != 200 || byOrganization[l.acme] != beforeRows+acmeOwn || byOrganization[l.globex] != afterRows+noneRows+globexOwn {
		t.Errorf("usage query by organization: acme=%v (want %d) globex=%v (want %d): %d %s", byOrganization[l.acme], beforeRows+acmeOwn, byOrganization[l.globex], afterRows+noneRows+globexOwn, query.Code, query.Body.String())
	}
	if got := adminGet(l.s, "/api/admin/analytics/query?metrics=calls&group_by=team&organization="+l.acme+"&"+window, l.admin); got.Code != 200 || !strings.Contains(got.Body.String(), team) || !strings.Contains(got.Body.String(), l.acmeTeam) || strings.Contains(got.Body.String(), l.globTeam) {
		t.Errorf("usage query filtered by the former organization does not list the moved team beside its own: %d %s", got.Code, got.Body.String())
	}

	// --- The request log page. ---
	logs := func(mode string, source string) {
		t.Helper()
		page := func(cookie, query string) (int, string, string) {
			got := adminGet(l.s, "/api/admin/logs?limit=100&"+window+"&"+query, cookie)
			var v struct {
				ReadStore *struct {
					Source string `json:"source"`
				} `json:"read_store"`
			}
			_ = json.Unmarshal(got.Body.Bytes(), &v)
			from := ""
			if v.ReadStore != nil {
				from = v.ReadStore.Source
			}
			return got.Code, got.Body.String(), from
		}
		for _, c := range []struct {
			name, cookie, query string
			has, lacks          []string
		}{
			{"the team's reader in the new organization", reader, teamQ, []string{"sp-after-", "sp-live-after", "sp-none-"}, []string{"sp-before-", "sp-live-before"}},
			{"the former organization's administrator, the team", l.orgAdmin, teamQ, []string{"sp-before-", "sp-live-before", "sp-before-recent-"}, []string{"sp-after-", "sp-live-after", "sp-none-", "sp-globex-own-"}},
			{"the former organization's administrator, its organization", l.orgAdmin, "organization=" + l.acme, []string{"sp-before-", "sp-acme-own-"}, []string{"sp-after-", "sp-live-after", "sp-none-", "sp-globex-own-"}},
			{"the former organization's administrator, a team of the other organization", l.orgAdmin, "team=" + l.globTeam, nil, []string{"sp-"}},
			{"the global administrator, the former organization", l.admin, "organization=" + l.acme, []string{"sp-before-", "sp-acme-own-"}, []string{"sp-after-", "sp-none-", "sp-globex-own-"}},
			{"the global administrator, the new organization", l.admin, "organization=" + l.globex, []string{"sp-after-", "sp-none-", "sp-globex-own-"}, []string{"sp-before-", "sp-acme-own-"}},
		} {
			code, body, from := page(c.cookie, c.query)
			if code != 200 || from != source {
				t.Errorf("%s log, %s: status %d, read from %q (want %q)", mode, c.name, code, from, source)
			}
			for _, want := range c.has {
				if !strings.Contains(body, want) {
					t.Errorf("%s log, %s: %s is missing", mode, c.name, want)
				}
			}
			for _, not := range c.lacks {
				if strings.Contains(body, not) {
					t.Errorf("%s log, %s: %s is shown", mode, c.name, not)
				}
			}
		}
		if code, _, _ := page(l.acmeUser, teamQ); code != 403 {
			t.Errorf("%s log: a team role of the former organization reads the moved team: %d", mode, code)
		}
		// A custom role is a ceiling on this path as on every other: the
		// limited administrator keeps the request log it was left with.
		if code, body, _ := page(limited, teamQ); code != 200 || !strings.Contains(body, "sp-before-") || strings.Contains(body, "sp-after-") {
			t.Errorf("%s log, the former organization's administrator under a custom role: %d %s", mode, code, body)
		}
		// The export is the same page as a file.
		for name, c := range map[string]struct {
			cookie     string
			has, lacks string
		}{"the former organization's administrator": {l.orgAdmin, "sp-before-", "sp-after-"}, "the new organization's administrator": {globexAdmin, "sp-after-", "sp-before-"}} {
			got := adminGet(l.s, "/api/admin/logs/export?"+window+"&"+teamQ, c.cookie)
			if got.Code != 200 || !strings.Contains(got.Body.String(), c.has) || strings.Contains(got.Body.String(), c.lacks) {
				t.Errorf("%s log export, %s: %d %s", mode, name, got.Code, got.Body.String())
			}
		}
	}
	logs("database", "")

	// --- Alert scans: a team's rule judges what the team recorded in its
	// current organization; an organization's rule what was recorded in
	// that organization. The rules count the seeded rows of the last
	// minute (the preview's window ends at the current second, which the
	// real requests may share). ---
	matches := func(mode, name, rule string, want int64, store string) {
		t.Helper()
		got := l.asAdmin("POST", "/api/v1/admin/alert-rules/preview", rule)
		var v struct {
			Matches   int64  `json:"matches"`
			ReadStore string `json:"read_store"`
		}
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &v) != nil || v.Matches != want || v.ReadStore != store {
			t.Errorf("%s alert scan, %s: matched %d (want %d) from %q (want %q): %d %s", mode, name, v.Matches, want, v.ReadStore, store, got.Code, got.Body.String())
		}
	}
	rule := func(scope string) string {
		return `{"name":"recent traffic",` + scope + `,"mode":"scheduled","signal":"requests","filters":[{"field":"principal","op":"eq","values":["seed"]}],"metric":"count","operator":"gte","threshold":1,"window":"1h","every":"1m","severity":"info","cooldown":"30m"}`
	}
	scans := func(mode, store string) {
		t.Helper()
		matches(mode, "the team's rule", rule(`"scope":"team","team_id":"`+team+`"`), 3, store)
		matches(mode, "the former organization's rule", rule(`"scope":"organization","organization_id":"`+l.acme+`"`), 2, store)
		matches(mode, "the new organization's rule", rule(`"scope":"organization","organization_id":"`+l.globex+`"`), 3, store)
	}
	scans("database", "database")

	// --- Alerts that name a trace: the alert raised about the trace ID
	// under the former organization does not come back with the trace. ---
	l.exec(`INSERT INTO gateway_alerts(rule_id,rule_name,scope,team_id,group_key,severity,title,detail,first_seen_at,last_seen_at) VALUES
 ('r-before','before','team',$1,'before','info','alert-of-before',jsonb_build_object('trace_id',$2::text),$3,$3),
 ('r-after','after','team',$1,'after','info','alert-of-after',jsonb_build_object('trace_id',$2::text,'request_id','sp-live-after'),clock_timestamp(),clock_timestamp())`, team, afterTrace, today.Add(-6*24*time.Hour+11*time.Hour))
	l.waitFor("the spans of the later request", func() bool {
		_, _, _, err := l.s.traceOfRequest(ctx, "sp-live-after", nil)
		return err == nil
	})
	if got := adminGet(l.s, "/api/v1/admin/traces/"+afterTrace+"/records", reader); got.Code != 200 || !strings.Contains(got.Body.String(), "alert-of-after") || strings.Contains(got.Body.String(), "alert-of-before") {
		t.Errorf("trace alerts for the team's reader: %d %s", got.Code, got.Body.String())
	}

	// --- A live rule's job list: jobs of requests of the former
	// organization are left out. ---
	var evaluator struct {
		ID string `json:"id"`
	}
	if got := l.asAdmin("POST", "/api/v1/admin/evals/evaluators", `{"team_id":"`+team+`","name":"moved-judge","judge_model":"judge","prompt":"Repeat {{input}} and {{output}}","output":{"data_type":"boolean"}}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &evaluator) != nil {
		t.Fatal("evaluator", got.Code, got.Body.String())
	}
	editLiveConfig(l.s, evaluatorsLive)
	// Each job records the organization of the traffic it judged.
	l.exec(`INSERT INTO gateway_eval_jobs(evaluator_id,evaluator_version,team_id,organization_id,scope,target,request_id,kind,status) SELECT $1,1,team,organization_id,'span',request_id,request_id,'live','failed' FROM gateway_usage_events WHERE request_id IN ('sp-live-before','sp-live-after')`, evaluator.ID)
	for name, cookie := range map[string]string{"the team's reader": reader} {
		got := adminGet(l.s, "/api/v1/admin/evals/evaluators/"+evaluator.ID+"/jobs", cookie)
		if got.Code != 200 || !strings.Contains(got.Body.String(), "sp-live-after") || strings.Contains(got.Body.String(), "sp-live-before") {
			t.Errorf("rule jobs for %s: %d %s", name, got.Code, got.Body.String())
		}
	}

	// --- The audit log records the move with both ends, and shows each
	// organization its own side. ---
	audit := func(cookie string) string {
		return adminGet(l.s, "/api/admin/audit?limit=100&from="+time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)+"&to="+time.Now().UTC().Add(30*time.Second).Format(time.RFC3339), cookie).Body.String()
	}
	if body := audit(l.admin); !strings.Contains(body, `"team.organization_move"`) || !strings.Contains(body, team+"/"+l.acme+"/"+l.globex) {
		t.Errorf("the audit log does not record the move with its former and new organization: %s", body)
	}
	if body := audit(l.orgAdmin); !strings.Contains(body, `"team.organization_leave"`) || strings.Contains(body, l.globex) {
		t.Errorf("the former organization's audit view: the team's departure is missing, or names the other organization: %s", body)
	}
	if body := audit(globexAdmin); !strings.Contains(body, `"team.organization"`) || strings.Contains(body, `"team.organization_leave"`) || strings.Contains(body, l.acme) {
		t.Errorf("the new organization's audit view: the team's arrival is missing, or names the other organization: %s", body)
	}

	// --- Alert scans over spans: the request spans of the two real
	// requests, one on each side of the move. The preview's window ends at
	// the current second, so it is read once that second has passed. ---
	sent := time.Now()
	l.waitFor("the spans of the earlier request", func() bool {
		return time.Since(sent) > 1100*time.Millisecond && l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id LIKE 'sp-live-%' AND occurred_at < clock_timestamp() - interval '1 second'`) == 2
	})
	spanRule := func(scope string) string {
		return `{"name":"request spans",` + scope + `,"mode":"scheduled","signal":"spans","filters":[{"field":"kind","op":"eq","values":["request"]},{"field":"principal","op":"eq","values":["svc"]}],"metric":"count","operator":"gte","threshold":1,"window":"1h","every":"1m","severity":"info","cooldown":"30m"}`
	}
	spanStore := "database"
	if analyticsStore {
		spanStore = "analytics_store"
	}
	matches("span", "the team's rule", spanRule(`"scope":"team","team_id":"`+team+`"`), 1, spanStore)
	matches("span", "the former organization's rule", spanRule(`"scope":"organization","organization_id":"`+l.acme+`"`), 1, spanStore)
	matches("span", "the new organization's rule", spanRule(`"scope":"organization","organization_id":"`+l.globex+`"`), 1, spanStore)

	if !analyticsStore {
		return
	}
	// --- The analytics store: the usage copy carries the organization, so
	// the same totals, request log pages and alert scans come from it. ---
	if err := l.s.analyticsStore.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["analytics_store_usage"], c.Features["analytics_store_request_logs"] = true, true
	})
	drainCopy(t, l.s, l.db)
	totals("analytics store", func(v report) {
		if v.ReadStore == nil || v.ReadStore.Source != "clickhouse" {
			t.Errorf("the totals were not read from the analytics store: %+v", v.ReadStore)
		}
	})
	logs("analytics store", "clickhouse")
	scans("analytics store", "analytics_store")
}
