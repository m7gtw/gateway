package gateway

import (
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/corekit"
	"strconv"
	"strings"
)

// The Anthropic Messages ingress over the canonical chat format:
// decodeMessagesRequest turns /v1/messages into a chat request, and
// messagesCodec turns the chat answer, stream and errors back into Messages.

// messagesHints are fields that steer cost or latency but not the content
// of the answer; they are left out and listed in X-Gateway-Translation-Lossy.
var messagesHints = map[string]bool{"service_tier": true}

// cache_control, on a block, a tool or the request (automatic caching, on
// the last block), is carried in the canonical format; a target that
// cannot use it drops it and announces it per attempt.
var messagesFields = map[string]bool{"model": true, "messages": true, "max_tokens": true, "system": true, "stop_sequences": true, "temperature": true,
	"top_p": true, "tools": true, "tool_choice": true, "stream": true, "metadata": true, "thinking": true, "cache_control": true}

// messagesCacheMark validates a Messages cache_control and returns it in the
// canonical form; nil when absent.
func messagesCacheMark(raw json.RawMessage) (any, error) {
	mark, err := parseCacheControl(raw)
	if err != nil {
		return nil, badIngress("%s", err.Error())
	}
	if mark == nil {
		return nil, nil
	}
	return mark.anthropic(), nil
}

// messagesBlockMark is the cache mark of a content block; an empty text
// block cannot carry one, as the Messages API documents.
func messagesBlockMark(b messagesBlock) (any, error) {
	mark, err := messagesCacheMark(b.CacheControl)
	if err == nil && mark != nil && b.Type == "text" && b.Text == "" {
		return nil, badIngress("cache_control cannot mark an empty text block")
	}
	return mark, err
}

type messagesBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
	Source    *struct {
		Type      string `json:"type"`
		MediaType string `json:"media_type"`
		Data      string `json:"data"`
		URL       string `json:"url"`
	} `json:"source"`
	CacheControl json.RawMessage `json:"cache_control"`
	Citations    json.RawMessage `json:"citations"`
}

// messagesBlocks reads content that is a string or an array of blocks.
func messagesBlocks(raw json.RawMessage) ([]messagesBlock, error) {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return []messagesBlock{{Type: "text", Text: text}}, nil
	}
	var blocks []messagesBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, badIngress("content must be a string or an array of content blocks")
	}
	return blocks, nil
}

// messagesImage turns a Messages image block into a chat image part.
func messagesImage(b messagesBlock) (map[string]any, error) {
	if b.Source == nil {
		return nil, badIngress("image blocks need a source")
	}
	switch b.Source.Type {
	case "base64":
		if !strings.HasPrefix(b.Source.MediaType, "image/") || b.Source.Data == "" {
			return nil, badIngress("base64 images need an image media_type and data")
		}
		return map[string]any{"type": "image_url", "image_url": map[string]string{"url": "data:" + b.Source.MediaType + ";base64," + b.Source.Data}}, nil
	case "url":
		if b.Source.URL == "" {
			return nil, badIngress("url images need a url")
		}
		return map[string]any{"type": "image_url", "image_url": map[string]string{"url": b.Source.URL}}, nil
	}
	return nil, noEquivalent("image source %q has no equivalent in the canonical chat format", b.Source.Type)
}

func decodeMessagesRequest(body map[string]json.RawMessage, notes lossNotes) (map[string]json.RawMessage, bool, error) {
	for field := range body {
		if messagesHints[field] {
			notes.add(field)
			continue
		}
		if !messagesFields[field] {
			return nil, false, noEquivalent("%s has no equivalent in the canonical chat format", field)
		}
	}
	out := map[string]json.RawMessage{}
	var stream bool
	if raw, ok := body["stream"]; ok && string(raw) != "null" {
		if json.Unmarshal(raw, &stream) != nil {
			return nil, false, badIngress("stream must be a boolean")
		}
	}
	var maxTokens int
	if json.Unmarshal(body["max_tokens"], &maxTokens) != nil || maxTokens < 1 {
		return nil, false, badIngress("max_tokens must be a positive integer")
	}
	out["max_completion_tokens"] = rawJSON(maxTokens)
	messages := []any{}
	if raw, ok := body["system"]; ok && string(raw) != "null" {
		blocks, err := messagesBlocks(raw)
		if err != nil {
			return nil, false, badIngress("system must be a string or an array of text blocks")
		}
		parts := []any{}
		for _, b := range blocks {
			if b.Type != "text" {
				return nil, false, badIngress("system blocks must be text")
			}
			mark, err := messagesBlockMark(b)
			if err != nil {
				return nil, false, err
			}
			if b.Text != "" {
				part := map[string]any{"type": "text", "text": b.Text}
				if mark != nil {
					part["cache_control"] = mark
				}
				parts = append(parts, part)
			}
		}
		if len(parts) > 0 {
			messages = append(messages, map[string]any{"role": "system", "content": parts})
		}
	}
	var turns []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(body["messages"], &turns) != nil || len(turns) == 0 {
		return nil, false, badIngress("messages must be a non-empty array")
	}
	for _, turn := range turns {
		blocks, err := messagesBlocks(turn.Content)
		if err != nil {
			return nil, false, err
		}
		switch turn.Role {
		case "user":
			parts := []any{}
			for _, b := range blocks {
				mark, err := messagesBlockMark(b)
				if err != nil {
					return nil, false, err
				}
				switch b.Type {
				case "text":
					if b.Text != "" {
						part := map[string]any{"type": "text", "text": b.Text}
						if mark != nil {
							part["cache_control"] = mark
						}
						parts = append(parts, part)
					}
				case "image":
					part, err := messagesImage(b)
					if err != nil {
						return nil, false, err
					}
					if mark != nil {
						part["cache_control"] = mark
					}
					parts = append(parts, part)
				case "tool_result":
					if b.ToolUseID == "" {
						return nil, false, badIngress("tool_result blocks need tool_use_id")
					}
					if b.IsError {
						// Chat has no error flag on a tool message; the
						// content still says what failed.
						notes.add("tool_result.is_error")
					}
					text, inner, err := messagesToolResultText(b.Content)
					if err != nil {
						return nil, false, err
					}
					tool := map[string]any{"role": "tool", "tool_call_id": b.ToolUseID, "content": text}
					if mark == nil {
						mark = inner
					}
					if mark != nil {
						// The canonical tool message has text content: the
						// mark rides on the message, its one block.
						tool["cache_control"] = mark
					}
					messages = append(messages, tool)
				default:
					return nil, false, noEquivalent("%s blocks have no equivalent in the canonical chat format", b.Type)
				}
			}
			if len(parts) > 0 {
				messages = append(messages, map[string]any{"role": "user", "content": parts})
			}
		case "assistant":
			var text strings.Builder
			calls := []any{}
			// Cache marks: a marked text block keeps its own text
			// part, so the point stays where the client put it; a mark on a
			// tool call rides on the message, whose last block is its last
			// tool call. Thinking blocks are not replayed, so neither are
			// their marks (the provider refuses a mark on one anyway).
			var textParts []any
			textMarked := false
			var callMark any
			for _, b := range blocks {
				mark, err := messagesBlockMark(b)
				if err != nil {
					return nil, false, err
				}
				switch b.Type {
				case "text":
					text.WriteString(b.Text)
					part := map[string]any{"type": "text", "text": b.Text}
					if mark != nil {
						part["cache_control"], textMarked = mark, true
					}
					if b.Text != "" {
						textParts = append(textParts, part)
					}
				case "tool_use":
					if mark != nil {
						callMark = mark
					}
					if b.ID == "" || b.Name == "" {
						return nil, false, badIngress("tool_use blocks need an id and a name")
					}
					input := b.Input
					if len(input) == 0 || string(input) == "null" {
						input = json.RawMessage(`{}`)
					}
					calls = append(calls, map[string]any{"id": b.ID, "type": "function", "function": map[string]string{"name": b.Name, "arguments": compactArgs(input)}})
				case "thinking", "redacted_thinking":
					// Chat Completions has no field to replay signed
					// thinking; the turn goes without it.
					notes.add("thinking_blocks")
				default:
					return nil, false, noEquivalent("%s blocks have no equivalent in the canonical chat format", b.Type)
				}
			}
			m := map[string]any{"role": "assistant"}
			switch {
			case text.Len() > 0 && textMarked:
				m["content"] = textParts
			case text.Len() > 0:
				m["content"] = text.String()
			default:
				m["content"] = nil
			}
			if len(calls) > 0 {
				m["tool_calls"] = calls
				if callMark != nil {
					m["cache_control"] = callMark
				}
			}
			if text.Len() > 0 || len(calls) > 0 {
				messages = append(messages, m)
			}
		default:
			return nil, false, badIngress("role %q is not a Messages role", turn.Role)
		}
	}
	// Automatic caching (a top-level cache_control) marks the last block of
	// the request; in the canonical format that is the last message.
	if raw, ok := body["cache_control"]; ok {
		mark, err := messagesCacheMark(raw)
		if err != nil {
			return nil, false, err
		}
		if len(messages) == 0 {
			mark = nil
		}
		if mark != nil {
			last := messages[len(messages)-1].(map[string]any)
			if _, set := last["cache_control"]; !set {
				last["cache_control"] = mark
			}
		}
	}
	out["messages"] = rawJSON(messages)
	for _, field := range []string{"temperature", "top_p"} {
		if raw, ok := body[field]; ok && string(raw) != "null" {
			out[field] = raw
		}
	}
	if raw, ok := body["stop_sequences"]; ok && string(raw) != "null" {
		var stops []string
		if json.Unmarshal(raw, &stops) != nil {
			return nil, false, badIngress("stop_sequences must be an array of strings")
		}
		if len(stops) > 0 {
			out["stop"] = rawJSON(stops)
		}
	}
	if raw, ok := body["metadata"]; ok && string(raw) != "null" {
		var meta map[string]json.RawMessage
		if json.Unmarshal(raw, &meta) != nil {
			return nil, false, badIngress("metadata must be an object")
		}
		for key, value := range meta {
			if key != "user_id" {
				return nil, false, noEquivalent("metadata.%s has no equivalent in the canonical chat format", key)
			}
			var user string
			if json.Unmarshal(value, &user) == nil && user != "" {
				out["user"] = rawString(user)
			}
		}
	}
	if raw, ok := body["thinking"]; ok && string(raw) != "null" {
		var thinking struct {
			Type   string `json:"type"`
			Budget int    `json:"budget_tokens"`
		}
		if json.Unmarshal(raw, &thinking) != nil {
			return nil, false, badIngress("thinking must be an object")
		}
		switch thinking.Type {
		case "disabled":
		case "enabled":
			// The canonical format has an effort, not a budget; the
			// boundaries are the budgets the Anthropic encoder sends.
			effort := "high"
			switch {
			case thinking.Budget <= claudeThinkingBudget["low"]:
				effort = "low"
			case thinking.Budget <= claudeThinkingBudget["medium"]:
				effort = "medium"
			}
			out["reasoning_effort"] = rawString(effort)
			notes.add("thinking.budget_tokens")
		default:
			return nil, false, noEquivalent("thinking type %q has no equivalent in the canonical chat format", thinking.Type)
		}
	}
	if raw, ok := body["tools"]; ok && string(raw) != "null" {
		var tools []struct {
			Type         string          `json:"type"`
			Name         string          `json:"name"`
			Description  string          `json:"description"`
			InputSchema  json.RawMessage `json:"input_schema"`
			CacheControl json.RawMessage `json:"cache_control"`
		}
		if json.Unmarshal(raw, &tools) != nil {
			return nil, false, badIngress("tools must be an array")
		}
		defs := []any{}
		for _, t := range tools {
			if t.Type != "" && t.Type != "custom" {
				return nil, false, noEquivalent("tool type %q is a provider tool with no equivalent in the canonical chat format", t.Type)
			}
			if t.Name == "" {
				return nil, false, badIngress("tools need a name")
			}
			mark, err := messagesCacheMark(t.CacheControl)
			if err != nil {
				return nil, false, err
			}
			fn := map[string]any{"name": t.Name}
			if t.Description != "" {
				fn["description"] = t.Description
			}
			if len(t.InputSchema) > 0 && string(t.InputSchema) != "null" {
				fn["parameters"] = t.InputSchema
			}
			def := map[string]any{"type": "function", "function": fn}
			if mark != nil {
				def["cache_control"] = mark
			}
			defs = append(defs, def)
		}
		if len(defs) > 0 {
			out["tools"] = rawJSON(defs)
		}
	}
	if raw, ok := body["tool_choice"]; ok && string(raw) != "null" {
		var choice struct {
			Type                   string `json:"type"`
			Name                   string `json:"name"`
			DisableParallelToolUse bool   `json:"disable_parallel_tool_use"`
		}
		if json.Unmarshal(raw, &choice) != nil {
			return nil, false, badIngress("tool_choice must be an object")
		}
		switch choice.Type {
		case "auto":
			out["tool_choice"] = rawString("auto")
		case "any":
			out["tool_choice"] = rawString("required")
		case "none":
			out["tool_choice"] = rawString("none")
		case "tool":
			if choice.Name == "" {
				return nil, false, badIngress("tool_choice tool needs a name")
			}
			out["tool_choice"] = rawJSON(map[string]any{"type": "function", "function": map[string]string{"name": choice.Name}})
		default:
			return nil, false, badIngress("tool_choice type must be auto, any, tool or none")
		}
		if choice.DisableParallelToolUse && choice.Type != "none" {
			out["parallel_tool_calls"] = json.RawMessage(`false`)
		}
	}
	return out, stream, nil
}

// messagesToolResultText reads tool_result content: a string or text blocks.
func messagesToolResultText(raw json.RawMessage) (string, any, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil, nil
	}
	blocks, err := messagesBlocks(raw)
	if err != nil {
		return "", nil, err
	}
	var b strings.Builder
	// The result becomes one canonical block: the last cache mark inside it
	// ends at the end of the result.
	var mark any
	for _, block := range blocks {
		if block.Type != "text" {
			return "", nil, noEquivalent("tool_result %s content has no equivalent in the canonical chat format", block.Type)
		}
		inner, err := messagesCacheMark(block.CacheControl)
		if err != nil {
			return "", nil, err
		}
		if inner != nil {
			mark = inner
		}
		b.WriteString(block.Text)
	}
	return b.String(), mark, nil
}

// messagesStopReason maps a canonical finish_reason to a Messages stop_reason.
func messagesStopReason(finish string) string {
	switch finish {
	case "length":
		return "max_tokens"
	case "tool_calls", "function_call":
		return "tool_use"
	case "content_filter":
		return "refusal"
	}
	return "end_turn"
}

func messagesUsage(u *canonicalUsage) map[string]any {
	if u == nil {
		return map[string]any{"input_tokens": 0, "output_tokens": 0}
	}
	return map[string]any{"input_tokens": u.uncachedInput(), "output_tokens": u.CompletionTokens,
		"cache_creation_input_tokens": u.PromptTokensDetails.CacheCreationTokens, "cache_read_input_tokens": u.PromptTokensDetails.CachedTokens}
}

// messagesErrorType is the Messages error type for an HTTP status.
func messagesErrorType(status int) string {
	switch status {
	case 400, 422:
		return "invalid_request_error"
	case 401:
		return "authentication_error"
	case 402:
		return "billing_error"
	case 403:
		return "permission_error"
	case 404:
		return "not_found_error"
	case 413:
		return "request_too_large"
	case 429:
		return "rate_limit_error"
	case 504:
		return "timeout_error"
	case 503, 529:
		return "overloaded_error"
	}
	if status >= 500 {
		return "api_error"
	}
	return "invalid_request_error"
}

type messagesCodec struct {
	model string
}

func (c *messagesCodec) response(raw []byte) ([]byte, error) {
	resp, err := parseCanonicalResponse(raw)
	if err != nil {
		return nil, err
	}
	choice := resp.Choices[0]
	content := []any{}
	if reasoning := choice.Message.reasoning(); reasoning != "" {
		// The canonical format carries no signature; an empty one tells a
		// client that the block cannot be replayed to Anthropic as signed.
		content = append(content, map[string]any{"type": "thinking", "thinking": reasoning, "signature": ""})
	}
	text, err := choice.Message.text()
	if err != nil {
		return nil, err
	}
	if text != "" {
		content = append(content, map[string]any{"type": "text", "text": text})
	}
	if choice.Message.Refusal != "" {
		content = append(content, map[string]any{"type": "text", "text": choice.Message.Refusal})
	}
	for _, call := range choice.Message.ToolCalls {
		input, err := toolArguments(call.Function.Arguments)
		if err != nil {
			return nil, err
		}
		id := call.ID
		if id == "" {
			id = "toolu_" + corekit.RandomHex(12)
		}
		content = append(content, map[string]any{"type": "tool_use", "id": id, "name": call.Function.Name, "input": input})
	}
	stop := messagesStopReason(refusalFinish(choice.FinishReason, choice.Message.Refusal != ""))
	return json.Marshal(map[string]any{"id": "msg_" + corekit.RandomHex(12), "type": "message", "role": "assistant", "model": c.model, "content": content,
		"stop_reason": stop, "stop_sequence": nil, "usage": messagesUsage(resp.Usage)})
}

func (c *messagesCodec) upstreamError(status int, message, _ string) []byte {
	b, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]string{"type": messagesErrorType(status), "message": message}})
	return b
}

func (c *messagesCodec) stream(emit sseEmitter) canonicalSink {
	return &messagesStream{emit: emit, model: c.model, id: "msg_" + corekit.RandomHex(12), tools: map[int]int{}, closed: map[int]bool{}}
}

// messagesStream writes Messages SSE: message_start, the content blocks,
// message_delta with the stop reason and usage, message_stop. Text and
// thinking are one open block at a time; tool_use blocks are keyed by the
// canonical tool index and stay open until the answer ends, so argument
// deltas of parallel calls are routed by index even when a provider
// interleaves them (each delta names its block index, which is how the
// Messages SDKs accumulate).
type messagesStream struct {
	emit     sseEmitter
	model    string
	id       string
	started  bool
	next     int    // index of the next block
	open     string // the open text or thinking block: "", "text" or "thinking"
	openAt   int
	tools    map[int]int // canonical tool index -> block index
	toolList []int       // open tool blocks, in order
	closed   map[int]bool
	finish   string
	usage    *canonicalUsage
	refused  bool
}

var errLateToolDelta = errors.New("the provider sent tool arguments after text that followed the call, which Messages content blocks cannot express")

func (m *messagesStream) send(event string, data map[string]any) error {
	data["type"] = event
	return m.emit(event, data)
}

func (m *messagesStream) start() error {
	if m.started {
		return nil
	}
	m.started = true
	return m.send("message_start", map[string]any{"message": map[string]any{"id": m.id, "type": "message", "role": "assistant", "model": m.model,
		"content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 0, "output_tokens": 0}}})
}

// closeText closes the open text or thinking block.
func (m *messagesStream) closeText() error {
	if m.open == "" {
		return nil
	}
	m.open = ""
	return m.send("content_block_stop", map[string]any{"index": m.openAt})
}

// closeTools closes every open tool block, in the order they opened.
func (m *messagesStream) closeTools() error {
	for _, index := range m.toolList {
		block := m.tools[index]
		m.closed[index] = true
		if err := m.send("content_block_stop", map[string]any{"index": block}); err != nil {
			return err
		}
	}
	m.toolList = nil
	return nil
}

// blockDelta writes a content_block_delta with one string member, as
// json.Marshal writes the map {"type": event, "index": index, "delta":
// {"type": deltaType, member: value}}: keys in sorted order.
func (m *messagesStream) blockDelta(index int, deltaType, member, value string) error {
	b := append(make([]byte, 0, 96+len(value)), `{"delta":{"`...)
	b = append(b, member...)
	b = append(b, `":`...)
	b = appendJSONString(b, value)
	b = append(b, `,"type":"`...)
	b = append(b, deltaType...)
	b = append(b, `"},"index":`...)
	b = strconv.AppendInt(b, int64(index), 10)
	b = append(b, `,"type":"content_block_delta"}`...)
	return m.emit("content_block_delta", preEncodedJSON(b))
}

// textDelta writes a text or thinking delta (member text or thinking),
// opening its block first when another one is open.
func (m *messagesStream) textDelta(kind, deltaType, member, value string) error {
	if m.open != kind {
		if err := m.closeText(); err != nil {
			return err
		}
		// Text after tool calls starts a new block; the calls are done.
		if err := m.closeTools(); err != nil {
			return err
		}
		block := map[string]any{"type": "text", "text": ""}
		if kind == "thinking" {
			block = map[string]any{"type": "thinking", "thinking": "", "signature": ""}
		}
		m.open, m.openAt = kind, m.next
		m.next++
		if err := m.send("content_block_start", map[string]any{"index": m.openAt, "content_block": block}); err != nil {
			return err
		}
	}
	return m.blockDelta(m.openAt, deltaType, member, value)
}

func (m *messagesStream) chunk(c *canonicalChunk) error {
	if err := m.start(); err != nil {
		return err
	}
	if c.Usage != nil {
		m.usage = c.Usage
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
			if err := m.textDelta("thinking", "thinking_delta", "thinking", reasoning); err != nil {
				return err
			}
		}
		if d.Content != nil && *d.Content != "" {
			if err := m.textDelta("text", "text_delta", "text", *d.Content); err != nil {
				return err
			}
		}
		if d.Refusal != nil && *d.Refusal != "" {
			m.refused = true
			if err := m.textDelta("text", "text_delta", "text", *d.Refusal); err != nil {
				return err
			}
		}
		for _, tc := range d.ToolCalls {
			if m.closed[tc.Index] {
				return errLateToolDelta
			}
			block, ok := m.tools[tc.Index]
			if !ok {
				if err := m.closeText(); err != nil {
					return err
				}
				id := tc.ID
				if id == "" {
					id = "toolu_" + corekit.RandomHex(12)
				}
				block = m.next
				m.next++
				m.tools[tc.Index] = block
				m.toolList = append(m.toolList, tc.Index)
				if err := m.send("content_block_start", map[string]any{"index": block, "content_block": map[string]any{"type": "tool_use", "id": id, "name": tc.Function.Name, "input": map[string]any{}}}); err != nil {
					return err
				}
			}
			if tc.Function.Arguments != "" {
				if err := m.blockDelta(block, "input_json_delta", "partial_json", tc.Function.Arguments); err != nil {
					return err
				}
			}
		}
		if choice.FinishReason != nil && *choice.FinishReason != "" {
			m.finish = *choice.FinishReason
		}
	}
	return nil
}

func (m *messagesStream) done() error {
	if err := m.start(); err != nil {
		return err
	}
	if err := m.closeText(); err != nil {
		return err
	}
	if err := m.closeTools(); err != nil {
		return err
	}
	if err := m.send("message_delta", map[string]any{"delta": map[string]any{"stop_reason": messagesStopReason(refusalFinish(m.finish, m.refused)), "stop_sequence": nil}, "usage": messagesUsage(m.usage)}); err != nil {
		return err
	}
	return m.send("message_stop", map[string]any{})
}

func (m *messagesStream) fail(message, kind string) error {
	if err := m.start(); err != nil {
		return err
	}
	errType, _, _ := errorKinds(kind)
	return m.send("error", map[string]any{"error": map[string]string{"type": errType, "message": message}})
}
