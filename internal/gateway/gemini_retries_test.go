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

// With gemini_retries, a retry policy repeats native generateContent
// on the same target after a retryable status or transport failure, never
// with a cached context or hosted tools, and not at all with the flag off.
func TestGeminiGenerateContentRetries(t *testing.T) {
	var calls atomic.Int32
	fail := atomic.Int32{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		n := calls.Add(1)
		if n <= fail.Load() {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(503)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[{"content":{"parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1}}`)
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	c.Features["gemini_generate_content"] = true
	c.Features["inference_retries"] = true
	c.Providers[0].Protocol = "gemini"
	c.Models[0].Capabilities = []string{"generate_content"}
	c.Models[0].Retry = &config.RetryPolicy{MaxAttempts: 3, InitialBackoff: "10ms", MaxBackoff: "20ms"}
	call := func(body string) int {
		t.Helper()
		calls.Store(0)
		got := retryCall(s, "/v1beta/models/public:generateContent", body)
		return got.Code
	}
	plain := `{"contents":[{"parts":[{"text":"test"}]}]}`
	fail.Store(2)
	if code := call(plain); code != 503 || calls.Load() != 1 {
		t.Fatalf("flag off: status %d after %d sends", code, calls.Load())
	}
	c.Features["gemini_retries"] = true
	if code := call(plain); code != 200 || calls.Load() != 3 {
		t.Fatalf("retried: status %d after %d sends", code, calls.Load())
	}
	fail.Store(5)
	if code := call(plain); code != 503 || calls.Load() != 3 {
		t.Fatalf("attempts are bounded: status %d after %d sends", code, calls.Load())
	}
	fail.Store(2)
	functions := `{"contents":[{"parts":[{"text":"test"}]}],"tools":[{"functionDeclarations":[{"name":"f"}]}]}`
	if code := call(functions); code != 200 || calls.Load() != 3 {
		t.Fatalf("client functions repeat: status %d after %d sends", code, calls.Load())
	}
	for _, body := range []string{
		`{"contents":[{"parts":[{"text":"test"}]}],"cachedContent":"cachedContents/abc"}`,
		`{"contents":[{"parts":[{"text":"test"}]}],"tools":[{"googleSearch":{}}]}`,
	} {
		if code := call(body); code != 503 || calls.Load() != 1 {
			t.Fatalf("%s repeated: status %d after %d sends", body, code, calls.Load())
		}
	}
	// The translated generateContent ingress shares retryAttempts: the flag
	// gates it too.
	c.Features["gemini_retries"] = false
	if got := retryAttempts(c, &c.Models[0], "generate_content", true); got != 1 {
		t.Fatalf("translated ingress repeats with the flag off: %d", got)
	}
	c.Features["gemini_retries"] = true
	if got := retryAttempts(c, &c.Models[0], "generate_content", true); got != 3 {
		t.Fatalf("translated ingress attempts with the flag on: %d", got)
	}
	if geminiRetryEligible(map[string]json.RawMessage{"cached_content": json.RawMessage(`"cachedContents/x"`)}) {
		t.Fatal("snake_case cached context admitted for retry")
	}
	var eligible map[string]json.RawMessage
	_ = json.Unmarshal([]byte(`{"tools":"bad"}`), &eligible)
	if geminiRetryEligible(eligible) {
		t.Fatal("malformed tools admitted for retry")
	}
	if !strings.Contains(c.Models[0].ID, "public") {
		t.Fatal("fixture alias changed")
	}
}
