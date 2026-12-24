package gateway

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/realcall"
)

// The modality escalation against a real provider: a complexity router
// whose simple tier declares text only and whose complex tier takes
// images. A one-word question with an 8x8 image scores simple, is moved to
// the complex tier, and the provider must read the image; an audio request
// no alias takes is refused before any call. Replayed from its recording;
// live (package realcall) one call with a tiny image and a few output
// tokens, well under US$0.001.
func TestAutoRouteModalityEscalationRealCall(t *testing.T) {
	rc := realcall.Start(t, realcall.Plan{PerCallUSD: "0.001", Record: true, Covers: []string{"openai"}})
	rc.SetKeyEnv("OPENAI_API_KEY")
	s := fixture(t, "http://127.0.0.1:1/v1")
	throughSession(s, rc)
	c := s.config.Load()
	c.Features["auto_routing"] = true
	c.Providers = append(c.Providers, config.Provider{ID: "real", Protocol: "openai", BaseURL: "https://api.openai.com/v1", APIKeyEnv: "OPENAI_API_KEY"})
	c.Models = append(c.Models,
		config.Model{ID: "text-only", InputModalities: []string{"text"}, Targets: []config.Target{{Provider: "real", Model: "gpt-4.1-nano"}}},
		config.Model{ID: "vision", InputModalities: []string{"text", "image"}, Targets: []config.Target{{Provider: "real", Model: "gpt-4.1-mini"}}},
		config.Model{ID: "auto", AutoRoute: &config.AutoRoute{Strategy: "complexity", Default: "text-only", ModalityRouting: true, Tiers: map[string]string{"simple": "text-only", "complex": "vision"}}},
	)
	c.Keys[0].AllowedModels = []string{"auto", "text-only", "vision"}
	gatewaytest.PriceModels(c)
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for x := range 8 {
		for y := range 8 {
			img.Set(x, y, color.RGBA{R: 220, A: 255})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	send := func(part map[string]any) (int, string, string, string) {
		content := []map[string]any{{"type": "text", "text": "One word: the color of this image?"}, part}
		body, _ := json.Marshal(map[string]any{"model": "auto", "max_tokens": 5, "messages": []map[string]any{{"role": "user", "content": content}}})
		got := call(s, "POST", "/v1/chat/completions", testToken, string(body))
		return got.Code, got.Header().Get("X-Gateway-Auto-Route"), got.Header().Get("X-Gateway-Auto-Route-Reason"), rc.Redact(got.Body.String())
	}
	code, route, reason, answer := send(map[string]any{"type": "image_url", "image_url": map[string]string{"url": "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())}})
	var out struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct{ Content string } `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	_ = json.Unmarshal([]byte(answer), &out)
	if code != 200 || route != "complex" || reason != "modality_escalation" || len(out.Choices) == 0 || !strings.Contains(strings.ToLower(out.Choices[0].Message.Content), "red") {
		t.Fatalf("escalation: %d %s %s %s", code, route, reason, answer)
	}
	t.Logf("served by the complex tier (%s): %q, %d input and %d output tokens", out.Model, out.Choices[0].Message.Content, out.Usage.PromptTokens, out.Usage.CompletionTokens)
	// No alias takes audio: refused before any provider call (the
	// recording holds the one call above only).
	if code, _, _, answer := send(map[string]any{"type": "input_audio", "input_audio": map[string]string{"data": "UklGRg==", "format": "wav"}}); code != 422 || !strings.Contains(answer, "modality_unsupported") {
		t.Fatalf("audio: %d %s", code, answer)
	}
}
