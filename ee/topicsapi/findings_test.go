package topicsapi

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/ee/topics"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
)

// Each finding fires on a planted case and not on its control.

func findingKinds(list []finding) string {
	var out []string
	for _, f := range list {
		out = append(out, f.kind+":"+f.group)
	}
	return strings.Join(out, " ")
}

func TestSpanFindingsPlantedAndControl(t *testing.T) {
	set := config.TopicsConfig{Findings: config.TopicsFindings{MinUnits: 8}}.Applied().Findings
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	n := 0
	i64 := func(v int64) *int64 { return &v }
	cost := func(v string) *string { return &v }
	request := func(trace, model string, in, out, cached int64, usd string) store.SpanRow {
		n++
		sp := store.SpanRow{TeamID: "t1", TraceID: trace, SpanID: fmt.Sprintf("%016x", n), Kind: store.SpanKindRequest, Name: "POST /v1/chat/completions", Origin: "app", Model: model, StartedAt: at.Add(time.Duration(n) * time.Second), Status: "ok",
			InputTokens: i64(in), OutputTokens: i64(out), CostUSD: cost(usd), RequestID: fmt.Sprintf("r%d", n)}
		if cached > 0 {
			sp.CacheReadTokens = i64(cached)
		}
		return sp
	}
	tool := func(trace, name, status string) store.SpanRow {
		n++
		attrs, _ := json.Marshal(map[string]string{"tool": name})
		return store.SpanRow{TeamID: "t1", TraceID: trace, SpanID: fmt.Sprintf("%016x", n), Kind: "tool", Name: "mcp.tool " + name, Origin: "app", StartedAt: at.Add(time.Duration(n) * time.Second), Status: status, Attributes: attrs}
	}
	var planted, control []store.SpanRow
	// Uncached prompts: ten large prompts of "big", none cached; the
	// control model "cached" reads its prefix from the cache.
	for i := 0; i < 10; i++ {
		planted = append(planted, request(fmt.Sprintf("a%d", i), "big", 6000, 50, 0, "0.02"))
		control = append(control, request(fmt.Sprintf("b%d", i), "cached", 6000, 50, 5000, "0.02"))
	}
	// Verbose output: "chatty" answers 20 tokens, three times 400.
	for i := 0; i < 12; i++ {
		out := int64(20)
		if i < 3 {
			out = 400
		}
		planted = append(planted, request(fmt.Sprintf("c%d", i), "chatty", 100, out, 0, "0.001"))
		control = append(control, request(fmt.Sprintf("d%d", i), "steady", 100, 20, 0, "0.001"))
	}
	// Tool errors and a retry loop on "lookup"; "search" works and is
	// called once per trace.
	for i := 0; i < 3; i++ {
		tr := fmt.Sprintf("e%d", i)
		planted = append(planted, request(tr, "agent", 200, 20, 0, "0.001"), tool(tr, "lookup", "error"), tool(tr, "lookup", "error"), tool(tr, "lookup", "ok"), request(tr, "agent", 300, 20, 0, "0.001"))
		tc := fmt.Sprintf("f%d", i)
		control = append(control, request(tc, "agent", 200, 20, 0, "0.001"), tool(tc, "search", "ok"), request(tc, "agent", 300, 20, 0, "0.001"))
	}
	// Large tool results: "export" adds 9,000 input tokens to the next
	// call, three times.
	for i := 0; i < 3; i++ {
		tr := fmt.Sprintf("g%d", i)
		planted = append(planted, request(tr, "agent", 500, 20, 0, "0.001"), tool(tr, "export", "ok"), request(tr, "agent", 9500, 20, 0, "0.01"))
	}
	// The gateway's own helper calls are never counted.
	for i := 0; i < 20; i++ {
		sp := request(fmt.Sprintf("h%d", i), "helper-model", 9000, 900, 0, "0.05")
		sp.Origin = "helper"
		planted, control = append(planted, sp), append(control, sp)
	}
	got := findingKinds(spanFindings(set, "t1", planted, map[string]any{}))
	for _, want := range []string{"uncached_prompts:big", "verbose_output:chatty", "tool_errors:lookup", "retry_loop:lookup", "large_tool_results:export"} {
		if !strings.Contains(got, want) {
			t.Fatalf("planted %s did not fire: %s", want, got)
		}
	}
	for _, never := range []string{":helper-model", ":cached", ":steady", ":search"} {
		if strings.Contains(got, never) {
			t.Fatalf("a finding about %s: %s", never, got)
		}
	}
	if none := spanFindings(set, "t1", control, map[string]any{}); len(none) != 0 {
		t.Fatal("the control fired:", findingKinds(none))
	}
	// Findings carry evidence and no content.
	for _, f := range spanFindings(set, "t1", planted, map[string]any{"window_from": "x"}) {
		raw, _ := json.Marshal(f.detail)
		if f.team != "t1" || f.source != "insights" || !strings.Contains(string(raw), `"samples"`) || !strings.Contains(string(raw), `"window_from"`) || f.title == "" {
			t.Fatalf("finding %+v", f)
		}
	}
	// Wasted spend: the failed traces' valued cost, above the floor.
	usd := "0.25"
	if f, ok := wastedSpendFinding(set, "t1", store.TraceStats{Rows: 6, CostUSD: &usd}, map[string]any{}); !ok || f.kind != "wasted_spend" || f.detail["value"] != 0.25 {
		t.Fatal("wasted spend did not fire", f)
	}
	tiny := "0.001"
	if _, ok := wastedSpendFinding(set, "t1", store.TraceStats{Rows: 6, CostUSD: &tiny}, map[string]any{}); ok {
		t.Fatal("wasted spend under the floor fired")
	}
	if _, ok := wastedSpendFinding(set, "t1", store.TraceStats{Rows: 6}, map[string]any{}); ok {
		t.Fatal("wasted spend with no known cost fired")
	}
}

func TestTopicSignalsPlantedAndControl(t *testing.T) {
	set := config.TopicsConfig{Findings: config.TopicsFindings{MinUnits: 20}}.Applied().Findings
	from := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	old := store.Topic{ID: "tp_1", Name: "Refunds", FirstSeenAt: from.AddDate(0, 0, -30)}
	usd := func(v string) *string { return &v }
	kinds := func(facet string, tp store.Topic, c, p store.TopicMetric, cur, prev int64) string {
		var out []string
		for _, s := range topicSignals(set, facet, tp, c, p, cur, prev, from) {
			out = append(out, s.kind)
		}
		return strings.Join(out, ",")
	}
	steady := store.TopicMetric{Units: 100, Traces: 100, CostUSD: usd("1.00"), DurationP95US: 2e6, Errors: 2, EvalPassed: 45, EvalFailed: 5}
	// The control: the same figures in both windows.
	if got := kinds("intent", old, steady, steady, 1000, 1000); got != "" {
		t.Fatal("the control fired:", got)
	}
	for name, c := range map[string]struct {
		facet     string
		topic     store.Topic
		cur, prev store.TopicMetric
		total     [2]int64
		want      string
	}{
		"new topic":      {"intent", store.Topic{ID: "tp_2", Name: "New", FirstSeenAt: from.Add(time.Hour)}, store.TopicMetric{Units: 40, Traces: 40}, store.TopicMetric{}, [2]int64{1000, 1000}, "new_topic"},
		"share spike":    {"intent", old, store.TopicMetric{Units: 300, Traces: 300, CostUSD: usd("1.00"), DurationP95US: 2e6}, store.TopicMetric{Units: 100, Traces: 100, CostUSD: usd("1.00"), DurationP95US: 2e6}, [2]int64{1000, 1000}, "share_spike"},
		"spend spike":    {"intent", old, store.TopicMetric{Units: 100, Traces: 100, CostUSD: usd("5.00"), DurationP95US: 2e6}, steady, [2]int64{1000, 1000}, "spend_spike"},
		"latency spike":  {"intent", old, store.TopicMetric{Units: 100, Traces: 100, CostUSD: usd("1.00"), DurationP95US: 9e6}, steady, [2]int64{1000, 1000}, "latency_spike"},
		"error spike":    {"intent", old, store.TopicMetric{Units: 100, Traces: 100, CostUSD: usd("1.00"), DurationP95US: 2e6, Errors: 30}, steady, [2]int64{1000, 1000}, "error_spike"},
		"issue growing":  {topics.FacetIssues, old, store.TopicMetric{Units: 60, Traces: 60}, store.TopicMetric{Units: 5, Traces: 5}, [2]int64{60, 5}, "issue_growing"},
		"pass rate drop": {"intent", old, store.TopicMetric{Units: 100, Traces: 100, CostUSD: usd("1.00"), DurationP95US: 2e6, Errors: 2, EvalPassed: 25, EvalFailed: 25}, steady, [2]int64{1000, 1000}, "pass_rate_drop"},
		"under min":      {"intent", old, store.TopicMetric{Units: 19, Traces: 19, Errors: 19}, store.TopicMetric{Units: 1, Traces: 1}, [2]int64{19, 1000}, ""},
	} {
		if got := kinds(c.facet, c.topic, c.cur, c.prev, c.total[0], c.total[1]); got != c.want {
			t.Fatalf("%s: %q, want %q", name, got, c.want)
		}
	}
	// Every kind the code raises is described for the API.
	described := map[string]bool{}
	for _, k := range topicFindingKinds {
		described[k["kind"]] = true
	}
	for _, kind := range []string{"new_topic", "share_spike", "spend_spike", "latency_spike", "error_spike", "issue_growing", "negative_sentiment", "pass_rate_drop", "uncached_prompts", "large_tool_results", "verbose_output", "tool_errors", "retry_loop", "wasted_spend"} {
		if !described[kind] {
			t.Fatal("undescribed finding", kind)
		}
	}
}

func TestPlaceTopicUnitServingRule(t *testing.T) {
	intent, _ := topics.BuiltinFacet(topics.FacetIntent)
	sentiment, _ := topics.BuiltinFacet(topics.FacetSentiment)
	published := []store.Topic{
		{ID: "a", Facet: "intent", Kind: store.TopicKindCluster, Centroid: []float32{1, 0}, Radius: 0.1},
		{ID: "b", Facet: "intent", Kind: store.TopicKindCluster, Centroid: []float32{0, 1}, Radius: 0.1},
		{ID: "g", Facet: "intent", Kind: store.TopicKindGroup},
		{ID: "neg", Facet: "sentiment", Kind: store.TopicKindLabel, Label: "Negative"},
	}
	if id, d, runner, ok := placeTopicUnit(intent, published, store.TopicSummary{Embedding: []float32{0.999, 0.04}}); !ok || id != "a" || d > 0.01 || runner < 0.9 {
		t.Fatal("near a centroid", id, d, runner, ok)
	}
	// Outside every radius: an outlier, with no fallback to the nearest.
	if id, _, _, ok := placeTopicUnit(intent, published, store.TopicSummary{Embedding: []float32{0.7071, 0.7071}}); !ok || id != "" {
		t.Fatal("between two topics", id, ok)
	}
	// A facet with no published topic waits for its first fit.
	if _, _, _, ok := placeTopicUnit(intent, nil, store.TopicSummary{Embedding: []float32{1, 0}}); ok {
		t.Fatal("placed against nothing")
	}
	if id, _, _, ok := placeTopicUnit(sentiment, published, store.TopicSummary{Label: "Negative"}); !ok || id != "neg" {
		t.Fatal("a label's topic", id, ok)
	}
	if _, _, _, ok := placeTopicUnit(sentiment, published, store.TopicSummary{Label: "Positive"}); ok {
		t.Fatal("a label with no topic yet was placed")
	}
}

func TestClassifyTopicCall(t *testing.T) {
	body := func(code string) []byte { return []byte(`{"error":{"code":"` + code + `","message":"x"}}`) }
	for name, c := range map[string]struct {
		status      int
		code        string
		pause, unit bool
	}{
		"rate limit":        {429, "rate_limit_exceeded", false, false},
		"provider failure":  {502, "upstream_http_error", false, false},
		"quota":             {429, "quota_exceeded", true, false},
		"credential":        {401, "invalid_api_key", true, false},
		"retired model":     {404, "model_not_found", true, false},
		"refused parameter": {400, "unsupported_parameter", true, false},
		"too long":          {400, "context_length_exceeded", false, true},
		"content filter":    {400, "content_filter", false, true},
		"request too large": {413, "payload_too_large", false, true},
	} {
		got := classifyTopicCall(c.status, gatewaytest.BareHost(gateway.New).(eehooks.TopicsHost).ProblemCode(body(c.code)))
		if got.pause != c.pause || got.unit != c.unit || got.code != c.code {
			t.Fatalf("%s: %+v", name, got)
		}
	}
}
