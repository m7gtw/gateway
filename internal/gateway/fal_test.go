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

func TestFalImages(t *testing.T) {
	var got struct {
		path, auth string
		body       map[string]any
	}
	answer := `{"images":[{"url":"https://v3.fal.media/files/a.png","width":1024,"height":576}],"seed":1}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.path, got.auth, got.body = r.URL.Path, r.Header.Get("Authorization"), nil
		raw, _ := io.ReadAll(r.Body)
		json.Unmarshal(raw, &got.body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, answer)
	}))
	defer upstream.Close()
	t.Setenv("TEST_FAL_KEY", "fal-secret")
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	c.Providers[0].Protocol, c.Providers[0].APIKeyEnv, c.Providers[0].Auth = "fal", "TEST_FAL_KEY", nil
	c.Models[0].Capabilities = []string{"images"}
	c.Models[0].Targets[0].Model = "fal-ai/flux/schnell"
	addTestMediaPrices(c, "a", "per_image", "fal-ai/flux/schnell", "flux")
	draw := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	w := draw(`{"model":"public","prompt":"a lighthouse","n":2,"size":"1792x1024"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"url":"https://v3.fal.media/files/a.png"`) {
		t.Fatalf("images %d %s", w.Code, w.Body.String())
	}
	if got.path != "/fal-ai/flux/schnell" || got.auth != "Key fal-secret" || got.body["prompt"] != "a lighthouse" || got.body["image_size"] != "landscape_16_9" || got.body["num_images"] != 2.0 {
		t.Fatalf("upstream %+v", got)
	}
	for _, bad := range []string{`{"images":[]}`, `{"images":[{"url":"http://evil/x.png"}]}`, `{"detail":"x"}`} {
		answer = bad
		if w := draw(`{"model":"public","prompt":"x"}`); w.Code != 502 {
			t.Errorf("%s: %d %s", bad, w.Code, w.Body.String())
		}
	}
	got.path = ""
	for body, want := range map[string]string{
		`{"model":"public","prompt":"x","n":5}`:                        "n is 1-4",
		`{"model":"public","prompt":"x","response_format":"b64_json"}`: "does not fetch",
		`{"model":"public","prompt":"x","size":"256x256"}`:             "size is",
		`{"model":"public","prompt":"x","quality":"hd"}`:               "quality and style",
		`{"model":"public","prompt":""}`:                               "prompt is",
	} {
		if w := draw(body); w.Code != 422 || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
	c.Models[0].Targets[0].Model = "flux"
	if w := draw(`{"model":"public","prompt":"x"}`); w.Code != 422 || !strings.Contains(w.Body.String(), "model path") {
		t.Errorf("bare model %d %s", w.Code, w.Body.String())
	}
	if got.path != "" {
		t.Fatal("a refused request reached Fal")
	}
}

func TestFalConfig(t *testing.T) {
	s := fixture(t, "https://fal.run")
	c, err := cloneConfig(s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	c.Providers[0].Protocol, c.Providers[0].Auth = "fal", nil
	c.Models[0].Capabilities = []string{"images"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.Models[0].Capabilities = []string{"chat"}
	if err := c.Validate(); err == nil {
		t.Fatal("chat on Fal accepted")
	}
	if p, ok := config.LookupProviderPreset("fal"); !ok || p.Protocol != "fal" || p.KeyEnv != "FAL_AI_API_KEY" {
		t.Fatalf("preset %+v", p)
	}
}
