package gateway

import "testing"

// V-107: an image is counted only when the gateway can see it is one (its
// bytes match its declared type) or when the field takes images only and
// the provider fetches it over https; anything else stays out.
func TestQuotaImagesMustBeInspectable(t *testing.T) {
	png, pdf := "iVBORw0KGgoAAAANSUhEUg==", "JVBERi0xLjQKJcfsj6IKNSAw"
	for url, ok := range map[string]bool{
		"data:image/png;base64," + png:     true,
		"data:image/png;base64," + pdf:     false,
		"data:image/jpeg;base64," + png:    false,
		"data:image/svg+xml;base64," + png: false,
		"https://example.invalid/a.png":    true,
		"http://example.invalid/a.png":     false,
		"gs://bucket/a.png":                false,
		"https://":                         false,
	} {
		if _, got := quotaImageReference(url); got != ok {
			t.Errorf("%.40s: want %v", url, ok)
		}
	}
	for name, tc := range map[string]struct {
		source map[string]any
		ok     bool
	}{
		"png bytes":   {map[string]any{"type": "base64", "media_type": "image/png", "data": png}, true},
		"pdf as png":  {map[string]any{"type": "base64", "media_type": "image/png", "data": pdf}, false},
		"https url":   {map[string]any{"type": "url", "url": "https://example.invalid/a.png"}, true},
		"plain http":  {map[string]any{"type": "url", "url": "http://example.invalid/a.png"}, false},
		"stored file": {map[string]any{"type": "file", "file_id": "f"}, false},
		"extra field": {map[string]any{"type": "url", "url": "https://example.invalid/a.png", "cache": true}, false},
	} {
		if _, got := quotaAnthropicImageSource(tc.source); got != tc.ok {
			t.Errorf("messages %s: want %v", name, tc.ok)
		}
	}
	for name, tc := range map[string]struct {
		part map[string]any
		ok   bool
	}{
		"inline png": {map[string]any{"inlineData": map[string]any{"mimeType": "image/png", "data": png}}, true},
		"inline pdf": {map[string]any{"inlineData": map[string]any{"mimeType": "image/png", "data": pdf}}, false},
		"file uri":   {map[string]any{"fileData": map[string]any{"mimeType": "image/png", "fileUri": "gs://b/a.png"}}, false},
		"https uri":  {map[string]any{"fileData": map[string]any{"mimeType": "image/png", "fileUri": "https://example.invalid/a.png"}}, false},
	} {
		if _, got := quotaGeminiImage(tc.part); got != tc.ok {
			t.Errorf("gemini %s: want %v", name, tc.ok)
		}
	}
}
