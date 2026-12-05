package gateway

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/corekit"
	"hash/crc32"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Native Amazon Bedrock: Chat Completions are translated
// to the Converse API, so every Bedrock chat model (Claude, Llama, Mistral,
// Nova, ...) works behind one alias, signed with SigV4. Streaming uses
// ConverseStream, whose binary event stream is re-emitted as OpenAI SSE.
// A field Converse cannot honor is refused, never dropped silently.

var bedrockChatFields = map[string]bool{"model": true, "messages": true, "stream": true, "stream_options": true, "max_tokens": true, "max_completion_tokens": true, "temperature": true, "top_p": true, "stop": true, "tools": true, "tool_choice": true, "user": true, "reasoning_effort": true}

// Thinking budgets per reasoning_effort for Claude, the mapping clients
// already expect, so the same effort gets the same depth everywhere.
var claudeThinkingBudget = map[string]int{"low": 1024, "medium": 2048, "high": 4096}

// claudeAdaptiveEffort is the effort levels of Claude adaptive thinking
// (output_config.effort), used with thinking_mode: adaptive.
var claudeAdaptiveEffort = map[string]bool{"low": true, "medium": true, "high": true, "xhigh": true, "max": true}

// claudeAdaptiveDefaultMaxTokens is the output limit of an adaptive
// thinking request whose client set none. Thinking counts inside the limit
// and has no budget to size it from, so the default leaves the same room
// as the largest budget did, and twice that at the two deepest efforts.
func claudeAdaptiveDefaultMaxTokens(effort string) int {
	room := claudeThinkingBudget["high"] + anthropicDefaultMaxTokens
	if effort == "xhigh" || effort == "max" {
		return 2 * room
	}
	return room
}

// reasoningFields turns reasoning_effort into the model family's own
// additionalModelRequestFields; a family without a reasoning switch is
// refused rather than silently answered without reasoning.
func reasoningFields(effort, model string, inference map[string]any, adaptiveThinking bool) (map[string]any, error) {
	id := model
	for _, prefix := range []string{"us.", "eu.", "apac.", "global."} {
		id = strings.TrimPrefix(id, prefix)
	}
	switch {
	case strings.HasPrefix(id, "anthropic.claude") && adaptiveThinking:
		// thinking_mode: adaptive: the same fields Anthropic Messages
		// takes, passed through Converse's additional model fields.
		if !claudeAdaptiveEffort[effort] {
			return nil, errors.New("reasoning_effort must be low, medium, high, xhigh or max for Claude adaptive thinking")
		}
		if t, set := inference["temperature"].(float64); set && t != 1 {
			return nil, errors.New("Claude thinking requires temperature 1 or unset")
		}
		if _, set := inference["maxTokens"].(int); !set {
			inference["maxTokens"] = claudeAdaptiveDefaultMaxTokens(effort)
		}
		delete(inference, "topP")
		return map[string]any{"thinking": map[string]any{"type": "adaptive"}, "output_config": map[string]any{"effort": effort}}, nil
	case strings.HasPrefix(id, "anthropic.claude"):
		budget, ok := claudeThinkingBudget[effort]
		if !ok {
			return nil, errors.New("reasoning_effort must be low, medium or high for Claude")
		}
		// Claude counts thinking inside max_tokens and needs room to answer.
		if max, set := inference["maxTokens"].(int); set && max <= budget {
			return nil, fmt.Errorf("max_tokens must exceed the %d-token thinking budget of reasoning_effort %s", budget, effort)
		} else if !set {
			inference["maxTokens"] = budget + 1024
		}
		if t, set := inference["temperature"].(float64); set && t != 1 {
			return nil, errors.New("Claude thinking requires temperature 1 or unset")
		}
		delete(inference, "topP")
		return map[string]any{"thinking": map[string]any{"type": "enabled", "budget_tokens": budget}}, nil
	case strings.HasPrefix(id, "openai.gpt-oss"):
		if effort != "low" && effort != "medium" && effort != "high" {
			return nil, errors.New("reasoning_effort must be low, medium or high")
		}
		return map[string]any{"reasoning_effort": effort}, nil
	}
	return nil, fmt.Errorf("reasoning_effort is not supported by Bedrock model %s", model)
}

type openaiMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCalls  []openaiToolUse `json:"tool_calls"`
	ToolCallID string          `json:"tool_call_id"`
	// CacheControl marks the end of the message's last block as a prompt
	// cache point; its parts may carry their own.
	CacheControl json.RawMessage `json:"cache_control"`
}

type openaiToolUse struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// bedrockRequestImages is bedrockRequestWith with image references.
func bedrockRequestImages(body map[string]json.RawMessage, model string, stream bool, cache *promptCacheAttempt, images imageOptions, adaptiveThinking bool) ([]byte, string, error) {
	for field, raw := range body {
		if !bedrockChatFields[field] && !satisfiedWithoutForwarding(field, raw) {
			return nil, "", fmt.Errorf("%s is not supported by Bedrock Converse", field)
		}
	}
	var messages []openaiMessage
	if err := json.Unmarshal(body["messages"], &messages); err != nil || len(messages) == 0 {
		return nil, "", errors.New("messages are required")
	}
	system := []map[string]any{}
	converse := []map[string]any{}
	// A cachePoint is a block of its own, right after the block it closes;
	// marks counts them in prompt order for the provider's rules.
	appendBlock := func(role string, block map[string]any) {
		// Converse requires alternating roles: consecutive turns merge.
		if n := len(converse); n > 0 && converse[n-1]["role"] == role {
			converse[n-1]["content"] = append(converse[n-1]["content"].([]map[string]any), block)
			return
		}
		converse = append(converse, map[string]any{"role": role, "content": []map[string]any{block}})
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
			if marks == nil {
				text, err := contentText(m.Content)
				if err != nil {
					return nil, "", err
				}
				if own != nil && text == "" {
					return nil, "", errEmptyCacheMark
				}
				system = append(system, map[string]any{"text": text})
				if own != nil {
					system = append(system, own.converse())
				}
				continue
			}
			// A marked part keeps its own block, as on Anthropic.
			blocks, err := contentBlocks(m.Content)
			if err != nil {
				return nil, "", err
			}
			for i, b := range blocks {
				text, ok := b["text"].(string)
				if !ok {
					return nil, "", errors.New("only text is supported here")
				}
				if (marks[i] != nil || own != nil && i == len(blocks)-1) && text == "" {
					return nil, "", errEmptyCacheMark
				}
				system = append(system, b)
				if marks[i] != nil {
					system = append(system, marks[i].converse())
				}
			}
			if own != nil && marks[len(marks)-1] == nil {
				system = append(system, own.converse())
			}
		case "user", "assistant":
			blocks, err := contentBlocksWith(m.Content, images)
			if err != nil {
				return nil, "", err
			}
			var last map[string]any
			lastMarked := false
			for i, b := range blocks {
				appendBlock(m.Role, b)
				last = b
				lastMarked = i < len(marks) && marks[i] != nil
				if lastMarked {
					if text, ok := b["text"].(string); ok && text == "" {
						return nil, "", errEmptyCacheMark
					}
					appendBlock(m.Role, marks[i].converse())
				}
			}
			for _, call := range m.ToolCalls {
				input := map[string]any{}
				if call.Function.Arguments != "" && json.Unmarshal([]byte(call.Function.Arguments), &input) != nil {
					return nil, "", errors.New("tool call arguments must be a JSON object")
				}
				last = map[string]any{"toolUse": map[string]any{"toolUseId": call.ID, "name": call.Function.Name, "input": input}}
				appendBlock("assistant", last)
				lastMarked = false
			}
			if own != nil && !lastMarked {
				if text, ok := last["text"].(string); last == nil || ok && text == "" {
					return nil, "", errEmptyCacheMark
				}
				appendBlock(converse[len(converse)-1]["role"].(string), own.converse())
			}
		case "tool":
			text, err := contentText(m.Content)
			if err != nil {
				return nil, "", err
			}
			appendBlock("user", map[string]any{"toolResult": map[string]any{"toolUseId": m.ToolCallID, "content": []map[string]string{{"text": text}}}})
			// A tool result is one block: a mark on any of its parts, or on
			// the message, ends at the end of the result.
			if mark := lastMark(own, marks); mark != nil {
				appendBlock("user", mark.converse())
			}
		default:
			return nil, "", fmt.Errorf("message role %q is not supported", m.Role)
		}
	}
	out := map[string]any{"messages": converse}
	if len(system) > 0 {
		out["system"] = system
	}
	inference := map[string]any{}
	for from, to := range map[string]string{"max_tokens": "maxTokens", "max_completion_tokens": "maxTokens", "temperature": "temperature", "top_p": "topP"} {
		if raw, ok := body[from]; ok && string(raw) != "null" {
			var n float64
			if json.Unmarshal(raw, &n) != nil {
				return nil, "", fmt.Errorf("%s must be a number", from)
			}
			if to == "maxTokens" {
				inference[to] = int(n)
			} else {
				inference[to] = n
			}
		}
	}
	if raw, ok := body["stop"]; ok && string(raw) != "null" {
		var one string
		var many []string
		switch {
		case json.Unmarshal(raw, &one) == nil:
			inference["stopSequences"] = []string{one}
		case json.Unmarshal(raw, &many) == nil:
			inference["stopSequences"] = many
		default:
			return nil, "", errors.New("stop must be a string or an array of strings")
		}
	}
	if raw, ok := body["reasoning_effort"]; ok && string(raw) != "null" {
		var effort string
		if json.Unmarshal(raw, &effort) != nil {
			return nil, "", errors.New("reasoning_effort must be a string")
		}
		fields, err := reasoningFields(effort, model, inference, adaptiveThinking)
		if err != nil {
			return nil, "", err
		}
		out["additionalModelRequestFields"] = fields
	}
	if len(inference) > 0 {
		out["inferenceConfig"] = inference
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
			return nil, "", errors.New("tools must be function tools")
		}
		specs := []map[string]any{}
		for _, t := range tools {
			if t.Type != "function" || t.Function.Name == "" {
				return nil, "", errors.New("only function tools are supported")
			}
			schema := t.Function.Parameters
			if len(schema) == 0 {
				schema = json.RawMessage(`{"type":"object"}`)
			}
			spec := map[string]any{"name": t.Function.Name, "inputSchema": map[string]any{"json": schema}}
			if t.Function.Description != "" {
				spec["description"] = t.Function.Description
			}
			specs = append(specs, map[string]any{"toolSpec": spec})
			mark, err := parseCacheControl(t.CacheControl)
			if err != nil {
				return nil, "", err
			}
			if mark != nil {
				specs = append(specs, mark.converse())
			}
		}
		choice := map[string]any{"auto": map[string]any{}}
		if rawChoice, ok := body["tool_choice"]; ok {
			var mode string
			var named struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			}
			switch {
			case json.Unmarshal(rawChoice, &mode) == nil && mode == "required":
				choice = map[string]any{"any": map[string]any{}}
			case json.Unmarshal(rawChoice, &mode) == nil && mode == "none":
				specs = nil
			case json.Unmarshal(rawChoice, &named) == nil && named.Function.Name != "":
				choice = map[string]any{"tool": map[string]any{"name": named.Function.Name}}
			}
		}
		if len(specs) > 0 {
			out["toolConfig"] = map[string]any{"tools": specs, "toolChoice": choice}
		}
	}
	if err := converseCachePoints(out, cache); err != nil {
		return nil, "", err
	}
	payload, err := json.Marshal(out)
	if err != nil {
		return nil, "", err
	}
	action := "converse"
	if stream {
		action = "converse-stream"
	}
	return payload, "/model/" + url.PathEscape(model) + "/" + action, nil
}

func contentText(raw json.RawMessage) (string, error) {
	blocks, err := contentBlocks(raw)
	if err != nil {
		return "", err
	}
	parts := []string{}
	for _, b := range blocks {
		text, ok := b["text"].(string)
		if !ok {
			return "", errors.New("only text is supported here")
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, "\n"), nil
}

// contentBlocks maps OpenAI content (string or parts) to Converse blocks.
// Images must be data URLs: Converse takes bytes, and the gateway does not
// fetch remote URLs on a caller's behalf.
func contentBlocks(raw json.RawMessage) ([]map[string]any, error) {
	return contentBlocksWith(raw, imageOptions{})
}

// contentBlocksWith is contentBlocks with the target's image references
// (image_inputs.go).
func contentBlocksWith(raw json.RawMessage, images imageOptions) ([]map[string]any, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		if text == "" {
			return nil, nil
		}
		return []map[string]any{{"text": text}}, nil
	}
	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL struct {
			URL string `json:"url"`
		} `json:"image_url"`
		File json.RawMessage `json:"file"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return nil, errors.New("content must be a string or an array of parts")
	}
	out := []map[string]any{}
	for _, p := range parts {
		switch {
		case p.Type == "file" && images.files.enabled && images.protocol == "gemini":
			// A file part on a Gemini target: the block carries
			// Gemini's own part, which only that encoder reads.
			part, err := geminiFilePart(p.File, images.files)
			if err != nil {
				return nil, err
			}
			out = append(out, map[string]any{"filePart": part})
			continue
		}
		switch p.Type {
		case "text":
			out = append(out, map[string]any{"text": p.Text})
		case "image_url":
			block, err := imageBlock(p.ImageURL.URL, images)
			if err != nil {
				return nil, err
			}
			out = append(out, block)
		default:
			return nil, fmt.Errorf("content part %q is not supported", p.Type)
		}
	}
	return out, nil
}

func dataURL(u string) (string, string, bool) {
	rest, ok := strings.CutPrefix(u, "data:image/")
	if !ok {
		return "", "", false
	}
	format, data, ok := strings.Cut(rest, ";base64,")
	if !ok || (format != "png" && format != "jpeg" && format != "gif" && format != "webp") {
		return "", "", false
	}
	if _, err := base64.StdEncoding.DecodeString(data); err != nil {
		return "", "", false
	}
	return format, data, true
}

func finishReason(stop string) string {
	switch stop {
	case "max_tokens":
		return "length"
	case "tool_use":
		return "tool_calls"
	case "content_filtered", "guardrail_intervened":
		return "content_filter"
	}
	return "stop"
}

// bedrockResponse rewrites a successful Converse or ConverseStream response
// as the Chat Completions response or SSE stream the client asked for.
// The meter, when the call is under a budget, receives the measurement the
// native answer proves (providerMeter); the client's bytes do not change.
func bedrockResponse(resp *http.Response, model string, stream, includeUsage bool, meter *providerMeter) (*http.Response, error) {
	if resp.StatusCode >= 300 {
		return resp, nil
	}
	if !stream {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		var c struct {
			Output struct {
				Message struct {
					Content []struct {
						Text      string `json:"text"`
						Reasoning *struct {
							Text struct {
								Text string `json:"text"`
							} `json:"reasoningText"`
						} `json:"reasoningContent"`
						ToolUse *struct {
							ToolUseID string          `json:"toolUseId"`
							Name      string          `json:"name"`
							Input     json.RawMessage `json:"input"`
						} `json:"toolUse"`
					} `json:"content"`
				} `json:"message"`
			} `json:"output"`
			StopReason string        `json:"stopReason"`
			Usage      converseUsage `json:"usage"`
		}
		if json.Unmarshal(raw, &c) != nil {
			return nil, errors.New("unexpected Converse response")
		}
		bedrockMeasure(meter, raw)
		text, reasoning := []string{}, []string{}
		calls := []map[string]any{}
		for _, block := range c.Output.Message.Content {
			if block.Reasoning != nil {
				reasoning = append(reasoning, block.Reasoning.Text.Text)
				continue
			}
			if block.ToolUse != nil {
				calls = append(calls, map[string]any{"id": block.ToolUse.ToolUseID, "type": "function", "function": map[string]string{"name": block.ToolUse.Name, "arguments": string(block.ToolUse.Input)}})
				continue
			}
			text = append(text, block.Text)
		}
		message := map[string]any{"role": "assistant", "content": strings.Join(text, "")}
		// Reasoning was dropped before: it now travels as reasoning_content,
		// the field DeepSeek-style clients read.
		if len(reasoning) > 0 {
			message["reasoning_content"] = strings.Join(reasoning, "")
		}
		if len(calls) > 0 {
			message["tool_calls"] = calls
		}
		out, _ := json.Marshal(map[string]any{"id": "chatcmpl-" + corekit.RandomHex(12), "object": "chat.completion", "created": time.Now().Unix(), "model": model,
			"choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": finishReason(c.StopReason)}},
			"usage":   c.Usage.chat()})
		resp.Body = io.NopCloser(bytes.NewReader(out))
		resp.ContentLength = int64(len(out))
		resp.Header.Set("Content-Type", "application/json")
		resp.Header.Del("Content-Length")
		return resp, nil
	}
	reserveTranslatorBuffer(resp, eventStreamFrameLimit)
	reader, writer := io.Pipe()
	upstream := resp.Body
	translateChatInBackground(upstream, writer, "bedrock", func() error { return translateEventStream(upstream, writer, model, includeUsage, meter) })
	resp.Body = reader
	resp.ContentLength = -1
	resp.Header.Del("Content-Length")
	resp.Header.Set("Content-Type", "text/event-stream")
	return resp, nil
}

// readEvent reads one AWS event stream message and verifies both CRCs.
func readEvent(r *bufio.Reader) (map[string]string, []byte, error) {
	prelude := make([]byte, 12)
	if _, err := io.ReadFull(r, prelude); err != nil {
		return nil, nil, err
	}
	total, headersLen := binary.BigEndian.Uint32(prelude[0:4]), binary.BigEndian.Uint32(prelude[4:8])
	if crc32.ChecksumIEEE(prelude[:8]) != binary.BigEndian.Uint32(prelude[8:12]) || total < 16+headersLen || total > eventStreamFrameLimit {
		return nil, nil, errors.New("corrupt event stream prelude")
	}
	rest := make([]byte, total-12)
	if _, err := io.ReadFull(r, rest); err != nil {
		return nil, nil, err
	}
	whole := append(append([]byte{}, prelude...), rest[:len(rest)-4]...)
	if crc32.ChecksumIEEE(whole) != binary.BigEndian.Uint32(rest[len(rest)-4:]) {
		return nil, nil, errors.New("corrupt event stream message")
	}
	headers := map[string]string{}
	h := rest[:headersLen]
	for len(h) > 0 {
		n := int(h[0])
		if len(h) < 1+n+3 {
			return nil, nil, errors.New("corrupt event stream headers")
		}
		name := string(h[1 : 1+n])
		kind := h[1+n]
		if kind != 7 {
			return nil, nil, errors.New("unsupported event stream header type")
		}
		vlen := int(binary.BigEndian.Uint16(h[2+n : 4+n]))
		if len(h) < 4+n+vlen {
			return nil, nil, errors.New("corrupt event stream headers")
		}
		headers[name] = string(h[4+n : 4+n+vlen])
		h = h[4+n+vlen:]
	}
	return headers, rest[headersLen : len(rest)-4], nil
}

func translateEventStream(src io.Reader, dst io.Writer, model string, includeUsage bool, meter *providerMeter) error {
	r := bufio.NewReader(src)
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
	tools := map[int]int{}
	stopped := false
	var measured bedrockStreamMeter
	for {
		headers, payload, err := readEvent(r)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if headers[":message-type"] == "exception" {
			// The payload is {"message": "..."}; the client reads the text.
			message := string(payload)
			var body struct {
				Message string `json:"message"`
			}
			if json.Unmarshal(payload, &body) == nil && body.Message != "" {
				message = body.Message
			}
			return providerError(errBedrockStream, headers[":exception-type"], message)
		}
		measured.event(headers[":event-type"], payload)
		var ev struct {
			ContentBlockIndex int `json:"contentBlockIndex"`
			Start             struct {
				ToolUse *struct {
					ToolUseID string `json:"toolUseId"`
					Name      string `json:"name"`
				} `json:"toolUse"`
			} `json:"start"`
			Delta struct {
				Text      *string `json:"text"`
				Reasoning *struct {
					Text *string `json:"text"`
				} `json:"reasoningContent"`
				ToolUse *struct {
					Input string `json:"input"`
				} `json:"toolUse"`
			} `json:"delta"`
			StopReason string         `json:"stopReason"`
			Usage      *converseUsage `json:"usage"`
		}
		_ = json.Unmarshal(payload, &ev)
		switch headers[":event-type"] {
		case "messageStart":
			err = send(map[string]any{"role": "assistant", "content": ""}, nil, nil)
		case "contentBlockStart":
			if ev.Start.ToolUse != nil {
				index := len(tools)
				tools[ev.ContentBlockIndex] = index
				err = send(map[string]any{"tool_calls": []any{map[string]any{"index": index, "id": ev.Start.ToolUse.ToolUseID, "type": "function", "function": map[string]string{"name": ev.Start.ToolUse.Name, "arguments": ""}}}}, nil, nil)
			}
		case "contentBlockDelta":
			switch {
			case ev.Delta.Text != nil:
				err = send(map[string]any{"content": *ev.Delta.Text}, nil, nil)
			case ev.Delta.Reasoning != nil && ev.Delta.Reasoning.Text != nil:
				err = send(map[string]any{"reasoning_content": *ev.Delta.Reasoning.Text}, nil, nil)
			case ev.Delta.ToolUse != nil:
				err = send(map[string]any{"tool_calls": []any{map[string]any{"index": tools[ev.ContentBlockIndex], "function": map[string]string{"arguments": ev.Delta.ToolUse.Input}}}}, nil, nil)
			}
		case "messageStop":
			stopped = true
			err = send(map[string]any{}, finishReason(ev.StopReason), nil)
		case "metadata":
			if includeUsage && ev.Usage != nil {
				err = send(nil, nil, ev.Usage.chat())
			}
		}
		if err != nil {
			return err
		}
	}
	// Only messageStop proves the end of the answer; a stream that just
	// stops was cut, and is cut for the client too, without [DONE].
	if !stopped {
		return errBedrockStream
	}
	measured.prove(meter)
	_, err := io.WriteString(dst, "data: [DONE]\n\n")
	return err
}

var errBedrockStream = errors.New("bedrock stream ended before messageStop")

// converseUsage is the Converse usage block. Prompt-cache reads and writes
// are counted apart from inputTokens there; Chat Completions counts them
// inside prompt_tokens, as the Anthropic encoder does, so cost is not
// understated and cached_tokens says how many came from the cache.
type converseUsage struct {
	Input      int `json:"inputTokens"`
	Output     int `json:"outputTokens"`
	CacheRead  int `json:"cacheReadInputTokens"`
	CacheWrite int `json:"cacheWriteInputTokens"`
}

func (u converseUsage) chat() map[string]any {
	prompt := u.Input + u.CacheRead + u.CacheWrite
	out := map[string]any{"prompt_tokens": prompt, "completion_tokens": u.Output, "total_tokens": prompt + u.Output}
	if u.CacheRead > 0 || u.CacheWrite > 0 {
		out["prompt_tokens_details"] = map[string]int{"cached_tokens": u.CacheRead, "cache_creation_tokens": u.CacheWrite}
	}
	return out
}

func includeUsageOf(body map[string]json.RawMessage) bool {
	raw, ok := body["stream_options"]
	if !ok {
		// Most requests carry none, and decoding nothing builds an error.
		return false
	}
	var opts struct {
		IncludeUsage bool `json:"include_usage"`
	}
	_ = json.Unmarshal(raw, &opts)
	return opts.IncludeUsage
}
