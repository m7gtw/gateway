package gateway

import (
	"bytes"
	"context"
	"encoding/binary"
	"github.com/m7gtw/gateway/internal/config"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"
)

func encodedImage(t *testing.T, format string, w, h int) string {
	t.Helper()
	var buf bytes.Buffer
	img := image.NewGray(image.Rect(0, 0, w, h))
	var err error
	switch format {
	case "png":
		err = png.Encode(&buf, img)
	case "jpeg":
		err = jpeg.Encode(&buf, img, nil)
	case "gif":
		err = gif.Encode(&buf, img, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	return b64(buf.Bytes())
}

// webpHeader is the start of a WebP file whose first chunk is kind,
// followed by the bytes that carry the size.
func webpHeader(kind string, size []byte) string {
	b := append([]byte("RIFF\x00\x00\x00\x00WEBP"+kind+"\x00\x00\x00\x00"), size...)
	return b64(append(b, make([]byte, 16)...))
}

// gifFrame is a GIF with a 16x16 screen, an optional two-entry global color
// table and a comment extension before a frame at (left, top).
func gifFrame(table bool, left, top, w, h uint16) []byte {
	b := []byte("GIF89a\x10\x00\x10\x00")
	if table {
		b = append(b, 0x80, 0, 0, 0, 0, 0, 0xff, 0xff, 0xff)
	} else {
		b = append(b, 0, 0, 0)
	}
	b = append(b, 0x21, 0xfe, 3, 'a', 'b', 'c', 0)
	b = append(b, 0x2c)
	for _, v := range []uint16{left, top, w, h} {
		b = binary.LittleEndian.AppendUint16(b, v)
	}
	return append(b, 0, 2, 2, 0x4c, 1, 0, 0x3b)
}

// R-2: the size comes from the image header, in every format the
// providers take; an image whose size cannot be read has none.
func TestQuotaInlineImageSize(t *testing.T) {
	lossy := []byte{0, 0, 0, 0x9d, 0x01, 0x2a, 0, 0, 0, 0}
	binary.LittleEndian.PutUint16(lossy[6:], 640)
	binary.LittleEndian.PutUint16(lossy[8:], 480)
	lossless := []byte{0x2f, 0, 0, 0, 0}
	binary.LittleEndian.PutUint32(lossless[1:], uint32(1023)|uint32(767)<<14)
	jpegWithExif := func(w, h uint16) string {
		// A large APP1 segment (EXIF with its thumbnail) before the frame.
		b := []byte{0xff, 0xd8, 0xff, 0xe1, 0xff, 0xf0}
		b = append(b, make([]byte, 0xfff0-2)...)
		b = append(b, 0xff, 0xc0, 0, 11, 8, byte(h>>8), byte(h), byte(w>>8), byte(w), 1, 1, 0x11, 0)
		return b64(append(b, 0xff, 0xda))
	}
	twoFrames := func() string {
		b := []byte{0xff, 0xd8}
		b = append(b, 0xff, 0xc0, 0, 11, 8, 0, 10, 0, 10, 1, 1, 0x11, 0)
		b = append(b, 0xff, 0xc2, 0, 11, 8, 0x0f, 0xa0, 0x0f, 0xa0, 1, 1, 0x11, 0)
		return b64(append(b, 0xff, 0xda))
	}
	for name, tc := range map[string]struct {
		mime, data string
		w, h       int64
	}{
		"png":                   {"image/png", encodedImage(t, "png", 1000, 700), 1000, 700},
		"jpeg":                  {"image/jpeg", encodedImage(t, "jpeg", 1920, 1080), 1920, 1080},
		"gif":                   {"image/gif", encodedImage(t, "gif", 300, 200), 300, 200},
		"webp lossy":            {"image/webp", webpHeader("VP8 ", lossy), 640, 480},
		"webp lossless":         {"image/webp", webpHeader("VP8L", lossless), 1024, 768},
		"webp extended":         {"image/webp", webpHeader("VP8X", []byte{0, 0, 0, 0, 0xff, 0x0f, 0, 0x37, 0x08, 0}), 4096, 2104},
		"jpeg after exif":       {"image/jpeg", jpegWithExif(4000, 3000), 4000, 3000},
		"jpeg largest frame":    {"image/jpeg", twoFrames(), 4000, 4000},
		"gif frame past screen": {"image/gif", b64(gifFrame(true, 10, 20, 500, 400)), 510, 420},
		"gif without a frame":   {"image/gif", b64(append([]byte("GIF89a\x10\x00\x10\x00\x00\x00\x00"), 0x3b)), 0, 0},
		"png signature only":    {"image/png", "iVBORw0KGgoAAAANSUhEUg==", 0, 0},
		"jpeg without a frame":  {"image/jpeg", b64(append([]byte{0xff, 0xd8, 0xff, 0xe0}, make([]byte, 16)...)), 0, 0},
		"webp bad lossy start":  {"image/webp", webpHeader("VP8 ", make([]byte, 10)), 0, 0},
	} {
		img, ok := quotaInlineImage(tc.mime, tc.data)
		if !ok || img.url || img.width != tc.w || img.height != tc.h {
			t.Errorf("%s: %+v %v, want %dx%d", name, img, ok, tc.w, tc.h)
		}
	}
	if _, ok := quotaInlineImage("image/png", encodedImage(t, "jpeg", 10, 10)); ok {
		t.Error("a JPEG declared as PNG was read")
	}
}

// R-2: each provider's documented formula, checked against the examples
// its own documentation gives.
func TestQuotaImageFormulas(t *testing.T) {
	for name, tc := range map[string]struct {
		rules quotaImageRules
		w, h  int64
		want  int64
	}{
		// Claude's vision guide, "Resolution and token cost" table.
		"claude 200x200":   {quotaAnthropicImageRules, 200, 200, 64},
		"claude 1000x1000": {quotaAnthropicImageRules, 1000, 1000, 1296},
		"claude 1092x1092": {quotaAnthropicImageRules, 1092, 1092, 1521},
		"claude 1920x1080": {quotaAnthropicImageRules, 1920, 1080, 2691},
		"claude 3840x2160": {quotaAnthropicImageRules, 3840, 2160, 4784},
		// OpenAI: a 1024x1024 image at high detail is 4 tiles on gpt-4o.
		"gpt-4o 1024":          {quotaOpenAIImageRules("gpt-4o"), 1024, 1024, 85 + 4*170},
		"gpt-4o snapshot":      {quotaOpenAIImageRules("gpt-4o-2024-08-06"), 1024, 1024, 765},
		"gpt-4o 2048x4096":     {quotaOpenAIImageRules("gpt-4o"), 2048, 4096, 85 + 6*170},
		"gpt-4o 512x512":       {quotaOpenAIImageRules("gpt-4o"), 512, 512, 85 + 170},
		"gpt-4o-mini 1024":     {quotaOpenAIImageRules("gpt-4o-mini"), 1024, 1024, 2833 + 4*5667},
		"gpt-4.1-mini 1024":    {quotaOpenAIImageRules("gpt-4.1-mini"), 1024, 1024, 1659},
		"gpt-5.4 patch cap":    {quotaOpenAIImageRules("gpt-5.4"), 8000, 8000, 36000},
		"gpt-5.4 small":        {quotaOpenAIImageRules("gpt-5.4"), 64, 64, 5},
		"unknown is dearest":   {quotaOpenAIImageRules("gpt-9"), 64, 64, 2833 + 5667},
		"suffix is not a date": {quotaOpenAIImageRules("gpt-4o-audio"), 64, 64, 2833 + 5667},
		// Gemini: 258 up to 384x384, 258 per tile above; fixed on Gemini 3.
		"gemini-2.5 small":    {quotaGeminiImageRules("gemini-2.5-flash"), 384, 384, 258},
		"gemini-2.5 960x540":  {quotaGeminiImageRules("gemini-2.5-flash"), 960, 540, 6 * 258},
		"gemini-2.5 large":    {quotaGeminiImageRules("gemini-2.5-pro"), 3000, 3000, 16 * 258},
		"gemini-3 any size":   {quotaGeminiImageRules("gemini-3-pro-preview"), 8000, 8000, 1120},
		"gemini-3.1":          {quotaGeminiImageRules("gemini-3.1-flash"), 10, 10, 1120},
		"gemini unknown":      {quotaGeminiImageRules("gemini-exp-1206"), 10, 10, 1120},
		"gemini unknown tile": {quotaGeminiImageRules("gemini-exp-1206"), 3000, 3000, 16 * 258},
		"nova 2":              {quotaNovaImageRules, 8000, 8000, 230},
	} {
		if got := tc.rules.tokens(tc.w, tc.h); got != tc.want {
			t.Errorf("%s: %d tokens, want %d", name, got, tc.want)
		}
		if tc.rules.max > 0 && tc.rules.tokens(tc.w, tc.h) > tc.rules.max {
			t.Errorf("%s: above the documented maximum %d", name, tc.rules.max)
		}
	}
	for model, want := range map[string]int64{"gpt-4o": 85 + 8*170, "gpt-4o-mini": 2833 + 8*5667, "gpt-4.1-nano": 73800, "gpt-5.4": 36000, "gpt-9": 73800} {
		if got := quotaOpenAIImageRules(model).max; got != want {
			t.Errorf("%s: maximum %d, want %d", model, got, want)
		}
	}
}

// R-1 and R-2 at admission: each connection gets its provider's rule; a
// URL counts as vouched only where the provider takes it in its own API.
func TestQuotaImageRulesPerConnection(t *testing.T) {
	big := "data:image/png;base64," + encodedImage(t, "png", 1000, 1000)
	headerOnly := "data:image/png;base64,iVBORw0KGgoAAAANSUhEUg=="
	chat := func(url string) string {
		return `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"text","text":"x"},{"type":"image_url","image_url":{"url":"` + url + `"}}]}]}`
	}
	messages := func(source string) string {
		return `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"image","source":` + source + `}]}]}`
	}
	gemini := func(data string) string {
		return `{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/png","data":"` + data + `"}}]}],"generationConfig":{"maxOutputTokens":8}}`
	}
	for name, tc := range map[string]struct {
		protocol, base, model, capability, body string
		floor, unvouched                        int64
		reason                                  string
	}{
		"openai url":              {"openai", "https://api.openai.com/v1", "gpt-4o", "chat", chat("https://example.invalid/a.png"), 85 + 8*170, 0, ""},
		"openai inline":           {"openai", "https://api.openai.com/v1", "gpt-4o", "chat", chat(big), 85 + 4*170, 0, ""},
		"openai unknown size":     {"openai", "https://api.openai.com/v1", "gpt-4o", "chat", chat(headerOnly), 85 + 8*170, 0, ""},
		"third-party url":         {"openai", "https://llm.example.invalid/v1", "m", "chat", chat("https://example.invalid/a.png"), 0, 1, ""},
		"third-party inline":      {"openai", "https://llm.example.invalid/v1", "m", "chat", chat(big), 0, 0, ""},
		"claude compatible url":   {"openai", "https://api.anthropic.com/v1", "claude-sonnet-4-5", "chat", chat("https://example.invalid/a.png"), 4784, 1, ""},
		"claude messages url":     {"anthropic", "https://api.anthropic.com", "claude-sonnet-4-5", "messages", messages(`{"type":"url","url":"https://example.invalid/a.png"}`), 4784, 0, ""},
		"claude messages inline":  {"anthropic", "https://api.anthropic.com/v1", "claude-sonnet-4-5", "messages", messages(`{"type":"base64","media_type":"image/png","data":"` + strings.TrimPrefix(big, "data:image/png;base64,") + `"}`), 1296, 0, ""},
		"anthropic-compatible":    {"anthropic", "https://llm.example.invalid", "m", "messages", messages(`{"type":"url","url":"https://example.invalid/a.png"}`), 4784, 1, ""},
		"claude data in url":      {"anthropic", "https://api.anthropic.com", "claude-sonnet-4-5", "messages", messages(`{"type":"url","url":"` + big + `"}`), 0, 0, "text_messages_only"},
		"gemini 2.5 inline":       {"gemini", "https://generativelanguage.googleapis.com", "gemini-2.5-flash", "generate_content", gemini(strings.TrimPrefix(big, "data:image/png;base64,")), 4 * 258, 0, ""},
		"gemini 2.5 unknown size": {"gemini", "https://generativelanguage.googleapis.com", "gemini-2.5-flash", "generate_content", gemini("iVBORw0KGgoAAAANSUhEUg=="), 0, 0, "media_input_not_bounded"},
		"gemini 3 unknown size":   {"gemini", "https://generativelanguage.googleapis.com", "gemini-3-pro-preview", "generate_content", gemini("iVBORw0KGgoAAAANSUhEUg=="), 1120, 0, ""},
		"bedrock claude":          {"bedrock", "https://bedrock-runtime.us-east-1.amazonaws.com", "us.anthropic.claude-sonnet-4-5-20250929-v1:0", "chat", chat(big), 1296, 0, ""},
		"bedrock nova 2":          {"bedrock", "https://bedrock-runtime.us-east-1.amazonaws.com", "us.amazon.nova-2-lite-v1:0", "chat", chat(big), 230, 0, ""},
		"bedrock nova 1":          {"bedrock", "https://bedrock-runtime.us-east-1.amazonaws.com", "us.amazon.nova-lite-v1:0", "chat", chat(big), 0, 0, ""},
	} {
		c := &config.Config{Features: map[string]bool{"quota_native_protocols": true}, Providers: []config.Provider{{ID: "p", Protocol: tc.protocol, BaseURL: tc.base}}}
		m := &config.Model{ID: "m", Targets: []config.Target{{Provider: "p", Model: tc.model}}}
		a, reason := quotaProfile(c, m, tc.capability, []byte(tc.body))
		if tc.reason != "" {
			if reason != tc.reason {
				t.Errorf("%s: reason %q, want %q", name, reason, tc.reason)
			}
			continue
		}
		if reason != "" || a.Images != 1 || len(a.ImageFloors) != 1 || a.ImageFloors[0] != tc.floor || a.ImageURLs != tc.unvouched {
			t.Errorf("%s: %q images %d floors %v unvouched %d, want floor %d unvouched %d", name, reason, a.Images, a.ImageFloors, a.ImageURLs, tc.floor, tc.unvouched)
		}
	}
}

// R-2 at the store: each image is reserved at the larger of its floor and
// the rate's ceiling; image_urls needs a ceiling.
func TestQuotaImageInputFloors(t *testing.T) {
	rate := config.QuotaRate{ImageInputTokens: 1000, MaxImages: 3}
	if got, ok := config.QuotaImageInput(rate, 3, 4784, 230); !ok || got != 4784+1000+1000 {
		t.Fatalf("floors: %d %v", got, ok)
	}
	if _, ok := config.QuotaImageInput(rate, 1, 10, 10); ok {
		t.Fatal("more floors than images")
	}
	if _, ok := config.QuotaImageInput(rate, 1, -1); ok {
		t.Fatal("negative floor")
	}
	urls := config.QuotaRate{ProviderID: "up-p", Model: "model-1", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "matrix_v1", ImageURLs: true}
	q := config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "p1", Subject: "key", SubjectID: "test", TPM: 10}}, Rates: []config.QuotaRate{urls}}
	if err := config.ValidateQuotaConfig(q); err == nil {
		t.Fatal("image_urls without image_input_tokens accepted")
	}
	q.Rates[0].ImageInputTokens = 1600
	if err := config.ValidateQuotaConfig(q); err != nil {
		t.Fatal(err)
	}
}

// R-1 and R-2 end to end: on a third-party connection an image URL is
// refused before any provider call unless the rate sets image_urls, and on
// a Claude connection a large inline image is reserved at its documented
// tokens when they exceed the rate's ceiling.
func TestQuotaImageURLsAndSizesWithPostgres(t *testing.T) {
	u := newDialectUpstream(t)
	db, url := isolatedPostgresStore(t)
	conn := reviewQuotaConnection(t, url)
	base := quotaMatrixBase(t, u, true)
	for i := range base.Rates {
		base.Rates[i].ImageInputTokens = 100
	}
	link := `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"text","text":"x"},{"type":"image_url","image_url":{"url":"https://example.invalid/a.png"}}]}]}`
	s := quotaServer(t, u, "chat", "openai", db, url, base)
	calls := u.count()
	if got := sendIngress(s, "POST", "/v1/chat/completions", link); got.Code != 422 || u.count() != calls || !strings.Contains(got.Body.String(), "image_ceiling_not_approved_or_exceeded") {
		t.Fatalf("third-party image URL without image_urls: %d %s", got.Code, got.Body.String())
	}
	inline := strings.Replace(link, "https://example.invalid/a.png", "data:image/png;base64,"+encodedImage(t, "png", 1000, 1000), 1)
	a := quotaServer(t, u, "chat", "anthropic", db, url, base)
	want, reason := quotaProfile(a.base, &a.base.Models[0], "chat", []byte(inline))
	if reason != "" || len(want.ImageFloors) != 1 || want.ImageFloors[0] != 1296 {
		t.Fatalf("profile %q %v", reason, want.ImageFloors)
	}
	got := sendIngress(a, "POST", "/v1/chat/completions", inline)
	if got.Code != 200 {
		t.Fatalf("inline image on Claude: %d %s", got.Code, got.Body.String())
	}
	var reserved int64
	if err := conn.QueryRow(context.Background(), `SELECT reserved_tokens FROM gateway_quota_reservations WHERE id=$1`, got.Header().Get("X-Gateway-Quota-Reservation")).Scan(&reserved); err != nil {
		t.Fatal(err)
	}
	if reserved != want.InputTokens+1296+want.OutputTokens {
		t.Fatalf("reserved %d, want the 1000x1000 image at 1296 tokens: %d", reserved, want.InputTokens+1296+want.OutputTokens)
	}

	db2, url2 := isolatedPostgresStore(t)
	opted := quotaMatrixBase(t, u, true)
	for i := range opted.Rates {
		opted.Rates[i].ImageInputTokens, opted.Rates[i].ImageURLs = 100, true
	}
	s = quotaServer(t, u, "chat", "openai", db2, url2, opted)
	if got := sendIngress(s, "POST", "/v1/chat/completions", link); got.Code != 200 {
		t.Fatalf("image URL under image_urls: %d %s", got.Code, got.Body.String())
	}
}
