package gateway

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
)

// Seedream images on Volcengine Ark and BytePlus ModelArk. Both
// regions serve one API: POST /images/generations with a JSON body, the
// key as a Bearer token, and an answer in the Images API's own shape
// (data[].url or data[].b64_json). A generation therefore passes through
// like any openai-protocol call. An edit does not: Ark has no /images/edits
// and no upload; the images to edit travel in the generation body's image
// member, each a URL or a data URL. planArkImageEdit rewrites an Images
// edit request, in either of its encodings, into that body.
//
// Official contracts:
// https://docs.byteplus.com/en/docs/ModelArk/1541523
// https://www.volcengine.com/docs/82379/1541523

// arkImagesPath is where Ark serves generations and edits alike.
const arkImagesPath = "/images/generations"

// arkConnection says whether a provider connection gets the Ark image
// adapter: an openai-protocol connection created from the volcengine or
// the byteplus preset.
func arkConnection(p *config.Provider) bool {
	return p != nil && p.Protocol == "openai" && (p.Preset == "volcengine" || p.Preset == "byteplus")
}

// arkUploadFormats are the formats Ark documents for an input image, by
// the media type the gateway detects or the part declares.
var arkUploadFormats = map[string]string{
	"image/png": "png", "image/jpeg": "jpeg", "image/webp": "webp", "image/bmp": "bmp",
	"image/gif": "gif", "image/tiff": "tiff", "image/heic": "heic", "image/heif": "heif",
}

// planArkImageEdit builds the /images/generations body of an edit. fields
// is the decoded JSON request, used when the request is JSON; payload and
// contentType are the request as received, read when it is multipart.
func planArkImageEdit(fields map[string]json.RawMessage, payload []byte, contentType, model string) ([]byte, error) {
	body := map[string]json.RawMessage{}
	var images []string
	if media, params, _ := mime.ParseMediaType(contentType); media == "multipart/form-data" {
		reader := multipart.NewReader(bytes.NewReader(payload), params["boundary"])
		for {
			part, err := reader.NextRawPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, errors.New("image edit is not valid multipart/form-data")
			}
			name := part.FormName()
			value, err := io.ReadAll(part)
			if err != nil {
				return nil, errors.New("image edit is not valid multipart/form-data")
			}
			switch name {
			case "image", "image[]":
				sniffed := http.DetectContentType(value)
				format, ok := arkUploadFormats[sniffed]
				if !ok && sniffed == "application/octet-stream" {
					// Go does not sniff TIFF or HEIC: the part's own type names
					// them. Bytes it recognizes as something else stay refused.
					declared, _, _ := mime.ParseMediaType(part.Header.Get("Content-Type"))
					format, ok = arkUploadFormats[declared]
				}
				if !ok {
					return nil, errors.New("an uploaded image is jpeg, png, webp, bmp, tiff, gif, heic or heif on Ark")
				}
				images = append(images, "data:image/"+format+";base64,"+base64.StdEncoding.EncodeToString(value))
			case "mask", "markup":
				body[name] = json.RawMessage("true")
			default:
				body[name] = arkFieldJSON(name, string(value))
			}
		}
	} else {
		for name, raw := range fields {
			body[name] = raw
		}
		var references []struct {
			URL string `json:"image_url"`
		}
		if json.Unmarshal(fields["images"], &references) != nil {
			return nil, errors.New("images must be a list of image_url references")
		}
		for _, reference := range references {
			images = append(images, reference.URL)
		}
		delete(body, "images")
	}
	// Option names are matched in any case: a provider reading keys loosely
	// must not find a stream or a count the gateway did not check.
	for name, raw := range body {
		value := strings.TrimSpace(string(raw))
		switch lower := strings.ToLower(name); {
		case lower == "mask" || lower == "markup":
			if value != "null" {
				return nil, errors.New("mask and markup are not supported on Ark; describe the region to change in the prompt")
			}
		case lower == "stream":
			if value != "false" && value != "null" {
				return nil, errors.New("stream is not supported for image edits on Ark through this route")
			}
		case lower == "n":
			if value != "1" && value != "null" {
				return nil, errors.New("n is 1 on Ark; a Seedream 4 model returns several images with sequential_image_generation")
			}
		default:
			continue
		}
		delete(body, name)
	}
	if len(images) == 0 {
		return nil, errors.New("an image edit needs at least one image")
	}
	body["model"], _ = json.Marshal(model)
	// One image is a string, several a list, as the API documents them.
	if len(images) == 1 {
		body["image"], _ = json.Marshal(images[0])
	} else {
		body["image"], _ = json.Marshal(images)
	}
	return json.Marshal(body)
}

// arkFieldJSON is a form field's text as the JSON value Ark documents for
// it: the boolean and object options as such when their text spells one,
// everything else as multipartFieldJSON reads it.
func arkFieldJSON(name, value string) json.RawMessage {
	switch name {
	case "watermark":
		if value == "true" || value == "false" {
			return json.RawMessage(value)
		}
	case "sequential_image_generation_options", "optimize_prompt_options":
		if strings.HasPrefix(value, "{") && json.Valid([]byte(value)) {
			return json.RawMessage(value)
		}
	}
	return multipartFieldJSON(name, value)
}
