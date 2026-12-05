package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// This is the common text/structured-data subset accepted by TypeSafe Jev and
// Cloudflare Clef. Media requires provider-specific headers and larger limits.
var systemOneQuestionID = lazyregexp.New(`^[A-Za-z0-9_.-]{1,100}$`)

func hasSystemOneMedia(body map[string]json.RawMessage) bool {
	for _, name := range []string{"assets", "images", "audio", "videos"} {
		if _, present := body[name]; present {
			return true
		}
	}
	return false
}

// validSystemOne is the text profile every System One target accepts, the
// one decision translation works on.
func validSystemOne(body map[string]json.RawMessage) bool {
	return validSystemOneQuestions(body, false)
}

// validSystemOneQuestions also accepts box questions when the client opted in
// to TypeSafe images: locating a region only makes sense on an
// image asset.
func validSystemOneQuestions(body map[string]json.RawMessage, images bool) bool {
	if _, present := body["stream"]; present {
		return false
	}
	var state any
	if json.Unmarshal(body["state"], &state) != nil || state == nil {
		return false
	}
	switch value := state.(type) {
	case string:
		if strings.TrimSpace(value) == "" {
			return false
		}
	case map[string]any, []any:
	default:
		return false
	}
	var questions map[string]map[string]json.RawMessage
	if json.Unmarshal(body["questions"], &questions) != nil || len(questions) == 0 || len(questions) > 64 {
		return false
	}
	for id, question := range questions {
		if !systemOneQuestionID.MatchString(id) || question == nil {
			return false
		}
		var kind string
		if json.Unmarshal(question["type"], &kind) != nil {
			return false
		}
		instructions := false
		if raw, present := question["instructions"]; present && string(raw) != "null" {
			var instruction any
			if json.Unmarshal(raw, &instruction) != nil {
				return false
			}
			switch value := instruction.(type) {
			case string:
				instructions = strings.TrimSpace(value) != ""
			case map[string]any:
				instructions = len(value) > 0
			case []any:
				instructions = len(value) > 0
			default:
				return false
			}
		}
		switch kind {
		case "noul":
			if !instructions && (len(question["criteria"]) == 0 || string(question["criteria"]) == "null") {
				return false
			}
			if raw, present := question["criteria"]; present && string(raw) != "null" {
				var criteria map[string]json.RawMessage
				if json.Unmarshal(raw, &criteria) != nil || len(criteria) == 0 || len(criteria) > 2 {
					return false
				}
				for key := range criteria {
					if key != "true" && key != "false" {
						return false
					}
				}
			}
		case "choice":
			var criteria map[string]json.RawMessage
			if json.Unmarshal(question["criteria"], &criteria) != nil || len(criteria) == 0 || len(criteria) > 255 {
				return false
			}
			for label := range criteria {
				if strings.TrimSpace(label) == "" {
					return false
				}
			}
		case "score":
			var criteria []json.RawMessage
			if json.Unmarshal(question["criteria"], &criteria) != nil || len(criteria) == 0 || len(criteria) > 10 {
				return false
			}
		case "box":
			if !images {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// TypeSafe opt-ins. TypeSafe accepts images, box questions and long
// context only behind explicit "danger zone" headers; the gateway forwards a
// header the client sent as true, and only to TypeSafe (protocol systemone).
var typeSafeOptInHeaders = map[string]string{"images": "TypeSafe-Danger-Zone-Images", "long_context": "TypeSafe-Danger-Zone-Long-Context"}

type typeSafeOptInsKey struct{}

func withTypeSafeOptIns(r *http.Request) *http.Request {
	var on []string
	for name, header := range typeSafeOptInHeaders {
		if strings.EqualFold(strings.TrimSpace(r.Header.Get(header)), "true") {
			on = append(on, name)
		}
	}
	if len(on) == 0 {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), typeSafeOptInsKey{}, on))
}

func typeSafeOptIn(ctx context.Context, name string) bool {
	on, _ := ctx.Value(typeSafeOptInsKey{}).([]string)
	return slices.Contains(on, name)
}

var systemOneAssetKey = lazyregexp.New(`^[^\s]{1,128}$`)

// validSystemOneAssets accepts the JSON form of TypeSafe image assets: a map
// of placeholders to base64 PNG or JPEG images. Multipart parts are not
// proxied, and other media fields have no provider that reads them.
func validSystemOneAssets(body map[string]json.RawMessage) bool {
	for _, name := range []string{"images", "audio", "videos"} {
		if _, present := body[name]; present {
			return false
		}
	}
	var assets map[string]struct {
		Type   string  `json:"type"`
		Format string  `json:"format"`
		Data   string  `json:"data_base64"`
		Part   *string `json:"part"`
	}
	if json.Unmarshal(body["assets"], &assets) != nil || len(assets) == 0 || len(assets) > 16 {
		return false
	}
	for key, a := range assets {
		if !systemOneAssetKey.MatchString(key) || a.Type != "image" || a.Part != nil || (a.Format != "png" && a.Format != "jpg" && a.Format != "jpeg") || a.Data == "" {
			return false
		}
		if _, err := base64.StdEncoding.DecodeString(a.Data); err != nil {
			return false
		}
	}
	return true
}

func hasSystemOneBox(body map[string]json.RawMessage) bool {
	var questions map[string]struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(body["questions"], &questions)
	for _, q := range questions {
		if q.Type == "box" {
			return true
		}
	}
	return false
}

// systemOneProviderPath is the default System One path of a connection when
// the target names none: OpenRouter serves it at /api/alpha/decisions
// ; TypeSafe and others use the operation path.
func systemOneProviderPath(p *config.Provider) string {
	if p.Protocol == "systemone" && sameCatalogBase(p.BaseURL, "https://openrouter.ai/api/alpha") {
		return "/decisions"
	}
	return ""
}

// typeSafeDirect reports a connection straight to TypeSafe. Only it reads
// images, box questions and the opt-in headers: OpenRouter's decisions API
// answered an image request with 200 while ignoring the image.
func typeSafeDirect(p *config.Provider) bool {
	return p.Protocol == "systemone" && systemOneProviderPath(p) == ""
}

// Workers AI REST wraps a model's System One response in the Cloudflare API
// envelope. Strip only a valid success envelope before serving the public
// System One contract; never expose a malformed or failed 200 as success.
func normalizeCloudflareSystemOne(upstream *http.Response) (*http.Response, error) {
	defer upstream.Body.Close()
	const maxResponse = 8 << 20
	data, err := io.ReadAll(io.LimitReader(upstream.Body, maxResponse+1))
	if err != nil || len(data) > maxResponse {
		return nil, errors.New("Cloudflare response exceeds limit or cannot be read")
	}
	var envelope struct {
		Success bool            `json:"success"`
		Result  json.RawMessage `json:"result"`
	}
	if json.Unmarshal(data, &envelope) != nil || !envelope.Success || len(envelope.Result) == 0 {
		return nil, errors.New("Cloudflare returned an invalid System One envelope")
	}
	var result struct {
		Model   string                     `json:"model"`
		Answers map[string]json.RawMessage `json:"answers"`
	}
	if json.Unmarshal(envelope.Result, &result) != nil || result.Model == "" || len(result.Answers) == 0 {
		return nil, errors.New("Cloudflare returned an invalid System One result")
	}
	upstream.Body = io.NopCloser(bytes.NewReader(envelope.Result))
	upstream.ContentLength = int64(len(envelope.Result))
	upstream.Header.Set("Content-Type", "application/json")
	return upstream, nil
}
