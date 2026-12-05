package gateway

import (
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// A provider guardrail after a mask reads the masked text only, the
// repeated output_item.done included.
func TestNativeResponsesMaskedBeforeProviderGuardrail(t *testing.T) {
	lab := newStreamLab(t)
	c := lab.s.config.Load()
	c.Features["guardrail_stream_responses_mask"] = true
	moderation := c.Guardrails[0]
	c.Guardrails = []config.Guardrail{emailMask, moderation}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	lab.say("Please write to john.doe@example.org about it. ")
	w := lab.send("/v1/responses", `{"model":"public","input":"hi","stream":true,"store":false}`)
	if body := w.Body.String(); w.Code != 200 || strings.Contains(body, "john.doe") || strings.Contains(body, "event: error") {
		t.Fatalf("%d %s", w.Code, body)
	}
	lab.mu.Lock()
	defer lab.mu.Unlock()
	if len(lab.modText) == 0 {
		t.Fatal("the provider guardrail was not called")
	}
	for _, text := range lab.modText {
		if strings.Contains(text, "john.doe") {
			t.Fatalf("the provider guardrail read the unmasked text: %q", text)
		}
	}
}

// With the item event in the fixture, the extraction of output_item.done
// no longer carries the unmasked message text to provider guardrails.
func TestResponsesOutputItemDoneExtractedAsItem(t *testing.T) {
	g := responsesMaskGuard(t, true, emailMask)
	item := `event: response.output_item.done
data: {"type":"response.output_item.done","output_index":0,"item":{"type":"message","content":[{"type":"output_text","text":""}]}}

`
	if segs := g.extract(g.parse([]byte(item))); len(segs) != 0 {
		t.Fatalf("a message item repeating its (empty) deltas was checked again: %+v", segs)
	}
	g = responsesMaskGuard(t, false, emailMask)
	if segs := g.extract(g.parse([]byte(item))); len(segs) != 1 {
		t.Fatalf("flag off keeps the whole-event check: %+v", segs)
	}
}
