package gateway

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/corekit"
	"strconv"
	"strings"
)

// The Gemini GenerateContent ingress over the canonical chat format (ADR
// 0172). The REST API accepts lowerCamelCase and snake_case field names
// alike, so every level the decoder reads is normalized first; user data
// (function arguments, responses, schema property names) is never touched.

// geminiKeys returns one JSON object level with snake_case keys turned into
// lowerCamelCase. A key given both ways is invalid.
func geminiKeys(raw json.RawMessage) (map[string]json.RawMessage, error) {
	var in map[string]json.RawMessage
	if err := json.Unmarshal(raw, &in); err != nil || in == nil {
		return nil, badIngress("expected a JSON object")
	}
	out := make(map[string]json.RawMessage, len(in))
	for key, value := range in {
		camel := key
		if strings.Contains(key, "_") {
			parts := strings.Split(key, "_")
			for i := 1; i < len(parts); i++ {
				if parts[i] != "" {
					parts[i] = strings.ToUpper(parts[i][:1]) + parts[i][1:]
				}
			}
			camel = strings.Join(parts, "")
		}
		if _, dup := out[camel]; dup {
			return nil, badIngress("field %s is given twice", camel)
		}
		out[camel] = value
	}
	return out, nil
}

var geminiHints = map[string]bool{"safetySettings": true, "labels": true}

var geminiFields = map[string]bool{"contents": true, "systemInstruction": true, "generationConfig": true, "tools": true, "toolConfig": true, "model": true}

var geminiGenerationFields = map[string]bool{"temperature": true, "topP": true, "maxOutputTokens": true, "stopSequences": true, "candidateCount": true, "seed": true,
	"presencePenalty": true, "frequencyPenalty": true, "responseMimeType": true, "responseSchema": true, "responseJsonSchema": true, "thinkingConfig": true, "responseModalities": true}

// geminiSchema turns a Gemini OpenAPI-subset schema into JSON Schema: type
// names are upper case there ("OBJECT"), nullable is a flag, and
// propertyOrdering is not JSON Schema.
func geminiSchema(raw json.RawMessage) (json.RawMessage, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, badIngress("schema must be JSON")
	}
	var walk func(any) any
	walk = func(node any) any {
		obj, ok := node.(map[string]any)
		if !ok {
			return node
		}
		out := map[string]any{}
		for key, value := range obj {
			switch key {
			case "type":
				if s, ok := value.(string); ok {
					value = strings.ToLower(s)
				}
				out[key] = value
			case "properties", "$defs", "definitions":
				if props, ok := value.(map[string]any); ok {
					converted := map[string]any{}
					for name, schema := range props {
						converted[name] = walk(schema)
					}
					value = converted
				}
				out[key] = value
			case "items", "additionalProperties", "not":
				out[key] = walk(value)
			case "anyOf", "oneOf", "allOf", "prefixItems":
				if list, ok := value.([]any); ok {
					converted := make([]any, len(list))
					for i, schema := range list {
						converted[i] = walk(schema)
					}
					value = converted
				}
				out[key] = value
			case "propertyOrdering", "nullable":
			default:
				out[key] = value
			}
		}
		if nullable, _ := obj["nullable"].(bool); nullable {
			if t, ok := out["type"].(string); ok {
				out["type"] = []any{t, "null"}
			}
		}
		return out
	}
	return json.Marshal(walk(v))
}

type geminiPendingCall struct {
	id, name string
	answered bool
}

// decodeGeminiRequest returns the canonical request and whether the client
// asked to see thoughts (thinkingConfig.includeThoughts).
func decodeGeminiRequest(raw map[string]json.RawMessage, notes lossNotes) (map[string]json.RawMessage, bool, error) {
	whole, _ := json.Marshal(raw)
	body, err := geminiKeys(whole)
	if err != nil {
		return nil, false, err
	}
	for field, value := range body {
		if geminiHints[field] {
			if responseFieldPresent(value) {
				notes.add(field)
			}
			continue
		}
		if !geminiFields[field] {
			return nil, false, noEquivalent("%s has no equivalent in the canonical chat format", field)
		}
	}
	out := map[string]json.RawMessage{}
	messages := []map[string]any{}
	if value, ok := body["systemInstruction"]; ok && string(value) != "null" {
		system, err := geminiKeys(value)
		if err != nil {
			return nil, false, badIngress("systemInstruction must be a content object")
		}
		var parts []json.RawMessage
		if json.Unmarshal(system["parts"], &parts) != nil {
			return nil, false, badIngress("systemInstruction needs parts")
		}
		content := []any{}
		for _, rawPart := range parts {
			part, err := geminiKeys(rawPart)
			if err != nil {
				return nil, false, err
			}
			var text string
			if json.Unmarshal(part["text"], &text) != nil {
				return nil, false, noEquivalent("systemInstruction parts other than text have no equivalent in the canonical chat format")
			}
			if text != "" {
				content = append(content, map[string]any{"type": "text", "text": text})
			}
		}
		if len(content) > 0 {
			messages = append(messages, map[string]any{"role": "system", "content": content})
		}
	}
	var contents []json.RawMessage
	if json.Unmarshal(body["contents"], &contents) != nil || len(contents) == 0 {
		return nil, false, badIngress("contents must be a non-empty array")
	}
	var pending []*geminiPendingCall
	for turnIndex, rawTurn := range contents {
		turn, err := geminiKeys(rawTurn)
		if err != nil {
			return nil, false, err
		}
		var role string
		_ = json.Unmarshal(turn["role"], &role)
		var parts []json.RawMessage
		if json.Unmarshal(turn["parts"], &parts) != nil {
			return nil, false, badIngress("contents need parts")
		}
		userParts := []any{}
		var assistantText strings.Builder
		calls := []any{}
		for partIndex, rawPart := range parts {
			part, err := geminiKeys(rawPart)
			if err != nil {
				return nil, false, err
			}
			if responseFieldPresent(part["thoughtSignature"]) {
				notes.add("thoughtSignature")
			}
			var thought bool
			_ = json.Unmarshal(part["thought"], &thought)
			switch {
			case part["text"] != nil:
				var text string
				if json.Unmarshal(part["text"], &text) != nil {
					return nil, false, badIngress("text must be a string")
				}
				if thought {
					notes.add("thought_parts")
					continue
				}
				if role == "model" {
					assistantText.WriteString(text)
				} else if text != "" {
					userParts = append(userParts, map[string]any{"type": "text", "text": text})
				}
			case part["inlineData"] != nil:
				data, err := geminiKeys(part["inlineData"])
				if err != nil {
					return nil, false, err
				}
				var mime, payload string
				_ = json.Unmarshal(data["mimeType"], &mime)
				_ = json.Unmarshal(data["data"], &payload)
				if !strings.HasPrefix(mime, "image/") || payload == "" {
					return nil, false, noEquivalent("inlineData %q has no equivalent in the canonical chat format; only images translate", mime)
				}
				if role == "model" {
					return nil, false, noEquivalent("model turns with inlineData have no equivalent in the canonical chat format")
				}
				userParts = append(userParts, map[string]any{"type": "image_url", "image_url": map[string]string{"url": "data:" + mime + ";base64," + payload}})
			case part["functionCall"] != nil:
				call, err := geminiKeys(part["functionCall"])
				if err != nil {
					return nil, false, err
				}
				var id, name string
				_ = json.Unmarshal(call["id"], &id)
				if json.Unmarshal(call["name"], &name) != nil || name == "" {
					return nil, false, badIngress("functionCall needs a name")
				}
				if id == "" {
					// Gemini matches calls and responses by name; the
					// canonical format needs an ID, stable within the request.
					id = "call_" + strconv.Itoa(turnIndex) + "_" + strconv.Itoa(partIndex)
				}
				args := call["args"]
				if len(args) == 0 || string(args) == "null" {
					args = json.RawMessage(`{}`)
				}
				pending = append(pending, &geminiPendingCall{id: id, name: name})
				calls = append(calls, map[string]any{"id": id, "type": "function", "function": map[string]string{"name": name, "arguments": compactArgs(args)}})
			case part["functionResponse"] != nil:
				response, err := geminiKeys(part["functionResponse"])
				if err != nil {
					return nil, false, err
				}
				var id, name string
				_ = json.Unmarshal(response["id"], &id)
				_ = json.Unmarshal(response["name"], &name)
				var match *geminiPendingCall
				for _, p := range pending {
					if !p.answered && ((id != "" && p.id == id) || (id == "" && p.name == name)) {
						match = p
						break
					}
				}
				if match == nil {
					return nil, false, badIngress("functionResponse %s answers no earlier functionCall", name)
				}
				match.answered = true
				content := response["response"]
				if len(content) == 0 {
					content = json.RawMessage(`{}`)
				}
				messages = append(messages, map[string]any{"role": "tool", "tool_call_id": match.id, "content": compactArgs(content)})
			default:
				for key := range part {
					if key != "thought" && key != "thoughtSignature" {
						return nil, false, noEquivalent("%s parts have no equivalent in the canonical chat format", key)
					}
				}
			}
		}
		switch role {
		case "model":
			if assistantText.Len() > 0 || len(calls) > 0 {
				m := map[string]any{"role": "assistant", "content": nil}
				if assistantText.Len() > 0 {
					m["content"] = assistantText.String()
				}
				if len(calls) > 0 {
					m["tool_calls"] = calls
				}
				messages = append(messages, m)
			}
		case "", "user", "function", "tool":
			if len(userParts) > 0 {
				messages = append(messages, map[string]any{"role": "user", "content": userParts})
			}
		default:
			return nil, false, badIngress("role %q is not a Gemini role", role)
		}
	}
	out["messages"] = rawJSON(messages)
	thoughts := false
	if value, ok := body["generationConfig"]; ok && string(value) != "null" {
		config, err := geminiKeys(value)
		if err != nil {
			return nil, false, badIngress("generationConfig must be an object")
		}
		for field := range config {
			if !geminiGenerationFields[field] {
				return nil, false, noEquivalent("generationConfig.%s has no equivalent in the canonical chat format", field)
			}
		}
		for from, to := range map[string]string{"temperature": "temperature", "topP": "top_p", "seed": "seed", "presencePenalty": "presence_penalty", "frequencyPenalty": "frequency_penalty"} {
			if v, ok := config[from]; ok && string(v) != "null" {
				out[to] = v
			}
		}
		if v, ok := config["maxOutputTokens"]; ok && string(v) != "null" {
			var n int
			if json.Unmarshal(v, &n) != nil || n < 1 {
				return nil, false, badIngress("maxOutputTokens must be a positive integer")
			}
			out["max_completion_tokens"] = rawJSON(n)
		}
		if v, ok := config["stopSequences"]; ok && string(v) != "null" {
			var stops []string
			if json.Unmarshal(v, &stops) != nil {
				return nil, false, badIngress("stopSequences must be an array of strings")
			}
			if len(stops) > 0 {
				out["stop"] = rawJSON(stops)
			}
		}
		if v, ok := config["candidateCount"]; ok && string(v) != "null" {
			var n int
			if json.Unmarshal(v, &n) != nil || n != 1 {
				return nil, false, noEquivalent("candidateCount other than 1 has no equivalent in the canonical chat format")
			}
		}
		if v, ok := config["responseModalities"]; ok && string(v) != "null" {
			var modalities []string
			if json.Unmarshal(v, &modalities) != nil {
				return nil, false, badIngress("responseModalities must be an array")
			}
			for _, m := range modalities {
				if !strings.EqualFold(m, "TEXT") {
					return nil, false, noEquivalent("responseModalities %s has no equivalent in the canonical chat format", m)
				}
			}
		}
		var mime string
		if v, ok := config["responseMimeType"]; ok && string(v) != "null" {
			_ = json.Unmarshal(v, &mime)
		}
		schema := config["responseJsonSchema"]
		if !responseFieldPresent(schema) && responseFieldPresent(config["responseSchema"]) {
			if schema, err = geminiSchema(config["responseSchema"]); err != nil {
				return nil, false, err
			}
		}
		switch mime {
		case "", "text/plain":
			if responseFieldPresent(schema) {
				return nil, false, badIngress("a response schema needs responseMimeType application/json")
			}
		case "application/json":
			if responseFieldPresent(schema) {
				out["response_format"] = rawJSON(map[string]any{"type": "json_schema", "json_schema": map[string]any{"name": "response", "schema": schema}})
			} else {
				out["response_format"] = rawJSON(map[string]string{"type": "json_object"})
			}
		default:
			return nil, false, noEquivalent("responseMimeType %s has no equivalent in the canonical chat format", mime)
		}
		if v, ok := config["thinkingConfig"]; ok && string(v) != "null" {
			thinking, err := geminiKeys(v)
			if err != nil {
				return nil, false, badIngress("thinkingConfig must be an object")
			}
			_ = json.Unmarshal(thinking["includeThoughts"], &thoughts)
			var level string
			if json.Unmarshal(thinking["thinkingLevel"], &level) == nil && level != "" {
				out["reasoning_effort"] = rawString(strings.ToLower(level))
			}
			if raw, ok := thinking["thinkingBudget"]; ok && string(raw) != "null" {
				var budget int
				if json.Unmarshal(raw, &budget) != nil {
					return nil, false, badIngress("thinkingBudget must be an integer")
				}
				// An effort, not a budget, crosses the canonical format;
				// zero (off) and -1 (dynamic) leave the provider default.
				switch {
				case budget > 8192:
					out["reasoning_effort"] = rawString("high")
				case budget > 1024:
					out["reasoning_effort"] = rawString("medium")
				case budget > 0:
					out["reasoning_effort"] = rawString("low")
				}
				notes.add("thinkingConfig.thinkingBudget")
			}
			for key := range thinking {
				if key != "includeThoughts" && key != "thinkingLevel" && key != "thinkingBudget" {
					return nil, false, noEquivalent("thinkingConfig.%s has no equivalent in the canonical chat format", key)
				}
			}
		}
	}
	if value, ok := body["tools"]; ok && string(value) != "null" {
		var tools []json.RawMessage
		if json.Unmarshal(value, &tools) != nil {
			return nil, false, badIngress("tools must be an array")
		}
		defs := []any{}
		for _, rawTool := range tools {
			tool, err := geminiKeys(rawTool)
			if err != nil {
				return nil, false, err
			}
			for key, declarations := range tool {
				if key != "functionDeclarations" {
					return nil, false, noEquivalent("tool %s is a provider tool with no equivalent in the canonical chat format", key)
				}
				var list []json.RawMessage
				if json.Unmarshal(declarations, &list) != nil {
					return nil, false, badIngress("functionDeclarations must be an array")
				}
				for _, rawDecl := range list {
					decl, err := geminiKeys(rawDecl)
					if err != nil {
						return nil, false, err
					}
					var name, description string
					if json.Unmarshal(decl["name"], &name) != nil || name == "" {
						return nil, false, badIngress("function declarations need a name")
					}
					_ = json.Unmarshal(decl["description"], &description)
					fn := map[string]any{"name": name}
					if description != "" {
						fn["description"] = description
					}
					if responseFieldPresent(decl["parametersJsonSchema"]) {
						fn["parameters"] = decl["parametersJsonSchema"]
					} else if responseFieldPresent(decl["parameters"]) {
						params, err := geminiSchema(decl["parameters"])
						if err != nil {
							return nil, false, err
						}
						fn["parameters"] = params
					}
					for key := range decl {
						if key != "name" && key != "description" && key != "parameters" && key != "parametersJsonSchema" {
							return nil, false, noEquivalent("functionDeclarations.%s has no equivalent in the canonical chat format", key)
						}
					}
					defs = append(defs, map[string]any{"type": "function", "function": fn})
				}
			}
		}
		if len(defs) > 0 {
			out["tools"] = rawJSON(defs)
		}
	}
	if value, ok := body["toolConfig"]; ok && string(value) != "null" {
		toolConfig, err := geminiKeys(value)
		if err != nil {
			return nil, false, badIngress("toolConfig must be an object")
		}
		for key := range toolConfig {
			if key != "functionCallingConfig" {
				return nil, false, noEquivalent("toolConfig.%s has no equivalent in the canonical chat format", key)
			}
		}
		if raw, ok := toolConfig["functionCallingConfig"]; ok && string(raw) != "null" {
			fc, err := geminiKeys(raw)
			if err != nil {
				return nil, false, badIngress("functionCallingConfig must be an object")
			}
			var mode string
			var allowed []string
			_ = json.Unmarshal(fc["mode"], &mode)
			_ = json.Unmarshal(fc["allowedFunctionNames"], &allowed)
			switch strings.ToUpper(mode) {
			case "", "MODE_UNSPECIFIED", "AUTO":
				if len(allowed) > 0 {
					return nil, false, noEquivalent("allowedFunctionNames needs mode ANY in the canonical chat format")
				}
				out["tool_choice"] = rawString("auto")
			case "NONE":
				out["tool_choice"] = rawString("none")
			case "ANY":
				switch len(allowed) {
				case 0:
					out["tool_choice"] = rawString("required")
				case 1:
					out["tool_choice"] = rawJSON(map[string]any{"type": "function", "function": map[string]string{"name": allowed[0]}})
				default:
					return nil, false, noEquivalent("more than one allowedFunctionNames has no equivalent in the canonical chat format")
				}
			default:
				return nil, false, noEquivalent("functionCallingConfig mode %s has no equivalent in the canonical chat format", mode)
			}
			if out["tools"] == nil {
				delete(out, "tool_choice")
			}
		}
	}
	return out, thoughts, nil
}

// refusalFinish turns a normal stop that carried a refusal into a content
// filter stop: OpenAI reports a refusal as finish_reason "stop" plus the
// refusal text, which Messages and GenerateContent express as a stop reason.
func refusalFinish(finish string, refused bool) string {
	if refused && (finish == "" || finish == "stop") {
		return "content_filter"
	}
	return finish
}

func geminiFinishReason(finish string) string {
	switch finish {
	case "length":
		return "MAX_TOKENS"
	case "content_filter":
		return "SAFETY"
	}
	return "STOP"
}

// geminiUsage reports thoughts apart from candidates, as Gemini does; the
// canonical completion_tokens includes them.
func geminiUsage(u *canonicalUsage) map[string]any {
	if u == nil {
		return nil
	}
	reasoning := u.CompletionTokensDetails.ReasoningTokens
	candidates := u.CompletionTokens - reasoning
	if candidates < 0 {
		candidates = 0
	}
	total := u.TotalTokens
	if total == 0 {
		total = u.PromptTokens + u.CompletionTokens
	}
	out := map[string]any{"promptTokenCount": u.PromptTokens, "candidatesTokenCount": candidates, "totalTokenCount": total}
	if reasoning > 0 {
		out["thoughtsTokenCount"] = reasoning
	}
	if u.PromptTokensDetails.CachedTokens > 0 {
		out["cachedContentTokenCount"] = u.PromptTokensDetails.CachedTokens
	}
	return out
}

func geminiStatus(status int) string {
	switch status {
	case 400, 413, 422:
		return "INVALID_ARGUMENT"
	case 401:
		return "UNAUTHENTICATED"
	case 403:
		return "PERMISSION_DENIED"
	case 404:
		return "NOT_FOUND"
	case 409:
		return "ABORTED"
	case 429:
		return "RESOURCE_EXHAUSTED"
	case 499:
		return "CANCELLED"
	case 501:
		return "UNIMPLEMENTED"
	case 503:
		return "UNAVAILABLE"
	case 504:
		return "DEADLINE_EXCEEDED"
	}
	if status >= 500 {
		return "INTERNAL"
	}
	return "FAILED_PRECONDITION"
}

type geminiCodec struct {
	model    string
	thoughts bool
}

func (c *geminiCodec) functionCall(call openaiToolUse) (map[string]any, error) {
	args, err := toolArguments(call.Function.Arguments)
	if err != nil {
		return nil, err
	}
	fc := map[string]any{"name": call.Function.Name, "args": args}
	if call.ID != "" {
		fc["id"] = call.ID
	}
	return map[string]any{"functionCall": fc}, nil
}

func (c *geminiCodec) response(raw []byte) ([]byte, error) {
	resp, err := parseCanonicalResponse(raw)
	if err != nil {
		return nil, err
	}
	choice := resp.Choices[0]
	parts := []any{}
	if reasoning := choice.Message.reasoning(); reasoning != "" && c.thoughts {
		parts = append(parts, map[string]any{"text": reasoning, "thought": true})
	}
	text, err := choice.Message.text()
	if err != nil {
		return nil, err
	}
	if text != "" {
		parts = append(parts, map[string]any{"text": text})
	}
	if choice.Message.Refusal != "" {
		parts = append(parts, map[string]any{"text": choice.Message.Refusal})
	}
	for _, call := range choice.Message.ToolCalls {
		part, err := c.functionCall(call)
		if err != nil {
			return nil, err
		}
		parts = append(parts, part)
	}
	out := map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"role": "model", "parts": parts}, "finishReason": geminiFinishReason(refusalFinish(choice.FinishReason, choice.Message.Refusal != "")), "index": 0}},
		"modelVersion": c.model, "responseId": corekit.RandomHex(12)}
	if usage := geminiUsage(resp.Usage); usage != nil {
		out["usageMetadata"] = usage
	}
	return json.Marshal(out)
}

func (c *geminiCodec) upstreamError(status int, message, _ string) []byte {
	b, _ := json.Marshal(map[string]any{"error": map[string]any{"code": status, "message": message, "status": geminiStatus(status)}})
	return b
}

func (c *geminiCodec) stream(emit sseEmitter) canonicalSink {
	return &geminiStream{codec: c, emit: emit, id: corekit.RandomHex(12), calls: map[int]*openaiToolUse{}}
}

// geminiStream writes GenerateContent SSE: one data event per chunk with the
// new parts. Gemini sends a function call whole, so arguments are gathered
// until the call is complete (the next call starts, or the answer ends).
type geminiStream struct {
	codec  *geminiCodec
	emit   sseEmitter
	id     string
	calls  map[int]*openaiToolUse
	order  []int
	finish string
	usage  *canonicalUsage
	// refused is set by a refusal delta: the answer ends as SAFETY.
	refused bool
}

func (g *geminiStream) send(parts []any, finish string, usage map[string]any) error {
	candidate := map[string]any{"content": map[string]any{"role": "model", "parts": parts}, "index": 0}
	if finish != "" {
		candidate["finishReason"] = finish
	}
	event := map[string]any{"candidates": []any{candidate}, "modelVersion": g.codec.model, "responseId": g.id}
	if usage != nil {
		event["usageMetadata"] = usage
	}
	return g.emit("", event)
}

// flushCalls returns the gathered calls as parts, in order, and forgets them.
func (g *geminiStream) flushCalls() ([]any, error) {
	parts := []any{}
	for _, index := range g.order {
		part, err := g.codec.functionCall(*g.calls[index])
		if err != nil {
			return nil, err
		}
		parts = append(parts, part)
		delete(g.calls, index)
	}
	g.order = nil
	return parts, nil
}

func (g *geminiStream) chunk(c *canonicalChunk) error {
	if c.Usage != nil {
		g.usage = c.Usage
	}
	for _, choice := range c.Choices {
		if choice.Index != 0 {
			continue
		}
		d := choice.Delta
		parts := []any{}
		reasoning := d.ReasoningContent
		if reasoning == "" {
			reasoning = d.Reasoning
		}
		if reasoning != "" && g.codec.thoughts {
			parts = append(parts, map[string]any{"text": reasoning, "thought": true})
		}
		if d.Content != nil && *d.Content != "" {
			parts = append(parts, map[string]any{"text": *d.Content})
		}
		if d.Refusal != nil && *d.Refusal != "" {
			g.refused = true
			parts = append(parts, map[string]any{"text": *d.Refusal})
		}
		for _, tc := range d.ToolCalls {
			call, ok := g.calls[tc.Index]
			if !ok {
				call = &openaiToolUse{ID: tc.ID, Type: "function"}
				call.Function.Name = tc.Function.Name
				g.calls[tc.Index] = call
				g.order = append(g.order, tc.Index)
			}
			if call.ID == "" {
				call.ID = tc.ID
			}
			if call.Function.Name == "" {
				call.Function.Name = tc.Function.Name
			}
			call.Function.Arguments += tc.Function.Arguments
			if len(call.Function.Arguments) > translationLineLimit {
				return errOversizedToolCall
			}
		}
		if choice.FinishReason != nil && *choice.FinishReason != "" {
			g.finish = *choice.FinishReason
		}
		if len(parts) > 0 {
			if err := g.send(parts, "", nil); err != nil {
				return err
			}
		}
	}
	return nil
}

var errOversizedToolCall = &ingressError{status: 502, msg: "the provider streamed a tool call larger than 8 MiB"}

func (g *geminiStream) done() error {
	parts, err := g.flushCalls()
	if err != nil {
		return g.fail(err.Error(), "")
	}
	return g.send(parts, geminiFinishReason(refusalFinish(g.finish, g.refused)), geminiUsage(g.usage))
}

func (g *geminiStream) fail(message, kind string) error {
	_, status, code := errorKinds(kind)
	return g.emit("", map[string]any{"error": map[string]any{"code": code, "message": message, "status": status}})
}
