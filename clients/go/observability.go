package prompts

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Traces, evaluations and evaluators of one team, over the same
// Client: OTLP ingest (traces:write), trace and span reads (traces:read),
// results (evaluations:read, scores:write) and evaluators as code
// (evaluators:read, evaluators:write). The same transport rules; an error
// never keeps a response body.

var (
	traceIDPattern = lazy(`^[0-9a-f]{32}$`)
	codePattern    = lazy(`^[a-z][a-z0-9_]{0,63}$`)
)

// call sends one request and decodes a JSON answer into out (when not nil).
func (c *Client) call(ctx context.Context, method, path string, query url.Values, body []byte, contentType string, out any) error {
	target := c.base + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return ErrTransport
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return ErrTransport
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, c.maxBytes+1))
	if err != nil {
		return ErrTransport
	}
	rid := resp.Header.Get("X-Request-Id")
	if !requestPattern.MatchString(rid) || strings.Contains(rid, c.key) {
		rid = ""
	}
	if resp.StatusCode >= 400 {
		code := "gateway_error"
		var e struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &e) == nil && codePattern.MatchString(e.Error.Code) {
			code = e.Error.Code
		}
		return &Error{Status: resp.StatusCode, Code: code, RequestID: rid}
	}
	if int64(len(raw)) > c.maxBytes {
		return &Error{Status: resp.StatusCode, Code: "response_too_large", RequestID: rid}
	}
	if out == nil || len(raw) == 0 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		return nil
	}
	if json.Unmarshal(raw, out) != nil {
		return ErrProtocol
	}
	return nil
}

// IngestSpans posts an OTLP trace export to /v1/traces: protobuf bytes when
// protobuf is true, JSON bytes otherwise. out receives a JSON answer (a
// partialSuccess), when there is one.
func (c *Client) IngestSpans(ctx context.Context, export []byte, protobuf bool, out any) error {
	kind := "application/json"
	if protobuf {
		kind = "application/x-protobuf"
	}
	return c.call(ctx, http.MethodPost, "/v1/traces", nil, export, kind, out)
}

// GetTrace reads one trace of the key's team; fields are the groups (core,
// cost, attributes, evaluations).
func (c *Client) GetTrace(ctx context.Context, traceID string, fields []string, out any) error {
	if !traceIDPattern.MatchString(traceID) {
		return &Error{Status: 0, Code: "invalid_trace_id"}
	}
	q := url.Values{}
	if len(fields) > 0 {
		q.Set("fields", strings.Join(fields, ","))
	}
	return c.call(ctx, http.MethodGet, "/v1/traces/"+traceID, q, nil, "", out)
}

// ListTraces reads a page of traces or spans (scope) matching q.
func (c *Client) ListTraces(ctx context.Context, scope, q, from, to, cursor string, limit int, out any) error {
	v := url.Values{}
	for k, val := range map[string]string{"scope": scope, "q": q, "from": from, "to": to, "cursor": cursor} {
		if val != "" {
			v.Set(k, val)
		}
	}
	if limit > 0 {
		v.Set("limit", strconv.Itoa(limit))
	}
	return c.call(ctx, http.MethodGet, "/v1/traces", v, nil, "", out)
}

// ListEvaluations reads the team's results; terms are the API's keys.
func (c *Client) ListEvaluations(ctx context.Context, terms map[string]string, out any) error {
	v := url.Values{}
	for k, val := range terms {
		v.Set(k, val)
	}
	return c.call(ctx, http.MethodGet, "/v1/evaluations", v, nil, "", out)
}

// SubmitScore posts one result (the body of POST /v1/scores).
func (c *Client) SubmitScore(ctx context.Context, score map[string]any, out any) error {
	body, err := json.Marshal(score)
	if err != nil {
		return err
	}
	return c.call(ctx, http.MethodPost, "/v1/scores", nil, body, "application/json", out)
}

var evaluatorNamePattern = lazy(`^[^\r\n\x00]{1,80}$`)

// PutEvaluator saves a new draft version of the team's evaluator name.
func (c *Client) PutEvaluator(ctx context.Context, name string, definition any, out any) error {
	if !evaluatorNamePattern.MatchString(name) {
		return &Error{Code: "invalid_evaluator"}
	}
	body, err := json.Marshal(definition)
	if err != nil {
		return err
	}
	return c.call(ctx, http.MethodPut, "/v1/evaluators/"+url.PathEscape(name), nil, body, "application/json", out)
}

// GetEvaluator reads the team's evaluator name.
func (c *Client) GetEvaluator(ctx context.Context, name string, out any) error {
	return c.call(ctx, http.MethodGet, "/v1/evaluators/"+url.PathEscape(name), nil, nil, "", out)
}

// PublishEvaluator publishes a version (0: the latest) of the evaluator.
func (c *Client) PublishEvaluator(ctx context.Context, name string, version int64, out any) error {
	var body []byte
	if version > 0 {
		body, _ = json.Marshal(map[string]int64{"version": version})
	}
	return c.call(ctx, http.MethodPost, "/v1/evaluators/"+url.PathEscape(name)+"/publish", nil, body, "application/json", out)
}
