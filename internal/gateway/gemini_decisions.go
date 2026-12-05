package gateway

import (
	"encoding/json"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// The Gemini Decisions API: gemini-decision-1 scores closed-set
// questions about one shared multimodal input in one pass, with no
// generated text. The gateway serves it natively at POST /v1beta/decisions,
// the path and version the official REST reference documents
// (https://aistudio.google.com/api-reference/decisions, API version
// v1beta), and checks the request against the documented limits
// (https://aistudio.google.com/docs/decisions-api) before any call:
//   - input: a non-empty string, or 1+ content blocks: text, or image,
//     audio, video and document (PDF) with exactly one of data (base64) or
//     an https uri, and mime_type; resolution on image and video only;
//   - questions: 1-1,000 keyed [A-Za-z0-9_-]{1,64}, each noul, choice or
//     score with text instructions; choice criteria map 2-255 options (key
//     1-128 characters, at most 512 bytes, no control characters, no
//     leading or trailing space), score criteria 2-255 non-empty levels,
//     noul criteria optional true_description/false_description.

const (
	geminiDecisionMaxQuestions = 1000
	geminiDecisionMaxOptions   = 255
)

var geminiDecisionQuestionKey = lazyregexp.New(`^[A-Za-z0-9_-]{1,64}$`)

// geminiFileURI is a Files API URI: a file in the provider project every
// team shares, which the gateway does not own.
// A URI that does not parse, or names a Google API host, counts as one.
func geminiFileURI(uri string) bool {
	u, err := url.Parse(uri)
	if err != nil || u.User != nil {
		return true
	}
	// The Files API is served by the Gemini API host itself, whatever the
	// path spelling (an escaped "%66iles" included); public media such as
	// storage.googleapis.com objects stays allowed.
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	return host == "generativelanguage.googleapis.com"
}

// validGeminiDecision names why a Gemini decision request is refused, or
// returns "" for a request inside the documented contract.
func validGeminiDecision(body map[string]json.RawMessage) string {
	for key := range body {
		if key != "model" && key != "input" && key != "questions" {
			// No other request field is documented; one could change what
			// the call bills.
			return "unsupported_parameter"
		}
	}
	if reason := validGeminiDecisionInput(body["input"]); reason != "" {
		return reason
	}
	var questions map[string]map[string]json.RawMessage
	if json.Unmarshal(body["questions"], &questions) != nil || len(questions) == 0 || len(questions) > geminiDecisionMaxQuestions {
		return "invalid_questions"
	}
	for key, question := range questions {
		if !geminiDecisionQuestionKey.MatchString(key) || question == nil {
			return "invalid_questions"
		}
		if reason := validGeminiDecisionQuestion(question); reason != "" {
			return reason
		}
	}
	return ""
}

func validGeminiDecisionInput(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		if strings.TrimSpace(text) == "" {
			return "invalid_input"
		}
		return ""
	}
	var blocks []map[string]json.RawMessage
	if json.Unmarshal(raw, &blocks) != nil || len(blocks) == 0 {
		return "invalid_input"
	}
	for _, block := range blocks {
		var kind string
		if json.Unmarshal(block["type"], &kind) != nil {
			return "invalid_input"
		}
		switch kind {
		case "text":
			if !onlyKeys(block, "type", "text") || json.Unmarshal(block["text"], &text) != nil {
				return "invalid_input"
			}
		case "image", "audio", "video", "document":
			if !onlyKeys(block, "type", "data", "uri", "mime_type", "resolution") {
				return "invalid_input"
			}
			var data, uri, mime string
			_, hasData := block["data"]
			_, hasURI := block["uri"]
			if hasData == hasURI || json.Unmarshal(block["mime_type"], &mime) != nil || mime == "" {
				return "invalid_input"
			}
			if hasData && (json.Unmarshal(block["data"], &data) != nil || data == "") {
				return "invalid_input"
			}
			if hasURI {
				if json.Unmarshal(block["uri"], &uri) != nil || !strings.HasPrefix(uri, "https://") {
					return "invalid_input"
				}
				if geminiFileURI(uri) {
					return "file_uri_unsupported"
				}
			}
			if kind == "document" && mime != "application/pdf" {
				return "invalid_input"
			}
			if raw, ok := block["resolution"]; ok {
				var resolution string
				if kind != "image" && kind != "video" || json.Unmarshal(raw, &resolution) != nil {
					return "invalid_input"
				}
				switch resolution {
				case "low", "medium", "high":
				case "ultra_high":
					if kind != "image" {
						return "invalid_input"
					}
				default:
					return "invalid_input"
				}
			}
		default:
			return "invalid_input"
		}
	}
	return ""
}

func onlyKeys(object map[string]json.RawMessage, keys ...string) bool {
	for key := range object {
		found := false
		for _, k := range keys {
			found = found || key == k
		}
		if !found {
			return false
		}
	}
	return true
}

// validGeminiInstructions accepts text instructions: a string, a text
// block or a list of text blocks (annotations allowed).
func validGeminiInstructions(raw json.RawMessage) bool {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return strings.TrimSpace(text) != ""
	}
	block := func(b map[string]json.RawMessage) bool {
		var kind, value string
		return onlyKeys(b, "type", "text", "annotations") && json.Unmarshal(b["type"], &kind) == nil && kind == "text" && json.Unmarshal(b["text"], &value) == nil && strings.TrimSpace(value) != ""
	}
	var one map[string]json.RawMessage
	if json.Unmarshal(raw, &one) == nil && one != nil {
		return block(one)
	}
	var many []map[string]json.RawMessage
	if json.Unmarshal(raw, &many) != nil || len(many) == 0 {
		return false
	}
	for _, b := range many {
		if !block(b) {
			return false
		}
	}
	return true
}

func validGeminiDecisionQuestion(question map[string]json.RawMessage) string {
	var kind string
	if json.Unmarshal(question["type"], &kind) != nil || !onlyKeys(question, "type", "instructions", "criteria") || !validGeminiInstructions(question["instructions"]) {
		return "invalid_questions"
	}
	criteria, present := question["criteria"]
	switch kind {
	case "noul":
		if !present || string(criteria) == "null" {
			return ""
		}
		var descriptions map[string]json.RawMessage
		if json.Unmarshal(criteria, &descriptions) != nil || !onlyKeys(descriptions, "true_description", "false_description") {
			return "invalid_questions"
		}
		for _, raw := range descriptions {
			var text string
			if json.Unmarshal(raw, &text) != nil {
				return "invalid_questions"
			}
		}
	case "choice":
		var options map[string]json.RawMessage
		if json.Unmarshal(criteria, &options) != nil || len(options) < 2 || len(options) > geminiDecisionMaxOptions {
			return "invalid_questions"
		}
		for key, raw := range options {
			if !geminiDecisionOptionKey(key) {
				return "invalid_questions"
			}
			var description *string
			if json.Unmarshal(raw, &description) != nil {
				return "invalid_questions"
			}
		}
	case "score":
		var levels []string
		if json.Unmarshal(criteria, &levels) != nil || len(levels) < 2 || len(levels) > geminiDecisionMaxOptions {
			return "invalid_questions"
		}
		for _, level := range levels {
			if strings.TrimSpace(level) == "" {
				return "invalid_questions"
			}
		}
	default:
		return "invalid_questions"
	}
	return ""
}

// geminiDecisionOptionKey is a documented choice option ID.
func geminiDecisionOptionKey(key string) bool {
	if key == "" || len(key) > 512 || utf8.RuneCountInString(key) > 128 || strings.TrimSpace(key) != key {
		return false
	}
	for _, r := range key {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// geminiDecisionProblems explains each refusal of validGeminiDecision.
var geminiDecisionProblems = map[string]string{
	"unsupported_parameter": "Gemini decisions accept model, input and questions only",
	"invalid_input":         "input must be a non-empty string or content blocks (text, or image/audio/video/document with data or an https uri and mime_type)",
	"invalid_questions":     "questions must be 1-1000 keyed noul, choice (2-255 options) or score (2-255 levels) questions with text instructions",
}

// geminiDecisionTextOnly reports a request whose input is text alone: the
// only input a budget bounds by its bytes. Media tokens depend on the
// provider's tiling and duration rules, unknown before the call.
func geminiDecisionTextOnly(body map[string]any) bool {
	switch input := body["input"].(type) {
	case string:
		return true
	case []any:
		for _, item := range input {
			block, ok := item.(map[string]any)
			if !ok || block["type"] != "text" {
				return false
			}
		}
		return true
	}
	return false
}

// geminiDecisionUsage reads a Decisions answer's usage
// (CreateDecisionResponse.usage): every input token in total_input_tokens,
// no output, cache, thought or tool tokens (the model generates none and
// the API documents no caching), and total_tokens adding up. Any other
// nonzero count leaves the answer unmeasured.
func geminiDecisionUsage(value any) (config.QuotaTokens, bool) {
	usage, ok := value.(map[string]any)
	if !ok {
		return config.QuotaTokens{}, false
	}
	input, okIn := quotaCount(usage["total_input_tokens"])
	total, okTotal := quotaCount(usage["total_tokens"])
	if !okIn || !okTotal || input == 0 {
		return config.QuotaTokens{}, false
	}
	output := int64(0)
	if raw, exists := usage["total_output_tokens"]; exists {
		// The model generates nothing; a reported output has no proven
		// price, so it leaves the answer unmeasured.
		if output, ok = quotaCount(raw); !ok || output != 0 {
			return config.QuotaTokens{}, false
		}
	}
	if total != input+output {
		return config.QuotaTokens{}, false
	}
	for key, v := range usage {
		switch key {
		case "total_input_tokens", "total_output_tokens", "total_tokens":
		case "input_tokens_by_modality":
			// The split by modality must add up to the input; every
			// modality has the same documented price.
			list, ok := v.([]any)
			if !ok {
				return config.QuotaTokens{}, false
			}
			sum := int64(0)
			for _, item := range list {
				entry, ok := item.(map[string]any)
				tokens, okTokens := quotaCount(entry["tokens"])
				if !ok || !okTokens {
					return config.QuotaTokens{}, false
				}
				sum += tokens
			}
			if len(list) > 0 && sum != input {
				return config.QuotaTokens{}, false
			}
		default:
			if nonzeroValuationDetail(v) {
				return config.QuotaTokens{}, false
			}
		}
	}
	return config.QuotaTokens{Input: input, Output: output}, true
}

// geminiDecisionMeasurement is a Decisions answer's budget measurement: a
// complete answer (answers present, no block) and its usage.
func geminiDecisionMeasurement(body map[string]any) (config.QuotaTokens, bool) {
	if _, ok := body["answers"].(map[string]any); !ok {
		return config.QuotaTokens{}, false
	}
	if feedback, ok := body["prompt_feedback"].(map[string]any); ok && feedback["block_reason"] != nil {
		return config.QuotaTokens{}, false
	}
	return geminiDecisionUsage(body["usage"])
}
