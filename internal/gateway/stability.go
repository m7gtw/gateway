package gateway

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Stability AI images: /v1/images/generations in the OpenAI form
// becomes the multipart POST of /v2beta/stable-image/generate/{core|ultra|sd3}
// and the image bytes come back as OpenAI's b64_json. What Stability has no
// equivalent for (several images, URLs, OpenAI's quality and style) is
// refused before the call.

// stabilityAspect maps OpenAI's sizes to Stability's aspect ratios.
var stabilityAspect = map[string]string{
	"":          "1:1",
	"1024x1024": "1:1",
	"1792x1024": "16:9",
	"1024x1792": "9:16",
	"1536x1024": "3:2",
	"1024x1536": "2:3",
}

type stabilityPlan struct {
	path, contentType string
	payload           []byte
}

// stabilityEndpoint picks the route of a Stability model: core and ultra
// have their own, and SD3 models share /sd3 with a model field.
func stabilityEndpoint(model string) (string, bool) {
	switch {
	case model == "core" || model == "ultra":
		return "/v2beta/stable-image/generate/" + model, false
	case strings.HasPrefix(model, "sd3"):
		return "/v2beta/stable-image/generate/sd3", true
	}
	return "", false
}

func planStabilityImage(fields map[string]json.RawMessage, model string) (stabilityPlan, error) {
	var in struct {
		Prompt         string `json:"prompt"`
		N              *int   `json:"n"`
		Size           string `json:"size"`
		ResponseFormat string `json:"response_format"`
		Quality        string `json:"quality"`
		Style          string `json:"style"`
	}
	raw, _ := json.Marshal(fields)
	if err := json.Unmarshal(raw, &in); err != nil {
		return stabilityPlan{}, errors.New("image request is not valid JSON")
	}
	path, sd3 := stabilityEndpoint(model)
	switch {
	case path == "":
		return stabilityPlan{}, errors.New("the target model must be core, ultra or an sd3 model")
	case strings.TrimSpace(in.Prompt) == "" || utf8.RuneCountInString(in.Prompt) > 10000:
		return stabilityPlan{}, errors.New("prompt is 1-10000 characters on Stability")
	case in.N != nil && *in.N != 1:
		return stabilityPlan{}, errors.New("n is 1 on Stability")
	case in.ResponseFormat != "" && in.ResponseFormat != "b64_json":
		return stabilityPlan{}, errors.New("response_format is b64_json on Stability; it returns no URL")
	case in.Quality != "" || in.Style != "":
		return stabilityPlan{}, errors.New("quality and style are not supported on Stability")
	}
	aspect, ok := stabilityAspect[in.Size]
	if !ok {
		return stabilityPlan{}, errors.New("size is 1024x1024, 1792x1024, 1024x1792, 1536x1024 or 1024x1536 on Stability")
	}
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	w.WriteField("prompt", in.Prompt)
	w.WriteField("aspect_ratio", aspect)
	w.WriteField("output_format", "png")
	if sd3 {
		w.WriteField("model", model)
	}
	w.Close()
	return stabilityPlan{path: path, contentType: w.FormDataContentType(), payload: body.Bytes()}, nil
}

// normalizeStability wraps the PNG Stability returns as OpenAI's answer.
func normalizeStability(resp *http.Response) (*http.Response, error) {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "image/") || len(raw) == 0 {
		return nil, errors.New("stability answer is not an image")
	}
	item := map[string]any{"b64_json": base64.StdEncoding.EncodeToString(raw)}
	if reason := resp.Header.Get("Finish-Reason"); reason != "" && reason != "SUCCESS" {
		// CONTENT_FILTERED: Stability blurs the image instead of failing.
		item["finish_reason"] = strings.ToLower(reason)
	}
	body, _ := json.Marshal(map[string]any{"created": time.Now().Unix(), "data": []any{item}})
	out := &http.Response{StatusCode: resp.StatusCode, Status: resp.Status, Header: resp.Header.Clone(), Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: resp.Request, Proto: resp.Proto, ProtoMajor: resp.ProtoMajor, ProtoMinor: resp.ProtoMinor}
	out.Header.Set("Content-Type", "application/json")
	out.Header.Set("Content-Length", strconv.Itoa(len(body)))
	return out, nil
}
