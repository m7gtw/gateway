package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// responsesMaskGuard is guardFor with guardrail_stream_responses_mask.
func responsesMaskGuard(t *testing.T, on bool, rails ...config.Guardrail) *streamGuard {
	t.Helper()
	s := fixture(t, "http://127.0.0.1:1/v1")
	c := s.config.Load()
	c.Features["guardrails"], c.Features["guardrail_streaming"], c.Features["stream_usage"] = true, true, true
	c.Features["guardrail_stream_responses_mask"] = on
	c.Guardrails = rails
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	g := s.newStreamGuard(httptest.NewRequest("POST", "/v1/responses", nil), "public", "responses")
	if g == nil {
		t.Fatal("no guard")
	}
	return g
}

type maskedSSEEvent struct {
	name string
	doc  map[string]any
}

// parseSSE splits a stream into its events, failing on anything that is
// not a well-formed event with JSON data.
func parseMaskedSSE(t *testing.T, stream string) []maskedSSEEvent {
	t.Helper()
	if !strings.HasSuffix(stream, "\n\n") {
		t.Fatalf("stream does not end at an event boundary: %q", stream[max(0, len(stream)-60):])
	}
	var out []maskedSSEEvent
	for _, raw := range strings.Split(strings.TrimSuffix(stream, "\n\n"), "\n\n") {
		var ev maskedSSEEvent
		for _, line := range strings.Split(raw, "\n") {
			switch {
			case strings.HasPrefix(line, "event: "):
				ev.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev.doc); err != nil {
					t.Fatalf("event data is not JSON: %q", line)
				}
			default:
				t.Fatalf("unexpected line %q", line)
			}
		}
		if ev.doc == nil || ev.doc["type"] != ev.name {
			t.Fatalf("event name and type differ: %q", raw)
		}
		out = append(out, ev)
	}
	return out
}

// The masked stream keeps the provider's events, in order, with every
// sequence_number, and every place that repeats the text carries exactly
// the masked text the deltas released, whatever the read boundaries.
func TestStreamGuardMasksNativeResponsesEventByEvent(t *testing.T) {
	fixture, err := os.ReadFile("testdata/guardrail-stream/responses-pii.sse")
	if err != nil {
		t.Fatal(err)
	}
	original := parseMaskedSSE(t, string(fixture))
	want := "Write to [REDACTED:email] or call. Thanks, the team at [REDACTED:email]."
	holdback := 32
	for _, step := range []int{1, 7, 64, len(fixture)} {
		for _, settings := range []config.GuardrailStreaming{{}, {WindowBytes: 64, HoldbackBytes: &holdback}} {
			g := responsesMaskGuard(t, true, emailMask)
			g.settings = settings
			out := string(run(t, g, fixture, step))
			if g.stopped || strings.Contains(out, "@example") || strings.Contains(out, "event: error") {
				t.Fatalf("step %d: stream not masked in place: %q", step, out)
			}
			events := parseMaskedSSE(t, out)
			if len(events) != len(original) {
				t.Fatalf("step %d: %d events, want %d", step, len(events), len(original))
			}
			var deltas strings.Builder
			for i, ev := range events {
				if ev.name != original[i].name || ev.doc["sequence_number"] != original[i].doc["sequence_number"] {
					t.Fatalf("step %d: event %d is %s/%v, want %s/%v", step, i, ev.name, ev.doc["sequence_number"], original[i].name, original[i].doc["sequence_number"])
				}
				switch ev.name {
				case "response.output_text.delta":
					deltas.WriteString(ev.doc["delta"].(string))
					if ev.doc["obfuscation"] != "xyz" || ev.doc["item_id"] != "msg_1" {
						t.Fatalf("delta lost a field: %v", ev.doc)
					}
				case "response.output_text.done":
					if ev.doc["text"] != want {
						t.Fatalf("done text %q", ev.doc["text"])
					}
				case "response.content_part.done":
					if ev.doc["part"].(map[string]any)["text"] != want {
						t.Fatalf("part text %v", ev.doc["part"])
					}
				case "response.completed":
					output := ev.doc["response"].(map[string]any)["output"].([]any)
					if output[0].(map[string]any)["encrypted_content"] != "gAAAAopaqueCIPHERTEXTzzz" {
						t.Fatalf("reasoning item changed: %v", output[0])
					}
					text := output[1].(map[string]any)["content"].([]any)[0].(map[string]any)["text"]
					if text != want {
						t.Fatalf("completed text %v", text)
					}
					if ev.doc["response"].(map[string]any)["usage"] == nil {
						t.Fatal("usage lost")
					}
				}
			}
			if deltas.String() != want {
				t.Fatalf("step %d: deltas say %q", step, deltas.String())
			}
			for _, name := range []string{"response.output_item.done"} {
				n := 0
				for _, ev := range events {
					if ev.name == name {
						n++
						if item := ev.doc["item"].(map[string]any); item["type"] == "message" && item["content"].([]any)[0].(map[string]any)["text"] != want {
							t.Fatalf("item text %v", item)
						}
					}
				}
				if n != 2 {
					t.Fatalf("%s count %d", name, n)
				}
			}
		}
	}
}

// With the flag off a mask finding still ends the stream (the earlier
// behavior), and with it on a blocking finding, a done event that differs
// from its deltas and logprob-carrying deltas still end it.
func TestStreamGuardResponsesMaskBoundaries(t *testing.T) {
	fixture, err := os.ReadFile("testdata/guardrail-stream/responses-pii.sse")
	if err != nil {
		t.Fatal(err)
	}
	blocked := "event: error\ndata: {\"code\":\"guardrail_blocked_output\",\"message\":\"The answer was blocked by guardrail pii-out\",\"param\":null,\"type\":\"error\"}\n\n"
	g := responsesMaskGuard(t, false, emailMask)
	if out := string(run(t, g, fixture, 9)); strings.Contains(out, "@example") || !strings.HasSuffix(out, blocked) {
		t.Fatalf("flag off: %q", out)
	}
	secret := strings.ReplaceAll(string(fixture), "call. ", "SECRET-ALPHA-OMEGA")
	g = responsesMaskGuard(t, true, emailMask, streamSecretRail)
	if out := string(run(t, g, []byte(secret), 9)); strings.Contains(out, "SECRET") || strings.Contains(out, "@example") || !strings.Contains(out, "guardrail secret-out") {
		t.Fatalf("block: %q", out)
	}
	// The done text differs from the deltas: it is scanned on its own and
	// its finding cannot be rewritten.
	forged := strings.Replace(string(fixture), `"text":"Write to john.doe@example.org or call. Thanks, the team at ops@example.com.","logprobs":[]}`, `"text":"other bob@example.net","logprobs":[]}`, 1)
	if forged == string(fixture) {
		t.Fatal("fixture changed")
	}
	g = responsesMaskGuard(t, true, emailMask)
	if out := string(run(t, g, []byte(forged), 9)); strings.Contains(out, "@example") || !strings.HasSuffix(out, blocked) {
		t.Fatalf("forged done: %q", out)
	}
	logprobs := strings.ReplaceAll(string(fixture), `"logprobs":[],"obfuscation"`, `"logprobs":[{"token":"x","logprob":-0.1}],"obfuscation"`)
	g = responsesMaskGuard(t, true, emailMask)
	if out := string(run(t, g, []byte(logprobs), 9)); strings.Contains(out, "@example") || !strings.HasSuffix(out, blocked) {
		t.Fatalf("logprobs: %q", out)
	}
	// A clean stream is byte-identical with the flag on.
	clean := strings.NewReplacer("@", " at ").Replace(string(fixture))
	g = responsesMaskGuard(t, true, emailMask)
	if out := string(run(t, g, []byte(clean), 5)); out != clean {
		t.Fatalf("clean stream changed")
	}
}

func TestGuardrailStreamResponsesMaskRequiresStreaming(t *testing.T) {
	s := fixture(t, "http://127.0.0.1:1/v1")
	c := s.config.Load()
	c.Features["guardrail_stream_responses_mask"] = true
	c.Features["guardrail_streaming"] = false
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "guardrail_stream_responses_mask requires guardrail_streaming") {
		t.Fatalf("got %v", err)
	}
}
