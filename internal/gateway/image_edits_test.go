package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Gpt-image-2.6-flare serves /v1/images/generations and
// /v1/images/edits only (official model page). The edit route takes the
// documented JSON body or the classic multipart upload, refuses file_id
// references, and is priced like a generation of the same model.

const flareRow = `{"cache_read_input_image_token_cost":2e-06,"cache_read_input_token_cost":1.25e-06,"input_cost_per_image_token":8e-06,"input_cost_per_token":5e-06,"mode":"image_generation","output_cost_per_image_token":3e-05}`

// flareUsage is an edit answer's usage: 50 text and 1,000 image input
// tokens, 2,000 image output tokens. At $5/$8/$30 per million that is
// 0.00025 + 0.008 + 0.06 = 0.06825.
const flareUsage = `{"input_tokens":1050,"input_tokens_details":{"text_tokens":50,"image_tokens":1000},"output_tokens":2000,"total_tokens":3050}`

func editMultipart(t *testing.T, fields map[string]string, files map[string][]byte) (string, []byte) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, v := range fields {
		w.WriteField(k, v)
	}
	for name, data := range files {
		field := strings.SplitN(name, "#", 2)[0]
		part, _ := w.CreateFormFile(field, "in.png")
		part.Write(data)
	}
	w.Close()
	return w.FormDataContentType(), buf.Bytes()
}

func TestParseImageEdit(t *testing.T) {
	png := "data:image/png;base64,iVBORw0KGgo="
	for name, tc := range map[string]struct {
		body, want string
		images     int
	}{
		"one data url":        {`{"model":"m","prompt":"p","images":[{"image_url":"` + png + `"}]}`, "", 1},
		"https url":           {`{"model":"m","prompt":"p","images":[{"image_url":"https://example.org/a.png"}]}`, "", 1},
		"mask":                {`{"model":"m","prompt":"p","images":[{"image_url":"` + png + `"}],"mask":{"image_url":"` + png + `"}}`, "", 1},
		"file id image":       {`{"model":"m","prompt":"p","images":[{"file_id":"file-abc"}]}`, "file_id_unsupported", 0},
		"file id mask":        {`{"model":"m","prompt":"p","images":[{"image_url":"` + png + `"}],"mask":{"file_id":"file-abc"}}`, "file_id_unsupported", 0},
		"file id and url":     {`{"model":"m","prompt":"p","images":[{"image_url":"` + png + `","file_id":"f"}]}`, "file_id_unsupported", 0},
		"plain http":          {`{"model":"m","prompt":"p","images":[{"image_url":"http://example.org/a.png"}]}`, "invalid_images", 0},
		"no images":           {`{"model":"m","prompt":"p","images":[]}`, "invalid_images", 0},
		"legacy image field":  {`{"model":"m","prompt":"p","image":"x"}`, "invalid_images", 0},
		"markup with mask":    {`{"model":"m","prompt":"p","images":[{"image_url":"` + png + `"}],"mask":{"image_url":"` + png + `"},"markup":{"image_url":"` + png + `"}}`, "markup_with_mask", 0},
		"seventeen images":    {`{"model":"m","prompt":"p","images":[` + strings.TrimSuffix(strings.Repeat(`{"image_url":"`+png+`"},`, 17), ",") + `]}`, "too_many_images", 0},
		"not an object array": {`{"model":"m","prompt":"p","images":{"image_url":"x"}}`, "invalid_images", 0},
	} {
		edit, reason := parseImageEdit([]byte(tc.body), "application/json")
		if reason != tc.want || (tc.want == "" && edit.images != tc.images) {
			t.Errorf("%s: reason %q images %d", name, reason, edit.images)
		}
	}
	ct, body := editMultipart(t, map[string]string{"model": "m", "prompt": "p", "n": "2", "stream": "false"}, map[string][]byte{"image[]#1": []byte("a"), "image[]#2": []byte("bb"), "mask": []byte("c")})
	edit, reason := parseImageEdit(body, ct)
	if reason != "" || edit.images != 2 || !edit.mask || string(edit.fields["n"]) != "2" || string(edit.fields["stream"]) != "false" || string(edit.fields["prompt"]) != `"p"` {
		t.Fatalf("multipart: %q %+v", reason, edit)
	}
	for name, tc := range map[string]struct {
		fields map[string]string
		files  map[string][]byte
		want   string
	}{
		"file id field":  {map[string]string{"model": "m", "file_id": "file-abc"}, map[string][]byte{"image": []byte("a")}, "file_id_unsupported"},
		"no image":       {map[string]string{"model": "m"}, nil, "invalid_images"},
		"empty image":    {map[string]string{"model": "m"}, map[string][]byte{"image": {}}, "invalid_images"},
		"unknown file":   {map[string]string{"model": "m"}, map[string][]byte{"image": []byte("a"), "other": []byte("b")}, "invalid_request"},
		"mask + markup":  {map[string]string{"model": "m"}, map[string][]byte{"image": []byte("a"), "mask": []byte("b"), "markup": []byte("c")}, "markup_with_mask"},
		"oversize field": {map[string]string{"model": "m", "prompt": strings.Repeat("x", imageEditFieldLimit+1)}, map[string][]byte{"image": []byte("a")}, "invalid_request"},
	} {
		ct, body := editMultipart(t, tc.fields, tc.files)
		if _, reason := parseImageEdit(body, ct); reason != tc.want {
			t.Errorf("%s: %q", name, reason)
		}
	}
	// A repeated scalar option is refused: which copy the provider keeps
	// is not documented.
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	w.WriteField("model", "m")
	w.WriteField("n", "1")
	w.WriteField("n", "10")
	part, _ := w.CreateFormFile("image", "a.png")
	part.Write([]byte("a"))
	w.Close()
	if _, reason := parseImageEdit(buf.Bytes(), w.FormDataContentType()); reason != "invalid_request" {
		t.Fatalf("repeated field: %q", reason)
	}
	// Regressions: a part the provider could read under another name,
	// a reference in a text field, and a reference spelled in another case.
	raw := func(headers, value string) []byte {
		return []byte("--X\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\nm\r\n--X\r\nContent-Disposition: form-data; name=\"image\"; filename=\"a.png\"\r\n\r\nPNG\r\n--X\r\n" + headers + "\r\n\r\n" + value + "\r\n--X--\r\n")
	}
	for name, tc := range map[string]struct{ body []byte }{
		"two dispositions": {raw("Content-Disposition: form-data; name=\"user\"\r\nContent-Disposition: form-data; name=\"model\"", "other")},
		"rfc 2231 name":    {raw("Content-Disposition: form-data; name=\"x\"; name*=UTF-8''background", "auto")},
		"escaped name":     {raw(`Content-Disposition: form-data; name="fi\le_id"`, "f")},
		"text mask":        {raw(`Content-Disposition: form-data; name="mask"`, `{"file_id":"file-other"}`)},
		"text images":      {raw(`Content-Disposition: form-data; name="images"`, `[{"file_id":"file-other"}]`)},
		"text image":       {raw(`Content-Disposition: form-data; name="image"`, "file-abc")},
		"upper file id":    {raw(`Content-Disposition: form-data; name="FILE_ID"`, "f")},
		"quoted printable": {raw("Content-Disposition: form-data; name=\"prompt\"\r\nContent-Transfer-Encoding: quoted-printable", "a=3Db")},
	} {
		if _, reason := parseImageEdit(tc.body, "multipart/form-data; boundary=X"); reason == "" {
			t.Errorf("%s accepted", name)
		}
	}
	for name, body := range map[string]string{
		"capital mask":    `{"model":"m","prompt":"p","images":[{"image_url":"` + png + `"}],"Mask":{"image_url":"` + png + `"}}`,
		"upper images":    `{"model":"m","prompt":"p","images":[{"image_url":"` + png + `"}],"IMAGES":[{"image_url":"` + png + `"}]}`,
		"nested file id":  `{"model":"m","prompt":"p","images":[{"image_url":"` + png + `"}],"extra":{"deep":[{"File_Id":"f"}]}}`,
		"escaped file id": `{"model":"m","prompt":"p","images":[{"image_url":"` + png + `"}],"x":{"file_id":"f"}}`,
	} {
		if _, reason := parseImageEdit([]byte(body), "application/json"); reason == "" {
			t.Errorf("%s accepted", name)
		}
	}
	// A prompt that mentions file_id is text, not a reference.
	if _, reason := parseImageEdit([]byte(`{"model":"m","prompt":"what is a file_id","images":[{"image_url":"`+png+`"}]}`), "application/json"); reason != "" {
		t.Fatalf("prompt text refused: %q", reason)
	}
}

func TestImageEditPricingCapability(t *testing.T) {
	both := config.Model{Capabilities: []string{"images", "image_edits"}}
	edits := config.Model{Capabilities: []string{"image_edits"}}
	mixed := config.Model{Capabilities: []string{"image_edits", "chat"}}
	if mediaCapability(both) != "images" || mediaCapability(edits) != "images" || mediaCapability(mixed) != "" {
		t.Fatalf("%q %q %q", mediaCapability(both), mediaCapability(edits), mediaCapability(mixed))
	}
	if !config.InferenceEnabled(map[string]bool{"image_generation": true}, "image_edits") || config.InferenceEnabled(map[string]bool{}, "image_edits") {
		t.Fatal("image_edits must follow image_generation")
	}
	feeds := map[string]pricingFeed{"cost_map": {snapshot: catalogSnapshot{Source: "cost_map", SourceURL: catalogURLs["cost_map"], FetchedAt: time.Now(), Models: []catalogModel{{ID: "gpt-image-2.6-flare", Source: "cost_map", Provider: "openai", Mode: "image_generation", Pricing: json.RawMessage(flareRow)}}}}}
	c := imageTokenConfig()
	c.Models = []config.Model{{ID: "flare", Capabilities: []string{"images", "image_edits"}, Targets: []config.Target{{Provider: "openai", Model: "gpt-image-2.6-flare"}}}}
	prices := resolvePrices(c, feeds, time.Now())
	if len(prices) != 1 || prices[0].Unit != store.ImageTokenUnit || prices[0].ImageTokens == nil || *prices[0].ImageTokens != (imageTokenPrices{TextInputPerMillion: "5", ImageInputPerMillion: "8", ImageOutputPerMillion: "30"}) {
		t.Fatalf("flare prices %+v", prices)
	}
}

type editUpstream struct {
	requests                     int
	path, model, contentType     string
	usage                        string
	sawImage, sawMask, sawPrompt bool
}

func flareGateway(t *testing.T, u *editUpstream) (*Server, *httptest.Server) {
	t.Helper()
	big := strings.Repeat("iVBORw0KGgo+/=", 20000)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.requests++
		u.path, u.contentType = r.URL.Path, r.Header.Get("Content-Type")
		raw, _ := io.ReadAll(r.Body)
		if strings.HasPrefix(u.contentType, "multipart/") {
			r.Body = io.NopCloser(bytes.NewReader(raw))
			if r.ParseMultipartForm(8<<20) == nil {
				u.model = r.FormValue("model")
				u.sawPrompt = r.FormValue("prompt") == "a kite"
				u.sawImage = len(r.MultipartForm.File["image[]"]) == 2
				u.sawMask = len(r.MultipartForm.File["mask"]) == 1
			}
		} else {
			var body struct {
				Model  string `json:"model"`
				Prompt string `json:"prompt"`
				Images []any  `json:"images"`
			}
			json.Unmarshal(raw, &body)
			u.model, u.sawPrompt, u.sawImage = body.Model, body.Prompt == "a kite", len(body.Images) == 1
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, imageAnswer(big, u.usage))
	}))
	t.Cleanup(upstream.Close)
	s := fixture(t, upstream.URL)
	editLiveConfig(s, func(c *config.Config) {
		openai, _ := config.LookupProviderPreset("openai")
		c.Providers[0].Preset, c.Providers[0].Protocol, c.Providers[0].BaseURL = "openai", openai.Protocol, openai.BaseURL
		c.Models[0].Capabilities = []string{"images", "image_edits"}
		c.Models[0].Targets = []config.Target{{Provider: c.Providers[0].ID, Model: "gpt-image-2.6-flare"}}
		for _, f := range []string{"usage_valuation", "usage_analytics", "automatic_price_catalog", "external_model_catalog", "price_source_cost_map", "image_token_pricing"} {
			c.Features[f] = true
		}
		c.Server.ResponseHeaders = config.ResponseHeaders{Cost: true}
	})
	target, _ := url.Parse(upstream.URL)
	s.client = &http.Client{Transport: rewriteHost{target}}
	s.catalogMu.Lock()
	s.catalogCache["cost_map"] = catalogSnapshot{Source: "cost_map", SourceURL: catalogURLs["cost_map"], FetchedAt: time.Now(), Models: []catalogModel{{ID: "gpt-image-2.6-flare", Source: "cost_map", Provider: "openai", Mode: "image_generation", Pricing: json.RawMessage(flareRow)}}}
	s.catalogMu.Unlock()
	gateway := httptest.NewServer(s.Handler())
	t.Cleanup(gateway.Close)
	return s, gateway
}

func postEdit(t *testing.T, gateway *httptest.Server, token, contentType string, body []byte) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", gateway.URL+"/v1/images/edits", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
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

func TestImageEditsThroughTheGateway(t *testing.T) {
	up := &editUpstream{usage: flareUsage}
	s, gateway := flareGateway(t, up)
	jsonBody := []byte(`{"model":"public","prompt":"a kite","images":[{"image_url":"data:image/png;base64,iVBORw0KGgo="}],"size":"1024x1024","quality":"high"}`)
	status, cost, body := postEdit(t, gateway, testToken, "application/json", jsonBody)
	if status != 200 || cost != "0.06825" || up.path != "/v1/images/edits" || up.model != "gpt-image-2.6-flare" || !up.sawPrompt || !up.sawImage || !strings.HasPrefix(up.contentType, "application/json") || len(body) < 200000 {
		t.Fatalf("json edit: %d cost %q upstream %+v", status, cost, up)
	}
	ct, mp := editMultipart(t, map[string]string{"model": "public", "prompt": "a kite", "size": "1024x1024"}, map[string][]byte{"image[]#1": []byte("png-1"), "image[]#2": []byte("png-2"), "mask": []byte("mask")})
	status, cost, _ = postEdit(t, gateway, testToken, ct, mp)
	if status != 200 || cost != "0.06825" || up.model != "gpt-image-2.6-flare" || !up.sawImage || !up.sawMask || !up.sawPrompt || !strings.HasPrefix(up.contentType, "multipart/form-data") {
		t.Fatalf("multipart edit: %d cost %q upstream %+v", status, cost, up)
	}
	// The stream profile lacks a supported usage measurement. The
	// estimate uses the two prompt tokens at $5 per million.
	ct, mp = editMultipart(t, map[string]string{"model": "public", "prompt": "a kite", "stream": "true"}, map[string][]byte{"image": []byte("png")})
	if status, cost, _ = postEdit(t, gateway, testToken, ct, mp); status != 200 || cost != "0.00001" {
		t.Fatalf("stream edit estimate: %d %q", status, cost)
	}

	// Refusals spend no provider call.
	before := up.requests
	for name, tc := range map[string]struct {
		body   string
		status int
		code   string
	}{
		"file id":          {`{"model":"public","prompt":"p","images":[{"file_id":"file-other-team"}]}`, 422, "file_id_unsupported"},
		"markup with mask": {`{"model":"public","prompt":"p","images":[{"image_url":"data:image/png;base64,AA=="}],"mask":{"image_url":"data:image/png;base64,AA=="},"markup":{"image_url":"data:image/png;base64,AA=="}}`, 400, "invalid_image_edit"},
		"no image":         {`{"model":"public","prompt":"p"}`, 400, "invalid_image_edit"},
	} {
		status, _, body := postEdit(t, gateway, testToken, "application/json", []byte(tc.body))
		if status != tc.status || !strings.Contains(body, tc.code) {
			t.Errorf("%s: %d %s", name, status, body)
		}
	}
	// The route scope: a key allowed route:images only cannot edit.
	editLiveConfig(s, func(c *config.Config) { c.Keys[0].Scopes = []string{"route:images"} })
	if status, _, body := postEdit(t, gateway, testToken, "application/json", jsonBody); status != 403 || !strings.Contains(body, "scope") {
		t.Errorf("route:images edited: %d %s", status, body)
	}
	editLiveConfig(s, func(c *config.Config) { c.Keys[0].Scopes = []string{"route:image_edits"} })
	if status, _, _ := postEdit(t, gateway, testToken, "application/json", jsonBody); status != 200 {
		t.Errorf("route:image_edits refused: %d", status)
	}
	// An alias without the capability, and the operation switch.
	editLiveConfig(s, func(c *config.Config) { c.Models[0].Capabilities = []string{"images"} })
	if status, _, body := postEdit(t, gateway, testToken, "application/json", jsonBody); status != 422 || !strings.Contains(body, "capability_unsupported") {
		t.Errorf("edit without capability: %d %s", status, body)
	}
	editLiveConfig(s, func(c *config.Config) {
		c.Models[0].Capabilities = []string{"images", "image_edits"}
		c.Features["image_generation"] = false
	})
	if status, _, _ := postEdit(t, gateway, testToken, "application/json", jsonBody); status != 404 && status != 403 {
		t.Errorf("edit with image_generation off: %d", status)
	}
	if up.requests != before+1 {
		t.Fatalf("refused requests reached the provider: %d", up.requests-before)
	}
}

// FuzzMultipartForms feeds arbitrary bodies and boundaries to the two
// multipart readers of the inference routes. The image edit reader never
// panics and, when it accepts a form, counts between one and sixteen
// non-empty images and turns every text field into a JSON value. The model
// rewriter never panics and, when it succeeds, writes a form that reads back
// part for part: the same names and contents, with every model field
// replaced by the alias's upstream model.
func FuzzMultipartForms(f *testing.F) {
	form := func(fields ...[3]string) ([]byte, string) {
		var b bytes.Buffer
		w := multipart.NewWriter(&b)
		for _, field := range fields {
			if field[1] != "" {
				part, _ := w.CreateFormFile(field[0], field[1])
				_, _ = part.Write([]byte(field[2]))
			} else {
				_ = w.WriteField(field[0], field[2])
			}
		}
		_ = w.Close()
		return b.Bytes(), w.Boundary()
	}
	for _, fields := range [][][3]string{
		{{"model", "", "public"}, {"prompt", "", "a red fox"}, {"image", "fox.png", "\x89PNG"}},
		{{"model", "", "public"}, {"image[]", "a.png", "1"}, {"image[]", "b.png", "2"}, {"mask", "m.png", "3"}, {"n", "", "2"}, {"stream", "", "true"}},
		{{"file", "audio.mp3", "ID3"}, {"model", "", "whisper"}, {"model", "", "again"}},
		{{"image", "", "not a file"}},
	} {
		body, boundary := form(fields...)
		f.Add(body, boundary)
	}
	f.Add([]byte("--b\r\nContent-Disposition: form-data; name=\"model\"\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\npub=\r\nlic\r\n--b--\r\n"), "b")
	f.Fuzz(func(t *testing.T, body []byte, boundary string) {
		edit, code := parseImageEditMultipart(body, boundary)
		if code == "" {
			if edit.images < 1 || edit.images > imageEditMaxImages || len(edit.imageBytes) != edit.images || edit.mask && edit.markup {
				t.Fatalf("accepted %d images (%v), mask %v, markup %v", edit.images, edit.imageBytes, edit.mask, edit.markup)
			}
			for _, n := range edit.imageBytes {
				if n <= 0 {
					t.Fatalf("accepted an empty image: %v", edit.imageBytes)
				}
			}
			for name, value := range edit.fields {
				if !json.Valid(value) {
					t.Fatalf("field %q became %q, not JSON", name, value)
				}
			}
		}
		// A boundary a quoted parameter cannot carry never reaches the
		// rewriter: the media type would not parse.
		if strings.ContainsAny(boundary, "\"\\\r\n") {
			return
		}
		contentType := `multipart/form-data; boundary="` + boundary + `"`
		out, outType, err := rewriteMultipart(body, contentType, "upstream-model")
		if err != nil {
			return
		}
		type part struct{ name, content string }
		read := func(payload []byte, contentType string) []part {
			_, params, err := mime.ParseMediaType(contentType)
			if err != nil {
				t.Fatalf("content type %q: %v", contentType, err)
			}
			var parts []part
			r := multipart.NewReader(bytes.NewReader(payload), params["boundary"])
			for {
				p, err := r.NextPart()
				if err == io.EOF {
					return parts
				}
				if err != nil {
					t.Fatalf("reading back: %v", err)
				}
				content, err := io.ReadAll(p)
				if err != nil {
					t.Fatalf("reading back a part: %v", err)
				}
				parts = append(parts, part{p.FormName(), string(content)})
			}
		}
		in, rewritten := read(body, contentType), read(out, outType)
		if len(in) != len(rewritten) {
			t.Fatalf("%d parts became %d", len(in), len(rewritten))
		}
		for i := range in {
			want := in[i]
			if want.name == "model" {
				want.content = "upstream-model"
			}
			if rewritten[i] != want {
				t.Fatalf("part %d: %+v became %+v", i, in[i], rewritten[i])
			}
		}
	})
}
