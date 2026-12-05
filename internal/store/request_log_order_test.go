package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRequestLogOrderingClosedBeforeStorage(t *testing.T) {
	for _, f := range []LogFilter{{Sort: "duration_ms;DROP TABLE x"}, {Sort: "principal"}, {Order: "DESC"}, {Order: "desc nulls first"}} {
		if _, e := (*Store)(nil).ListUsage(context.Background(), f); !errors.Is(e, ErrLogOrdering) {
			t.Fatal("ordering must validate before dialing", e)
		}
	}
	if got, e := logOrdering("", ""); e != nil || got != "occurred_at DESC,id DESC" {
		t.Fatal(got, e)
	}
}
func TestRequestLogOrderingPostgresStableAndFiltered(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	at := time.Now().UTC().Truncate(time.Second)
	events := []UsageEvent{
		{At: at, RequestID: "first", Team: "allowed", Status: 200, DurationMS: 30},
		{At: at, RequestID: "second", Team: "allowed", Status: 500, DurationMS: 10},
		{At: at, RequestID: "third", Team: "allowed", Status: 200, DurationMS: 10},
		{At: at.Add(-time.Hour), RequestID: "late-history", Team: "allowed", Status: 429, DurationMS: 20},
		{At: at.Add(-2 * time.Hour), RequestID: "foreign", Team: "other", Status: 100, DurationMS: 0},
	}
	for _, e := range events {
		if err := s.Record(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		sort, order string
		want        []string
	}{
		{"at", "asc", []string{"late-history", "first", "second", "third"}},
		{"at", "desc", []string{"third", "second", "first", "late-history"}},
		{"duration_ms", "asc", []string{"second", "third", "late-history", "first"}},
		{"duration_ms", "desc", []string{"first", "late-history", "third", "second"}},
		{"status", "asc", []string{"first", "third", "late-history", "second"}},
		{"status", "desc", []string{"second", "late-history", "third", "first"}},
	}
	for _, tt := range tests {
		f := LogFilter{Filter: Filter{From: at.Add(-3 * time.Hour), To: at.Add(time.Second), Team: "allowed"}, Status: "all", Sort: tt.sort, Order: tt.order, Limit: 2}
		page, e := s.ListUsage(ctx, f)
		if e != nil || len(page.Items) != 2 || !page.HasMore {
			t.Fatal(tt, e, page)
		}
		if page.Items[0].RequestID != tt.want[0] || page.Items[1].RequestID != tt.want[1] {
			t.Fatalf("first %s/%s %+v", tt.sort, tt.order, page.Items)
		}
		f.Offset = 2
		page, e = s.ListUsage(ctx, f)
		if e != nil || len(page.Items) != 2 || page.HasMore || page.Items[0].RequestID != tt.want[2] || page.Items[1].RequestID != tt.want[3] {
			t.Fatalf("second %s/%s %v %+v", tt.sort, tt.order, e, page)
		}
		// Existing exact filters compose before sorting, including a literal percent.
		f.RequestID = "first%"
		page, e = s.ListUsage(ctx, f)
		if e != nil || len(page.Items) != 0 {
			t.Fatal("wildcard filter widened", e, page)
		}
	}
}
