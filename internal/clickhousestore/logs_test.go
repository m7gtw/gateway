package clickhousestore

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

// TestRequestLogsEquivalentToPostgres: the same pages, in the same order,
// for the same log filters, and request lookups bounded by team.
func TestRequestLogsEquivalentToPostgres(t *testing.T) {
	f := newFixture(t)
	end := time.Now().UTC().Truncate(time.Second)
	seedUsage(t, f, end)
	f.pass(t, f.ch, store.AnalyticsCopyOptions{BatchSize: 1000})
	window := store.Filter{From: end.Add(-40 * 24 * time.Hour), To: end}
	with := func(edit func(*store.LogFilter)) store.LogFilter {
		l := store.LogFilter{Filter: window, Status: "all", Limit: 50}
		edit(&l)
		return l
	}
	// The Team filter resolved against the team catalogue, as the gateway
	// does before it asks the analytics store.
	scope := func(l store.LogFilter) store.TeamScope {
		t.Helper()
		v, err := f.pg.ResolveTeamFilter(f.ctx, l.Team)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cases := map[string]store.LogFilter{
		"first page":         with(func(l *store.LogFilter) {}),
		"offset":             with(func(l *store.LogFilter) { l.Offset = 120 }),
		"last page":          with(func(l *store.LogFilter) { l.Offset = 1480 }),
		"errors of a team":   with(func(l *store.LogFilter) { l.Status, l.Team = "error", "beta" }),
		"successes":          with(func(l *store.LogFilter) { l.Status = "success" }),
		"exact status":       with(func(l *store.LogFilter) { l.StatusCode = 502 }),
		"trace":              with(func(l *store.LogFilter) { l.TraceID = "0000000000000000000000000000002a" }),
		"request":            with(func(l *store.LogFilter) { l.RequestID = "r-77" }),
		"session":            with(func(l *store.LogFilter) { l.SessionID = "sess-3" }),
		"owner":              with(func(l *store.LogFilter) { l.OwnerKind, l.OwnerID = "user", "usr_00000000000000000000000000000001" }),
		"organization":       with(func(l *store.LogFilter) { l.Team = store.OrganizationTeamFilter("org_a") }),
		"tags and end user":  with(func(l *store.LogFilter) { l.Tags, l.EndUser = map[string]string{"env": "dev"}, "user-2" }),
		"duration ascending": with(func(l *store.LogFilter) { l.Sort, l.Order = "duration_ms", "asc" }),
		"status descending":  with(func(l *store.LogFilter) { l.Sort, l.Order, l.Offset = "status", "desc", 30 }),
		"rare filter":        with(func(l *store.LogFilter) { l.Provider, l.Operation, l.StatusCode = "pc", "embeddings", 500 }),
	}
	for name, filter := range cases {
		pg, err := f.pg.ListUsage(f.ctx, filter)
		if err != nil {
			t.Fatal(name, err)
		}
		got, err := f.ch.ListUsage(f.ctx, filter, scope(filter))
		if err != nil {
			t.Fatal(name, err)
		}
		for i := range min(len(pg.Items), len(got.Items)) {
			if pg.Items[i].At.Equal(got.Items[i].At) {
				got.Items[i].At = pg.Items[i].At
			}
		}
		if !reflect.DeepEqual(pg, got) {
			t.Fatalf("%s: pages differ\npg=%+v\nch=%+v", name, pg, got)
		}
		if len(pg.Items) == 0 && name != "rare filter" {
			t.Fatal(name, "matched nothing: the case proves nothing")
		}
		if name == "first page" && (!pg.HasMore || len(pg.Items) != 50) {
			t.Fatal("fixture too small", pg.HasMore, len(pg.Items))
		}
	}
	page, err := f.ch.ListUsage(f.ctx, cases["organization"], scope(cases["organization"]))
	if err != nil || len(page.Items) == 0 {
		t.Fatal(err)
	}
	for _, e := range page.Items {
		if e.Team == "gamma" {
			t.Fatal("organization filter leaked gamma")
		}
	}
	if _, err := f.ch.ListUsage(f.ctx, with(func(l *store.LogFilter) { l.ClientPrefix = "10.0.0.0/8" }), store.TeamScope{All: true}); !errors.Is(err, ErrUnsupportedFilter) {
		t.Fatal("client address filter must be refused", err)
	}
	if _, err := f.ch.ListUsage(f.ctx, with(func(l *store.LogFilter) { l.Sort = "model" }), store.TeamScope{All: true}); !errors.Is(err, store.ErrLogOrdering) {
		t.Fatal("unknown sort", err)
	}
	// A duplicate a lost copy session may leave never doubles a log row.
	dup, err := f.pg.ListUsage(f.ctx, cases["first page"])
	if err != nil {
		t.Fatal(err)
	}
	rows, err := f.ch.conn.Query(f.ctx, `SELECT id FROM `+f.ch.qualified()+` ORDER BY occurred_at DESC, id DESC LIMIT 1`)
	if err != nil {
		t.Fatal(err)
	}
	var newest int64
	for rows.Next() {
		_ = rows.Scan(&newest)
	}
	rows.Close()
	if err = f.ch.conn.Exec(f.ctx, `INSERT INTO `+f.ch.qualified()+` SELECT * FROM `+f.ch.qualified()+` WHERE id = ?`, newest); err != nil {
		t.Fatal(err)
	}
	got, err := f.ch.ListUsage(f.ctx, cases["first page"], scope(cases["first page"]))
	if err != nil || len(got.Items) != 50 || got.Items[1].RequestID != dup.Items[1].RequestID {
		t.Fatal("duplicate row shown", err, len(got.Items))
	}
}
