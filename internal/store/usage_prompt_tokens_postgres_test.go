package store

import (
	"fmt"
	"reflect"
	"testing"
	"time"
)

// The prompt counted the same on every route: native Messages
// records input_tokens without the prompt-cache reads and writes, Chat
// Completions with them. prompt_tokens reads the proven measurement split,
// so both rows count 21,016; a row without a split is left out of the sums
// and of prompt_token_reports, never counted as zero.
func TestUsagePromptTokensSameOnEveryRoutePostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	now := time.Now().UTC()
	i := func(v int64) *int64 { return &v }
	rows := []struct {
		id                  string
		in, cached          int64
		split               bool
		measured, read, w5m int64
		w1h                 int64
	}{
		{"prompt-tokens-messages", 13, 21003, true, 21016, 21003, 0, 0},
		{"prompt-tokens-chat", 21016, 21003, true, 21016, 21003, 0, 0},
		{"prompt-tokens-write", 13, 0, true, 21016, 0, 15000, 6003},
		{"prompt-tokens-unproven", 13, 21003, false, 0, 0, 0, 0},
	}
	for n, r := range rows {
		if err := s.Record(ctx, UsageEvent{At: now, RequestID: r.id, TraceID: fmt.Sprintf("%032x", n+1), Principal: "p", KeyID: "k", Team: "prompt-tokens", Operation: "chat", Model: "claude", Provider: "anthropic", Status: 200, InputTokens: i(r.in), OutputTokens: i(4), CachedInputTokens: i(r.cached), InternalID: fmt.Sprintf("%032x", n+100)}); err != nil {
			t.Fatal(err)
		}
		if r.split {
			if _, err := s.pool.Exec(ctx, `UPDATE gateway_usage_events SET measured_input_tokens=$2,cache_read_tokens=$3,cache_write_tokens=$4,cache_write_1h_tokens=$5 WHERE request_id=$1`, r.id, r.measured, r.read, r.w5m, r.w1h); err != nil {
				t.Fatal(err)
			}
		}
	}
	res, err := s.UsageQuery(ctx, UsageQuery{From: now.Add(-time.Hour), To: now.Add(time.Minute), Metrics: []string{"input_tokens", "cached_input_tokens", "prompt_tokens", "cache_read_tokens", "cache_write_tokens", "prompt_token_reports"}, Filters: map[string][]string{"team": {"prompt-tokens"}}, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) != 1 {
		t.Fatalf("rows %v", res.Rows)
	}
	got := []int64{}
	for _, v := range res.Rows[0] {
		switch n := v.(type) {
		case int64:
			got = append(got, n)
		default:
			t.Fatalf("%T %v in %v", v, v, res.Rows[0])
		}
	}
	// input_tokens mixes the two meanings (13+21016+13+13); prompt_tokens
	// does not: three proven rows of 21,016, the unproven one left out.
	want := []int64{21055, 63009, 63048, 42006, 21003, 3}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v (columns %v)", got, want, res.Columns)
	}
}
