package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Audited manual release of an unknown reservation, against
// PostgreSQL. Two organizations, Acme and Globex, each with a team that
// holds unknown reservations; the global administrator and Acme's
// organization admin use the routes.

type releaseLab struct {
	*orgAdminLab
	orgAdmin, orgAdminCSRF string
	member, memberCSRF     string
	base                   config.QuotaConfig
}

func newReleaseLab(t *testing.T) *releaseLab {
	t.Helper()
	l := &releaseLab{orgAdminLab: newOrgAdminLab(t)}
	editLiveConfig(l.s, func(c *config.Config) {
		for _, flag := range []string{"durable_usage", "budget_limits", "tpm_limits", "quota_management", "quota_finance", "quota_manual_release"} {
			c.Features[flag] = true
		}
	})
	_, secret := l.user(`{"name":"Acme admin","role":"org_admin","organization_id":"` + l.acme + `"}`)
	l.orgAdmin, l.orgAdminCSRF = l.login(secret)
	_, secret = l.user(`{"name":"Acme member","role":"team_admin","organization_id":"` + l.acme + `","team_ids":["` + l.acmeTeam + `"]}`)
	l.member, l.memberCSRF = l.login(secret)
	l.base = config.QuotaConfig{
		Policies: []config.QuotaPolicy{
			{ID: "acme_team", Subject: "team", SubjectID: l.acmeTeam, TPM: 100000, BudgetUSD: "10", BudgetPeriod: "month"},
			{ID: "globex_team", Subject: "team", SubjectID: l.globTeam, TPM: 100000, BudgetUSD: "10", BudgetPeriod: "month"},
		},
		Rates: []config.QuotaRate{{ProviderID: "provider", Model: "exact/upstream", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "release_v1"}},
	}
	return l
}

// unknown admits one call of team and leaves its reservation unknown, as a
// cut stream or an error after the request was sent does.
func (l *releaseLab) unknown(n int, team string) string {
	l.t.Helper()
	a := store.QuotaAdmission{ID: fmt.Sprintf("%032x", n), RequestID: fmt.Sprintf("req-%d", n), KeyID: "key-" + team, TeamID: team, Model: "public", ProviderID: "provider", UpstreamModel: "exact/upstream", Connection: strings.Repeat("a", 64), InputTokens: 1000, OutputTokens: 4000, EnforceTPM: true, EnforceBudget: true}
	ctx := context.Background()
	if _, err := l.db.ReserveQuota(ctx, l.base, a); err != nil {
		l.t.Fatal(err)
	}
	if err := l.db.SettleQuota(ctx, a.ID, nil, nil, false, false); err != nil {
		l.t.Fatal(err)
	}
	return a.ID
}

func (l *releaseLab) used(team, dimension string) int64 {
	l.t.Helper()
	var used int64
	if err := l.sql.QueryRow(context.Background(), `SELECT coalesce(sum(used),0)::bigint FROM gateway_quota_counters WHERE subject='team' AND subject_id=$1 AND dimension=$2`, team, dimension).Scan(&used); err != nil {
		l.t.Fatal(err)
	}
	return used
}

func (l *releaseLab) count(query string, args ...any) int {
	l.t.Helper()
	var n int
	if err := l.sql.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		l.t.Fatal(query, err)
	}
	return n
}

func (l *releaseLab) state(id string) string {
	l.t.Helper()
	var state string
	if err := l.sql.QueryRow(context.Background(), `SELECT state FROM gateway_quota_reservations WHERE id=$1`, id).Scan(&state); err != nil {
		l.t.Fatal(err)
	}
	return state
}

type unknownList struct {
	Items []struct {
		ID             string `json:"id"`
		OrganizationID string `json:"organization_id"`
		TeamID         string `json:"team_id"`
		Releasable     bool   `json:"releasable"`
		Blocked        string `json:"blocked"`
		ReservedUSD    string `json:"reserved_usd"`
		Windows        []struct {
			Subject, Dimension string
			Amount             int64
			Open               bool
		} `json:"windows"`
	} `json:"items"`
	Total        int64  `json:"total"`
	Version      int64  `json:"version"`
	Confirmation string `json:"confirmation"`
}

func (l *releaseLab) list(cookie, csrf, query string) (unknownList, *httptest.ResponseRecorder) {
	l.t.Helper()
	got := l.do(cookie, csrf, "GET", "/api/admin/quota-finance/unknown-reservations"+query, "")
	var out unknownList
	_ = json.Unmarshal(got.Body.Bytes(), &out)
	return out, got
}

func (l *releaseLab) release(cookie, csrf, body string) (store.QuotaManualReleaseResult, *httptest.ResponseRecorder) {
	l.t.Helper()
	got := l.do(cookie, csrf, "POST", "/api/admin/quota-finance/release-unknown", body)
	var out store.QuotaManualReleaseResult
	_ = json.Unmarshal(got.Body.Bytes(), &out)
	return out, got
}

func releaseBody(id string, version int64, reason string, ids ...string) string {
	raw, _ := json.Marshal(map[string]any{"id": id, "version": version, "reason": reason, "confirmation": store.QuotaManualReleaseConfirmation, "reservation_ids": ids})
	return string(raw)
}

func TestQuotaManualReleaseAuditedWithPostgres(t *testing.T) {
	l := newReleaseLab(t)
	first, second, third := l.unknown(1, l.acmeTeam), l.unknown(2, l.acmeTeam), l.unknown(3, l.acmeTeam)
	if got := l.used(l.acmeTeam, "month"); got != 3*5000*1_000_000 {
		t.Fatalf("held budget %d", got)
	}
	page, got := l.list(l.admin, l.csrf, "?team_id="+l.acmeTeam)
	if got.Code != 200 || page.Total != 3 || len(page.Items) != 3 || !page.Items[0].Releasable || page.Items[0].OrganizationID != l.acme || page.Confirmation != store.QuotaManualReleaseConfirmation || got.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("list %d %s", got.Code, got.Body.String())
	}
	// The team's token minute and its money windows, plus the reservation's
	// share of the gateway-wide and provider history.
	if n := len(page.Items[0].Windows); n != 19 {
		t.Fatalf("windows %d %+v", n, page.Items[0].Windows)
	}
	reason := "Vertex stream cut before its fix; no native ID to reconcile"

	// Refusals change nothing: no reason, no confirmation, a stale version,
	// both an ID list and a filter, an unknown ID.
	for name, body := range map[string]string{
		"short reason":    releaseBody("release_one", page.Version, "too short", first),
		"no confirmation": `{"id":"release_one","version":` + fmt.Sprint(page.Version) + `,"reason":"` + reason + `","reservation_ids":["` + first + `"]}`,
		"no version":      `{"id":"release_one","reason":"` + reason + `","confirmation":"` + store.QuotaManualReleaseConfirmation + `","reservation_ids":["` + first + `"]}`,
		"ids and filter":  `{"id":"release_one","version":` + fmt.Sprint(page.Version) + `,"reason":"` + reason + `","confirmation":"` + store.QuotaManualReleaseConfirmation + `","reservation_ids":["` + first + `"],"filter":{"team_id":"x"},"expected_count":1}`,
		"empty filter":    `{"id":"release_one","version":` + fmt.Sprint(page.Version) + `,"reason":"` + reason + `","confirmation":"` + store.QuotaManualReleaseConfirmation + `","filter":{},"expected_count":3}`,
	} {
		if _, got := l.release(l.admin, l.csrf, body); got.Code != 422 && got.Code != 400 {
			t.Fatalf("%s: %d %s", name, got.Code, got.Body.String())
		}
	}
	if _, got := l.release(l.admin, l.csrf, releaseBody("release_one", page.Version+7, reason, first)); got.Code != 409 {
		t.Fatalf("stale version %d %s", got.Code, got.Body.String())
	}
	if _, got := l.release(l.admin, l.csrf, releaseBody("release_one", page.Version, reason, first, strings.Repeat("f", 32))); got.Code != 409 || !strings.Contains(got.Body.String(), "reservation_not_unknown") {
		t.Fatalf("unknown id %d %s", got.Code, got.Body.String())
	}
	if l.state(first) != "unknown" || l.used(l.acmeTeam, "month") != 3*5000*1_000_000 || l.count(`SELECT count(*) FROM gateway_quota_manual_releases`) != 0 {
		t.Fatal("a refused release changed the ledger")
	}

	// One reservation, by ID.
	out, got := l.release(l.admin, l.csrf, releaseBody("release_one", page.Version, reason, first))
	if got.Code != 200 || len(out.Released) != 1 || out.Version != page.Version+1 || !strings.Contains(out.Notice, "may still have charged") {
		t.Fatalf("release %d %s", got.Code, got.Body.String())
	}
	row := out.Released[0]
	if row.ReservationID != first || row.Reason != reason || row.OrganizationID != l.acme || row.TeamID != l.acmeTeam || row.ReservedUSD != "0.005" || row.ReservedTokens != 5000 || !row.ProviderMayHaveCharge || row.Actor == "" || row.RequestID == "" || row.ReleasedAt.IsZero() || len(row.Windows) != 19 {
		t.Fatalf("trail row %+v", row)
	}
	for _, w := range row.Windows {
		if w.Subject == "team" && w.SubjectID != l.acmeTeam || (w.Dimension == "month" && (w.Amount != 5000*1_000_000 || w.AmountUSD != "0.005" || !w.Open)) || (w.Dimension == "tokens" && (w.Amount != 5000 || w.AmountUSD != "")) {
			t.Fatalf("window %+v", w)
		}
	}
	if l.state(first) != "released" || l.used(l.acmeTeam, "month") != 2*5000*1_000_000 {
		t.Fatalf("after release: %s %d", l.state(first), l.used(l.acmeTeam, "month"))
	}
	var action, actor, org string
	var version int64
	if err := l.sql.QueryRow(context.Background(), `SELECT action,actor,coalesce(organization_id,''),version FROM gateway_control_audit WHERE target_id=$1`, first).Scan(&action, &actor, &org, &version); err != nil || action != "quota.reservation.release_unknown" || actor != row.Actor || org != l.acme || version != out.Version {
		t.Fatalf("audit %q %q %q %d %v", action, actor, org, version, err)
	}
	// The same operation again answers what it did and moves nothing; the
	// same ID with another reason is a conflict.
	again, got := l.release(l.admin, l.csrf, releaseBody("release_one", page.Version, reason, first))
	if got.Code != 200 || !again.Idempotent || len(again.Released) != 1 || l.used(l.acmeTeam, "month") != 2*5000*1_000_000 {
		t.Fatalf("repeat %d %s", got.Code, got.Body.String())
	}
	if _, got := l.release(l.admin, l.csrf, releaseBody("release_one", out.Version, "another reason entirely for it", first)); got.Code != 409 {
		t.Fatalf("changed repeat %d %s", got.Code, got.Body.String())
	}
	// Released once: a second operation on it is refused.
	if _, got := l.release(l.admin, l.csrf, releaseBody("release_two", out.Version, reason, first)); got.Code != 409 || !strings.Contains(got.Body.String(), "reservation_not_unknown") {
		t.Fatalf("second release %d %s", got.Code, got.Body.String())
	}
	// The evidence names the manual release; released is not "not charged".
	evidence := l.asAdmin("GET", "/api/admin/quota-finance/evidence?reservation_id="+first, "")
	if evidence.Code != 200 || !strings.Contains(evidence.Body.String(), `"budget_basis":"manual_release_unproven"`) || !strings.Contains(evidence.Body.String(), `"provider_may_have_charged":true`) {
		t.Fatalf("evidence %d %s", evidence.Code, evidence.Body.String())
	}

	// A reservation with a validated measurement settles by reconciliation.
	in, outTokens := int64(900), int64(100)
	if err := l.db.RecordQuotaMeasurement(context.Background(), second, &in, &outTokens, "", nil); err != nil {
		t.Fatal(err)
	}
	page, _ = l.list(l.admin, l.csrf, "?team_id="+l.acmeTeam)
	if page.Total != 2 || page.Items[0].ID != second || page.Items[0].Releasable || page.Items[0].Blocked != "measurement_available" {
		t.Fatalf("measured item %+v", page.Items)
	}
	if _, got := l.release(l.admin, l.csrf, releaseBody("release_three", page.Version, reason, second, third)); got.Code != 409 || !strings.Contains(got.Body.String(), "measurement_available") {
		t.Fatalf("measured release %d %s", got.Code, got.Body.String())
	}
	if l.state(third) != "unknown" {
		t.Fatal("a refused set released one of its members")
	}

	// A filtered set: the count must be the one reviewed.
	filter := `{"id":"release_four","version":%d,"reason":"` + reason + `","confirmation":"` + store.QuotaManualReleaseConfirmation + `","filter":{"team_id":"` + l.globTeam + `","provider_id":"provider"},"expected_count":%d}`
	g1, g2 := l.unknown(11, l.globTeam), l.unknown(12, l.globTeam)
	if _, got := l.release(l.admin, l.csrf, fmt.Sprintf(filter, page.Version, 3)); got.Code != 409 || !strings.Contains(got.Body.String(), "release_count_mismatch") {
		t.Fatalf("count mismatch %d %s", got.Code, got.Body.String())
	}
	set, got := l.release(l.admin, l.csrf, fmt.Sprintf(filter, page.Version, 2))
	if got.Code != 200 || len(set.Released) != 2 || set.Version != page.Version+2 || l.state(g1) != "released" || l.state(g2) != "released" || l.used(l.globTeam, "month") != 0 {
		t.Fatalf("filtered release %d %s", got.Code, got.Body.String())
	}
	trail := l.asAdmin("GET", "/api/admin/quota-finance/manual-releases", "")
	var listed struct {
		Items []store.QuotaManualRelease `json:"items"`
	}
	_ = json.Unmarshal(trail.Body.Bytes(), &listed)
	if trail.Code != 200 || len(listed.Items) != 3 {
		t.Fatalf("trail %d %s", trail.Code, trail.Body.String())
	}

	// The flag is off by default and gates every route.
	editLiveConfig(l.s, func(c *config.Config) { c.Features["quota_manual_release"] = false })
	if _, got := l.list(l.admin, l.csrf, ""); got.Code != 404 {
		t.Fatalf("flag off list %d", got.Code)
	}
	if _, got := l.release(l.admin, l.csrf, releaseBody("release_five", set.Version, reason, third)); got.Code != 404 || l.state(third) != "unknown" {
		t.Fatalf("flag off release %d", got.Code)
	}
}

func TestQuotaManualReleaseOrganizationIsolationWithPostgres(t *testing.T) {
	l := newReleaseLab(t)
	acmeOne, acmeTwo := l.unknown(1, l.acmeTeam), l.unknown(2, l.acmeTeam)
	globexOne := l.unknown(3, l.globTeam)
	reason := "Provider answered 400 after the request was sent"

	// A team administrator holds no release permission.
	if _, got := l.list(l.member, l.memberCSRF, ""); got.Code != 403 {
		t.Fatalf("member list %d %s", got.Code, got.Body.String())
	}
	if _, got := l.release(l.member, l.memberCSRF, releaseBody("member_release", 0, reason, acmeOne)); got.Code != 403 || l.state(acmeOne) != "unknown" {
		t.Fatalf("member release %d %s", got.Code, got.Body.String())
	}
	// The permission is in the organization admin's session, and in the
	// global administrator's.
	for name, cookie := range map[string]string{"org admin": l.orgAdmin, "admin": l.admin} {
		session := l.do(cookie, "", "GET", "/api/admin/session", "")
		if !strings.Contains(session.Body.String(), `"quota_reservations:release"`) {
			t.Fatalf("%s session lacks the permission: %s", name, session.Body.String())
		}
	}
	if session := l.do(l.member, "", "GET", "/api/admin/session", ""); strings.Contains(session.Body.String(), "quota_reservations:release") {
		t.Fatal("a team administrator holds the release permission")
	}

	// The organization admin sees only its organization's reservations,
	// whatever it asks for.
	page, got := l.list(l.orgAdmin, l.orgAdminCSRF, "")
	if got.Code != 200 || page.Total != 2 {
		t.Fatalf("org list %d %s", got.Code, got.Body.String())
	}
	for _, item := range page.Items {
		if item.OrganizationID != l.acme || item.TeamID != l.acmeTeam || !item.Releasable {
			t.Fatalf("org list leaked or blocked %+v", item)
		}
	}
	if _, got := l.list(l.orgAdmin, l.orgAdminCSRF, "?organization_id="+l.globex); got.Code != 403 {
		t.Fatalf("other organization list %d %s", got.Code, got.Body.String())
	}
	if page, _ := l.list(l.orgAdmin, l.orgAdminCSRF, "?team_id="+l.globTeam); page.Total != 0 || len(page.Items) != 0 {
		t.Fatalf("other team listed %+v", page)
	}

	// It cannot release another organization's reservation: by ID it does
	// not exist for it, by filter it matches nothing.
	if _, got := l.release(l.orgAdmin, l.orgAdminCSRF, releaseBody("org_release", page.Version, reason, globexOne)); got.Code != 409 || !strings.Contains(got.Body.String(), "reservation_not_unknown") {
		t.Fatalf("cross organization release %d %s", got.Code, got.Body.String())
	}
	if _, got := l.release(l.orgAdmin, l.orgAdminCSRF, releaseBody("org_release", page.Version, reason, acmeOne, globexOne)); got.Code != 409 || l.state(acmeOne) != "unknown" {
		t.Fatalf("mixed release %d %s", got.Code, got.Body.String())
	}
	byFilter := `{"id":"org_filter","version":%d,"reason":"` + reason + `","confirmation":"` + store.QuotaManualReleaseConfirmation + `","filter":{"team_id":"` + l.globTeam + `"},"expected_count":1}`
	if _, got := l.release(l.orgAdmin, l.orgAdminCSRF, fmt.Sprintf(byFilter, page.Version)); got.Code != 409 || !strings.Contains(got.Body.String(), "release_count_mismatch") {
		t.Fatalf("cross organization filter %d %s", got.Code, got.Body.String())
	}
	otherOrg := `{"id":"org_filter","version":%d,"reason":"` + reason + `","confirmation":"` + store.QuotaManualReleaseConfirmation + `","filter":{"organization_id":"` + l.globex + `"},"expected_count":1}`
	if _, got := l.release(l.orgAdmin, l.orgAdminCSRF, fmt.Sprintf(otherOrg, page.Version)); got.Code != 403 {
		t.Fatalf("other organization filter %d %s", got.Code, got.Body.String())
	}
	if l.state(globexOne) != "unknown" || l.used(l.globTeam, "month") != 5000*1_000_000 {
		t.Fatal("another organization's hold moved")
	}

	// A reservation that also holds a ceiling set from above is the global
	// administrator's to release: here a global budget in force.
	editLiveConfig(l.s, func(c *config.Config) {
		c.Quotas.Policies = append(c.Quotas.Policies, config.QuotaPolicy{ID: "gateway_wide", Subject: "global", SubjectID: "gateway", BudgetUSD: "1000", BudgetPeriod: "month"})
	})
	page, got = l.list(l.orgAdmin, l.orgAdminCSRF, "")
	if got.Code != 200 || len(page.Items) != 2 || page.Items[0].Releasable || page.Items[0].Blocked != "outside_organization" {
		t.Fatalf("wider hold not blocked %d %s", got.Code, got.Body.String())
	}
	if _, got := l.release(l.orgAdmin, l.orgAdminCSRF, releaseBody("org_wide", page.Version, reason, acmeTwo)); got.Code != 403 || !strings.Contains(got.Body.String(), "organization_forbidden") || l.state(acmeTwo) != "unknown" {
		t.Fatalf("wider release %d %s", got.Code, got.Body.String())
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Quotas.Policies = nil })
	page, _ = l.list(l.orgAdmin, l.orgAdminCSRF, "")

	// Its own organization's reservation: released, recorded under the
	// organization, and visible in its audit view and trail only.
	out, got := l.release(l.orgAdmin, l.orgAdminCSRF, releaseBody("org_release", page.Version, reason, acmeOne))
	if got.Code != 200 || len(out.Released) != 1 || out.Released[0].OrganizationID != l.acme || l.state(acmeOne) != "released" {
		t.Fatalf("own release %d %s", got.Code, got.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_control_audit WHERE action='quota.reservation.release_unknown' AND target_id=$1 AND organization_id=$2`, acmeOne, l.acme); n != 1 {
		t.Fatalf("organization audit rows %d", n)
	}
	// The global administrator releases Globex's; Acme's admin never reads it.
	admin, _ := l.list(l.admin, l.csrf, "?organization_id="+l.globex)
	if admin.Total != 1 {
		t.Fatalf("admin organization filter %+v", admin)
	}
	if _, got := l.release(l.admin, l.csrf, releaseBody("admin_release", admin.Version, reason, globexOne)); got.Code != 200 {
		t.Fatalf("admin release %d %s", got.Code, got.Body.String())
	}
	trail := l.do(l.orgAdmin, l.orgAdminCSRF, "GET", "/api/admin/quota-finance/manual-releases", "")
	if trail.Code != 200 || !strings.Contains(trail.Body.String(), acmeOne) || strings.Contains(trail.Body.String(), globexOne) {
		t.Fatalf("org trail %d %s", trail.Code, trail.Body.String())
	}
	if other := l.do(l.orgAdmin, l.orgAdminCSRF, "GET", "/api/admin/quota-finance/manual-releases?organization_id="+l.globex, ""); other.Code != 403 {
		t.Fatalf("other organization trail %d", other.Code)
	}
	audit := l.do(l.orgAdmin, l.orgAdminCSRF, "GET", "/api/admin/audit?action=quota.reservation.release_unknown", "")
	if audit.Code != 200 || !strings.Contains(audit.Body.String(), acmeOne) || strings.Contains(audit.Body.String(), globexOne) {
		t.Fatalf("org audit %d %s", audit.Code, audit.Body.String())
	}
	// Another organization's operation ID is, to this admin, an unused one:
	// the replay neither reads its rows nor reveals that it exists.
	page, _ = l.list(l.orgAdmin, l.orgAdminCSRF, "")
	if out, got := l.release(l.orgAdmin, l.orgAdminCSRF, releaseBody("admin_release", page.Version, reason, globexOne)); got.Code != 409 || !strings.Contains(got.Body.String(), "reservation_not_unknown") || len(out.Released) != 0 {
		t.Fatalf("replay of another organization's operation %d %s", got.Code, got.Body.String())
	}
	// Several reservations go back in one operation: two that share every
	// counter, and one admitted in an earlier day, whose day counter is
	// another row.
	a3, a4, a5 := l.unknown(21, l.acmeTeam), l.unknown(22, l.acmeTeam), l.unknown(23, l.acmeTeam)
	l.exec(`INSERT INTO gateway_quota_counters(subject,subject_id,dimension,window_start,used) SELECT subject,subject_id,dimension,window_start-interval '1 day',5000000000 FROM gateway_quota_counters WHERE dimension='day' AND used>=5000000000`)
	l.exec(`UPDATE gateway_quota_counters SET used=used-5000000000 WHERE dimension='day' AND used>=5000000000 AND window_start=(SELECT max(window_start) FROM gateway_quota_counters WHERE dimension='day')`)
	l.exec(`UPDATE gateway_quota_reservations SET calendar_captured=false,lifetime_captured=false,scope_captured=false,charges=(SELECT jsonb_agg(CASE WHEN ch->>'dimension'='day' THEN jsonb_set(ch,'{window}',to_jsonb(to_char(((ch->>'window')::timestamptz-interval '1 day') AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS"Z"'))) ELSE ch END) FROM jsonb_array_elements(charges) ch) WHERE id=$1`, a5)
	before := l.used(l.acmeTeam, "month")
	page, _ = l.list(l.orgAdmin, l.orgAdminCSRF, "")
	if out, got := l.release(l.orgAdmin, l.orgAdminCSRF, releaseBody("org_set", page.Version, reason, a4, a5, a3)); got.Code != 200 || len(out.Released) != 3 || out.Version != page.Version+3 || l.used(l.acmeTeam, "month") != before-3*5000*1_000_000 {
		t.Fatalf("set release %d %s", got.Code, got.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_quota_counters WHERE dimension='day' AND used<>0 AND window_start<(SELECT max(window_start) FROM gateway_quota_counters WHERE dimension='day')`); n != 0 {
		t.Fatalf("%d counters of the earlier day still hold a released amount", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_quota_counters WHERE dimension='day' AND window_start<(SELECT max(window_start) FROM gateway_quota_counters WHERE dimension='day')`); n == 0 {
		t.Fatal("the earlier day's counters were not set up")
	}
	// The same body under the same ID is another operation for the global
	// administrator: it never answers with an organization admin's rows.
	if _, got := l.release(l.admin, l.csrf, releaseBody("org_set", page.Version+3, reason, a4, a5, a3)); got.Code != 409 || !strings.Contains(got.Body.String(), "version_conflict") {
		t.Fatalf("global replay of an organization operation %d %s", got.Code, got.Body.String())
	}
}

// charge imports one matched provider charge line for a reservation and
// returns what a reconcile-charge request names.
func (l *releaseLab) charge(n int, reservation, amountUSD string) (importID, lineID, sha string) {
	l.t.Helper()
	ctx := context.Background()
	native := fmt.Sprintf("req-native-%d", n)
	if err := l.db.RecordQuotaProviderReceipt(ctx, reservation, native); err != nil {
		l.t.Fatal(err)
	}
	s := financeAuthorStatement(fmt.Sprintf("statement_%d", n), reservation, native)
	s.SourceSHA256 = fmt.Sprintf("%064x", n)
	s.Lines[0].ID = fmt.Sprintf("line-%d", n)
	s.Lines[0].AmountUSD = amountUSD
	var version int64
	if err := l.sql.QueryRow(ctx, `SELECT version FROM gateway_quota_finance_state WHERE id=1`).Scan(&version); err != nil {
		l.t.Fatal(err)
	}
	result, err := l.db.ImportQuotaBilling(ctx, s, version, "import")
	if err != nil || result.Matched != 1 {
		l.t.Fatalf("import %+v %v", result, err)
	}
	return s.ID, s.Lines[0].ID, s.SourceSHA256
}

func (l *releaseLab) reconcileCharge(cookie, csrf, id, importID, lineID, sha string) (map[string]any, *httptest.ResponseRecorder) {
	l.t.Helper()
	var version int64
	if err := l.sql.QueryRow(context.Background(), `SELECT version FROM gateway_quota_finance_state WHERE id=1`).Scan(&version); err != nil {
		l.t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"id": id, "import_id": importID, "line_id": lineID, "source_sha256": sha, "version": version, "confirmation": "ATTEST_PROVIDER_CHARGE_USD_ONLY"})
	got := l.do(cookie, csrf, "POST", "/api/admin/quota-finance/reconcile-charge", string(body))
	out := map[string]any{}
	_ = json.Unmarshal(got.Body.Bytes(), &out)
	return out, got
}

// A provider charge that arrives after a manual release goes back into the
// windows the release gave back that are still open.
func TestQuotaManualReleaseChargeArrivesLaterWithPostgres(t *testing.T) {
	l := newReleaseLab(t)
	reason := "No export yet; released to unblock the team budget"
	full, rolled, zero, other := l.unknown(1, l.acmeTeam), l.unknown(2, l.acmeTeam), l.unknown(3, l.acmeTeam), l.unknown(4, l.globTeam)
	page, _ := l.list(l.admin, l.csrf, "")
	if _, got := l.release(l.admin, l.csrf, releaseBody("release_all", page.Version, reason, full, rolled, zero, other)); got.Code != 200 {
		t.Fatalf("release %d %s", got.Code, got.Body.String())
	}
	if l.used(l.acmeTeam, "month") != 0 || l.used(l.acmeTeam, "day") != 0 {
		t.Fatal("the release left a hold")
	}

	// A charge smaller than the hold re-applies only the charge, to every
	// money window still open, and never to a token window.
	importID, lineID, sha := l.charge(1, full, "0.000010")
	out, got := l.reconcileCharge(l.admin, l.csrf, "charge_full", importID, lineID, sha)
	if got.Code != 200 || out["state"] != "released_charge_reapplied" || out["budget_basis"] != "manual_release_charge_attested" || out["amount_usd"] != "0.00001" {
		t.Fatalf("reapply %d %s", got.Code, got.Body.String())
	}
	for _, dimension := range []string{"day", "week", "month", "quarter", "year", "lifetime"} {
		if used := l.used(l.acmeTeam, dimension); used != 10_000_000 {
			t.Fatalf("%s holds %d after the charge", dimension, used)
		}
	}
	if l.used(l.acmeTeam, "tokens") != 0 || l.state(full) != "released" {
		t.Fatal("a dollar charge re-held tokens or reopened the reservation")
	}
	charge, _ := out["released_charge"].(map[string]any)
	if charge["windows_applied"] != float64(18) || charge["windows_skipped"] != float64(0) || charge["charged_usd"] != "0.00001" {
		t.Fatalf("charge record %v", charge)
	}
	// Once per reservation and per line: a repeat changes nothing, another
	// operation on the same line or reservation is a conflict.
	again, got := l.reconcileCharge(l.admin, l.csrf, "charge_full", importID, lineID, sha)
	if got.Code != 200 || again["idempotent"] != true || l.used(l.acmeTeam, "month") != 10_000_000 {
		t.Fatalf("repeat %d %s", got.Code, got.Body.String())
	}
	if _, got := l.reconcileCharge(l.admin, l.csrf, "charge_again", importID, lineID, sha); got.Code != 409 || l.used(l.acmeTeam, "month") != 10_000_000 {
		t.Fatalf("second operation %d %s", got.Code, got.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_control_audit WHERE action='quota.reservation.release_charge_reapplied' AND target_id=$1 AND organization_id=$2`, full, l.acme); n != 1 {
		t.Fatalf("audit rows %d", n)
	}
	evidence := l.asAdmin("GET", "/api/admin/quota-finance/evidence?reservation_id="+full, "")
	if !strings.Contains(evidence.Body.String(), `"budget_basis":"manual_release_charge_attested"`) || !strings.Contains(evidence.Body.String(), `"reconciled_charge_usd":"0.00001"`) || strings.Contains(evidence.Body.String(), "manual_release_unproven") {
		t.Fatalf("evidence %s", evidence.Body.String())
	}

	// A window that rolled over since the release takes nothing, and the
	// record says so; the windows still open take the charge.
	l.exec(`UPDATE gateway_quota_manual_releases SET windows=(SELECT jsonb_agg(CASE WHEN w->>'dimension'='day' THEN jsonb_set(w,'{window_start}',to_jsonb(to_char(((w->>'window_start')::timestamptz-interval '1 day') AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS"Z"'))) ELSE w END) FROM jsonb_array_elements(windows) w) WHERE reservation_id=$1`, rolled)
	importID, lineID, sha = l.charge(2, rolled, "0.000020")
	out, got = l.reconcileCharge(l.admin, l.csrf, "charge_rolled", importID, lineID, sha)
	charge, _ = out["released_charge"].(map[string]any)
	if got.Code != 200 || charge["windows_applied"] != float64(15) || charge["windows_skipped"] != float64(3) || !strings.Contains(got.Body.String(), `"skipped":"window_rolled_over"`) {
		t.Fatalf("rolled over %d %s", got.Code, got.Body.String())
	}
	if l.used(l.acmeTeam, "day") != 10_000_000 || l.used(l.acmeTeam, "month") != 30_000_000 {
		t.Fatalf("after the rolled-over charge: day %d month %d", l.used(l.acmeTeam, "day"), l.used(l.acmeTeam, "month"))
	}
	if n := l.count(`SELECT count(*) FROM gateway_quota_counters WHERE dimension='day' AND used<>0 AND window_start<(SELECT max(window_start) FROM gateway_quota_counters WHERE dimension='day')`); n != 0 {
		t.Fatal("a rolled-over window was charged")
	}

	// A zero charge re-applies nothing and is recorded.
	importID, lineID, sha = l.charge(3, zero, "0")
	out, got = l.reconcileCharge(l.admin, l.csrf, "charge_zero", importID, lineID, sha)
	charge, _ = out["released_charge"].(map[string]any)
	if got.Code != 200 || charge["windows_applied"] != float64(0) || charge["windows_skipped"] != float64(18) || !strings.Contains(got.Body.String(), `"skipped":"zero_charge"`) || l.used(l.acmeTeam, "month") != 30_000_000 {
		t.Fatalf("zero charge %d %s", got.Code, got.Body.String())
	}

	// Organization isolation: the other organization's charge moves only its
	// counters, and each organization admin reads only its own trail and audit.
	importID, lineID, sha = l.charge(4, other, "0.000040")
	if _, got := l.reconcileCharge(l.orgAdmin, l.orgAdminCSRF, "charge_other", importID, lineID, sha); got.Code != 403 {
		t.Fatalf("an organization admin attested a charge: %d %s", got.Code, got.Body.String())
	}
	if _, got := l.reconcileCharge(l.admin, l.csrf, "charge_other", importID, lineID, sha); got.Code != 200 || l.used(l.globTeam, "month") != 40_000_000 || l.used(l.acmeTeam, "month") != 30_000_000 {
		t.Fatalf("other organization %d %s", got.Code, got.Body.String())
	}
	trail := l.do(l.orgAdmin, l.orgAdminCSRF, "GET", "/api/admin/quota-finance/manual-releases", "")
	if trail.Code != 200 || !strings.Contains(trail.Body.String(), `"id":"charge_full"`) || !strings.Contains(trail.Body.String(), `"id":"charge_zero"`) || strings.Contains(trail.Body.String(), "charge_other") || strings.Contains(trail.Body.String(), other) {
		t.Fatalf("org trail %d %s", trail.Code, trail.Body.String())
	}
	audit := l.do(l.orgAdmin, l.orgAdminCSRF, "GET", "/api/admin/audit?action=quota.reservation.release_charge_reapplied", "")
	if audit.Code != 200 || !strings.Contains(audit.Body.String(), full) || strings.Contains(audit.Body.String(), other) {
		t.Fatalf("org audit %d %s", audit.Code, audit.Body.String())
	}
	// Two matched charge lines for one released call are ambiguous: neither
	// is applied, as for any reservation.
	twice := l.unknown(6, l.acmeTeam)
	page, _ = l.list(l.admin, l.csrf, "")
	if _, got := l.release(l.admin, l.csrf, releaseBody("release_twice", page.Version, reason, twice)); got.Code != 200 {
		t.Fatalf("release %d %s", got.Code, got.Body.String())
	}
	importID, lineID, sha = l.charge(6, twice, "0.000010")
	second := financeAuthorStatement("statement_60", twice, "req-native-6")
	second.SourceSHA256, second.Lines[0].ID = fmt.Sprintf("%064x", 60), "line-60"
	var financeVersion int64
	if err := l.sql.QueryRow(context.Background(), `SELECT version FROM gateway_quota_finance_state WHERE id=1`).Scan(&financeVersion); err != nil {
		t.Fatal(err)
	}
	if result, err := l.db.ImportQuotaBilling(context.Background(), second, financeVersion, "import"); err != nil || result.Matched != 1 {
		t.Fatalf("second line %+v %v", result, err)
	}
	if _, got := l.reconcileCharge(l.admin, l.csrf, "charge_twice", importID, lineID, sha); got.Code != 422 || l.used(l.acmeTeam, "month") != 30_000_000 {
		t.Fatalf("ambiguous charge %d %s", got.Code, got.Body.String())
	}
	// An operation ID names one finance operation of either kind.
	plain := l.unknown(7, l.acmeTeam)
	importID, lineID, sha = l.charge(7, plain, "0.000010")
	if _, got := l.reconcileCharge(l.admin, l.csrf, "charge_full", importID, lineID, sha); got.Code != 409 || l.state(plain) != "unknown" {
		t.Fatalf("reused operation id %d %s", got.Code, got.Body.String())
	}
	// The finance report counts the attestations of released reservations.
	report := l.asAdmin("GET", "/api/admin/quota-finance/report", "")
	if !strings.Contains(report.Body.String(), `"usd_reconciliations":4`) {
		t.Fatalf("report %s", report.Body.String())
	}
	// A reservation that was never released keeps the ordinary path: a zero
	// charge proves nothing for it.
	held := l.unknown(5, l.acmeTeam)
	importID, lineID, sha = l.charge(5, held, "0")
	if _, got := l.reconcileCharge(l.admin, l.csrf, "charge_held", importID, lineID, sha); got.Code != 422 || l.state(held) != "unknown" {
		t.Fatalf("zero charge on a held reservation %d %s", got.Code, got.Body.String())
	}
}
