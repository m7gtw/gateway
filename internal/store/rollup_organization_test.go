package store

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/m7gtw/gateway/internal/config"
)

// seedMovedTeam writes a team that moved from org_a to org_b with request
// log rows on three whole UTC days: four recorded in org_a, three in
// org_b, two that record no organization. It returns the first day.
func seedMovedTeam(t *testing.T, s *Store, ctx context.Context) time.Time {
	t.Helper()
	first := time.Now().UTC().Truncate(24 * time.Hour).Add(-4 * 24 * time.Hour)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_organizations(id,name,source) VALUES('org_a','A','console'),('org_b','B','console');
INSERT INTO gateway_teams(id,name,source,organization_id) VALUES('moved','Moved','console','org_b'),('stays','Stays','console','org_a')`); err != nil {
		t.Fatal(err)
	}
	for _, rows := range []struct {
		day          int
		team, org    string
		n            int
		organization bool
	}{{0, "moved", "org_a", 4, true}, {0, "stays", "org_a", 1, true}, {1, "moved", "org_b", 3, true}, {2, "moved", "", 2, false}} {
		var org any
		if rows.organization {
			org = rows.org
		}
		if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,input_tokens,output_tokens,organization_id)
SELECT $1::timestamptz+g*interval '1 minute','r-'||$2||'-'||$5::int||'-'||g,'','p','k',$2,'chat','m','a',200,10,5,3,$3 FROM generate_series(1,$4::int) g`, first.Add(time.Duration(rows.day)*24*time.Hour+10*time.Hour), rows.team, org, rows.n, rows.day); err != nil {
			t.Fatal(err)
		}
	}
	return first
}

// TestMovedTeamSpendUpgradePostgres runs the store side of "spend after a
// team moves" over one database (each database costs every migration): the
// two upgrades, then the reads a rule makes and a declared move.
func TestMovedTeamSpendUpgradePostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	first := seedMovedTeam(t, s, ctx)
	t.Run("rollups", func(t *testing.T) { rollupOrganizationUpgrade(t, s, ctx, first) })
	t.Run("usage copy", func(t *testing.T) { copyOrganizationUpgrade(t, s, ctx) })
	t.Run("key savings, organization plans and departures", func(t *testing.T) { movedTeamOrganizationReads(t, s, ctx, first) })
	t.Run("rule reads and a declared move", func(t *testing.T) { movedTeamStoreReads(t, s, ctx, first) })
}

// movedTeamOrganizationReads: what an organization administrator reads
// through its organization at the store: a key's savings on each side of
// the move, the organization's own plan (the one that governs those reads,
// failing closed), and the record of the teams that left, rebuilt from the
// audit log for moves made before it existed.
func movedTeamOrganizationReads(t *testing.T, s *Store, ctx context.Context, first time.Time) {
	// The seed's key "k" served the moved team on both sides; give each
	// row a cache hit so it enters the savings report.
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_usage_events SET cache_kind='exact' WHERE team='moved'`); err != nil {
		t.Fatal(err)
	}
	for filter, want := range map[string]int64{
		"":                                   9, // a gateway-wide reader: every row of the key
		"moved":                              5, // the team's reader: its current organization and the rows that record none
		RecordedTeamFilter("org_a", "moved"): 4, // the former organization's administrator
		RecordedTeamFilter("org_a", "stays"): 0,
	} {
		rows, err := s.KeySavings(ctx, "k", filter, first, first.Add(4*24*time.Hour))
		if err != nil {
			t.Fatal(filter, err)
		}
		var n int64
		for _, r := range rows {
			n += r.Requests
		}
		if n != want {
			t.Errorf("key savings under filter %q: %d requests (want %d)", filter, n, want)
		}
		turns, _, err := s.KeyRoutedTurns(ctx, "k", filter, first, first.Add(4*24*time.Hour))
		if err != nil || len(turns) != 0 {
			t.Fatal("routed turns", filter, len(turns), err)
		}
	}

	// The organization's own plan.
	right := config.EntitlementRights()[0]
	base := config.PlanEntitlementsConfig{OrganizationCeilings: true,
		Plans:                []config.EntitlementPlan{{ID: "org-plan", Name: "Organization plan", Rights: []string{right}}, {ID: "off-plan", Name: "Disabled plan", Rights: []string{right}, Disabled: true}},
		OrganizationBindings: []config.OrganizationPlanBinding{{OrganizationID: "org_a", PlanID: "org-plan"}, {OrganizationID: "org_b", PlanID: "off-plan"}}}
	for name, c := range map[string]struct {
		base         config.PlanEntitlementsConfig
		organization string
		want         bool
	}{
		"an organization whose plan includes the right": {base, "org_a", true},
		"an organization whose plan is disabled":        {base, "org_b", false},
		"an organization with no plan":                  {base, "org_default", false},
		"organization plans switched off":               {config.PlanEntitlementsConfig{Plans: base.Plans, OrganizationBindings: base.OrganizationBindings}, "org_a", false},
	} {
		rights, err := s.OrganizationFeatureRights(ctx, c.base, c.organization)
		if err != nil || rights[right] != c.want {
			t.Errorf("%s: right held %t (want %t): %v", name, rights[right], c.want, err)
		}
	}

	// Migration 237 from the audit log: the team was created in org_a and
	// later entered org_b.
	if _, err := s.pool.Exec(ctx, `DROP TABLE gateway_team_departures; DELETE FROM gateway_schema_migrations WHERE version=237;
INSERT INTO gateway_identity_audit(action,target_id,actor,request_id,organization_id,occurred_at) VALUES
 ('team.create','moved','admin','r1','org_a',now()-interval '3 days'),('team.organization','moved','admin','r2','org_b',now()-interval '1 day'),
 ('team.create','stays','admin','r3','org_a',now()-interval '3 days'),('team.organization','stays','admin','r4','org_a',now()-interval '2 days')`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return migrateTeamDepartures(ctx, tx) }); err != nil {
			t.Fatal(err)
		}
	}
	former, err := s.FormerTeams(ctx, "org_a")
	if err != nil || len(former) != 1 || former[0].ID != "moved" || former[0].Name != "Moved" || time.Since(former[0].LeftAt) < 23*time.Hour {
		t.Fatalf("the teams that left org_a, rebuilt from the audit log: %+v %v", former, err)
	}
	if former, err := s.FormerTeams(ctx, "org_b"); err != nil || len(former) != 0 {
		t.Fatalf("org_b lost no team: %+v %v", former, err)
	}
	// A team that comes back is one of the organization's teams again.
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_teams SET organization_id='org_a' WHERE id='moved'`); err != nil {
		t.Fatal(err)
	}
	if former, err := s.FormerTeams(ctx, "org_a"); err != nil || len(former) != 0 {
		t.Fatalf("a team that came back is still listed as having left: %+v %v", former, err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_teams SET organization_id='org_b' WHERE id='moved'`); err != nil {
		t.Fatal(err)
	}
}

// rollupOrganizationUpgrade: migration 213 stops trusting every rollup built
// before the organization joined the key, queues those days, and the
// one-time rebuild works through the queue a bounded number of days at a
// time; after it a team's past spend is read from the rollups of the
// organization it was in.
func rollupOrganizationUpgrade(t *testing.T, s *Store, ctx context.Context, first time.Time) {
	last := first.Add(2 * 24 * time.Hour)
	// The schema of the release before: no organization in the key, no
	// queue (nor what a later migration adds to it), and the three days
	// built.
	if _, err := s.pool.Exec(ctx, `DROP TABLE gateway_usage_rollup_stage,gateway_usage_rollup_rebuild,gateway_usage_rollup_slices;
ALTER TABLE gateway_usage_rollups DROP CONSTRAINT gateway_usage_rollups_pkey, DROP COLUMN organization_id;
ALTER TABLE gateway_usage_rollups ADD PRIMARY KEY(day,team,key_id,principal,model,provider,operation);
DELETE FROM gateway_schema_migrations WHERE version IN (213,235,238);
INSERT INTO gateway_usage_rollups(day,team,key_id,principal,model,provider,operation,requests,success,errors,input_tokens,output_tokens,token_reports,duration_ms_sum,calls)
 SELECT (occurred_at AT TIME ZONE 'UTC')::date,team,key_id,principal,model,provider,operation,count(*),count(*),0,sum(input_tokens),sum(output_tokens),count(*),sum(duration_ms),count(*) FROM gateway_usage_events GROUP BY 1,2,3,4,5,6,7`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_usage_rollup_days(day,built_at) SELECT d::date,d+interval '2 days' FROM generate_series($1::date,$2::date,interval '1 day') d`, first, last); err != nil {
		t.Fatal(err)
	}
	migrate := func() {
		t.Helper()
		for _, step := range []func(context.Context, pgx.Tx) error{migrateRollupOrganization, migrateRollupStaging, migrateRollupSlices} {
			if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return step(ctx, tx) }); err != nil {
				t.Fatal(err)
			}
		}
	}
	migrate()
	migrate() // applied once
	count := func(sql string, args ...any) int {
		t.Helper()
		var n int
		if err := s.pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if markers, queued := count(`SELECT count(*) FROM gateway_usage_rollup_days`), count(`SELECT count(*) FROM gateway_usage_rollup_rebuild`); markers != 0 || queued != 3 {
		t.Fatalf("after the migration: %d markers (want 0), %d days queued (want 3)", markers, queued)
	}
	// A replica of the release before cannot write a day without the
	// organization under a marker that says it is complete.
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_usage_rollups(day,team,key_id,principal,model,provider,operation,requests,success,errors,input_tokens,output_tokens,token_reports,duration_ms_sum,calls) VALUES(current_date,'x','k','p','m','a','chat',1,1,0,0,0,0,0,1)`); err == nil {
		t.Fatal("a rollup row without its organization was accepted")
	}
	filter := func(team string) Filter {
		return Filter{From: first.Add(-6 * 24 * time.Hour), To: last.Add(24 * time.Hour), Team: team, RollupReads: true}
	}
	requests := func(team string) (int64, bool) {
		t.Helper()
		f := filter(team)
		coverage, err := s.rollupSpan(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		v, err := s.Summary(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		return v.Requests, coverage != nil
	}
	// Until a day is rebuilt it is read from the request log, never from
	// the rollup rows of before; the rollup list reports it missing.
	if n, rolled := requests("moved"); n != 5 || rolled {
		t.Fatalf("before the rebuild the team in its current organization reads %d requests (want 5), from rollups: %t", n, rolled)
	}
	if n, _ := requests(OrganizationTeamFilter("org_a")); n != 5 {
		t.Fatalf("before the rebuild the former organization reads %d requests (want 5)", n)
	}
	if r, err := s.Rollups(ctx, first, last, ""); err != nil || len(r.Days) != 0 || len(r.Missing) != 3 || len(r.Models) != 0 {
		t.Fatalf("days waiting for their rebuild are listed as built: %+v %v", r, err)
	}
	// The rebuild: newest day first, a bounded number per run, resumable.
	if rebuilt, _, remaining, err := s.RebuildPendingRollups(ctx, 2); err != nil || rebuilt != 2 || remaining != 1 {
		t.Fatalf("first run: rebuilt %d (want 2), remaining %d (want 1): %v", rebuilt, remaining, err)
	}
	if n := count(`SELECT count(*) FROM gateway_usage_rollup_days WHERE day=$1::date`, first); n != 0 {
		t.Fatal("the oldest day was rebuilt before the newer ones")
	}
	if n := count(`SELECT count(*) FROM gateway_usage_rollups WHERE day=$1::date AND organization_id=''`, first); n == 0 {
		t.Fatal("the rollup rows of a day still queued were removed before its rebuild")
	}
	if rebuilt, _, remaining, err := s.RebuildPendingRollups(ctx, 2); err != nil || rebuilt != 1 || remaining != 0 {
		t.Fatalf("second run: rebuilt %d (want 1), remaining %d (want 0): %v", rebuilt, remaining, err)
	}
	if rebuilt, _, remaining, err := s.RebuildPendingRollups(ctx, 2); err != nil || rebuilt != 0 || remaining != 0 {
		t.Fatalf("a run with nothing queued: rebuilt %d, remaining %d: %v", rebuilt, remaining, err)
	}
	if n := count(`SELECT count(*) FROM gateway_usage_rollups WHERE day=$1::date AND team='moved' AND organization_id='org_a' AND requests=4`, first); n != 1 {
		t.Fatal("the rebuilt day does not hold the team's requests under the organization they ran in")
	}
	if n := count(`SELECT count(*) FROM gateway_usage_rollups WHERE day=$1::date AND organization_id=''`, first); n != 0 {
		t.Fatal("the rollup rows of before survived their day's rebuild")
	}
	// The same totals, now from the rollups, for every form of the filter.
	for team, want := range map[string]int64{
		"moved":                               5, // org_b's three and the two that record none
		OrganizationTeamFilter("org_a"):       5, // the moved team's four and the team that stays
		RecordedTeamFilter("org_a", "moved"):  4,
		OrganizationTeamFilter("org_b"):       5,
		RecordedTeamFilter("org_b", "moved"):  5,
		RecordedTeamFilter("org_b", "stays"):  0,
		RecordedTeamFilter("org_a", "absent"): 0,
		"":                                    10,
	} {
		if n, rolled := requests(team); n != want || !rolled {
			t.Errorf("after the rebuild filter %q reads %d requests (want %d), from rollups: %t", team, n, want, rolled)
		}
		f := filter(team)
		f.RollupReads = false
		if v, err := s.Summary(ctx, f); err != nil || v.Requests != want {
			t.Errorf("filter %q reads %d requests from the request log (want %d): %v", team, v.Requests, want, err)
		}
	}
	if r, err := s.Rollups(ctx, first, last, RecordedTeamFilter("org_a", "moved")); err != nil || len(r.Days) != 3 || len(r.Missing) != 0 || r.Days[0].Requests != 4 || r.Days[1].Requests != 0 || r.Days[2].Requests != 0 {
		t.Fatalf("the former organization's rollup days of the moved team: %+v %v", r, err)
	}
	// The periodic build of a queued day takes it off the queue too.
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_usage_rollup_rebuild(day) VALUES($1::date)`, first); err != nil {
		t.Fatal(err)
	}
	if err := s.BuildRollups(ctx, first, first); err != nil {
		t.Fatal(err)
	}
	if n := count(`SELECT count(*) FROM gateway_usage_rollup_rebuild`); n != 0 {
		t.Fatal("a day built by the periodic job stayed queued")
	}
}

// copyOrganizationUpgrade: migration 214 fences replicas of the release
// before out of the usage copy, and starts the one-time backfill only when
// that release had copied rows.
func copyOrganizationUpgrade(t *testing.T, s *Store, ctx context.Context) {
	revert := func(state string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, `DROP TABLE gateway_analytics_copy_organization;
ALTER TABLE gateway_analytics_copy_state RENAME COLUMN `+usageCopyCursor+` TO cursor_id;
DELETE FROM gateway_schema_migrations WHERE version=214;
UPDATE gateway_analytics_copy_state SET `+state+` WHERE id=1`); err != nil {
			t.Fatal(err)
		}
	}
	migrate := func() {
		t.Helper()
		if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return migrateCopyOrganization(ctx, tx) }); err != nil {
			t.Fatal(err)
		}
	}
	pending := func() (cursor, target int64, unfinished bool) {
		t.Helper()
		if err := s.pool.QueryRow(ctx, `SELECT cursor_id,target_id,finished_at IS NULL FROM gateway_analytics_copy_organization WHERE id=1`).Scan(&cursor, &target, &unfinished); err != nil {
			t.Fatal(err)
		}
		return cursor, target, unfinished
	}
	// A copy that is off has nothing to repair.
	revert("enabled=false,cursor_id=0")
	migrate()
	migrate() // applied once
	if _, _, unfinished := pending(); unfinished {
		t.Fatal("a backfill was started for a copy that is off")
	}
	if queued, done, err := s.BackfillCopyOrganization(ctx, 100); err != nil || queued != 0 || !done {
		t.Fatal("a finished backfill queued rows", queued, done, err)
	}
	// A copy about to start over is copied whole by this release.
	revert("enabled=true,truncate_pending=true,cursor_id=0")
	migrate()
	if _, _, unfinished := pending(); unfinished {
		t.Fatal("a backfill was started for a copy that starts over")
	}
	// A running copy: every row up to its cursor waits for the backfill,
	// and the read store is not used until it ends.
	var newest int64
	if err := s.pool.QueryRow(ctx, `SELECT max(id) FROM gateway_usage_events`).Scan(&newest); err != nil {
		t.Fatal(err)
	}
	revert("enabled=true,truncate_pending=false,caught_up_through=clock_timestamp(),cursor_id=" + strconv.FormatInt(newest, 10))
	migrate()
	if cursor, target, unfinished := pending(); cursor != 0 || target != newest || !unfinished {
		t.Fatalf("the backfill of a running copy: cursor %d, target %d (want %d), unfinished %t", cursor, target, newest, unfinished)
	}
	// The statements of the release before name the cursor column that is
	// gone: its passes fail instead of copying rows without organization.
	if _, err := s.pool.Exec(ctx, `SELECT cursor_id FROM gateway_analytics_copy_state WHERE id=1`); err == nil {
		t.Fatal("the copy state still answers the release before")
	}
	if usable, _, _, err := s.AnalyticsCopyFreshness(ctx, 0); err != nil || usable {
		t.Fatal("the read store is used while rows wait for their organization", usable, err)
	}
	if status, err := s.AnalyticsCopyStatus(ctx); err != nil || !status.OrganizationBackfillPending || status.Cursor != newest {
		t.Fatalf("status during the backfill: %+v %v", status, err)
	}
	// In spans of four identifiers: only the rows that record an
	// organization are queued (8 of the 10), each once, and no more is
	// queued while a span of them still waits for a copy pass.
	sink := &rangeSink{have: map[int64]bool{}}
	total, runs := int64(0), 0
	for {
		queued, done, err := s.BackfillCopyOrganization(ctx, 4)
		if err != nil {
			t.Fatal(err)
		}
		total += queued
		runs++
		var unstamped int64
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_analytics_copy_changes c JOIN gateway_usage_events e ON e.id=c.event_id WHERE e.organization_id IS NULL`).Scan(&unstamped); err != nil || unstamped != 0 {
			t.Fatal("a row with no organization was queued", unstamped, err)
		}
		if queued == 4 {
			if again, finished, err := s.BackfillCopyOrganization(ctx, 4); err != nil || again != 0 || finished {
				t.Fatal("more rows were queued over a span that still waits", again, finished, err)
			}
			// Queued, not applied yet: reads still wait.
			if usable, _, waiting, err := s.AnalyticsCopyFreshness(ctx, 0); err != nil || usable && !waiting {
				t.Fatal("the read store is used while queued rows wait", usable, waiting, err)
			}
		}
		if _, err := s.CopyAnalyticsPass(ctx, sink, AnalyticsCopyOptions{BatchSize: 100}); err != nil {
			t.Fatal(err)
		}
		if done {
			break
		}
		if runs > 10 {
			t.Fatal("the backfill does not end")
		}
	}
	if total != 8 || len(sink.have) != 8 || runs != 3 {
		t.Fatalf("queued %d rows in %d runs (want 8 in 3); the read store received %d", total, runs, len(sink.have))
	}
	if usable, _, waiting, err := s.AnalyticsCopyFreshness(ctx, 0); err != nil || !usable || waiting {
		t.Fatal("after the pass that applied the last batch", usable, waiting, err)
	}
	// A copy that started over since the migration is whole already.
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_analytics_copy_organization SET cursor_id=0,finished_at=NULL WHERE id=1; UPDATE gateway_analytics_copy_state SET resets=resets+1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if queued, done, err := s.BackfillCopyOrganization(ctx, 4); err != nil || queued != 0 || !done {
		t.Fatal("a copy that started over was backfilled", queued, done, err)
	}
}

// movedTeamStoreReads: the reads the gateway makes for a rule (the daily
// counts of the deprecated-model built-in) follow the organization a
// request ran in, and a team the declaration moves is audited like a move
// from the console.
func movedTeamStoreReads(t *testing.T, s *Store, ctx context.Context, first time.Time) {
	current, err := s.CurrentOrganizations(ctx, []string{"moved"})
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		scope AlertScan
		want  int64
	}{
		"a team's rule: its rows of its current organization":        {AlertScan{Teams: []string{"moved"}, Current: current}, 3 + 2},
		"a team's rule without the catalogue: rows that record none": {AlertScan{Teams: []string{"moved"}}, 2},
		"the former organization's rule: what was recorded there":    {AlertScan{Teams: []string{"stays"}, Organization: "org_a"}, 4 + 1},
		"the new organization's rule":                                {AlertScan{Teams: []string{"moved"}, Organization: "org_b"}, 3 + 2},
		"an organization's rule with no team left":                   {AlertScan{Teams: []string{}, Organization: "org_a"}, 4 + 1},
		"a team list that is empty":                                  {AlertScan{Teams: []string{}}, 0},
		"a global rule":                                              {AlertScan{}, 10},
	} {
		counts, _, err := s.DailyRequestCounts(ctx, first, first.Add(4*24*time.Hour), []string{"m"}, c.scope)
		if err != nil {
			t.Fatal(name, err)
		}
		var total int64
		for _, n := range counts["m"] {
			total += n
		}
		if total != c.want {
			t.Errorf("%s: %d requests (want %d)", name, total, c.want)
		}
	}

	// The declaration takes the team into a third organization.
	audit := func() (rows int, actions string) {
		t.Helper()
		if err := s.pool.QueryRow(ctx, `SELECT count(*),coalesce(string_agg(action||' '||target_id||' '||organization_id||' '||actor,'; ' ORDER BY action),'') FROM gateway_identity_audit WHERE action LIKE 'team.organization%' AND actor='system:config'`).Scan(&rows, &actions); err != nil {
			t.Fatal(err)
		}
		return rows, actions
	}
	declared := []config.Organization{{ID: "org_c", Name: "C", Teams: []string{"moved"}}}
	if err := s.EnsureDeclaredOrganizations(ctx, declared); err != nil {
		t.Fatal(err)
	}
	if rows, actions := audit(); rows != 3 || actions != "team.organization moved org_c system:config; team.organization_leave moved org_b system:config; team.organization_move moved/org_b/org_c  system:config" {
		t.Fatalf("a declared move is not audited with both ends: %d rows: %s", rows, actions)
	}
	// The next boot finds the team where the declaration puts it.
	if err := s.EnsureDeclaredOrganizations(ctx, declared); err != nil {
		t.Fatal(err)
	}
	if rows, _ := audit(); rows != 3 {
		t.Fatal("a boot that moves nothing wrote audit rows", rows)
	}
}

// TestLargeDayRollupRebuildPostgres: a queued day whose request log does
// not aggregate inside its bound is built in slices that survive the end
// of a run, as narrow as its bound needs, and becomes visible only whole;
// the day remembers its width, an older day is reached while a heavy one
// is sliced, and a day that fails does not hold the queue. One database
// serves every step (each database costs every migration). The bounds are
// counts of transactions and a statement timeout no aggregate of this
// size can meet, so nothing here depends on how fast the machine is.
func TestLargeDayRollupRebuildPostgres(t *testing.T) {
	s, _ := inventoryTestStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	const events = 240000
	day := time.Now().UTC().Truncate(24 * time.Hour).Add(-5 * 24 * time.Hour)
	// Ten thousand events an hour over the whole day, 2,310 distinct
	// rollup keys, with every kind of row the sums tell apart: no
	// organization, failures, helper calls and rows without token counts.
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,input_tokens,output_tokens,organization_id,origin)
SELECT $1::timestamptz+g*interval '360 milliseconds','big-'||g,'','p'||g%11,'k'||g%5,'t'||g%7,'chat','m'||g%2,'a',CASE WHEN g%13=0 THEN 500 ELSE 200 END,g%50,CASE WHEN g%9=0 THEN NULL ELSE g%100 END,CASE WHEN g%9=0 THEN NULL ELSE g%40 END,CASE WHEN g%3=0 THEN NULL ELSE 'org_'||g%3 END,CASE WHEN g%17=0 THEN 'helper' END
FROM generate_series(0,$2::int-1) g`, day, events); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	// queue puts a day in the rebuild queue; seconds is the slice width it
	// is known to need, zero for a day still built whole.
	queue := func(day time.Time, seconds int) {
		t.Helper()
		exec(`DELETE FROM gateway_usage_rollup_slices WHERE day=$1::date`, day)
		if seconds > 0 {
			exec(`INSERT INTO gateway_usage_rollup_slices(day,seconds) VALUES($1::date,$2)`, day, seconds)
		}
		exec(`INSERT INTO gateway_usage_rollup_rebuild(day) VALUES($1::date)`, day)
	}
	count := func(sql string, args ...any) int {
		t.Helper()
		var n int
		if err := s.pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// staged is the whole hours of the day behind the cursor, and -1 for
	// a day that is not queued or not built in slices.
	staged := func() int {
		t.Helper()
		return count(`SELECT COALESCE((SELECT COALESCE(EXTRACT(EPOCH FROM q.staged_through-(q.day::timestamp AT TIME ZONE 'UTC'))::int/3600,0) FROM gateway_usage_rollup_rebuild q JOIN gateway_usage_rollup_slices w ON w.day=q.day WHERE q.day=$1::date),-1)`, day)
	}
	width := func() int {
		t.Helper()
		return count(`SELECT COALESCE((SELECT seconds FROM gateway_usage_rollup_slices WHERE day=$1::date),0)`, day)
	}
	// differences counts the rollup rows of the day that a direct
	// aggregate of its request log does not have, and the reverse.
	direct := `SELECT ` + rollupEventKey + `,` + rollupEventSums + ` FROM gateway_usage_events WHERE occurred_at>=$1 AND occurred_at<$1::timestamptz+interval '1 day' GROUP BY 1,2,3,4,5,6,7`
	rolled := `SELECT ` + rollupKey + `,` + rollupMeasures + ` FROM gateway_usage_rollups WHERE day=$1::date`
	differences := func() int {
		t.Helper()
		return count(`SELECT (SELECT count(*) FROM ((`+direct+`) EXCEPT (`+rolled+`)) a)+(SELECT count(*) FROM ((`+rolled+`) EXCEPT (`+direct+`)) b)`, day)
	}
	filter := Filter{From: day.Add(-6 * 24 * time.Hour), To: day.Add(2 * 24 * time.Hour), RollupReads: true}
	// hidden: no marker and no rollup row of the day, so a report reads
	// it from the request log, whole.
	hidden := func(when string) {
		t.Helper()
		if n := count(`SELECT (SELECT count(*) FROM gateway_usage_rollup_days WHERE day=$1::date)+(SELECT count(*) FROM gateway_usage_rollups WHERE day=$1::date)`, day); n != 0 {
			t.Fatalf("%s: the day has a marker or rollup rows before its swap (%d)", when, n)
		}
		coverage, err := s.rollupSpan(ctx, filter)
		if err != nil || coverage != nil {
			t.Fatalf("%s: a report reads the day from rollups: %+v %v", when, coverage, err)
		}
		if v, err := s.Summary(ctx, filter); err != nil || v.Requests != int64(count(`SELECT count(*) FROM gateway_usage_events WHERE `+countedRequest(""))) {
			t.Fatalf("%s: the report from the request log counts %d requests: %v", when, v.Requests, err)
		}
	}
	// A bound no aggregate of 240,000 rows meets stands for the day that
	// does not fit; five transactions stand for the run that ends.
	run := func(steps int) (days, slices, remaining int) {
		t.Helper()
		days, slices, remaining, err := s.rebuildPendingRollups(ctx, rollupRebuildLimits{days: 31, steps: steps, dayBound: time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		return days, slices, remaining
	}

	queue(day, 0)
	// Tried whole, the day exceeds its bound at every run: what the
	// build did before slices. The first failure marks it, once.
	if days, slices, remaining := run(1); days != 0 || slices != 0 || remaining != 1 || staged() != 0 {
		t.Fatalf("the whole-day attempt: %d days, %d slices, %d remaining, staged %d (want 0, 0, 1, 0)", days, slices, remaining, staged())
	}
	hidden("after the failed whole-day attempt")
	if n := count(`SELECT count(*) FROM gateway_usage_rollup_stage`); n != 0 {
		t.Fatal("the failed whole-day attempt staged rows", n)
	}

	// Runs of five transactions: each keeps the hours it staged.
	var sliced time.Duration
	var before, lateAt time.Time
	for runs := 1; ; runs++ {
		began := time.Now()
		days, slices, remaining := run(5)
		sliced += time.Since(began)
		if runs < 5 {
			if days != 0 || slices != 5 || remaining != 1 || staged() != 5*runs {
				t.Fatalf("run %d: %d days, %d slices, %d remaining, staged %d (want 0, 5, 1, %d)", runs, days, slices, remaining, staged(), 5*runs)
			}
			hidden("run " + strconv.Itoa(runs))
		}
		if runs == 2 {
			// A run that ends in the middle of a slice loses that slice
			// only.
			ended, stop := context.WithCancel(ctx)
			stop()
			if _, _, _, err := s.rebuildPendingRollups(ended, rollupRebuildLimits{days: 31, dayBound: time.Millisecond}); err == nil || staged() != 10 {
				t.Fatalf("a run that had ended: staged %d (want 10): %v", staged(), err)
			}
			// An event written into an hour already staged, before the
			// swap.
			if err := s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,input_tokens,output_tokens) VALUES($1,'late','','late','k0','t0','chat','m0','a',200,7,1,1)`, day.Add(3*time.Hour+time.Minute)); err != nil {
				t.Fatal(err)
			}
			lateAt = day.Add(3 * time.Hour)
		}
		if runs == 5 {
			// Twenty-four hours staged plus the swap: this run ends it.
			if days != 1 || slices != 4 || remaining != 0 {
				t.Fatalf("the last run: %d days, %d slices, %d remaining (want 1, 4, 0)", days, slices, remaining)
			}
			break
		}
	}
	if n := count(`SELECT count(*) FROM gateway_usage_rollup_stage`); n != 0 {
		t.Fatal("staged rows outlived the swap", n)
	}
	// The late event is not in the rollup and the marker does not claim
	// it: it carries the time the first slice began, which is before
	// the event was written.
	if n := count(`SELECT count(*) FROM gateway_usage_rollups WHERE day=$1::date AND principal='late'`, day); n != 0 {
		t.Fatal("the late event reached the rollup through a staged hour")
	}
	if n := differences(); n != 1 {
		t.Fatalf("apart from the late event's key, %d rollup rows differ from the request log (want 1)", n)
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM gateway_usage_events WHERE request_id='late'`); err != nil {
		t.Fatal(err)
	}
	if n := differences(); n != 0 {
		t.Fatalf("%d rollup rows of the sliced day differ from a direct aggregate of its request log", n)
	}
	var built time.Time
	if err := s.pool.QueryRow(ctx, `SELECT built_at FROM gateway_usage_rollup_days WHERE day=$1::date`, day).Scan(&built); err != nil || !built.Before(before) {
		t.Fatalf("the marker says %s, not before the late event at %s: %v", built, before, err)
	}
	if coverage, err := s.rollupSpan(ctx, filter); err != nil || coverage == nil || !coverage.From.Equal(day) || coverage.Days != 1 {
		t.Fatalf("after the swap a report does not read the day from rollups: %+v %v", coverage, err)
	}

	// The manual rebuild folds the late event in; when the day does not
	// fit its bound either, it queues the day for slices and reports the
	// timeout, and the rows of the earlier build stay meanwhile.
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,input_tokens,output_tokens) VALUES($1,'late','','late','k0','t0','chat','m0','a',200,7,1,1)`, lateAt); err != nil {
		t.Fatal(err)
	}
	// The day remembers that it needed slices: a build goes straight to
	// the queue, without the whole-day aggregate that would time out
	// under the build lock again.
	var handed *RollupQueuedError
	if err := s.buildRollupRange(ctx, day, day, time.Millisecond); !errors.As(err, &handed) || handed.Days != 1 || handed.Err != nil || statementTimedOut(err) {
		t.Fatal("a day known to need slices was tried whole again, or not queued", err)
	}
	if staged() != 0 || width() != 3600 || differences() != 1 {
		t.Fatalf("a build of a sliced day: staged %d (want 0), width %d (want 3600), %d rows differ (want 1: the earlier build stays)", staged(), width(), differences())
	}
	// A day not known yet finds out once: the timeout is reported with
	// the queueing, and the width is recorded.
	exec(`DELETE FROM gateway_usage_rollup_rebuild WHERE day=$1::date`, day)
	exec(`DELETE FROM gateway_usage_rollup_slices WHERE day=$1::date`, day)
	if err := s.buildRollupRange(ctx, day, day, time.Millisecond); !errors.As(err, &handed) || handed.Days != 1 || !statementTimedOut(err) {
		t.Fatal("a build past its bound did not report the timeout and the queueing", err)
	}
	if staged() != 0 || width() != 3600 || differences() != 1 || count(`SELECT count(*) FROM gateway_usage_rollup_days WHERE day=$1::date`, day) != 1 {
		t.Fatalf("a build past its bound: staged %d (want 0, queued for slices), %d rows differ (want 1: the earlier build stays)", staged(), differences())
	}

	// Two replicas work through the day at once: every hour is staged
	// once, whoever takes it.
	var wg sync.WaitGroup
	totals := make([][2]int, 2)
	for replica := range totals {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				days, slices, remaining, err := s.rebuildPendingRollups(ctx, rollupRebuildLimits{days: 31, steps: 3, dayBound: time.Millisecond})
				if err != nil {
					t.Error(err)
					return
				}
				totals[replica][0] += days
				totals[replica][1] += slices
				if remaining == 0 {
					return
				}
			}
		}()
	}
	wg.Wait()
	if days, slices := totals[0][0]+totals[1][0], totals[0][1]+totals[1][1]; days != 1 || slices != 24 {
		t.Fatalf("two replicas completed %d days in %d slices (want 1 in 24): %v", days, slices, totals)
	}
	if n := differences(); n != 0 {
		t.Fatalf("after two replicas %d rollup rows differ from the request log", n)
	}
	if n := count(`SELECT count(*) FROM gateway_usage_rollups WHERE day=$1::date AND principal='late' AND requests=1`, day); n != 1 {
		t.Fatal("the rebuild did not fold the late event in")
	}

	// The same day as one statement, for the comparison, and a queued
	// day that fits its bound stays one transaction.
	exec(`DELETE FROM gateway_usage_rollup_slices WHERE day=$1::date`, day)
	began := time.Now()
	if err := s.BuildRollups(ctx, day, day); err != nil {
		t.Fatal(err)
	}
	whole := time.Since(began)
	queue(day, 0)
	if days, slices, remaining, err := s.RebuildPendingRollups(ctx, 31); err != nil || days != 1 || slices != 0 || remaining != 0 {
		t.Fatalf("a queued day that fits: %d days, %d slices, %d remaining: %v", days, slices, remaining, err)
	}
	if n := differences(); n != 0 {
		t.Fatalf("after the whole-day builds %d rollup rows differ from the request log", n)
	}
	// What was staged goes with the queue row, which is how retention
	// and a whole-day build of the day leave nothing behind.
	queue(day, 3600)
	run(2)
	if n := count(`SELECT count(*) FROM gateway_usage_rollup_stage`); n == 0 {
		t.Fatal("two slices staged nothing")
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM gateway_usage_rollup_rebuild WHERE day<($1::timestamptz AT TIME ZONE 'UTC')::date`, day.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n := count(`SELECT count(*) FROM gateway_usage_rollup_stage`); n != 0 {
		t.Fatal("staged rows outlived their queue row", n)
	}

	// A build that asks for a day while its slices are being staged is
	// not absorbed by the pass in flight, whose first hours were staged
	// before the build asked (and before the event below was written):
	// the pass ends, readers get its day, and the day runs once more from
	// its first slice. The pass itself is not thrown away, so a day asked
	// for at every periodic build still completes.
	queue(day, 3600)
	run(5)
	exec(`INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,input_tokens,output_tokens) VALUES($1,'again','','again','k0','t0','chat','m0','a',200,7,1,1)`, day.Add(time.Hour+time.Minute))
	for range 2 { // asked twice, run once more
		if err := s.buildRollupRange(ctx, day, day, time.Millisecond); !errors.As(err, &handed) || handed.Days != 1 {
			t.Fatal("a build of a day being staged was not queued", err)
		}
	}
	if staged() != 5 || count(`SELECT count(*) FROM gateway_usage_rollup_rebuild WHERE day=$1::date AND requested_again`, day) != 1 {
		t.Fatalf("a build of a day being staged: staged %d (want 5, the pass goes on) and marked to run again", staged())
	}
	// Nineteen more hours and the swap.
	if days, slices, remaining := run(20); days != 1 || slices != 19 || remaining != 1 || staged() != 0 {
		t.Fatalf("the end of the pass that was asked for again: %d days, %d slices, %d remaining, staged %d (want 1, 19, 1, 0: swapped and queued once more)", days, slices, remaining, staged())
	}
	if n := count(`SELECT count(*) FROM gateway_usage_rollups WHERE day=$1::date AND principal='again'`, day); n != 0 || differences() != 1 {
		t.Fatalf("the first pass holds the later event (%d rows) or differs in %d rows (want 0 and 1)", n, differences())
	}
	if days, slices, remaining := run(0); days != 1 || slices != 24 || remaining != 0 {
		t.Fatalf("the pass that was asked for: %d days, %d slices, %d remaining (want 1, 24, 0)", days, slices, remaining)
	}
	if n := count(`SELECT count(*) FROM gateway_usage_rollups WHERE day=$1::date AND principal='again' AND requests=1`, day); n != 1 || differences() != 0 {
		t.Fatalf("the second pass did not fold in the event written during the first (%d rows, %d differ)", n, differences())
	}

	// An hour that does not fit its bound is not the end either: the
	// width is halved until a slice fits (here a bound nothing meets for
	// any slice wider than a quarter of an hour, none below), the day
	// completes in those slices and equals a direct aggregate.
	narrow := func(seconds int) time.Duration {
		if seconds > 900 {
			return time.Millisecond
		}
		return 0
	}
	finer := func(steps int, bound time.Duration) (days, slices, remaining int) {
		t.Helper()
		days, slices, remaining, err := s.rebuildPendingRollups(ctx, rollupRebuildLimits{days: 31, steps: steps, dayBound: bound, sliceBound: narrow})
		if err != nil {
			t.Fatal(err)
		}
		return days, slices, remaining
	}
	queue(day, 3600)
	if days, slices, remaining := finer(2, time.Millisecond); days != 0 || slices != 0 || remaining != 1 || width() != 900 || staged() != 0 {
		t.Fatalf("two slices past their bound: %d days, %d slices, %d remaining, width %d, staged %d (want 0, 0, 1, 900, 0)", days, slices, remaining, width(), staged())
	}
	began = time.Now()
	days, slices, remaining := finer(0, time.Millisecond)
	fine := time.Since(began)
	if days != 1 || slices != 96 || remaining != 0 || width() != 900 {
		t.Fatalf("a day in quarter hours: %d days, %d slices, %d remaining, width %d (want 1, 96, 0, 900)", days, slices, remaining, width())
	}
	if n := differences(); n != 0 {
		t.Fatalf("%d rollup rows of the day built in quarter hours differ from a direct aggregate of its request log", n)
	}
	// The next builds of that day go straight to slices of the width
	// that worked: no whole-day attempt by the build, none by the queued
	// rebuild, whose first transaction stages a quarter of an hour.
	if err := s.buildRollupRange(ctx, day, day, time.Millisecond); !errors.As(err, &handed) || handed.Err != nil {
		t.Fatal("the day was tried whole again after it needed slices", err)
	}
	if days, slices, _ := finer(1, time.Millisecond); days != 0 || slices != 1 || width() != 900 {
		t.Fatalf("the first transaction for a day known to need slices: %d days, %d slices, width %d (want 0, 1, 900)", days, slices, width())
	}
	if n := count(`SELECT EXTRACT(EPOCH FROM staged_through-$1::timestamptz)::int FROM gateway_usage_rollup_rebuild WHERE day=$1::date`, day); n != 900 {
		t.Fatalf("the cursor is %d seconds into the day (want 900)", n)
	}

	// A heavy day of the periodic build's lane does not keep an older
	// day waiting: the transactions alternate between the two lanes.
	marked := func(d time.Time) bool {
		t.Helper()
		return count(`SELECT count(*) FROM gateway_usage_rollup_days WHERE day=$1::date`, d) == 1
	}
	old := day.Add(-24 * time.Hour)
	exec(`INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,input_tokens,output_tokens) VALUES($1,'old','','old','k0','t0','chat','m0','a',200,7,1,1)`, old.Add(time.Hour))
	queue(old, 0)
	lanes := rollupRebuildLimits{days: 31, steps: 2, dayBound: time.Minute, sliceBound: narrow, periodicFrom: day}
	if days, slices, remaining, err := s.rebuildPendingRollups(ctx, lanes); err != nil || days != 1 || slices != 1 || remaining != 1 || !marked(old) {
		t.Fatalf("two transactions with a heavy newest day: %d days, %d slices, %d remaining, the older day built %v (want 1, 1, 1, true): %v", days, slices, remaining, marked(old), err)
	}
	if n := count(`SELECT EXTRACT(EPOCH FROM staged_through-$1::timestamptz)::int FROM gateway_usage_rollup_rebuild WHERE day=$1::date`, day); n != 1800 {
		t.Fatalf("the heavy day is %d seconds in (want 1800: it had its turn too)", n)
	}
	// With the older lane empty the heavy day has every transaction.
	if days, slices, _, err := s.rebuildPendingRollups(ctx, lanes); err != nil || days != 0 || slices != 2 {
		t.Fatalf("two transactions with the heavy day alone: %d days, %d slices (want 0, 2): %v", days, slices, err)
	}
	exec(`DELETE FROM gateway_usage_rollup_rebuild`)

	// A newest day whose build fails is left out for the run, which goes
	// on to the day behind it and reports the failure. Two rows whose
	// token sum does not fit the rollup's column make the failure.
	broken := day.Add(24 * time.Hour)
	exec(`INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,input_tokens,output_tokens) SELECT $1,'broken-'||g,'','broken','k0','t0','chat','m0','a',200,7,9000000000000000000,1 FROM generate_series(1,2) g`, broken.Add(time.Hour))
	exec(`DELETE FROM gateway_usage_rollup_days WHERE day=$1::date`, old)
	queue(broken, 0)
	queue(old, 0)
	days, slices, remaining, err := s.rebuildPendingRollups(ctx, rollupRebuildLimits{days: 31, dayBound: time.Minute})
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "22003" || days != 1 || slices != 0 || remaining != 1 || !marked(old) || marked(broken) {
		t.Fatalf("a failing newest day: %d days, %d slices, %d remaining, the older day built %v (want 1, 0, 1, true and the overflow): %v", days, slices, remaining, marked(old), err)
	}
	exec(`DELETE FROM gateway_usage_events WHERE request_id LIKE 'broken-%'`)
	exec(`DELETE FROM gateway_usage_rollup_rebuild`)

	// Migration 238 turns the hours a day had staged into the cursor and
	// gives every day that was being sliced the hour width.
	exec(`DROP TABLE gateway_usage_rollup_slices;
ALTER TABLE gateway_usage_rollup_rebuild DROP COLUMN staged_through, DROP COLUMN requested_again, ADD COLUMN staged_hours SMALLINT;
DELETE FROM gateway_schema_migrations WHERE version=238`)
	exec(`INSERT INTO gateway_usage_rollup_rebuild(day,staged_hours,staged_from) VALUES($1::date,NULL,NULL),($1::date-1,0,NULL),($1::date-2,7,now()),($1::date-3,24,now())`, day)
	for range 2 { // applied once
		if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return migrateRollupSlices(ctx, tx) }); err != nil {
			t.Fatal(err)
		}
	}
	var migrated string
	if err := s.pool.QueryRow(ctx, `SELECT string_agg(($1::date-q.day)::text||':'||COALESCE((EXTRACT(EPOCH FROM q.staged_through-(q.day::timestamp AT TIME ZONE 'UTC'))::int/3600)::text,'-')||':'||COALESCE(w.seconds::text,'-'),' ' ORDER BY q.day DESC) FROM gateway_usage_rollup_rebuild q LEFT JOIN gateway_usage_rollup_slices w ON w.day=q.day`, day).Scan(&migrated); err != nil || migrated != "0:-:- 1:-:3600 2:7:3600 3:24:3600" {
		t.Fatalf("migration 238 left the queue as %q: %v", migrated, err)
	}
	exec(`DELETE FROM gateway_usage_rollup_rebuild`)
	t.Logf("%d events: 24 hour slices and the swap in %s (five runs), 96 quarter-hour slices and the swap in %s, one statement in %s", events, sliced.Round(time.Millisecond), fine.Round(time.Millisecond), whole.Round(time.Millisecond))
}
