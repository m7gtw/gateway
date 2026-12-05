package gateway

import (
	"strings"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// GPT Image budgets. A generation or an edit of a GPT Image
// model is reserved before the call from what bounds it:
//   - text input: the prompt's UTF-8 bytes, since no token is shorter than
//     a byte;
//   - image input: each input image (an edit's images, mask or markup) at
//     the approved rate's image_input_tokens ceiling;
//   - image output: n images at the approved rate's image_output_tokens
//     ceiling. OpenAI publishes per-size and per-quality output counts only
//     for models before gpt-image-2 and points newer ones to a calculator,
//     so the operator approves the ceiling from the provider's pricing rules.
//
// Streams (and so partial images, which add 100 output tokens each) and the
// SVG and GIF outputs, whose authoring usage or frames bill apart, are
// refused. The answer settles from the same proven usage scanner the
// valuation reads, at the rate's text and image token prices.

// gptImageModel is the GPT Image family whose Images API usage the scanner
// proves.
func gptImageModel(model string) bool {
	return strings.HasPrefix(model, "gpt-image-")
}

// gptImageQuotaKeys are the documented Images API options this profile
// admits; any other field could change what the answer bills.
var gptImageQuotaKeys = []string{"model", "prompt", "n", "size", "quality", "background", "output_format", "output_compression", "moderation", "complexity", "input_fidelity", "user", "safety_identifier", "stream", "partial_images"}

// quotaImageTokenRequest is the admission of a GPT Image request whose
// scalar options are body and which carries inputImages input images,
// imageURLs of them remote URLs.
func quotaImageTokenRequest(c *config.Config, p *config.Provider, body map[string]any, inputImages, imageURLs int64, a store.QuotaAdmission) (store.QuotaAdmission, string) {
	if !c.Features["quota_media"] || !c.Features["quota_image_tokens"] || p.Protocol != "openai" || !gptImageModel(a.UpstreamModel) {
		return a, "image_token_pricing_requires_separate_profile"
	}
	if !quotaKeys(body, gptImageQuotaKeys...) {
		return a, "unsupported_parameter"
	}
	prompt, ok := body["prompt"].(string)
	if !ok || prompt == "" || utf8.RuneCountInString(prompt) > 32000 {
		return a, "invalid_prompt"
	}
	n := int64(1)
	if raw, exists := body["n"]; exists {
		if n, ok = quotaOutput(raw); !ok || n > 10 {
			return a, "invalid_image_count"
		}
	}
	if stream, exists := body["stream"]; exists && stream != false {
		return a, "stream_profile_not_supported"
	}
	if partial, exists := body["partial_images"]; exists {
		if count, ok := quotaCount(partial); !ok || count != 0 {
			return a, "partial_images_unsupported"
		}
	}
	if format, exists := body["output_format"]; exists && format != "png" && format != "jpeg" && format != "webp" {
		// svg bills its authoring model apart (svg_usage); gif frames
		// have no documented output count.
		return a, "unsupported_image_variant"
	}
	a.InputTokens, a.ImageOutputs, a.Images, a.ImageURLs = int64(len(prompt)), n, inputImages, imageURLs
	return a, ""
}

// quotaImageEditProfile is the admission of an edit, JSON or multipart.
func quotaImageEditProfile(c *config.Config, m *config.Model, payload []byte, contentType string) (store.QuotaAdmission, string) {
	a := store.QuotaAdmission{}
	if m == nil || len(m.Targets) != 1 || m.Retry != nil || m.Cache != nil {
		return a, "unsupported_operation_or_routing"
	}
	target := m.Targets[0]
	var provider *config.Provider
	for i := range c.Providers {
		if c.Providers[i].ID == target.Provider {
			provider = &c.Providers[i]
			break
		}
	}
	if provider == nil {
		return a, "unsupported_provider"
	}
	a.ProviderID, a.UpstreamModel, a.Connection = provider.ID, target.Model, config.QuotaConnection(*provider)
	edit, reason := parseImageEdit(payload, contentType)
	if reason != "" {
		return a, "invalid_image_edit"
	}
	body, err := quotaJSONObject(edit.summary())
	if err != nil {
		return a, "ambiguous_json"
	}
	images := int64(edit.images)
	if edit.mask || edit.markup {
		// Billed as an input image too: reserved as one.
		images++
	}
	return quotaImageTokenRequest(c, provider, body, images, int64(edit.imageURLs), a)
}

// observeImageTokens records a GPT Image answer's measurement for the
// budget, from the scanner that read the whole relayed answer. An answer
// that does not split its output is all image output, unless the approved
// rate prices text output differently: then the split is unproven and the
// reservation is held.
func (q *quotaRequest) observeImageTokens(scanner *imageUsageScanner, copyErr error) {
	if q == nil {
		return
	}
	q.responseValid = false
	if copyErr != nil {
		return
	}
	t, reason := scanner.result()
	if reason != "" || t == nil {
		return
	}
	if !t.OutputSplit && t.ImageOutput > 0 && q.reservation.Rate != nil {
		text, errText := config.QuotaDecimalUnits(q.reservation.Rate.OutputUSDPerMillion)
		image, errImage := config.QuotaDecimalUnits(q.reservation.Rate.ImageOutputUSDPerMillion)
		if errText != nil || errImage != nil || text != image {
			return
		}
	}
	tokens := config.QuotaTokens{Input: t.TextInput + t.ImageInput, Output: t.TextOutput + t.ImageOutput, Media: config.QuotaMediaTokens{InputImage: t.ImageInput, OutputImage: t.ImageOutput}}
	if !tokens.Valid() {
		return
	}
	q.responseValid = true
	q.responseModel = ""
	q.setTokens(tokens)
}
