package gateway

import (
	"bytes"
	"encoding/json"
	"sort"
)

// streamAssembler rebuilds a chat.completion from the SSE chunks a client
// received, so streamed answers populate the chat cache too. It
// only observes the bytes already sent; anything it does not understand
// makes the answer uncacheable, never the stream wrong.
type streamAssembler struct {
	pending []byte
	read    int
	invalid bool
	done    bool
	id      string
	model   json.RawMessage
	usage   json.RawMessage
	choices map[int]*assembledChoice
}

type assembledChoice struct {
	role, content, reasoning string
	finish                   json.RawMessage
	tools                    map[int]*assembledTool
}

type assembledTool struct {
	id, kind, name, args string
}

// streamAssemblerLimit is the actual input bound used by the cache assembler.
const streamAssemblerLimit = semanticCacheMaxBody * 4

func newStreamAssembler() *streamAssembler {
	return &streamAssembler{choices: map[int]*assembledChoice{}}
}

func (a *streamAssembler) Write(p []byte) (int, error) {
	if a.invalid {
		return len(p), nil
	}
	a.read += len(p)
	if a.read > streamAssemblerLimit {
		a.invalid = true
		return len(p), nil
	}
	a.pending = append(a.pending, p...)
	for {
		i := bytes.IndexByte(a.pending, '\n')
		if i < 0 {
			break
		}
		a.line(bytes.TrimRight(a.pending[:i], "\r"))
		a.pending = a.pending[i+1:]
	}
	return len(p), nil
}

func (a *streamAssembler) line(line []byte) {
	data, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok {
		return
	}
	data = bytes.TrimSpace(data)
	if string(data) == "[DONE]" {
		a.done = true
		return
	}
	if a.done {
		a.invalid = true
		return
	}
	var chunk struct {
		ID      string          `json:"id"`
		Model   json.RawMessage `json:"model"`
		Usage   json.RawMessage `json:"usage"`
		Error   json.RawMessage `json:"error"`
		Choices []struct {
			Index        int                        `json:"index"`
			Delta        map[string]json.RawMessage `json:"delta"`
			FinishReason json.RawMessage            `json:"finish_reason"`
		} `json:"choices"`
	}
	if json.Unmarshal(data, &chunk) != nil || chunk.Error != nil {
		a.invalid = true
		return
	}
	if chunk.ID != "" {
		a.id = chunk.ID
	}
	if len(chunk.Model) > 0 {
		a.model = chunk.Model
	}
	if len(chunk.Usage) > 0 && string(chunk.Usage) != "null" {
		a.usage = chunk.Usage
	}
	for _, c := range chunk.Choices {
		choice := a.choices[c.Index]
		if choice == nil {
			choice = &assembledChoice{tools: map[int]*assembledTool{}}
			a.choices[c.Index] = choice
		}
		if len(c.FinishReason) > 0 && string(c.FinishReason) != "null" {
			choice.finish = c.FinishReason
		}
		for key, value := range c.Delta {
			if string(value) == "null" {
				continue
			}
			var text string
			switch key {
			case "role":
				_ = json.Unmarshal(value, &choice.role)
			case "content":
				if json.Unmarshal(value, &text) != nil {
					a.invalid = true
				}
				choice.content += text
			case "reasoning_content":
				if json.Unmarshal(value, &text) != nil {
					a.invalid = true
				}
				choice.reasoning += text
			case "tool_calls":
				a.toolDeltas(choice, value)
			default:
				// refusal, audio, logprobs and anything new: not rebuilt.
				a.invalid = true
			}
		}
	}
}

func (a *streamAssembler) toolDeltas(choice *assembledChoice, raw json.RawMessage) {
	var calls []struct {
		Index    *int   `json:"index"`
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	}
	if json.Unmarshal(raw, &calls) != nil {
		a.invalid = true
		return
	}
	for _, call := range calls {
		index := 0
		if call.Index != nil {
			index = *call.Index
		}
		tool := choice.tools[index]
		if tool == nil {
			tool = &assembledTool{}
			choice.tools[index] = tool
		}
		if call.ID != "" {
			tool.id = call.ID
		}
		if call.Type != "" {
			tool.kind = call.Type
		}
		tool.name += call.Function.Name
		tool.args += call.Function.Arguments
	}
}

// completion returns the rebuilt answer, or nil when the stream did not end
// with [DONE], carried something not rebuilt, or left a choice unfinished.
func (a *streamAssembler) completion() []byte {
	if a.invalid || !a.done || len(a.choices) == 0 {
		return nil
	}
	indexes := make([]int, 0, len(a.choices))
	for i := range a.choices {
		indexes = append(indexes, i)
	}
	sort.Ints(indexes)
	choices := make([]map[string]any, 0, len(indexes))
	for _, i := range indexes {
		c := a.choices[i]
		if len(c.finish) == 0 {
			return nil
		}
		role := c.role
		if role == "" {
			role = "assistant"
		}
		message := map[string]any{"role": role, "content": c.content}
		if c.reasoning != "" {
			message["reasoning_content"] = c.reasoning
		}
		if len(c.tools) > 0 {
			if c.content == "" {
				message["content"] = nil
			}
			order := make([]int, 0, len(c.tools))
			for j := range c.tools {
				order = append(order, j)
			}
			sort.Ints(order)
			calls := make([]map[string]any, 0, len(order))
			for _, j := range order {
				t := c.tools[j]
				if t.id == "" || t.name == "" {
					return nil
				}
				kind := t.kind
				if kind == "" {
					kind = "function"
				}
				calls = append(calls, map[string]any{"id": t.id, "type": kind, "function": map[string]string{"name": t.name, "arguments": t.args}})
			}
			message["tool_calls"] = calls
		}
		choices = append(choices, map[string]any{"index": i, "message": message, "finish_reason": c.finish})
	}
	out := map[string]any{"id": a.id, "object": "chat.completion", "created": 0, "model": a.model, "choices": choices}
	if a.usage != nil {
		out["usage"] = a.usage
	}
	body, _ := json.Marshal(out)
	return body
}
