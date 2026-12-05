package gateway

import (
	"encoding/json"
	"net/http"
)

// Tool facts as query fields (query_tool_fields): the request
// span records how many tools the request offered the model
// (tools_available) and how many tool calls the model's answer made
// (tools_called), so the query language can ask for a request that offered
// tools and called none. Counts only: never a tool's name, arguments or
// result. Both are read from members the gateway already decodes (the
// request's tools, the answer's message, content or output items); with the
// flag off nothing is decoded for them. A streamed answer is counted by the
// stream observer, which reads every event only with stream_usage on;
// without it a streamed request records tools_available alone.

const queryToolFieldsFlag = "query_tool_fields"

// toolFacts are the counts of one request.
type toolFacts struct {
	// offered is the number of tools the request declared; nil when the
	// request was not read (flag off, or a dialect without tools).
	offered *int
	// called is the number of tool calls the answer made; nil when no
	// answer was read.
	called *int
	// count marks a request whose answer is counted (the flag was on
	// when it started).
	count bool
}

// noteToolsOffered records the tools a request declared, by dialect: chat,
// Messages, Responses and Interactions list them in tools, generateContent
// in the functionDeclarations of each tool.
func (s *Server) noteToolsOffered(r *http.Request, dialect string, body map[string]json.RawMessage) {
	u := usageFor(r)
	if u == nil || body == nil || !s.current(r).Features[queryToolFieldsFlag] {
		return
	}
	n, ok := toolsOffered(dialect, body)
	if ok {
		u.tools.offered = &n
	}
}

func toolsOffered(dialect string, body map[string]json.RawMessage) (int, bool) {
	var tools []json.RawMessage
	switch dialect {
	case "chat", "messages", "responses", "interactions", "generate_content":
	default:
		return 0, false
	}
	if raw, ok := body["tools"]; ok && string(raw) != "null" && json.Unmarshal(raw, &tools) != nil {
		return 0, false
	}
	if dialect != "generate_content" {
		return len(tools), true
	}
	n := 0
	for _, raw := range tools {
		var t struct {
			Declarations  []json.RawMessage `json:"functionDeclarations"`
			Declarations2 []json.RawMessage `json:"function_declarations"`
		}
		if json.Unmarshal(raw, &t) != nil {
			continue
		}
		n += len(t.Declarations) + len(t.Declarations2)
	}
	return n, true
}

// countAnswerToolCalls counts the tool calls of a buffered answer in the
// shapes the gateway relays: chat choices' tool_calls (or a legacy
// function_call), Messages tool_use blocks, Responses function and custom
// tool call items, and Gemini function call parts. ok is false for a body
// that is none of them.
func countAnswerToolCalls(body []byte) (int, bool) {
	var answer struct {
		Choices []struct {
			Message struct {
				ToolCalls    []json.RawMessage `json:"tool_calls"`
				FunctionCall json.RawMessage   `json:"function_call"`
			} `json:"message"`
		} `json:"choices"`
		Content []struct {
			Type string `json:"type"`
		} `json:"content"`
		Output []struct {
			Type string `json:"type"`
		} `json:"output"`
		Candidates []struct {
			Content struct {
				Parts []struct {
					FunctionCall json.RawMessage `json:"functionCall"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return 0, false
	}
	n := 0
	for _, c := range answer.Choices {
		n += len(c.Message.ToolCalls)
		if len(c.Message.ToolCalls) == 0 && responseFieldPresent(c.Message.FunctionCall) {
			n++
		}
	}
	for _, b := range answer.Content {
		if answerToolBlock(b.Type) {
			n++
		}
	}
	for _, o := range answer.Output {
		if answerToolItem(o.Type) {
			n++
		}
	}
	for _, c := range answer.Candidates {
		for _, p := range c.Content.Parts {
			if responseFieldPresent(p.FunctionCall) {
				n++
			}
		}
	}
	return n, len(answer.Choices) > 0 || len(answer.Content) > 0 || len(answer.Output) > 0 || len(answer.Candidates) > 0
}

// answerToolBlock is a Messages content block the model asked a tool with.
func answerToolBlock(kind string) bool { return kind == "tool_use" || kind == "server_tool_use" }

// answerToolItem is a Responses output item that calls a tool.
func answerToolItem(kind string) bool {
	switch kind {
	case "function_call", "custom_tool_call", "mcp_call", "computer_call", "local_shell_call":
		return true
	}
	return false
}

// toolCallCounter counts the tool calls of a streamed answer, one event at
// a time: a chat chunk's tool call that carries its id starts a call, a
// Messages content_block_start of a tool block, a Responses
// output_item.added of a tool call item, a Gemini chunk's function call
// part. Only counting is read; the arguments stream past.
type toolCallCounter struct {
	on    bool
	calls int
	seen  bool
}

func (t *toolCallCounter) observe(profile, kind string, envelope map[string]json.RawMessage) {
	if !t.on {
		return
	}
	switch profile {
	case "chat":
		var choices []struct {
			Delta struct {
				ToolCalls []struct {
					ID string `json:"id"`
				} `json:"tool_calls"`
				FunctionCall *struct {
					Name string `json:"name"`
				} `json:"function_call"`
			} `json:"delta"`
		}
		if json.Unmarshal(envelope["choices"], &choices) != nil {
			return
		}
		t.seen = t.seen || len(choices) > 0
		for _, c := range choices {
			for _, call := range c.Delta.ToolCalls {
				if call.ID != "" {
					t.calls++
				}
			}
			if c.Delta.FunctionCall != nil && c.Delta.FunctionCall.Name != "" {
				t.calls++
			}
		}
	case "messages":
		t.seen = true
		if kind != "content_block_start" {
			return
		}
		var block struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(envelope["content_block"], &block) == nil && answerToolBlock(block.Type) {
			t.calls++
		}
	case "responses":
		t.seen = true
		if kind != "response.output_item.added" {
			return
		}
		var item struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(envelope["item"], &item) == nil && answerToolItem(item.Type) {
			t.calls++
		}
	case "generate_content":
		var candidates []struct {
			Content struct {
				Parts []struct {
					FunctionCall json.RawMessage `json:"functionCall"`
				} `json:"parts"`
			} `json:"content"`
		}
		if json.Unmarshal(envelope["candidates"], &candidates) != nil {
			return
		}
		t.seen = true
		for _, c := range candidates {
			for _, p := range c.Content.Parts {
				if responseFieldPresent(p.FunctionCall) {
					t.calls++
				}
			}
		}
	}
}

// countAnswerTools counts a buffered answer's tool calls on the request's
// usage state, when the request counts them.
func (u *usageState) countAnswerTools(body []byte) {
	if u == nil || !u.tools.count {
		return
	}
	if n, ok := countAnswerToolCalls(body); ok {
		u.tools.called = &n
	}
}
