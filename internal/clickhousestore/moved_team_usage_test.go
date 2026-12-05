package clickhousestore

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/m7gtw/gateway/internal/store"
)

// TestMovedTeamUsageCopyClickHouse: the usage copy carries the organization
// a request ran in, so for every form of the Team filter the analytics
// store answers what PostgreSQL answers when a team has rows on both sides
// of a move; rows an earlier release copied without their organization are
// copied again by the one-time backfill, and no read uses the copy before
// that ends.
func TestMovedTeamUsageCopyClickHouse(t *testing.T) {
	f := newFixture(t)
	end := time.Now().UTC().Truncate(time.Second)
	f.exec(t, `INSERT INTO gateway_organizations(id,name,source) VALUES('org_a','A','console'),('org_b','B','console')`)
	f.exec(t, `INSERT INTO gateway_teams(id,name,source,organization_id) VALUES('moved','Moved','console','org_b'),('stays','Stays','console','org_a'),('other','Other','console','org_b')`)
	seed := func(name, team, organization string, n int, status int) {
		t.Helper()
		for i := range n {
			e := store.UsageEvent{At: end.Add(-time.Duration(i+1) * time.Minute), RequestID: fmt.Sprintf("%s-%d", name, i), TraceID: fmt.Sprintf("%032x", i+1), Principal: "p-" + name, KeyID: "k", Team: team, Organization: organization, Operation: "chat", Model: "m-" + name, Provider: "pa", Status: status, DurationMS: int64(100 + i)}
			if err := f.pg.Record(f.ctx, e); err != nil {
				t.Fatal(err)
			}
		}
	}
	seed("before", "moved", "org_a", 7, 200) // recorded under the former organization
	seed("after", "moved", "org_b", 5, 500)  // recorded since the move
	seed("none", "moved", "", 3, 200)        // no organization recorded: stays with the team
	seed("stays", "stays", "org_a", 4, 200)
	seed("other", "other", "org_b", 2, 200)
	f.pass(t, f.ch, store.AnalyticsCopyOptions{BatchSize: 1000})

	window := store.Filter{From: end.Add(-time.Hour), To: end}
	with := func(team string) store.Filter {
		v := window
		v.Team = team
		return v
	}
	filters := map[string]struct {
		filter   store.Filter
		requests int64
	}{
		"the team, followed to its current organization": {with("moved"), 5 + 3},
		"the former organization":                        {with(store.OrganizationTeamFilter("org_a")), 7 + 4},
		"the team's rows of the former organization":     {with(store.RecordedTeamFilter("org_a", "moved")), 7},
		"the new organization":                           {with(store.OrganizationTeamFilter("org_b")), 5 + 3 + 2},
		"the team's rows of the new organization":        {with(store.RecordedTeamFilter("org_b", "moved")), 5 + 3},
		"a team that never was in the organization":      {with(store.RecordedTeamFilter("org_a", "other")), 0},
		"a team with no stored row":                      {with("unknown"), 0},
		"everything":                                     {window, 21},
	}
	ch := Analytics{Store: f.ch, Scope: f.pg.ResolveTeamFilter}
	parity := func(stage string) {
		t.Helper()
		for name, c := range filters {
			pg, err := f.pg.Analytics(f.ctx, c.filter)
			if err != nil {
				t.Fatal(name, err)
			}
			got, err := ch.Analytics(f.ctx, c.filter)
			if err != nil {
				t.Fatal(name, err)
			}
			if pg.Summary.Requests != c.requests || got.Summary.Requests != c.requests {
				t.Errorf("%s, %s: PostgreSQL counts %d requests, the analytics store %d (want %d)", stage, name, pg.Summary.Requests, got.Summary.Requests, c.requests)
			}
			if !reflect.DeepEqual(pg.ByTeam, got.ByTeam) || !reflect.DeepEqual(pg.ByModel, got.ByModel) || pg.Summary != got.Summary {
				t.Errorf("%s, %s: the two stores differ\npg=%+v %+v\nch=%+v %+v", stage, name, pg.Summary, pg.ByModel, got.Summary, got.ByModel)
			}
			// The request log page of the same filter.
			log := store.LogFilter{Filter: c.filter, Status: "all", Limit: 50}
			scope, err := f.pg.ResolveTeamFilter(f.ctx, c.filter.Team)
			if err != nil {
				t.Fatal(name, err)
			}
			pgPage, err := f.pg.ListUsage(f.ctx, log)
			if err != nil {
				t.Fatal(name, err)
			}
			chPage, err := f.ch.ListUsage(f.ctx, log, scope)
			if err != nil {
				t.Fatal(name, err)
			}
			for i := range min(len(pgPage.Items), len(chPage.Items)) {
				if pgPage.Items[i].At.Equal(chPage.Items[i].At) {
					chPage.Items[i].At = pgPage.Items[i].At
				}
			}
			if int64(len(pgPage.Items)) != c.requests || !reflect.DeepEqual(pgPage, chPage) {
				t.Errorf("%s, %s: request log pages differ, or do not hold %d rows\npg=%+v\nch=%+v", stage, name, c.requests, pgPage, chPage)
			}
		}
		// Alert scans: a team's rule, and each organization's rule.
		current, err := f.pg.CurrentOrganizations(f.ctx, []string{"moved"})
		if err != nil {
			t.Fatal(err)
		}
		for name, c := range map[string]struct {
			scan store.AlertScan
			rows int64
		}{
			"a team's rule":                  {store.AlertScan{Teams: []string{"moved"}, Current: current}, 5 + 3},
			"a team's rule with no catalog":  {store.AlertScan{Teams: []string{"moved"}}, 3},
			"the former organization's rule": {store.AlertScan{Teams: []string{"stays"}, Organization: "org_a"}, 7 + 4},
			"the new organization's rule":    {store.AlertScan{Teams: []string{"moved", "other"}, Organization: "org_b"}, 5 + 3 + 2},
			"a global rule":                  {store.AlertScan{}, 21},
		} {
			q := c.scan
			q.Signal, q.From, q.To, q.Metric, q.GroupBy = "requests", window.From, window.To, "error_rate", "team"
			pg, err := f.pg.AlertScan(f.ctx, q)
			if err != nil {
				t.Fatal(name, "postgres", err)
			}
			got, err := f.ch.AlertScan(f.ctx, q)
			if err != nil {
				t.Fatal(name, "clickhouse", err)
			}
			sameScan(t, stage+", "+name, pg, got)
			var rows int64
			for _, r := range pg {
				rows += r.Rows
			}
			if rows != c.rows {
				t.Errorf("%s, %s: scanned %d rows (want %d)", stage, name, rows, c.rows)
			}
		}
	}
	parity("copied by this release")

	// --- The rows as an earlier release copied them: no organization in
	// the copy, and the state migration 214 leaves for a running copy. ---
	sync := clickhouse.Context(f.ctx, clickhouse.WithSettings(clickhouse.Settings{"mutations_sync": 2}))
	if err := f.ch.conn.Exec(sync, `ALTER TABLE `+f.ch.qualified()+` UPDATE organization_id = '' WHERE 1`); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE gateway_analytics_copy_organization SET cursor_id=0,queued=0,started_at=NULL,finished_at=NULL,
 target_id=(SELECT copied_through_id FROM gateway_analytics_copy_state WHERE id=1),resets=(SELECT resets FROM gateway_analytics_copy_state WHERE id=1) WHERE id=1`)
	// Read now, the copy would hand the new organization what the team
	// spent under the former one: that is why reads wait for the backfill.
	if got, err := ch.Summary(f.ctx, with("moved")); err != nil || got.Requests != 7+5+3 {
		t.Fatal("the rows of the earlier release are not what this test means them to be", got.Requests, err)
	}
	if usable, _, _, err := f.pg.AnalyticsCopyFreshness(f.ctx, 0); err != nil || usable {
		t.Fatal("the copy is used for reads before its rows carry their organization", usable, err)
	}
	// The backfill, a few identifiers at a time, each batch applied by the
	// pass that follows it, as the copy loop runs them.
	var queued int64
	for runs := 0; ; runs++ {
		n, done, err := f.pg.BackfillCopyOrganization(f.ctx, 6)
		if err != nil {
			t.Fatal(err)
		}
		queued += n
		f.pass(t, f.ch, store.AnalyticsCopyOptions{BatchSize: 1000})
		if done {
			break
		}
		if runs > 20 {
			t.Fatal("the backfill does not end")
		}
	}
	// Only the rows that record an organization were copied again.
	if queued != 7+5+4+2 {
		t.Fatalf("the backfill queued %d rows (want %d)", queued, 7+5+4+2)
	}
	if usable, _, waiting, err := f.pg.AnalyticsCopyFreshness(f.ctx, 0); err != nil || !usable || waiting {
		t.Fatal("the copy is not used for reads after the backfill", usable, waiting, err)
	}
	if ids := f.chIDs(t); len(ids) != 21 {
		t.Fatalf("the copy holds %d rows after the backfill (want 21, each once)", len(ids))
	}
	parity("after the backfill")
}
