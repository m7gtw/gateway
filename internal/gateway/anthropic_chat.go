package gateway

import (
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

// Chat Completions on the native Anthropic Messages API.
// Anthropic's own
// OpenAI-compatible endpoint (preset anthropic_openai) stays available, but
// Anthropic documents it for evaluation: it drops prompt caching usage and
// returns no thinking. A field Messages cannot honor is refused with 422
// before any paid call, never dropped silently (unsupported_parameters: drop
// removes it and reports it); https://m7gtw.com/docs/features/providers/ lists the losses.

var anthropicChatFields = map[string]bool{"model": true, "messages": true, "stream": true, "stream_options": true, "max_tokens": true, "max_completion_tokens": true,
	"temperature": true, "top_p": true, "stop": true, "tools": true, "tool_choice": true, "user": true, "reasoning_effort": true, "parallel_tool_calls": true}

// satisfiedWithoutForwarding reports a Chat Completions field that a native
// protocol honors by leaving it out. "store": false asks the provider not to
// keep the completion, which Messages, generateContent and Converse never do
// for an API call, so it is met without being sent; "store": true is still
// refused because no such storage exists there.
func satisfiedWithoutForwarding(field string, raw json.RawMessage) bool {
	return field == "store" && strings.TrimSpace(string(raw)) == "false"
}

// anthropicDefaultMaxTokens fills the max_tokens Messages requires and Chat
// Completions leaves optional; it is the common default for Anthropic.
const anthropicDefaultMaxTokens = 4096

// anthropicChatRequestImages is anthropicChatRequestWith with image
// references: an https URL becomes a url source Anthropic fetches.
func anthropicChatRequestImages(body map[string]json.RawMessage, model string, stream bool, cache *promptCacheAttempt, images imageOptions, adaptiveThinking bool) ([]byte, string, error) {
	for field, raw := range body {
		if !anthropicChatFields[field] && !satisfiedWithoutForwarding(field, raw) {
			return nil, "", fmt.Errorf("%s is not supported by the Anthropic Messages API", field)
		}
	}
	var messages []openaiMessage
	if err := json.Unmarshal(body["messages"], &messages); err != nil || len(messages) == 0 {
		return nil, "", errors.New("messages are required")
	}
	var system []map[string]any
	var turns []map[string]any
	appendBlock := func(role string, block map[string]any) {
		// Messages alternates user and assistant; consecutive turns of one
		// role (a tool result after another) become one turn.
		if n := len(turns); n > 0 && turns[n-1]["role"] == role {
			turns[n-1]["content"] = append(turns[n-1]["content"].([]map[string]any), block)
			return
		}
		turns = append(turns, map[string]any{"role": role, "content": []map[string]any{block}})
	}
	// markLast puts a message's own cache_control on the last block it
	// produced, unless that block carries a part's mark already.
	markLast := func(blocks []map[string]any, mark *cacheControl) error {
		if mark != nil && len(blocks) == 0 {
			return errEmptyCacheMark
		}
		if mark == nil || blocks[len(blocks)-1]["cache_control"] != nil {
			return nil
		}
		if err := cacheableBlock(blocks[len(blocks)-1]); err != nil {
			return err
		}
		blocks[len(blocks)-1]["cache_control"] = mark.anthropic()
		return nil
	}
	for _, m := range messages {
		own, err := parseCacheControl(m.CacheControl)
		if err != nil {
			return nil, "", err
		}
		marks, err := contentCacheMarks(m.Content)
		if err != nil {
			return nil, "", err
		}
		switch m.Role {
		case "system", "developer":
			blocks, err := anthropicTextBlocks(m.Content, marks)
			if err != nil {
				return nil, "", err
			}
			if err := markLast(blocks, own); err != nil {
				return nil, "", err
			}
			system = append(system, blocks...)
		case "user":
			blocks, err := contentBlocksWith(m.Content, images)
			if err != nil {
				return nil, "", err
			}
			var produced []map[string]any
			for i, b := range blocks {
				var block map[string]any
				if text, ok := b["text"].(string); ok {
					block = map[string]any{"type": "text", "text": text}
				} else if img, ok := b["image"].(map[string]any); ok {
					// contentBlocks yields Converse image blocks from data URLs.
					src := img["source"].(map[string]string)
					block = map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/" + img["format"].(string), "data": src["bytes"]}}
				} else if ref, ok := b["imageRef"].(map[string]string); ok && ref["url"] != "" {
					// An https URL Anthropic fetches itself.
					block = map[string]any{"type": "image", "source": map[string]any{"type": "url", "url": ref["url"]}}
				} else {
					continue
				}
				if i < len(marks) && marks[i] != nil {
					if err := cacheableBlock(block); err != nil {
						return nil, "", err
					}
					block["cache_control"] = marks[i].anthropic()
				}
				appendBlock("user", block)
				produced = append(produced, block)
			}
			if err := markLast(produced, own); err != nil {
				return nil, "", err
			}
		case "assistant":
			var produced []map[string]any
			if len(m.Content) > 0 && string(m.Content) != "null" {
				blocks, err := anthropicTextBlocks(m.Content, marks)
				if err != nil {
					return nil, "", err
				}
				for _, block := range blocks {
					appendBlock("assistant", block)
					produced = append(produced, block)
				}
			}
			for _, call := range m.ToolCalls {
				args := json.RawMessage(call.Function.Arguments)
				if len(args) == 0 {
					args = json.RawMessage(`{}`)
				}
				var input map[string]any
				if json.Unmarshal(args, &input) != nil {
					return nil, "", errors.New("tool call arguments must be a JSON object")
				}
				if call.ID == "" || call.Function.Name == "" {
					return nil, "", errors.New("tool calls need an id and a function name")
				}
				block := map[string]any{"type": "tool_use", "id": call.ID, "name": call.Function.Name, "input": args}
				appendBlock("assistant", block)
				produced = append(produced, block)
			}
			if err := markLast(produced, own); err != nil {
				return nil, "", err
			}
		case "tool":
			if m.ToolCallID == "" {
				return nil, "", errors.New("tool messages need tool_call_id")
			}
			text, err := contentText(m.Content)
			if err != nil {
				return nil, "", err
			}
			block := map[string]any{"type": "tool_result", "tool_use_id": m.ToolCallID, "content": text}
			// A tool result is one block: a mark on any of its parts, or on
			// the message, ends at the end of the result.
			if mark := lastMark(own, marks); mark != nil {
				block["cache_control"] = mark.anthropic()
			}
			appendBlock("user", block)
		default:
			return nil, "", fmt.Errorf("role %q is not supported", m.Role)
		}
	}
	if len(turns) == 0 {
		return nil, "", errors.New("messages need at least one user or assistant turn")
	}
	out := map[string]any{"model": model, "messages": turns, "max_tokens": anthropicDefaultMaxTokens}
	if len(system) > 0 {
		out["system"] = system
	}
	if stream {
		out["stream"] = true
	}
	maxSet := false
	for _, field := range []string{"max_tokens", "max_completion_tokens"} {
		if raw, ok := body[field]; ok && string(raw) != "null" {
			var n int
			if json.Unmarshal(raw, &n) != nil || n < 1 {
				return nil, "", fmt.Errorf("%s must be a positive integer", field)
			}
			out["max_tokens"], maxSet = n, true
		}
	}
	for _, field := range []string{"temperature", "top_p"} {
		if raw, ok := body[field]; ok && string(raw) != "null" {
			var n float64
			if json.Unmarshal(raw, &n) != nil {
				return nil, "", fmt.Errorf("%s must be a number", field)
			}
			out[field] = n
		}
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
	if raw, ok := body["user"]; ok && string(raw) != "null" {
		var user string
		if json.Unmarshal(raw, &user) != nil {
			return nil, "", errors.New("user must be a string")
		}
		out["metadata"] = map[string]any{"user_id": user}
	}
	if raw, ok := body["reasoning_effort"]; ok && string(raw) != "null" {
		var effort string
		if json.Unmarshal(raw, &effort) != nil {
			return nil, "", errors.New("reasoning_effort must be a string")
		}
		if t, set := out["temperature"].(float64); set && t != 1 {
			return nil, "", errors.New("Claude thinking requires temperature 1 or unset")
		}
		if adaptiveThinking {
			// thinking_mode: adaptive. The Claude models that removed
			// the token budget think adaptively and take the depth as an
			// effort; they refuse type enabled with budget_tokens. There is
			// no budget to fit inside max_tokens.
			if !claudeAdaptiveEffort[effort] {
				return nil, "", errors.New("reasoning_effort must be low, medium, high, xhigh or max for Claude adaptive thinking")
			}
			if !maxSet {
				out["max_tokens"] = claudeAdaptiveDefaultMaxTokens(effort)
			}
			delete(out, "top_p")
			out["thinking"] = map[string]any{"type": "adaptive"}
			out["output_config"] = map[string]any{"effort": effort}
		} else {
			budget, ok := claudeThinkingBudget[effort]
			if !ok {
				return nil, "", errors.New("reasoning_effort must be low, medium or high for Claude")
			}
			// Chat Completions has no field to replay Claude's signed thinking
			// blocks on a tool turn. Measured on 2026-10-26: Messages accepts the
			// continuation without them and answers that turn without thinking,
			// so the request goes as is and the loss is documented.
			if max, _ := out["max_tokens"].(int); maxSet && max <= budget {
				return nil, "", fmt.Errorf("max_tokens must exceed the %d-token thinking budget of reasoning_effort %s", budget, effort)
			} else if !maxSet {
				out["max_tokens"] = budget + anthropicDefaultMaxTokens
			}
			delete(out, "top_p")
			out["thinking"] = map[string]any{"type": "enabled", "budget_tokens": budget}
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
			CacheControl json.RawMessage `json:"cache_control"`
		}
		if json.Unmarshal(raw, &tools) != nil {
			return nil, "", errors.New("tools must be an array of functions")
		}
		var defs []map[string]any
		for _, t := range tools {
			if t.Type != "function" || t.Function.Name == "" {
				return nil, "", errors.New("only function tools are supported by the Anthropic Messages API")
			}
			schema := t.Function.Parameters
			if len(schema) == 0 || string(schema) == "null" {
				schema = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			def := map[string]any{"name": t.Function.Name, "input_schema": schema}
			if t.Function.Description != "" {
				def["description"] = t.Function.Description
			}
			mark, err := parseCacheControl(t.CacheControl)
			if err != nil {
				return nil, "", err
			}
			if mark != nil {
				def["cache_control"] = mark.anthropic()
			}
			defs = append(defs, def)
		}
		if len(defs) > 0 {
			out["tools"] = defs
		}
	}
	choice := map[string]any{}
	if rawChoice, ok := body["tool_choice"]; ok && string(rawChoice) != "null" {
		var named struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		}
		var mode string
		switch {
		case json.Unmarshal(rawChoice, &mode) == nil && mode == "auto":
			choice["type"] = "auto"
		case json.Unmarshal(rawChoice, &mode) == nil && mode == "required":
			choice["type"] = "any"
		case json.Unmarshal(rawChoice, &mode) == nil && mode == "none":
			choice["type"] = "none"
		case json.Unmarshal(rawChoice, &named) == nil && named.Function.Name != "":
			choice["type"], choice["name"] = "tool", named.Function.Name
		default:
			return nil, "", errors.New("tool_choice must be auto, required, none or a named function")
		}
	}
	if raw, ok := body["parallel_tool_calls"]; ok && string(raw) != "null" {
		var parallel bool
		if json.Unmarshal(raw, &parallel) != nil {
			return nil, "", errors.New("parallel_tool_calls must be a boolean")
		}
		if !parallel {
			if choice["type"] == nil {
				choice["type"] = "auto"
			}
			if choice["type"] != "none" {
				choice["disable_parallel_tool_use"] = true
			}
		}
	}
	if len(choice) > 0 {
		if out["tools"] == nil {
			return nil, "", errors.New("tool_choice needs tools")
		}
		out["tool_choice"] = choice
	}
	if err := anthropicCachePoints(out, cache); err != nil {
		return nil, "", err
	}
	payload, err := json.Marshal(out)
	if err != nil {
		return nil, "", err
	}
	return payload, "/messages", nil
}

// anthropicTextBlocks are the Messages text blocks of a system or assistant
// message. Without marks its parts join into one block, as before this change; a
// marked part keeps its own block, so the mark ends where the client put it.
func anthropicTextBlocks(raw json.RawMessage, marks []*cacheControl) ([]map[string]any, error) {
	if marks == nil {
		text, err := contentText(raw)
		if err != nil || text == "" {
			return nil, err
		}
		return []map[string]any{{"type": "text", "text": text}}, nil
	}
	blocks, err := contentBlocks(raw)
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	for i, b := range blocks {
		text, ok := b["text"].(string)
		if !ok {
			return nil, errors.New("only text is supported here")
		}
		block := map[string]any{"type": "text", "text": text}
		if i < len(marks) && marks[i] != nil {
			if err := cacheableBlock(block); err != nil {
				return nil, err
			}
			block["cache_control"] = marks[i].anthropic()
		} else if text == "" {
			continue
		}
		out = append(out, block)
	}
	return out, nil
}

// cacheableBlock refuses a mark the provider documents as uncacheable: an
// empty text block.
func cacheableBlock(block map[string]any) error {
	if text, ok := block["text"].(string); ok && block["type"] == "text" && text == "" {
		return errEmptyCacheMark
	}
	return nil
}

// anthropicCachePoints checks the request's marks in prompt order and, when
// the client placed none, adds the target's automatic points.
func anthropicCachePoints(out map[string]any, cache *promptCacheAttempt) error {
	tools, _ := out["tools"].([]map[string]any)
	system, _ := out["system"].([]map[string]any)
	turns, _ := out["messages"].([]map[string]any)
	var marks []*cacheControl
	collect := func(blocks []map[string]any) {
		for _, b := range blocks {
			if c, ok := b["cache_control"].(map[string]any); ok {
				ttl, _ := c["ttl"].(string)
				marks = append(marks, &cacheControl{ttl: ttl})
			}
		}
	}
	collect(tools)
	collect(system)
	for _, turn := range turns {
		collect(turn["content"].([]map[string]any))
	}
	if err := checkCacheMarks(marks); err != nil {
		return err
	}
	if cache == nil || len(marks) > 0 {
		return nil
	}
	layout := cacheLayout{hasTools: len(tools) > 0, hasSystem: len(system) > 0}
	if layout.hasTools {
		layout.tools = jsonSize(tools)
	}
	if layout.hasSystem {
		layout.system = jsonSize(system)
	}
	for _, turn := range turns {
		layout.turns = append(layout.turns, jsonSize(turn["content"]))
	}
	last := func(turn int) map[string]any {
		content := turns[turn]["content"].([]map[string]any)
		return content[len(content)-1]
	}
	placement := cache.place(layout, func(turn int) bool { return cacheableBlock(last(turn)) == nil })
	if placement.tools {
		tools[len(tools)-1]["cache_control"] = cache.mark.anthropic()
		cache.placed++
	}
	if placement.system {
		system[len(system)-1]["cache_control"] = cache.mark.anthropic()
		cache.placed++
	}
	for _, turn := range placement.turns {
		last(turn)["cache_control"] = cache.mark.anthropic()
		cache.placed++
	}
	return nil
}

type anthropicUsage struct {
	Input         int `json:"input_tokens"`
	Output        int `json:"output_tokens"`
	CacheCreation int `json:"cache_creation_input_tokens"`
	CacheRead     int `json:"cache_read_input_tokens"`
}

// chat reports cached and cache-written tokens inside prompt_tokens, as
// OpenAI does, so cost is not understated; cached_tokens says how many
// were read from the cache.
func (u anthropicUsage) chat() map[string]any {
	prompt := u.Input + u.CacheCreation + u.CacheRead
	out := map[string]any{"prompt_tokens": prompt, "completion_tokens": u.Output, "total_tokens": prompt + u.Output}
	if u.CacheRead > 0 || u.CacheCreation > 0 {
		out["prompt_tokens_details"] = map[string]int{"cached_tokens": u.CacheRead, "cache_creation_tokens": u.CacheCreation}
	}
	return out
}

func anthropicFinish(stop string) string {
	switch stop {
	case "max_tokens", "model_context_window_exceeded":
		return "length"
	case "tool_use":
		return "tool_calls"
	case "refusal":
		return "content_filter"
	}
	return "stop"
}

type anthropicBlock struct {
	Type     string          `json:"type"`
	Text     string          `json:"text"`
	Thinking string          `json:"thinking"`
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	Input    json.RawMessage `json:"input"`
}

func anthropicChatResponse(resp *http.Response, model string, stream, includeUsage bool, meter *providerMeter) (*http.Response, error) {
	if resp.StatusCode >= 300 {
		return resp, nil
	}
	if !stream {
		raw, err := readTranslatorAnswer(resp)
		if err != nil {
			return nil, err
		}
		var m struct {
			ID         string           `json:"id"`
			Type       string           `json:"type"`
			Content    []anthropicBlock `json:"content"`
			StopReason string           `json:"stop_reason"`
			Usage      anthropicUsage   `json:"usage"`
		}
		if json.Unmarshal(raw, &m) != nil || m.Type != "message" {
			return nil, errors.New("unexpected Anthropic response")
		}
		anthropicMeasure(meter, raw)
		var text, thinking textJoin
		var calls []map[string]any
		for _, b := range m.Content {
			switch b.Type {
			case "text":
				text.add(b.Text)
			case "thinking":
				thinking.add(b.Thinking)
			case "tool_use":
				calls = append(calls, map[string]any{"id": b.ID, "type": "function", "function": map[string]string{"name": b.Name, "arguments": compactArgs(b.Input)}})
			}
		}
		message := map[string]any{"role": "assistant", "content": text.String()}
		if reasoning := thinking.String(); reasoning != "" {
			message["reasoning_content"] = reasoning
		}
		if len(calls) > 0 {
			message["tool_calls"] = calls
		}
		body := map[string]any{"id": m.ID, "object": "chat.completion", "created": time.Now().Unix(), "model": model,
			"choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": anthropicFinish(m.StopReason)}}, "usage": m.Usage.chat()}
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
	translateChatInBackground(upstream, writer, "anthropic", func() error { return translateAnthropicStream(upstream, writer, model, includeUsage, meter) })
	resp.Body = reader
	resp.ContentLength = -1
	resp.Header.Del("Content-Length")
	resp.Header.Set("Content-Type", "text/event-stream")
	return resp, nil
}

// textJoin concatenates the texts of an answer's blocks. The usual answer
// has one block, which is kept as it is instead of being copied into a
// builder.
type textJoin struct {
	first string
	n     int
	b     strings.Builder
}

func (j *textJoin) add(s string) {
	switch j.n {
	case 0:
		j.first = s
	case 1:
		j.b.WriteString(j.first)
		j.b.WriteString(s)
	default:
		j.b.WriteString(s)
	}
	j.n++
}

func (j *textJoin) String() string {
	if j.n <= 1 {
		return j.first
	}
	return j.b.String()
}

// errAnthropicStream is an error event in the middle of a Messages stream
// (overloaded_error after the first byte). The stream is cut without
// [DONE], so a client never mistakes a truncated answer for a complete one.
var errAnthropicStream = errors.New("anthropic stream error")

// translateAnthropicStream turns Messages SSE events into Chat Completions
// chunks: text and thinking deltas, tool calls by block index, the stop
// reason and, when asked, the usage of message_start plus message_delta.
func translateAnthropicStream(src io.Reader, dst io.Writer, model string, includeUsage bool, meter *providerMeter) error {
	id := "chatcmpl-" + corekit.RandomHex(12)
	out := newChatChunkWriter(dst, model, time.Now().Unix())
	scanner, buffer := newLineScanner(src, translatorLineLimit)
	defer buffer.release()
	var usage anthropicUsage
	tools := map[int]int{} // content block index -> tool_calls index
	finish, started, stopped := "", false, false
	var measured anthropicStreamMeter
	for scanner.Scan() {
		line := scanner.Bytes()
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		data := bytes.TrimSpace(line[5:])
		var ev struct {
			Type    string `json:"type"`
			Index   int    `json:"index"`
			Message *struct {
				ID    string         `json:"id"`
				Usage anthropicUsage `json:"usage"`
			} `json:"message"`
			ContentBlock *anthropicBlock `json:"content_block"`
			Delta        *struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				Thinking    string `json:"thinking"`
				PartialJSON string `json:"partial_json"`
				StopReason  string `json:"stop_reason"`
			} `json:"delta"`
			Usage *anthropicUsage `json:"usage"`
			Error *struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &ev) != nil {
			continue
		}
		measured.event(data)
		var err error
		switch ev.Type {
		case "message_start":
			if ev.Message != nil {
				usage = ev.Message.Usage
				if ev.Message.ID != "" {
					id = ev.Message.ID
				}
			}
			err = out.role(id)
			started = true
		case "content_block_start":
			if ev.ContentBlock != nil && ev.ContentBlock.Type == "tool_use" {
				n := len(tools)
				tools[ev.Index] = n
				err = out.toolStart(id, n, ev.ContentBlock.ID, ev.ContentBlock.Name, "")
			}
		case "content_block_delta":
			if ev.Delta == nil {
				continue
			}
			switch ev.Delta.Type {
			case "text_delta":
				err = out.text(id, "content", ev.Delta.Text)
			case "thinking_delta":
				err = out.text(id, "reasoning_content", ev.Delta.Thinking)
			case "input_json_delta":
				if n, ok := tools[ev.Index]; ok && ev.Delta.PartialJSON != "" {
					err = out.toolArguments(id, n, ev.Delta.PartialJSON)
				}
			}
		case "message_delta":
			if ev.Delta != nil && ev.Delta.StopReason != "" {
				finish = anthropicFinish(ev.Delta.StopReason)
			}
			// message_delta carries cumulative output (and, on some models,
			// input) counts; zero means "not reported here".
			if ev.Usage != nil {
				if ev.Usage.Output > 0 {
					usage.Output = ev.Usage.Output
				}
				if ev.Usage.Input > 0 {
					usage.Input = ev.Usage.Input
				}
			}
		case "message_stop":
			stopped = true
		case "error":
			if ev.Error != nil {
				return providerError(errAnthropicStream, ev.Error.Type, ev.Error.Message)
			}
			return errAnthropicStream
		}
		if err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if !started || !stopped {
		return errAnthropicStream
	}
	measured.prove(meter)
	if finish == "" {
		finish = "stop"
	}
	if err := out.finish(id, finish); err != nil {
		return err
	}
	if includeUsage {
		if err := out.usage(id, usage.chat()); err != nil {
			return err
		}
	}
	_, err := io.WriteString(dst, "data: [DONE]\n\n")
	return err
}
