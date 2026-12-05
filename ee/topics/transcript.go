package topics

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Turn is one captured request of a unit: the conversation it sent (after
// the input guardrails masked it) and the answer it got.
type Turn struct {
	// Input is the request's messages in any of the chat shapes the
	// gateway serves (Chat Completions, Messages, Responses input items).
	Input json.RawMessage
	// Output is the answer as text.
	Output string
}

// maxToolText bounds what one tool call's arguments or one tool result
// contributes to a transcript: the summary needs to know what was called
// and roughly what came back, not the payload.
const maxToolText = 600

// RenderTranscript writes the turns of a unit as the text the summary
// model reads: roles and text, tool calls by name with bounded arguments,
// tool results bounded, attachments as a marker. Reasoning, tool
// definitions and inline media never appear. A later turn that repeats
// the conversation of the one before (a chat history resent with one more
// message) adds only what is new.
func RenderTranscript(turns []Turn) string {
	var b strings.Builder
	var previous []string
	for _, t := range turns {
		lines := renderMessages(t.Input)
		shared := 0
		for shared < len(lines) && shared < len(previous) && lines[shared] == previous[shared] {
			shared++
		}
		for _, l := range lines[shared:] {
			b.WriteString(l)
			b.WriteByte('\n')
		}
		answer := ""
		if out := strings.TrimSpace(t.Output); out != "" {
			answer = "assistant: " + out
			b.WriteString(answer)
			b.WriteByte('\n')
		}
		previous = lines
		if answer != "" {
			previous = append(append([]string{}, lines...), answer)
		}
	}
	return strings.TrimSpace(b.String())
}

func renderMessages(raw json.RawMessage) []string {
	var items []map[string]json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		// A bare string input (Responses, embeddings-like calls).
		var text string
		if json.Unmarshal(raw, &text) == nil && strings.TrimSpace(text) != "" {
			return []string{"user: " + strings.TrimSpace(text)}
		}
		return nil
	}
	var out []string
	for _, m := range items {
		role := text(m["role"])
		kind := text(m["type"])
		switch {
		case kind == "function_call":
			out = append(out, fmt.Sprintf("assistant called tool %s(%s)", text(m["name"]), bound(text(m["arguments"]))))
			continue
		case kind == "function_call_output":
			out = append(out, "tool result: "+bound(flatten(m["output"])))
			continue
		case kind == "reasoning":
			continue
		}
		if role == "" {
			role = "user"
		}
		if role == "tool" {
			out = append(out, "tool result: "+bound(flatten(m["content"])))
			continue
		}
		for _, line := range contentLines(role, m["content"]) {
			out = append(out, line)
		}
		var calls []struct {
			Function struct {
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			} `json:"function"`
		}
		if json.Unmarshal(m["tool_calls"], &calls) == nil {
			for _, c := range calls {
				out = append(out, fmt.Sprintf("assistant called tool %s(%s)", c.Function.Name, bound(c.Function.Arguments)))
			}
		}
	}
	return out
}

// contentLines renders a message's content: a string, or a list of typed
// parts.
func contentLines(role string, raw json.RawMessage) []string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if s = strings.TrimSpace(s); s == "" {
			return nil
		}
		return []string{role + ": " + s}
	}
	var parts []map[string]json.RawMessage
	if json.Unmarshal(raw, &parts) != nil {
		return nil
	}
	var out []string
	for _, p := range parts {
		switch kind := text(p["type"]); kind {
		case "text", "input_text", "output_text":
			if t := strings.TrimSpace(text(p["text"])); t != "" {
				out = append(out, role+": "+t)
			}
		case "tool_use":
			out = append(out, fmt.Sprintf("assistant called tool %s(%s)", text(p["name"]), bound(string(p["input"]))))
		case "tool_result":
			out = append(out, "tool result: "+bound(flatten(p["content"])))
		case "thinking", "redacted_thinking", "reasoning":
			// Reasoning is never part of the transcript.
		case "":
		default:
			// An image, audio, file or document part: its kind only.
			out = append(out, role+": ["+kind+"]")
		}
	}
	return out
}

func text(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

// flatten reads a tool result: a string, or the text parts of a list.
func flatten(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []map[string]json.RawMessage
	if json.Unmarshal(raw, &parts) == nil {
		var texts []string
		for _, p := range parts {
			if t := text(p["text"]); t != "" {
				texts = append(texts, t)
			}
		}
		return strings.Join(texts, " ")
	}
	return string(raw)
}

func bound(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > maxToolText {
		return cut(s, maxToolText) + " …"
	}
	return s
}
