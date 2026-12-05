package store

import (
	"testing"
	"time"
)

// TestNewlyServedAppSpans: a stored, counted app model span that a batch's
// request serves (directly or through a stored connector) comes out of the
// summary once, at the ledger's cost; one served before, one served at
// ingest, or another team's request does not.
func TestNewlyServedAppSpans(t *testing.T) {
	now := time.Now()
	in, out := int64(100), int64(20)
	half, ledger := "0.5", "0.001"
	app := func(id string, attrs string) SpanRow {
		return SpanRow{TeamID: "a", TraceID: "t1", SpanID: id, Kind: SpanKindApp, Subkind: "llm", CostState: "known", CostUSD: &half, InputTokens: &in, OutputTokens: &out, Attributes: []byte(attrs), StartedAt: now}
	}
	req := func(id, parent, team string) SpanRow {
		return SpanRow{TeamID: team, TraceID: "t1", SpanID: id, ParentSpanID: parent, Kind: SpanKindRequest, CostState: "known", CostUSD: &ledger, InputTokens: &in, OutputTokens: &out, StartedAt: now}
	}
	conn := SpanRow{TeamID: "a", TraceID: "t1", SpanID: "c2", ParentSpanID: "s2", Kind: SpanKindApp, Subkind: "connector", CostState: "none", StartedAt: now}
	stored := []SpanRow{app("s1", `{"cost_counted":"span"}`), app("s2", `{"cost_counted":"span"}`), conn, app("s3", `{"cost_counted":"ledger"}`), app("s4", `{"cost_counted":"span"}`), req("r4", "s4", "a")}
	batch := []SpanRow{req("r1", "s1", "a"), req("r2", "c2", "a"), req("r3", "s3", "a"), req("r4b", "s4", "a"), req("rx", "s1", "b")}
	served := NewlyServedAppSpans(stored, batch)
	if len(served) != 2 || served[0].App.SpanID != "s1" || served[1].App.SpanID != "s2" {
		t.Fatalf("served %+v", served)
	}
	if pairs := ExternalParentTraces(batch); len(pairs) != 2 {
		t.Fatal("external parents", pairs)
	}
	// The analytics store engine: the app's earlier row and the batch's
	// corrected row fold to the ledger's cost, one call per request.
	earlier := SummarizeTraceDeltas([]SpanRow{app("s1", `{"cost_counted":"span"}`)})
	attempt := SpanRow{TeamID: "a", TraceID: "t1", SpanID: "p1", ParentSpanID: "r1", Kind: SpanKindProviderAttempt, LLMCall: true, StartedAt: now}
	later := SummarizeTraceDeltasServed([]SpanRow{req("r1", "s1", "a"), attempt}, served[:1])
	later[0].WrittenAt = now.Add(time.Second)
	sum, _ := FoldTraceSummary(append(earlier, later...))
	if sum.CostUSD == nil || *sum.CostUSD != "0.001" || sum.LLMCalls != 1 || *sum.InputTokens != 100 {
		t.Fatalf("folded %+v cost %v", sum, sum.CostUSD)
	}
	marked := ServedRows(served, func(string, string) bool { return true })
	if len(marked) != 2 || marked[0].CostState != "none" || marked[0].CostUSD != nil {
		t.Fatal("marked", marked)
	}
}
