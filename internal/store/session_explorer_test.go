package store

import (
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/querylang"
)

// Every field of the sessions and users scopes is readable on
// this engine, and the analytics store's session rows fold as the
// database's upsert sums them.
func TestSessionScopesReadable(t *testing.T) {
	for scope, columns := range map[string]map[string]TraceColumn{TraceScopeSessions: pgSessionColumns, TraceScopeUsers: pgUserColumns} {
		if missing := columnsReadable(scope, columns); len(missing) > 0 {
			t.Fatal(scope, "fields without a column:", missing)
		}
	}
}

func TestFoldSessionRows(t *testing.T) {
	at := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	cost := func(v string) *string { return &v }
	n := func(v int64) *int64 { return &v }
	rows := []TraceSummaryDelta{
		{TeamID: "a", TraceID: "t2", SessionID: "s", FirstAt: at.Add(time.Minute), LastAt: at.Add(2 * time.Minute), Requests: 1, CostState: "known", CostUSD: cost("0.10"), InputTokens: n(3), OutputTokens: n(2), Agent: "writer"},
		{TeamID: "a", TraceID: "t1", SessionID: "s", FirstAt: at, LastAt: at.Add(time.Second), Requests: 1, CostState: "unknown", EndUser: "bob", ParentSessionID: "p", Agent: "planner"},
		// A later batch of t1 with a request adds to it, the trace counts once.
		{TeamID: "a", TraceID: "t1", SessionID: "s", FirstAt: at, LastAt: at.Add(3 * time.Minute), Requests: 1, CostState: "known", CostUSD: cost("0.005")},
		// A batch with no request is not part of the session.
		{TeamID: "a", TraceID: "t3", SessionID: "s", FirstAt: at.Add(-time.Hour), LastAt: at.Add(time.Hour), CostState: "known", CostUSD: cost("9")},
	}
	got, ok := FoldSessionRows(rows)
	if !ok || got.Traces != 2 || got.Requests != 3 || got.CostState != "partial" || got.CostUSD == nil || *got.CostUSD != "0.105" || got.Tokens == nil || *got.Tokens != 5 {
		t.Fatalf("%+v", got)
	}
	if !got.FirstAt.Equal(at) || !got.LastAt.Equal(at.Add(3*time.Minute)) || got.FirstTraceID != "t1" || got.EndUser != "bob" || got.ParentSessionID != "p" || len(got.Agents) != 2 || got.Agents[0] != "planner" {
		t.Fatalf("%+v", got)
	}
	if _, ok := FoldSessionRows([]TraceSummaryDelta{{TeamID: "a", TraceID: "t", SessionID: "s"}}); ok {
		t.Fatal("a session with no request")
	}
	// The query language reads both scopes.
	for scope, q := range map[string]string{TraceScopeSessions: "session.traces>=3 session.failed_evaluations>=1 agent:planner duration>1s", TraceScopeUsers: "user.sessions>=2 user.failed_evaluations>0 cost>0.01"} {
		if _, err := querylang.Parse(q, querylang.Options{Scope: scope, Vis: querylang.Everything}); err != nil {
			t.Fatal(scope, err)
		}
		if _, err := querylang.Parse(`"some text"`, querylang.Options{Scope: scope, Vis: querylang.Everything}); err == nil {
			t.Fatal(scope, "a text search")
		}
		if _, err := querylang.Parse(`topic.intent:*`, querylang.Options{Scope: scope, Vis: querylang.Everything}); err == nil {
			t.Fatal(scope, "a topic term")
		}
	}
	// Each scope counts its own failed results, and keeps the name it was
	// written with.
	for scope, wrong := range map[string]string{TraceScopeSessions: "trace.failed_evaluations>=1", TraceScopeUsers: "session.failed_evaluations>=1", TraceScopeTraces: "user.failed_evaluations>=1"} {
		if _, err := querylang.Parse(wrong, querylang.Options{Scope: scope, Vis: querylang.Everything}); err == nil {
			t.Fatal(scope, "accepted", wrong)
		}
	}
	e, err := querylang.Parse("session.failed_evaluations>=2", querylang.Options{Scope: TraceScopeSessions, Vis: querylang.Everything})
	if err != nil || e.String() != "session.failed_evaluations>=2" {
		t.Fatal("round trip", e, err)
	}
}
