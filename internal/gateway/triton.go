package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// NVIDIA Triton Inference Server through its generate extension:
// POST /v2/models/<model>/generate, or generate_stream for SSE. The request
// is the model's input tensors by name, so the gateway reads the model's
// metadata (GET /v2/models/<model>, cached) and sends each Chat Completions
// option as an input where the model declares one, and as a request
// parameter otherwise. The messages become text_input; a model that
// declares exclude_input_in_output gets true, so text_output is only the
// completion. Usage exists only when the model reports token counts (the
// vLLM backend's return_num_input_tokens and return_num_output_tokens);
// otherwise it is unknown, never zero.

var tritonModelName = lazyregexp.New(`^[A-Za-z0-9_.-]{1,128}$`)

// tritonOptions maps a Chat Completions field to the input names a model
// may declare for it, in order of preference (TensorRT-LLM names second).
var tritonOptions = map[string][]string{
	"max_tokens": {"max_tokens"}, "max_completion_tokens": {"max_tokens"}, "temperature": {"temperature"},
	"top_p": {"top_p"}, "presence_penalty": {"presence_penalty"}, "frequency_penalty": {"frequency_penalty"},
	"seed": {"seed", "random_seed"}, "stop": {"stop", "stop_words"},
}

var tritonIgnoredFields = map[string]bool{"model": true, "stream": true, "stream_options": true, "user": true, "metadata": true, "store": true, "n": true}

const (
	tritonMetadataTTL = 5 * time.Minute
	tritonMetadataMax = 256
)

type tritonMetadata struct {
	inputs  map[string]bool
	fetched time.Time
}

var tritonMetadataCache = struct {
	sync.Mutex
	entries map[string]tritonMetadata
}{entries: map[string]tritonMetadata{}}

// tritonInputs returns the input names the model declares, from a metadata
// read at most every tritonMetadataTTL per connection and model.
func (s *Server) tritonInputs(ctx context.Context, p *config.Provider, model string) (map[string]bool, error) {
	key := p.ID + "\x00" + p.BaseURL + "\x00" + model
	tritonMetadataCache.Lock()
	entry, ok := tritonMetadataCache.entries[key]
	tritonMetadataCache.Unlock()
	if ok && time.Since(entry.fetched) < tritonMetadataTTL {
		return entry.inputs, nil
	}
	resp, err := s.forwardMethod(ctx, http.MethodGet, p, "/v2/models/"+url.PathEscape(model), "", nil)
	if err != nil {
		return nil, fmt.Errorf("Triton model metadata unavailable: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Triton has no ready model %q (metadata answered %d)", model, resp.StatusCode)
	}
	var meta struct {
		Inputs []struct {
			Name string `json:"name"`
		} `json:"inputs"`
	}
	if json.Unmarshal(raw, &meta) != nil {
		return nil, errors.New("Triton model metadata is not JSON")
	}
	inputs := map[string]bool{}
	for _, in := range meta.Inputs {
		inputs[in.Name] = true
	}
	tritonMetadataCache.Lock()
	if len(tritonMetadataCache.entries) >= tritonMetadataMax {
		for k := range tritonMetadataCache.entries {
			delete(tritonMetadataCache.entries, k)
			break
		}
	}
	tritonMetadataCache.entries[key] = tritonMetadata{inputs: inputs, fetched: time.Now()}
	tritonMetadataCache.Unlock()
	return inputs, nil
}

func (s *Server) tritonChatRequest(ctx context.Context, p *config.Provider, body map[string]json.RawMessage, model string, stream bool) ([]byte, string, error) {
	if !tritonModelName.MatchString(model) {
		return nil, "", errors.New("the target model must be a Triton model name")
	}
	prompt, err := tritonPrompt(body["messages"])
	if err != nil {
		return nil, "", err
	}
	for field := range body {
		if !tritonIgnoredFields[field] && tritonOptions[field] == nil && field != "messages" {
			return nil, "", fmt.Errorf("%s is not supported by the Triton generate extension", field)
		}
	}
	if raw, ok := body["n"]; ok && string(raw) != "1" {
		return nil, "", errors.New("n other than 1 is not supported by the Triton generate extension")
	}
	inputs, err := s.tritonInputs(ctx, p, model)
	if err != nil {
		return nil, "", err
	}
	if !inputs["text_input"] {
		return nil, "", fmt.Errorf("Triton model %q has no text_input input", model)
	}
	out := map[string]any{"text_input": prompt}
	params := map[string]json.RawMessage{}
	for field, names := range tritonOptions {
		raw, ok := body[field]
		if !ok {
			continue
		}
		if field == "stop" {
			// TensorRT-LLM's stop_words is one string; a list keeps the first.
			var one string
			if json.Unmarshal(raw, &one) != nil {
				var list []string
				if json.Unmarshal(raw, &list) != nil || len(list) == 0 {
					return nil, "", errors.New("stop must be a string or a list of strings")
				}
				one = list[0]
			}
			raw, _ = json.Marshal(one)
		}
		sent := false
		for _, name := range names {
			if inputs[name] {
				out[name], sent = raw, true
				break
			}
		}
		if !sent {
			params[names[0]] = raw
		}
	}
	for _, flag := range []string{"exclude_input_in_output", "return_num_input_tokens", "return_num_output_tokens", "return_finish_reason"} {
		if inputs[flag] {
			out[flag] = true
		}
	}
	if inputs["stream"] {
		out["stream"] = stream
	}
	if len(params) > 0 {
		out["parameters"] = params
	}
	payload, err := json.Marshal(out)
	if err != nil {
		return nil, "", err
	}
	path := "/v2/models/" + url.PathEscape(model) + "/generate"
	if stream {
		path += "_stream"
	}
	return payload, path, nil
}

// tritonPrompt is the text of the messages, a blank line apart: the generate
// extension takes one prompt, and the model's own chat template is not
// applied (a Triton running its OpenAI-compatible frontend applies it).
func tritonPrompt(raw json.RawMessage) (string, error) {
	var messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &messages) != nil || len(messages) == 0 {
		return "", errors.New("messages is required")
	}
	parts := make([]string, 0, len(messages))
	for _, m := range messages {
		if m.Role != "system" && m.Role != "developer" && m.Role != "user" && m.Role != "assistant" {
			return "", fmt.Errorf("role %s is not supported by the Triton generate extension", m.Role)
		}
		var text string
		if json.Unmarshal(m.Content, &text) != nil {
			var blocks []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			if json.Unmarshal(m.Content, &blocks) != nil {
				return "", errors.New("message content must be text")
			}
			texts := []string{}
			for _, b := range blocks {
				if b.Type != "text" {
					return "", fmt.Errorf("%s content is not supported by the Triton generate extension", b.Type)
				}
				texts = append(texts, b.Text)
			}
			text = strings.Join(texts, "\n")
		}
		if text != "" {
			parts = append(parts, text)
		}
	}
	if len(parts) == 0 {
		return "", errors.New("messages carry no text")
	}
	return strings.Join(parts, "\n\n"), nil
}

// tritonOutput is a generate answer or stream event. A tensor of one element
// may come as a scalar or as a one-item list.
type tritonOutput struct {
	Text         json.RawMessage `json:"text_output"`
	InputTokens  json.RawMessage `json:"num_input_tokens"`
	OutputTokens json.RawMessage `json:"num_output_tokens"`
	FinishReason json.RawMessage `json:"finish_reason"`
	Error        string          `json:"error"`
}

func tritonFirst[T any](raw json.RawMessage) (T, bool) {
	var v T
	if len(raw) == 0 {
		return v, false
	}
	if json.Unmarshal(raw, &v) == nil {
		return v, true
	}
	var list []T
	if json.Unmarshal(raw, &list) == nil && len(list) > 0 {
		return list[0], true
	}
	return v, false
}

func (o tritonOutput) usage() map[string]int64 {
	in, okIn := tritonFirst[int64](o.InputTokens)
	out, okOut := tritonFirst[int64](o.OutputTokens)
	if !okIn || !okOut || in < 0 || out < 0 {
		return nil
	}
	return map[string]int64{"prompt_tokens": in, "completion_tokens": out, "total_tokens": in + out}
}

func (o tritonOutput) finish() string {
	if reason, ok := tritonFirst[string](o.FinishReason); ok && (reason == "stop" || reason == "length") {
		return reason
	}
	return "stop"
}

func tritonChatResponse(resp *http.Response, model string, stream, includeUsage bool) (*http.Response, error) {
	if resp.StatusCode >= 300 {
		return resp, nil
	}
	if !stream {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		var doc tritonOutput
		if json.Unmarshal(raw, &doc) != nil {
			return nil, errors.New("Triton answer is not JSON")
		}
		text, ok := tritonFirst[string](doc.Text)
		if !ok {
			return nil, errors.New("Triton answer has no text_output")
		}
		out := map[string]any{"id": "chatcmpl-" + corekit.RandomHex(12), "object": "chat.completion", "created": time.Now().Unix(), "model": model,
			"choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": text}, "finish_reason": doc.finish()}}}
		if u := doc.usage(); u != nil {
			out["usage"] = u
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
	translateChatInBackground(upstream, writer, "triton", func() error { return translateTritonStream(upstream, writer, model, includeUsage) })
	resp.Body = reader
	resp.ContentLength = -1
	resp.Header.Del("Content-Length")
	resp.Header.Set("Content-Type", "text/event-stream")
	return resp, nil
}

// translateTritonStream turns each generate_stream event, a text delta,
// into a Chat Completions chunk. The token counts of the last event that
// carries them are the usage.
func translateTritonStream(src io.Reader, dst io.Writer, model string, includeUsage bool) error {
	id, created := "chatcmpl-"+corekit.RandomHex(12), time.Now().Unix()
	send := func(delta map[string]any, finish any, usage any) error {
		chunk := map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": model, "choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}}
		if usage != nil {
			chunk["choices"], chunk["usage"] = []any{}, usage
		}
		b, _ := json.Marshal(chunk)
		_, err := io.WriteString(dst, "data: "+string(b)+"\n\n")
		return err
	}
	if err := send(map[string]any{"role": "assistant", "content": ""}, nil, nil); err != nil {
		return err
	}
	var usage map[string]int64
	finish := "stop"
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
		var ev tritonOutput
		if json.Unmarshal([]byte(data), &ev) != nil {
			continue
		}
		if ev.Error != "" {
			b, _ := json.Marshal(map[string]any{"error": map[string]string{"type": "provider_error", "message": ev.Error}})
			_, err := io.WriteString(dst, "data: "+string(b)+"\n\n")
			return err
		}
		if u := ev.usage(); u != nil {
			usage = u
		}
		if len(ev.FinishReason) > 0 {
			finish = ev.finish()
		}
		if text, ok := tritonFirst[string](ev.Text); ok && text != "" {
			if err := send(map[string]any{"content": text}, nil, nil); err != nil {
				return err
			}
		}
	}
	if err := s.Err(); err != nil {
		return err
	}
	if err := send(map[string]any{}, finish, nil); err != nil {
		return err
	}
	if includeUsage && usage != nil {
		if err := send(nil, nil, usage); err != nil {
			return err
		}
	}
	_, err := io.WriteString(dst, "data: [DONE]\n\n")
	return err
}
