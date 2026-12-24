package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// BenchmarkChatRequest serves one buffered Chat Completions request through
// the whole root handler against a local upstream, with the span store off
// and on. With the flag off the request path must do no added
// work; with it on, only the span collection and one non-blocking enqueue.
func BenchmarkChatRequest(b *testing.B) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":7}}`))
	}))
	defer upstream.Close()
	for _, on := range []bool{false, true} {
		name := "span_store_off"
		if on {
			name = "span_store_on"
		}
		b.Run(name, func(b *testing.B) {
			b.Setenv("TEST_PROVIDER_KEY", "upstream-secret")
			hash := sha256.Sum256([]byte(testToken))
			c := &config.Config{Version: 1, Features: map[string]bool{"chat_completions": true, "span_store": on},
				Keys:      []config.Key{{ID: "test", Principal: "app", Kind: "service_account", Team: "platform", SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:*"}}},
				Models:    []config.Model{{ID: "public", Targets: []config.Target{{Provider: "a", Model: "upstream-model"}}}},
				Providers: []config.Provider{{ID: "a", Protocol: "openai", BaseURL: upstream.URL, APIKeyEnv: "TEST_PROVIDER_KEY"}}}
			addTestTextPrices(c, "a", "upstream-model")
			s := New(c, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if on {
				attachBenchSpanStore(b, s)
			}
			h := s.Handler()
			body := `{"model":"public","messages":[{"role":"user","content":"hi"}]}`
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
				r.Header.Set("Authorization", "Bearer "+testToken)
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code != 200 {
					b.Fatalf("status %d %s", w.Code, w.Body.String())
				}
			}
		})
	}
}
