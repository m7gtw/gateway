package gateway

import (
	"context"
	"encoding/json"
	"math/rand"
	"os"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/clickhousestore"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// What the query language costs at a realistic span volume, on
// both span engines: OR and NOT, lists, a span field asked of traces, child.
// and parent. terms, and a facet of any field. Same generated traces and
// same method as TestTraceExplorerLoadProbe, whose environment it shares for
// the analytics store. Not part of any gate: it runs only with
// GATEWAY_QUERY_PROBE=<traces> and writes its figures to
// GATEWAY_QUERY_PROBE_OUT as JSON.
func TestTraceQueryLoadProbe(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("GATEWAY_QUERY_PROBE"))
	if n <= 0 {
		t.Skip("set GATEWAY_QUERY_PROBE=<traces> to measure the query language's reads")
	}
	l := newTenantLab(t, "http://127.0.0.1:1")
	ctx := context.Background()
	now := time.Now().UTC()
	window := 72 * time.Hour
	start := now.Add(-window)
	teams := []string{l.acmeTeam, l.globTeam, "team-probe-3", "team-probe-4"}
	traces := probeSpans(rand.New(rand.NewSource(186007)), n, start, window, teams)
	engine := "database"
	var ch clickhousestore.SpanSink
	if address := os.Getenv("GATEWAY_EXPLORER_PROBE_CH_ADDRESS"); address != "" {
		engine = "analytics_store"
		t.Setenv("PROBE_CH_USER", os.Getenv("GATEWAY_EXPLORER_PROBE_CH_USER"))
		t.Setenv("PROBE_CH_PASSWORD", os.Getenv("GATEWAY_EXPLORER_PROBE_CH_PASSWORD"))
		conf := config.AnalyticsStoreConfig{Engine: config.AnalyticsStoreEngineClickHouse, Addresses: []string{address}, Database: os.Getenv("GATEWAY_EXPLORER_PROBE_CH_DATABASE"), UsernameEnv: "PROBE_CH_USER", PasswordEnv: "PROBE_CH_PASSWORD", TLS: config.AnalyticsStoreTLS{Mode: "disable"}, Copy: config.AnalyticsStoreCopy{Interval: "200ms", MaxLag: "10s"}}
		withClickHouse(t, l.s, conf)
		l.s.base.Spans.Engine = config.SpanEngineAnalyticsStore
		ch = l.s.analyticsStore.Spans()
		if err := ch.EnsureEngineSchema(ctx, 14); err != nil {
			t.Fatal("the shipped grants must cover the engine schema:", err)
		}
	} else {
		days := []time.Time{}
		for d := start.Truncate(24 * time.Hour); !d.After(now); d = d.AddDate(0, 0, 1) {
			days = append(days, d)
		}
		if err := l.db.EnsureSpanPartitions(ctx, days, 2); err != nil {
			t.Fatal(err)
		}
	}
	wrote := time.Now()
	spans := 0
	for i := 0; i < len(traces); i += 1000 {
		batch := []store.SpanRow{}
		for _, rows := range traces[i:min(i+1000, len(traces))] {
			batch = append(batch, rows...)
		}
		spans += len(batch)
		if engine == "database" {
			if _, err := l.db.WriteSpans(ctx, batch, 2000, 2); err != nil {
				t.Fatal(err)
			}
			continue
		}
		deltas := store.SummarizeTraceDeltas(batch)
		if err := ch.WriteBatch(ctx, batch, deltas, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
	writeSeconds := time.Since(wrote).Seconds()
	if engine == "database" {
		// As a database that has been running: visibility set and statistics
		// current, so the first reads do not pay for the bulk load.
		l.exec(`VACUUM (ANALYZE) gateway_trace_summaries`)
		l.exec(`VACUUM (ANALYZE) gateway_spans`)
	}
	day := now.Add(-24 * time.Hour)
	all := querylang.Visibility{Tags: true, Session: true, EndUser: true, Cost: true, Results: true, Text: true, Spans: true}
	query := func(scope, text string) store.TraceQuery {
		expr, err := querylang.Parse(text, querylang.Options{Scope: scope, Vis: all})
		if err != nil {
			t.Fatal(text, err)
		}
		return store.TraceQuery{Scope: scope, From: day, To: now.Add(time.Minute), Expr: expr, Limit: 50}
	}
	page := func(scope, text string) func() (int, error) {
		q := query(scope, text)
		return func() (int, error) {
			if scope == store.TraceScopeSpans {
				r, err := l.s.explorerSpans(ctx, q)
				return len(r), err
			}
			r, err := l.s.explorerTraces(ctx, q)
			return len(r), err
		}
	}
	count := func(scope, text string) func() (int, error) {
		q := query(scope, text)
		q.Limit = 0
		return func() (int, error) {
			f, err := l.s.explorerFacets(ctx, q, "")
			return int(f.Total), err
		}
	}
	facet := func(scope, text, field string) func() (int, error) {
		q := query(scope, text)
		q.Limit = 0
		return func() (int, error) {
			values, err := l.s.explorerFacetValues(ctx, q, field)
			total := 0
			for _, v := range values {
				total += int(v.Count)
			}
			return total, err
		}
	}
	const tr, sp = store.TraceScopeTraces, store.TraceScopeSpans
	cases := []struct {
		name string
		run  func() (int, error)
	}{
		{"traces page: status:error", page(tr, "status:error")},
		{"traces page: status:error OR fell_back:true", page(tr, "status:error OR fell_back:true")},
		{"traces page: model:(chat-fast OR chat-large) -status:error duration>1s", page(tr, "model:(chat-fast OR chat-large) -status:error duration>1s")},
		{"traces page: NOT (model:chat-fast OR fell_back:true) session:*", page(tr, "NOT (model:chat-fast OR fell_back:true) session:*")},
		{"traces page: guardrail.pii-in.outcome:masked (a span field)", page(tr, "guardrail.pii-in.outcome:masked")},
		{"traces page: http_status>=500 (a span field)", page(tr, "http_status>=500")},
		{"traces page: child.span.kind:tool child.status:ok (one span)", page(tr, "child.span.kind:tool child.status:ok")},
		{"traces page: child.span.kind:tool -fell_back:true model:chat-large", page(tr, "child.span.kind:tool -fell_back:true model:chat-large")},
		{"traces count: status:error OR fell_back:true", count(tr, "status:error OR fell_back:true")},
		{"traces count: guardrail.pii-in.outcome:masked (a span field)", count(tr, "guardrail.pii-in.outcome:masked")},
		{"traces count: child.span.kind:tool child.status:ok (one span)", count(tr, "child.span.kind:tool child.status:ok")},
		{"traces facet of valuation, every trace", facet(tr, "", "valuation")},
		{"spans page: span.kind:provider_attempt (status:error OR duration>1500ms)", page(sp, "span.kind:provider_attempt (status:error OR duration>1500ms)")},
		{"spans page: span.kind:guardrail guardrail.flagged:true parent.span.kind:request", page(sp, "span.kind:guardrail guardrail.flagged:true parent.span.kind:request")},
		{"spans page: span.kind:request child.span.kind:tool", page(sp, "span.kind:request child.span.kind:tool")},
		{"spans count: span.kind:provider_attempt (status:error OR duration>1500ms)", count(sp, "span.kind:provider_attempt (status:error OR duration>1500ms)")},
		{"spans facet of guardrail.pii-in.outcome, every span", facet(sp, "", "guardrail.pii-in.outcome")},
		{"spans facet of provider, model:chat-fast OR model:chat-large", facet(sp, "model:chat-fast OR model:chat-large", "provider")},
	}
	figures := []probeFigure{}
	for _, c := range cases {
		times := []float64{}
		rows := 0
		for i := 0; i < 21; i++ {
			began := time.Now()
			got, err := c.run()
			if err != nil {
				t.Fatal(c.name, err)
			}
			if i > 0 { // the first run warms the caches
				times = append(times, float64(time.Since(began).Microseconds())/1000)
			}
			rows = got
		}
		sort.Float64s(times)
		f := probeFigure{Name: c.name, Rows: rows, P50MS: times[len(times)/2], P95MS: times[len(times)*95/100], MaxMS: times[len(times)-1]}
		figures = append(figures, f)
		t.Logf("%-64s rows %7d  p50 %8.2f ms  p95 %8.2f ms  max %8.2f ms", f.Name, f.Rows, f.P50MS, f.P95MS, f.MaxMS)
	}
	report := map[string]any{"engine": engine, "traces": n, "spans": spans, "window_hours": window.Hours(), "teams": len(teams), "write_seconds": writeSeconds, "measured_at": now, "runs_per_case": 20, "figures": figures}
	if out := os.Getenv("GATEWAY_QUERY_PROBE_OUT"); out != "" {
		b, _ := json.MarshalIndent(report, "", " ")
		if err := os.WriteFile(out, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("engine %s: %d traces, %d spans written in %.1f s", engine, n, spans, writeSeconds)
}
