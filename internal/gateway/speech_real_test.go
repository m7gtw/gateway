package gateway

import (
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// TestRealSpeech sends one short clip through a real speech provider and
// reports the client's first byte, the clip's size and what was recorded.
// It never runs in the gate: it needs GATEWAY_TEST_REAL_SPEECH set to
// gemini, openai or elevenlabs and that provider's key in the environment
// (GEMINI_API_KEY, OPENAI_API_KEY, ELEVENLABS_API_KEY); each run costs a
// fraction of a cent. elevenlabs only reads the voice list, which is free.
func TestRealSpeech(t *testing.T) {
	which := os.Getenv("GATEWAY_TEST_REAL_SPEECH")
	if which == "" {
		t.Skip("set GATEWAY_TEST_REAL_SPEECH=gemini|openai|elevenlabs to call the real provider (costs money)")
	}
	s := speechFixture(t, "https://unused.example.com")
	c := s.config.Load()
	c.Features["speech_voices"] = true
	p := &c.Providers[0]
	body := `{"model":"public","input":"Hi.","voice":"alloy"}`
	switch which {
	case "gemini":
		model := os.Getenv("GATEWAY_TEST_SPEECH_MODEL")
		if model == "" {
			model = "gemini-2.5-flash-preview-tts"
		}
		p.Protocol, p.BaseURL, p.APIKeyEnv = "gemini", "https://generativelanguage.googleapis.com", "GEMINI_API_KEY"
		c.Models[0].Targets[0].Model = model
		c.Features["speech_gemini"] = true
		// The published prices of the model, per million tokens.
		c.PriceBook = []config.ManualPrice{{ProviderID: "a", ModelID: model, InputPerMillion: "0.5", OutputPerMillion: "10", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://ai.google.dev/gemini-api/docs/pricing"}}
		body = `{"model":"public","input":"Hi.","voice":"Kore","response_format":"wav"}`
	case "openai":
		p.BaseURL, p.APIKeyEnv = "https://api.openai.com/v1", "OPENAI_API_KEY"
		c.Models[0].Targets[0].Model = "tts-1"
		c.PriceBook[0].ModelID = "tts-1"
	case "elevenlabs":
		p.Protocol, p.BaseURL, p.APIKeyEnv = "elevenlabs", "https://api.elevenlabs.io", "ELEVENLABS_API_KEY"
		p.Auth = &config.ProviderAuth{Type: "header", Header: "xi-api-key"}
		code, list := listVoices(t, s, "")
		if code != 200 || len(list.Data) == 0 || len(list.Gaps) != 0 {
			t.Fatalf("voices: %d, %d listed, gaps %+v", code, len(list.Data), list.Gaps)
		}
		t.Logf("real elevenlabs voice list: %d voices, first source %s", len(list.Data), list.Data[0].Source)
		return
	default:
		t.Fatalf("unknown provider %q", which)
	}
	if os.Getenv(p.APIKeyEnv) == "" {
		t.Fatalf("%s is not set", p.APIKeyEnv)
	}
	drain := attachEvents(t, s)
	gw := httptest.NewServer(s.Handler())
	defer gw.Close()
	started := time.Now()
	resp := speechClient(t, gw.URL, body)
	headers := time.Since(started)
	buf := make([]byte, 2048)
	var first time.Duration
	var clip []byte
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 && first == 0 {
			first = time.Since(started)
		}
		clip = append(clip, buf[:n]...)
		if err != nil {
			if err != io.EOF {
				t.Fatalf("clip read: %v after %d bytes", err, len(clip))
			}
			break
		}
	}
	resp.Body.Close()
	total := time.Since(started)
	e := oneEvent(t, drain())
	t.Logf("real %s: status %d, type %s, headers %.2fs, first byte %.2fs, total %.2fs, %d bytes, tokens %v, cost %v, error_code %v",
		which, resp.StatusCode, resp.Header.Get("Content-Type"), headers.Seconds(), first.Seconds(), total.Seconds(), len(clip), e["tokens"], e["cost"], e["error_code"])
	if resp.StatusCode != 200 {
		// The provider's own error, as the client received it.
		t.Fatalf("provider refused: %s", clip)
	}
	if len(clip) < 1000 || e["error_code"] != nil || e["cost"].(map[string]any)["state"] != "known" {
		t.Fatalf("clip not delivered whole and valued")
	}
	if which == "gemini" && (!strings.HasPrefix(string(clip), "RIFF") || resp.Header.Get("Content-Type") != "audio/wav") {
		t.Fatal("gemini clip is not the wav asked for")
	}
	code, list := listVoices(t, s, "?model=public")
	if code != 200 || len(list.Data) == 0 {
		t.Fatalf("voices: %d %+v", code, list)
	}
}
