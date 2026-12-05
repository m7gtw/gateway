package gateway

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// One view of an agent conversation for the three inference surfaces:
// Chat Completions messages, Anthropic Messages and Responses input items
// name tool calls and their results differently, and auto routing reads
// them the same way. The view is built from the request the client sent,
// before any translation, and keeps only what routing reads: the newest
// tool results with their call, the newest call signatures, and the text of
// the last user turn.

const (
	// agentResultLimit and agentCallLimit bound what one request keeps;
	// routing windows are validated below them.
	agentResultLimit = 20
	agentCallLimit   = 50
	// agentTextLimit bounds the result text the error patterns scan: the
	// start and the end of a long output, where tools put the verdict.
	agentTextLimit = 8 << 10
)

// agentToolResult is one tool result, with the call that produced it when
// the conversation still carries it.
type agentToolResult struct {
	name      string
	command   string
	subAction string
	signature string
	text      string
	flagged   bool
	// opaque is a result with content the router cannot read (an image, a
	// document) and no text.
	opaque bool
}

// agentMarkerLimit bounds the user text kept for the compaction markers.
const agentMarkerLimit = 16 << 10

type agentCall struct {
	name, command, subAction, signature string
}

type agentHistory struct {
	// parsed is false when the conversation is not the shape the surface
	// documents; routing then treats the turn as undecided.
	parsed bool
	// results are the newest tool results, oldest first.
	results []agentToolResult
	// calls are the newest assistant tool call signatures, newest first.
	calls []string
	// lastUserText is the text of the last user turn that has text.
	lastUserText string
	// newestUserText is the newest user text, bounded, and resultsAfter how
	// many tool results came after it: a compaction marker counts only
	// while no tool has run since.
	newestUserText string
	resultsAfter   int
	// items is the length of the conversation, for telling one turn from a
	// repeat of it.
	items int
}

// historyBuilder walks a conversation from its end.
type historyBuilder struct {
	h         agentHistory
	calls     map[string]agentCall
	pending   map[string]int
	textLimit int
	// done is set once the result bound is reached.
	done bool
	// lastUserOnly keeps the Chat Completions rule that predates this
	// view: the last user message is the prompt, also when it has no text.
	lastUserOnly, userSeen bool
	results                int
}

func newHistoryBuilder(textLimit int) *historyBuilder {
	return &historyBuilder{h: agentHistory{parsed: true}, calls: map[string]agentCall{}, pending: map[string]int{}, textLimit: textLimit}
}

// result records a tool result seen while walking backwards.
func (b *historyBuilder) result(callID, text string, flagged, opaque bool) {
	b.results++
	if len(b.h.results) >= agentResultLimit {
		b.done = true
		return
	}
	text, exit := unwrapToolOutput(text)
	b.h.results = append(b.h.results, agentToolResult{text: boundResultText(text), flagged: flagged || exit, opaque: opaque && text == ""})
	if callID != "" {
		b.pending[callID] = len(b.h.results) - 1
	}
}

// call records an assistant tool call seen while walking backwards and
// attaches it to its result when that was already seen.
func (b *historyBuilder) call(callID, name string, arguments json.RawMessage) {
	c := agentCall{name: name}
	c.command, c.subAction = toolCommand(name, arguments)
	c.signature = name + "\x00" + canonicalArguments(arguments)
	if len(b.h.calls) < agentCallLimit {
		b.h.calls = append(b.h.calls, c.signature)
	}
	if i, ok := b.pending[callID]; ok && callID != "" {
		r := &b.h.results[i]
		r.name, r.command, r.subAction, r.signature = c.name, c.command, c.subAction, c.signature
		delete(b.pending, callID)
	}
}

func (b *historyBuilder) userText(text string) {
	text = strings.TrimSpace(text)
	first := !b.userSeen
	b.userSeen = true
	if text == "" || b.lastUserOnly && !first {
		return
	}
	if b.h.lastUserText == "" {
		b.h.lastUserText = text
	}
	if b.h.newestUserText == "" {
		b.h.newestUserText, b.h.resultsAfter = text, b.results
		if len(text) > agentMarkerLimit {
			b.h.newestUserText = strings.ToValidUTF8(text[:agentMarkerLimit], "")
		}
	}
}

// finished reports whether walking further back can still change the view.
func (b *historyBuilder) finished() bool {
	return b.done && len(b.pending) == 0 && (b.lastUserOnly && b.userSeen || b.h.lastUserText != "") && len(b.h.calls) >= agentCallLimit
}

func (b *historyBuilder) build() agentHistory {
	// Collected newest first; scoring reads oldest first.
	for i, j := 0, len(b.h.results)-1; i < j; i, j = i+1, j-1 {
		b.h.results[i], b.h.results[j] = b.h.results[j], b.h.results[i]
	}
	if utf8.RuneCountInString(b.h.lastUserText) > b.textLimit {
		b.h.lastUserText = string([]rune(b.h.lastUserText)[:b.textLimit])
	}
	return b.h
}

// boundResultText keeps the start and the end of a long tool output.
func boundResultText(text string) string {
	if len(text) <= agentTextLimit {
		return text
	}
	half := agentTextLimit / 2
	return strings.ToValidUTF8(text[:half], "") + "\n" + strings.ToValidUTF8(text[len(text)-half:], "")
}

// unwrapToolOutput reads the JSON envelope some coding clients put around a
// shell result ({"output": "...", "metadata": {"exit_code": 1}}): the text
// inside and whether the exit code says it failed.
func unwrapToolOutput(text string) (string, bool) {
	trimmed := strings.TrimSpace(text)
	if len(trimmed) < 2 || trimmed[0] != '{' {
		return text, false
	}
	var envelope struct {
		Output   *string `json:"output"`
		Metadata struct {
			ExitCode *int `json:"exit_code"`
		} `json:"metadata"`
		ExitCode *int `json:"exit_code"`
	}
	if json.Unmarshal([]byte(trimmed), &envelope) != nil {
		return text, false
	}
	code := envelope.Metadata.ExitCode
	if code == nil {
		code = envelope.ExitCode
	}
	if envelope.Output == nil && code == nil {
		return text, false
	}
	failed := code != nil && *code != 0
	if envelope.Output != nil {
		return *envelope.Output, failed
	}
	return text, failed
}

// chatUserText is the text of a Chat Completions user message as auto
// routing has always read it: the string, or its text parts joined by a
// space.
func chatUserText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &parts)
	var texts []string
	for _, p := range parts {
		if p.Type == "text" && p.Text != "" {
			texts = append(texts, p.Text)
		}
	}
	return strings.Join(texts, " ")
}

// partsText joins the text parts of a content value (a string, or an array
// of typed parts) and reports whether it also carries a part that is not
// text.
func partsText(raw json.RawMessage) (string, bool) { return partsTextSep(raw, "\n") }

func partsTextSep(raw json.RawMessage, separator string) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text, false
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return "", true
	}
	var texts []string
	other := false
	for _, p := range parts {
		switch p.Type {
		case "text", "input_text", "output_text":
			if p.Text != "" {
				texts = append(texts, p.Text)
			}
		default:
			other = true
		}
	}
	return strings.Join(texts, separator), other
}

// chatHistory reads Chat Completions messages.
func chatHistory(raw json.RawMessage, textLimit int) agentHistory {
	// The tool fields are read leniently: a request with an odd tool call
	// is the provider's to refuse, and its prompt still routes.
	var messages []struct {
		Role       string          `json:"role"`
		Content    json.RawMessage `json:"content"`
		ToolCallID json.RawMessage `json:"tool_call_id"`
		ToolCalls  json.RawMessage `json:"tool_calls"`
	}
	if json.Unmarshal(raw, &messages) != nil {
		return agentHistory{}
	}
	b := newHistoryBuilder(textLimit)
	b.lastUserOnly, b.h.items = true, len(messages)
	for i := len(messages) - 1; i >= 0 && !b.finished(); i-- {
		m := &messages[i]
		switch m.Role {
		case "tool":
			var id string
			_ = json.Unmarshal(m.ToolCallID, &id)
			text, other := partsText(m.Content)
			b.result(id, text, false, other)
		case "assistant":
			var calls []struct {
				ID       json.RawMessage `json:"id"`
				Function struct {
					Name      string          `json:"name"`
					Arguments json.RawMessage `json:"arguments"`
				} `json:"function"`
			}
			if len(m.ToolCalls) == 0 || json.Unmarshal(m.ToolCalls, &calls) != nil {
				continue
			}
			for j := len(calls) - 1; j >= 0; j-- {
				var id string
				_ = json.Unmarshal(calls[j].ID, &id)
				b.call(id, calls[j].Function.Name, calls[j].Function.Arguments)
			}
		case "user":
			b.userText(chatUserText(m.Content))
		}
	}
	return b.build()
}

// messagesHistory reads Anthropic Messages: tool calls are tool_use blocks
// of an assistant turn and results are tool_result blocks of a user turn,
// with their own is_error flag.
func messagesHistory(raw json.RawMessage, textLimit int) agentHistory {
	var messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &messages) != nil {
		return agentHistory{}
	}
	type block struct {
		Type      string          `json:"type"`
		Text      string          `json:"text"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Input     json.RawMessage `json:"input"`
		ToolUseID string          `json:"tool_use_id"`
		Content   json.RawMessage `json:"content"`
		IsError   bool            `json:"is_error"`
	}
	b := newHistoryBuilder(textLimit)
	b.h.items = len(messages)
	for i := len(messages) - 1; i >= 0 && !b.finished(); i-- {
		m := &messages[i]
		var text string
		if json.Unmarshal(m.Content, &text) == nil {
			if m.Role == "user" {
				b.userText(text)
			}
			continue
		}
		var blocks []block
		if json.Unmarshal(m.Content, &blocks) != nil {
			return agentHistory{}
		}
		// Results and calls are taken newest first; the text is joined in
		// the order it was written.
		for j := len(blocks) - 1; j >= 0; j-- {
			p := &blocks[j]
			switch {
			case p.Type == "tool_result" && m.Role == "user":
				text, other := partsText(p.Content)
				b.result(p.ToolUseID, text, p.IsError, other)
			case p.Type == "tool_use" && m.Role == "assistant":
				b.call(p.ID, p.Name, p.Input)
			}
		}
		if m.Role == "user" {
			var texts []string
			for j := range blocks {
				if blocks[j].Type == "text" && blocks[j].Text != "" {
					texts = append(texts, blocks[j].Text)
				}
			}
			b.userText(strings.Join(texts, " "))
		}
	}
	return b.build()
}

// responsesHistory reads Responses input: a string, or items where a tool
// call and its output are items of their own, joined by call_id.
func responsesHistory(raw json.RawMessage, textLimit int) agentHistory {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		b := newHistoryBuilder(textLimit)
		b.userText(text)
		return b.build()
	}
	var items []struct {
		Type      string          `json:"type"`
		Role      string          `json:"role"`
		Content   json.RawMessage `json:"content"`
		ID        string          `json:"id"`
		CallID    string          `json:"call_id"`
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Input     json.RawMessage `json:"input"`
		Action    json.RawMessage `json:"action"`
		Operation json.RawMessage `json:"operation"`
		Output    json.RawMessage `json:"output"`
		Status    string          `json:"status"`
	}
	if json.Unmarshal(raw, &items) != nil {
		return agentHistory{}
	}
	b := newHistoryBuilder(textLimit)
	b.h.items = len(items)
	for i := len(items) - 1; i >= 0 && !b.finished(); i-- {
		it := &items[i]
		id := it.CallID
		if id == "" {
			id = it.ID
		}
		switch it.Type {
		case "", "message":
			if it.Role == "user" {
				text, _ := partsTextSep(it.Content, " ")
				b.userText(text)
			}
		case "function_call":
			b.call(id, it.Name, it.Arguments)
		case "custom_tool_call":
			b.call(id, it.Name, it.Input)
		case "local_shell_call", "shell_call":
			b.call(id, "shell", it.Action)
		case "apply_patch_call":
			b.call(id, "apply_patch", it.Operation)
		case "function_call_output", "custom_tool_call_output", "local_shell_call_output":
			text, other := partsText(it.Output)
			b.result(id, text, false, other)
		case "apply_patch_call_output":
			text, other := partsText(it.Output)
			b.result(id, text, it.Status == "failed", other)
		case "shell_call_output":
			text, failed := shellCallOutput(it.Output)
			b.result(id, text, failed, false)
		}
	}
	return b.build()
}

// shellCallOutput reads the hosted shell tool's output chunks: stdout,
// stderr and how the command ended.
func shellCallOutput(raw json.RawMessage) (string, bool) {
	var chunks []struct {
		Stdout  string `json:"stdout"`
		Stderr  string `json:"stderr"`
		Outcome struct {
			Type     string `json:"type"`
			ExitCode *int   `json:"exit_code"`
		} `json:"outcome"`
	}
	if json.Unmarshal(raw, &chunks) != nil {
		text, _ := partsText(raw)
		return text, false
	}
	var texts []string
	failed := false
	for _, c := range chunks {
		texts = append(texts, c.Stdout, c.Stderr)
		failed = failed || c.Outcome.Type == "timeout" || c.Outcome.ExitCode != nil && *c.Outcome.ExitCode != 0
	}
	return strings.TrimSpace(strings.Join(texts, "\n")), failed
}

// requestHistory builds the view for one ingress surface from its body.
func requestHistory(capability string, body map[string]json.RawMessage, textLimit int) agentHistory {
	switch capability {
	case "messages":
		return messagesHistory(body["messages"], textLimit)
	case "responses":
		return responsesHistory(body["input"], textLimit)
	}
	return chatHistory(body["messages"], textLimit)
}

// toolCommand extracts what a call asked for beyond its name: the shell
// command line of a shell tool, or the sub-action of an editor tool whose
// one name both views and writes.
func toolCommand(name string, arguments json.RawMessage) (string, string) {
	var text string
	if json.Unmarshal(arguments, &text) == nil {
		arguments = json.RawMessage(text)
	}
	var args map[string]json.RawMessage
	if json.Unmarshal(arguments, &args) != nil {
		return "", ""
	}
	var sub string
	for _, key := range []string{"command", "action", "type"} {
		if json.Unmarshal(args[key], &sub) == nil && sub != "" {
			break
		}
	}
	for _, key := range []string{"command", "cmd", "commands", "script"} {
		raw, ok := args[key]
		if !ok {
			continue
		}
		var line string
		if json.Unmarshal(raw, &line) == nil {
			return line, sub
		}
		var argv []string
		if json.Unmarshal(raw, &argv) == nil && len(argv) > 0 {
			// ["bash", "-lc", "pytest -q"]: the script is the command.
			if len(argv) >= 3 && strings.HasPrefix(argv[1], "-") && strings.Contains(argv[1], "c") && shellBinaries[baseName(argv[0])] {
				return argv[len(argv)-1], sub
			}
			return strings.Join(argv, " "), sub
		}
	}
	return "", sub
}

var shellBinaries = map[string]bool{"bash": true, "sh": true, "zsh": true, "dash": true, "ksh": true, "fish": true}

func baseName(path string) string {
	if i := strings.LastIndexAny(path, `/\`); i >= 0 {
		return path[i+1:]
	}
	return path
}
