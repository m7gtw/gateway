package gateway

import (
	"bytes"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Regressions: text outside maskable deltas, a mask next to a
// straddling finding, logprobs, content parts, unknown and done events,
// truncated events, terminal events and stored Responses streams.
func TestStreamGuardClosesUninspectedPaths(t *testing.T) {
	ended := func(out string) bool { return strings.Contains(out, "blocked by guardrail") }
	// A mask, then a value that straddles the next window: the held-back
	// tail keeps its first part.
	secretMask := config.Guardrail{ID: "secret-mask", Name: "Secret mask", Mode: "mask", Patterns: []config.GuardrailPattern{{Name: "secret", Regex: `SECRET-ALPHA-OMEGA`}}, Stages: []string{"output"}}
	g := guardFor(t, "chat", []config.Guardrail{emailMask, secretMask}, config.GuardrailStreaming{WindowBytes: 64, Boundary: "bytes"})
	out := string(run(t, g, chatStream("Contact bob@example.com about it, padding text here ok", " key SECRET-ALPHA", "-OMEGA. bye"), 1))
	if text := streamedText(out); strings.Contains(text, "SECRET") || strings.Contains(text, "bob@") || !strings.Contains(text, "[REDACTED:secret]") {
		t.Fatalf("mask then straddling value: %q", text)
	}
	for name, data := range map[string]string{
		"non-JSON data":   "data: plain bob@example.com text\n\n" + "data: [DONE]\n\n",
		"content parts":   "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":[{\"type\":\"text\",\"text\":\"mail bob@example.com.\"}]}}]}\n\n",
		"logprobs":        "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"mail bob@example.com.\"},\"logprobs\":{\"content\":[{\"token\":\"bob@example.com\"}]}}]}\n\n",
		"legacy text":     "data: {\"choices\":[{\"index\":0,\"text\":\"mail bob@example.com.\"}]}\n\n",
		"messages start":  "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"mail bob@example.com.\"}}\n\n",
		"responses parts": "event: response.content_part.done\ndata: {\"type\":\"response.content_part.done\",\"output_index\":0,\"content_index\":0,\"part\":{\"type\":\"output_text\",\"text\":\"mail bob@example.com.\"}}\n\n",
	} {
		dialect := "chat"
		if strings.HasPrefix(name, "messages") {
			dialect = "messages"
		} else if strings.HasPrefix(name, "responses") {
			dialect = "responses"
		}
		g := guardFor(t, dialect, []config.Guardrail{emailMask}, config.GuardrailStreaming{})
		if out := string(run(t, g, []byte(data), 3)); strings.Contains(out, "bob@") || !ended(out) {
			t.Fatalf("%s: %q", name, out)
		}
	}
	// A provider that stops inside an event: the unfinished event is
	// dropped.
	g = guardFor(t, "chat", []config.Guardrail{emailMask}, config.GuardrailStreaming{})
	if out := string(run(t, g, []byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"write to bob@example.com now"), 2)); out != "" {
		t.Fatalf("truncated event released: %q", out)
	}
	// Events that carry text the deltas did not are checked by providers.
	g = guardFor(t, "responses", []config.Guardrail{streamSecretRail}, config.GuardrailStreaming{})
	for _, event := range []string{
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","arguments":"{\"k\":\"SECRET\"}"}}`,
		`{"type":"response.function_call_arguments.done","arguments":"SECRET"}`,
		`{"type":"response.future_event","payload":"SECRET"}`,
	} {
		if segs := g.extract(heldEvent{data: []byte(event)}); len(segs) == 0 || !strings.Contains(segs[0].text, "SECRET") {
			t.Fatalf("not checked: %s", event)
		}
	}
	// A terminal event releases the answer without waiting for EOF.
	g = guardFor(t, "chat", []config.Guardrail{emailMask}, config.GuardrailStreaming{})
	data := chatStream("short answer")
	if out := g.feed(data); !bytes.Equal(out, data) {
		t.Fatalf("held past [DONE]: %q", out)
	}
}

// A streamed Responses answer the provider stores is refused while an
// enforcing output guardrail covers it: its ID would read the original back.
func TestStreamGuardRefusesStoredResponsesStreams(t *testing.T) {
	lab := newStreamLab(t)
	for _, body := range []string{`{"model":"public","input":"hi","stream":true}`, `{"model":"public","input":"hi","stream":true,"store":true}`} {
		if w := lab.send("/v1/responses", body); w.Code != 400 || !strings.Contains(w.Body.String(), "store false") {
			t.Fatalf("stored stream: %d %s", w.Code, w.Body.String())
		}
	}
}
