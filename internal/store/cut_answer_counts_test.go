package store

import (
	"context"
	"testing"
	"time"
)

// An answer cut after it started keeps the status the client received
// (200) and a cut code. Every count of errors reads the code: the analytics
// summary, the request log filter, the session summary and the rollups. On
// the old code all four counted these rows as successes.
func TestCutAnswersCountAsErrorsPostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	day := time.Now().UTC().Truncate(24 * time.Hour).Add(-48 * time.Hour)
	at := day.Add(10 * time.Hour)
	rows := []struct {
		id, code string
		status   int
	}{
		{"whole", "", 200},
		{"provider-cut", "stream_interrupted", 200},
		{"gateway-cut", "stream_aborted", 200},
		{"client-cut", "client_closed_stream", 200},
		{"refused", "model_forbidden", 403},
		{"upstream", "", 502},
	}
	for i, r := range rows {
		e := UsageEvent{At: at.Add(time.Duration(i) * time.Second), RequestID: "cut-count-" + r.id, TraceID: "0123456789abcdef0123456789abcdef", Principal: "app", KeyID: "cut-key", Team: "cut-team", Operation: "chat", Model: "cut-model", Provider: "cut-provider", Status: r.status, DurationMS: 5, ErrorCode: r.code, SessionID: "cut-session"}
		if err := s.Record(ctx, e); err != nil {
			t.Fatal(r.id, err)
		}
	}
	window := Filter{From: day, To: day.Add(24 * time.Hour), Team: "cut-team"}
	report, err := s.Analytics(ctx, window)
	if err != nil {
		t.Fatal(err)
	}
	if got := report.Summary; got.Requests != 6 || got.Success != 1 || got.Errors != 5 {
		t.Fatalf("analytics summary %+v", got)
	}
	for status, want := range map[string]int{"error": 5, "success": 1, "all": 6} {
		page, err := s.ListUsage(ctx, LogFilter{Filter: window, Status: status, Limit: 50})
		if err != nil || len(page.Items) != want {
			t.Fatalf("log filter %s: %d rows, %v", status, len(page.Items), err)
		}
	}
	session, err := s.SessionSummary(ctx, "cut-session", "cut-team", window.From, window.To)
	if err != nil || session.Requests != 6 || session.Errors != 5 {
		t.Fatalf("session summary %+v, %v", session, err)
	}
	if err := s.BuildRollups(ctx, day, day); err != nil {
		t.Fatal(err)
	}
	rollups, err := s.Rollups(ctx, day, day, "cut-team")
	if err != nil || len(rollups.Days) != 1 || rollups.Days[0].Requests != 6 || rollups.Days[0].Errors != 5 {
		t.Fatalf("rollups %+v, %v", rollups.Days, err)
	}
}
