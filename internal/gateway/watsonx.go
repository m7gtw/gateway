package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/corekit"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// IBM watsonx.ai: chat goes to the text chat API, whose messages,
// choices and usage already have the Chat Completions shape; the request
// names the model as model_id and carries the project, and the stream is
// SSE with id and event lines around each chunk. Embeddings go to the text
// embeddings API. The bearer token is an IBM Cloud IAM token minted from
// the API key (cloudauth.NewIBMIAM).

// watsonxAPIVersion is the version date every watsonx.ai call carries; the
// API answers in the contract of that date.
const watsonxAPIVersion = "2024-03-13"

// watsonxChatFields are the Chat Completions fields the text chat API takes.
var watsonxChatFields = map[string]bool{
	"messages": true, "tools": true, "tool_choice": true, "frequency_penalty": true, "presence_penalty": true,
	"temperature": true, "top_p": true, "seed": true, "stop": true, "logit_bias": true, "logprobs": true,
	"top_logprobs": true, "max_tokens": true, "max_completion_tokens": true, "n": true, "response_format": true,
	"reasoning_effort": true,
}

// watsonxIgnoredFields have no watsonx.ai counterpart and change nothing the
// model produces, so they are dropped instead of refused.
var watsonxIgnoredFields = map[string]bool{"model": true, "stream": true, "stream_options": true, "user": true, "metadata": true, "store": true, "parallel_tool_calls": true}

func watsonxChatRequest(body map[string]json.RawMessage, model, project string, stream bool) ([]byte, string, error) {
	out := make(map[string]any, len(body)+2)
	for field, raw := range body {
		switch {
		case watsonxIgnoredFields[field]:
		case !watsonxChatFields[field]:
			return nil, "", fmt.Errorf("%s is not supported by watsonx.ai", field)
		case field == "tool_choice":
			// auto, none and required are tool_choice_option on watsonx.ai.
			var option string
			if json.Unmarshal(raw, &option) == nil {
				out["tool_choice_option"] = option
			} else {
				out["tool_choice"] = raw
			}
		case field == "stop":
			var one string
			if json.Unmarshal(raw, &one) == nil {
				out["stop"] = []string{one}
			} else {
				out["stop"] = raw
			}
		case field == "tools":
			var tools []map[string]any
			if json.Unmarshal(raw, &tools) != nil {
				return nil, "", errors.New("tools must be a list of functions")
			}
			for _, tool := range tools {
				if fn, ok := tool["function"].(map[string]any); ok {
					// The text chat API refuses strict and additionalProperties.
					delete(fn, "strict")
					if params, ok := fn["parameters"]; ok {
						fn["parameters"] = withoutAdditionalProperties(params)
					}
				}
			}
			out["tools"] = tools
		default:
			out[field] = raw
		}
	}
	out["model_id"], out["project_id"] = model, project
	payload, err := json.Marshal(out)
	if err != nil {
		return nil, "", err
	}
	path := "/ml/v1/text/chat"
	if stream {
		path += "_stream"
	}
	return payload, path + "?version=" + watsonxAPIVersion, nil
}

func withoutAdditionalProperties(v any) any {
	switch t := v.(type) {
	case map[string]any:
		delete(t, "additionalProperties")
		for k, child := range t {
			t[k] = withoutAdditionalProperties(child)
		}
	case []any:
		for i, child := range t {
			t[i] = withoutAdditionalProperties(child)
		}
	}
	return v
}

// watsonxChat is the part of a text chat answer or chunk that the client
// receives; model_id, model_version, created_at and system stay behind.
type watsonxChat struct {
	ID      string            `json:"id"`
	Choices []json.RawMessage `json:"choices"`
	Usage   json.RawMessage   `json:"usage"`
	Errors  json.RawMessage   `json:"errors"`
}

func watsonxChatResponse(resp *http.Response, model string, stream, includeUsage bool) (*http.Response, error) {
	if resp.StatusCode >= 300 {
		return resp, nil
	}
	if !stream {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		var doc watsonxChat
		if json.Unmarshal(raw, &doc) != nil || len(doc.Choices) == 0 {
			return nil, errors.New("watsonx.ai answer is not a chat response")
		}
		out := map[string]any{"id": watsonxID(doc.ID), "object": "chat.completion", "created": time.Now().Unix(), "model": model, "choices": doc.Choices}
		if len(doc.Usage) > 0 && string(doc.Usage) != "null" {
			out["usage"] = doc.Usage
		}
		body, _ := json.Marshal(out)
		resp.Body = io.NopCloser(bytes.NewReader(body))
		resp.ContentLength = int64(len(body))
		resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
		resp.Header.Set("Content-Type", "application/json")
		return resp, nil
	}
	reserveTranslatorBuffer(resp, watsonxLineLimit)
	reader, writer := io.Pipe()
	upstream := resp.Body
	translateChatInBackground(upstream, writer, "watsonx", func() error { return translateWatsonxStream(upstream, writer, model, includeUsage) })
	resp.Body = reader
	resp.ContentLength = -1
	resp.Header.Del("Content-Length")
	resp.Header.Set("Content-Type", "text/event-stream")
	return resp, nil
}

const watsonxLineLimit = 4 << 20

func watsonxID(id string) string {
	if id == "" {
		return "chatcmpl-" + corekit.RandomHex(12)
	}
	return id
}

// translateWatsonxStream relays each chunk with the alias as the model. The
// usage, which watsonx.ai always sends, leaves once at the end and only when
// the client (or the gateway's own metering) asked for it.
func translateWatsonxStream(src io.Reader, dst io.Writer, model string, includeUsage bool) error {
	id, created := "", time.Now().Unix()
	var usage json.RawMessage
	s := bufio.NewScanner(src)
	s.Buffer(make([]byte, 64<<10), watsonxLineLimit)
	for s.Scan() {
		data, ok := strings.CutPrefix(s.Text(), "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "" || data == "[DONE]" {
			continue
		}
		var ev watsonxChat
		if json.Unmarshal([]byte(data), &ev) != nil {
			continue
		}
		if len(ev.Errors) > 0 && string(ev.Errors) != "null" {
			b, _ := json.Marshal(map[string]any{"error": map[string]any{"type": "provider_error", "message": "watsonx.ai stream error", "details": ev.Errors}})
			_, err := io.WriteString(dst, "data: "+string(b)+"\n\n")
			return err
		}
		if id == "" {
			id = watsonxID(ev.ID)
		}
		if len(ev.Usage) > 0 && string(ev.Usage) != "null" {
			usage = ev.Usage
		}
		if len(ev.Choices) == 0 {
			continue
		}
		b, _ := json.Marshal(map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": model, "choices": ev.Choices})
		if _, err := io.WriteString(dst, "data: "+string(b)+"\n\n"); err != nil {
			return err
		}
	}
	if err := s.Err(); err != nil {
		return err
	}
	if includeUsage && usage != nil {
		if id == "" {
			id = watsonxID("")
		}
		b, _ := json.Marshal(map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": model, "choices": []any{}, "usage": usage})
		if _, err := io.WriteString(dst, "data: "+string(b)+"\n\n"); err != nil {
			return err
		}
	}
	_, err := io.WriteString(dst, "data: [DONE]\n\n")
	return err
}

// watsonx.ai embeddings: one call to the text embeddings API, whose
// input_token_count is the billed input.
const watsonxEmbedMaxInputs = 1000

var watsonxEmbeddingFields = map[string]bool{"model": true, "input": true, "encoding_format": true, "user": true}

type watsonxEmbeddingPlan struct {
	model, project string
	inputs         []string
	base64         bool
}

func planWatsonxEmbeddings(body map[string]json.RawMessage, model, project string) (*watsonxEmbeddingPlan, error) {
	for field := range body {
		if !watsonxEmbeddingFields[field] {
			return nil, fmt.Errorf("%s is not supported by watsonx.ai embeddings", field)
		}
	}
	p := &watsonxEmbeddingPlan{model: model, project: project}
	var one string
	if err := json.Unmarshal(body["input"], &one); err == nil {
		p.inputs = []string{one}
	} else if err := json.Unmarshal(body["input"], &p.inputs); err != nil {
		return nil, errors.New("input must be a string or a list of strings; token arrays are not supported by watsonx.ai")
	}
	if len(p.inputs) == 0 || len(p.inputs) > watsonxEmbedMaxInputs {
		return nil, fmt.Errorf("input must have 1-%d items", watsonxEmbedMaxInputs)
	}
	for _, in := range p.inputs {
		if strings.TrimSpace(in) == "" {
			return nil, errors.New("input items must not be empty")
		}
	}
	if raw, ok := body["encoding_format"]; ok {
		var f string
		if json.Unmarshal(raw, &f) != nil || (f != "float" && f != "base64") {
			return nil, errors.New("encoding_format must be float or base64")
		}
		p.base64 = f == "base64"
	}
	return p, nil
}

func (p *watsonxEmbeddingPlan) run(ctx context.Context, call bedrockCall, alias string, meter *providerMeter) (*http.Response, error) {
	payload, _ := json.Marshal(map[string]any{"model_id": p.model, "project_id": p.project, "inputs": p.inputs})
	resp, err := call(ctx, "/ml/v1/text/embeddings?version="+watsonxAPIVersion, payload)
	if err != nil || resp.StatusCode >= 300 {
		return resp, err
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	var out struct {
		Results []struct {
			Embedding []float64 `json:"embedding"`
		} `json:"results"`
		InputTokens *int64 `json:"input_token_count"`
	}
	if json.Unmarshal(raw, &out) != nil || len(out.Results) != len(p.inputs) {
		return nil, errors.New("watsonx.ai embeddings response does not match the input")
	}
	vectors := make([][]float64, len(out.Results))
	for i, r := range out.Results {
		vectors[i] = r.Embedding
	}
	var measured embeddingMeter
	var tokens int64
	if out.InputTokens != nil {
		tokens = *out.InputTokens
	}
	measured.add(tokens, out.InputTokens != nil)
	measured.prove(meter)
	return openAIEmbeddings(vectors, p.base64, alias, tokens), nil
}
