package gateway

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/corekit"
	"strconv"
	"strings"
	"time"
)

// The OpenAI Responses ingress over the canonical chat format.
// Only the stateless profile translates: stored state (store: true,
// previous_response_id, conversation, background), prompt templates and the
// provider's built-in tools have no canonical equivalent and are refused
// with 422 before any call.

// responsesHints steer cost, latency or what the provider keeps, never the
// answer's content; they are left out and listed in the lossy header.
var responsesHints = map[string]bool{"metadata": true, "include": true, "service_tier": true, "prompt_cache_key": true, "stream_options": true}

var responsesFields = map[string]bool{"model": true, "input": true, "instructions": true, "max_output_tokens": true, "temperature": true, "top_p": true,
	"tools": true, "tool_choice": true, "parallel_tool_calls": true, "text": true, "reasoning": true, "stream": true, "user": true,
	"safety_identifier": true, "store": true, "truncation": true, "background": true}

type responsesInPart struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	Refusal  string `json:"refusal"`
	ImageURL string `json:"image_url"`
	Detail   string `json:"detail"`
	FileID   string `json:"file_id"`
	// The rest of an input_file (gemini_file_inputs): its source and
	// the slice a Gemini target reads.
	// They stay raw so a part that is not a file decodes exactly as it
	// did before these members existed.
	FileURL             json.RawMessage `json:"file_url"`
	FileData            json.RawMessage `json:"file_data"`
	Filename            json.RawMessage `json:"filename"`
	Format              json.RawMessage `json:"format"`
	DocumentMetadata    json.RawMessage `json:"document_metadata"`
	SpreadsheetMetadata json.RawMessage `json:"spreadsheet_metadata"`
	VideoMetadata       json.RawMessage `json:"video_metadata"`
	Resolution          json.RawMessage `json:"resolution"`
}

// chatFilePart is an input_file as the canonical chat file part.
func (p responsesInPart) chatFilePart() map[string]any {
	file := map[string]any{}
	if p.FileID != "" {
		file["file_id"] = p.FileID
	}
	for name, raw := range map[string]json.RawMessage{"file_url": p.FileURL, "file_data": p.FileData, "filename": p.Filename, "format": p.Format, "document_metadata": p.DocumentMetadata, "spreadsheet_metadata": p.SpreadsheetMetadata, "video_metadata": p.VideoMetadata, "resolution": p.Resolution} {
		if responseFieldPresent(raw) {
			file[name] = raw
		}
	}
	return map[string]any{"type": "file", "file": file}
}

type responsesInItem struct {
	Type      string          `json:"type"`
	Role      string          `json:"role"`
	Content   json.RawMessage `json:"content"`
	CallID    string          `json:"call_id"`
	Name      string          `json:"name"`
	Arguments string          `json:"arguments"`
	Output    json.RawMessage `json:"output"`
}

// responsesParts reads message content: a string or an array of parts.
func responsesParts(raw json.RawMessage) ([]responsesInPart, error) {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return []responsesInPart{{Type: "input_text", Text: text}}, nil
	}
	var parts []responsesInPart
	if json.Unmarshal(raw, &parts) != nil {
		return nil, badIngress("content must be a string or an array of content parts")
	}
	return parts, nil
}

// decodeResponsesRequestFiles decodes a Responses request into the canonical
// chat format. With files (gemini_file_inputs) it carries input_file parts
// too, in user messages and in function call outputs; the target's encoder
// accepts or refuses them.
func decodeResponsesRequestFiles(body map[string]json.RawMessage, notes lossNotes, files bool) (map[string]json.RawMessage, bool, error) {
	for field, raw := range body {
		if responsesHints[field] {
			if responseFieldPresent(raw) {
				notes.add(field)
			}
			continue
		}
		if !responsesFields[field] {
			return nil, false, noEquivalent("%s has no equivalent in the canonical chat format", field)
		}
	}
	var stream bool
	if raw, ok := body["stream"]; ok && string(raw) != "null" {
		if json.Unmarshal(raw, &stream) != nil {
			return nil, false, badIngress("stream must be a boolean")
		}
	}
	for field, refused := range map[string]string{"store": "a translated response is never stored; store must be false or omitted", "background": "background mode needs stored responses"} {
		if raw, ok := body[field]; ok && string(raw) != "null" {
			var on bool
			if json.Unmarshal(raw, &on) != nil {
				return nil, false, badIngress("%s must be a boolean", field)
			}
			if on {
				return nil, false, noEquivalent("%s", refused)
			}
		}
	}
	if raw, ok := body["truncation"]; ok && string(raw) != "null" {
		var mode string
		if json.Unmarshal(raw, &mode) != nil || mode != "disabled" {
			return nil, false, noEquivalent("truncation %s has no equivalent in the canonical chat format", strings.TrimSpace(string(raw)))
		}
	}
	out := map[string]json.RawMessage{}
	messages := []map[string]any{}
	if raw, ok := body["instructions"]; ok && string(raw) != "null" {
		var instructions string
		if json.Unmarshal(raw, &instructions) != nil {
			return nil, false, badIngress("instructions must be a string")
		}
		if instructions != "" {
			messages = append(messages, map[string]any{"role": "system", "content": instructions})
		}
	}
	var text string
	if json.Unmarshal(body["input"], &text) == nil {
		if text == "" {
			return nil, false, badIngress("input must not be empty")
		}
		messages = append(messages, map[string]any{"role": "user", "content": text})
	} else {
		var items []responsesInItem
		if json.Unmarshal(body["input"], &items) != nil || len(items) == 0 {
			return nil, false, badIngress("input must be a string or a non-empty array of items")
		}
		for _, item := range items {
			kind := item.Type
			if kind == "" && item.Role != "" {
				kind = "message"
			}
			switch kind {
			case "message":
				parts, err := responsesParts(item.Content)
				if err != nil {
					return nil, false, err
				}
				switch item.Role {
				case "user", "system", "developer":
					content := []any{}
					for _, p := range parts {
						switch p.Type {
						case "input_text", "text":
							content = append(content, map[string]any{"type": "text", "text": p.Text})
						case "input_image":
							if item.Role != "user" {
								return nil, false, badIngress("images go in user messages")
							}
							if p.ImageURL == "" {
								// A file_id names a file stored at one provider.
								return nil, false, noEquivalent("input_image by file_id has no equivalent in the canonical chat format")
							}
							image := map[string]string{"url": p.ImageURL}
							if p.Detail != "" {
								image["detail"] = p.Detail
							}
							content = append(content, map[string]any{"type": "image_url", "image_url": image})
						case "input_file":
							if !files {
								return nil, false, noEquivalent("%s content has no equivalent in the canonical chat format", p.Type)
							}
							if item.Role != "user" {
								return nil, false, badIngress("files go in user messages")
							}
							content = append(content, p.chatFilePart())
						default:
							return nil, false, noEquivalent("%s content has no equivalent in the canonical chat format", p.Type)
						}
					}
					messages = append(messages, map[string]any{"role": item.Role, "content": content})
				case "assistant":
					var b strings.Builder
					for _, p := range parts {
						switch p.Type {
						case "output_text", "input_text", "text":
							b.WriteString(p.Text)
						case "refusal":
							b.WriteString(p.Refusal)
						default:
							return nil, false, noEquivalent("assistant %s content has no equivalent in the canonical chat format", p.Type)
						}
					}
					messages = append(messages, map[string]any{"role": "assistant", "content": b.String()})
				default:
					return nil, false, badIngress("role %q is not a Responses role", item.Role)
				}
			case "function_call":
				if item.CallID == "" || item.Name == "" {
					return nil, false, badIngress("function_call items need call_id and name")
				}
				call := map[string]any{"id": item.CallID, "type": "function", "function": map[string]string{"name": item.Name, "arguments": item.Arguments}}
				// Consecutive calls, and the text before them, are one
				// assistant turn in Chat Completions.
				if n := len(messages); n > 0 && messages[n-1]["role"] == "assistant" {
					calls, _ := messages[n-1]["tool_calls"].([]any)
					messages[n-1]["tool_calls"] = append(calls, call)
				} else {
					messages = append(messages, map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{call}})
				}
			case "function_call_output":
				if item.CallID == "" {
					return nil, false, badIngress("function_call_output items need call_id")
				}
				output, err := responsesOutputContent(item.Output, files)
				if err != nil {
					return nil, false, err
				}
				messages = append(messages, map[string]any{"role": "tool", "tool_call_id": item.CallID, "content": output})
			case "reasoning":
				// Chat Completions cannot replay reasoning items, plain or
				// encrypted; the turn goes without them.
				notes.add("reasoning_items")
			default:
				return nil, false, noEquivalent("%s items have no equivalent in the canonical chat format", kind)
			}
		}
	}
	out["messages"] = rawJSON(messages)
	if raw, ok := body["max_output_tokens"]; ok && string(raw) != "null" {
		var n int
		if json.Unmarshal(raw, &n) != nil || n < 1 {
			return nil, false, badIngress("max_output_tokens must be a positive integer")
		}
		out["max_completion_tokens"] = rawJSON(n)
	}
	for _, field := range []string{"temperature", "top_p", "parallel_tool_calls", "user"} {
		if raw, ok := body[field]; ok && string(raw) != "null" {
			out[field] = raw
		}
	}
	if raw, ok := body["safety_identifier"]; ok && string(raw) != "null" {
		out["user"] = raw
	}
	if raw, ok := body["text"]; ok && string(raw) != "null" {
		var t struct {
			Format *struct {
				Type        string          `json:"type"`
				Name        string          `json:"name"`
				Description string          `json:"description"`
				Schema      json.RawMessage `json:"schema"`
				Strict      *bool           `json:"strict"`
			} `json:"format"`
			Verbosity json.RawMessage `json:"verbosity"`
		}
		if json.Unmarshal(raw, &t) != nil {
			return nil, false, badIngress("text must be an object")
		}
		if t.Format != nil {
			switch t.Format.Type {
			case "text":
			case "json_object":
				out["response_format"] = rawJSON(map[string]string{"type": "json_object"})
			case "json_schema":
				schema := map[string]any{"name": t.Format.Name}
				if len(t.Format.Schema) > 0 {
					schema["schema"] = t.Format.Schema
				}
				if t.Format.Description != "" {
					schema["description"] = t.Format.Description
				}
				if t.Format.Strict != nil {
					schema["strict"] = *t.Format.Strict
				}
				out["response_format"] = rawJSON(map[string]any{"type": "json_schema", "json_schema": schema})
			default:
				return nil, false, noEquivalent("text.format %q has no equivalent in the canonical chat format", t.Format.Type)
			}
		}
		// Verbosity is a length hint only some OpenAI models read; every
		// other encoder would refuse it, so it is left out and listed.
		if responseFieldPresent(t.Verbosity) {
			notes.add("text.verbosity")
		}
	}
	if raw, ok := body["reasoning"]; ok && string(raw) != "null" {
		var reasoning struct {
			Effort string `json:"effort"`
		}
		if json.Unmarshal(raw, &reasoning) != nil {
			return nil, false, badIngress("reasoning must be an object")
		}
		if reasoning.Effort != "" {
			out["reasoning_effort"] = rawString(reasoning.Effort)
		}
	}
	if raw, ok := body["tools"]; ok && string(raw) != "null" {
		var tools []struct {
			Type        string          `json:"type"`
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Parameters  json.RawMessage `json:"parameters"`
			Strict      *bool           `json:"strict"`
		}
		if json.Unmarshal(raw, &tools) != nil {
			return nil, false, badIngress("tools must be an array")
		}
		defs := []any{}
		for _, t := range tools {
			if t.Type != "function" {
				return nil, false, noEquivalent("tool type %q is a provider tool with no equivalent in the canonical chat format", t.Type)
			}
			if t.Name == "" {
				return nil, false, badIngress("function tools need a name")
			}
			fn := map[string]any{"name": t.Name}
			if t.Description != "" {
				fn["description"] = t.Description
			}
			if len(t.Parameters) > 0 && string(t.Parameters) != "null" {
				fn["parameters"] = t.Parameters
			}
			if t.Strict != nil {
				fn["strict"] = *t.Strict
			} else {
				// Responses defaults strict to true, Chat Completions to
				// false; only an OpenAI upstream would enforce it.
				notes.add("tools.strict")
			}
			defs = append(defs, map[string]any{"type": "function", "function": fn})
		}
		if len(defs) > 0 {
			out["tools"] = rawJSON(defs)
		}
	}
	if raw, ok := body["tool_choice"]; ok && string(raw) != "null" {
		var mode string
		var named struct {
			Type string `json:"type"`
			Name string `json:"name"`
		}
		switch {
		case json.Unmarshal(raw, &mode) == nil && (mode == "auto" || mode == "none" || mode == "required"):
			out["tool_choice"] = rawString(mode)
		case json.Unmarshal(raw, &named) == nil && named.Type == "function" && named.Name != "":
			out["tool_choice"] = rawJSON(map[string]any{"type": "function", "function": map[string]string{"name": named.Name}})
		default:
			return nil, false, noEquivalent("tool_choice %s has no equivalent in the canonical chat format", strings.TrimSpace(string(raw)))
		}
	}
	return out, stream, nil
}

// responsesOutputContent is responsesOutputText that, with files, keeps
// the input_file parts of a function call output: the tool message then
// carries text and file parts instead of one string.
func responsesOutputContent(raw json.RawMessage, files bool) (any, error) {
	if !files || len(raw) == 0 || raw[0] != '[' {
		return responsesOutputText(raw)
	}
	parts, err := responsesParts(raw)
	if err != nil {
		return nil, err
	}
	content, found := []any{}, false
	for _, p := range parts {
		switch p.Type {
		case "input_text", "output_text", "text":
			content = append(content, map[string]any{"type": "text", "text": p.Text})
		case "input_file":
			content, found = append(content, p.chatFilePart()), true
		default:
			return nil, noEquivalent("function_call_output %s content has no equivalent in the canonical chat format", p.Type)
		}
	}
	if !found {
		return responsesOutputText(raw)
	}
	return content, nil
}

// responsesOutputText reads function_call_output: a string or text parts.
func responsesOutputText(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	parts, err := responsesParts(raw)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, p := range parts {
		if p.Type != "input_text" && p.Type != "output_text" && p.Type != "text" {
			return "", noEquivalent("function_call_output %s content has no equivalent in the canonical chat format", p.Type)
		}
		b.WriteString(p.Text)
	}
	return b.String(), nil
}

func responsesErrorType(status int) string {
	switch status {
	case 400, 413, 422:
		return "invalid_request_error"
	case 401:
		return "authentication_error"
	case 403:
		return "permission_error"
	case 404:
		return "not_found_error"
	case 429:
		return "rate_limit_error"
	}
	if status >= 500 {
		return "server_error"
	}
	return "invalid_request_error"
}

// responsesCodec answers in the Responses shape, echoing the request's
// settings the way the API does.
type responsesCodec struct {
	model   string
	request map[string]json.RawMessage
	created int64
	id      string
}

func newResponsesCodec(model string, request map[string]json.RawMessage) *responsesCodec {
	return &responsesCodec{model: model, request: request, created: time.Now().Unix(), id: "resp_" + corekit.RandomHex(16)}
}

func (c *responsesCodec) echo(field string, fallback any) any {
	if raw, ok := c.request[field]; ok && string(raw) != "null" {
		return raw
	}
	return fallback
}

// object is the response envelope with the given status, output and usage.
func (c *responsesCodec) object(status string, output []any, usage any, incomplete any, failure any) map[string]any {
	reasoning := map[string]any{"effort": nil, "summary": nil}
	if raw, ok := c.request["reasoning"]; ok && string(raw) != "null" {
		reasoning = map[string]any{}
		_ = json.Unmarshal(raw, &reasoning)
	}
	text := c.echo("text", map[string]any{"format": map[string]string{"type": "text"}})
	return map[string]any{"id": c.id, "object": "response", "created_at": c.created, "status": status, "error": failure,
		"incomplete_details": incomplete, "instructions": c.echo("instructions", nil), "max_output_tokens": c.echo("max_output_tokens", nil),
		"model": c.model, "output": output, "parallel_tool_calls": c.echo("parallel_tool_calls", true), "previous_response_id": nil,
		"reasoning": reasoning, "store": false, "temperature": c.echo("temperature", 1.0), "text": text, "tool_choice": c.echo("tool_choice", "auto"),
		"tools": c.echo("tools", []any{}), "top_p": c.echo("top_p", 1.0), "truncation": "disabled", "usage": usage, "user": c.echo("user", nil), "metadata": map[string]any{}}
}

func responsesUsageOf(u *canonicalUsage) any {
	if u == nil {
		return nil
	}
	total := u.TotalTokens
	if total == 0 {
		total = u.PromptTokens + u.CompletionTokens
	}
	return map[string]any{"input_tokens": u.PromptTokens, "input_tokens_details": map[string]int{"cached_tokens": u.PromptTokensDetails.CachedTokens},
		"output_tokens": u.CompletionTokens, "output_tokens_details": map[string]int{"reasoning_tokens": u.CompletionTokensDetails.ReasoningTokens}, "total_tokens": total}
}

// responsesStatus maps a canonical finish_reason to a Responses status and
// incomplete_details.
func responsesStatus(finish string) (string, any) {
	switch finish {
	case "length":
		return "incomplete", map[string]string{"reason": "max_output_tokens"}
	case "content_filter":
		return "incomplete", map[string]string{"reason": "content_filter"}
	}
	return "completed", nil
}

func responsesMessageItem(id, text, status string) map[string]any {
	return map[string]any{"type": "message", "id": id, "status": status, "role": "assistant",
		"content": []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}, "logprobs": []any{}}}}
}

func responsesReasoningItem(id, text string) map[string]any {
	return map[string]any{"type": "reasoning", "id": id, "summary": []any{map[string]string{"type": "summary_text", "text": text}}}
}

func responsesCallItem(id, callID, name, args, status string) map[string]any {
	return map[string]any{"type": "function_call", "id": id, "call_id": callID, "name": name, "arguments": args, "status": status}
}

func (c *responsesCodec) response(raw []byte) ([]byte, error) {
	resp, err := parseCanonicalResponse(raw)
	if err != nil {
		return nil, err
	}
	choice := resp.Choices[0]
	output := []any{}
	if reasoning := choice.Message.reasoning(); reasoning != "" {
		output = append(output, responsesReasoningItem("rs_"+corekit.RandomHex(16), reasoning))
	}
	text, err := choice.Message.text()
	if err != nil {
		return nil, err
	}
	if text != "" || choice.Message.Refusal != "" {
		item := responsesMessageItem("msg_"+corekit.RandomHex(16), text, "completed")
		if choice.Message.Refusal != "" {
			item["content"] = append(item["content"].([]any), map[string]any{"type": "refusal", "refusal": choice.Message.Refusal})
		}
		output = append(output, item)
	}
	for _, call := range choice.Message.ToolCalls {
		callID := call.ID
		if callID == "" {
			callID = "call_" + corekit.RandomHex(12)
		}
		output = append(output, responsesCallItem("fc_"+corekit.RandomHex(16), callID, call.Function.Name, call.Function.Arguments, "completed"))
	}
	status, incomplete := responsesStatus(choice.FinishReason)
	return json.Marshal(c.object(status, output, responsesUsageOf(resp.Usage), incomplete, nil))
}

func (c *responsesCodec) upstreamError(status int, message, code string) []byte {
	var codeValue any
	if code != "" {
		codeValue = code
	}
	b, _ := json.Marshal(map[string]any{"error": map[string]any{"message": message, "type": responsesErrorType(status), "param": nil, "code": codeValue}})
	return b
}

func (c *responsesCodec) stream(emit sseEmitter) canonicalSink {
	return &responsesStream{codec: c, emit: emit, tools: map[int]*responsesToolItem{}}
}

type responsesToolItem struct {
	id, callID, name string
	args             strings.Builder
	outputIndex      int
}

// responsesStream writes the Responses SSE events, numbered, one output item
// per reasoning, message and function call.
type responsesStream struct {
	codec   *responsesCodec
	emit    sseEmitter
	seq     int
	started bool
	output  []any // finished items, by output_index
	next    int   // next output_index
	// the open reasoning or message item
	open      string
	openID    string
	openIndex int
	openText  strings.Builder
	tools     map[int]*responsesToolItem
	toolOrder []int
	finish    string
	usage     *canonicalUsage
}

func (s *responsesStream) send(event string, data map[string]any) error {
	data["type"] = event
	data["sequence_number"] = s.seq
	s.seq++
	return s.emit(event, data)
}

// textDelta writes response.output_text.delta, or with reasoning
// response.reasoning_summary_text.delta, as json.Marshal writes their maps:
// keys in sorted order.
func (s *responsesStream) textDelta(reasoning bool, delta string) error {
	b := make([]byte, 0, 160+len(delta)+len(s.openID))
	event := "response.output_text.delta"
	if reasoning {
		event = "response.reasoning_summary_text.delta"
		b = append(b, `{"delta":`...)
	} else {
		b = append(b, `{"content_index":0,"delta":`...)
	}
	b = appendJSONString(b, delta)
	b = append(b, `,"item_id":`...)
	b = appendJSONString(b, s.openID)
	if !reasoning {
		b = append(b, `,"logprobs":[]`...)
	}
	b = append(b, `,"output_index":`...)
	b = strconv.AppendInt(b, int64(s.openIndex), 10)
	b = append(b, `,"sequence_number":`...)
	b = strconv.AppendInt(b, int64(s.seq), 10)
	if reasoning {
		b = append(b, `,"summary_index":0`...)
	}
	b = append(b, `,"type":"`...)
	b = append(b, event...)
	b = append(b, `"}`...)
	s.seq++
	return s.emit(event, preEncodedJSON(b))
}

func (s *responsesStream) start() error {
	if s.started {
		return nil
	}
	s.started = true
	if err := s.send("response.created", map[string]any{"response": s.codec.object("in_progress", []any{}, nil, nil, nil)}); err != nil {
		return err
	}
	return s.send("response.in_progress", map[string]any{"response": s.codec.object("in_progress", []any{}, nil, nil, nil)})
}

// place puts a finished item at its output_index.
func (s *responsesStream) place(index int, item any) {
	for len(s.output) <= index {
		s.output = append(s.output, nil)
	}
	s.output[index] = item
}

func (s *responsesStream) closeOpen() error {
	if s.open == "" {
		return nil
	}
	text := s.openText.String()
	kind := s.open
	s.open = ""
	s.openText.Reset()
	switch kind {
	case "reasoning":
		part := map[string]string{"type": "summary_text", "text": text}
		if err := s.send("response.reasoning_summary_text.done", map[string]any{"item_id": s.openID, "output_index": s.openIndex, "summary_index": 0, "text": text}); err != nil {
			return err
		}
		if err := s.send("response.reasoning_summary_part.done", map[string]any{"item_id": s.openID, "output_index": s.openIndex, "summary_index": 0, "part": part}); err != nil {
			return err
		}
		item := responsesReasoningItem(s.openID, text)
		s.place(s.openIndex, item)
		return s.send("response.output_item.done", map[string]any{"output_index": s.openIndex, "item": item})
	default:
		if err := s.send("response.output_text.done", map[string]any{"item_id": s.openID, "output_index": s.openIndex, "content_index": 0, "text": text, "logprobs": []any{}}); err != nil {
			return err
		}
		if err := s.send("response.content_part.done", map[string]any{"item_id": s.openID, "output_index": s.openIndex, "content_index": 0, "part": map[string]any{"type": "output_text", "text": text, "annotations": []any{}}}); err != nil {
			return err
		}
		item := responsesMessageItem(s.openID, text, "completed")
		s.place(s.openIndex, item)
		return s.send("response.output_item.done", map[string]any{"output_index": s.openIndex, "item": item})
	}
}

func (s *responsesStream) openItem(kind string) error {
	if s.open == kind {
		return nil
	}
	if err := s.closeOpen(); err != nil {
		return err
	}
	s.open, s.openIndex = kind, s.next
	s.next++
	if kind == "reasoning" {
		s.openID = "rs_" + corekit.RandomHex(16)
		if err := s.send("response.output_item.added", map[string]any{"output_index": s.openIndex, "item": map[string]any{"type": "reasoning", "id": s.openID, "summary": []any{}}}); err != nil {
			return err
		}
		return s.send("response.reasoning_summary_part.added", map[string]any{"item_id": s.openID, "output_index": s.openIndex, "summary_index": 0, "part": map[string]string{"type": "summary_text", "text": ""}})
	}
	s.openID = "msg_" + corekit.RandomHex(16)
	if err := s.send("response.output_item.added", map[string]any{"output_index": s.openIndex, "item": map[string]any{"type": "message", "id": s.openID, "status": "in_progress", "role": "assistant", "content": []any{}}}); err != nil {
		return err
	}
	return s.send("response.content_part.added", map[string]any{"item_id": s.openID, "output_index": s.openIndex, "content_index": 0, "part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}}})
}

func (s *responsesStream) chunk(c *canonicalChunk) error {
	if err := s.start(); err != nil {
		return err
	}
	if c.Usage != nil {
		s.usage = c.Usage
	}
	for _, choice := range c.Choices {
		if choice.Index != 0 {
			continue
		}
		d := choice.Delta
		reasoning := d.ReasoningContent
		if reasoning == "" {
			reasoning = d.Reasoning
		}
		if reasoning != "" {
			if err := s.openItem("reasoning"); err != nil {
				return err
			}
			s.openText.WriteString(reasoning)
			if err := s.textDelta(true, reasoning); err != nil {
				return err
			}
		}
		text := ""
		if d.Content != nil {
			text = *d.Content
		}
		if d.Refusal != nil {
			text += *d.Refusal
		}
		if text != "" {
			if err := s.openItem("message"); err != nil {
				return err
			}
			s.openText.WriteString(text)
			if err := s.textDelta(false, text); err != nil {
				return err
			}
		}
		for _, tc := range d.ToolCalls {
			item, ok := s.tools[tc.Index]
			if !ok {
				// Function calls are their own items; each event names its
				// item, so calls may even interleave.
				if err := s.closeOpen(); err != nil {
					return err
				}
				callID := tc.ID
				if callID == "" {
					callID = "call_" + corekit.RandomHex(12)
				}
				item = &responsesToolItem{id: "fc_" + corekit.RandomHex(16), callID: callID, name: tc.Function.Name, outputIndex: s.next}
				s.next++
				s.tools[tc.Index] = item
				s.toolOrder = append(s.toolOrder, tc.Index)
				if err := s.send("response.output_item.added", map[string]any{"output_index": item.outputIndex, "item": responsesCallItem(item.id, item.callID, item.name, "", "in_progress")}); err != nil {
					return err
				}
			}
			if tc.Function.Arguments != "" {
				item.args.WriteString(tc.Function.Arguments)
				if err := s.send("response.function_call_arguments.delta", map[string]any{"item_id": item.id, "output_index": item.outputIndex, "delta": tc.Function.Arguments}); err != nil {
					return err
				}
			}
		}
		if choice.FinishReason != nil && *choice.FinishReason != "" {
			s.finish = *choice.FinishReason
		}
	}
	return nil
}

func (s *responsesStream) closeAll() error {
	if err := s.closeOpen(); err != nil {
		return err
	}
	for _, index := range s.toolOrder {
		item := s.tools[index]
		args := item.args.String()
		if err := s.send("response.function_call_arguments.done", map[string]any{"item_id": item.id, "output_index": item.outputIndex, "name": item.name, "arguments": args}); err != nil {
			return err
		}
		done := responsesCallItem(item.id, item.callID, item.name, args, "completed")
		s.place(item.outputIndex, done)
		if err := s.send("response.output_item.done", map[string]any{"output_index": item.outputIndex, "item": done}); err != nil {
			return err
		}
	}
	s.toolOrder = nil
	return nil
}

func (s *responsesStream) items() []any {
	out := []any{}
	for _, item := range s.output {
		if item != nil {
			out = append(out, item)
		}
	}
	return out
}

func (s *responsesStream) done() error {
	if err := s.start(); err != nil {
		return err
	}
	if err := s.closeAll(); err != nil {
		return err
	}
	status, incomplete := responsesStatus(s.finish)
	event := "response.completed"
	if status == "incomplete" {
		event = "response.incomplete"
	}
	return s.send(event, map[string]any{"response": s.codec.object(status, s.items(), responsesUsageOf(s.usage), incomplete, nil)})
}

func (s *responsesStream) fail(message, kind string) error {
	if err := s.start(); err != nil {
		return err
	}
	if kind == "" {
		kind = "server_error"
	}
	return s.send("response.failed", map[string]any{"response": s.codec.object("failed", s.items(), responsesUsageOf(s.usage), nil, map[string]string{"code": kind, "message": message})})
}
