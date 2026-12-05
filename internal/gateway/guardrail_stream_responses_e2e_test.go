package gateway

import (
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Through the native /v1/responses route: the provider's email reaches the
// client masked in the deltas, the done event and the terminal response.
func TestNativeResponsesStreamMaskedEndToEnd(t *testing.T) {
	lab := newStreamLab(t)
	c := lab.s.config.Load()
	c.Features["guardrail_stream_responses_mask"] = true
	c.Guardrails = []config.Guardrail{emailMask}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	lab.say("Please write to john.doe@example.org about it. ")
	w := lab.send("/v1/responses", `{"model":"public","input":"hi","stream":true,"store":false}`)
	body := w.Body.String()
	if w.Code != 200 || strings.Contains(body, "john.doe") || strings.Contains(body, "event: error") || strings.Count(body, "[REDACTED:email]") != 3 || !strings.Contains(body, "response.completed") {
		t.Fatalf("%d %s", w.Code, body)
	}
}
