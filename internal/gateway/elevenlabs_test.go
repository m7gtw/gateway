package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

func TestElevenLabsSpeech(t *testing.T) {
	var got struct {
		path, query, key, contentType string
		body                          map[string]any
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.path, got.query, got.key, got.contentType = r.URL.Path, r.URL.RawQuery, r.Header.Get("xi-api-key"), r.Header.Get("Content-Type")
		raw, _ := io.ReadAll(r.Body)
		got.body = nil
		json.Unmarshal(raw, &got.body)
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Write([]byte("ID3-fake-audio"))
	}))
	defer upstream.Close()
	t.Setenv("TEST_ELEVENLABS_KEY", "el-secret")
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	c.Providers[0].Protocol, c.Providers[0].APIKeyEnv = "elevenlabs", "TEST_ELEVENLABS_KEY"
	c.Providers[0].Auth = &config.ProviderAuth{Type: "header", Header: "xi-api-key"}
	c.Models[0].Capabilities = []string{"audio_speech"}
	c.Models[0].Targets[0].Model = "eleven_multilingual_v2"
	addTestMediaPrices(c, "a", "per_character", "eleven_multilingual_v2")
	speak := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/audio/speech", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	w := speak(`{"model":"public","input":"Olá, mundo.","voice":"21m00Tcm4TlvDq8ikWAM","response_format":"opus","speed":1.1}`)
	if w.Code != 200 || w.Body.String() != "ID3-fake-audio" || !strings.HasPrefix(w.Header().Get("Content-Type"), "audio/mpeg") {
		t.Fatalf("speech %d %q %s", w.Code, w.Body.String(), w.Header().Get("Content-Type"))
	}
	if got.path != "/v1/text-to-speech/21m00Tcm4TlvDq8ikWAM" || got.query != "output_format=opus_48000_128" || got.key != "el-secret" || got.contentType != "application/json" {
		t.Fatalf("upstream %+v", got)
	}
	if got.body["text"] != "Olá, mundo." || got.body["model_id"] != "eleven_multilingual_v2" || got.body["voice_settings"].(map[string]any)["speed"] != 1.1 || got.body["model"] != nil {
		t.Fatalf("upstream body %v", got.body)
	}
	// The default format is mp3, and speed is only sent when asked.
	if w := speak(`{"model":"public","input":"x","voice":"21m00Tcm4TlvDq8ikWAM"}`); w.Code != 200 || got.query != "output_format=mp3_44100_128" || got.body["voice_settings"] != nil {
		t.Fatalf("defaults %d %+v", w.Code, got)
	}
	// What ElevenLabs cannot do is refused before the call.
	got.path = ""
	for body, want := range map[string]string{
		`{"model":"public","input":"x","voice":"alloy"}`:                                                "voice ID",
		`{"model":"public","input":"","voice":"21m00Tcm4TlvDq8ikWAM"}`:                                  "1-5000",
		`{"model":"public","input":"` + strings.Repeat("a", 5001) + `","voice":"21m00Tcm4TlvDq8ikWAM"}`: "1-5000",
		`{"model":"public","input":"x","voice":"21m00Tcm4TlvDq8ikWAM","response_format":"wav"}`:         "mp3, opus or pcm",
		`{"model":"public","input":"x","voice":"21m00Tcm4TlvDq8ikWAM","speed":2}`:                       "0.7-1.2",
		`{"model":"public","input":"x","voice":"21m00Tcm4TlvDq8ikWAM","instructions":"whisper"}`:        "instructions",
	} {
		if w := speak(body); w.Code != 422 || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %d %s", body[:40], w.Code, w.Body.String())
		}
	}
	if got.path != "" {
		t.Fatal("a refused request reached ElevenLabs")
	}
}

func TestElevenLabsConfig(t *testing.T) {
	s := fixture(t, "https://api.elevenlabs.io")
	variant := func(change func(c *config.Config)) error {
		c, err := cloneConfig(s.config.Load())
		if err != nil {
			t.Fatal(err)
		}
		c.Providers[0].Protocol, c.Providers[0].Auth = "elevenlabs", &config.ProviderAuth{Type: "header", Header: "xi-api-key"}
		c.Models[0].Capabilities = []string{"audio_speech"}
		change(c)
		return c.Validate()
	}
	if err := variant(func(*config.Config) {}); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(c *config.Config){
		"chat":          func(c *config.Config) { c.Models[0].Capabilities = []string{"chat"} },
		"transcription": func(c *config.Config) { c.Models[0].Capabilities = []string{"audio_speech", "audio_transcriptions"} },
		"query in base": func(c *config.Config) { c.Providers[0].BaseURL = "https://api.elevenlabs.io?x=1" },
	} {
		if err := variant(change); err == nil {
			t.Errorf("%s accepted on ElevenLabs", name)
		}
	}
	if p, ok := config.LookupProviderPreset("elevenlabs"); !ok || p.Protocol != "elevenlabs" || p.Auth == nil || p.Auth.Header != "xi-api-key" {
		t.Fatalf("preset %+v", p)
	}
}

// The console creates Cohere v2 and ElevenLabs connections too; the
// protocol allowlist of the upsert route used to refuse both.
func TestConsoleCreatesCohereAndElevenLabsProvidersPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	db, databaseURL := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	t.Setenv("TEST_EL_DATABASE_URL", databaseURL)
	t.Setenv("TEST_EL_ENCRYPTION_KEY", strings.Repeat("ab", 32))
	s.base.Storage.DatabaseURLEnv = "TEST_EL_DATABASE_URL"
	s.base.Storage.ProviderEncryptionKeyEnv = "TEST_EL_ENCRYPTION_KEY"
	s.base.Features["provider_management"] = true
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	for _, p := range []map[string]any{
		{"id": "co_" + corekit.RandomHex(4), "protocol": "cohere", "base_url": "https://api.cohere.com"},
		{"id": "el_" + corekit.RandomHex(4), "protocol": "elevenlabs", "base_url": "https://api.elevenlabs.io", "auth": map[string]string{"type": "header", "header": "xi-api-key"}},
		{"id": "dg_" + corekit.RandomHex(4), "protocol": "deepgram", "base_url": "https://api.deepgram.com"},
		{"id": "st_" + corekit.RandomHex(4), "protocol": "stability", "base_url": "https://api.stability.ai"},
		{"id": "rp_" + corekit.RandomHex(4), "protocol": "replicate", "base_url": "https://api.replicate.com"},
		{"id": "fa_" + corekit.RandomHex(4), "protocol": "fal", "base_url": "https://fal.run"},
	} {
		body, _ := json.Marshal(map[string]any{"version": s.version.Load(), "provider": p, "secret": "synthetic-secret"})
		if got := adminProviderRequest(s, "PUT", "/api/admin/providers/"+p["id"].(string), cookie, csrf, string(body)); got.Code != 201 {
			t.Fatalf("%s provider = %d %s", p["protocol"], got.Code, got.Body.String())
		}
	}
}
