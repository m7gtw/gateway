package quotarepo

import (
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
)

func (e *RateLimitExceeded) Error() string { return fmt.Sprintf("rate policy %q exceeded", e.PolicyID) }

func (e *QuotaExceeded) Error() string { return "quota exceeded: " + e.Dimension }

func (e *QuotaProfileLimit) Error() string { return "quota profile limit: " + e.Reason }

func (e *QuotaProfileLimit) Is(target error) bool { return target == ErrQuotaProfile }

// Tokens is the measurement as the settlement prices it, with its parts.
func (m QuotaMeasurement) Tokens() config.QuotaTokens {
	t := config.QuotaTokens{Input: m.InputTokens, Output: m.OutputTokens, CacheRead: m.CacheReadTokens, CacheWrite: m.CacheWriteTokens, CacheWrite1h: m.CacheWrite1hTokens, ServiceTier: m.ServiceTier, Media: config.QuotaMediaTokens{InputImage: m.ImageInputTokens, OutputImage: m.ImageOutputTokens}}
	if len(m.ModelParts) > 0 {
		t.Parts = &config.QuotaModelParts{}
		for _, p := range m.ModelParts {
			t.Parts.List = append(t.Parts.List, config.QuotaModelPart{Kind: p.Kind, Model: p.Model, Tokens: config.QuotaTokens{Input: p.InputTokens, Output: p.OutputTokens, CacheRead: p.CacheReadTokens, CacheWrite: p.CacheWriteTokens, CacheWrite1h: p.CacheWrite1hTokens, ServiceTier: p.ServiceTier, Media: config.QuotaMediaTokens{InputImage: p.ImageInputTokens, OutputImage: p.ImageOutputTokens, InputAudio: p.AudioInputTokens, InputVideo: p.VideoInputTokens, OutputAudio: p.AudioOutputTokens}}})
		}
	}
	return t
}

// MeasurementParts are the parts of t as a measurement proof keeps them:
// nil when t has none.
func MeasurementParts(t config.QuotaTokens) []QuotaMeasurementPart {
	var out []QuotaMeasurementPart
	for _, p := range t.ModelParts() {
		out = append(out, QuotaMeasurementPart{Kind: p.Kind, Model: p.Model, InputTokens: p.Tokens.Input, OutputTokens: p.Tokens.Output, CacheReadTokens: p.Tokens.CacheRead, CacheWriteTokens: p.Tokens.CacheWrite, CacheWrite1hTokens: p.Tokens.CacheWrite1h, ServiceTier: p.Tokens.ServiceTier, ImageInputTokens: p.Tokens.Media.InputImage, ImageOutputTokens: p.Tokens.Media.OutputImage, AudioInputTokens: p.Tokens.Media.InputAudio, VideoInputTokens: p.Tokens.Media.InputVideo, AudioOutputTokens: p.Tokens.Media.OutputAudio})
	}
	return out
}
