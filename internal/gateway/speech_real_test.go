package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/realcall"
)

// TestRealSpeech sends one short clip through each real speech provider
// and reports the client's first byte, the clip's size and what was
// recorded; for ElevenLabs it reads the voice list only, which is free.
// Gemini and OpenAI are replayed from their recordings; live (package
// realcall) each clip costs a fraction of a cent. ElevenLabs runs live
// only: the key the recordings were made with may not read voices.
func TestRealSpeech(t *testing.T) {
	for _, which := range []string{"gemini", "openai", "elevenlabs"} {
		t.Run(which, func(t *testing.T) { realSpeech(t, which) })
	}
}

func realSpeech(t *testing.T, which string) {
	recorded := which != "elevenlabs"
	rc := realcall.Start(t, realcall.Plan{PerCallUSD: "0.001", Record: recorded, Covers: []string{which}})
	if !recorded {
		rc.LiveOnly()
	}
	s := speechFixture(t, "https://unused.example.com")
	throughSession(s, rc)
	c := s.config.Load()
	c.Features["speech_voices"] = true
	p := &c.Providers[0]
	body := `{"model":"public","input":"Hi.","voice":"alloy"}`
	switch which {
	case "gemini":
		const model = "gemini-2.5-flash-preview-tts"
		p.Protocol, p.BaseURL, p.APIKeyEnv = "gemini", "https://generativelanguage.googleapis.com", "GEMINI_API_KEY"
		c.Models[0].Targets[0].Model = model
		c.Features["speech_gemini"] = true
		// The published prices of the model, per million tokens.
		c.PriceBook = []config.ManualPrice{{ProviderID: "a", ModelID: model, InputPerMillion: "0.5", OutputPerMillion: "10", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://ai.google.dev/gemini-api/docs/pricing"}}
		// Gemini answered "Hi." without audio (a refusal) on 2026-12-05.
		body = `{"model":"public","input":"Hello, and welcome.","voice":"Kore","response_format":"wav"}`
	case "openai":
		p.BaseURL, p.APIKeyEnv = "https://api.openai.com/v1", "OPENAI_API_KEY"
		c.Models[0].Targets[0].Model = "tts-1"
		c.PriceBook[0].ModelID = "tts-1"
	case "elevenlabs":
		p.Protocol, p.BaseURL, p.APIKeyEnv = "elevenlabs", "https://api.elevenlabs.io", "ELEVENLABS_API_KEY"
		p.Auth = &config.ProviderAuth{Type: "header", Header: "xi-api-key"}
		rc.SetKeyEnv(p.APIKeyEnv)
		code, list := listVoices(t, s, "")
		if code != 200 || len(list.Data) == 0 || len(list.Gaps) != 0 {
			t.Fatalf("voices: %d, %d listed, gaps %+v", code, len(list.Data), list.Gaps)
		}
		t.Logf("real elevenlabs voice list: %d voices, first source %s", len(list.Data), list.Data[0].Source)
		return
	}
	rc.SetKeyEnv(p.APIKeyEnv)
	drain := attachEvents(t, s)
	gw := httptest.NewServer(s.Handler())
	defer gw.Close()
	started := time.Now()
	// Gemini holds the headers until its first audio, which took from 2
	// to more than 20 seconds on 2026-12-05.
	req, _ := http.NewRequest("POST", gw.URL+"/v1/audio/speech", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 2 * time.Minute}).Do(req)
	if err != nil {
		t.Fatal(rc.Redact(err.Error()))
	}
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
