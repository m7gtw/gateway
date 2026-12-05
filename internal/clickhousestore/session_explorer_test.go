package clickhousestore

import (
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

// Every field of the sessions and users scopes is readable on
// the analytics store, and its decimal sums read as the database's.
func TestSessionScopesReadable(t *testing.T) {
	for scope, columns := range map[string]map[string]store.TraceColumn{store.TraceScopeSessions: chSessionColumns, store.TraceScopeUsers: chUserColumns} {
		if missing := columnsReadable(scope, columns); len(missing) > 0 {
			t.Fatal(scope, "fields without a column:", missing)
		}
	}
	for in, want := range map[string]string{"0.105000000000000000": "0.105", "3.000000000000000000": "3", "0": "0", "12": "12"} {
		v := in
		if got := trimDecimal(&v); *got != want {
			t.Fatal(in, *got)
		}
	}
	if trimDecimal(nil) != nil {
		t.Fatal("nil")
	}
}

// Two traces of one session with different end users in one
// batch: the earliest trace names the session's end user, as on the
// database engine (both write in one batch with one written_at).
func TestSessionEndUserOfOneBatchClickHouse(t *testing.T) {
	f := newFixture(t)
	sink := f.ch.Spans().In(store.TeamOrganizations{"team-a": "org-a"})
	if err := sink.EnsureEngineSchema(f.ctx, 14); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	row := func(trace, span, user string, at time.Time) store.SpanRow {
		return store.SpanRow{TeamID: "team-a", OrganizationID: "org-a", TraceID: trace, SpanID: span, TraceSource: "gateway", RequestID: "req-" + span, Kind: store.SpanKindRequest, Name: "POST /v1/chat/completions", Origin: "app", StartedAt: at, DurationUS: 50, Status: "ok", CostState: "unknown", SessionID: "sess-batch", EndUser: user}
	}
	// The later trace comes first in the batch.
	rows := []store.SpanRow{row("c3333333333333333333333333333333", "c333333333333331", "late", now), row("d4444444444444444444444444444444", "d444444444444441", "early", now.Add(-time.Second))}
	deltas := store.SummarizeTraceDeltas(rows)
	for i := range deltas {
		deltas[i].WrittenAt = now
	}
	if err := sink.WriteBatch(f.ctx, rows, deltas, now); err != nil {
		t.Fatal(err)
	}
	got, err := sink.SessionsOfEndUsers(f.ctx, []string{"team-a"}, []string{"early", "late"})
	if err != nil || len(got) != 1 || got[0].EndUser != "early" {
		t.Fatal("the session's end user", got, err)
	}
	if rows, err := sink.SessionsByID(f.ctx, []string{"team-a"}, "sess-batch", false); err != nil || len(rows) != 1 || rows[0].EndUser != "early" {
		t.Fatal("the session row's end user", rows, err)
	}
	// A later batch brings a third end user; erasing the session's own
	// leaves the session with none, as on the database, rather than
	// handing it to the next.
	later := []store.SpanRow{row("e5555555555555555555555555555555", "e555555555555551", "next", now.Add(time.Second))}
	deltas = store.SummarizeTraceDeltas(later)
	for i := range deltas {
		deltas[i].WrittenAt = now.Add(time.Second)
	}
	if err := sink.WriteBatch(f.ctx, later, deltas, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := sink.EraseEngine(f.ctx, "team-a", "end_user", "early"); err != nil {
		t.Fatal(err)
	}
	if got, err := sink.SessionsOfEndUsers(f.ctx, []string{"team-a"}, []string{"early", "late", "next"}); err != nil || len(got) != 0 {
		t.Fatal("the erased end user's session passed on", got, err)
	}
	if rows, err := sink.SessionsByID(f.ctx, []string{"team-a"}, "sess-batch", false); err != nil || len(rows) != 1 || rows[0].EndUser != "" {
		t.Fatal("the session row after the erasure", rows, err)
	}
}
