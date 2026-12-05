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

// Replicate images: /v1/images/generations in the OpenAI form
// becomes POST /v1/models/{owner}/{name}/predictions with Prefer: wait, so
// the prediction comes back finished in the same call. Replicate answers
// with URLs on replicate.delivery, passed through as OpenAI's data[].url.
// b64_json is refused: it would make the gateway fetch an external URL.

var replicateModel = lazyregexp.New(`^[a-z0-9][a-z0-9_.-]{0,63}/[a-z0-9][a-z0-9_.-]{0,99}$`)

type replicatePlan struct {
	path    string
	payload []byte
}

func planReplicateImage(fields map[string]json.RawMessage, model string) (replicatePlan, error) {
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
		return replicatePlan{}, errors.New("image request is not valid JSON")
	}
	n := 1
	if in.N != nil {
		n = *in.N
	}
	aspect, ok := stabilityAspect[in.Size]
	switch {
	case !replicateModel.MatchString(model):
		return replicatePlan{}, errors.New("the target model must be owner/name on Replicate")
	case strings.TrimSpace(in.Prompt) == "" || utf8.RuneCountInString(in.Prompt) > 10000:
		return replicatePlan{}, errors.New("prompt is 1-10000 characters on Replicate")
	case n < 1 || n > 4:
		return replicatePlan{}, errors.New("n is 1-4 on Replicate")
	case in.ResponseFormat != "" && in.ResponseFormat != "url":
		return replicatePlan{}, errors.New("response_format is url on Replicate; the gateway does not fetch its images")
	case in.Quality != "" || in.Style != "":
		return replicatePlan{}, errors.New("quality and style are not supported on Replicate")
	case !ok:
		return replicatePlan{}, errors.New("size is 1024x1024, 1792x1024, 1024x1792, 1536x1024 or 1024x1536 on Replicate")
	}
	payload, _ := json.Marshal(map[string]any{"input": map[string]any{"prompt": in.Prompt, "aspect_ratio": aspect, "num_outputs": n, "output_format": "png"}})
	return replicatePlan{path: "/v1/models/" + model + "/predictions", payload: payload}, nil
}

// normalizeReplicate turns a finished prediction into OpenAI's answer; one
// still running after the wait, failed or without output is invalid.
func normalizeReplicate(resp *http.Response) (*http.Response, error) {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	var pred struct {
		Status string          `json:"status"`
		Output json.RawMessage `json:"output"`
	}
	if json.Unmarshal(raw, &pred) != nil || pred.Status != "succeeded" {
		return nil, errors.New("replicate prediction did not succeed in time")
	}
	var urls []string
	if json.Unmarshal(pred.Output, &urls) != nil {
		var one string
		if json.Unmarshal(pred.Output, &one) != nil || one == "" {
			return nil, errors.New("replicate prediction has no image")
		}
		urls = []string{one}
	}
	data := []any{}
	for _, u := range urls {
		if !strings.HasPrefix(u, "https://") {
			return nil, errors.New("replicate output is not an https URL")
		}
		data = append(data, map[string]string{"url": u})
	}
	if len(data) == 0 {
		return nil, errors.New("replicate prediction has no image")
	}
	body, _ := json.Marshal(map[string]any{"created": time.Now().Unix(), "data": data})
	out := &http.Response{StatusCode: 200, Status: "200 OK", Header: resp.Header.Clone(), Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: resp.Request, Proto: resp.Proto, ProtoMajor: resp.ProtoMajor, ProtoMinor: resp.ProtoMinor}
	out.Header.Set("Content-Type", "application/json")
	out.Header.Set("Content-Length", strconv.Itoa(len(body)))
	return out, nil
}
