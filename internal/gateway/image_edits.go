package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"strconv"
	"strings"
)

// The Images edit route takes the documented JSON body (images as
// image_url or file_id references) or the classic multipart upload (image,
// image[] and mask files). Both pass through to /images/edits with only the
// model replaced; the gateway reads the request once, here, for what its
// own contracts need: the references it refuses, the scalar options that
// valuation and the budget profile read, and how many images and how many
// bytes of them the request carries.
//
// Official contract:
// https://developers.openai.com/api/reference/resources/images/methods/edit

const (
	// imageEditMaxImages is the documented images array bound (1-16).
	imageEditMaxImages = 16
	// imageEditFieldLimit bounds one multipart text field: the prompt is
	// documented up to 32,000 characters, which UTF-8 can take to 128 KB.
	imageEditFieldLimit = 128 << 10
	// imageEditMaxParts bounds a multipart body's parts.
	imageEditMaxParts = 64
)

// imageEditRequest is what the gateway reads from an edit request.
type imageEditRequest struct {
	// fields are the request's scalar options as JSON values: model,
	// prompt, n, size, quality, stream, partial_images... A multipart
	// field's text becomes a JSON string, or a JSON number or boolean
	// when it spells one, so one reader serves both encodings.
	fields map[string]json.RawMessage
	// images is how many input images the request carries; imageBytes
	// their encoded sizes (a data URL's length, or a file part's bytes),
	// and imageURLs how many are remote URLs the provider fetches.
	images     int
	imageBytes []int
	imageURLs  int
	mask       bool
	markup     bool
	multipart  bool
}

// parseImageEdit reads an edit request, or names why it is refused: a
// file_id reference (it would name a file in the provider account every
// team shares, which the gateway does not own), no image, too many, or a
// body that is not one of the two documented encodings.
func parseImageEdit(payload []byte, contentType string) (imageEditRequest, string) {
	media, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return imageEditRequest{}, "invalid_request"
	}
	if media == "multipart/form-data" {
		return parseImageEditMultipart(payload, params["boundary"])
	}
	if media != "application/json" {
		return imageEditRequest{}, "invalid_request"
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(payload, &body) != nil || body == nil {
		return imageEditRequest{}, "invalid_request"
	}
	if jsonKeyAnywhere(payload, "file_id") {
		// At any depth and in any case: a provider matching keys
		// loosely must not find a reference the gateway did not check.
		return imageEditRequest{}, "file_id_unsupported"
	}
	edit := imageEditRequest{fields: map[string]json.RawMessage{}}
	for key, raw := range body {
		if referenceField(key) && key != strings.ToLower(key) {
			// "Mask" or "IMAGES" beside the checked spelling.
			return edit, "invalid_request"
		}
		switch key {
		case "images":
			var images []map[string]json.RawMessage
			if json.Unmarshal(raw, &images) != nil {
				return edit, "invalid_images"
			}
			for _, image := range images {
				size, url, reason := imageEditReference(image)
				if reason != "" {
					return edit, reason
				}
				edit.images++
				edit.imageBytes = append(edit.imageBytes, size)
				if url {
					edit.imageURLs++
				}
			}
		case "mask", "markup":
			if strings.TrimSpace(string(raw)) == "null" {
				continue
			}
			var reference map[string]json.RawMessage
			if json.Unmarshal(raw, &reference) != nil {
				return edit, "invalid_" + key
			}
			if _, _, reason := imageEditReference(reference); reason != "" {
				return edit, reason
			}
			edit.mask, edit.markup = edit.mask || key == "mask", edit.markup || key == "markup"
		case "image":
			// The multipart field name; in JSON it has no documented form.
			return edit, "invalid_images"
		default:
			edit.fields[key] = raw
		}
	}
	return edit, imageEditCounted(edit)
}

// imageEditReference checks one JSON image reference: exactly one of
// image_url (a data URL or an https URL the provider fetches) and file_id,
// which is refused. It returns the reference's size and whether it is a
// remote URL.
func imageEditReference(reference map[string]json.RawMessage) (int, bool, string) {
	if _, ok := reference["file_id"]; ok {
		return 0, false, "file_id_unsupported"
	}
	var url string
	if len(reference) != 1 || json.Unmarshal(reference["image_url"], &url) != nil || url == "" {
		return 0, false, "invalid_images"
	}
	if strings.HasPrefix(url, "data:") {
		return len(url), false, ""
	}
	if !strings.HasPrefix(url, "https://") {
		return 0, false, "invalid_images"
	}
	return 0, true, ""
}

// referenceField reports a field name that, in any case, spells or starts
// like one of the image reference fields (images, image[], mask, markup).
func referenceField(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasPrefix(lower, "image") || strings.HasPrefix(lower, "mask") || strings.HasPrefix(lower, "markup")
}

// plainPartHeader accepts a part whose name only one reading gives: one
// Content-Disposition, no RFC 2231 name* or filename* parameter and no
// backslash escape, so the gateway and the provider see the same field.
func plainPartHeader(header map[string][]string) bool {
	values := 0
	for key, list := range header {
		if strings.EqualFold(key, "Content-Transfer-Encoding") {
			// Go decodes quoted-printable parts: the gateway would read
			// other bytes than the provider receives.
			return false
		}
		if strings.EqualFold(key, "Content-Disposition") {
			values += len(list)
			for _, v := range list {
				lower := strings.ToLower(v)
				if strings.Contains(lower, "name*") || strings.Contains(v, `\`) {
					return false
				}
			}
		}
	}
	return values == 1
}

// jsonKeyAnywhere reports an object key equal to name, ignoring case, at
// any depth of a JSON document; a document it cannot read counts as one.
func jsonKeyAnywhere(payload []byte, name string) bool {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	// One entry per open container: whether it is an object, and whether
	// its next token is a key.
	type container struct{ object, key bool }
	var stack []container
	valueDone := func() {
		if n := len(stack); n > 0 && stack[n-1].object {
			stack[n-1].key = true
		}
	}
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return false
		}
		if err != nil {
			return true
		}
		if n := len(stack); n > 0 && stack[n-1].object && stack[n-1].key {
			if key, ok := token.(string); ok {
				if strings.EqualFold(key, name) {
					return true
				}
				stack[n-1].key = false
				continue
			}
		}
		switch token {
		case json.Delim('{'):
			stack = append(stack, container{object: true, key: true})
		case json.Delim('['):
			stack = append(stack, container{})
		case json.Delim('}'), json.Delim(']'):
			stack = stack[:len(stack)-1]
			valueDone()
		default:
			valueDone()
		}
	}
}

// imageEditProblems explains each refusal of parseImageEdit.
var imageEditProblems = map[string]string{
	"invalid_request":  "Image edits require a JSON object or multipart/form-data with documented fields",
	"invalid_images":   "Image edits require 1-16 images, each an image_url (data or https URL) or an uploaded image file",
	"too_many_images":  "Image edits accept at most 16 images",
	"invalid_mask":     "mask must be one image_url reference or one uploaded file",
	"invalid_markup":   "markup must be one image_url reference or one uploaded file",
	"markup_with_mask": "markup cannot be combined with mask",
}

func imageEditCounted(edit imageEditRequest) string {
	switch {
	case edit.images == 0:
		return "invalid_images"
	case edit.images > imageEditMaxImages:
		return "too_many_images"
	case edit.mask && edit.markup:
		// Documented: markup cannot be combined with mask.
		return "markup_with_mask"
	}
	return ""
}

func parseImageEditMultipart(payload []byte, boundary string) (imageEditRequest, string) {
	edit := imageEditRequest{fields: map[string]json.RawMessage{}, multipart: true}
	if boundary == "" {
		return edit, "invalid_request"
	}
	reader := multipart.NewReader(bytes.NewReader(payload), boundary)
	for parts := 0; ; parts++ {
		part, err := reader.NextRawPart() // raw: a quoted-printable part is refused, not decoded
		if err == io.EOF {
			break
		}
		if err != nil || parts >= imageEditMaxParts {
			return edit, "invalid_request"
		}
		if !plainPartHeader(part.Header) {
			// The provider gets these headers as written: one it could read
			// under another name than the gateway did is refused.
			return edit, "invalid_request"
		}
		name := part.FormName()
		if strings.Contains(strings.ToLower(name), "file_id") {
			return edit, "file_id_unsupported"
		}
		switch name {
		case "image", "image[]":
			n, err := io.Copy(io.Discard, part)
			if err != nil || n == 0 || part.FileName() == "" {
				return edit, "invalid_images"
			}
			edit.images++
			edit.imageBytes = append(edit.imageBytes, int(n))
			continue
		case "mask", "markup":
			if n, err := io.Copy(io.Discard, part); err != nil || n == 0 || part.FileName() == "" {
				return edit, "invalid_" + name
			}
			edit.mask, edit.markup = edit.mask || name == "mask", edit.markup || name == "markup"
			continue
		}
		if part.FileName() != "" || referenceField(name) {
			// A file under any other name, or a text field spelling a
			// reference (images, mask...), is not a documented field.
			return edit, "invalid_request"
		}
		value, err := io.ReadAll(io.LimitReader(part, imageEditFieldLimit+1))
		if err != nil || len(value) > imageEditFieldLimit {
			return edit, "invalid_request"
		}
		if _, repeated := edit.fields[name]; repeated || name == "" {
			// Two values for one option: which one the provider keeps is
			// not documented, so neither is assumed.
			return edit, "invalid_request"
		}
		edit.fields[name] = multipartFieldJSON(name, string(value))
	}
	return edit, imageEditCounted(edit)
}

// multipartFieldJSON is a form field's text as a JSON value: the
// documented integer and boolean options as a number or a boolean when
// their text spells one exactly, everything else as a string.
func multipartFieldJSON(name, value string) json.RawMessage {
	switch name {
	case "stream":
		if value == "true" || value == "false" {
			return json.RawMessage(value)
		}
	case "n", "partial_images", "output_compression", "frame_count", "frame_duration_ms":
		if n, err := strconv.ParseInt(value, 10, 64); err == nil && strconv.FormatInt(n, 10) == value {
			return json.RawMessage(value)
		}
	}
	encoded, _ := json.Marshal(value)
	return encoded
}

// summary is the request's scalar options as one JSON object, the body
// valuation and the budget profile read for an edit in either encoding.
func (e imageEditRequest) summary() []byte {
	encoded, _ := json.Marshal(e.fields)
	return encoded
}

// imagePricingCapability is the capability whose price list prices an
// operation: an edit is priced like a generation of the same model.
func imagePricingCapability(capability string) string {
	if capability == "image_edits" {
		return "images"
	}
	return capability
}

// imageOperation reports the two Images API operations.
func imageOperation(capability string) bool {
	return capability == "images" || capability == "image_edits"
}
