package gateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func tinyPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func imageMessages(urls ...string) json.RawMessage {
	parts := []any{map[string]any{"type": "text", "text": "what is this?"}}
	for _, u := range urls {
		parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{"url": u, "detail": "low"}})
	}
	b, _ := json.Marshal([]any{map[string]any{"role": "user", "content": parts}})
	return b
}

func encodeFor(t *testing.T, protocol string, refs bool, messages json.RawMessage) (map[string]any, error) {
	t.Helper()
	body := map[string]json.RawMessage{"messages": messages}
	opts := imageOptions{refs: refs, protocol: protocol, prefixes: []string{"gs://bucket/", "s3://bucket/"}}
	var payload []byte
	var err error
	switch protocol {
	case "anthropic":
		payload, _, err = anthropicChatRequestImages(body, "m", false, nil, opts, false)
	case "gemini":
		payload, _, err = geminiChatRequestImages(body, "m", false, opts)
	case "bedrock":
		payload, _, err = bedrockRequestImages(body, "m", false, nil, opts, false)
	}
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(payload, &out); err != nil {
		t.Fatal(err)
	}
	return out, nil
}

// Each family gets its own native form: bytes from a data URL, and with
// image_input_translation the references the provider fetches itself.
func TestImageInputsTranslatePerProvider(t *testing.T) {
	data := "data:image/png;base64," + base64.StdEncoding.EncodeToString(tinyPNG(t))
	cases := []struct {
		protocol, url string
		refs          bool
		want          string // a fragment of the encoded request
		code          string // the refusal code, when refused
	}{
		{"anthropic", data, false, `"source":{"data":"`, ""},
		{"gemini", data, false, `"inlineData":{"data":"`, ""},
		{"bedrock", data, false, `"source":{"bytes":"`, ""},
		{"anthropic", "https://images.example.com/a.png", true, `"source":{"type":"url","url":"https://images.example.com/a.png"}`, ""},
		{"gemini", "gs://bucket/dir/a.jpg", true, `"fileData":{"fileUri":"gs://bucket/dir/a.jpg","mimeType":"image/jpeg"}`, ""},
		{"gemini", "https://generativelanguage.googleapis.com/v1beta/files/abc123", true, "", "image_reference_not_allowed"},
		{"gemini", "gs://other-bucket/a.png", true, "", "image_reference_not_allowed"},
		{"gemini", "gs://bucket-two/a.png", true, "", "image_reference_not_allowed"},
		{"gemini", "gs://bucket/no-extension", true, "", "image_format_unsupported"},
		{"bedrock", "s3://elsewhere/a.png", true, "", "image_reference_not_allowed"},
		{"bedrock", "s3://bucket/a.webp", true, `"source":{"s3Location":{"uri":"s3://bucket/a.webp"}}`, ""},
		{"bedrock", "s3://bucket/no-extension", true, "", "image_format_unsupported"},
		{"gemini", "https://images.example.com/a.png", true, "", "image_url_requires_download"},
		{"bedrock", "https://images.example.com/a.png", true, "", "image_url_requires_download"},
		{"anthropic", "http://images.example.com/a.png", true, "", "image_url_requires_download"},
		{"anthropic", "https://user:pw@images.example.com/a.png", true, "", "image_url_requires_download"},
		{"gemini", "data:image/svg+xml;base64,PHN2Zz4=", true, "", "image_format_unsupported"},
	}
	for _, c := range cases {
		out, err := encodeFor(t, c.protocol, c.refs, imageMessages(c.url))
		if c.code != "" {
			var ie *imageInputError
			if !errors.As(err, &ie) || ie.code != c.code {
				t.Fatalf("%s %s: got %v, want %s", c.protocol, c.url, err, c.code)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s %s: %v", c.protocol, c.url, err)
		}
		if b, _ := json.Marshal(out); !strings.Contains(string(b), c.want) {
			t.Fatalf("%s %s: %s lacks %s", c.protocol, c.url, b, c.want)
		}
	}
	// Without the flag, a URL is refused as before (no image code: 422).
	if _, err := encodeFor(t, "anthropic", false, imageMessages("https://images.example.com/a.png")); err == nil || err.Error() != "images must be data URLs (png, jpeg, gif or webp)" {
		t.Fatalf("flag off: %v", err)
	}
}

func TestBlockedImageAddresses(t *testing.T) {
	for _, a := range []string{"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1", "0.0.0.0", "255.255.255.255", "224.0.0.1", "198.18.0.1", "192.0.0.170",
		"::1", "::", "::a00:1", "::ffff:0:a00:1", "fe80::1", "fd00:ec2::254", "fc00::1", "::ffff:10.0.0.1", "::ffff:169.254.169.254", "64:ff9b::a00:1", "2002:a00:1::1", "2001::1", "ff02::1", "2001:db8::1"} {
		if !blockedImageAddr(netip.MustParseAddr(a)) {
			t.Errorf("%s is reachable", a)
		}
	}
	for _, a := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111", "::ffff:8.8.8.8"} {
		if blockedImageAddr(netip.MustParseAddr(a)) {
			t.Errorf("%s is refused", a)
		}
	}
}

// imageLab is a local TLS image server reached through names a test
// resolver answers; loopback counts as public for it, everything else the
// production rules decide.
type imageLab struct {
	srv     *httptest.Server
	mu      sync.Mutex
	answers map[string][][]netip.Addr // successive answers per host
	calls   map[string]int
}

func newImageLab(t *testing.T, handler http.HandlerFunc) *imageLab {
	t.Helper()
	lab := &imageLab{srv: httptest.NewTLSServer(handler), answers: map[string][][]netip.Addr{}, calls: map[string]int{}}
	t.Cleanup(lab.srv.Close)
	return lab
}

func (lab *imageLab) port() string {
	return lab.srv.Listener.Addr().(interface{ String() string }).String()[strings.LastIndex(lab.srv.Listener.Addr().String(), ":")+1:]
}

func (lab *imageLab) url(host, path string) string {
	return "https://" + host + ":" + lab.port() + path
}

func (lab *imageLab) answer(host string, addrs ...string) {
	var list []netip.Addr
	for _, a := range addrs {
		list = append(list, netip.MustParseAddr(a))
	}
	lab.mu.Lock()
	lab.answers[host] = append(lab.answers[host], list)
	lab.mu.Unlock()
}

func (lab *imageLab) fetcher(settings config.ImageDownloadConfig) *imageFetcher {
	f := &imageFetcher{settings: settings, fetched: map[string]string{}}
	lab.hook(f)
	return f
}

func (lab *imageLab) hook(f *imageFetcher) {
	f.resolve = func(_ context.Context, host string) ([]netip.Addr, error) {
		lab.mu.Lock()
		defer lab.mu.Unlock()
		answers := lab.answers[host]
		if len(answers) == 0 {
			return nil, errors.New("no such host")
		}
		n := min(lab.calls[host], len(answers)-1)
		lab.calls[host]++
		return answers[n], nil
	}
	f.blocked = func(a netip.Addr) bool { return !a.Unmap().IsLoopback() && blockedImageAddr(a) }
	f.port = func(string) bool { return true }
	pool := lab.srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	f.roots = &tls.Config{RootCAs: pool, ServerName: "example.com"}
}

func requireImageCode(t *testing.T, err error, code, fragment string) {
	t.Helper()
	var ie *imageInputError
	if !errors.As(err, &ie) || ie.code != code || !strings.Contains(ie.message, fragment) {
		t.Fatalf("got %v, want %s with %q", err, code, fragment)
	}
}

// Every SSRF case is refused before or at the connection, the byte cap,
// content type and timeout hold, and a good image becomes a data URL.
func TestImageFetcherHardening(t *testing.T) {
	pngBytes := tinyPNG(t)
	var lab *imageLab
	lab = newImageLab(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case "/big.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(append(append([]byte(nil), pngBytes...), make([]byte, 4096)...))
		case "/chunked.png":
			w.Header().Set("Content-Type", "image/png")
			w.(http.Flusher).Flush()
			for range 8 {
				_, _ = w.Write(make([]byte, 1024))
			}
		case "/html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<html></html>")
		case "/fake.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = io.WriteString(w, "<html><body>not an image</body></html>")
		case "/slow.png":
			time.Sleep(1500 * time.Millisecond)
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case "/missing":
			http.NotFound(w, r)
		case "/to-private":
			http.Redirect(w, r, lab.url("internal.test", "/ok.png"), http.StatusFound)
		case "/to-ip":
			http.Redirect(w, r, "https://10.0.0.7:"+lab.port()+"/ok.png", http.StatusFound)
		case "/to-http":
			http.Redirect(w, r, "http://img.test:"+lab.port()+"/ok.png", http.StatusFound)
		case "/to-self":
			http.Redirect(w, r, lab.url("rebind.test", "/ok.png"), http.StatusFound)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		}
	})
	lab.answer("img.test", "127.0.0.1")
	lab.answer("internal.test", "10.0.0.5")
	lab.answer("mixed.test", "127.0.0.1", "169.254.169.254")
	lab.answer("meta.test", "fd00:ec2::254")
	// DNS rebinding: the first resolution is acceptable, the next one is
	// private. Each connection resolves and checks on its own.
	lab.answer("rebind.test", "127.0.0.1")
	lab.answer("rebind.test", "192.168.0.10")
	settings := config.ImageDownloadConfig{MaxBytes: 2048, Timeout: "1s"}
	ctx := context.Background()

	f := lab.fetcher(settings)
	out, err := f.fetch(ctx, lab.url("img.test", "/ok.png"))
	if err != nil || out != "data:image/png;base64,"+base64.StdEncoding.EncodeToString(pngBytes) {
		t.Fatalf("ok: %v %q", err, out)
	}
	for _, c := range []struct{ url, code, fragment string }{
		{"http://img.test:" + lab.port() + "/ok.png", "image_download_refused", "only https"},
		{"https://user:pw@img.test:" + lab.port() + "/ok.png", "image_download_refused", "only https"},
		{lab.url("internal.test", "/ok.png"), "image_download_refused", "private"},
		{lab.url("mixed.test", "/ok.png"), "image_download_refused", "private"},
		{lab.url("meta.test", "/ok.png"), "image_download_refused", "private"},
		{"https://169.254.169.254:" + lab.port() + "/latest/meta-data", "image_download_refused", "private"},
		{"https://[::ffff:10.0.0.1]:" + lab.port() + "/ok.png", "image_download_refused", "private"},
		{lab.url("img.test", "/to-private"), "image_download_refused", "private"},
		{lab.url("img.test", "/to-ip"), "image_download_refused", "private"},
		{lab.url("img.test", "/to-http"), "image_download_refused", "not https"},
		{lab.url("rebind.test", "/to-self"), "image_download_refused", "private"},
		{lab.url("img.test", "/loop"), "image_download_refused", "redirects more than 3"},
		{lab.url("img.test", "/big.png"), "image_download_refused", "larger than 2048"},
		{lab.url("img.test", "/chunked.png"), "image_download_refused", "larger than 2048"},
		{lab.url("img.test", "/html"), "image_download_refused", "png, jpeg, gif or webp"},
		{lab.url("img.test", "/fake.png"), "image_download_refused", "not the png image"},
		{lab.url("img.test", "/slow.png"), "image_download_failed", "within 1s"},
		{lab.url("img.test", "/missing"), "image_download_failed", "answered 404"},
		{lab.url("nowhere.test", "/ok.png"), "image_download_failed", "could not be downloaded"},
	} {
		t.Run(c.url, func(t *testing.T) {
			_, err := lab.fetcher(settings).fetch(ctx, c.url)
			requireImageCode(t, err, c.code, c.fragment)
		})
	}
	// The loopback rule above is the test's: production refuses loopback.
	prod := &imageFetcher{settings: settings, resolve: lookupImageHost, blocked: blockedImageAddr, port: func(string) bool { return true }, fetched: map[string]string{}}
	for _, u := range []string{"https://127.0.0.1:" + lab.port() + "/ok.png", "https://[::1]:" + lab.port() + "/ok.png", "https://localhost:" + lab.port() + "/ok.png"} {
		_, err = prod.fetch(ctx, u)
		requireImageCode(t, err, "image_download_refused", "private")
	}
	// Production allows port 443 only.
	_, err = (&imageFetcher{settings: settings, resolve: lookupImageHost, blocked: blockedImageAddr, port: httpsPortOnly, fetched: map[string]string{}}).fetch(ctx, "https://203.0.114.1:8443/a.png")
	requireImageCode(t, err, "image_download_refused", "port 443 only")
	// A failed download is remembered: it costs one image of the count.
	f = lab.fetcher(config.ImageDownloadConfig{MaxImages: 2})
	for range 3 {
		_, err = f.fetch(ctx, lab.url("internal.test", "/x.png"))
		requireImageCode(t, err, "image_download_refused", "private")
	}
	if f.count != 1 {
		t.Fatalf("count %d", f.count)
	}
	// No redirect at all when max_redirects is 0.
	zero := 0
	_, err = lab.fetcher(config.ImageDownloadConfig{MaxRedirects: &zero}).fetch(ctx, lab.url("img.test", "/to-self"))
	requireImageCode(t, err, "image_download_refused", "redirects more than 0")
	// max_images counts distinct downloads per request; a repeat is free.
	f = lab.fetcher(config.ImageDownloadConfig{MaxImages: 1})
	if _, err := f.fetch(ctx, lab.url("img.test", "/ok.png")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.fetch(ctx, lab.url("img.test", "/ok.png")); err != nil {
		t.Fatal(err)
	}
	_, err = f.fetch(ctx, lab.url("img.test", "/ok.png?2"))
	requireImageCode(t, err, "image_download_refused", "max_images 1")
}

// Through the chat route to a Gemini target: without the download flag the
// URL is refused with 400 and its code, without any provider call; with it
// the image reaches Gemini as inlineData and a gs:// URI as fileData.
func TestImageInputsEndToEndGemini(t *testing.T) {
	pngBytes := tinyPNG(t)
	images := newImageLab(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	})
	images.answer("img.test", "127.0.0.1")
	var mu sync.Mutex
	var sent []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		sent = append(sent, string(b))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"a red pixel"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":3,"totalTokenCount":8},"modelVersion":"gemini-test"}`)
	}))
	defer upstream.Close()
	s := fixture(t)
	s.imageFetcherHook = images.hook
	c := s.config.Load()
	c.Providers = append(c.Providers, config.Provider{ID: "g", Protocol: "gemini", BaseURL: upstream.URL + "/v1beta", APIKeyEnv: "TEST_PROVIDER_KEY"})
	c.Models[0].Targets = []config.Target{{Provider: "g", Model: "gemini-test"}}
	addTestTextPrices(c, "g", "gemini-test")
	send := func(u string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"model": "public", "messages": json.RawMessage(imageMessages(u))})
		r := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	remote := images.url("img.test", "/pixel.png")
	// Flags off: the earlier 422.
	if w := send(remote); w.Code != 422 || !strings.Contains(w.Body.String(), "unsupported_on_provider") {
		t.Fatalf("flags off: %d %s", w.Code, w.Body.String())
	}
	c.Features["image_input_translation"] = true
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if w := send(remote); w.Code != 400 || !strings.Contains(w.Body.String(), "image_url_requires_download") {
		t.Fatalf("no download: %d %s", w.Code, w.Body.String())
	}
	if len(sent) != 0 {
		t.Fatal("a refused image reached the provider")
	}
	c.ImageInputs.ReferencePrefixes = []string{"gs://bucket/"}
	if w := send("gs://bucket/pixel.png"); w.Code != 200 || !strings.Contains(sent[0], `"fileData":{"fileUri":"gs://bucket/pixel.png","mimeType":"image/png"}`) {
		t.Fatalf("gs: %d %s %v", w.Code, w.Body.String(), sent)
	}
	c.Features["image_url_download"] = true
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	w := send(remote)
	want := `"inlineData":{"data":"` + base64.StdEncoding.EncodeToString(pngBytes) + `","mimeType":"image/png"}`
	if w.Code != 200 || len(sent) != 2 || !strings.Contains(sent[1], want) || strings.Contains(sent[1], "img.test") {
		t.Fatalf("download: %d %s %v", w.Code, w.Body.String(), sent)
	}
	// A refused download is a 400 with its code, no provider call.
	if w := send(images.url("internal.test", "/x.png")); w.Code != 400 || !strings.Contains(w.Body.String(), "image_download_failed") && !strings.Contains(w.Body.String(), "image_download_refused") || len(sent) != 2 {
		t.Fatalf("refused download: %d %s", w.Code, w.Body.String())
	}
	if got := imageDownloadSummary(c); got["image_url_download"] != true || got["image_inputs"].(map[string]any)["download"].(map[string]any)["max_bytes"] != 5<<20 {
		t.Fatalf("summary: %v", got)
	}
}
