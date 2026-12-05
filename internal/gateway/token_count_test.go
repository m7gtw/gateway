package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTokenCountRoutesToNativeTargetWithoutQuota(t *testing.T) {
	var path, body string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		path, body = r.URL.Path, string(raw)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"input_tokens":19}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	c.Features["anthropic_messages"] = true
	c.Providers[0].Protocol, c.Providers[0].APIVersion = "anthropic", "2023-06-01"
	c.Models[0].Capabilities = []string{"messages"}
	got := callAs(s, testToken, "POST", "/v1/messages/count_tokens", `{"model":"public","messages":[{"role":"user","content":"x"}]}`)
	if got.Code != 200 || got.Body.String() != `{"input_tokens":19}` || path != "/v1/messages/count_tokens" || !strings.Contains(body, `"model":"upstream-model"`) {
		t.Fatalf("count: %d %s path=%s body=%s", got.Code, got.Body.String(), path, body)
	}
	// Same authorization as the operation it sizes.
	if got := callAs(s, testToken, "POST", "/v1/messages/count_tokens", `{"model":"other","messages":[]}`); got.Code != 403 {
		t.Fatalf("alias outside the key: %d", got.Code)
	}
	c.Features["anthropic_messages"] = false
	if got := callAs(s, testToken, "POST", "/v1/messages/count_tokens", `{"model":"public","messages":[]}`); got.Code != 404 {
		t.Fatalf("flag off: %d", got.Code)
	}
	// An alias without an Anthropic target cannot count natively.
	c.Features["anthropic_messages"] = true
	c.Providers[0].Protocol = "openai"
	if got := callAs(s, testToken, "POST", "/v1/messages/count_tokens", `{"model":"public","messages":[]}`); got.Code != 422 {
		t.Fatalf("non-native target: %d %s", got.Code, got.Body.String())
	}
}
