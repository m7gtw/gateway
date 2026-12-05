package clickhousestore

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// The query language on the request log. The same pages, in the
// same order, the same facet counts and the same alert scans on both
// engines for the same query; each older filter and its query select the
// same rows; and the rows a query keeps are the rows the in-memory matcher
// of internal/querylang keeps.

// usageFacts is a request log row for the reference matcher.
type usageFacts struct{ e store.UsageEvent }

func (f usageFacts) Fact(field, key string) any {
	e := f.e
	number := func(p *int64) any {
		if p == nil {
			return nil
		}
		return float64(*p)
	}
	switch field {
	case "status":
		for _, code := range store.CutAnswerCodes {
			if e.ErrorCode == code {
				return "error"
			}
		}
		if e.Status >= 400 {
			return "error"
		}
		return "ok"
	case "origin":
		if e.Origin == "" {
			return "app"
		}
		return e.Origin
	case "shadow":
		return e.Origin == "shadow"
	case "model":
		return e.Model
	case "team":
		return e.Team
	case "session":
		return e.SessionID
	case "end_user":
		return e.EndUser
	case "trace_id":
		return e.TraceID
	case "request_id":
		return e.RequestID
	case "duration":
		return float64(e.DurationMS) * 1000
	case "tokens.input":
		return number(e.InputTokens)
	case "tokens.output":
		return number(e.OutputTokens)
	case "tokens.total":
		if e.InputTokens == nil && e.OutputTokens == nil {
			return nil
		}
		total := 0.0
		for _, p := range []*int64{e.InputTokens, e.OutputTokens} {
			if p != nil {
				total += float64(*p)
			}
		}
		return total
	case "provider":
		return e.Provider
	case "requested_model":
		return e.RequestedModel
	case "operation":
		return e.Operation
	case "http_status":
		return float64(e.Status)
	case "error_code":
		return e.ErrorCode
	case "attempts":
		if e.Attempts == nil {
			return nil
		}
		return float64(*e.Attempts)
	case "timeout":
		return e.TimeoutKind
	case "service_tier":
		return e.ServiceTier
	case "key":
		return e.KeyID
	case "principal":
		return e.Principal
	case "owner":
		if e.OwnerKind == "" {
			return ""
		}
		return e.OwnerKind + ":" + e.OwnerID
	case "guardrail.blocked":
		return e.GuardrailBlocked != ""
	case "ttfb":
		if e.TTFBMS == nil {
			return nil
		}
		return float64(*e.TTFBMS) * 1000
	case "helper":
		return e.HelperKind
	case "batch":
		return e.BatchID
	case "parent_request":
		return e.ParentRequestID
	case "prompt.id":
		return e.PromptID
	case "prompt.revision":
		if e.PromptRevision == 0 {
			return nil
		}
		return float64(e.PromptRevision)
	case "prompt.source":
		return e.PromptSource
	case "tag":
		if v, ok := e.Tags[key]; ok {
			return v
		}
		return nil
	}
	panic("no reference for the log field " + field)
}

func TestLogQueryEquivalentToPostgres(t *testing.T) {
	f := newFixture(t)
	end := time.Now().UTC().Truncate(time.Second)
	seedUsage(t, f, end)
	f.pass(t, f.ch, store.AnalyticsCopyOptions{BatchSize: 1000})
	window := store.Filter{From: end.Add(-40 * 24 * time.Hour), To: end}
	parse := func(q string) *querylang.Expr {
		t.Helper()
		e, err := querylang.Parse(q, querylang.Options{Scope: querylang.ScopeLogs, Vis: querylang.Everything})
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return e
	}
	// Every row, for the reference.
	var all []store.UsageEvent
	for offset := 0; ; offset += 100 {
		page, err := f.pg.ListUsage(f.ctx, store.LogFilter{Filter: window, Status: "all", Limit: 100, Offset: offset})
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, page.Items...)
		if !page.HasMore {
			break
		}
	}
	if len(all) != 1500 {
		t.Fatal("fixture", len(all))
	}
	pages := func(filter store.LogFilter) (store.LogPage, store.LogPage) {
		t.Helper()
		pg, err := f.pg.ListUsage(f.ctx, filter)
		if err != nil {
			t.Fatal(err)
		}
		ch, err := f.ch.ListUsage(f.ctx, filter, logScope(f.ctx, f.pg, filter))
		if err != nil {
			t.Fatal(err)
		}
		for i := range min(len(pg.Items), len(ch.Items)) {
			if pg.Items[i].At.Equal(ch.Items[i].At) {
				ch.Items[i].At = pg.Items[i].At
			}
		}
		return pg, ch
	}
	matched := 0
	for _, q := range []string{
		"status:error", "-status:error", "status:ok OR http_status:429", "status:error provider:pa OR status:ok provider:pb", "status:error (provider:pa OR provider:pb)", "NOT (status:error OR provider:pa)",
		"http_status:[500 TO 599]", "http_status>=500 -http_status:502", "http_status:(429 OR 502)", "-http_status:(429 OR 502) status:error", "duration>4s", "duration:[1s TO 1500ms]", "duration<=100ms OR duration>=4900ms",
		"model:model-1*", "model:(model-3 OR model-7 OR model-24)", "-model:model-1* provider:pc operation:embeddings", "team:beta", "team:(alpha OR gamma) status:error", "-team:beta -team:gamma",
		"key:k-7", "key:k-1*", "principal:p-beta-*", "end_user:*", "-end_user:*", "end_user:user-2", "session:sess-3", "session:* status:error", "-session:* -end_user:*",
		"owner:*", "owner:user:usr_00000000000000000000000000000001", "owner:user:* -owner:user:usr_00000000000000000000000000000001", "attempts:*", "attempts>=2", "-attempts>=2", "attempts:[2 TO 3]",
		"tokens.input>=800", "tokens.input:*", "-tokens.input:*", "tokens.output<10 tokens.input>100", "error_code:rate_limited", "error_code:(rate_limited OR upstream_error)", "error_code:* status:error", "error_code:* http_status:200",
		"tag.env:dev", "tag.env:(dev OR prod)", "tag.env:*", "-tag.env:*", "tag.env:dev OR tag.app:*", "origin:app", "-origin:app", "shadow:false", "shadow:true", "request_id:r-77", "request_id:(r-1 OR r-2 OR r-1499)", "request_id:r-14*",
		"trace_id:0000000000000000000000000000002a", "operation:(chat OR responses) -provider:pb http_status:200 duration>2s", "requested_model:*", "service_tier:*", "timeout:*", "guardrail.blocked:true", "guardrail.blocked:false status:error",
		"helper:*", "batch:*", "parent_request:*", "prompt.id:p-1", "prompt.id:p-* prompt.revision:2", "prompt.source:declared", "prompt.id:* -prompt.revision:*", "-prompt.id:*", "prompt.revision>=2 prompt.source:(rendered OR system)", "ttfb:*", "ttfb<1s", "tokens.total>=1000", "tokens.total:[100 TO 400]", "-tokens.total:*",
	} {
		e := parse(q)
		want := []string{}
		for _, row := range all {
			if querylang.Match(e, usageFacts{row}) {
				want = append(want, row.RequestID)
			}
		}
		filter := store.LogFilter{Filter: window, Status: "all", Limit: 100, Query: e}
		pg, ch := pages(filter)
		if !reflect.DeepEqual(pg, ch) {
			t.Fatalf("%s: pages differ\npg=%d rows\nch=%d rows", q, len(pg.Items), len(ch.Items))
		}
		for i, row := range pg.Items {
			if i >= len(want) || row.RequestID != want[i] {
				t.Fatalf("%s: row %d is %s; the reference keeps %d rows", q, i, row.RequestID, len(want))
			}
		}
		if len(pg.Items) != min(len(want), 100) {
			t.Fatalf("%s: %d rows, the reference keeps %d", q, len(pg.Items), len(want))
		}
		if len(want) > 0 {
			matched++
		}
	}
	if matched < 55 {
		t.Fatal("too many queries matched nothing:", matched)
	}
	// Each older filter and its query select the same page.
	for q, edit := range map[string]func(*store.LogFilter){
		"http_status:502":    func(l *store.LogFilter) { l.StatusCode = 502 },
		"status:error":       func(l *store.LogFilter) { l.Status = "error" },
		"status:ok":          func(l *store.LogFilter) { l.Status = "success" },
		"team:beta":          func(l *store.LogFilter) { l.Team = "beta" },
		"model:model-3":      func(l *store.LogFilter) { l.Model = "model-3" },
		"provider:pb":        func(l *store.LogFilter) { l.Provider = "pb" },
		"operation:chat":     func(l *store.LogFilter) { l.Operation = "chat" },
		"key:k-7":            func(l *store.LogFilter) { l.KeyID = "k-7" },
		"principal:p-beta-1": func(l *store.LogFilter) { l.Principal = "p-beta-1" },
		"end_user:user-2":    func(l *store.LogFilter) { l.EndUser = "user-2" },
		"session:sess-3":     func(l *store.LogFilter) { l.SessionID = "sess-3" },
		"request_id:r-77":    func(l *store.LogFilter) { l.RequestID = "r-77" },
		"tag.env:dev":        func(l *store.LogFilter) { l.Tags = map[string]string{"env": "dev"} },
		"origin:app":         func(l *store.LogFilter) { l.Origin = "app" },
		"owner:user:usr_00000000000000000000000000000001": func(l *store.LogFilter) { l.OwnerKind, l.OwnerID = "user", "usr_00000000000000000000000000000001" },
		"trace_id:0000000000000000000000000000002a":       func(l *store.LogFilter) { l.TraceID = "0000000000000000000000000000002a" },
	} {
		old := store.LogFilter{Filter: window, Status: "all", Limit: 100}
		edit(&old)
		for engine, read := range map[string]func(store.LogFilter) (store.LogPage, error){
			"database": func(l store.LogFilter) (store.LogPage, error) { return f.pg.ListUsage(f.ctx, l) },
			"analytics store": func(l store.LogFilter) (store.LogPage, error) {
				return f.ch.ListUsage(f.ctx, l, logScope(f.ctx, f.pg, l))
			},
		} {
			a, err := read(old)
			if err != nil {
				t.Fatal(q, err)
			}
			b, err := read(store.LogFilter{Filter: window, Status: "all", Limit: 100, Query: parse(q)})
			if err != nil {
				t.Fatal(q, err)
			}
			if !reflect.DeepEqual(a, b) || len(a.Items) == 0 {
				t.Fatalf("%s on the %s: the filter keeps %d rows, the query %d", q, engine, len(a.Items), len(b.Items))
			}
		}
	}
	// Resolved sets: traces, and requests by team (a request ID is only
	// unique within its team).
	sets := querylang.And(parse("status:ok OR status:error"), querylang.Or(
		&querylang.Expr{Kind: querylang.KindTraces, IDs: []string{all[3].TraceID, all[9].TraceID}},
		&querylang.Expr{Kind: querylang.KindRequests, ByTeam: map[string][]string{all[20].Team: {all[20].RequestID, all[21].RequestID}, "nobody": {all[30].RequestID}}}))
	pg, ch := pages(store.LogFilter{Filter: window, Status: "all", Limit: 100, Query: sets})
	wantSet := 3
	if all[21].Team == all[20].Team {
		wantSet = 4
	}
	if !reflect.DeepEqual(pg, ch) || len(pg.Items) != wantSet {
		t.Fatal("resolved sets", len(pg.Items), len(ch.Items), wantSet)
	}
	for _, empty := range []*querylang.Expr{{Kind: querylang.KindTraces}, {Kind: querylang.KindRequests}, {Kind: querylang.KindFalse}} {
		if pg, ch := pages(store.LogFilter{Filter: window, Status: "all", Limit: 100, Query: empty}); len(pg.Items) != 0 || len(ch.Items) != 0 {
			t.Fatal("an empty set matched", len(pg.Items), len(ch.Items))
		}
	}
	// An unresolved term is refused by both, never ignored.
	for _, kind := range []string{querylang.KindEval, querylang.KindText, querylang.KindRelated} {
		bad := store.LogFilter{Filter: window, Status: "all", Limit: 100, Query: &querylang.Expr{Kind: kind, Rel: querylang.RelRequest}}
		if _, err := f.pg.ListUsage(f.ctx, bad); err == nil {
			t.Fatal("the database read an unresolved", kind)
		}
		if _, err := f.ch.ListUsage(f.ctx, bad, logScope(f.ctx, f.pg, bad)); err == nil {
			t.Fatal("the analytics store read an unresolved", kind)
		}
	}
	// Facets: the same counts, and the reference's.
	for _, field := range []string{"model", "provider", "status", "operation", "team", "error_code", "tag.env", "owner", "shadow", "guardrail.blocked", "session"} {
		filter := store.LogFilter{Filter: window, Status: "all", Query: parse("-http_status:201")}
		pg, err := f.pg.LogFacet(f.ctx, filter, field)
		if err != nil {
			t.Fatal(field, err)
		}
		ch, err := f.ch.LogFacet(f.ctx, filter, field, logScope(f.ctx, f.pg, filter))
		if err != nil {
			t.Fatal(field, err)
		}
		if !reflect.DeepEqual(pg, ch) || len(pg) == 0 {
			t.Fatalf("facet %s differs:\npg=%v\nch=%v", field, pg, ch)
		}
		fl, key, _ := querylang.FieldOf(querylang.ScopeLogs, field)
		counts := map[string]int64{}
		for _, row := range all {
			if row.Status == 201 {
				continue
			}
			switch v := (usageFacts{row}).Fact(fl.Name, key).(type) {
			case string:
				if v != "" {
					counts[v]++
				}
			case bool:
				if v {
					counts["true"]++
				} else {
					counts["false"]++
				}
			}
		}
		for _, c := range pg {
			if counts[c.Value] != c.Count {
				t.Fatalf("facet %s: %s is %d, the reference counts %d", field, c.Value, c.Count, counts[c.Value])
			}
		}
		if len(pg) != min(len(counts), 50) {
			t.Fatalf("facet %s: %d values, the reference has %d", field, len(pg), len(counts))
		}
	}
	// The tag names in use, and the sum of tokens.
	names := store.LogFilter{Filter: window, Status: "all", Query: parse("tokens.total>=1000 OR -tokens.total:*")}
	pgNames, err := f.pg.LogFacet(f.ctx, names, store.FacetTagNames)
	if err != nil {
		t.Fatal(err)
	}
	chNames, err := f.ch.LogFacet(f.ctx, names, store.FacetTagNames, logScope(f.ctx, f.pg, names))
	if err != nil || !reflect.DeepEqual(pgNames, chNames) || len(pgNames) != 2 || pgNames[0].Value != "env" {
		t.Fatal("tag names", pgNames, chNames, err)
	}
	wantEnv := int64(0)
	for _, row := range all {
		if querylang.Match(names.Query, usageFacts{row}) {
			wantEnv++
		}
	}
	if pgNames[0].Count != wantEnv || wantEnv == 0 {
		t.Fatal("rows with the env tag", pgNames[0].Count, wantEnv)
	}
	for _, field := range []string{"duration", "http_status", "nope", "span.kind"} {
		if _, err := f.pg.LogFacet(f.ctx, store.LogFilter{Filter: window, Status: "all"}, field); err == nil {
			t.Fatal("the database counted", field)
		}
		if _, err := f.ch.LogFacet(f.ctx, store.LogFilter{Filter: window, Status: "all"}, field, store.TeamScope{All: true}); err == nil {
			t.Fatal("the analytics store counted", field)
		}
	}
	// Alert scans with a query: the same rows on both engines, beside the
	// rule's filters and with its grouping.
	month := end.Add(-30 * 24 * time.Hour)
	for name, scan := range map[string]store.AlertScan{
		"count":             {Signal: "requests", From: month, To: end, Metric: "count", Query: parse("status:error (provider:pa OR provider:pb) -http_status:429")},
		"error rate by key": {Signal: "requests", From: month, To: end, Metric: "error_rate", GroupBy: "model", Limit: 50, Query: parse("team:(alpha OR beta) duration>1s")},
		"p95 with teams":    {Signal: "requests", From: month, To: end, Metric: "p95_latency_ms", Teams: []string{"alpha", "gamma"}, Query: parse("NOT (operation:chat OR tag.env:dev)")},
		"buckets":           {Signal: "requests", From: end.Add(-7 * 24 * time.Hour), To: end, Metric: "count", BucketSeconds: 86400, Query: parse("end_user:* OR session:*")},
		"nothing":           {Signal: "requests", From: month, To: end, Metric: "count", Query: parse("request_id:nope")},
	} {
		pg, err := f.pg.AlertScan(f.ctx, scan)
		if err != nil {
			t.Fatal(name, err)
		}
		ch, err := f.ch.AlertScan(f.ctx, scan)
		if err != nil {
			t.Fatal(name, err)
		}
		if len(pg) != len(ch) {
			t.Fatalf("%s: %d rows and %d", name, len(pg), len(ch))
		}
		for i := range pg {
			a, b := pg[i], ch[i]
			same := a.Bucket == b.Bucket && a.Group == b.Group && a.Rows == b.Rows && (a.Value == nil) == (b.Value == nil)
			if same && a.Value != nil {
				d := *a.Value - *b.Value
				same = d < 1e-6 && d > -1e-6
			}
			if !same {
				t.Fatalf("%s: row %d differs: %+v %+v", name, i, a, b)
			}
		}
		if name == "count" {
			want := 0
			for _, row := range all {
				if !row.At.Before(month) && querylang.Match(scan.Query, usageFacts{row}) {
					want++
				}
			}
			if len(pg) != 1 || pg[0].Value == nil || int(*pg[0].Value) != want || want == 0 {
				t.Fatal("alert scan count", pg, want)
			}
		}
		psamples, err := f.pg.AlertScanSamples(f.ctx, scan, 10)
		if err != nil {
			t.Fatal(name, err)
		}
		csamples, err := f.ch.AlertScanSamples(f.ctx, scan, 10)
		if err != nil || len(psamples) != len(csamples) {
			t.Fatal(name, "samples", len(psamples), len(csamples), err)
		}
	}
}

// logScope resolves a filter's team against the catalogue, as the gateway
// does before it asks the analytics store.
func logScope(ctx context.Context, pg *store.Store, l store.LogFilter) store.TeamScope {
	scope, err := pg.ResolveTeamFilter(ctx, l.Team)
	if err != nil {
		panic(err)
	}
	return scope
}
