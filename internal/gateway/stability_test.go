package gateway

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestStabilityImages(t *testing.T) {
	var got struct {
		path, auth string
		fields     map[string]string
	}
	finish, ctype := "", "image/png"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.path, got.auth, got.fields = r.URL.Path, r.Header.Get("Authorization"), map[string]string{}
		_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		mr := multipart.NewReader(r.Body, params["boundary"])
		for {
			part, err := mr.NextPart()
			if err != nil {
				break
			}
			v, _ := io.ReadAll(part)
			got.fields[part.FormName()] = string(v)
		}
		if finish != "" {
			w.Header().Set("Finish-Reason", finish)
		}
		w.Header().Set("Content-Type", ctype)
		w.Write([]byte("\x89PNG-fake"))
	}))
	defer upstream.Close()
	t.Setenv("TEST_STABILITY_KEY", "sk-stability")
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	c.Providers[0].Protocol, c.Providers[0].APIKeyEnv, c.Providers[0].Auth = "stability", "TEST_STABILITY_KEY", nil
	c.Models[0].Capabilities = []string{"images"}
	c.Models[0].Targets[0].Model = "core"
	addTestMediaPrices(c, "a", "per_image", "core", "sd3.5-large", "dall-e-3")
	draw := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	w := draw(`{"model":"public","prompt":"a lighthouse at dusk","size":"1792x1024","response_format":"b64_json"}`)
	var out struct {
		Created int64 `json:"created"`
		Data    []struct {
			B64          string `json:"b64_json"`
			FinishReason string `json:"finish_reason"`
		} `json:"data"`
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 200 || out.Created == 0 || len(out.Data) != 1 || out.Data[0].B64 != base64.StdEncoding.EncodeToString([]byte("\x89PNG-fake")) || out.Data[0].FinishReason != "" {
		t.Fatalf("image %d %s", w.Code, w.Body.String())
	}
	if got.path != "/v2beta/stable-image/generate/core" || got.auth != "Bearer sk-stability" || got.fields["prompt"] != "a lighthouse at dusk" || got.fields["aspect_ratio"] != "16:9" || got.fields["output_format"] != "png" || got.fields["model"] != "" {
		t.Fatalf("upstream %+v", got)
	}
	// SD3 models share /sd3 with a model field; a filtered image says so.
	c.Models[0].Targets[0].Model, finish = "sd3.5-large", "CONTENT_FILTERED"
	w = draw(`{"model":"public","prompt":"x"}`)
	json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 200 || got.path != "/v2beta/stable-image/generate/sd3" || got.fields["model"] != "sd3.5-large" || got.fields["aspect_ratio"] != "1:1" || out.Data[0].FinishReason != "content_filtered" {
		t.Fatalf("sd3 %d %s %+v", w.Code, w.Body.String(), got)
	}
	// What Stability cannot do is refused before the call.
	got.path, finish = "", ""
	for body, want := range map[string]string{
		`{"model":"public","prompt":"x","n":2}`:                   "n is 1",
		`{"model":"public","prompt":"x","response_format":"url"}`: "no URL",
		`{"model":"public","prompt":"x","size":"512x512"}`:        "size is",
		`{"model":"public","prompt":"x","quality":"hd"}`:          "quality and style",
		`{"model":"public","prompt":""}`:                          "prompt is",
	} {
		if w := draw(body); w.Code != 422 || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
	c.Models[0].Targets[0].Model = "dall-e-3"
	if w := draw(`{"model":"public","prompt":"x"}`); w.Code != 422 || !strings.Contains(w.Body.String(), "core, ultra or an sd3") {
		t.Errorf("unknown model %d %s", w.Code, w.Body.String())
	}
	if got.path != "" {
		t.Fatal("a refused request reached Stability")
	}
	// A 200 that is not an image is an invalid answer, not an empty picture.
	c.Models[0].Targets[0].Model, ctype = "core", "application/json"
	if w := draw(`{"model":"public","prompt":"x"}`); w.Code != 502 {
		t.Fatalf("non-image answer %d %s", w.Code, w.Body.String())
	}
}

func TestStabilityConfig(t *testing.T) {
	s := fixture(t, "https://api.stability.ai")
	c, err := cloneConfig(s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	c.Providers[0].Protocol, c.Providers[0].Auth = "stability", nil
	c.Models[0].Capabilities = []string{"images"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.Models[0].Capabilities = []string{"chat"}
	if err := c.Validate(); err == nil {
		t.Fatal("chat on Stability accepted")
	}
	if p, ok := config.LookupProviderPreset("stability"); !ok || p.Protocol != "stability" {
		t.Fatalf("preset %+v", p)
	}
}
