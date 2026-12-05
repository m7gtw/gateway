package gateway

import (
	"bytes"
	"strings"
	"testing"
)

// A ConverseStream that stops before messageStop was cut: it must not end
// with [DONE] (found by the translation matrix).
func TestBedrockStreamCutBeforeStopHasNoDone(t *testing.T) {
	var src bytes.Buffer
	src.Write(eventFrame("messageStart", `{"role":"assistant"}`))
	src.Write(eventFrame("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"Hel"}}`))
	var dst bytes.Buffer
	if err := translateEventStream(&src, &dst, "m", true, nil); err == nil {
		t.Fatal("a cut stream reported success")
	}
	if strings.Contains(dst.String(), "[DONE]") {
		t.Fatalf("a cut stream ended with [DONE]: %s", dst.String())
	}
	// The complete stream still ends normally.
	src.Reset()
	dst.Reset()
	src.Write(eventFrame("messageStart", `{"role":"assistant"}`))
	src.Write(eventFrame("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"Hello"}}`))
	src.Write(eventFrame("messageStop", `{"stopReason":"end_turn"}`))
	src.Write(eventFrame("metadata", `{"usage":{"inputTokens":6,"cacheReadInputTokens":4,"outputTokens":5}}`))
	if err := translateEventStream(&src, &dst, "m", true, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dst.String(), "[DONE]") || !strings.Contains(dst.String(), `"prompt_tokens":10`) || !strings.Contains(dst.String(), `"cached_tokens":4`) {
		t.Fatalf("complete stream: %s", dst.String())
	}
}
