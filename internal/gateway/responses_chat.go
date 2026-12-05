package gateway

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/corekit"
	"io"
	"net/http"
	"strings"
	"time"
)

// Chat Completions on an upstream that speaks the OpenAI Responses API
//: an openai-protocol target with api: responses, or the default
// for an openai target of a responses alias reached from another ingress.
// Like the other encoders, a field the Responses API cannot honor is refused
// with 422 before the call, never dropped silently (unsupported_parameters:
// drop removes it and reports it).

var responsesChatFields = map[string]bool{"model": true, "messages": true, "stream": true, "stream_options": true, "max_tokens": true, "max_completion_tokens": true,
	"temperature": true, "top_p": true, "tools": true, "tool_choice": true, "parallel_tool_calls": true, "user": true, "reasoning_effort": true,
	"response_format": true, "metadata": true, "store": true, "service_tier": true, "prompt_cache_key": true, "safety_identifier": true, "verbosity": true}

// responsesChatRequestWith is responsesChatRequest for an attempt whose
// request parameter policy set reasoning_effort in its object form.
func responsesChatRequestWith(body map[string]json.RawMessage, model string, stream, policyEffortObject bool) ([]byte, error) {
	for field := range body {
		if !responsesChatFields[field] {
			return nil, fmt.Errorf("%s is not supported by the OpenAI Responses API", field)
		}
	}
	var messages []openaiMessage
	if err := json.Unmarshal(body["messages"], &messages); err != nil || len(messages) == 0 {
		return nil, errors.New("messages are required")
	}
	input := []any{}
	for _, m := range messages {
		switch m.Role {
		case "system", "developer", "user":
			parts, err := responsesInputParts(m.Content, m.Role == "user")
			if err != nil {
				return nil, err
			}
			if len(parts) > 0 {
				input = append(input, map[string]any{"type": "message", "role": m.Role, "content": parts})
			}
		case "assistant":
			if len(m.Content) > 0 && string(m.Content) != "null" {
				text, err := contentText(m.Content)
				if err != nil {
					return nil, err
				}
				if text != "" {
					input = append(input, map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": text}}})
				}
			}
			for _, call := range m.ToolCalls {
				if call.ID == "" || call.Function.Name == "" {
					return nil, errors.New("tool calls need an id and a function name")
				}
				args := call.Function.Arguments
				if args == "" {
					args = "{}"
				}
				input = append(input, map[string]any{"type": "function_call", "call_id": call.ID, "name": call.Function.Name, "arguments": args})
			}
		case "tool":
			if m.ToolCallID == "" {
				return nil, errors.New("tool messages need tool_call_id")
			}
			text, err := contentText(m.Content)
			if err != nil {
				return nil, err
			}
			input = append(input, map[string]any{"type": "function_call_output", "call_id": m.ToolCallID, "output": text})
		default:
			return nil, fmt.Errorf("role %q is not supported", m.Role)
		}
	}
	out := map[string]any{"model": model, "input": input, "store": false}
	if stream {
		out["stream"] = true
	}
	for _, field := range []string{"max_tokens", "max_completion_tokens"} {
		if raw, ok := body[field]; ok && string(raw) != "null" {
			var n int
			if json.Unmarshal(raw, &n) != nil || n < 1 {
				return nil, fmt.Errorf("%s must be a positive integer", field)
			}
			out["max_output_tokens"] = n
		}
	}
	for _, field := range []string{"temperature", "top_p", "parallel_tool_calls", "metadata", "service_tier", "prompt_cache_key", "safety_identifier", "user", "store"} {
		if raw, ok := body[field]; ok && string(raw) != "null" {
			out[field] = raw
		}
	}
	text := map[string]any{}
	if raw, ok := body["verbosity"]; ok && string(raw) != "null" {
		text["verbosity"] = raw
	}
	if raw, ok := body["response_format"]; ok && string(raw) != "null" {
		var format struct {
			Type       string `json:"type"`
			JSONSchema *struct {
				Name        string          `json:"name"`
				Description string          `json:"description"`
				Schema      json.RawMessage `json:"schema"`
				Strict      *bool           `json:"strict"`
			} `json:"json_schema"`
		}
		if json.Unmarshal(raw, &format) != nil {
			return nil, errors.New("response_format must be an object")
		}
		switch format.Type {
		case "text", "json_object":
			text["format"] = map[string]any{"type": format.Type}
		case "json_schema":
			if format.JSONSchema == nil || format.JSONSchema.Name == "" {
				return nil, errors.New("response_format json_schema needs a name")
			}
			f := map[string]any{"type": "json_schema", "name": format.JSONSchema.Name}
			if len(format.JSONSchema.Schema) > 0 {
				f["schema"] = format.JSONSchema.Schema
			}
			if format.JSONSchema.Description != "" {
				f["description"] = format.JSONSchema.Description
			}
			if format.JSONSchema.Strict != nil {
				f["strict"] = *format.JSONSchema.Strict
			}
			text["format"] = f
		default:
			return nil, fmt.Errorf("response_format %q is not supported by the OpenAI Responses API", format.Type)
		}
	}
	if len(text) > 0 {
		out["text"] = text
	}
	if raw, ok := body["reasoning_effort"]; ok && string(raw) != "null" {
		var effort string
		// The object form ({effort, summary}) carries what only Responses
		// accepts. Only a request parameter policy sets it; a client
		// object keeps the established refusal.
		var object struct {
			Effort  string `json:"effort,omitempty"`
			Summary string `json:"summary,omitempty"`
		}
		switch {
		case json.Unmarshal(raw, &effort) == nil:
			out["reasoning"] = map[string]any{"effort": effort}
		case policyEffortObject && strictObject(raw, &object) && (object.Effort != "" || object.Summary != ""):
			out["reasoning"] = object
		default:
			return nil, errors.New("reasoning_effort must be a string")
		}
	}
	if raw, ok := body["tools"]; ok && string(raw) != "null" {
		var tools []struct {
			Type     string `json:"type"`
			Function struct {
				Name        string          `json:"name"`
				Description string          `json:"description"`
				Parameters  json.RawMessage `json:"parameters"`
				Strict      *bool           `json:"strict"`
			} `json:"function"`
		}
		if json.Unmarshal(raw, &tools) != nil {
			return nil, errors.New("tools must be an array of functions")
		}
		defs := []any{}
		for _, t := range tools {
			if t.Type != "function" || t.Function.Name == "" {
				return nil, errors.New("only function tools are supported by the OpenAI Responses API translation")
			}
			def := map[string]any{"type": "function", "name": t.Function.Name}
			if t.Function.Description != "" {
				def["description"] = t.Function.Description
			}
			if len(t.Function.Parameters) > 0 && string(t.Function.Parameters) != "null" {
				def["parameters"] = t.Function.Parameters
			}
			// Responses defaults strict to true; Chat Completions to false.
			strict := false
			if t.Function.Strict != nil {
				strict = *t.Function.Strict
			}
			def["strict"] = strict
			defs = append(defs, def)
		}
		if len(defs) > 0 {
			out["tools"] = defs
		}
	}
	if raw, ok := body["tool_choice"]; ok && string(raw) != "null" {
		var mode string
		var named struct {
			Type     string `json:"type"`
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		}
		switch {
		case json.Unmarshal(raw, &mode) == nil && (mode == "auto" || mode == "none" || mode == "required"):
			out["tool_choice"] = mode
		case json.Unmarshal(raw, &named) == nil && named.Function.Name != "":
			out["tool_choice"] = map[string]any{"type": "function", "name": named.Function.Name}
		default:
			return nil, errors.New("tool_choice must be auto, required, none or a named function")
		}
		if out["tools"] == nil {
			return nil, errors.New("tool_choice needs tools")
		}
	}
	return json.Marshal(out)
}

// responsesInputParts maps Chat Completions content to Responses input
// parts; images keep their URL (data or https), which Responses accepts.
func responsesInputParts(raw json.RawMessage, user bool) ([]any, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		if text == "" {
			return nil, nil
		}
		return []any{map[string]any{"type": "input_text", "text": text}}, nil
	}
	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL struct {
			URL    string `json:"url"`
			Detail string `json:"detail"`
		} `json:"image_url"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return nil, errors.New("content must be a string or an array of parts")
	}
	out := []any{}
	for _, p := range parts {
		switch {
		case p.Type == "text":
			out = append(out, map[string]any{"type": "input_text", "text": p.Text})
		case p.Type == "image_url" && user && p.ImageURL.URL != "":
			detail := p.ImageURL.Detail
			if detail == "" {
				detail = "auto"
			}
			out = append(out, map[string]any{"type": "input_image", "image_url": p.ImageURL.URL, "detail": detail})
		default:
			return nil, fmt.Errorf("content part %q is not supported by the OpenAI Responses API translation", p.Type)
		}
	}
	return out, nil
}

type responsesUsage struct {
	InputTokens        int `json:"input_tokens"`
	InputTokensDetails struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"input_tokens_details"`
	OutputTokens        int `json:"output_tokens"`
	OutputTokensDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
	TotalTokens int `json:"total_tokens"`
}

// chat keeps cached tokens inside prompt_tokens and reasoning tokens inside
// completion_tokens, which is how both APIs count them.
func (u responsesUsage) chat() map[string]any {
	total := u.TotalTokens
	if total == 0 {
		total = u.InputTokens + u.OutputTokens
	}
	out := map[string]any{"prompt_tokens": u.InputTokens, "completion_tokens": u.OutputTokens, "total_tokens": total}
	if u.InputTokensDetails.CachedTokens > 0 {
		out["prompt_tokens_details"] = map[string]int{"cached_tokens": u.InputTokensDetails.CachedTokens}
	}
	if u.OutputTokensDetails.ReasoningTokens > 0 {
		out["completion_tokens_details"] = map[string]int{"reasoning_tokens": u.OutputTokensDetails.ReasoningTokens}
	}
	return out
}

type responsesItem struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	Content   []struct {
		Type    string `json:"type"`
		Text    string `json:"text"`
		Refusal string `json:"refusal"`
	} `json:"content"`
	Summary []struct {
		Text string `json:"text"`
	} `json:"summary"`
}

type responsesObject struct {
	ID     string          `json:"id"`
	Object string          `json:"object"`
	Status string          `json:"status"`
	Output []responsesItem `json:"output"`
	Usage  *responsesUsage `json:"usage"`
	Error  *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
}

// finish maps the Responses status to a Chat Completions finish_reason.
func (o responsesObject) finish(toolCalls bool) string {
	if o.Status == "incomplete" && o.IncompleteDetails != nil {
		switch o.IncompleteDetails.Reason {
		case "max_output_tokens":
			return "length"
		case "content_filter":
			return "content_filter"
		}
	}
	if toolCalls {
		return "tool_calls"
	}
	return "stop"
}

// reasoningText reads a reasoning item: its summary, or the raw reasoning
// text that open-weight models return as reasoning_text content.
func (it responsesItem) reasoningText() string {
	var b strings.Builder
	for _, s := range it.Summary {
		b.WriteString(s.Text)
	}
	for _, c := range it.Content {
		if c.Type == "reasoning_text" {
			b.WriteString(c.Text)
		}
	}
	return b.String()
}

var errResponsesStream = errors.New("responses stream error")

func responsesChatResponse(resp *http.Response, model string, stream, includeUsage bool, meter *providerMeter) (*http.Response, error) {
	if resp.StatusCode >= 300 {
		return resp, nil
	}
	if !stream {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		var o responsesObject
		if json.Unmarshal(raw, &o) != nil || o.Object != "response" {
			return nil, errors.New("unexpected Responses API response")
		}
		if o.Status == "failed" || o.Status == "cancelled" {
			// A 200 that carries a failed response is still a failure; the
			// client gets it as an upstream error, never as an empty answer.
			message := "the provider reported the response as " + o.Status
			if o.Error != nil && o.Error.Message != "" {
				message = o.Error.Message
			}
			out, _ := json.Marshal(map[string]any{"error": map[string]any{"message": message, "type": "upstream_error", "code": "response_" + o.Status}})
			resp.StatusCode, resp.Status = http.StatusBadGateway, "502 Bad Gateway"
			resp.Body = io.NopCloser(bytes.NewReader(out))
			resp.ContentLength = int64(len(out))
			resp.Header.Set("Content-Type", "application/json")
			resp.Header.Del("Content-Length")
			return resp, nil
		}
		responsesMeasure(meter, raw)
		var text, reasoning, refusal strings.Builder
		var calls []map[string]any
		for _, item := range o.Output {
			switch item.Type {
			case "message":
				for _, c := range item.Content {
					switch c.Type {
					case "output_text":
						text.WriteString(c.Text)
					case "refusal":
						refusal.WriteString(c.Refusal)
					}
				}
			case "reasoning":
				reasoning.WriteString(item.reasoningText())
			case "function_call":
				calls = append(calls, map[string]any{"id": item.CallID, "type": "function", "function": map[string]string{"name": item.Name, "arguments": item.Arguments}})
			}
		}
		message := map[string]any{"role": "assistant", "content": text.String()}
		if reasoning.Len() > 0 {
			message["reasoning_content"] = reasoning.String()
		}
		if refusal.Len() > 0 {
			message["refusal"] = refusal.String()
		}
		if len(calls) > 0 {
			message["tool_calls"] = calls
		}
		body := map[string]any{"id": o.ID, "object": "chat.completion", "created": time.Now().Unix(), "model": model,
			"choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": o.finish(len(calls) > 0)}}}
		if o.Usage != nil {
			body["usage"] = o.Usage.chat()
		}
		out, _ := json.Marshal(body)
		resp.Body = io.NopCloser(bytes.NewReader(out))
		resp.ContentLength = int64(len(out))
		resp.Header.Set("Content-Type", "application/json")
		resp.Header.Del("Content-Length")
		return resp, nil
	}
	reserveTranslatorBuffer(resp, translatorLineLimit)
	reader, writer := io.Pipe()
	upstream := resp.Body
	translateChatInBackground(upstream, writer, "responses", func() error { return translateResponsesStream(upstream, writer, model, includeUsage, meter) })
	resp.Body = reader
	resp.ContentLength = -1
	resp.Header.Del("Content-Length")
	resp.Header.Set("Content-Type", "text/event-stream")
	return resp, nil
}

// translateResponsesStream turns Responses SSE events into Chat Completions
// chunks: text, refusal and reasoning deltas, function calls by output item,
// the finish reason and, when asked, the usage of the terminal event. A
// stream that fails, or ends without a terminal event, is cut without
// [DONE].
func translateResponsesStream(src io.Reader, dst io.Writer, model string, includeUsage bool, meter *providerMeter) error {
	id := "chatcmpl-" + corekit.RandomHex(12)
	out := newChatChunkWriter(dst, model, time.Now().Unix())
	scanner := bufio.NewScanner(src)
	scanner.Buffer(make([]byte, 64<<10), translatorLineLimit)
	type call struct {
		index    int
		streamed bool
	}
	calls := map[string]*call{} // output item id -> tool_calls index
	started := false
	var measured responsesStreamMeter
	start := func() error {
		if started {
			return nil
		}
		started = true
		return out.role(id)
	}
	for scanner.Scan() {
		line := scanner.Bytes()
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		data := bytes.TrimSpace(line[5:])
		var ev struct {
			Type     string           `json:"type"`
			ItemID   string           `json:"item_id"`
			Delta    string           `json:"delta"`
			Item     *responsesItem   `json:"item"`
			Response *responsesObject `json:"response"`
			Code     string           `json:"code"`
			Message  string           `json:"message"`
		}
		if json.Unmarshal(data, &ev) != nil {
			continue
		}
		measured.event(data)
		// The response id names every chunk, the first one included (F-009).
		if ev.Type == "response.created" && !started && ev.Response != nil && ev.Response.ID != "" {
			id = ev.Response.ID
		}
		if err := start(); err != nil {
			return err
		}
		var err error
		switch ev.Type {
		case "response.created":
		case "response.output_text.delta":
			if ev.Delta != "" {
				err = out.text(id, "content", ev.Delta)
			}
		case "response.refusal.delta":
			if ev.Delta != "" {
				err = out.text(id, "refusal", ev.Delta)
			}
		case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
			if ev.Delta != "" {
				err = out.text(id, "reasoning_content", ev.Delta)
			}
		case "response.output_item.added":
			if ev.Item != nil && ev.Item.Type == "function_call" {
				c := &call{index: len(calls)}
				calls[ev.Item.ID] = c
				err = out.toolStart(id, c.index, ev.Item.CallID, ev.Item.Name, "")
			}
		case "response.function_call_arguments.delta":
			if c, ok := calls[ev.ItemID]; ok && ev.Delta != "" {
				c.streamed = true
				err = out.toolArguments(id, c.index, ev.Delta)
			}
		case "response.output_item.done":
			// Some servers send the arguments only on the finished item.
			if ev.Item != nil && ev.Item.Type == "function_call" {
				if c, ok := calls[ev.Item.ID]; ok && !c.streamed && ev.Item.Arguments != "" {
					c.streamed = true
					err = out.toolArguments(id, c.index, ev.Item.Arguments)
				}
			}
		case "response.completed", "response.incomplete":
			if ev.Response == nil {
				return errResponsesStream
			}
			if err := out.finish(id, ev.Response.finish(len(calls) > 0)); err != nil {
				return err
			}
			if includeUsage && ev.Response.Usage != nil {
				if err := out.usage(id, ev.Response.Usage.chat()); err != nil {
					return err
				}
			}
			measured.prove(meter)
			_, err := io.WriteString(dst, "data: [DONE]\n\n")
			return err
		case "response.failed":
			if ev.Response != nil && ev.Response.Error != nil {
				return providerError(errResponsesStream, ev.Response.Error.Code, ev.Response.Error.Message)
			}
			return errResponsesStream
		case "error":
			return providerError(errResponsesStream, ev.Code, ev.Message)
		}
		if err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return errResponsesStream
}
