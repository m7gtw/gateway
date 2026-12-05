package gateway

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func intPointer(n int) *int { return &n }

// eventRails returns the guardrails of the client's (non-internal) events.
func eventRails(t *testing.T, events []map[string]any) [][]map[string]any {
	t.Helper()
	var out [][]map[string]any
	for _, e := range events {
		if e["internal"] == true {
			continue
		}
		var rails []map[string]any
		list, _ := e["guardrails"].([]any)
		for _, item := range list {
			rails = append(rails, item.(map[string]any))
		}
		out = append(out, rails)
	}
	return out
}

func railOutcome(rails []map[string]any, id, stage string) (string, float64) {
	for _, r := range rails {
		if r["id"] == id && r["stage"] == stage {
			findings, _ := r["findings"].(float64)
			return r["outcome"].(string), findings
		}
	}
	return "", 0
}

// Local monitor guardrails see the request and the answer as their
// monitor_action would, but the provider receives the request as sent, the
// client receives the answer as generated, nothing is blocked, and no client
// header mentions them; the request event, the metric and an Info log line
// record would_block and would_mask without the matched text.
func TestMonitorGuardrailsRecordWithoutChanging(t *testing.T) {
	var mu sync.Mutex
	var sent []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		sent = append(sent, string(body))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"write to bob@example.com"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	var logs bytes.Buffer
	s.log = slog.New(slog.NewTextHandler(&logs, nil))
	events := attachEvents(t, s)
	c := s.config.Load()
	c.Features["guardrails"] = true
	c.Guardrails = []config.Guardrail{
		{ID: "pii", Name: "PII", Mode: "monitor", MonitorAction: "mask", Detectors: []string{"email"}, Stages: []string{"input", "output"}},
		{ID: "secrets", Name: "Secrets", Mode: "monitor", Detectors: []string{"secret_key"}},
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	secret := "sk-abcdefghijklmnopqrstuvwxyz0123"
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"mail ana@example.com key `+secret+`"}]}`)
	if got.Code != 200 || !strings.Contains(got.Body.String(), "bob@example.com") {
		t.Fatalf("answer changed: %d %s", got.Code, got.Body.String())
	}
	if len(sent) != 1 || !strings.Contains(sent[0], "ana@example.com") || !strings.Contains(sent[0], secret) || strings.Contains(sent[0], "REDACTED") {
		t.Fatalf("request changed: %v", sent)
	}
	for name := range got.Header() {
		if strings.HasPrefix(strings.ToLower(name), "x-gateway-guardrails") {
			t.Fatalf("a monitor reached a client header: %s", name)
		}
	}
	rails := eventRails(t, events())
	if len(rails) != 1 {
		t.Fatalf("events %v", rails)
	}
	for _, want := range []struct {
		id, stage, outcome string
		findings           float64
	}{{"pii", "input", "would_mask", 1}, {"secrets", "input", "would_block", 1}, {"pii", "output", "would_mask", 1}} {
		if outcome, findings := railOutcome(rails[0], want.id, want.stage); outcome != want.outcome || findings != want.findings {
			t.Fatalf("%s/%s: %s %v in %v", want.id, want.stage, outcome, findings, rails[0])
		}
	}
	metrics := call(s, "GET", "/metrics", "", "").Body.String()
	for _, want := range []string{`gateway_guardrail_findings_total{guardrail="pii",outcome="would_mask"} 2`, `gateway_guardrail_findings_total{guardrail="secrets",outcome="would_block"} 1`} {
		if !strings.Contains(metrics, want) {
			t.Fatalf("metrics lack %s", want)
		}
	}
	text := logs.String()
	if strings.Count(text, "msg=guardrail_monitor") != 3 || strings.Contains(text, "ana@example.com") || strings.Contains(text, "bob@example.com") || strings.Contains(text, secret) {
		t.Fatalf("logs:\n%s", text)
	}
}

// An enforcing guardrail still enforces next to a monitor, and a monitor
// later in the order than a block that stopped the scan records incomplete.
func TestMonitorNextToEnforcingGuardrails(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	events := attachEvents(t, s)
	c := s.config.Load()
	c.Features["guardrails"] = true
	c.Guardrails = []config.Guardrail{
		{ID: "secrets", Name: "Secrets", Mode: "block", Detectors: []string{"secret_key"}},
		{ID: "pii", Name: "PII", Mode: "monitor", Detectors: []string{"email"}},
	}
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"sk-abcdefghijklmnopqrstuvwxyz0123"},{"role":"user","content":"ana@example.com"}]}`)
	if got.Code != 400 || !strings.Contains(got.Body.String(), "guardrail_blocked") {
		t.Fatalf("block next to a monitor: %d %s", got.Code, got.Body.String())
	}
	rails := eventRails(t, events())
	if outcome, _ := railOutcome(rails[0], "secrets", "input"); outcome != "blocked" {
		t.Fatalf("enforcing outcome %v", rails[0])
	}
	if outcome, _ := railOutcome(rails[0], "pii", "input"); outcome != "incomplete" {
		t.Fatalf("monitor after the block %v", rails[0])
	}
}

// A provider monitor (moderation alias) checks the request and the answer
// like a block guardrail would, never refuses, and does not refuse streams
// or turn a failure into 503.
func TestProviderMonitorGuardrail(t *testing.T) {
	lab := newOutputLab(t)
	events := attachEvents(t, lab.s)
	c := lab.s.config.Load()
	c.Guardrails = []config.Guardrail{{ID: "mod-watch", Name: "Moderation watch", Mode: "monitor", Stages: []string{"input", "output"}, Refusal: "Withheld.", Provider: &config.GuardrailProvider{Type: "moderation", Model: "mod"}}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	lab.answer.Store("an answer with " + flaggedWord)
	got := lab.send("/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"tell me `+flaggedWord+`"}]}`)
	if got.Code != 200 || !strings.Contains(got.Body.String(), flaggedWord) || strings.Contains(got.Body.String(), "content_filter") {
		t.Fatalf("monitor changed the answer: %d %s", got.Code, got.Body.String())
	}
	if lab.moderations.Load() != 2 {
		t.Fatalf("moderation calls %d", lab.moderations.Load())
	}
	// A stream is not refused for a monitor: it is not inspected.
	stream := lab.send("/v1/chat/completions", `{"model":"public","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if stream.Code == 400 && strings.Contains(stream.Body.String(), "guardrail_output_unsupported") {
		t.Fatalf("stream refused for a monitor: %s", stream.Body.String())
	}
	// A failed check is error_allowed even with on_error block.
	lab.answer.Store("MODERATION-DOWN in the answer")
	down := lab.send("/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"MODERATION-DOWN"}]}`)
	if down.Code != 200 || !strings.Contains(down.Body.String(), "MODERATION-DOWN") {
		t.Fatalf("failed monitor refused: %d %s", down.Code, down.Body.String())
	}
	rails := eventRails(t, events())
	if len(rails) != 3 {
		t.Fatalf("events %v", rails)
	}
	for _, want := range []struct {
		event          int
		stage, outcome string
		findings       float64
	}{{0, "input", "would_block", 1}, {0, "output", "would_block", 1}, {2, "input", "error_allowed", 0}, {2, "output", "error_allowed", 0}} {
		if outcome, findings := railOutcome(rails[want.event], "mod-watch", want.stage); outcome != want.outcome || findings != want.findings {
			t.Fatalf("event %d %s: %s %v in %v", want.event, want.stage, outcome, findings, rails[want.event])
		}
	}
}

// sample_percent: 0 never evaluates (no provider call, no event entry),
// 100 always does, and in between each stage of each request takes one
// draw; the draw is crypto/rand in production and injected here.
func TestMonitorGuardrailSampling(t *testing.T) {
	lab := newOutputLab(t)
	events := attachEvents(t, lab.s)
	c := lab.s.config.Load()
	c.Guardrails = []config.Guardrail{{ID: "mod-watch", Name: "Moderation watch", Mode: "monitor", SamplePercent: intPointer(0), Stages: []string{"input", "output"}, Provider: &config.GuardrailProvider{Type: "moderation", Model: "mod"}}}
	lab.send("/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if lab.moderations.Load() != 0 {
		t.Fatalf("sample 0 called moderation %d times", lab.moderations.Load())
	}
	var draws []int
	answers := []bool{true, false, false, true}
	lab.s.monitorSample = func(percent int) bool {
		draws = append(draws, percent)
		answer := answers[0]
		answers = answers[1:]
		return answer
	}
	c.Guardrails[0].SamplePercent = intPointer(25)
	lab.send("/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	lab.send("/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if len(draws) != 4 || draws[0] != 25 || lab.moderations.Load() != 2 {
		t.Fatalf("draws %v, moderation calls %d", draws, lab.moderations.Load())
	}
	rails := eventRails(t, events())
	if len(rails) != 3 || len(rails[0]) != 0 {
		t.Fatalf("events %v", rails)
	}
	if outcome, _ := railOutcome(rails[1], "mod-watch", "input"); outcome != "passed" || len(rails[1]) != 1 {
		t.Fatalf("first sampled request %v", rails[1])
	}
	if outcome, _ := railOutcome(rails[2], "mod-watch", "output"); outcome != "passed" || len(rails[2]) != 1 {
		t.Fatalf("second sampled request %v", rails[2])
	}
	lab.s.monitorSample = nil
	for _, g := range []config.Guardrail{{Mode: "block", SamplePercent: nil}, {Mode: "monitor"}, {Mode: "monitor", SamplePercent: intPointer(100)}} {
		if !lab.s.guardrailSampled(g) {
			t.Fatalf("%+v not sampled", g)
		}
	}
	if lab.s.guardrailSampled(config.Guardrail{Mode: "monitor", SamplePercent: intPointer(0)}) {
		t.Fatal("sample 0 drew a request")
	}
}

// A monitor alone never refuses an answer it cannot inspect: an
// unparseable answer goes out as the provider sent it.
func TestOutputMonitorPassesUninspectableAnswer(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`not json at all`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	events := attachEvents(t, s)
	c := s.config.Load()
	c.Features["guardrails"] = true
	c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "monitor", Detectors: []string{"email"}, Stages: []string{"output"}}}
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if got.Code != 200 || got.Body.String() != "not json at all" {
		t.Fatalf("%d %q", got.Code, got.Body.String())
	}
	if outcome, _ := railOutcome(eventRails(t, events())[0], "pii", "output"); outcome != "error_allowed" {
		t.Fatal("uninspectable answer outcome", outcome)
	}
}

// Review follow-up: a monitor alone does not turn on the repeated-member
// refusal that enforcing input guardrails need, and output monitors take the
// ordinary relay path (an answer above the inspection limit is relayed whole
// and the monitor records error_allowed).
func TestMonitorKeepsRequestAndRelayPaths(t *testing.T) {
	big := strings.Repeat("a", guardedAnswerLimit+1024)
	var calls int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"` + big + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	events := attachEvents(t, s)
	c := s.config.Load()
	c.Features["guardrails"] = true
	c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "monitor", Detectors: []string{"email"}, Stages: []string{"input", "output"}}}
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if got.Code != 200 || calls != 1 || !strings.Contains(got.Body.String(), big) {
		t.Fatalf("monitor changed the request or the answer: %d, %d calls, %d bytes", got.Code, calls, got.Body.Len())
	}
	if outcome, _ := railOutcome(eventRails(t, events())[0], "pii", "output"); outcome != "error_allowed" {
		t.Fatal("oversized answer outcome", outcome)
	}
}
