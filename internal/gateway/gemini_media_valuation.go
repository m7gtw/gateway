package gateway

import (
	"bytes"
	"encoding/json"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Gemini media valuation. A generateContent answer reports its
// tokens by modality (promptTokensDetails, candidatesTokensDetails), which
// prices audio, video and image tokens apart from text at the per-token
// media prices the catalog publishes. The text profile refuses inline
// media and non-text response modalities because a provider that does
// not split them proves nothing; here the request's media is set aside
// and the answer's details must then account for it, or the cost stays
// unknown. Media without a published price stays unknown too, never
// priced as text.

// geminiMedia records the media a request sends or asks for, and the media
// parts an answer returned.
type geminiMedia struct {
	audioIn, imageIn, videoIn, imageOut, audioOut bool
	// imageReturned and audioReturned say the answer carried an inline
	// image or audio part, which its usage must count.
	imageReturned, audioReturned bool
	// imagesAsInput says the provider bills image tokens as input (the
	// request's rate approves it): a file read as images then
	// needs no image price, like an approved image.
	imagesAsInput bool
	// fileParts says file parts are valued (gemini_file_inputs); files
	// that the request carried some the walk set aside; fileImages that
	// some of them are read as images.
	fileParts, files, fileImages bool
}

func (m geminiMedia) asked() bool {
	return m.audioIn || m.imageIn || m.videoIn || m.imageOut || m.audioOut || m.files
}

// geminiFileModality reads a file part: one inlineData or fileData
// with a declared type, and at most the slice members beside it. It
// returns how the provider bills it: AUDIO, VIDEO, IMAGE (an image, the
// page images of a document, the visual layer of a spreadsheet) or TEXT
// (text files, a document's text layer alone, a spreadsheet's cells); ""
// for anything else, a part without a type included, since an undeclared
// file could be media the answer then counts as text.
func geminiFileModality(value any) string {
	part, ok := value.(map[string]any)
	if !ok || !quotaKeys(part, "inlineData", "fileData", "documentMetadata", "spreadsheetMetadata", "videoMetadata", "mediaResolution") {
		return ""
	}
	inline, isInline := part["inlineData"].(map[string]any)
	file, isFile := part["fileData"].(map[string]any)
	if isInline == isFile || isInline && !quotaKeys(inline, "mimeType", "data") || isFile && !quotaKeys(file, "mimeType", "fileUri") {
		return ""
	}
	mime, _ := inline["mimeType"].(string)
	if isFile {
		mime, _ = file["mimeType"].(string)
	}
	layers := func(member string) (list []string, present bool) {
		meta, _ := part[member].(map[string]any)
		raw, _ := meta["contentLayers"].([]any)
		for _, item := range raw {
			name, _ := item.(string)
			list = append(list, strings.ToUpper(name))
		}
		return list, meta != nil
	}
	switch fileKind(mime) {
	case "audio":
		return "AUDIO"
	case "video":
		return "VIDEO"
	case "image":
		return "IMAGE"
	case "text":
		return "TEXT"
	case "document":
		// Page images, unless the slice asks for the text layer alone.
		if list, _ := layers("documentMetadata"); len(list) > 0 && !slices.Contains(list, "PAGE_IMAGE") {
			return "TEXT"
		}
		return "IMAGE"
	case "spreadsheet":
		if list, _ := layers("spreadsheetMetadata"); slices.Contains(list, "VISUAL") {
			return "IMAGE"
		}
		return "TEXT"
	}
	return ""
}

// geminiMediaPart reads a part that is exactly one inline media blob and
// returns its modality: AUDIO, VIDEO or IMAGE; empty for anything else.
func geminiMediaPart(value any) string {
	part, ok := value.(map[string]any)
	if !ok || len(part) != 1 {
		return ""
	}
	data, ok := part["inlineData"].(map[string]any)
	if !ok || !quotaKeys(data, "mimeType", "data") {
		return ""
	}
	mime, _ := data["mimeType"].(string)
	if _, ok := data["data"].(string); !ok {
		return ""
	}
	switch {
	case strings.HasPrefix(mime, "audio/"):
		return "AUDIO"
	case strings.HasPrefix(mime, "video/"):
		return "VIDEO"
	case strings.HasPrefix(mime, "image/"):
		return "IMAGE"
	}
	return ""
}

// withoutGeminiMedia copies a generateContent request or answer without
// its inline media parts, recording each modality removed, and, in a
// request, without a responseModalities list of TEXT, IMAGE and AUDIO,
// recording the media asked for.
func withoutGeminiMedia(value any, request bool, m *geminiMedia, depth int) any {
	if depth > 32 {
		return value
	}
	switch v := value.(type) {
	case map[string]any:
		copy := make(map[string]any, len(v))
		for key, item := range v {
			if request && key == "responseModalities" {
				if modalities, ok := geminiResponseModalities(item); ok {
					m.imageOut, m.audioOut = m.imageOut || modalities["IMAGE"], m.audioOut || modalities["AUDIO"]
					continue
				}
			}
			copy[key] = withoutGeminiMedia(item, request, m, depth+1)
		}
		return copy
	case []any:
		kept := make([]any, 0, len(v))
		for _, item := range v {
			modality := geminiMediaPart(item)
			if modality == "" && request && m.fileParts {
				// A file part with its slice.
				if modality = geminiFileModality(item); modality != "" {
					m.files = true
				}
				if modality == "TEXT" {
					continue
				}
				if modality == "IMAGE" && m.imagesAsInput {
					m.fileImages = true
					continue
				}
			}
			switch {
			case modality == "":
				kept = append(kept, withoutGeminiMedia(item, request, m, depth+1))
			case request && modality == "AUDIO":
				m.audioIn = true
			case request && modality == "VIDEO":
				m.videoIn = true
			case request:
				m.imageIn = true
			case modality == "IMAGE":
				m.imageReturned = true
			case modality == "AUDIO":
				m.audioReturned = true
			default:
				// A returned video part has no per-token price here.
				kept = append(kept, item)
			}
		}
		return kept
	}
	return value
}

// geminiResponseModalities reads a responseModalities list that names
// only text, image and audio, in either case.
func geminiResponseModalities(value any) (map[string]bool, bool) {
	list, ok := value.([]any)
	if !ok || len(list) == 0 {
		return nil, false
	}
	out := map[string]bool{}
	for _, item := range list {
		name, _ := item.(string)
		switch upper := strings.ToUpper(name); upper {
		case "TEXT", "IMAGE", "AUDIO":
			out[upper] = true
		default:
			return nil, false
		}
	}
	return out, true
}

// valuationGeminiMediaProfile is valuationRequestProfile for a
// generateContent request the text profile refused: the same walk once its
// inline media and response modalities are set aside, with the media they
// carried.
func valuationGeminiMediaProfile(payload []byte, images bool, fileParts ...bool) (string, geminiMedia) {
	m := geminiMedia{imagesAsInput: images, fileParts: len(fileParts) > 0 && fileParts[0]}
	var body any
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	if decoder.Decode(&body) != nil {
		return "non_json_request", m
	}
	if images {
		body = valuationWithoutImages(body)
	}
	body = withoutGeminiMedia(body, true, &m, 0)
	nodes := 0
	if reason := valuationProfileValue(body, 0, &nodes, false); reason != "" {
		return reason, geminiMedia{}
	}
	return "", m
}

// geminiMediaPriced says a text rate publishes a price for every media
// category the request sends or asks for.
func geminiMediaPriced(rate *store.RateSnapshot, m geminiMedia) bool {
	if rate == nil || rate.Unit != "per_million_text_tokens" {
		return false
	}
	for _, need := range []struct {
		asked bool
		price string
	}{{m.audioIn, rate.AudioInputPerMillion}, {m.imageIn, rate.ImageInputPerMillion}, {m.videoIn, rate.VideoInputPerMillion}, {m.imageOut, rate.ImageOutputPerMillion}, {m.audioOut, rate.AudioOutputPerMillion}} {
		if need.asked && need.price == "" {
			return false
		}
	}
	return true
}

// geminiMediaProven says the answer's usage counts the media the request
// sent and the answer returned: without the modality details a usage is
// read as text, which would price that media as text.
func geminiMediaProven(t config.QuotaTokens, m geminiMedia) bool {
	media := t.Media
	return (!m.audioIn || media.InputAudio > 0) && (!m.videoIn || media.InputVideo > 0) && (!m.imageIn || media.InputImage > 0) && (!m.imageReturned || media.OutputImage > 0) && (!m.audioReturned || media.OutputAudio > 0)
}

// takeGeminiOutputMedia sets aside the inline media parts of a
// generateContent answer or chunk before the walk, recording them on the
// attempt, so its usage prices them by modality.
func (v *valuationAttempt) takeGeminiOutputMedia(profile string, answer any) any {
	if v == nil || profile != "generate_content" {
		return answer
	}
	object, ok := answer.(map[string]any)
	if !ok {
		return answer
	}
	candidates, ok := object["candidates"]
	if !ok {
		return answer
	}
	rest := maps.Clone(object)
	rest["candidates"] = withoutGeminiMedia(candidates, false, &v.media, 0)
	return rest
}

// geminiRequestHasImage says a generateContent request carries an image
// part the gateway can inspect, which the provider bills as input tokens.
func geminiRequestHasImage(payload []byte) bool {
	var body any
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	if decoder.Decode(&body) != nil {
		return false
	}
	var found func(value any, depth int) bool
	found = func(value any, depth int) bool {
		if depth > 32 {
			return false
		}
		switch v := value.(type) {
		case map[string]any:
			for _, item := range v {
				if found(item, depth+1) {
					return true
				}
			}
		case []any:
			for _, item := range v {
				if valuationImagePart(item) || found(item, depth+1) {
					return true
				}
			}
		}
		return false
	}
	return found(body, 0)
}

// proveMedia leaves the attempt unknown when its final usage does not
// count the media it carried (media_usage_unreported).
func (v *valuationAttempt) proveMedia() {
	if v == nil || v.reason != "" || v.tokens == nil || geminiMediaProven(*v.tokens, v.media) {
		return
	}
	v.reason, v.tokens = "media_usage_unreported", nil
}

// valuationChatFileProfile is valuationRequestProfile for a Chat
// Completions request to a Gemini target that the text profile refused for
// its file parts: the same walk once the file parts of user and
// tool messages are set aside, with how the provider bills each. The
// answer's usage, read by the adapter from usageMetadata, must then
// account for them like any other media.
//
// restImages says the rest of the request carries images of its own.
func valuationChatFileProfile(payload []byte, images bool) (reason string, m geminiMedia, restImages bool) {
	m = geminiMedia{imagesAsInput: images}
	var body map[string]any
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	if decoder.Decode(&body) != nil || body == nil {
		return "non_json_request", geminiMedia{}, false
	}
	messages, _ := body["messages"].([]any)
	rest := make([]any, 0, len(messages))
	for _, item := range messages {
		msg, _ := item.(map[string]any)
		parts, isList := msg["content"].([]any)
		if msg == nil || !isList || msg["role"] != "user" && msg["role"] != "tool" {
			rest = append(rest, item)
			continue
		}
		kept := make([]any, 0, len(parts))
		for _, raw := range parts {
			part, _ := raw.(map[string]any)
			file, _ := part["file"].(map[string]any)
			if part == nil || part["type"] != "file" || file == nil || len(part) != 2 {
				kept = append(kept, raw)
				continue
			}
			modality := chatFileModality(file)
			if modality == "" {
				return "non_text_or_stateful_profile", geminiMedia{}, false
			}
			m.files = true
			switch {
			case modality == "AUDIO":
				m.audioIn = true
			case modality == "VIDEO":
				m.videoIn = true
			case modality == "IMAGE" && images:
				m.fileImages = true
			case modality == "IMAGE":
				m.imageIn = true
			}
		}
		copy := maps.Clone(msg)
		copy["content"] = kept
		rest = append(rest, copy)
	}
	if !m.files {
		return "non_text_or_stateful_profile", geminiMedia{}, false
	}
	clone := maps.Clone(body)
	clone["messages"] = rest
	encoded, err := json.Marshal(clone)
	if err != nil {
		return "non_json_request", geminiMedia{}, false
	}
	if reason := valuationRequestProfile("chat", encoded, images); reason != "" {
		return reason, geminiMedia{}, false
	}
	return "", m, images && valuationRequestProfile("chat", encoded, false) != ""
}

// chatFileModality is geminiFileModality for a canonical chat file part,
// from the type it declares: format, a data URL, or the extension of its
// name or storage path.
func chatFileModality(file map[string]any) string {
	text := func(name string) string { v, _ := file[name].(string); return v }
	mime := text("format")
	if rest, ok := strings.CutPrefix(text("file_data"), "data:"); ok && mime == "" {
		mime, _, _ = strings.Cut(rest, ";base64,")
	}
	for _, name := range []string{"filename", "file_id", "file_url"} {
		if mime == "" && (name == "filename" || strings.HasPrefix(text(name), "gs://")) {
			mime = fileMIMETypes[strings.ToLower(path.Ext(text(name)))]
		}
	}
	layers := func(member string) (list []string) {
		meta, _ := file[member].(map[string]any)
		raw, _ := meta["content_layers"].([]any)
		for _, item := range raw {
			name, _ := item.(string)
			list = append(list, strings.ToLower(name))
		}
		return list
	}
	switch fileKind(mime) {
	case "audio":
		return "AUDIO"
	case "video":
		return "VIDEO"
	case "image":
		return "IMAGE"
	case "text":
		return "TEXT"
	case "document":
		if list := layers("document_metadata"); len(list) > 0 && !slices.Contains(list, "page_image") {
			return "TEXT"
		}
		return "IMAGE"
	case "spreadsheet":
		if slices.Contains(layers("spreadsheet_metadata"), "visual") {
			return "IMAGE"
		}
		return "TEXT"
	}
	return ""
}
