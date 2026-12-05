package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Deepgram transcription: /v1/audio/transcriptions in the
// OpenAI multipart form becomes POST /v1/listen with the raw audio, and
// Deepgram's answer comes back as OpenAI's json, text or verbose_json.
// What Deepgram has no equivalent for is refused before the call.

var deepgramLanguage = lazyregexp.New(`^[A-Za-z]{2,3}(-[A-Za-z0-9]{2,8})?$`)

type deepgramPlan struct {
	path, contentType, format, language string
	audio                               []byte
}

func planDeepgramTranscription(payload []byte, contentType, model string) (deepgramPlan, error) {
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return deepgramPlan{}, errors.New("multipart/form-data required")
	}
	plan := deepgramPlan{format: "json"}
	language := ""
	reader := multipart.NewReader(bytes.NewReader(payload), params["boundary"])
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return deepgramPlan{}, errors.New("invalid multipart body")
		}
		value, err := io.ReadAll(part)
		if err != nil {
			return deepgramPlan{}, errors.New("invalid multipart body")
		}
		switch part.FormName() {
		case "model":
		case "file":
			plan.audio, plan.contentType = value, part.Header.Get("Content-Type")
		case "language":
			language = string(value)
			if !deepgramLanguage.MatchString(language) {
				return deepgramPlan{}, errors.New("language must be a language code such as en or pt-BR")
			}
		case "response_format":
			plan.format = string(value)
			if plan.format != "json" && plan.format != "text" && plan.format != "verbose_json" {
				return deepgramPlan{}, errors.New("response_format is json, text or verbose_json on Deepgram")
			}
		default:
			// prompt, temperature, timestamp_granularities, stream...
			return deepgramPlan{}, errors.New(part.FormName() + " is not supported on Deepgram")
		}
	}
	if len(plan.audio) == 0 {
		return deepgramPlan{}, errors.New("file is required")
	}
	if plan.contentType == "" || plan.contentType == "application/octet-stream" {
		// Deepgram sniffs the container when the type is not given.
		plan.contentType = "application/octet-stream"
	}
	plan.language = language
	q := url.Values{"model": {model}, "smart_format": {"true"}}
	switch {
	case language != "":
		q.Set("language", language)
	case strings.HasPrefix(model, "nova-2") || strings.HasPrefix(model, "nova-3"):
		// Nova's multilingual mode; detect_language guessed English on a
		// short Portuguese clip in the real test and lost most of it.
		q.Set("language", "multi")
	default:
		q.Set("detect_language", "true")
	}
	plan.path = "/v1/listen?" + q.Encode()
	return plan, nil
}

// normalizeDeepgram turns Deepgram's answer into OpenAI's for the format
// the caller asked; an answer without a transcript is an invalid response.
// Deepgram reports a detected language only when it detects one, so a
// language the caller gave is the answer's language.
func normalizeDeepgram(resp *http.Response, format, language string) (*http.Response, error) {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	var dg struct {
		Metadata struct {
			Duration float64 `json:"duration"`
		} `json:"metadata"`
		Results struct {
			Channels []struct {
				DetectedLanguage string `json:"detected_language"`
				Alternatives     []struct {
					Transcript *string `json:"transcript"`
				} `json:"alternatives"`
			} `json:"channels"`
		} `json:"results"`
	}
	if json.Unmarshal(raw, &dg) != nil || len(dg.Results.Channels) == 0 || len(dg.Results.Channels[0].Alternatives) == 0 || dg.Results.Channels[0].Alternatives[0].Transcript == nil {
		return nil, errors.New("deepgram answer has no transcript")
	}
	text := *dg.Results.Channels[0].Alternatives[0].Transcript
	var body []byte
	contentType := "application/json"
	switch format {
	case "text":
		body, contentType = []byte(text), "text/plain; charset=utf-8"
	case "verbose_json":
		if detected := dg.Results.Channels[0].DetectedLanguage; detected != "" {
			language = detected
		}
		body, _ = json.Marshal(map[string]any{"task": "transcribe", "language": language, "duration": dg.Metadata.Duration, "text": text})
	default:
		// The seconds heard, as OpenAI's own json answer reports them, so the
		// transcription can be priced per second.
		body, _ = json.Marshal(map[string]any{"text": text, "usage": map[string]any{"type": "duration", "seconds": dg.Metadata.Duration}})
	}
	out := &http.Response{StatusCode: resp.StatusCode, Status: resp.Status, Header: resp.Header.Clone(), Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: resp.Request, Proto: resp.Proto, ProtoMajor: resp.ProtoMajor, ProtoMinor: resp.ProtoMinor}
	out.Header.Set("Content-Type", contentType)
	out.Header.Set("Content-Length", strconv.Itoa(len(body)))
	return out, nil
}
