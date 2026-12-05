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

// Chat Completions on the native Cohere v2 Chat API. Cohere's
// OpenAI-compatible endpoint (preset cohere) stays available; the native
// one adds documents and citations, safety_mode, thinking budgets and
// cached-token usage. A field v2 cannot honor is refused with 422 before any
// paid call, never dropped silently (unsupported_parameters: drop removes it
// and reports it).

var cohereChatFields = map[string]bool{"model": true, "messages": true, "stream": true, "stream_options": true, "max_tokens": true, "max_completion_tokens": true,
	"temperature": true, "top_p": true, "stop": true, "seed": true, "frequency_penalty": true, "presence_penalty": true, "tools": true, "tool_choice": true,
	"response_format": true, "user": true, "reasoning_effort": true, "parallel_tool_calls": true,
	// Cohere's own fields pass through unchanged.
	"documents": true, "citation_options": true, "safety_mode": true}

// cohereThinkingBudget maps reasoning_effort to v2's thinking token budget.
var cohereThinkingBudget = map[string]int{"low": 1024, "medium": 4096, "high": 16384}

func cohereChatRequest(body map[string]json.RawMessage, model string, stream bool) ([]byte, string, error) {
	for field, raw := range body {
		if !cohereChatFields[field] && !satisfiedWithoutForwarding(field, raw) {
			return nil, "", fmt.Errorf("%s is not supported by the Cohere v2 Chat API", field)
		}
	}
	var messages []openaiMessage
	if err := json.Unmarshal(body["messages"], &messages); err != nil || len(messages) == 0 {
		return nil, "", errors.New("messages are required")
	}
	var turns []map[string]any
	for _, m := range messages {
		switch m.Role {
		case "system", "developer", "user":
			text, err := contentText(m.Content)
			if err != nil {
				return nil, "", fmt.Errorf("%s content: %w", m.Role, err)
			}
			role := m.Role
			if role == "developer" {
				role = "system"
			}
			turns = append(turns, map[string]any{"role": role, "content": text})
		case "assistant":
			turn := map[string]any{"role": "assistant"}
			if len(m.Content) > 0 && string(m.Content) != "null" {
				text, err := contentText(m.Content)
				if err != nil {
					return nil, "", err
				}
				if text != "" {
					turn["content"] = text
				}
			}
			var calls []map[string]any
			for _, call := range m.ToolCalls {
				if call.ID == "" || call.Function.Name == "" {
					return nil, "", errors.New("tool calls need an id and a function name")
				}
				args := call.Function.Arguments
				if args == "" {
					args = "{}"
				}
				calls = append(calls, map[string]any{"id": call.ID, "type": "function", "function": map[string]string{"name": call.Function.Name, "arguments": args}})
			}
			if len(calls) > 0 {
				turn["tool_calls"] = calls
			}
			turns = append(turns, turn)
		case "tool":
			if m.ToolCallID == "" {
				return nil, "", errors.New("tool messages need tool_call_id")
			}
			text, err := contentText(m.Content)
			if err != nil {
				return nil, "", err
			}
			turns = append(turns, map[string]any{"role": "tool", "tool_call_id": m.ToolCallID, "content": text})
		default:
			return nil, "", fmt.Errorf("role %q is not supported", m.Role)
		}
	}
	out := map[string]any{"model": model, "messages": turns}
	if stream {
		out["stream"] = true
	}
	for _, field := range []string{"max_tokens", "max_completion_tokens"} {
		if raw, ok := body[field]; ok && string(raw) != "null" {
			var n int
			if json.Unmarshal(raw, &n) != nil || n < 1 {
				return nil, "", fmt.Errorf("%s must be a positive integer", field)
			}
			out["max_tokens"] = n
		}
	}
	// v2 names top_p "p"; the rest keep their names.
	for field, name := range map[string]string{"temperature": "temperature", "top_p": "p", "frequency_penalty": "frequency_penalty", "presence_penalty": "presence_penalty"} {
		if raw, ok := body[field]; ok && string(raw) != "null" {
			var n float64
			if json.Unmarshal(raw, &n) != nil {
				return nil, "", fmt.Errorf("%s must be a number", field)
			}
			out[name] = n
		}
	}
	if raw, ok := body["seed"]; ok && string(raw) != "null" {
		var n int64
		if json.Unmarshal(raw, &n) != nil {
			return nil, "", errors.New("seed must be an integer")
		}
		out["seed"] = n
	}
	if raw, ok := body["stop"]; ok && string(raw) != "null" {
		var one string
		var many []string
		switch {
		case json.Unmarshal(raw, &one) == nil:
			out["stop_sequences"] = []string{one}
		case json.Unmarshal(raw, &many) == nil:
			out["stop_sequences"] = many
		default:
			return nil, "", errors.New("stop must be a string or an array of strings")
		}
	}
	if raw, ok := body["response_format"]; ok && string(raw) != "null" {
		var rf struct {
			Type       string `json:"type"`
			JSONSchema struct {
				Schema json.RawMessage `json:"schema"`
			} `json:"json_schema"`
		}
		if json.Unmarshal(raw, &rf) != nil {
			return nil, "", errors.New("response_format must be an object")
		}
		switch rf.Type {
		case "text":
		case "json_object":
			out["response_format"] = map[string]any{"type": "json_object"}
		case "json_schema":
			if len(rf.JSONSchema.Schema) == 0 {
				return nil, "", errors.New("response_format json_schema needs a schema")
			}
			out["response_format"] = map[string]any{"type": "json_object", "json_schema": rf.JSONSchema.Schema}
		default:
			return nil, "", errors.New("response_format must be text, json_object or json_schema")
		}
	}
	if raw, ok := body["reasoning_effort"]; ok && string(raw) != "null" {
		var effort string
		if json.Unmarshal(raw, &effort) != nil {
			return nil, "", errors.New("reasoning_effort must be a string")
		}
		budget, ok := cohereThinkingBudget[effort]
		if !ok {
			return nil, "", errors.New("reasoning_effort must be low, medium or high for Cohere")
		}
		out["thinking"] = map[string]any{"type": "enabled", "token_budget": budget}
	}
	for _, field := range []string{"documents", "citation_options", "safety_mode"} {
		if raw, ok := body[field]; ok && string(raw) != "null" {
			out[field] = raw
		}
	}
	if raw, ok := body["tools"]; ok && string(raw) != "null" {
		var tools []struct {
			Type     string `json:"type"`
			Function struct {
				Name        string          `json:"name"`
				Description string          `json:"description"`
				Parameters  json.RawMessage `json:"parameters"`
			} `json:"function"`
		}
		if json.Unmarshal(raw, &tools) != nil {
			return nil, "", errors.New("tools must be an array of functions")
		}
		var defs []map[string]any
		for _, t := range tools {
			if t.Type != "function" || t.Function.Name == "" {
				return nil, "", errors.New("only function tools are supported by the Cohere v2 Chat API")
			}
			fn := map[string]any{"name": t.Function.Name}
			if t.Function.Description != "" {
				fn["description"] = t.Function.Description
			}
			if len(t.Function.Parameters) > 0 && string(t.Function.Parameters) != "null" {
				fn["parameters"] = t.Function.Parameters
			}
			defs = append(defs, map[string]any{"type": "function", "function": fn})
		}
		if len(defs) > 0 {
			out["tools"] = defs
		}
	}
	if raw, ok := body["tool_choice"]; ok && string(raw) != "null" {
		var mode string
		if json.Unmarshal(raw, &mode) != nil {
			// v2 has no named tool choice.
			return nil, "", errors.New("Cohere v2 supports tool_choice auto, required or none, not a named function")
		}
		switch mode {
		case "auto":
		case "required":
			out["tool_choice"] = "REQUIRED"
		case "none":
			out["tool_choice"] = "NONE"
		default:
			return nil, "", errors.New("tool_choice must be auto, required or none")
		}
		if out["tools"] == nil && mode != "auto" {
			return nil, "", errors.New("tool_choice needs tools")
		}
	}
	if raw, ok := body["parallel_tool_calls"]; ok && string(raw) == "false" {
		return nil, "", errors.New("Cohere v2 always allows parallel tool calls; parallel_tool_calls false is not supported")
	}
	payload, err := json.Marshal(out)
	if err != nil {
		return nil, "", err
	}
	return payload, "/chat", nil
}

type cohereUsage struct {
	BilledUnits struct {
		Input  int `json:"input_tokens"`
		Output int `json:"output_tokens"`
	} `json:"billed_units"`
	Tokens struct {
		Input  int `json:"input_tokens"`
		Output int `json:"output_tokens"`
	} `json:"tokens"`
}

// chat reports the tokens Cohere bills, which is what a price applies to.
// The raw counts and cached_tokens include the prompt template Cohere adds
// (measured: 448 cached of 498 raw tokens for 3 billed), so cached_tokens is
// not reported: it is not a saving of the client's prompt.
func (u cohereUsage) chat() map[string]any {
	in, out := u.BilledUnits.Input, u.BilledUnits.Output
	if in == 0 && out == 0 {
		in, out = u.Tokens.Input, u.Tokens.Output
	}
	return map[string]any{"prompt_tokens": in, "completion_tokens": out, "total_tokens": in + out}
}

func cohereFinish(reason string) string {
	switch reason {
	case "MAX_TOKENS", "ERROR_LIMIT":
		return "length"
	case "ERROR_TOXIC":
		// Cohere's safety filter stopped the answer: a content filter stop
		// in every dialect, never a normal end (F-003).
		return "content_filter"
	case "TOOL_CALL":
		return "tool_calls"
	}
	return "stop"
}

type cohereToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

func cohereChatResponse(resp *http.Response, model string, stream, includeUsage bool, meter *providerMeter) (*http.Response, error) {
	if resp.StatusCode >= 300 {
		return resp, nil
	}
	if !stream {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		var m struct {
			ID           string `json:"id"`
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content []struct {
					Type     string `json:"type"`
					Text     string `json:"text"`
					Thinking string `json:"thinking"`
				} `json:"content"`
				ToolCalls []cohereToolCall `json:"tool_calls"`
				ToolPlan  string           `json:"tool_plan"`
				Citations json.RawMessage  `json:"citations"`
			} `json:"message"`
			Usage cohereUsage `json:"usage"`
		}
		cohereMeasure(meter, raw)
		if json.Unmarshal(raw, &m) != nil || m.FinishReason == "" {
			return nil, errors.New("unexpected Cohere response")
		}
		var text, thinking strings.Builder
		for _, c := range m.Message.Content {
			switch c.Type {
			case "text":
				text.WriteString(c.Text)
			case "thinking":
				thinking.WriteString(c.Thinking)
			}
		}
		message := map[string]any{"role": "assistant", "content": text.String()}
		if thinking.Len() > 0 {
			message["reasoning_content"] = thinking.String()
		}
		if len(m.Message.ToolCalls) > 0 {
			message["tool_calls"] = m.Message.ToolCalls
		}
		if len(m.Message.Citations) > 0 && string(m.Message.Citations) != "null" {
			message["citations"] = m.Message.Citations
		}
		body := map[string]any{"id": m.ID, "object": "chat.completion", "created": time.Now().Unix(), "model": model,
			"choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": cohereFinish(m.FinishReason)}}, "usage": m.Usage.chat()}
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
	translateChatInBackground(upstream, writer, "cohere", func() error { return translateCohereStream(upstream, writer, model, includeUsage, meter) })
	resp.Body = reader
	resp.ContentLength = -1
	resp.Header.Del("Content-Length")
	resp.Header.Set("Content-Type", "text/event-stream")
	return resp, nil
}

var errCohereStream = errors.New("cohere stream error")

// translateCohereStream turns v2 stream events (message-start,
// content-delta, tool-call-start/delta, message-end) into Chat Completions
// chunks. A stream that ends without message-end is cut without [DONE].
func translateCohereStream(src io.Reader, dst io.Writer, model string, includeUsage bool, meter *providerMeter) error {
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
	scanner := bufio.NewScanner(src)
	scanner.Buffer(make([]byte, 64<<10), translatorLineLimit)
	var usage cohereUsage
	tools := map[int]int{}
	finish, started, ended := "", false, false
	var measured cohereStreamMeter
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		var ev struct {
			Type  string `json:"type"`
			ID    string `json:"id"`
			Index int    `json:"index"`
			// message-start carries content and tool_calls as (empty) lists,
			// the delta events as single objects: decode them per event.
			Delta struct {
				Message struct {
					Content   json.RawMessage `json:"content"`
					ToolCalls json.RawMessage `json:"tool_calls"`
				} `json:"message"`
				FinishReason string       `json:"finish_reason"`
				Usage        *cohereUsage `json:"usage"`
			} `json:"delta"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(line[5:])), &ev) != nil {
			continue
		}
		measured.event([]byte(strings.TrimSpace(line[5:])))
		var content struct {
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
		}
		var call cohereToolCall
		if ev.Type == "content-delta" {
			_ = json.Unmarshal(ev.Delta.Message.Content, &content)
		}
		if ev.Type == "tool-call-start" || ev.Type == "tool-call-delta" {
			_ = json.Unmarshal(ev.Delta.Message.ToolCalls, &call)
		}
		var err error
		switch ev.Type {
		case "message-start":
			if ev.ID != "" {
				id = ev.ID
			}
			err = send(map[string]any{"role": "assistant", "content": ""}, nil, nil)
			started = true
		case "content-delta":
			if t := content.Text; t != "" {
				err = send(map[string]any{"content": t}, nil, nil)
			} else if t := content.Thinking; t != "" {
				err = send(map[string]any{"reasoning_content": t}, nil, nil)
			}
		case "tool-call-start":
			n := len(tools)
			tools[ev.Index] = n
			err = send(map[string]any{"tool_calls": []any{map[string]any{"index": n, "id": call.ID, "type": "function", "function": map[string]string{"name": call.Function.Name, "arguments": call.Function.Arguments}}}}, nil, nil)
		case "tool-call-delta":
			if n, ok := tools[ev.Index]; ok && call.Function.Arguments != "" {
				err = send(map[string]any{"tool_calls": []any{map[string]any{"index": n, "function": map[string]string{"arguments": call.Function.Arguments}}}}, nil, nil)
			}
		case "message-end":
			finish = cohereFinish(ev.Delta.FinishReason)
			if ev.Delta.Usage != nil {
				usage = *ev.Delta.Usage
			}
			if ev.Delta.FinishReason == "ERROR" || ev.Delta.FinishReason == "TIMEOUT" {
				kind := "api_error"
				if ev.Delta.FinishReason == "TIMEOUT" {
					kind = "timeout_error"
				}
				return providerError(errCohereStream, kind, "The provider ended the answer with "+ev.Delta.FinishReason)
			}
			ended = true
		}
		if err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if !started || !ended {
		return errCohereStream
	}
	measured.prove(meter)
	if err := send(map[string]any{}, finish, nil); err != nil {
		return err
	}
	if includeUsage {
		if err := send(nil, nil, usage.chat()); err != nil {
			return err
		}
	}
	_, err := io.WriteString(dst, "data: [DONE]\n\n")
	return err
}
