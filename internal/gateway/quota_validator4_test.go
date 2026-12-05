package gateway

import (
	"encoding/binary"
	"strconv"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Fourth adversarial round: images reserved by size (R-2), image URLs
// (R-1), the cache breakdown sums (V-201) on streams. A skipped test
// reproduces the finding it names; unskip it when the defect is fixed.

// gifWithFrame is a GIF whose logical screen is screenW x screenH and whose
// first image is frameW x frameH at the origin.
func gifWithFrame(screenW, screenH, frameW, frameH uint16) []byte {
	b := []byte("GIF89a")
	b = binary.LittleEndian.AppendUint16(b, screenW)
	b = binary.LittleEndian.AppendUint16(b, screenH)
	b = append(b, 0x00, 0x00, 0x00) // no global color table
	b = append(b, 0x2c, 0, 0, 0, 0) // image descriptor at (0,0)
	b = binary.LittleEndian.AppendUint16(b, frameW)
	b = binary.LittleEndian.AppendUint16(b, frameH)
	b = append(b, 0x00, 0x02, 0x02, 0x4c, 0x01, 0x00, 0x3b)
	return b
}

// V-301: a GIF frame may extend past the logical screen. Pillow, which
// image pipelines commonly decode with, grows the image to cover the first
// frame (GifImagePlugin: size = max(frame extent, screen)), so the provider
// sees the frame's size; the parser reads only the logical screen, and the
// floor is the formula for a 16x16 image. Reading the image descriptors (or
// treating a GIF whose frame exceeds its screen as unknown size, so the
// documented maximum applies) closes it.
func TestValidatorGIFFrameLargerThanScreen(t *testing.T) {
	img, ok := quotaInlineImage("image/gif", b64(gifWithFrame(16, 16, 2000, 2000)))
	if !ok {
		t.Fatal("gif refused")
	}
	rules := quotaOpenAIImageRules("gpt-4o")
	floor, _, _ := rules.floor(img)
	// A 2000x2000 image on gpt-4o: 768x768 after fitting, 4 tiles.
	if floor < 765 {
		t.Fatalf("floor %d for a GIF whose first frame is 2000x2000 (read %dx%d)", floor, img.width, img.height)
	}
}

// Held: the formulas against the worked examples of each provider's docs.
func TestValidatorImageFormulasAgainstDocs(t *testing.T) {
	for name, tc := range map[string]struct {
		rules      quotaImageRules
		w, h, want int64
	}{
		// OpenAI images-vision: 1024x1024 high detail costs 765 on gpt-4o;
		// 2048x4096 costs 1105.
		"gpt-4o 1024 square": {quotaOpenAIImageRules("gpt-4o"), 1024, 1024, 765},
		"gpt-4o 2048x4096":   {quotaOpenAIImageRules("gpt-4o-2024-08-06"), 2048, 4096, 1105},
		"gpt-4o-mini square": {quotaOpenAIImageRules("gpt-4o-mini"), 1024, 1024, 2833 + 4*5667},
		"gpt-5 tile":         {quotaOpenAIImageRules("gpt-5-2025-08-07"), 512, 512, 70 + 140},
		// Patch models: ceil(w/32) x ceil(h/32) x multiplier.
		"gpt-4.1-mini patch": {quotaOpenAIImageRules("gpt-4.1-mini"), 1024, 1024, 1659},
		// Claude: ceil(w/28) x ceil(h/28), capped at 4,784 (3840x2160 on the
		// high-resolution tier costs 4,784).
		"claude 1000 square": {quotaAnthropicImageRules, 1000, 1000, 1296},
		"claude 4k":          {quotaAnthropicImageRules, 3840, 2160, 4784},
		// Gemini 2.x: 258 up to 384x384; Gemini 3: 1,120; Nova 2: 230.
		"gemini 2 small": {quotaGeminiImageRules("gemini-2.5-flash"), 384, 384, 258},
		"gemini 3":       {quotaGeminiImageRules("gemini-3-pro-preview"), 4000, 4000, 1120},
		"nova 2":         {quotaNovaImageRules, 8000, 8000, 230},
	} {
		floor, _, ok := tc.rules.floor(quotaImage{width: tc.w, height: tc.h})
		if !ok || floor != tc.want {
			t.Errorf("%s: %d %v, want %d", name, floor, ok, tc.want)
		}
	}
	// Gemini 2.x tiles never fewer than the documented 768x768 tiling.
	g := quotaGeminiImageRules("gemini-2.0-flash")
	for _, size := range [][2]int64{{385, 385}, {768, 768}, {769, 769}, {1024, 1024}, {3000, 400}, {8000, 8000}} {
		floor, _, _ := g.floor(quotaImage{width: size[0], height: size[1]})
		documented := 258 * quotaCeilDiv(size[0], 768) * quotaCeilDiv(size[1], 768)
		if floor < documented {
			t.Errorf("gemini %v: %d < documented %d", size, floor, documented)
		}
	}
	// A model the tables do not name never gets a cheaper row.
	for _, model := range []string{"gpt-4o-mini-search-preview", "gpt-5-chat-latest", "o3-mini", "ft:gpt-4o-mini-2024-07-18:org::x", "gpt-4.1-mini-x"} {
		unknown := quotaOpenAIImageRules(model)
		all := quotaOpenAIImageRules("unlisted-model")
		a, _, _ := unknown.floor(quotaImage{width: 1024, height: 1024})
		b, _, _ := all.floor(quotaImage{width: 1024, height: 1024})
		if a != b {
			t.Errorf("%s matched a row: %d vs dearest %d", model, a, b)
		}
	}
	for _, model := range []string{"gemini-flash-latest", "models/gemini-3-pro", "google/gemini-3-pro", "gemini-exp-1206"} {
		floor, _, ok := quotaGeminiImageRules(model).floor(quotaImage{width: 100, height: 100})
		if !ok || floor < 1120 {
			t.Errorf("%s: %d %v below the Gemini 3 cost", model, floor, ok)
		}
	}
}

// Held: adversarial headers are either read as their largest frame, or
// left without a size, which takes the documented maximum or refuses.
func TestValidatorAdversarialImageHeaders(t *testing.T) {
	sof := func(marker byte, w, h uint16) []byte {
		b := []byte{0xff, marker, 0x00, 0x11, 0x08}
		b = binary.BigEndian.AppendUint16(b, h)
		b = binary.BigEndian.AppendUint16(b, w)
		return append(b, 0x03, 1, 0x22, 0, 2, 0x11, 1, 3, 0x11, 1)
	}
	app := func(n int) []byte {
		b := []byte{0xff, 0xe1}
		b = binary.BigEndian.AppendUint16(b, uint16(n+2))
		return append(b, make([]byte, n)...)
	}
	jpeg := func(segments ...[]byte) string {
		b := []byte{0xff, 0xd8}
		for _, s := range segments {
			b = append(b, s...)
		}
		return b64(append(b, 0xff, 0xda, 0x00, 0x02, 0xff, 0xd9))
	}
	for name, tc := range map[string]struct {
		data string
		w, h int64
	}{
		"baseline":                {jpeg(sof(0xc0, 640, 480)), 640, 480},
		"progressive":             {jpeg(sof(0xc2, 4000, 3000)), 4000, 3000},
		"two frames, small first": {jpeg(sof(0xc0, 16, 16), sof(0xc2, 4000, 3000)), 4000, 3000},
		"big exif before frame":   {jpeg(app(60000), sof(0xc0, 1200, 800)), 1200, 800},
		"dnl height":              {jpeg(sof(0xc0, 640, 0)), 0, 0},
		"no frame before scan":    {jpeg(app(10)), 0, 0},
		"cmyk frame":              {jpeg(sof(0xc0, 300, 200)), 300, 200},
		"arithmetic frame":        {jpeg(sof(0xc9, 500, 500)), 500, 500},
	} {
		img, ok := quotaInlineImage("image/jpeg", tc.data)
		if !ok || img.width != tc.w || img.height != tc.h {
			t.Errorf("jpeg %s: %+v %v, want %dx%d", name, img, ok, tc.w, tc.h)
		}
	}
	png := func(w, h uint32) string {
		b := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR")
		b = binary.BigEndian.AppendUint32(b, w)
		b = binary.BigEndian.AppendUint32(b, h)
		return b64(append(b, 8, 2, 0, 0, 0, 0, 0, 0, 0))
	}
	if img, ok := quotaInlineImage("image/png", png(0, 100)); !ok || img.width != 0 {
		t.Errorf("zero-width png: %+v", img)
	}
	huge, _ := quotaInlineImage("image/png", png(0x7fffffff, 0x7fffffff))
	for name, rules := range map[string]quotaImageRules{"openai": quotaOpenAIImageRules("gpt-4o"), "claude": quotaAnthropicImageRules, "gemini 2": quotaGeminiImageRules("gemini-2.5-pro"), "unknown openai": quotaOpenAIImageRules("x")} {
		floor, _, ok := rules.floor(huge)
		if ok && floor <= 0 {
			t.Errorf("%s: huge image floor %d", name, floor)
		}
		// The rate check refuses a floor over a million tokens.
		if _, admitted := config.QuotaImageInput(config.QuotaRate{ImageInputTokens: 1000}, 1, floor); ok && floor > 1_000_000 && admitted {
			t.Errorf("%s: floor %d admitted", name, floor)
		}
	}
	// An image of unknown size: the documented maximum, or refused where
	// the formula has none.
	if f, _, ok := quotaGeminiImageRules("gemini-2.5-pro").floor(quotaImage{}); ok {
		t.Errorf("gemini 2 unknown size admitted at %d", f)
	}
	if f, _, ok := quotaAnthropicImageRules.floor(quotaImage{}); !ok || f != 4784 {
		t.Errorf("claude unknown size %d %v", f, ok)
	}
	// WebP: VP8X canvas, VP8L and VP8 with scale bits set.
	vp8x := make([]byte, 10)
	vp8x[4], vp8x[5], vp8x[6] = 0xff, 0x0f, 0x00 // width-1 = 4095
	vp8x[7], vp8x[8], vp8x[9] = 0xff, 0x07, 0x00 // height-1 = 2047
	if img, _ := quotaInlineImage("image/webp", webpHeader("VP8X", vp8x)); img.width != 4096 || img.height != 2048 {
		t.Errorf("vp8x canvas %+v", img)
	}
	lossy := []byte{0, 0, 0, 0x9d, 0x01, 0x2a, 0, 0, 0, 0}
	binary.LittleEndian.PutUint16(lossy[6:], 640|0xc000)
	binary.LittleEndian.PutUint16(lossy[8:], 480|0x4000)
	if img, _ := quotaInlineImage("image/webp", webpHeader("VP8 ", lossy)); img.width != 640 || img.height != 480 {
		t.Errorf("vp8 with scale bits %+v", img)
	}
	// A GIF read as its logical screen, when the frames fit.
	if img, _ := quotaInlineImage("image/gif", b64(gifWithFrame(300, 200, 300, 200))); img.width != 300 || img.height != 200 {
		t.Errorf("gif %+v", img)
	}
}

// Held: image_urls needs image_input_tokens; the URL vouch is the exact
// first-party base URL, never a look-alike.
func TestValidatorImageURLVouching(t *testing.T) {
	r := config.QuotaRate{ProviderID: "up", Model: "m", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "1", OutputUSDPerMillion: "2", Revision: "r1", ImageURLs: true}
	if config.ValidateQuotaConfig(config.QuotaConfig{Rates: []config.QuotaRate{r}}) == nil {
		t.Error("image_urls accepted without image_input_tokens")
	}
	for base, vouched := range map[string]bool{
		"https://api.anthropic.com":                   true,
		"https://api.anthropic.com/v1":                true,
		"https://api.anthropic.com/v1/":               true,
		"https://api.anthropic.com.evil.example":      false,
		"https://api.anthropic.com@evil.example":      false,
		"https://evil.example/api.anthropic.com":      false,
		"https://API.ANTHROPIC.COM/v1":                false,
		"https://api.anthropic.com:443/v1":            false,
		"http://api.anthropic.com/v1":                 false,
		"https://api.anthropic.com/v1?x=1":            false,
		"https://api.anthropic.com/v1#x":              false,
		"https://xn--api-anthropic-com.example/v1":    false,
		"https://api.anthropic.com%2eevil.example/v1": false,
	} {
		p := config.Provider{ID: "a", Protocol: "anthropic", BaseURL: base}
		if got := quotaImageRulesFor(&p, "claude-x", "messages").urls; got != vouched {
			t.Errorf("anthropic %q: vouched %v", base, got)
		}
	}
	// Only the native Messages route sends Claude a URL source.
	p := config.Provider{ID: "a", Protocol: "anthropic", BaseURL: "https://api.anthropic.com/v1"}
	if quotaImageRulesFor(&p, "claude-x", "chat").urls {
		t.Error("translated chat vouched for a URL the adapter refuses")
	}
	for base, vouched := range map[string]bool{
		"https://api.openai.com/v1":       true,
		"https://api.openai.com/v1/":      true,
		"https://api.openai.com.evil/v1":  false,
		"https://eu.api.openai.com/v1":    false,
		"https://api.anthropic.com/v1":    false,
		"https://openrouter.ai/api/v1":    false,
		"https://api.openai.com/v1/../v2": false,
	} {
		p := config.Provider{ID: "o", Protocol: "openai", BaseURL: base}
		if got := quotaImageRulesFor(&p, "gpt-4o", "chat").urls; got != vouched {
			t.Errorf("openai %q: vouched %v", base, got)
		}
	}
}

// Held: on a stream, the breakdown must account for every write the final
// counts report, growth included.
func TestValidatorCacheBreakdownOnStreams(t *testing.T) {
	start := func(write int, breakdown string) string {
		return `{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude-x","content":[],"usage":{"input_tokens":6,"cache_creation_input_tokens":` + strconv.Itoa(write) + `,` + breakdown + `"output_tokens":1}}}`
	}
	block := `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`
	stop := `{"type":"message_stop"}`
	delta := func(usage string) string {
		return `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{` + usage + `}}`
	}
	for name, tc := range map[string]struct {
		events []string
		ok     bool
	}{
		"split on start":            {[]string{start(1000, `"cache_creation":{"ephemeral_5m_input_tokens":400,"ephemeral_1h_input_tokens":600},`), block, delta(`"output_tokens":5`), stop}, true},
		"writes grow, no breakdown": {[]string{start(1000, `"cache_creation":{"ephemeral_5m_input_tokens":400,"ephemeral_1h_input_tokens":600},`), block, delta(`"cache_creation_input_tokens":1200,"output_tokens":5`), stop}, false},
		"writes grow with split":    {[]string{start(1000, `"cache_creation":{"ephemeral_5m_input_tokens":400,"ephemeral_1h_input_tokens":600},`), block, delta(`"cache_creation_input_tokens":1200,"cache_creation":{"ephemeral_5m_input_tokens":400,"ephemeral_1h_input_tokens":800},"output_tokens":5`), stop}, true},
		"split shrinks":             {[]string{start(1000, `"cache_creation":{"ephemeral_5m_input_tokens":400,"ephemeral_1h_input_tokens":600},`), block, delta(`"cache_creation_input_tokens":1000,"cache_creation":{"ephemeral_5m_input_tokens":500,"ephemeral_1h_input_tokens":500},"output_tokens":5`), stop}, false},
		"split only on the delta":   {[]string{start(1000, ``), block, delta(`"cache_creation_input_tokens":1000,"cache_creation":{"ephemeral_5m_input_tokens":1000},"output_tokens":5`), stop}, true},
		"split never sums":          {[]string{start(1000, `"cache_creation":{"ephemeral_5m_input_tokens":10},`), block, delta(`"output_tokens":5`), stop}, false},
	} {
		var a anthropicStreamMeter
		for _, e := range tc.events {
			a.event([]byte(e))
		}
		m := &providerMeter{pinned: "claude-x"}
		a.prove(m)
		_, tokens, ok := m.result()
		if ok != tc.ok {
			t.Errorf("%s: %+v %v", name, tokens, ok)
		}
	}
	// The Bedrock stream reads the same usage parser on its metadata event.
	var b bedrockStreamMeter
	b.event("messageStop", []byte(`{"stopReason":"end_turn"}`))
	b.event("metadata", []byte(`{"usage":{"inputTokens":6,"cacheWriteInputTokens":1000,"outputTokens":5,"cacheDetails":[{"ttl":"5m","inputTokens":10}]}}`))
	m := &providerMeter{pinned: "model-1"}
	b.prove(m)
	if _, _, ok := m.result(); ok {
		t.Error("bedrock stream with short cache details proved")
	}
}
