package gateway

import (
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
)

// File parts under a budget or a token ceiling. A reservation needs
// a bound known before the call, and a file has one in a single case: an
// inline PDF with a closed page range whose content_layers name page_image
// alone. The
// gateway holds its bytes, so the type is checked, not declared; the
// provider clamps the range to the pages that exist; and a page image costs
// a fixed number of tokens at its resolution (280, 560 or 1,120 on Gemini 3
// and later). Each such page is reserved like an image, at the larger of
// the rate's per-image ceiling and file_inputs.page_tokens for its
// resolution, and settles on the usage the answer reports.
//
// Everything else keeps the request out of the profile, as before
// (media_input_not_bounded): a reference, whose real type and size the
// gateway cannot check before the provider reads it; an open range; the
// page text layer, whose tokens follow the page's own text; office
// documents, spreadsheets, audio and video.

// filePageFactor is the cost of a page image at a resolution, in halves of
// the medium cost.
var filePageFactor = map[string]int64{"": 2, "low": 1, "medium": 2, "high": 4,
	"MEDIA_RESOLUTION_LOW": 1, "MEDIA_RESOLUTION_MEDIUM": 2, "MEDIA_RESOLUTION_HIGH": 4}

// quotaMaxFilePages bounds the pages one request reserves; the ledger
// accepts at most 1,000 images per request.
const quotaMaxFilePages = 1000

func jsonCount(n int) json.Number { return json.Number(strconv.Itoa(n)) }

// inlinePDF says base64 data decodes to a PDF. Only the head is decoded:
// the signature is in the first bytes.
func inlinePDF(encoded string) bool {
	head := encoded
	if len(head) > 16 {
		head = head[:16]
	}
	raw, err := base64.StdEncoding.DecodeString(head)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(head, "="))
	}
	return err == nil && strings.HasPrefix(string(raw), "%PDF-")
}

// pageRange reads a closed page range and its layers from slice metadata
// in either spelling, and returns the pages it spans; false for an open
// range, a text layer or any other member.
func pageRange(meta map[string]any, start, end, layers string) (int64, bool) {
	if !quotaKeys(meta, start, end, layers) {
		return 0, false
	}
	first, ok1 := quotaCount(meta[start])
	last, ok2 := quotaCount(meta[end])
	if !ok1 || !ok2 || first < 1 || last < first || last-first+1 > quotaMaxFilePages {
		return 0, false
	}
	// The layer must be named: the bound then rests on what the request
	// says, not on the provider's default for a sliced document.
	list, ok := meta[layers].([]any)
	if !ok || len(list) != 1 {
		return 0, false
	}
	if layer, _ := list[0].(string); strings.ToLower(layer) != "page_image" {
		return 0, false
	}
	return last - first + 1, true
}

// defaultPageMeta is the alias's default document slice in the canonical
// chat spelling, or nil.
func defaultPageMeta(d *config.FileDefaults) map[string]any {
	if !d.Document() {
		return nil
	}
	meta := map[string]any{}
	if d.StartPage != 0 {
		meta["start_page"] = jsonCount(d.StartPage)
	}
	if d.EndPage != 0 {
		meta["end_page"] = jsonCount(d.EndPage)
	}
	if len(d.DocumentLayers) > 0 {
		list := make([]any, len(d.DocumentLayers))
		for i, layer := range d.DocumentLayers {
			list[i] = layer
		}
		meta["content_layers"] = list
	}
	return meta
}

// chatFilePages is the bounded page reservation of one canonical chat file
// part: its page floors, or false when the part is not bounded.
func chatFilePages(file map[string]any, d *config.FileDefaults, pageTokens int64) ([]int64, bool) {
	if !quotaKeys(file, "file_data", "filename", "format", "document_metadata", "resolution") {
		return nil, false
	}
	data, _ := file["file_data"].(string)
	mime, _ := file["format"].(string)
	if rest, ok := strings.CutPrefix(data, "data:"); ok {
		declared, payload, found := strings.Cut(rest, ";base64,")
		if !found {
			return nil, false
		}
		if mime == "" {
			mime = declared
		}
		data = payload
	}
	if mime != "application/pdf" || !inlinePDF(data) {
		return nil, false
	}
	meta, _ := file["document_metadata"].(map[string]any)
	if meta == nil {
		meta = defaultPageMeta(d)
	}
	pages, ok := pageRange(meta, "start_page", "end_page", "content_layers")
	if !ok {
		return nil, false
	}
	resolution, given := file["resolution"].(string)
	if !given && file["resolution"] != nil {
		return nil, false
	}
	if !given && d != nil {
		resolution = d.Resolution
	}
	factor, ok := filePageFactor[resolution]
	if !ok {
		return nil, false
	}
	return pageFloors(pages, factor, pageTokens), true
}

func pageFloors(pages, factor, pageTokens int64) []int64 {
	floors := make([]int64, pages)
	for i := range floors {
		floors[i] = (pageTokens*factor + 1) / 2
	}
	return floors
}

// quotaTakeChatFiles sets aside the bounded file parts of a decoded chat
// body (user messages only, where the encoder accepts a file the provider
// bills as input) and returns their page floors. A part that is not
// bounded stays, and the profile refuses it.
func quotaTakeChatFiles(body map[string]any, d *config.FileDefaults, pageTokens int64) []int64 {
	var floors []int64
	messages, _ := body["messages"].([]any)
	for _, item := range messages {
		msg, _ := item.(map[string]any)
		if msg == nil || msg["role"] != "user" {
			continue
		}
		parts, _ := msg["content"].([]any)
		for i, raw := range parts {
			part, _ := raw.(map[string]any)
			file, _ := part["file"].(map[string]any)
			if part == nil || part["type"] != "file" || file == nil || len(part) != 2 {
				continue
			}
			pages, ok := chatFilePages(file, d, pageTokens)
			if !ok || len(floors)+len(pages) > quotaMaxFilePages {
				continue
			}
			floors = append(floors, pages...)
			// The estimate still counts the part as an item.
			parts[i] = map[string]any{"type": "text", "text": ""}
		}
	}
	return floors
}

// quotaTakeGeminiFiles does the same for a decoded GenerateContent body:
// an inlineData PDF part with a closed documentMetadata range.
func quotaTakeGeminiFiles(body map[string]any, d *config.FileDefaults, pageTokens int64) []int64 {
	var floors []int64
	contents, _ := body["contents"].([]any)
	for _, item := range contents {
		content, _ := item.(map[string]any)
		if content == nil || content["role"] != nil && content["role"] != "user" {
			continue
		}
		parts, _ := content["parts"].([]any)
		for i, raw := range parts {
			part, _ := raw.(map[string]any)
			data, _ := part["inlineData"].(map[string]any)
			if part == nil || data == nil || !quotaKeys(part, "inlineData", "documentMetadata", "mediaResolution") || !quotaKeys(data, "mimeType", "data") {
				continue
			}
			encoded, _ := data["data"].(string)
			if data["mimeType"] != "application/pdf" || !inlinePDF(encoded) {
				continue
			}
			var pages int64
			var ok bool
			if meta, given := part["documentMetadata"].(map[string]any); given {
				pages, ok = pageRange(meta, "startPage", "endPage", "contentLayers")
			} else if part["documentMetadata"] == nil {
				pages, ok = pageRange(defaultPageMeta(d), "start_page", "end_page", "content_layers")
			}
			if !ok {
				continue
			}
			level := ""
			if resolution, given := part["mediaResolution"].(map[string]any); given {
				if !quotaKeys(resolution, "level") {
					continue
				}
				level, _ = resolution["level"].(string)
				if level == "" {
					continue
				}
			} else if part["mediaResolution"] != nil {
				continue
			} else if d != nil {
				level = d.Resolution
			}
			factor, known := filePageFactor[level]
			if !known || len(floors)+int(pages) > quotaMaxFilePages {
				continue
			}
			floors = append(floors, pageFloors(pages, factor, pageTokens)...)
			parts[i] = map[string]any{"text": ""}
		}
	}
	return floors
}
