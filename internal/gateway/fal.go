package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Fal images: /v1/images/generations in the OpenAI form becomes
// the synchronous POST https://fal.run/{model}, and the image URLs Fal
// answers with come back as OpenAI's data[].url. b64_json is refused, as on
// Replicate: it would make the gateway fetch an external URL.

var falModel = lazyregexp.New(`^[a-z0-9][a-z0-9_.-]{0,63}(/[a-z0-9][a-z0-9_.-]{0,63}){1,3}$`)

// falImageSize maps OpenAI's sizes to Fal's named image sizes.
var falImageSize = map[string]string{
	"":          "square_hd",
	"1024x1024": "square_hd",
	"1792x1024": "landscape_16_9",
	"1024x1792": "portrait_16_9",
	"1536x1024": "landscape_4_3",
	"1024x1536": "portrait_4_3",
}

type falPlan struct {
	path    string
	payload []byte
}

func planFalImage(fields map[string]json.RawMessage, model string) (falPlan, error) {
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
		return falPlan{}, errors.New("image request is not valid JSON")
	}
	n := 1
	if in.N != nil {
		n = *in.N
	}
	size, ok := falImageSize[in.Size]
	switch {
	case !falModel.MatchString(model):
		return falPlan{}, errors.New("the target model must be a Fal model path such as fal-ai/flux/schnell")
	case strings.TrimSpace(in.Prompt) == "" || utf8.RuneCountInString(in.Prompt) > 10000:
		return falPlan{}, errors.New("prompt is 1-10000 characters on Fal")
	case n < 1 || n > 4:
		return falPlan{}, errors.New("n is 1-4 on Fal")
	case in.ResponseFormat != "" && in.ResponseFormat != "url":
		return falPlan{}, errors.New("response_format is url on Fal; the gateway does not fetch its images")
	case in.Quality != "" || in.Style != "":
		return falPlan{}, errors.New("quality and style are not supported on Fal")
	case !ok:
		return falPlan{}, errors.New("size is 1024x1024, 1792x1024, 1024x1792, 1536x1024 or 1024x1536 on Fal")
	}
	payload, _ := json.Marshal(map[string]any{"prompt": in.Prompt, "image_size": size, "num_images": n})
	return falPlan{path: "/" + model, payload: payload}, nil
}

// normalizeFal turns Fal's {images: [{url}]} into OpenAI's answer; an
// answer without an https image is invalid.
func normalizeFal(resp *http.Response) (*http.Response, error) {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	var fal struct {
		Images []struct {
			URL string `json:"url"`
		} `json:"images"`
	}
	if json.Unmarshal(raw, &fal) != nil || len(fal.Images) == 0 {
		return nil, errors.New("fal answer has no image")
	}
	data := []any{}
	for _, img := range fal.Images {
		if !strings.HasPrefix(img.URL, "https://") {
			return nil, errors.New("fal image is not an https URL")
		}
		data = append(data, map[string]string{"url": img.URL})
	}
	body, _ := json.Marshal(map[string]any{"created": time.Now().Unix(), "data": data})
	out := &http.Response{StatusCode: 200, Status: "200 OK", Header: resp.Header.Clone(), Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: resp.Request, Proto: resp.Proto, ProtoMajor: resp.ProtoMajor, ProtoMinor: resp.ProtoMinor}
	out.Header.Set("Content-Type", "application/json")
	out.Header.Set("Content-Length", strconv.Itoa(len(body)))
	return out, nil
}
