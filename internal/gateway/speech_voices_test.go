package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

type voiceList struct {
	Object string        `json:"object"`
	Data   []speechVoice `json:"data"`
	Gaps   []struct {
		Model, Provider, Reason string
		ProviderModel           string `json:"provider_model"`
	} `json:"unavailable"`
}

func listVoices(t *testing.T, s *Server, query string) (int, voiceList) {
	t.Helper()
	got := call(s, "GET", "/v1/audio/voices"+query, testToken, "")
	var out voiceList
	if got.Code == 200 {
		if err := json.Unmarshal(got.Body.Bytes(), &out); err != nil || out.Object != "list" || out.Data == nil || out.Gaps == nil {
			t.Fatalf("voice list: %v %s", err, got.Body.String())
		}
	}
	return got.Code, out
}

// Voice discovery is off by default, needs a key that may use the speech
// route, and never shows an alias the key cannot use.
func TestSpeechVoicesAccess(t *testing.T) {
	s := speechFixture(t, "http://127.0.0.1:1")
	c := s.config.Load()
	c.Models[0].Targets[0].Model = "tts-1"
	if code, _ := listVoices(t, s, ""); code != 404 {
		t.Fatalf("flag off: %d", code)
	}
	c.Features["speech_voices"] = true
	if got := call(s, "GET", "/v1/audio/voices", "", ""); got.Code != 401 {
		t.Fatalf("no key: %d", got.Code)
	}
	code, list := listVoices(t, s, "")
	if code != 200 || len(list.Data) != 9 || list.Data[0].ID != "alloy" || list.Data[0].Source != "built_in" || list.Data[0].Alias != "public" || list.Data[0].Provider != "a" || list.Data[0].Upstream != "" || len(list.Gaps) != 0 {
		t.Fatalf("built-in voices: %d %+v", code, list)
	}
	// The provider's model is shown only where the operator shows it on
	// inference answers.
	c.Server.ResponseHeaders.ServedTarget = true
	if code, shown := listVoices(t, s, ""); code != 200 || len(shown.Data) != 9 || shown.Data[0].Upstream != "tts-1" {
		t.Fatalf("served target on: %d %+v", code, shown.Data)
	}
	c.Server.ResponseHeaders.ServedTarget = false
	if code, one := listVoices(t, s, "?model=public"); code != 200 || len(one.Data) != 9 {
		t.Fatalf("one alias: %d %+v", code, one)
	}
	// Unknown aliases, aliases outside the key and aliases that do not
	// serve speech all read the same.
	c.Models = append(c.Models, config.Model{ID: "chat-only", Targets: c.Models[0].Targets}, config.Model{ID: "other-speech", Capabilities: []string{"audio_speech"}, Targets: c.Models[0].Targets})
	c.Keys[0].AllowedModels = []string{"public", "chat-only"}
	for _, alias := range []string{"nope", "chat-only", "other-speech"} {
		if got := call(s, "GET", "/v1/audio/voices?model="+alias, testToken, ""); got.Code != 404 || !strings.Contains(got.Body.String(), "model_not_found") {
			t.Fatalf("%s: %d %s", alias, got.Code, got.Body.String())
		}
	}
	if _, all := listVoices(t, s, ""); len(all.Data) != 9 {
		t.Fatalf("the listing shows an alias outside the key: %+v", all.Data)
	}
	c.Features["audio_speech"] = false
	if code, _ := listVoices(t, s, ""); code != 404 {
		t.Fatalf("speech off: %d", code)
	}
}

// A model with no known list says so; the alias's declared voices replace
// every other source.
func TestSpeechVoicesDeclaredAndUnknown(t *testing.T) {
	s := speechFixture(t, "http://127.0.0.1:1")
	c := s.config.Load()
	c.Features["speech_voices"] = true
	code, list := listVoices(t, s, "")
	if code != 200 || len(list.Data) != 0 || len(list.Gaps) != 1 || list.Gaps[0].Reason != "unknown_model" || list.Gaps[0].Provider != "a" || list.Gaps[0].ProviderModel != "" {
		t.Fatalf("unknown model: %d %+v", code, list)
	}
	c.Models[0].Speech = &config.SpeechPolicy{Voices: []string{"af_heart", "bm_george"}}
	code, list = listVoices(t, s, "")
	if code != 200 || len(list.Data) != 2 || list.Data[1].ID != "bm_george" || list.Data[1].Source != "declared" || len(list.Gaps) != 0 {
		t.Fatalf("declared voices: %d %+v", code, list)
	}
}

// The provider lists: ElevenLabs, Amazon Polly (paged, signed) and Azure AI
// Speech, each read with the connection's credential, kept for a few
// minutes; a failed read is remembered for half a minute, so a provider
// that is down is not called by every request.
func TestSpeechVoicesFromProviders(t *testing.T) {
	var eleven, failing atomic.Int32
	elevenlabs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if eleven.Add(1); failing.Load() > 0 {
			failing.Add(-1)
			w.WriteHeader(500)
			return
		}
		if r.Method != "GET" || r.URL.Path != "/v1/voices" || r.Header.Get("xi-api-key") != "upstream-secret" {
			t.Errorf("elevenlabs list: %s %s", r.Method, r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"voices":[{"voice_id":"21m00Tcm4TlvDq8ikWAM","name":"Rachel","labels":{"gender":"female","language":"en"}},{"voice_id":"bad id","name":"x"},{"voice_id":"AZnzlk1XvdvUeBnXmlld","name":"Domi\u0007"}]}`)
	}))
	defer elevenlabs.Close()
	s := speechFixture(t, elevenlabs.URL)
	c := s.config.Load()
	c.Features["speech_voices"] = true
	c.Providers[0].Protocol = "elevenlabs"
	c.Providers[0].Auth = &config.ProviderAuth{Type: "header", Header: "xi-api-key"}
	failing.Store(1)
	if code, list := listVoices(t, s, ""); code != 200 || len(list.Data) != 0 || len(list.Gaps) != 1 || list.Gaps[0].Reason != "provider_unavailable" {
		t.Fatalf("failed list: %d %+v", code, list)
	}
	// The failure is remembered: no second call yet.
	if code, list := listVoices(t, s, ""); code != 200 || len(list.Gaps) != 1 || eleven.Load() != 1 {
		t.Fatalf("remembered failure: %d %+v, %d provider calls", code, list, eleven.Load())
	}
	// Half a minute later the provider is asked again.
	s.voiceCache.mu.Lock()
	for key, entry := range s.voiceCache.entries {
		entry.at = entry.at.Add(-speechVoiceFailureTTL)
		s.voiceCache.entries[key] = entry
	}
	s.voiceCache.mu.Unlock()
	for i := 0; i < 2; i++ {
		code, list := listVoices(t, s, "")
		if code != 200 || len(list.Data) != 2 || list.Data[0].ID != "21m00Tcm4TlvDq8ikWAM" || list.Data[0].Name != "Rachel" || list.Data[0].Gender != "female" || list.Data[0].Languages[0] != "en" || list.Data[0].Source != "provider" || list.Data[1].Name != "" {
			t.Fatalf("elevenlabs voices: %d %+v", code, list)
		}
	}
	// One failed read, one good read, one answer from the cache.
	if eleven.Load() != 2 {
		t.Fatalf("provider list calls: %d", eleven.Load())
	}

	polly := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/voices" || r.URL.Query().Get("Engine") != "neural" || !strings.Contains(r.Header.Get("Authorization"), "/us-east-1/polly/aws4_request") {
			t.Errorf("polly list: %s %q", r.URL.String(), r.Header.Get("Authorization"))
		}
		if r.URL.Query().Get("NextToken") == "" {
			_, _ = io.WriteString(w, `{"Voices":[{"Id":"Joanna","Name":"Joanna","Gender":"Female","LanguageCode":"en-US","AdditionalLanguageCodes":["es-US"]}],"NextToken":"page two"}`)
			return
		}
		if r.URL.Query().Get("NextToken") != "page two" {
			t.Errorf("polly page token %q", r.URL.Query().Get("NextToken"))
		}
		_, _ = io.WriteString(w, `{"Voices":[{"Id":"Camila","Name":"Camila","Gender":"Female","LanguageCode":"pt-BR"}]}`)
	}))
	defer polly.Close()
	s = speechAdapterFixture(t, polly.URL, config.ProtocolPolly, "neural", "speech_polly")
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["speech_voices"] = true })
	if code, list := listVoices(t, s, ""); code != 200 || len(list.Data) != 2 || list.Data[0].ID != "Camila" || list.Data[1].ID != "Joanna" || list.Data[1].Gender != "female" || len(list.Data[1].Languages) != 2 {
		t.Fatalf("polly voices: %d %+v", code, list)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["speech_polly"] = false })
	if code, list := listVoices(t, s, ""); code != 200 || len(list.Gaps) != 1 || list.Gaps[0].Reason != "provider_disabled" {
		t.Fatalf("polly flag off: %d %+v", code, list)
	}

	azure := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cognitiveservices/voices/list" || r.Header.Get("Ocp-Apim-Subscription-Key") != "upstream-secret" {
			t.Errorf("azure list: %s", r.URL.Path)
		}
		_, _ = io.WriteString(w, `[{"ShortName":"pt-BR-FranciscaNeural","DisplayName":"Francisca","Gender":"Female","Locale":"pt-BR","SecondaryLocaleList":["en-US"]}]`)
	}))
	defer azure.Close()
	s = speechAdapterFixture(t, azure.URL, config.ProtocolAzureSpeech, "neural", "speech_azure")
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["speech_voices"] = true })
	if code, list := listVoices(t, s, ""); code != 200 || len(list.Data) != 1 || list.Data[0].ID != "pt-BR-FranciscaNeural" || list.Data[0].Name != "Francisca" || len(list.Data[0].Languages) != 2 {
		t.Fatalf("azure voices: %d %+v", code, list)
	}

	s = speechAdapterFixture(t, "http://127.0.0.1:1", "gemini", "gemini-tts-model", "speech_gemini")
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["speech_voices"] = true })
	if code, list := listVoices(t, s, ""); code != 200 || len(list.Data) != 30 || list.Data[3].ID != "Kore" || list.Data[3].Source != "built_in" {
		t.Fatalf("gemini voices: %d %+v", code, list)
	}
}
