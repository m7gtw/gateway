package config

// InferenceCapabilityFlags is the canonical operational switch for every public
// inference capability. It is published to the console; permissions remain
// independent. Keep configuration valid while routes are switched off.
var InferenceCapabilityFlags = map[string]string{
	"passthrough": "provider_passthrough",
	"chat":        "chat_completions",
	"embeddings":  "embeddings",
	"images":      "image_generation",
	// Image edits are image generation from input images: the
	// same switch serves both routes; route:image_edits grants them apart.
	"image_edits":          "image_generation",
	"audio_speech":         "audio_speech",
	"audio_transcriptions": "audio_transcriptions",
	"video":                "video_generation",
	"rerank":               "rerank",
	"decisions":            "openai_decisions",
	"moderations":          "moderations",
	"messages":             "anthropic_messages",
	"responses":            "openai_responses",
	"generate_content":     "gemini_generate_content",
	"systemone":            "systemone_decisions",
	"gemini_decisions":     "gemini_decisions",
	"interactions":         "gemini_interactions",
	"realtime":             "realtime",
	"ocr":                  "ocr",
	"fine_tuning":          "fine_tuning",
	// Google Code Assist, the API Antigravity's official client calls
	// with its own plan sign-in (subscription passthrough only).
	"code_assist": "google_code_assist",
}

// InferenceEnabled fails closed for an omitted flag or an unknown capability.
func InferenceEnabled(features map[string]bool, capability string) bool {
	flag, known := InferenceCapabilityFlags[capability]
	return known && features[flag]
}

func inferenceCapabilities() map[string]bool {
	capabilities := make(map[string]bool, len(InferenceCapabilityFlags))
	for capability := range InferenceCapabilityFlags {
		capabilities[capability] = true
	}
	return capabilities
}
