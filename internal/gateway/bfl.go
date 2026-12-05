package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Black Forest Labs images: /v1/images/generations in the OpenAI
// form becomes POST {base}/{model} on the BFL API, which answers with a task
// id and a polling URL; the gateway polls it until the image is ready and
// answers in OpenAI's form with data[].url. BFL makes one image per task, so
// n is 1. The polling URL is followed only to the configured host or an
// https bfl.ai host: a provider answer never picks another destination.

var (
	bflModel    = lazyregexp.New(`^flux[a-z0-9.-]{0,48}$`)
	bflPollHost = lazyregexp.New(`^api(\.[a-z0-9-]{1,32})?\.bfl\.ai$`)
)

// BFL takes width and height in multiples of 32, or an aspect ratio on the
// ultra and kontext models.
var bflImageSize = map[string]struct {
	width, height int
	ratio         string
}{
	"":          {1024, 1024, "1:1"},
	"1024x1024": {1024, 1024, "1:1"},
	"1792x1024": {1344, 768, "16:9"},
	"1024x1792": {768, 1344, "9:16"},
	"1536x1024": {1216, 832, "3:2"},
	"1024x1536": {832, 1216, "2:3"},
}

// bflPollEvery and bflPollFor bound the wait for one image; variables so
// tests do not wait.
var (
	bflPollEvery = time.Second
	bflPollFor   = 120 * time.Second
)

type bflPlan struct {
	path    string
	payload []byte
}

func planBFLImage(fields map[string]json.RawMessage, model string) (bflPlan, error) {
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
		return bflPlan{}, errors.New("image request is not valid JSON")
	}
	size, ok := bflImageSize[in.Size]
	switch {
	case !bflModel.MatchString(model):
		return bflPlan{}, errors.New("the target model must be a BFL model such as flux-pro-1.1")
	case strings.TrimSpace(in.Prompt) == "" || utf8.RuneCountInString(in.Prompt) > 10000:
		return bflPlan{}, errors.New("prompt is 1-10000 characters on Black Forest Labs")
	case in.N != nil && *in.N != 1:
		return bflPlan{}, errors.New("n is 1 on Black Forest Labs, one image per task")
	case in.ResponseFormat != "" && in.ResponseFormat != "url":
		return bflPlan{}, errors.New("response_format is url on Black Forest Labs; the gateway does not fetch its images")
	case in.Quality != "" || in.Style != "":
		return bflPlan{}, errors.New("quality and style are not supported on Black Forest Labs")
	case !ok:
		return bflPlan{}, errors.New("size is 1024x1024, 1792x1024, 1024x1792, 1536x1024 or 1024x1536 on Black Forest Labs")
	}
	body := map[string]any{"prompt": in.Prompt, "output_format": "png"}
	if strings.Contains(model, "ultra") || strings.Contains(model, "kontext") {
		body["aspect_ratio"] = size.ratio
	} else {
		body["width"], body["height"] = size.width, size.height
	}
	payload, _ := json.Marshal(body)
	return bflPlan{path: "/" + model, payload: payload}, nil
}

// pollBFL follows the task the submit answer names until it is ready, and
// answers in OpenAI's form; a moderated prompt is a 400, as OpenAI's own
// content policy refusals are.
func (s *Server) pollBFL(ctx context.Context, p *config.Provider, submitted *http.Response) (*http.Response, error) {
	raw, err := io.ReadAll(io.LimitReader(submitted.Body, 1<<20))
	submitted.Body.Close()
	if err != nil {
		return nil, err
	}
	var task struct {
		ID         string `json:"id"`
		PollingURL string `json:"polling_url"`
	}
	if json.Unmarshal(raw, &task) != nil || task.ID == "" {
		return nil, errors.New("black forest labs answer has no task")
	}
	poll, path, err := bflPollTarget(p, task.ID, task.PollingURL)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(bflPollFor)
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(bflPollEvery):
		}
		resp, err := s.forwardMethod(ctx, http.MethodGet, poll, path, "", nil)
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		if resp.StatusCode >= 400 {
			return nil, errors.New("black forest labs polling failed with status " + strconv.Itoa(resp.StatusCode))
		}
		var result struct {
			Status string `json:"status"`
			Result struct {
				Sample string `json:"sample"`
			} `json:"result"`
		}
		if json.Unmarshal(body, &result) != nil {
			return nil, errors.New("black forest labs polling answer is not JSON")
		}
		switch result.Status {
		case "Ready":
			if !strings.HasPrefix(result.Result.Sample, "https://") {
				return nil, errors.New("black forest labs image is not an https URL")
			}
			out, _ := json.Marshal(map[string]any{"created": time.Now().Unix(), "data": []any{map[string]string{"url": result.Result.Sample}}})
			return bflAnswer(submitted, 200, out), nil
		case "Request Moderated", "Content Moderated":
			out, _ := json.Marshal(map[string]any{"error": map[string]string{"type": "invalid_request_error", "code": "content_policy_violation", "message": "Black Forest Labs moderated this request: " + result.Status}})
			return bflAnswer(submitted, 400, out), nil
		case "Pending", "Processing", "Queued":
		default:
			return nil, errors.New("black forest labs task ended with status " + result.Status)
		}
		if time.Now().After(deadline) {
			return nil, errors.New("black forest labs image was not ready in time")
		}
	}
}

// bflPollTarget is the provider, re-pointed at the polling host, and the
// path to read the task. Without a polling URL the configured host serves
// get_result.
func bflPollTarget(p *config.Provider, id, pollingURL string) (*config.Provider, string, error) {
	base, err := url.Parse(p.BaseURL)
	if err != nil {
		return nil, "", err
	}
	if pollingURL == "" {
		return p, "/get_result?id=" + url.QueryEscape(id), nil
	}
	u, err := url.Parse(pollingURL)
	if err != nil || u.User != nil || u.Fragment != "" {
		return nil, "", errors.New("black forest labs polling URL is invalid")
	}
	sameHost := u.Scheme == base.Scheme && u.Host == base.Host
	if !sameHost && !(u.Scheme == "https" && u.Port() == "" && bflPollHost.MatchString(u.Hostname())) {
		return nil, "", errors.New("black forest labs polling URL points outside bfl.ai")
	}
	poll := *p
	poll.BaseURL = u.Scheme + "://" + u.Host
	return &poll, u.EscapedPath() + "?" + u.RawQuery, nil
}

func bflAnswer(from *http.Response, status int, body []byte) *http.Response {
	out := &http.Response{StatusCode: status, Status: strconv.Itoa(status) + " " + http.StatusText(status), Header: from.Header.Clone(), Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: from.Request, Proto: from.Proto, ProtoMajor: from.ProtoMajor, ProtoMinor: from.ProtoMinor}
	out.Header.Set("Content-Type", "application/json")
	out.Header.Set("Content-Length", strconv.Itoa(len(body)))
	return out
}
