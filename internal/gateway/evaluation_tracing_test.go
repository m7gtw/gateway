package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// A judge's calls are told from an experiment item's by the judge's mark
// in their context, never by the request ID: a dataset item ID may itself
// contain ".judge.".
func TestRequestOriginJudgeCallMarkedByContext(t *testing.T) {
	item := "eval.run_1.q.judge.ev_abc.1"
	at := func(ctx context.Context) string {
		r := httptest.NewRequest("POST", "/v1/chat/completions", nil).WithContext(context.WithValue(ctx, internalCallerKey{}, &config.Key{ID: "eval:run_1"}))
		r.Header.Set("X-Request-Id", item)
		return requestOrigin(r, &usageState{keyID: "eval:run_1"})
	}
	if got := at(context.Background()); got != "experiment" {
		t.Fatalf("an item whose ID looks like a judge's: %s", got)
	}
	if got := at(evaltypes.WithJudgeCall(context.Background())); got != "evaluation" {
		t.Fatalf("a marked judge call: %s", got)
	}
}

// A judge span's cost and session attributes follow the reader's cost and
// session visibility, like the span's columns.
func TestRedactJudgeSpanAttributes(t *testing.T) {
	attrs := `{"gateway.evaluation.judge.cost_usd":"0.1","gateway.evaluation.judge.cost_state":"known","gateway.evaluation.target.session_id":"s1","gen_ai.evaluation.name":"helpful"}`
	read := func(valuation, session bool) map[string]any {
		sp := store.SpanRow{Kind: store.SpanKindJudge, Attributes: json.RawMessage(attrs)}
		redactSpan(&sp, true, session, true, valuation)
		var out map[string]any
		_ = json.Unmarshal(sp.Attributes, &out)
		return out
	}
	if a := read(false, true); a["gateway.evaluation.judge.cost_usd"] != nil || a["gateway.evaluation.judge.cost_state"] != nil || a["gateway.evaluation.target.session_id"] != "s1" || a["gen_ai.evaluation.name"] != "helpful" {
		t.Fatalf("without cost visibility: %v", a)
	}
	if a := read(true, false); a["gateway.evaluation.target.session_id"] != nil || a["gateway.evaluation.judge.cost_usd"] != "0.1" {
		t.Fatalf("without session visibility: %v", a)
	}
	if a := read(true, true); len(a) != 4 {
		t.Fatalf("with both: %v", a)
	}
}
