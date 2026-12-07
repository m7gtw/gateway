package clickhousestore

import (
	"fmt"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func sameScan(t *testing.T, label string, pg, ch []store.AlertScanRow) {
	t.Helper()
	if len(pg) != len(ch) {
		t.Fatalf("%s: PostgreSQL has %d rows, ClickHouse %d\npg=%+v\nch=%+v", label, len(pg), len(ch), pg, ch)
	}
	for i := range pg {
		a, b := pg[i], ch[i]
		if a.Bucket != b.Bucket || a.Group != b.Group || a.Rows != b.Rows || (a.Value == nil) != (b.Value == nil) || a.Value != nil && !near(*a.Value, *b.Value) {
			t.Fatalf("%s: row %d differs\npg=%+v (%v)\nch=%+v (%v)", label, i, a, deref(a.Value), b, deref(b.Value))
		}
	}
}

func deref(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}

// The alert scans return the same rows on both engines for the same
// scan: every request metric the analytics store answers, filters of each
// kind, a group, tumbling buckets and the team restriction.
func TestAlertScanParityClickHouse(t *testing.T) {
	f := newFixture(t)
	end := time.Now().UTC().Truncate(time.Second)
	seedUsage(t, f, end)
	f.pass(t, f.ch, store.AnalyticsCopyOptions{BatchSize: 500, GapSettle: time.Millisecond})
	if len(f.chIDs(t)) != 1500 {
		t.Fatal("copy incomplete")
	}
	week := end.Add(-7 * 24 * time.Hour)
	month := end.Add(-30 * 24 * time.Hour)
	filter := func(field, op string, values ...string) config.AlertRuleFilter {
		return config.AlertRuleFilter{Field: field, Op: op, Values: values}
	}
	scans := map[string]store.AlertScan{
		"count all":           {Signal: "requests", From: month, To: end, Metric: "count"},
		"count none":          {Signal: "requests", From: end.Add(time.Hour), To: end.Add(2 * time.Hour), Metric: "count"},
		"rate none":           {Signal: "requests", From: end.Add(time.Hour), To: end.Add(2 * time.Hour), Metric: "error_rate"},
		"p95 none":            {Signal: "requests", From: end.Add(time.Hour), To: end.Add(2 * time.Hour), Metric: "p95_latency_ms"},
		"errors 5xx":          {Signal: "requests", From: month, To: end, Metric: "count", Filters: []config.AlertRuleFilter{filter("status", "gte", "500")}},
		"status in":           {Signal: "requests", From: month, To: end, Metric: "count", Filters: []config.AlertRuleFilter{filter("status", "eq", "429", "502")}},
		"status not":          {Signal: "requests", From: month, To: end, Metric: "count", Filters: []config.AlertRuleFilter{filter("status", "neq", "200")}},
		"class and code":      {Signal: "requests", From: month, To: end, Metric: "count", Filters: []config.AlertRuleFilter{filter("status_class", "", "5xx"), filter("error_code", "eq", "upstream_error")}},
		"provider not":        {Signal: "requests", From: month, To: end, Metric: "error_count", Filters: []config.AlertRuleFilter{filter("provider", "neq", "pa")}},
		"origin app":          {Signal: "requests", From: month, To: end, Metric: "count", Filters: []config.AlertRuleFilter{filter("origin", "eq", "app")}},
		"requested model":     {Signal: "requests", From: month, To: end, Metric: "count", Filters: []config.AlertRuleFilter{filter("requested_model", "eq", "alias-1")}},
		"slow":                {Signal: "requests", From: month, To: end, Metric: "count", Filters: []config.AlertRuleFilter{filter("duration_ms", "gt", "4000"), filter("attempts", "lte", "1")}},
		"tokens":              {Signal: "requests", From: month, To: end, Metric: "total_tokens", Filters: []config.AlertRuleFilter{filter("input_tokens", "gte", "100")}},
		"error rate by model": {Signal: "requests", From: month, To: end, Metric: "error_rate", GroupBy: "model", Limit: 50},
		"p95 by provider":     {Signal: "requests", From: month, To: end, Metric: "p95_latency_ms", GroupBy: "provider"},
		"p50 by status":       {Signal: "requests", From: month, To: end, Metric: "p50_latency_ms", GroupBy: "status"},
		"p99 by class":        {Signal: "requests", From: month, To: end, Metric: "p99_latency_ms", GroupBy: "status_class"},
		"avg by origin":       {Signal: "requests", From: month, To: end, Metric: "avg_latency_ms", GroupBy: "origin"},
		"teams of one org":    {Signal: "requests", From: month, To: end, Metric: "count", Teams: []string{"alpha", "beta"}, GroupBy: "team"},
		"one team":            {Signal: "requests", From: month, To: end, Metric: "error_rate", Teams: []string{"gamma"}},
		"no team":             {Signal: "requests", From: month, To: end, Metric: "count", Teams: []string{}},
		"daily buckets":       {Signal: "requests", From: week, To: end, Metric: "count", BucketSeconds: 86400},
		"daily rate by team":  {Signal: "requests", From: week, To: end, Metric: "error_rate", BucketSeconds: 86400, GroupBy: "team"},
		"hourly p95 last day": {Signal: "requests", From: end.Add(-24 * time.Hour), To: end, Metric: "p95_latency_ms", BucketSeconds: 3600},
		"guardrail and tier":  {Signal: "requests", From: month, To: end, Metric: "count", Filters: []config.AlertRuleFilter{filter("service_tier", "eq", "flex"), filter("timeout_kind", "eq", "first_byte")}},
		"key and principal":   {Signal: "requests", From: month, To: end, Metric: "count", Filters: []config.AlertRuleFilter{filter("key_id", "eq", "k-1", "k-2"), filter("operation", "neq", "chat")}, GroupBy: "principal"},
	}
	for label, q := range scans {
		pg, err := f.pg.AlertScan(f.ctx, q)
		if err != nil {
			t.Fatal(label, "postgres", err)
		}
		ch, err := f.ch.AlertScan(f.ctx, q)
		if err != nil {
			t.Fatal(label, "clickhouse", err)
		}
		sameScan(t, label, pg, ch)
		if label == "count all" && (len(pg) != 1 || pg[0].Rows == 0) {
			t.Fatal("the seed matched nothing", pg)
		}
		if (label == "rate none" || label == "p95 none") && (len(pg) != 1 || pg[0].Value != nil) {
			t.Fatal(label, "an empty window is unknown, never zero", pg)
		}
		if label == "no team" && (len(pg) != 1 || pg[0].Rows != 0) {
			t.Fatal("an empty team list matches nothing", pg)
		}
	}
	// Spend stays on PostgreSQL: the analytics store refuses it.
	if _, err := f.ch.AlertScan(f.ctx, store.AlertScan{Signal: "requests", From: month, To: end, Metric: "spend_usd"}); err != store.ErrConflict {
		t.Fatal("spend on the analytics store", err)
	}
	// Samples: the same newest rows, restricted to the same teams.
	q := store.AlertScan{Signal: "requests", From: month, To: end, Teams: []string{"gamma"}, Filters: []config.AlertRuleFilter{filter("status", "gte", "500")}}
	pgSamples, err := f.pg.AlertScanSamples(f.ctx, q, 10)
	if err != nil {
		t.Fatal(err)
	}
	chSamples, err := f.ch.AlertScanSamples(f.ctx, q, 10)
	if err != nil || len(pgSamples) != 10 || len(chSamples) != 10 {
		t.Fatal("samples", len(pgSamples), len(chSamples), err)
	}
	for i := range pgSamples {
		a, b := pgSamples[i], chSamples[i]
		if a.RequestID != b.RequestID || a.TraceID != b.TraceID || a.Team != "gamma" || b.Team != "gamma" || a.Status != b.Status || a.Status < 500 || a.Model != b.Model || a.ErrorCode != b.ErrorCode || a.DurationMS != b.DurationMS || !a.At.Equal(b.At) {
			t.Fatalf("sample %d differs: %+v / %+v", i, a, b)
		}
	}
}

// The span scans return the same rows from the stored spans in PostgreSQL
// and from the span table of the analytics store.
func TestAlertSpanScanParityClickHouse(t *testing.T) {
	f := newFixture(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	// The spans go back an hour: in the first hour of a UTC day they
	// fall in the day before, whose partition must exist too.
	if err := f.pg.EnsureSpanPartitions(f.ctx, []time.Time{now, now.Add(-time.Hour)}, 2); err != nil {
		t.Fatal(err)
	}
	rows := []store.SpanRow{}
	for i := 0; i < 60; i++ {
		team := []string{"team-a", "team-b"}[i%2]
		status, code := "ok", 200
		errorCode := ""
		if i%5 == 0 {
			status, code, errorCode = "error", 502, "upstream_error"
		}
		kind, name := store.SpanKindRequest, "POST /v1/chat/completions"
		if i%3 == 0 {
			kind, name = "provider_attempt", "chat provider-"+fmt.Sprint(i%2)
		}
		http := code
		rows = append(rows, store.SpanRow{TeamID: team, TraceID: fmt.Sprintf("%032x", i+1), SpanID: fmt.Sprintf("%016x", i+1), TraceSource: "gateway", RequestID: fmt.Sprintf("req-%d", i), Kind: kind, Name: name, Origin: "app",
			StartedAt: now.Add(-time.Duration(i) * time.Minute), DurationUS: int64(1000 * (i + 1)), Status: status, HTTPStatus: &http, ErrorCode: errorCode, Model: fmt.Sprintf("model-%d", i%4), Provider: fmt.Sprintf("provider-%d", i%2), CostState: "none"})
	}
	// Each trace has one request span in the summaries; write them one
	// trace at a time so the per-trace bound never applies.
	if _, err := f.pg.WriteSpans(f.ctx, rows, 2000, 2); err != nil {
		t.Fatal(err)
	}
	sink := f.ch.Spans()
	if err := sink.EnsureSchema(f.ctx); err != nil {
		t.Fatal(err)
	}
	// The copy settles rows over several passes; wait for all of them. A
	// Waiting pass is not one of them: the first copy waits for every older
	// transaction on the server, which another package's tests may hold for
	// seconds, so the wait is bounded by time, not by a count of passes.
	o := store.AnalyticsCopyOptions{BatchSize: 100, GapSettle: time.Millisecond}
	for deadline := time.Now().Add(settleWait); ; time.Sleep(settlePoll) {
		f.spanPass(t, sink, o)
		n, err := sink.Count(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if n == 60 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("span copy", n)
		}
	}
	from, to := now.Add(-2*time.Hour), now.Add(time.Minute)
	filter := func(field, op string, values ...string) config.AlertRuleFilter {
		return config.AlertRuleFilter{Field: field, Op: op, Values: values}
	}
	scans := map[string]store.AlertScan{
		"count":            {Signal: "spans", From: from, To: to, Metric: "count"},
		"errors":           {Signal: "spans", From: from, To: to, Metric: "error_count", Filters: []config.AlertRuleFilter{filter("status", "eq", "error")}},
		"rate by provider": {Signal: "spans", From: from, To: to, Metric: "error_rate", GroupBy: "provider"},
		"p95 by kind":      {Signal: "spans", From: from, To: to, Metric: "p95_latency_ms", GroupBy: "kind"},
		"avg team a":       {Signal: "spans", From: from, To: to, Metric: "avg_latency_ms", Teams: []string{"team-a"}},
		"http 5xx by name": {Signal: "spans", From: from, To: to, Metric: "count", Filters: []config.AlertRuleFilter{filter("http_status", "gte", "500"), filter("kind", "neq", "routing")}, GroupBy: "name"},
		"slow spans":       {Signal: "spans", From: from, To: to, Metric: "count", Filters: []config.AlertRuleFilter{filter("duration_ms", "gte", "30"), filter("error_code", "eq", "upstream_error")}},
		"buckets":          {Signal: "spans", From: from, To: to, Metric: "p50_latency_ms", BucketSeconds: 600, GroupBy: "team"},
	}
	for label, q := range scans {
		pg, err := f.pg.AlertScan(f.ctx, q)
		if err != nil {
			t.Fatal(label, "postgres", err)
		}
		ch, err := f.ch.AlertScan(f.ctx, q)
		if err != nil {
			t.Fatal(label, "clickhouse", err)
		}
		sameScan(t, label, pg, ch)
		if label == "count" && (len(pg) != 1 || pg[0].Rows != 60) {
			t.Fatal("span seed", pg)
		}
		if label == "avg team a" && (len(pg) != 1 || pg[0].Rows != 30) {
			t.Fatal("team restriction", pg)
		}
	}
	q := store.AlertScan{Signal: "spans", From: from, To: to, Teams: []string{"team-b"}, Filters: []config.AlertRuleFilter{filter("status", "eq", "error")}}
	pgSamples, err := f.pg.AlertScanSamples(f.ctx, q, 5)
	if err != nil {
		t.Fatal(err)
	}
	chSamples, err := f.ch.AlertScanSamples(f.ctx, q, 5)
	if err != nil || len(pgSamples) == 0 || len(pgSamples) != len(chSamples) {
		t.Fatal("span samples", len(pgSamples), len(chSamples), err)
	}
	for i := range pgSamples {
		a, b := pgSamples[i], chSamples[i]
		if a.SpanID != b.SpanID || a.TraceID != b.TraceID || a.Team != "team-b" || b.Team != "team-b" || a.Name != b.Name || a.Status != b.Status || a.DurationMS != b.DurationMS {
			t.Fatalf("span sample %d differs: %+v / %+v", i, a, b)
		}
	}
}
