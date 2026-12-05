package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/clickhousestore"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The explorer's read latency at a realistic span volume, on
// both span engines. Not part of any gate: it runs only with
// GATEWAY_EXPLORER_PROBE=<traces> (PostgreSQL from the owned fixtures) and,
// for the analytics store, GATEWAY_EXPLORER_PROBE_CH_ADDRESS, _DATABASE,
// _USER and _PASSWORD naming a ClickHouse whose user holds the shipped
// grants. It writes the figures to GATEWAY_EXPLORER_PROBE_OUT as JSON.

type probeFigure struct {
	Name  string  `json:"name"`
	Rows  int     `json:"rows"`
	P50MS float64 `json:"p50_ms"`
	P95MS float64 `json:"p95_ms"`
	MaxMS float64 `json:"max_ms"`
}

func probeSpans(rng *rand.Rand, n int, start time.Time, window time.Duration, teams []string) [][]store.SpanRow {
	models := []string{"chat-default", "chat-fast", "chat-large", "embed-small", "responses-pro", "claude-main"}
	out := make([][]store.SpanRow, 0, n)
	hex := func(n int) string {
		const digits = "0123456789abcdef"
		b := make([]byte, n)
		for i := range b {
			b[i] = digits[rng.Intn(16)]
		}
		return string(b)
	}
	for i := 0; i < n; i++ {
		at := start.Add(time.Duration(float64(window) * float64(i) / float64(n)))
		team, model := teams[rng.Intn(len(teams))], models[rng.Intn(len(models))]
		trace, request := hex(32), "probe-"+strconv.Itoa(i)
		failed, fell, flagged, tools := rng.Intn(100) < 3, rng.Intn(100) < 5, rng.Intn(100) < 2, rng.Intn(100) < 10
		base := store.SpanRow{TeamID: team, OrganizationID: "org-" + team, TraceID: trace, TraceSource: "gateway", RequestID: request, Origin: "app", KeyID: "key-" + team, Principal: "svc", CostState: "none", CostResolved: true}
		if rng.Intn(100) < 30 {
			base.SessionID = "sess-" + strconv.Itoa(rng.Intn(n/20+1))
		}
		us := int64(200000 + rng.Intn(2000000))
		in, outTokens, status := int64(100+rng.Intn(900)), int64(20+rng.Intn(400)), 200
		cost := fmt.Sprintf("0.%06d", rng.Intn(9000)+1)
		root := base
		root.SpanID, root.Kind, root.Subkind, root.Name, root.StartedAt, root.DurationUS = hex(16), store.SpanKindRequest, "chat", "POST /v1/chat/completions", at, us
		root.Model, root.Provider, root.InputTokens, root.OutputTokens, root.CostState, root.CostUSD, root.Status, root.FellBack, root.LLMCall = model, "openai", &in, &outTokens, "known", &cost, "ok", fell, false
		if failed {
			root.Status, status, root.ErrorCode = "error", 502, "upstream_http_error"
		}
		root.HTTPStatus = &status
		root.Attributes, _ = json.Marshal(map[string]any{"route": "/v1/chat/completions", "status": status, "attempts": 1, "fell_back": fell, "operation": "chat"})
		rows := []store.SpanRow{root}
		child := func(kind, name string, offset, dur int64, edit func(*store.SpanRow)) {
			r := base
			r.SpanID, r.ParentSpanID, r.Kind, r.Name, r.StartedAt, r.DurationUS, r.Status = hex(16), root.SpanID, kind, name, at.Add(time.Duration(offset)*time.Microsecond), dur, "ok"
			if edit != nil {
				edit(&r)
			}
			rows = append(rows, r)
		}
		child(store.SpanKindRouting, "route "+model, 50, 80, func(r *store.SpanRow) {
			r.Attributes = json.RawMessage(`{"strategy":"ordered","candidates":2}`)
		})
		child(store.SpanKindGuardrail, "guardrail pii-in input", 200, 400, func(r *store.SpanRow) {
			r.GuardrailFlagged = flagged
			r.Attributes = json.RawMessage(`{"guardrail":"pii-in","stage":"input","outcome":"passed","mode":"mask","findings":0}`)
			if flagged {
				r.Attributes = json.RawMessage(`{"guardrail":"pii-in","stage":"input","outcome":"masked","mode":"mask","findings":1}`)
			}
		})
		child(store.SpanKindProviderAttempt, "provider.attempt openai "+model, 900, us-2000, func(r *store.SpanRow) {
			one := int16(1)
			r.Attempt, r.Provider, r.ProviderModel, r.Model, r.InputTokens, r.OutputTokens, r.CostState, r.CostUSD, r.LLMCall, r.HTTPStatus = &one, "openai", model, model, &in, &outTokens, "known", &cost, true, &status
			if failed {
				r.Status = "error"
			}
		})
		if tools {
			child(store.SpanKindTool, "execute_tool search_docs", 1200, 90000, nil)
		}
		out = append(out, rows)
	}
	return out
}

// chartRows is the number of rows a chart's cells add up.
func chartRows(cells []store.ChartCell, err error) (int, error) {
	n := 0
	for _, c := range cells {
		n += int(c.Count)
	}
	return n, err
}

func TestTraceExplorerLoadProbe(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("GATEWAY_EXPLORER_PROBE"))
	if n <= 0 {
		t.Skip("set GATEWAY_EXPLORER_PROBE=<traces> to measure the explorer's reads")
	}
	l := newTenantLab(t, "http://127.0.0.1:1")
	ctx := context.Background()
	now := time.Now().UTC()
	window := 72 * time.Hour
	start := now.Add(-window)
	teams := []string{l.acmeTeam, l.globTeam, "team-probe-3", "team-probe-4"}
	traces := probeSpans(rand.New(rand.NewSource(186006)), n, start, window, teams)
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
	day, week := now.Add(-24*time.Hour), now.Add(-7*24*time.Hour)
	q := func(scope string, from time.Time, limit int, terms ...store.TraceTerm) store.TraceQuery {
		return store.TraceQuery{Scope: scope, From: from, To: now.Add(time.Minute), Terms: terms, Limit: limit}
	}
	scoped := func(tq store.TraceQuery) store.TraceQuery { tq.Teams = []string{l.acmeTeam}; return tq }
	status := store.TraceTerm{Field: "status", Op: store.TermEq, Value: "error"}
	model := store.TraceTerm{Field: "model", Op: store.TermEq, Value: "chat-fast"}
	kind := store.TraceTerm{Field: "span.kind", Op: store.TermEq, Value: store.SpanKindProviderAttempt}
	slow := store.TraceTerm{Field: "duration", Op: store.TermGT, Number: 2e6}
	sample := traces[len(traces)-len(traces)/10]
	var second *store.TraceCursor
	if first, err := l.s.explorerTraces(ctx, q(store.TraceScopeTraces, day, 50)); err == nil && len(first) == 50 {
		second = &store.TraceCursor{At: first[49].FirstAt, ID: first[49].TraceID, Team: first[49].TeamID}
	} else {
		t.Fatal("the first page", len(first), err)
	}
	paged := q(store.TraceScopeTraces, day, 50)
	paged.After = second
	cases := []struct {
		name string
		run  func() (int, error)
	}{
		{"traces: first page, 24 h, every team", func() (int, error) {
			r, err := l.s.explorerTraces(ctx, q(store.TraceScopeTraces, day, 50))
			return len(r), err
		}},
		{"traces: second page by cursor, 24 h", func() (int, error) { r, err := l.s.explorerTraces(ctx, paged); return len(r), err }},
		{"traces: first page, 24 h, one team", func() (int, error) {
			r, err := l.s.explorerTraces(ctx, scoped(q(store.TraceScopeTraces, day, 50)))
			return len(r), err
		}},
		{"traces: status:error, 24 h", func() (int, error) {
			r, err := l.s.explorerTraces(ctx, q(store.TraceScopeTraces, day, 50, status))
			return len(r), err
		}},
		{"traces: model and duration>2s, 24 h", func() (int, error) {
			r, err := l.s.explorerTraces(ctx, q(store.TraceScopeTraces, day, 50, model, slow))
			return len(r), err
		}},
		{"traces: first page, 7 d (all data)", func() (int, error) {
			r, err := l.s.explorerTraces(ctx, q(store.TraceScopeTraces, week, 50))
			return len(r), err
		}},
		{"traces: status:error, 7 d (all data)", func() (int, error) {
			r, err := l.s.explorerTraces(ctx, q(store.TraceScopeTraces, week, 50, status))
			return len(r), err
		}},
		{"traces: one trace by ID, 7 d", func() (int, error) {
			r, err := l.s.explorerTraces(ctx, q(store.TraceScopeTraces, week, 50, store.TraceTerm{Field: "trace_id", Op: store.TermEq, Value: sample[0].TraceID}))
			return len(r), err
		}},
		{"spans: first page, 24 h", func() (int, error) {
			r, err := l.s.explorerSpans(ctx, q(store.TraceScopeSpans, day, 50))
			return len(r), err
		}},
		{"spans: model calls in error, 24 h", func() (int, error) {
			r, err := l.s.explorerSpans(ctx, q(store.TraceScopeSpans, day, 50, kind, status))
			return len(r), err
		}},
		{"spans: first page, 7 d (all data)", func() (int, error) {
			r, err := l.s.explorerSpans(ctx, q(store.TraceScopeSpans, week, 50))
			return len(r), err
		}},
		{"facets: traces, 24 h", func() (int, error) {
			f, err := l.s.explorerFacets(ctx, q(store.TraceScopeTraces, day, 0), "")
			return int(f.Total), err
		}},
		{"facets: traces, 7 d (all data)", func() (int, error) {
			f, err := l.s.explorerFacets(ctx, q(store.TraceScopeTraces, week, 0), "")
			return int(f.Total), err
		}},
		{"facets: spans, 24 h", func() (int, error) {
			f, err := l.s.explorerFacets(ctx, q(store.TraceScopeSpans, day, 0), "")
			return int(f.Total), err
		}},
		{"histogram: traces, 24 h", func() (int, error) {
			h, err := l.s.explorerHistogram(ctx, q(store.TraceScopeTraces, day, 0))
			return len(h), err
		}},
		{"figures: traces, 24 h", func() (int, error) {
			st, err := l.s.explorerStats(ctx, q(store.TraceScopeTraces, day, 0))
			return int(st.Rows), err
		}},
		{"figures: traces, 7 d (all data)", func() (int, error) {
			st, err := l.s.explorerStats(ctx, q(store.TraceScopeTraces, week, 0))
			return int(st.Rows), err
		}},
		{"figures: spans, 24 h", func() (int, error) {
			st, err := l.s.explorerStats(ctx, q(store.TraceScopeSpans, day, 0))
			return int(st.Rows), err
		}},
		{"chart: traces, count by model, 24 h", func() (int, error) {
			return chartRows(l.s.explorerChart(ctx, q(store.TraceScopeTraces, day, 0), "count", "model"))
		}},
		{"chart: traces, cost by team, 7 d (all data)", func() (int, error) {
			return chartRows(l.s.explorerChart(ctx, q(store.TraceScopeTraces, week, 0), "cost", "team"))
		}},
		{"chart: spans, mean duration by status, 24 h", func() (int, error) {
			return chartRows(l.s.explorerChart(ctx, q(store.TraceScopeSpans, day, 0), "duration", "status"))
		}},
		{"detail: one trace with its summary", func() (int, error) {
			r, _, err := l.s.readStoredTrace(ctx, sample[0].TraceID, nil)
			return len(r.Spans), err
		}},
		{"detail: the Logs tab's records", func() (int, error) {
			r, _, err := l.db.TraceRecords(ctx, sample[0].TraceID, nil, nil, store.TraceRecordOptions{ChargeLines: true, Receipts: true, Reservations: true, Audit: true})
			return len(r), err
		}},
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
		t.Logf("%-42s rows %7d  p50 %8.2f ms  p95 %8.2f ms  max %8.2f ms", f.Name, f.Rows, f.P50MS, f.P95MS, f.MaxMS)
	}
	report := map[string]any{"engine": engine, "traces": n, "spans": spans, "window_hours": window.Hours(), "teams": len(teams), "write_seconds": writeSeconds, "measured_at": now, "runs_per_case": 20, "figures": figures}
	if out := os.Getenv("GATEWAY_EXPLORER_PROBE_OUT"); out != "" {
		b, _ := json.MarshalIndent(report, "", " ")
		if err := os.WriteFile(out, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("engine %s: %d traces, %d spans written in %.1f s", engine, n, spans, writeSeconds)
}
