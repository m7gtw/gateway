package gateway

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Seedream images on Volcengine Ark and BytePlus ModelArk. A
// generation passes through to /images/generations; an edit is rewritten
// into the same call with the images in the image member. No key for the
// provider exists here: the upstream is a fake that checks the exact
// request and answers in the documented shape.

const arkPNG = "\x89PNG\r\n\x1a\n-one"

// arkAnswer is a documented non-streaming answer: one image, and the usage
// Ark reports (2048x2048/256 output tokens).
const arkAnswer = `{"model":"seedream-4-5-251128","created":1764806400,"data":[{"url":"https://ark-content-generation-ap-southeast-1.tos-ap-southeast-1.bytepluses.com/seedream-4-5/a.jpeg","size":"2048x2048"}],"usage":{"generated_images":1,"output_tokens":16384,"total_tokens":16384}}`

// arkGroupAnswer is a sequential generation where one image of three was
// refused: only the two delivered are billed.
const arkGroupAnswer = `{"model":"seedream-4-5-251128","created":1764806400,"data":[{"b64_json":"aW1hZ2UtMQ==","size":"2048x2048"},{"error":{"code":"OutputImageSensitiveContentDetected","message":"The request failed because the output image may contain sensitive information."}},{"b64_json":"aW1hZ2UtMw==","size":"2048x2048"}],"usage":{"generated_images":2,"output_tokens":32768,"total_tokens":32768}}`

type arkUpstream struct {
	sync.Mutex
	requests                  int
	method, path, auth, ctype string
	body                      map[string]json.RawMessage
	status                    int
	answer                    string
}

func arkGateway(t *testing.T, preset string) (*arkUpstream, *httptest.Server, *Server) {
	t.Helper()
	up := &arkUpstream{status: 200, answer: arkAnswer}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		up.Lock()
		defer up.Unlock()
		up.requests++
		up.method, up.path, up.auth, up.ctype = r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type")
		up.body = nil
		_ = json.Unmarshal(raw, &up.body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(up.status)
		io.WriteString(w, up.answer)
	}))
	t.Cleanup(upstream.Close)
	t.Setenv("TEST_ARK_API_KEY", "ark-test-key")
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	c.Providers[0].Preset, c.Providers[0].Protocol, c.Providers[0].BaseURL = preset, "openai", upstream.URL+"/api/v3"
	c.Providers[0].APIKeyEnv, c.Providers[0].Auth = "TEST_ARK_API_KEY", nil
	c.Models[0].Capabilities = []string{"images", "image_edits"}
	c.Models[0].Targets = []config.Target{{Provider: c.Providers[0].ID, Model: "seedream-4-5-251128"}}
	c.Features["usage_valuation"], c.Features["manual_price_catalog"] = true, true
	c.Server.ResponseHeaders = config.ResponseHeaders{Cost: true}
	c.PriceBook = []config.ManualPrice{{ProviderID: c.Providers[0].ID, ModelID: "seedream-4-5-251128", Unit: "per_image", UnitPrice: "0.04", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://docs.byteplus.com/en/docs/ModelArk/1544106"}}
	gateway := httptest.NewServer(s.Handler())
	t.Cleanup(gateway.Close)
	return up, gateway, s
}

func arkPost(t *testing.T, gateway *httptest.Server, route, contentType string, body []byte) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", gateway.URL+route, strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", contentType)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	cost := resp.Header.Get(costHeader)
	if cost == "" {
		cost = resp.Trailer.Get(costHeader)
	}
	return resp.StatusCode, cost, string(raw)
}

func (u *arkUpstream) text(t *testing.T, field string) string {
	t.Helper()
	var s string
	if err := json.Unmarshal(u.body[field], &s); err != nil {
		t.Fatalf("upstream %s is not a string: %s", field, u.body[field])
	}
	return s
}

// sent checks the call every Ark image request makes.
func (u *arkUpstream) sent(t *testing.T, name string) {
	t.Helper()
	if u.method != "POST" || u.path != "/api/v3/images/generations" || u.auth != "Bearer ark-test-key" || !strings.HasPrefix(u.ctype, "application/json") || u.text(t, "model") != "seedream-4-5-251128" {
		t.Fatalf("%s: upstream got %s %s auth %q type %q body %s", name, u.method, u.path, u.auth, u.ctype, u.body)
	}
}

func TestArkImageGenerationThroughTheGateway(t *testing.T) {
	up, gateway, _ := arkGateway(t, "byteplus")
	status, cost, body := arkPost(t, gateway, "/v1/images/generations", "application/json", []byte(`{"model":"public","prompt":"a lighthouse at dawn","size":"2K","response_format":"url","watermark":false,"sequential_image_generation":"disabled","image":["https://example.org/ref.png"]}`))
	if status != 200 || cost != "0.04" || body != arkAnswer {
		t.Fatalf("generation: %d cost %q body %s", status, cost, body)
	}
	up.sent(t, "generation")
	if up.text(t, "prompt") != "a lighthouse at dawn" || up.text(t, "size") != "2K" || up.text(t, "response_format") != "url" || string(up.body["watermark"]) != "false" || up.text(t, "sequential_image_generation") != "disabled" || string(up.body["image"]) != `["https://example.org/ref.png"]` {
		t.Fatalf("generation fields: %s", up.body)
	}

	// A group answer bills the images delivered, not the one refused.
	up.answer = arkGroupAnswer
	status, cost, body = arkPost(t, gateway, "/v1/images/generations", "application/json", []byte(`{"model":"public","prompt":"three frames","response_format":"b64_json","sequential_image_generation":"auto","sequential_image_generation_options":{"max_images":3}}`))
	if status != 200 || cost != "0.08" || body != arkGroupAnswer || string(up.body["sequential_image_generation_options"]) != `{"max_images":3}` {
		t.Fatalf("group: %d cost %q upstream %s", status, cost, up.body)
	}

	// A b64_json answer is far past the usage capture (a real 1K image is
	// about 280 KiB): it is still priced, by the images it delivered.
	up.answer = `{"model":"seedream-4-5-251128","created":1764806400,"data":[{"b64_json":"` + strings.Repeat("A", 300<<10) + `","size":"1024x1024"}],"usage":{"generated_images":1,"output_tokens":3888,"total_tokens":3888}}`
	if status, cost, _ = arkPost(t, gateway, "/v1/images/generations", "application/json", []byte(`{"model":"public","prompt":"p","response_format":"b64_json"}`)); status != 200 || cost != "0.04" {
		t.Fatalf("large b64_json answer: %d cost %q", status, cost)
	}
	// A streamed generation is priced by the count of its completed event.
	up.answer = "event: image_generation.partial_succeeded\ndata: {\"type\":\"image_generation.partial_succeeded\",\"image_index\":0,\"url\":\"https://x/a.jpeg\"}\n\nevent: image_generation.completed\ndata: {\"type\":\"image_generation.completed\",\"usage\":{\"generated_images\":1,\"output_tokens\":4096}}\n\ndata: [DONE]\n\n"
	if status, cost, _ = arkPost(t, gateway, "/v1/images/generations", "application/json", []byte(`{"model":"public","prompt":"p","stream":true}`)); status != 200 || cost != "0.04" {
		t.Fatalf("streamed generation: %d cost %q", status, cost)
	}

	// Ark's refusals reach the client with their status and zero cost.
	up.status, up.answer = 400, `{"error":{"code":"InvalidParameter","message":"The parameter size specified in the request is not valid.","param":"size","type":"BadRequest"}}`
	status, cost, body = arkPost(t, gateway, "/v1/images/generations", "application/json", []byte(`{"model":"public","prompt":"p","size":"512x512"}`))
	if status != 400 || cost != "0" || !strings.Contains(body, "InvalidParameter") || up.text(t, "size") != "512x512" {
		t.Fatalf("upstream error: %d cost %q body %s", status, cost, body)
	}
	up.status, up.answer = 429, `{"error":{"code":"RateLimitExceeded.EndpointIPMExceeded","message":"The request failed because the endpoint has exceeded the IPM limit.","type":"TooManyRequests"}}`
	if status, cost, _ = arkPost(t, gateway, "/v1/images/generations", "application/json", []byte(`{"model":"public","prompt":"p"}`)); status != 429 || cost != "0" {
		t.Fatalf("rate limit: %d cost %q", status, cost)
	}
}

func TestArkImageEditsThroughTheGateway(t *testing.T) {
	for _, preset := range []string{"byteplus", "volcengine"} {
		up, gateway, _ := arkGateway(t, preset)
		png := "data:image/png;base64,iVBORw0KGgo="
		status, cost, body := arkPost(t, gateway, "/v1/images/edits", "application/json", []byte(`{"model":"public","prompt":"make the sky orange","images":[{"image_url":"`+png+`"}],"size":"2K","watermark":false}`))
		if status != 200 || cost != "0.04" || body != arkAnswer {
			t.Fatalf("%s json edit: %d cost %q body %s", preset, status, cost, body)
		}
		up.sent(t, preset+" json edit")
		if _, kept := up.body["images"]; kept || up.text(t, "image") != png || up.text(t, "prompt") != "make the sky orange" || up.text(t, "size") != "2K" || string(up.body["watermark"]) != "false" {
			t.Fatalf("%s json edit fields: %s", preset, up.body)
		}

		// One uploaded file becomes one data URL; the form's text options
		// take the JSON types Ark documents.
		ct, mp := editMultipart(t, map[string]string{"model": "public", "prompt": "blend them", "watermark": "false", "n": "1"}, map[string][]byte{"image": []byte(arkPNG)})
		status, cost, _ = arkPost(t, gateway, "/v1/images/edits", ct, mp)
		one := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte(arkPNG))
		if status != 200 || cost != "0.04" || up.text(t, "image") != one || string(up.body["watermark"]) != "false" || up.body["n"] != nil {
			t.Fatalf("%s multipart edit: %d cost %q upstream %s", preset, status, cost, up.body)
		}
		up.sent(t, preset+" multipart edit")
		// Two uploaded files become a list of two.
		jpeg := "\xff\xd8\xff\xe0-two"
		ct, mp = editMultipart(t, map[string]string{"model": "public", "prompt": "blend them"}, map[string][]byte{"image[]#1": []byte(arkPNG), "image[]#2": []byte(jpeg)})
		status, cost, _ = arkPost(t, gateway, "/v1/images/edits", ct, mp)
		var list []string
		_ = json.Unmarshal(up.body["image"], &list)
		two := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString([]byte(jpeg))
		if status != 200 || cost != "0.04" || len(list) != 2 || !(list[0] == one && list[1] == two || list[0] == two && list[1] == one) {
			t.Fatalf("%s two uploads: %d cost %q upstream %s", preset, status, cost, up.body)
		}

		// What Ark cannot do is refused before any call.
		before := up.requests
		for name, refused := range map[string]string{
			"mask":   `{"model":"public","prompt":"p","images":[{"image_url":"` + png + `"}],"mask":{"image_url":"` + png + `"}}`,
			"n":      `{"model":"public","prompt":"p","images":[{"image_url":"` + png + `"}],"n":2}`,
			"stream": `{"model":"public","prompt":"p","images":[{"image_url":"` + png + `"}],"stream":true}`,
		} {
			if status, cost, body = arkPost(t, gateway, "/v1/images/edits", "application/json", []byte(refused)); status != 422 || cost != "" || !strings.Contains(body, "unsupported_on_provider") {
				t.Fatalf("%s %s: %d %s", preset, name, status, body)
			}
		}
		ct, mp = editMultipart(t, map[string]string{"model": "public", "prompt": "p"}, map[string][]byte{"image": []byte("not an image")})
		if status, _, body = arkPost(t, gateway, "/v1/images/edits", ct, mp); status != 422 || !strings.Contains(body, "unsupported_on_provider") {
			t.Fatalf("%s unknown format: %d %s", preset, status, body)
		}
		var form bytes.Buffer
		writer := multipart.NewWriter(&form)
		_ = writer.WriteField("model", "public")
		_ = writer.WriteField("prompt", "p")
		part, _ := writer.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="image"; filename="a.svg"`}, "Content-Type": {"image/png"}})
		_, _ = part.Write([]byte(`<svg xmlns='http://www.w3.org/2000/svg'/>`))
		writer.Close()
		if status, _, body = arkPost(t, gateway, "/v1/images/edits", writer.FormDataContentType(), form.Bytes()); status != 422 || !strings.Contains(body, "unsupported_on_provider") {
			t.Fatalf("%s svg declared as png: %d %s", preset, status, body)
		}
		if up.requests != before {
			t.Fatalf("%s: a refused edit reached the provider", preset)
		}
	}
}

// Another openai-protocol connection keeps the Images API's own edit route.
func TestArkImageEditOnlyOnArkPresets(t *testing.T) {
	up, gateway, s := arkGateway(t, "byteplus")
	editLiveConfig(s, func(c *config.Config) { c.Providers[0].Preset = "" })
	edit := []byte(`{"model":"public","prompt":"p","images":[{"image_url":"data:image/png;base64,iVBORw0KGgo="}]}`)
	if status, _, body := arkPost(t, gateway, "/v1/images/edits", "application/json", edit); status != 200 || up.requests != 1 || up.path != "/api/v3/images/edits" || up.body["images"] == nil {
		t.Fatalf("plain connection: %d %s, upstream %s %s", status, body, up.path, up.body)
	}
	editLiveConfig(s, func(c *config.Config) { c.PriceBook = nil })
	if status, _, body := arkPost(t, gateway, "/v1/images/edits", "application/json", edit); status != 422 || !strings.Contains(body, "model_price_required") || up.requests != 1 {
		t.Fatalf("unpriced edit: %d after %d upstream calls: %s", status, up.requests, body)
	}
}

func TestPlanArkImageEdit(t *testing.T) {
	two, err := planArkImageEdit(map[string]json.RawMessage{
		"model": json.RawMessage(`"alias"`), "prompt": json.RawMessage(`"p"`), "n": json.RawMessage(`1`),
		"images": json.RawMessage(`[{"image_url":"https://example.org/a.png"},{"image_url":"data:image/jpeg;base64,AA=="}]`),
	}, nil, "application/json", "seedream-4-0-250828")
	if err != nil || string(two) != `{"image":["https://example.org/a.png","data:image/jpeg;base64,AA=="],"model":"seedream-4-0-250828","prompt":"p"}` {
		t.Fatalf("two images: %s %v", two, err)
	}
	if got := arkFieldJSON("sequential_image_generation_options", `{"max_images":4}`); string(got) != `{"max_images":4}` {
		t.Fatalf("options field: %s", got)
	}
	if got := arkFieldJSON("watermark", "no"); string(got) != `"no"` {
		t.Fatalf("watermark text: %s", got)
	}
	// A stream or a count under any spelling is refused, never forwarded.
	one := `[{"image_url":"https://example.org/a.png"}]`
	for _, field := range []string{`"stream":"true"`, `"stream":1`, `"Stream":true`, `"N":4`, `"n":"1"`, `"MASK":{"image_url":"https://example.org/m.png"}`} {
		var fields map[string]json.RawMessage
		_ = json.Unmarshal([]byte(`{"prompt":"p","images":`+one+`,`+field+`}`), &fields)
		if out, err := planArkImageEdit(fields, nil, "application/json", "m"); err == nil {
			t.Fatalf("%s was planned: %s", field, out)
		}
	}
	var quiet map[string]json.RawMessage
	_ = json.Unmarshal([]byte(`{"prompt":"p","images":`+one+`,"Stream":false,"N":1,"mask":null}`), &quiet)
	if out, err := planArkImageEdit(quiet, nil, "application/json", "m"); err != nil || string(out) != `{"image":"https://example.org/a.png","model":"m","prompt":"p"}` {
		t.Fatalf("defaults spelled out: %s %v", out, err)
	}
	if _, err := planArkImageEdit(map[string]json.RawMessage{"images": json.RawMessage(`[]`)}, nil, "application/json", "m"); err == nil {
		t.Fatal("an edit without an image was planned")
	}
}
