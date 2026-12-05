package gateway

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/corekit"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Chat Completions on the native Gemini API (generateContent). Google's
// OpenAI-compatible endpoint answers too, but measured ~120 ms slower at the
// p50 and ~400 ms at the p90 with 8 concurrent streams than the native one
// (https://m7gtw.com/docs/performance/method/), so a gemini
// provider serving chat is translated instead of proxied.

var geminiChatFields = map[string]bool{"model": true, "messages": true, "stream": true, "stream_options": true, "max_tokens": true, "max_completion_tokens": true,
	"temperature": true, "top_p": true, "stop": true, "tools": true, "tool_choice": true, "user": true, "seed": true, "presence_penalty": true,
	"frequency_penalty": true, "response_format": true, "reasoning_effort": true, "parallel_tool_calls": true}

// Gemini 3 rejects a replayed function call without the thought signature
// it was issued with. The signature rides inside the tool call ID, which
// every client echoes back; this is the documented placeholder when a
// call did not come from Gemini (another model, an edited history).
const geminiSkipSignature = "skip_thought_signature_validator"

const geminiSigSep = "~sig~"

func geminiToolCallID(sig string) string {
	id := "call_" + corekit.RandomHex(12)
	if sig != "" {
		id += geminiSigSep + base64.RawURLEncoding.EncodeToString([]byte(sig))
	}
	return id
}

func geminiSignatureOf(id string) string {
	_, encoded, ok := strings.Cut(id, geminiSigSep)
	if !ok {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return ""
	}
	return string(raw)
}

// withoutGeminiSignatures returns a copy of a Chat Completions body whose
// tool call IDs no longer carry a Gemini thought signature, and whether any
// did. Only Gemini reads the signature; other providers limit the ID's length
// and characters (OpenAI 40-64 characters, Anthropic [a-zA-Z0-9_-]) and refuse
// it. The part before the separator is unique on its own, so the calls and
// their answers still pair up. The client's body is never modified.
func withoutGeminiSignatures(body map[string]json.RawMessage) (map[string]json.RawMessage, bool) {
	raw := body["messages"]
	if !bytes.Contains(raw, []byte(geminiSigSep)) {
		return body, false
	}
	var messages []map[string]json.RawMessage
	if json.Unmarshal(raw, &messages) != nil {
		return body, false
	}
	bare := func(raw json.RawMessage) (json.RawMessage, bool) {
		var id string
		if json.Unmarshal(raw, &id) != nil {
			return raw, false
		}
		head, _, found := strings.Cut(id, geminiSigSep)
		if !found {
			return raw, false
		}
		encoded, _ := json.Marshal(head)
		return encoded, true
	}
	changed := false
	for _, m := range messages {
		if id, ok := m["tool_call_id"]; ok {
			if v, did := bare(id); did {
				m["tool_call_id"], changed = v, true
			}
		}
		var calls []map[string]json.RawMessage
		if m["tool_calls"] == nil || json.Unmarshal(m["tool_calls"], &calls) != nil {
			continue
		}
		callsChanged := false
		for _, c := range calls {
			if v, did := bare(c["id"]); did {
				c["id"], callsChanged = v, true
			}
		}
		if callsChanged {
			m["tool_calls"], _ = json.Marshal(calls)
			changed = true
		}
	}
	if !changed {
		return body, false
	}
	out := make(map[string]json.RawMessage, len(body))
	for k, v := range body {
		out[k] = v
	}
	out["messages"], _ = json.Marshal(messages)
	return out, true
}

// withoutGeminiSignaturesNative does the same for a Messages or Responses body
// sent natively (every target speaks that dialect, so none is Gemini): the
// tool_use/tool_result IDs and the function_call call_id the gateway issued
// while translating an earlier Gemini answer. Only IDs it issued (call_ plus
// the separator) change, so any other ID and all text stay as sent.
func withoutGeminiSignaturesNative(capability string, body map[string]json.RawMessage) map[string]json.RawMessage {
	member := map[string]string{"messages": "messages", "responses": "input"}[capability]
	raw := body[member]
	if member == "" || !bytes.Contains(raw, []byte(geminiSigSep)) {
		return body
	}
	// UseNumber keeps every number exactly as sent (a 64-bit ID in a tool
	// argument would otherwise round through float64).
	var tree any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&tree) != nil {
		return body
	}
	changed := false
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, item := range v {
				walk(item)
			}
		case map[string]any:
			for key, field := range v {
				if id, ok := field.(string); ok && (key == "id" || key == "tool_use_id" || key == "call_id") && strings.HasPrefix(id, "call_") {
					if head, _, found := strings.Cut(id, geminiSigSep); found {
						v[key], changed = head, true
					}
					continue
				}
				if key == "content" || key == "input" || key == "output" {
					walk(field)
				}
			}
		}
	}
	walk(tree)
	if !changed {
		return body
	}
	encoded, err := json.Marshal(tree)
	if err != nil {
		return body
	}
	out := make(map[string]json.RawMessage, len(body))
	for k, v := range body {
		out[k] = v
	}
	out[member] = encoded
	return out
}

// geminiToolContent splits a tool message into its text and, with
// gemini_file_inputs, the file parts the tool returned. Anything else in a
// tool result is refused, as before.
func geminiToolContent(raw json.RawMessage, images imageOptions) (string, []map[string]any, error) {
	if !images.files.enabled {
		text, err := contentText(raw)
		return text, nil, err
	}
	blocks, err := contentBlocksWith(raw, imageOptions{protocol: images.protocol, files: images.files})
	if err != nil {
		return "", nil, err
	}
	var texts []string
	var files []map[string]any
	for _, b := range blocks {
		if text, ok := b["text"].(string); ok {
			texts = append(texts, text)
			continue
		}
		part, ok := b["filePart"].(map[string]any)
		if !ok {
			return "", nil, errors.New("only text and file parts are supported in a tool result")
		}
		files = append(files, part)
	}
	return strings.Join(texts, "\n"), files, nil
}

// geminiChatRequestImages is geminiChatRequest with image references:
// gs:// and Files API URIs become fileData Google fetches itself.
func geminiChatRequestImages(body map[string]json.RawMessage, model string, stream bool, images imageOptions) ([]byte, string, error) {
	for field, raw := range body {
		if !geminiChatFields[field] && !satisfiedWithoutForwarding(field, raw) {
			return nil, "", fmt.Errorf("%s is not supported by the Gemini API", field)
		}
	}
	var messages []openaiMessage
	if err := json.Unmarshal(body["messages"], &messages); err != nil || len(messages) == 0 {
		return nil, "", errors.New("messages are required")
	}
	var system []map[string]any
	var contents []map[string]any
	names := map[string]string{} // tool_call_id -> function name, for functionResponse
	appendPart := func(role string, part map[string]any) {
		if n := len(contents); n > 0 && contents[n-1]["role"] == role {
			contents[n-1]["parts"] = append(contents[n-1]["parts"].([]map[string]any), part)
			return
		}
		contents = append(contents, map[string]any{"role": role, "parts": []map[string]any{part}})
	}
	for _, m := range messages {
		switch m.Role {
		case "system", "developer":
			text, err := contentText(m.Content)
			if err != nil {
				return nil, "", err
			}
			system = append(system, map[string]any{"text": text})
		case "user":
			blocks, err := contentBlocksWith(m.Content, images)
			if err != nil {
				return nil, "", err
			}
			for _, b := range blocks {
				if text, ok := b["text"].(string); ok {
					appendPart("user", map[string]any{"text": text})
					continue
				}
				// contentBlocks yields Converse image blocks; reuse their bytes.
				if img, ok := b["image"].(map[string]any); ok {
					src := img["source"].(map[string]string)
					appendPart("user", map[string]any{"inlineData": map[string]any{"mimeType": "image/" + img["format"].(string), "data": src["bytes"]}})
					continue
				}
				if ref, ok := b["imageRef"].(map[string]string); ok && ref["fileUri"] != "" {
					data := map[string]any{"fileUri": ref["fileUri"]}
					if ref["mimeType"] != "" {
						data["mimeType"] = ref["mimeType"]
					}
					appendPart("user", map[string]any{"fileData": data})
					continue
				}
				if part, ok := b["filePart"].(map[string]any); ok {
					appendPart("user", part)
					continue
				}
				// contentBlocks returns only text, images and file parts.
				return nil, "", errors.New("content part is not supported by the Gemini API")
			}
		case "assistant":
			if len(m.Content) > 0 && string(m.Content) != "null" {
				text, err := contentText(m.Content)
				if err != nil {
					return nil, "", err
				}
				if text != "" {
					appendPart("model", map[string]any{"text": text})
				}
			}
			for _, call := range m.ToolCalls {
				args := json.RawMessage(call.Function.Arguments)
				if len(args) == 0 {
					args = json.RawMessage(`{}`)
				}
				if !json.Valid(args) {
					return nil, "", errors.New("tool call arguments must be JSON")
				}
				names[call.ID] = call.Function.Name
				sig := geminiSignatureOf(call.ID)
				if sig == "" {
					sig = geminiSkipSignature
				}
				appendPart("model", map[string]any{"functionCall": map[string]any{"name": call.Function.Name, "args": args}, "thoughtSignature": sig})
			}
		case "tool":
			name := names[m.ToolCallID]
			if name == "" {
				return nil, "", errors.New("tool message does not answer a tool call in this conversation")
			}
			text, files, err := geminiToolContent(m.Content, images)
			if err != nil {
				return nil, "", err
			}
			var response any = map[string]any{"content": text}
			var structured map[string]any
			if json.Unmarshal([]byte(text), &structured) == nil {
				response = structured
			}
			answer := map[string]any{"name": name, "response": response}
			if len(files) > 0 {
				// A tool that returns a file: Gemini reads it from the
				// function response's own parts, slice included.
				answer["parts"] = files
			}
			appendPart("user", map[string]any{"functionResponse": answer})
		default:
			return nil, "", fmt.Errorf("role %q is not supported", m.Role)
		}
	}
	out := map[string]any{"contents": contents}
	if len(system) > 0 {
		out["systemInstruction"] = map[string]any{"parts": system}
	}
	gen := map[string]any{}
	for from, to := range map[string]string{"max_tokens": "maxOutputTokens", "max_completion_tokens": "maxOutputTokens", "temperature": "temperature", "top_p": "topP", "seed": "seed", "presence_penalty": "presencePenalty", "frequency_penalty": "frequencyPenalty"} {
		if raw, ok := body[from]; ok && string(raw) != "null" {
			var n float64
			if json.Unmarshal(raw, &n) != nil {
				return nil, "", fmt.Errorf("%s must be a number", from)
			}
			if to == "maxOutputTokens" || to == "seed" {
				gen[to] = int(n)
			} else {
				gen[to] = n
			}
		}
	}
	if raw, ok := body["stop"]; ok && string(raw) != "null" {
		var one string
		var many []string
		switch {
		case json.Unmarshal(raw, &one) == nil:
			gen["stopSequences"] = []string{one}
		case json.Unmarshal(raw, &many) == nil:
			gen["stopSequences"] = many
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
			return nil, "", errors.New("invalid response_format")
		}
		switch rf.Type {
		case "text":
		case "json_object":
			gen["responseMimeType"] = "application/json"
		case "json_schema":
			if len(rf.JSONSchema.Schema) == 0 {
				return nil, "", errors.New("json_schema.schema is required")
			}
			gen["responseMimeType"] = "application/json"
			gen["responseJsonSchema"] = rf.JSONSchema.Schema
		default:
			return nil, "", fmt.Errorf("response_format %q is not supported", rf.Type)
		}
	}
	if raw, ok := body["reasoning_effort"]; ok && string(raw) != "null" {
		var effort string
		if json.Unmarshal(raw, &effort) != nil {
			return nil, "", errors.New("reasoning_effort must be a string")
		}
		thinking, err := geminiThinking(effort, model)
		if err != nil {
			return nil, "", err
		}
		gen["thinkingConfig"] = thinking
	}
	if len(gen) > 0 {
		out["generationConfig"] = gen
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
		var decls []map[string]any
		for _, t := range tools {
			if t.Type != "function" || t.Function.Name == "" {
				return nil, "", errors.New("only function tools are supported by the Gemini API")
			}
			decl := map[string]any{"name": t.Function.Name}
			if t.Function.Description != "" {
				decl["description"] = t.Function.Description
			}
			if len(t.Function.Parameters) > 0 && string(t.Function.Parameters) != "null" {
				decl["parametersJsonSchema"] = t.Function.Parameters
			}
			decls = append(decls, decl)
		}
		mode := map[string]any{"mode": "AUTO"}
		if rawChoice, ok := body["tool_choice"]; ok {
			var choice string
			var named struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			}
			switch {
			case json.Unmarshal(rawChoice, &choice) == nil && choice == "required":
				mode = map[string]any{"mode": "ANY"}
			case json.Unmarshal(rawChoice, &choice) == nil && choice == "none":
				mode = map[string]any{"mode": "NONE"}
			case json.Unmarshal(rawChoice, &named) == nil && named.Function.Name != "":
				mode = map[string]any{"mode": "ANY", "allowedFunctionNames": []string{named.Function.Name}}
			}
		}
		if len(decls) > 0 {
			out["tools"] = []any{map[string]any{"functionDeclarations": decls}}
			out["toolConfig"] = map[string]any{"functionCallingConfig": mode}
		}
	}
	payload, err := json.Marshal(out)
	if err != nil {
		return nil, "", err
	}
	path := "/models/" + url.PathEscape(model) + ":generateContent"
	if stream {
		path = "/models/" + url.PathEscape(model) + ":streamGenerateContent?alt=sse"
	}
	return payload, path, nil
}

// geminiThinking follows the model generation: Gemini 3 takes a level,
// 2.5 a token budget (the same budgets as for Claude on Bedrock).
// Thought summaries are requested so reasoning_content is not empty.
func geminiThinking(effort, model string) (map[string]any, error) {
	if effort != "low" && effort != "medium" && effort != "high" {
		return nil, errors.New("reasoning_effort must be low, medium or high")
	}
	if strings.HasPrefix(model, "gemini-2.") {
		return map[string]any{"thinkingBudget": claudeThinkingBudget[effort], "includeThoughts": true}, nil
	}
	return map[string]any{"thinkingLevel": effort, "includeThoughts": true}, nil
}

type geminiCandidate struct {
	Content struct {
		Parts []struct {
			Text         string `json:"text"`
			Thought      bool   `json:"thought"`
			Signature    string `json:"thoughtSignature"`
			FunctionCall *struct {
				Name string          `json:"name"`
				Args json.RawMessage `json:"args"`
			} `json:"functionCall"`
		} `json:"parts"`
	} `json:"content"`
	FinishReason string `json:"finishReason"`
}

type geminiChunk struct {
	Candidates []geminiCandidate `json:"candidates"`
	Usage      *struct {
		Prompt   int `json:"promptTokenCount"`
		Output   int `json:"candidatesTokenCount"`
		Thoughts int `json:"thoughtsTokenCount"`
		Cached   int `json:"cachedContentTokenCount"`
		Total    int `json:"totalTokenCount"`
	} `json:"usageMetadata"`
	PromptFeedback *struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
	// Error is the error object the API sends in place of a chunk when a
	// stream fails after its first byte.
	Error json.RawMessage `json:"error"`
}

// errGeminiStream is a Gemini stream that failed or stopped without a
// finish reason. The translated stream is cut without a finish chunk or
// [DONE], so neither the client nor the chat cache mistakes a partial answer
// for a complete one.
var errGeminiStream = errors.New("gemini stream error")

// compactArgs turns Gemini's pretty-printed args object into the compact
// JSON string OpenAI clients expect in function.arguments.
func compactArgs(raw json.RawMessage) string {
	var b bytes.Buffer
	if len(raw) == 0 || json.Compact(&b, raw) != nil {
		return "{}"
	}
	return b.String()
}

func geminiFinish(reason string, toolCalls bool) string {
	switch {
	case toolCalls:
		return "tool_calls"
	case reason == "MAX_TOKENS":
		return "length"
	case reason == "SAFETY" || reason == "RECITATION" || reason == "BLOCKLIST" || reason == "PROHIBITED_CONTENT" || reason == "SPII":
		return "content_filter"
	}
	return "stop"
}

// usage counts thinking tokens as completion tokens, as OpenAI does for
// reasoning models, so cost is not understated.
func (c geminiChunk) usage() map[string]any {
	if c.Usage == nil {
		return nil
	}
	completion := c.Usage.Output + c.Usage.Thoughts
	u := map[string]any{"prompt_tokens": c.Usage.Prompt, "completion_tokens": completion, "total_tokens": c.Usage.Prompt + completion}
	if c.Usage.Thoughts > 0 {
		u["completion_tokens_details"] = map[string]int{"reasoning_tokens": c.Usage.Thoughts}
	}
	// promptTokenCount already includes the cached part.
	if c.Usage.Cached > 0 {
		u["prompt_tokens_details"] = map[string]int{"cached_tokens": c.Usage.Cached}
	}
	return u
}

func geminiChatResponse(resp *http.Response, model string, stream, includeUsage bool, meter *providerMeter) (*http.Response, error) {
	if resp.StatusCode >= 300 {
		return resp, nil
	}
	if !stream {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		var c geminiChunk
		if json.Unmarshal(raw, &c) != nil || len(c.Error) > 0 {
			return nil, errors.New("unexpected Gemini response")
		}
		measured := geminiMeter{images: meter.withImages(), media: meter.withMedia()}
		measured.chunk(raw)
		measured.prove(meter)
		message := map[string]any{"role": "assistant", "content": ""}
		finish := "stop"
		if c.PromptFeedback != nil && c.PromptFeedback.BlockReason != "" {
			finish = "content_filter"
		}
		if len(c.Candidates) > 0 {
			var text, thoughts strings.Builder
			var calls []map[string]any
			for _, p := range c.Candidates[0].Content.Parts {
				switch {
				case p.FunctionCall != nil:
					calls = append(calls, map[string]any{"id": geminiToolCallID(p.Signature), "type": "function", "function": map[string]string{"name": p.FunctionCall.Name, "arguments": compactArgs(p.FunctionCall.Args)}})
				case p.Thought:
					thoughts.WriteString(p.Text)
				default:
					text.WriteString(p.Text)
				}
			}
			message["content"] = text.String()
			if thoughts.Len() > 0 {
				message["reasoning_content"] = thoughts.String()
			}
			if len(calls) > 0 {
				message["tool_calls"] = calls
			}
			finish = geminiFinish(c.Candidates[0].FinishReason, len(calls) > 0)
		}
		body := map[string]any{"id": "chatcmpl-" + corekit.RandomHex(12), "object": "chat.completion", "created": time.Now().Unix(), "model": model,
			"choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": finish}}}
		if u := c.usage(); u != nil {
			body["usage"] = u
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
	translateChatInBackground(upstream, writer, "gemini", func() error { return translateGeminiStream(upstream, writer, model, includeUsage, meter) })
	resp.Body = reader
	resp.ContentLength = -1
	resp.Header.Del("Content-Length")
	resp.Header.Set("Content-Type", "text/event-stream")
	return resp, nil
}

// translateGeminiStream turns the alt=sse stream (one GenerateContentResponse
// per event) into Chat Completions chunks.
func translateGeminiStream(src io.Reader, dst io.Writer, model string, includeUsage bool, meter *providerMeter) error {
	id := "chatcmpl-" + corekit.RandomHex(12)
	out := newChatChunkWriter(dst, model, time.Now().Unix())
	if err := out.role(id); err != nil {
		return err
	}
	scanner := bufio.NewScanner(src)
	scanner.Buffer(make([]byte, 64<<10), translatorLineLimit)
	var last geminiChunk
	measured := geminiMeter{images: meter.withImages(), media: meter.withMedia()}
	tools, finish := 0, ""
	for scanner.Scan() {
		line := scanner.Bytes()
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		data := bytes.TrimSpace(line[5:])
		// An error event, or an event that cannot be read, means the answer
		// is not the provider's complete answer.
		var c geminiChunk
		if json.Unmarshal(data, &c) != nil {
			return errGeminiStream
		}
		measured.chunk(data)
		if len(c.Error) > 0 {
			var e struct {
				Message string `json:"message"`
				Status  string `json:"status"`
			}
			_ = json.Unmarshal(c.Error, &e)
			return providerError(errGeminiStream, e.Status, e.Message)
		}
		if c.Usage != nil {
			last.Usage = c.Usage
		}
		if c.PromptFeedback != nil && c.PromptFeedback.BlockReason != "" {
			finish = "content_filter"
		}
		for _, cand := range c.Candidates {
			for _, p := range cand.Content.Parts {
				var err error
				switch {
				case p.FunctionCall != nil:
					err = out.toolStart(id, tools, geminiToolCallID(p.Signature), p.FunctionCall.Name, compactArgs(p.FunctionCall.Args))
					tools++
				case p.Thought && p.Text != "":
					err = out.text(id, "reasoning_content", p.Text)
				case p.Text != "":
					err = out.text(id, "content", p.Text)
				}
				if err != nil {
					return err
				}
			}
			if cand.FinishReason != "" {
				finish = geminiFinish(cand.FinishReason, tools > 0)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	// Only a finish reason or a prompt block proves the end of the answer;
	// a stream that just stops was cut.
	if finish == "" {
		return errGeminiStream
	}
	measured.prove(meter)
	if err := out.finish(id, finish); err != nil {
		return err
	}
	if includeUsage {
		if u := last.usage(); u != nil {
			if err := out.usage(id, u); err != nil {
				return err
			}
		}
	}
	_, err := io.WriteString(dst, "data: [DONE]\n\n")
	return err
}
