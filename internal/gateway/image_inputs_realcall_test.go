package gateway

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// The image-input real-call plan: one tiny image per provider family
// whose request the gateway translates (Anthropic Messages, Gemini
// generateContent), encoded by the gateway's own encoders from a Chat
// Completions data URL and sent to the provider, which must read the image.
// Skipped unless GATEWAY_OVERFLOW_REAL=1; keys come from the environment or,
// with GATEWAY_REAL_KEYS_FILE, are read as data from that file (never
// printed). An 8x8 single-color PNG and a one-word answer: well under
// US$0.001 per call. Anthropic calls carry ANTHROPIC_WORKSPACE_ID as the
// anthropic-workspace-id header when it is set.
func TestImageInputsRealCalls(t *testing.T) {
	if os.Getenv("GATEWAY_OVERFLOW_REAL") != "1" {
		t.Skip("real provider calls are opt-in")
	}
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for x := range 8 {
		for y := range 8 {
			img.Set(x, y, color.RGBA{R: 220, A: 255})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	data := "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
	parts := []any{map[string]any{"type": "text", "text": "One word: the color of this image?"}, map[string]any{"type": "image_url", "image_url": map[string]any{"url": data}}}
	messages, _ := json.Marshal([]any{map[string]any{"role": "user", "content": parts}})
	body := map[string]json.RawMessage{"messages": messages, "max_tokens": json.RawMessage("8")}
	client := &http.Client{Timeout: 60 * time.Second}
	send := func(name string, req *http.Request) string {
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("%s: %d %s", name, resp.StatusCode, raw)
		}
		return string(raw)
	}

	if key := realKey(t, "ANTHROPIC_API_KEY"); key != "" {
		payload, path, err := anthropicChatRequestImages(body, "claude-haiku-4-5", false, nil, imageOptions{refs: true, protocol: "anthropic"}, false)
		if err != nil || !strings.Contains(string(payload), `"type":"base64"`) {
			t.Fatalf("anthropic encode: %v", err)
		}
		req, _ := http.NewRequest("POST", "https://api.anthropic.com/v1"+path, bytes.NewReader(payload))
		req.Header.Set("x-api-key", key)
		req.Header.Set("anthropic-version", "2023-06-01")
		req.Header.Set("content-type", "application/json")
		if ws := realKey(t, "ANTHROPIC_WORKSPACE_ID"); ws != "" {
			req.Header.Set("anthropic-workspace-id", ws)
		}
		answer := send("anthropic", req)
		var out struct {
			Content []struct{ Text string } `json:"content"`
			Usage   struct {
				InputTokens  int `json:"input_tokens"`
				OutputTokens int `json:"output_tokens"`
			} `json:"usage"`
		}
		_ = json.Unmarshal([]byte(answer), &out)
		if len(out.Content) == 0 || !strings.Contains(strings.ToLower(out.Content[0].Text), "red") {
			t.Fatalf("anthropic did not read the image: %s", answer)
		}
		t.Logf("anthropic: %q, %d input and %d output tokens", out.Content[0].Text, out.Usage.InputTokens, out.Usage.OutputTokens)
	}

	if key := realKey(t, "GEMINI_API_KEY"); key != "" {
		payload, path, err := geminiChatRequestImages(body, "gemini-3.5-flash-lite", false, imageOptions{refs: true, protocol: "gemini"})
		if err != nil || !strings.Contains(string(payload), `"inlineData"`) {
			t.Fatalf("gemini encode: %v", err)
		}
		var doc map[string]any
		_ = json.Unmarshal(payload, &doc)
		gen, _ := doc["generationConfig"].(map[string]any)
		if gen == nil {
			gen = map[string]any{}
		}
		gen["thinkingConfig"] = map[string]any{"thinkingLevel": "minimal"}
		doc["generationConfig"] = gen
		payload, _ = json.Marshal(doc)
		req, _ := http.NewRequest("POST", "https://generativelanguage.googleapis.com/v1beta"+path, bytes.NewReader(payload))
		req.Header.Set("x-goog-api-key", key)
		req.Header.Set("content-type", "application/json")
		answer := send("gemini", req)
		if !strings.Contains(strings.ToLower(answer), "red") {
			t.Fatalf("gemini did not read the image: %s", answer)
		}
		var out struct {
			Usage map[string]any `json:"usageMetadata"`
		}
		_ = json.Unmarshal([]byte(answer), &out)
		t.Logf("gemini usage: %v", out.Usage)
	}
}
