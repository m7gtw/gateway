package gateway

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"github.com/m7gtw/gateway/internal/usagerepo"
)

// Without a database: pricing coverage statuses, tool counts in
// every dialect, and the folding of the tool calls view.

func TestPricingCoverageStatuses(t *testing.T) {
	s := func(v string) *string { return &v }
	for _, c := range []struct {
		name string
		v    usagerepo.UsageValuation
		want string
	}{
		{"known", usagerepo.UsageValuation{State: "known", AmountUSD: s("0.3"), InputAmountUSD: s("0.1"), OutputAmountUSD: s("0.2")}, "complete"},
		{"valid zero", usagerepo.UsageValuation{State: "known", Reason: "cache_hit", AmountUSD: s("0"), InputAmountUSD: s("0"), OutputAmountUSD: s("0")}, "complete"},
		{"discounted", usagerepo.UsageValuation{State: "known", AmountUSD: s("0.27"), BaseAmountUSD: s("0.3"), InputAmountUSD: s("0.1"), OutputAmountUSD: s("0.2")}, "complete"},
		{"total alone", usagerepo.UsageValuation{State: "known", AmountUSD: s("1")}, "complete"},
		{"parts not adding up", usagerepo.UsageValuation{State: "known", AmountUSD: s("0.5"), InputAmountUSD: s("0.1"), OutputAmountUSD: s("0.2")}, "inconsistent"},
		{"negative", usagerepo.UsageValuation{State: "known", AmountUSD: s("-1")}, "inconsistent"},
		{"no amount", usagerepo.UsageValuation{State: "known"}, "inconsistent"},
		{"partial", usagerepo.UsageValuation{State: "partial", Reason: "partial_counters"}, "partial"},
		{"usage missing", usagerepo.UsageValuation{State: "unknown", Reason: "usage_unreported"}, "partial"},
		{"cache price missing", usagerepo.UsageValuation{State: "unknown", Reason: "cache_price_unavailable"}, "partial"},
		{"invalid counters", usagerepo.UsageValuation{State: "unknown", Reason: "invalid_counters"}, "inconsistent"},
		{"no rate", usagerepo.UsageValuation{State: "unknown", Reason: "rate_unavailable"}, "unavailable"},
	} {
		if got := usagerepo.PricingCoverage(c.v); got != c.want {
			t.Errorf("%s = %s, want %s", c.name, got, c.want)
		}
	}
	// The valuation the ledger records, classified: a negative counter is
	// estimated when counters can be recovered, partial without any usage
	// evidence, and complete when the reported counters are valid.
	rate := &store.RateSnapshot{Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "2"}
	in, out, negative := int64(10), int64(5), int64(-1)
	if got := usagerepo.PricingCoverage(sendValuationOf(200, streamCounts{input: &in, output: &out}, nil, nil, rate, "", nil)); got != "complete" {
		t.Fatal("known", got)
	}
	if got := usagerepo.PricingCoverage(sendValuationOf(200, streamCounts{input: &negative, output: &out}, nil, nil, rate, "", nil)); got != "estimated" {
		t.Fatal("negative", got)
	}
	if got := usagerepo.PricingCoverage(sendValuationOf(200, streamCounts{input: &in}, nil, nil, rate, "", nil)); got != "estimated" {
		t.Fatal("one counter", got)
	}
	if got := usagerepo.PricingCoverage(sendValuationOf(200, streamCounts{}, nil, nil, rate, "", nil)); got != "partial" {
		t.Fatal("no usage", got)
	}
	if got := usagerepo.PricingCoverage(sendValuationOf(200, streamCounts{input: &in, output: &out}, nil, nil, nil, "", nil)); got != "unavailable" {
		t.Fatal("no rate", got)
	}
	if got := pricingCoverageOf(nil, 200); got != "unavailable" {
		t.Fatal("no usage state", got)
	}
	// The series takes the four statuses only.
	m := telemetry.NewMetrics()
	m.PricingCoverage("p", "m", "complete")
	m.PricingCoverage("p", "m", "invented")
	var b strings.Builder
	m.Write(&b)
	if !strings.Contains(b.String(), `gateway_pricing_coverage_total{provider="p",model="m",status="complete"} 1`) || strings.Contains(b.String(), "invented") {
		t.Fatal(b.String())
	}
}

func TestToolsOfferedByDialect(t *testing.T) {
	body := func(raw string) map[string]json.RawMessage {
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	for _, c := range []struct {
		dialect, body string
		want          int
		ok            bool
	}{
		{"chat", `{"tools":[{"type":"function","function":{"name":"a"}},{"type":"function","function":{"name":"b"}}]}`, 2, true},
		{"chat", `{"messages":[]}`, 0, true},
		{"chat", `{"tools":null}`, 0, true},
		{"messages", `{"tools":[{"name":"a"}]}`, 1, true},
		{"responses", `{"tools":[{"type":"function","name":"a"},{"type":"web_search"}]}`, 2, true},
		{"generate_content", `{"tools":[{"functionDeclarations":[{"name":"a"},{"name":"b"}]},{"googleSearch":{}}]}`, 2, true},
		{"chat", `{"tools":"x"}`, 0, false},
		{"embeddings", `{"tools":[{}]}`, 0, false},
	} {
		n, ok := toolsOffered(c.dialect, body(c.body))
		if n != c.want || ok != c.ok {
			t.Errorf("%s %s = %d %v", c.dialect, c.body, n, ok)
		}
	}
}

func TestAnswerToolCallsByDialect(t *testing.T) {
	for _, c := range []struct {
		body string
		want int
		ok   bool
	}{
		{`{"choices":[{"message":{"role":"assistant","content":"hi"}}]}`, 0, true},
		{`{"choices":[{"message":{"tool_calls":[{"id":"a"},{"id":"b"}]}}]}`, 2, true},
		{`{"choices":[{"message":{"function_call":{"name":"a"}}}]}`, 1, true},
		{`{"content":[{"type":"text","text":"x"},{"type":"tool_use","id":"t"}]}`, 1, true},
		{`{"output":[{"type":"message"},{"type":"function_call"},{"type":"custom_tool_call"}]}`, 2, true},
		{`{"candidates":[{"content":{"parts":[{"text":"x"},{"functionCall":{"name":"a"}}]}}]}`, 1, true},
		{`{"error":{"message":"x"}}`, 0, false},
		{`not json`, 0, false},
	} {
		n, ok := countAnswerToolCalls([]byte(c.body))
		if n != c.want || ok != c.ok {
			t.Errorf("%s = %d %v", c.body, n, ok)
		}
	}
	// Streams, event by event.
	events := map[string][]string{
		"chat":             {`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"x"}}]}}]}`, `{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{}"}}]}}]}`, `{"choices":[{"delta":{"tool_calls":[{"index":1,"id":"b"}]}}]}`},
		"messages":         {`{"type":"message_start"}`, `{"type":"content_block_start","content_block":{"type":"text"}}`, `{"type":"content_block_start","content_block":{"type":"tool_use","id":"t"}}`},
		"responses":        {`{"type":"response.output_item.added","item":{"type":"message"}}`, `{"type":"response.output_item.added","item":{"type":"function_call"}}`},
		"generate_content": {`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"a"}},{"functionCall":{"name":"b"}}]}}]}`},
	}
	want := map[string]int{"chat": 2, "messages": 1, "responses": 1, "generate_content": 2}
	for profile, list := range events {
		c := toolCallCounter{on: true}
		for _, raw := range list {
			var env map[string]json.RawMessage
			_ = json.Unmarshal([]byte(raw), &env)
			var kind string
			_ = json.Unmarshal(env["type"], &kind)
			c.observe(profile, kind, env)
		}
		if !c.seen || c.calls != want[profile] {
			t.Errorf("%s stream = %d (seen %v)", profile, c.calls, c.seen)
		}
	}
	off := toolCallCounter{}
	off.observe("chat", "", map[string]json.RawMessage{"choices": json.RawMessage(`[{"delta":{"tool_calls":[{"id":"a"}]}}]`)})
	if off.seen || off.calls != 0 {
		t.Fatal("counted with the flag off")
	}
}

func TestFoldToolCells(t *testing.T) {
	at := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	cells := []store.ToolCell{}
	for i := 0; i < 10; i++ {
		cells = append(cells, store.ToolCell{At: at, Server: "s", Name: fmt.Sprintf("execute_tool t%02d", i), Calls: int64(20 - i), Errors: 1, Timed: int64(20 - i), DurationUS: int64(20-i) * 1000})
	}
	cells = append(cells, store.ToolCell{At: at.Add(time.Minute), Server: "s", Name: "execute_tool t09", Calls: 1, Timed: 1, DurationUS: 4000})
	rows, series, totals := foldToolCells(cells, cells)
	if len(rows) != 10 || rows[0].Tool != "t00" || rows[0].Calls != 20 || *rows[0].AvgLatencyMS != 1 {
		t.Fatalf("rows = %+v", rows[:1])
	}
	if last := rows[9]; last.Tool != "t09" || last.Calls != 12 || last.Errors != 1 || *last.AvgLatencyMS != 1.3 {
		t.Fatalf("t09 = %+v", last)
	}
	if len(series) != toolSeriesTop+1 || !series[toolSeriesTop].Folded || series[toolSeriesTop].Key != toolOtherKey {
		t.Fatalf("series = %+v", series)
	}
	// The folded series sums t08 and t09 per step.
	other := series[toolSeriesTop].Points
	if len(other) != 2 || other[0].Calls != 12+11 || other[0].Errors != 2 || other[1].Calls != 1 {
		t.Fatalf("other = %+v", other)
	}
	if totals.Calls != 156 || totals.Errors != 10 || totals.Tools != 10 {
		t.Fatalf("totals = %+v", totals)
	}
	empty, s, tt := foldToolCells(nil, nil)
	if len(empty) != 0 || len(s) != 0 || tt.SuccessRate != nil || tt.AvgLatencyMS != nil {
		t.Fatal("empty", tt)
	}
}

// sendValuationOf is the valuation of one send's counters, without the
// request's earlier sends.
func sendValuationOf(status int, n streamCounts, media *string, images *store.ImageTokens, rate *store.RateSnapshot, reason string, tokens *config.QuotaTokens) store.UsageValuation {
	return evaluateUsage(countsEvent(status, n, media, images, tokens), rate, reason)
}
