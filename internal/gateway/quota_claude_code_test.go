package gateway

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// claudeCodeShape reads the recording of a real Claude Code task through
// the gateway (claude-agent-sdk 0.2.189, claude-haiku-5-5, 2026-11-27):
// two calls, each the request and its stream events, with every text
// replaced by a placeholder. Only the shape is the provider's.
func claudeCodeShape(t *testing.T) (requests map[int]string, streams map[int]string) {
	t.Helper()
	f, err := os.Open("testdata/claude_code_messages_shape.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	requests, streams = map[int]string{}, map[int]string{}
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var line struct {
			Call int             `json:"call"`
			Kind string          `json:"kind"`
			Body json.RawMessage `json:"body"`
		}
		if err := json.Unmarshal(lines.Bytes(), &line); err != nil {
			t.Fatal(err)
		}
		if line.Kind == "request" {
			requests[line.Call] = string(line.Body)
		} else {
			streams[line.Call] += sseEvent("", string(line.Body))
		}
	}
	if len(requests) != 2 || len(streams) != 2 {
		t.Fatalf("recording: %d requests, %d streams", len(requests), len(streams))
	}
	return requests, streams
}

// Claude Code under a budget. Every call of the recording
// is admitted by the Messages budget profile, and its stream is measured
// at the tokens the valuation prices.
func TestClaudeCodeIsAdmittedAndMeasuredUnderABudget(t *testing.T) {
	requests, streams := claudeCodeShape(t)
	cfg := validatorQuotaConfig()
	want := map[int]config.QuotaTokens{
		1: {Input: 2 + 15006, Output: 197, CacheWrite: 15006},
		2: {Input: 2 + 293 + 15006, Output: 3, CacheRead: 15006, CacheWrite: 293},
	}
	for call := 1; call <= 2; call++ {
		output, _, reason := quotaMessagesRequest(cfg, decodeNumbers(t, requests[call]))
		if reason != "" || output != 32000 {
			t.Fatalf("call %d: budget reason %q, output %d", call, reason, output)
		}
		if got := valuationRequestProfile("messages", []byte(requests[call]), false); got != "" {
			t.Fatalf("call %d: valuation reason %q", call, got)
		}
		q := &quotaRequest{profile: "messages", reservation: &store.QuotaReservation{UpstreamModel: "claude-haiku-5-5"}}
		o := newStreamUsageObserver("messages")
		o.quota = &quotaStreamObservation{request: q}
		o.valuation = &valuationAttempt{rate: &store.RateSnapshot{ModelID: "claude-haiku-5-5", Unit: "per_million_text_tokens", InputPerMillion: "0.1", OutputPerMillion: "0.5", CacheReadPerMillion: "0.01", CacheWritePerMillion: "0.125", CacheWrite1hPerMillion: "0.2"}}
		o.write([]byte(streams[call]))
		o.finish("")
		v, w := o.valuation, want[call]
		if !q.responseValid || q.measured == nil || v.reason != "" || v.tokens == nil {
			t.Fatalf("call %d: budget valid=%v, valuation reason %q", call, q.responseValid, v.reason)
		}
		if *q.measured != w || *v.tokens != w {
			t.Errorf("call %d: budget %+v, valuation %+v, want %+v", call, *q.measured, *v.tokens, w)
		}
	}
	// What the profile cannot bound stays refused, one variant at a time.
	for name, edit := range map[string][2]string{
		"a task budget":              {`"output_config":{"effort":"high"}`, `"output_config":{"effort":"high","task_budget":{"type":"tokens","total":20000}}`},
		"an unknown effort":          {`"effort":"high"`, `"effort":"extreme"`},
		"an edit that clears turns":  {`"keep":"all"`, `"keep":{"type":"thinking_turns","value":1}`},
		"an edit of tool results":    {`{"keep":"all","type":"clear_thinking_20251015"}`, `{"type":"clear_tool_uses_20250919"}`},
		"compaction":                 {`{"keep":"all","type":"clear_thinking_20251015"}`, `{"type":"compact_20260112"}`},
		"a call from a server tool":  {`"caller":{"type":"direct"}`, `"caller":{"type":"code_execution_20260120","tool_id":"srvtoolu_1"}`},
		"a deferral that is no flag": {`"defer_loading":true`, `"defer_loading":"later"`},
		"a system turn with media":   {`{"content":"x","role":"system"}`, `{"content":[{"type":"image","source":{"type":"url","url":"https://example.invalid/x.png"}}],"role":"system"}`},
	} {
		changed := strings.Replace(requests[2], edit[0], edit[1], 1)
		if changed == requests[2] {
			t.Fatalf("%s: the case does not change the request", name)
		}
		if _, _, reason := quotaMessagesRequest(cfg, decodeNumbers(t, changed)); reason == "" {
			t.Errorf("%s: admitted", name)
		}
	}
	// A schema the answer must follow is input counted like a tool's.
	// Measured on the real API (2026-11-27): a 133-byte schema added 207
	// input tokens, against the 1,024 and twice its bytes reserved for it.
	// Its property names are not media to the valuation either.
	withFormat := strings.Replace(requests[1], `"output_config":{"effort":"high"}`, `"output_config":{"effort":"high","format":{"type":"json_schema","schema":{"type":"object","properties":{"n":{"type":"integer"},"image":{"type":"string"}}}}}`, 1)
	if got := valuationRequestProfile("messages", []byte(withFormat), false); got != "" {
		t.Errorf("format: valuation reason %q", got)
	}
	if got := valuationRequestProfile("messages", []byte(strings.Replace(withFormat, `"type":"json_schema"`, `"type":"image"`, 1)), false); got == "" {
		t.Error("an unknown format was valued")
	}
	_, plain, _ := quotaMessagesRequest(cfg, decodeNumbers(t, requests[1]))
	_, framed, reason := quotaMessagesRequest(cfg, decodeNumbers(t, withFormat))
	if reason != "" || framed.items != plain.items+1 || framed.schemaBytes <= plain.schemaBytes {
		t.Errorf("format: reason %q, items %d -> %d, schema bytes %d -> %d", reason, plain.items, framed.items, plain.schemaBytes, framed.schemaBytes)
	}
	// Nor is a stream that reports an applied context edit.
	edited := &quotaRequest{profile: "messages", reservation: &store.QuotaReservation{UpstreamModel: "claude-haiku-5-5"}}
	e := newStreamUsageObserver("messages")
	e.quota = &quotaStreamObservation{request: edited}
	e.write([]byte(strings.Replace(streams[1], `"applied_edits":[]`, `"applied_edits":[{"type":"clear_thinking_20251015","cleared_thinking_turns":1,"cleared_input_tokens":40}]`, 1)))
	if e.finish(""); edited.responseValid {
		t.Error("a stream with an applied context edit was measured")
	}
	// A stream whose tool call came from a server tool is not measured.
	q := &quotaRequest{profile: "messages", reservation: &store.QuotaReservation{UpstreamModel: "claude-haiku-5-5"}}
	o := newStreamUsageObserver("messages")
	o.quota = &quotaStreamObservation{request: q}
	o.write([]byte(strings.Replace(streams[1], `"caller":{"type":"direct"}`, `"caller":{"type":"code_execution_20260120"}`, 1)))
	if o.finish(""); q.responseValid {
		t.Error("a server tool's call was measured")
	}
}
