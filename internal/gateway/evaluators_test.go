package gateway

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Sampling is a keyed hash of the target per evaluator version: every
// replica decides the same for a target, and about the asked share of the
// targets is taken.
func TestEvaluatorSamplingIsDeterministicAndProportional(t *testing.T) {
	for _, rate := range []float64{0.25, 0.5} {
		taken := 0
		for i := 0; i < 1000; i++ {
			target := fmt.Sprintf("%016x", i*7919)
			a, b := evaltypes.Sampled(target, "evaluator:ev_1:3", rate), evaltypes.Sampled(target, "evaluator:ev_1:3", rate)
			if a != b {
				t.Fatal("two decisions for one target")
			}
			if a {
				taken++
			}
		}
		if want := 1000 * rate; float64(taken) < want*0.9 || float64(taken) > want*1.1 {
			t.Fatalf("rate %v took %d of 1000", rate, taken)
		}
	}
	// Another version samples other targets.
	same := 0
	for i := 0; i < 1000; i++ {
		target := fmt.Sprintf("%016x", i*7919)
		if evaltypes.Sampled(target, "evaluator:ev_1:3", 0.5) == evaltypes.Sampled(target, "evaluator:ev_1:4", 0.5) {
			same++
		}
	}
	if same > 600 {
		t.Fatalf("two versions took the same targets %d times of 1000", same)
	}
}

func TestEvaluatorSpecText(t *testing.T) {
	s := &Server{}
	on, temp, tokens, ceiling, idle := false, 0.0, 256, "2.00", 120
	e := store.EvalEvaluator{Name: "answered", JudgeModel: "chat-judge", Prompt: "Did it answer?\n{{input}}\n{{output}}", Output: json.RawMessage(`{"data_type":"categorical","categories":["answered","partially_answered","refused"],"pass":{"labels":["answered","partially_answered"]}}`),
		Messages: json.RawMessage(`[{"role":"system","content":"You are strict."}]`), Variables: json.RawMessage(`{"q":{"from":"input","path":"$[0].content"}}`)}
	e.Type, e.Scope, e.Filter, e.SampleRate, e.RunsOn, e.Tracing, e.Temperature, e.MaxTokens, e.MaxDailyCostUSD, e.TraceIdleSeconds = store.EvaluatorTypeLLM, "trace", "origin:app model:chat-default -cache:hit", 0.25, "live", &on, &temp, &tokens, &ceiling, &idle
	want := `Name: answered
Type: llm_judge
Judge route: chat-judge (gateway alias)
Temperature: 0
Max tokens: 256
Scope: trace
Runs on: live
Sampling: 25%
Filter: origin:app model:chat-default -cache:hit
Trace idle: 120s
Tracing: disabled
Output: categorical [answered, partially_answered, refused]
Pass criteria: answered, partially_answered
Model reasoning: not read
Images: not sent
Daily cost ceiling: US$2.00
Variable q: input $[0].content
## System prompt
You are strict.
## User prompt
Did it answer?
{{input}}
{{output}}
`
	if got := s.evaluatorSpecText(&config.Config{}, e); got != want {
		t.Fatalf("spec text:\n%s", got)
	}
	rule := store.EvalEvaluator{Name: "has-thanks", Rule: json.RawMessage(`{"type":"contains","value":"thanks"}`), Output: json.RawMessage(`{"data_type":"boolean","pass":{"op":"eq","value":1}}`)}
	rule.Type = store.EvaluatorTypeRule
	if got := s.evaluatorSpecText(&config.Config{}, rule); !strings.Contains(got, "Type: rule\nScope: span\n") || !strings.Contains(got, "Rule type: contains\nRule value: thanks\n") || strings.Contains(got, "Judge route") || strings.Contains(got, "## User prompt") {
		t.Fatalf("rule spec text:\n%s", got)
	}
	// The spec of a version carries the definition and never the state.
	e.Status, e.PausedReason, e.ID, e.TeamID, e.Version = "active", "x", "ev_1", "team", 7
	var spec map[string]any
	_ = json.Unmarshal(e.Spec(), &spec)
	for _, k := range []string{"status", "paused_reason", "id", "team_id", "version", "published_version", "managed_by"} {
		if _, has := spec[k]; has {
			t.Fatalf("the spec carries %s: %v", k, spec)
		}
	}
	if spec["scope"] != "trace" || spec["tracing"] != false || spec["max_daily_cost_usd"] != "2.00" {
		t.Fatalf("spec: %v", spec)
	}
}

func TestEvaluationConfigDefaultsAndBounds(t *testing.T) {
	var c config.EvaluationConfig
	if c.TraceIdleWindow() != 3*time.Minute || c.SessionIdleWindow() != 30*time.Minute || c.SpanDelayWindow() != 5*time.Second || c.Concurrency() != 4 || c.TestTargets() != 10 || c.VariableBytes() != 65536 || c.JobRetention() != 30*24*time.Hour || c.Validate() != nil {
		t.Fatalf("defaults: %+v", c)
	}
	for _, bad := range []config.EvaluationConfig{{TraceIdle: "1s"}, {SessionIdle: "25h"}, {SpanDelay: "6m"}, {TraceIdle: "soon"}, {WorkerConcurrency: 65}, {TestMaxTargets: 51}, {MaxVariableBytes: 100}, {JobRetentionDays: 366}} {
		if bad.Validate() == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if (config.EvaluationConfig{SpanDelay: "0s", TraceIdle: "5s", SessionIdle: "24h", WorkerConcurrency: 64}).Validate() != nil {
		t.Error("the bounds themselves are refused")
	}
}

// heldSpans keeps the rows of the traces the store held, so the live
// evaluators and the transcript counters never take a span the per-trace
// bound left out.
func TestHeldSpansLeaveOutDroppedTraces(t *testing.T) {
	rows := []store.SpanRow{{TeamID: "a", TraceID: "t1", SpanID: "s1"}, {TeamID: "a", TraceID: "t2", SpanID: "s2"}, {TeamID: "b", TraceID: "t1", SpanID: "s3"}}
	if got := heldSpans(rows, store.SpanWriteResult{}); len(got) != 3 {
		t.Fatalf("nothing dropped: %d rows", len(got))
	}
	got := heldSpans(rows, store.SpanWriteResult{DroppedTraces: map[[2]string]bool{{"a", "t1"}: true}})
	if len(got) != 2 || got[0].SpanID != "s2" || got[1].SpanID != "s3" {
		t.Fatalf("held %+v", got)
	}
}
