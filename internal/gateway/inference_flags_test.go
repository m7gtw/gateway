package gateway

import (
	"github.com/m7gtw/gateway/internal/config"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestInferenceFlagsDenyBeforeUpstreamAndRetainExplicitEnableControl(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	routes := map[string]string{"chat": "/v1/chat/completions", "embeddings": "/v1/embeddings", "images": "/v1/images/generations", "audio_speech": "/v1/audio/speech", "audio_transcriptions": "/v1/audio/transcriptions", "video": "/v1/videos/generations", "rerank": "/v1/rerank", "decisions": "/v1/decisions", "moderations": "/v1/moderations", "messages": "/v1/messages", "responses": "/v1/responses", "systemone": "/v1/systemone", "generate_content": "/v1beta/models/public:generateContent"}
	for capability, path := range routes {
		flag := config.InferenceCapabilityFlags[capability]
		delete(s.config.Load().Features, flag)
		// Malformed input and missing auth must never reach parsing or the provider
		// when disabled. Also check an authenticated client cannot bypass the switch.
		for _, token := range []string{"", testToken} {
			got := call(s, "POST", path, token, `not-json`)
			if got.Code != 404 || !strings.Contains(got.Body.String(), "feature_disabled") {
				t.Fatalf("%s omitted flag = %d %s", capability, got.Code, got.Body.String())
			}
		}
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features[flag] = false })
		if got := call(s, "POST", path, testToken, `{"model":"public"}`); got.Code != 404 {
			t.Fatalf("%s disabled = %d", capability, got.Code)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("disabled inference contacted upstream")
	}
	if got := call(s, "GET", "/v1/models", testToken, ""); got.Code != 200 || strings.Contains(got.Body.String(), `"id":"public"`) {
		t.Fatalf("disabled implicit chat leaked model %d %s", got.Code, got.Body.String())
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["chat_completions"] = true })
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hello"}]}`); got.Code != 200 {
		t.Fatalf("positive control %d %s", got.Code, got.Body.String())
	}
	if calls.Load() != 1 {
		t.Fatalf("positive control calls=%d", calls.Load())
	}
	if got := call(s, "GET", "/v1/models", testToken, ""); got.Code != 200 || !strings.Contains(got.Body.String(), `"id":"public"`) {
		t.Fatalf("enabled implicit chat missing %d %s", got.Code, got.Body.String())
	}
}

func TestModelListingUsesEveryCapabilityFlagAndAnyActiveCapability(t *testing.T) {
	c := &config.Config{Features: map[string]bool{}}
	for capability, flag := range config.InferenceCapabilityFlags {
		model := config.Model{Capabilities: []string{capability}}
		if modelHasActiveCapability(c, model) {
			t.Fatalf("inactive model listed %s", capability)
		}
		c.Features[flag] = true
		if !modelHasActiveCapability(c, model) {
			t.Fatalf("active model hidden %s", capability)
		}
		delete(c.Features, flag)
	}
	c.Features["embeddings"] = true
	if !modelHasActiveCapability(c, config.Model{Capabilities: []string{"chat", "embeddings"}}) {
		t.Fatal("one active capability should preserve the alias")
	}
	if modelHasActiveCapability(c, config.Model{Capabilities: []string{"unknown"}}) {
		t.Fatal("unknown capability should not be listed")
	}
}
