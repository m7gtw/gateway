package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestReplicateImages(t *testing.T) {
	var got struct {
		path, auth, prefer string
		body               map[string]any
	}
	answer := `{"status":"succeeded","output":["https://replicate.delivery/a.png","https://replicate.delivery/b.png"]}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.path, got.auth, got.prefer, got.body = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Prefer"), nil
		raw, _ := io.ReadAll(r.Body)
		json.Unmarshal(raw, &got.body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(201)
		io.WriteString(w, answer)
	}))
	defer upstream.Close()
	t.Setenv("TEST_REPLICATE_TOKEN", "r8-secret")
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	c.Providers[0].Protocol, c.Providers[0].APIKeyEnv, c.Providers[0].Auth = "replicate", "TEST_REPLICATE_TOKEN", nil
	c.Models[0].Capabilities = []string{"images"}
	c.Models[0].Targets[0].Model = "black-forest-labs/flux-schnell"
	addTestMediaPrices(c, "a", "per_image", "black-forest-labs/flux-schnell", "flux-schnell")
	draw := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	w := draw(`{"model":"public","prompt":"a lighthouse","n":2,"size":"1024x1792"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"url":"https://replicate.delivery/a.png"`) || !strings.Contains(w.Body.String(), `"url":"https://replicate.delivery/b.png"`) {
		t.Fatalf("images %d %s", w.Code, w.Body.String())
	}
	input := got.body["input"].(map[string]any)
	if got.path != "/v1/models/black-forest-labs/flux-schnell/predictions" || got.auth != "Bearer r8-secret" || got.prefer != "wait=25" || input["prompt"] != "a lighthouse" || input["aspect_ratio"] != "9:16" || input["num_outputs"] != 2.0 {
		t.Fatalf("upstream %+v", got)
	}
	// A single URL output works too; a prediction still running, failed or
	// pointing outside https is an invalid answer.
	answer = `{"status":"succeeded","output":"https://replicate.delivery/one.png"}`
	if w := draw(`{"model":"public","prompt":"x"}`); w.Code != 200 || !strings.Contains(w.Body.String(), "one.png") {
		t.Fatalf("single output %d %s", w.Code, w.Body.String())
	}
	for _, bad := range []string{`{"status":"processing","output":null}`, `{"status":"processing","output":["https://replicate.delivery/partial.png"]}`, `{"status":"failed","error":"nsfw"}`, `{"status":"succeeded","output":["http://evil/x.png"]}`, `{"status":"succeeded","output":[]}`} {
		answer = bad
		if w := draw(`{"model":"public","prompt":"x"}`); w.Code != 502 {
			t.Errorf("%s: %d %s", bad, w.Code, w.Body.String())
		}
	}
	// What Replicate cannot do is refused before the call.
	got.path = ""
	for body, want := range map[string]string{
		`{"model":"public","prompt":"x","n":5}`:                        "n is 1-4",
		`{"model":"public","prompt":"x","response_format":"b64_json"}`: "does not fetch",
		`{"model":"public","prompt":"x","size":"256x256"}`:             "size is",
		`{"model":"public","prompt":"x","style":"vivid"}`:              "quality and style",
		`{"model":"public","prompt":" "}`:                              "prompt is",
	} {
		if w := draw(body); w.Code != 422 || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
	c.Models[0].Targets[0].Model = "flux-schnell"
	if w := draw(`{"model":"public","prompt":"x"}`); w.Code != 422 || !strings.Contains(w.Body.String(), "owner/name") {
		t.Errorf("model without owner %d %s", w.Code, w.Body.String())
	}
	if got.path != "" {
		t.Fatal("a refused request reached Replicate")
	}
}

func TestReplicateConfig(t *testing.T) {
	s := fixture(t, "https://api.replicate.com")
	c, err := cloneConfig(s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	c.Providers[0].Protocol, c.Providers[0].Auth = "replicate", nil
	c.Models[0].Capabilities = []string{"images"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.Models[0].Capabilities = []string{"chat"}
	if err := c.Validate(); err == nil {
		t.Fatal("chat on Replicate accepted")
	}
	if p, ok := config.LookupProviderPreset("replicate"); !ok || p.Protocol != "replicate" || p.KeyEnv != "REPLICATE_API_TOKEN" {
		t.Fatalf("preset %+v", p)
	}
}
