package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestWildcardAliasRoutesAnyProviderModel(t *testing.T) {
	var seen string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Model string `json:"model"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		seen = in.Model
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	c.Models = append(c.Models, config.Model{ID: "a/*", Targets: []config.Target{{Provider: "a", Model: "*"}}})
	c.Keys[0].AllowedModels = []string{"a/*"}
	addTestTextPrices(c, "a", "meta-llama/Llama-3.3-70B")
	chat := func(model string) *httptest.ResponseRecorder {
		return call(s, "POST", "/v1/chat/completions", testToken, `{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`)
	}
	if got := chat("a/meta-llama/Llama-3.3-70B"); got.Code != 200 || seen != "meta-llama/Llama-3.3-70B" {
		t.Fatal(got.Code, seen, got.Body.String())
	}
	if got := chat("a/unpriced-model"); got.Code != 422 || !strings.Contains(got.Body.String(), "model_price_required") || seen != "meta-llama/Llama-3.3-70B" {
		t.Fatalf("unpriced wildcard target: %d %s, last dispatched model %q", got.Code, got.Body, seen)
	}
	if got := chat("public"); got.Code != 403 {
		t.Fatal("key outside its wildcard", got.Code)
	}
	for _, bad := range []string{"a/../secret", "a/"} {
		if got := chat(bad); got.Code == 200 || strings.Contains(seen, "..") {
			t.Fatalf("%q routed: %d", bad, got.Code)
		}
	}
}
