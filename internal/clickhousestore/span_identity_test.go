package clickhousestore

import (
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

// On the analytics store, as on the database: a stored span is its
// team's, so another team that sends the same trace ID, span ID and start
// keeps its span while a repeated batch adds nothing; and two traces of one
// team whose spans share the ID and the start are both listed when a page
// boundary falls between them. A cursor issued before spans carried their
// trace continues as it did.
func TestSpanIdentityAcrossTeamsAndPagesClickHouse(t *testing.T) {
	f := newFixture(t)
	all := f.ch.Spans()
	if err := all.EnsureEngineSchema(f.ctx, 14); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	const (
		span   = "00000000000000c1"
		traceA = "c1000000000000000000000000000001"
		traceB = "c1000000000000000000000000000002"
	)
	app := func(team, trace, id string, at time.Time) store.SpanRow {
		return store.SpanRow{TeamID: team, OrganizationID: "org-" + team, TraceID: trace, SpanID: id, TraceSource: "caller", Kind: store.SpanKindApp, Name: "step", Origin: "app", StartedAt: at, DurationUS: 1000, Status: "ok", CostState: "none"}
	}
	batch := []store.SpanRow{app("team-a", traceA, span, now), app("team-b", traceA, span, now), app("team-a", traceB, span, now), app("team-a", traceB, "00000000000000c0", now.Add(-time.Second))}
	for round, want := range []int{4, 0} {
		fresh, err := all.WithoutStoredSpans(f.ctx, batch)
		if err != nil || len(fresh) != want {
			t.Fatalf("round %d: %d rows are new, want %d: %v", round, len(fresh), want, err)
		}
		if len(fresh) == 0 {
			continue
		}
		at := time.Now().UTC()
		deltas := store.SummarizeTraceDeltas(fresh)
		for i := range deltas {
			deltas[i].WrittenAt = at
		}
		if err := all.WriteBatch(f.ctx, fresh, deltas, at); err != nil {
			t.Fatal(err)
		}
	}
	// A team that stored first does not make another team's span a repeat.
	later := app("team-c", traceA, span, now)
	if fresh, err := all.WithoutStoredSpans(f.ctx, []store.SpanRow{later, later}); err != nil || len(fresh) != 1 || fresh[0].TeamID != "team-c" {
		t.Fatalf("another team's span with stored IDs: %+v %v", fresh, err)
	}
	sink := all.In(store.TeamOrganizations{"team-a": "org-team-a"})
	query := store.TraceQuery{Scope: store.TraceScopeSpans, Teams: []string{"team-a"}, From: now.Add(-time.Minute), To: now.Add(time.Minute), TraceIDs: []string{traceA, traceB}, Limit: 1}
	seen := []string{}
	for page := 0; page < 5; page++ {
		rows, err := sink.ListSpans(f.ctx, query)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 0 {
			break
		}
		if len(rows) != 1 || rows[0].TeamID != "team-a" {
			t.Fatalf("page %d: %+v", page, rows)
		}
		seen = append(seen, rows[0].TraceID+"/"+rows[0].SpanID)
		after := store.SpanCursor(rows[0])
		query.After = &after
	}
	if want := []string{traceB + "/" + span, traceA + "/" + span, traceB + "/00000000000000c0"}; len(seen) != 3 || seen[0] != want[0] || seen[1] != want[1] || seen[2] != want[2] {
		t.Fatalf("pages of one span each: %v, want %v", seen, want)
	}
	query.After = &store.TraceCursor{At: now, ID: span}
	if rows, err := sink.ListSpans(f.ctx, query); err != nil || len(rows) != 1 || rows[0].SpanID != "00000000000000c0" {
		t.Fatalf("a cursor without its trace: %+v %v", rows, err)
	}
}
