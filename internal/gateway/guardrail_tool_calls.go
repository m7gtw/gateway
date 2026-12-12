package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
)

// Local guardrails on tool-call arguments (features.guardrail_tool_calls).
//
// A model can write a secret or personal data into a tool call as easily as
// into its visible text, and a coding agent runs that call: its Write puts
// the value on disk and its Bash hands it to a shell. With the flag on, the
// local guardrails read those arguments wherever they appear:
//
//   - in an answer, on every answer (not only when a mask rewrote its visible
//     text): a block guardrail blocks, a mask rewrites the JSON string values
//     of the arguments in place, keeping the rest of the document byte for
//     byte, and an answer whose arguments cannot be rewritten (a finding in
//     a member name or a number, or arguments that are not valid JSON) is
//     held instead;
//   - in a stream, tool-call deltas are kept in the holdback window like
//     visible text and a local finding in them ends the stream: partial
//     JSON is never rewritten in flight;
//   - in the history of a request, the assistant's own earlier tool calls,
//     per guardrail (tool_calls: read or ignore; by default a block reads
//     them and a mask does not);
//   - in an upstream error body, which a provider may write from the
//     request it was sent.
//
// Without the flag only provider guardrails read tool calls, as before.

// guardToolCalls reports whether the local guardrails read tool-call
// arguments for this request.
func guardToolCalls(c *config.Config) bool {
	return c.FeatureOn("guardrail_tool_calls")
}

// toolArgToken is what a token of a JSON document is to the guardrails:
// a string value is rewritable in place, a member name or a number is not.
type toolArgToken int

const (
	toolArgString toolArgToken = iota
	toolArgMember
	toolArgNumber
)

// rewriteJSONText passes every member name, string and number of one JSON
// document to visit, in document order, and writes back each string value
// visit changed, in place: every other byte of the document (spacing, member
// order, numbers, escapes of the strings left alone) stays as it was. ok is
// false for text that is not exactly one JSON value.
func rewriteJSONText(doc []byte, visit func(text string, kind toolArgToken) string) ([]byte, bool) {
	if !json.Valid(doc) {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	// One entry per open container: true for an object whose next string is
	// a member name.
	var keys []bool
	var objects []bool
	valueDone := func() {
		if n := len(objects); n > 0 && objects[n-1] {
			keys[n-1] = true
		}
	}
	var out []byte
	copied := 0
	for {
		before := dec.InputOffset()
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, false
		}
		end := dec.InputOffset()
		switch v := tok.(type) {
		case json.Delim:
			switch v {
			case '{':
				objects, keys = append(objects, true), append(keys, true)
			case '[':
				objects, keys = append(objects, false), append(keys, false)
			default:
				objects, keys = objects[:len(objects)-1], keys[:len(keys)-1]
				valueDone()
			}
		case string:
			if n := len(objects); n > 0 && objects[n-1] && keys[n-1] {
				visit(v, toolArgMember)
				keys[n-1] = false
				continue
			}
			if next := visit(v, toolArgString); next != v {
				// Between the previous token and this string there is only
				// spacing, a comma or a colon: its first quote opens it.
				start := int(before) + bytes.IndexByte(doc[before:end], '"')
				out = append(append(out, doc[copied:start]...), quoteJSONText(next)...)
				copied = int(end)
			}
			valueDone()
		case json.Number:
			visit(string(v), toolArgNumber)
			valueDone()
		default:
			valueDone()
		}
	}
	if copied == 0 {
		return doc, true
	}
	return append(out, doc[copied:]...), true
}

// quoteJSONText encodes s as a JSON string without the HTML escapes of
// json.Marshal, which would change bytes the guardrail did not touch.
func quoteJSONText(s string) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}

// toolArgScan runs local guardrails over tool-call arguments. Rails run in
// order on each value, as on visible text: a mask's output is what the next
// one reads. blocked names the first guardrail that stopped the scan; held
// says it was a mask that found something it could not rewrite.
type toolArgScan struct {
	rails   []config.Guardrail
	total   map[string]int
	monitor map[string]int
	blocked string
	held    bool
	changed bool
	// vault is where the reversible masks among rails keep the values they
	// replace, for a request that has one (guardrail_reversible.go).
	vault *placeholderVault
	// rewrite, when set, replaces the guardrails: every rewritable value
	// becomes what it returns. Reversible masking walks tool calls with it,
	// to put values back in an answer and to mask them again in the history.
	rewrite func(string) string
}

func newToolArgScan(rails []config.Guardrail) *toolArgScan {
	return &toolArgScan{rails: rails, total: map[string]int{}, monitor: map[string]int{}}
}

// value scans one text; rewritable says a mask may replace it.
func (t *toolArgScan) value(text string, rewritable bool) string {
	if t.rewrite != nil {
		if !rewritable {
			return text
		}
		out := t.rewrite(text)
		t.changed = t.changed || out != text
		return out
	}
	for _, rail := range t.rails {
		if t.blocked != "" {
			return text
		}
		out, hits := railScan(rail, text, t.vault)
		n := 0
		for _, v := range hits {
			n += v
		}
		if n == 0 {
			continue
		}
		if rail.Monitor() {
			t.monitor[rail.ID] += n
			continue
		}
		t.total[rail.ID] += n
		if rail.Mode == "block" || !rewritable {
			t.blocked, t.held = rail.ID, rail.Mode != "block"
			return text
		}
		text, t.changed = out, true
	}
	return text
}

// document scans arguments written as JSON text: string values are
// rewritable in place, member names and numbers are not. Text that is not
// JSON (a model's truncated call, a custom tool's free input) is scanned
// whole, rewritable as plain text only when textRewritable says so.
func (t *toolArgScan) document(text string, textRewritable bool) string {
	if strings.TrimSpace(text) == "" {
		return text
	}
	out, ok := rewriteJSONText([]byte(text), func(s string, kind toolArgToken) string {
		return t.value(s, kind == toolArgString)
	})
	if !ok {
		return t.value(text, textRewritable)
	}
	return string(out)
}

// encoded scans arguments carried as a JSON string holding JSON text (Chat
// Completions function.arguments, Responses function_call.arguments) and
// returns the field's new value.
func (t *toolArgScan) encoded(raw json.RawMessage, textRewritable bool) json.RawMessage {
	var text string
	if json.Unmarshal(raw, &text) != nil {
		if carriesValue(raw) {
			return t.object(raw)
		}
		return raw
	}
	if next := t.document(text, textRewritable); next != text {
		return quoteJSONText(next)
	}
	return raw
}

// plain scans a free-text argument (a custom tool's input), rewritable as
// text.
func (t *toolArgScan) plain(raw json.RawMessage) json.RawMessage {
	var text string
	if json.Unmarshal(raw, &text) != nil || strings.TrimSpace(text) == "" {
		if carriesValue(raw) {
			return t.object(raw)
		}
		return raw
	}
	if next := t.value(text, true); next != text {
		return quoteJSONText(next)
	}
	return raw
}

// object scans arguments carried as a JSON value (Messages tool_use.input,
// Interactions function_call.arguments).
func (t *toolArgScan) object(raw json.RawMessage) json.RawMessage {
	if !carriesValue(raw) {
		return raw
	}
	out, ok := rewriteJSONText(raw, func(s string, kind toolArgToken) string {
		return t.value(s, kind == toolArgString)
	})
	if !ok {
		t.value(string(raw), false)
		return raw
	}
	return out
}

// chatToolCalls scans the tool calls of a Chat Completions message:
// tool_calls (function arguments, custom tool input) and the legacy
// function_call. It returns whether the message changed.
func (t *toolArgScan) chatToolCalls(message map[string]json.RawMessage, textRewritable bool) bool {
	changed := false
	var calls []map[string]json.RawMessage
	if json.Unmarshal(message["tool_calls"], &calls) == nil && len(calls) > 0 {
		callsChanged := false
		for _, call := range calls {
			for _, kind := range []string{"function", "custom"} {
				var inner map[string]json.RawMessage
				if json.Unmarshal(call[kind], &inner) != nil || inner == nil {
					continue
				}
				field := "arguments"
				if kind == "custom" {
					field = "input"
				}
				raw, ok := inner[field]
				if !ok {
					continue
				}
				var next json.RawMessage
				if kind == "custom" {
					next = t.plain(raw)
				} else {
					next = t.encoded(raw, textRewritable)
				}
				if !bytes.Equal(next, raw) {
					inner[field] = next
					call[kind], _ = json.Marshal(inner)
					callsChanged = true
				}
			}
		}
		if callsChanged {
			message["tool_calls"], _ = json.Marshal(calls)
			changed = true
		}
	}
	var legacy map[string]json.RawMessage
	if json.Unmarshal(message["function_call"], &legacy) == nil && legacy != nil {
		if raw, ok := legacy["arguments"]; ok {
			if next := t.encoded(raw, textRewritable); !bytes.Equal(next, raw) {
				legacy["arguments"] = next
				message["function_call"], _ = json.Marshal(legacy)
				changed = true
			}
		}
	}
	return changed
}

// messagesToolUses scans the tool_use blocks of a Messages content list.
func (t *toolArgScan) messagesToolUses(raw json.RawMessage) (json.RawMessage, bool) {
	var blocks []map[string]json.RawMessage
	if json.Unmarshal(raw, &blocks) != nil {
		return raw, false
	}
	changed := false
	for _, b := range blocks {
		switch stringField(b, "type") {
		case "tool_use", "server_tool_use":
			if input, ok := b["input"]; ok {
				if next := t.object(input); !bytes.Equal(next, input) {
					b["input"], changed = next, true
				}
			}
		}
	}
	if !changed {
		return raw, false
	}
	out, _ := json.Marshal(blocks)
	return out, true
}

// responsesToolItems scans the function and custom tool calls of a list of
// Responses items.
func (t *toolArgScan) responsesToolItems(raw json.RawMessage, textRewritable bool) (json.RawMessage, bool) {
	var items []map[string]json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return raw, false
	}
	changed := false
	for _, item := range items {
		var field string
		var next json.RawMessage
		switch stringField(item, "type") {
		case "function_call":
			field = "arguments"
			if v, ok := item[field]; ok {
				next = t.encoded(v, textRewritable)
			}
		case "custom_tool_call":
			field = "input"
			if v, ok := item[field]; ok {
				next = t.plain(v)
			}
		default:
			continue
		}
		if next != nil && !bytes.Equal(next, item[field]) {
			item[field], changed = next, true
		}
	}
	if !changed {
		return raw, false
	}
	out, _ := json.Marshal(items)
	return out, true
}

// interactionsToolCalls scans the function_call items of an Interactions
// list (answer steps, or input items and the content of their turns).
func (t *toolArgScan) interactionsToolCalls(raw json.RawMessage, depth int) (json.RawMessage, bool) {
	var items []map[string]json.RawMessage
	if depth > 3 || json.Unmarshal(raw, &items) != nil {
		return raw, false
	}
	changed := false
	for _, item := range items {
		if item == nil {
			continue
		}
		if stringField(item, "type") == "function_call" {
			if args, ok := item["arguments"]; ok {
				if next := t.encodedOrObject(args); !bytes.Equal(next, args) {
					item["arguments"], changed = next, true
				}
			}
		}
		if content, ok := item["content"]; ok {
			if next, did := t.interactionsToolCalls(content, depth+1); did {
				item["content"], changed = next, true
			}
		}
	}
	if !changed {
		return raw, false
	}
	out, _ := json.Marshal(items)
	return out, true
}

// encodedOrObject reads arguments that are a JSON value, or a JSON string
// holding JSON text.
func (t *toolArgScan) encodedOrObject(raw json.RawMessage) json.RawMessage {
	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && trimmed[0] == '"' {
		return t.encoded(raw, false)
	}
	return t.object(raw)
}

// scanAnswerToolCalls runs the local guardrails over every tool call of a
// non-streamed answer and returns the answer with masked arguments in
// place. ok is false for an answer whose shape is not the route's.
func scanAnswerToolCalls(t *toolArgScan, capability string, body []byte) ([]byte, bool) {
	switch capability {
	case "chat", "messages", "responses", "interactions":
	default:
		// The other guarded answers (an agent's, a tool's, a transcript,
		// OCR text, native GenerateContent) carry no tool calls of these
		// shapes: their texts were read by the answer scan, and a finding
		// the mask left anywhere in them holds the answer (maskLeftFindings).
		return body, true
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(body, &doc) != nil {
		return body, false
	}
	changed := false
	switch capability {
	case "interactions":
		if out, did := t.interactionsToolCalls(doc["steps"], 0); did {
			doc["steps"], changed = out, true
		}
	case "messages":
		if out, did := t.messagesToolUses(doc["content"]); did {
			doc["content"], changed = out, true
		}
	case "responses":
		if out, did := t.responsesToolItems(doc["output"], false); did {
			doc["output"], changed = out, true
		}
	default:
		var choices []map[string]json.RawMessage
		if json.Unmarshal(doc["choices"], &choices) != nil {
			return body, false
		}
		for _, choice := range choices {
			var message map[string]json.RawMessage
			if json.Unmarshal(choice["message"], &message) != nil || message == nil {
				continue
			}
			if t.chatToolCalls(message, false) {
				choice["message"], _ = json.Marshal(message)
				changed = true
			}
		}
		if changed {
			doc["choices"], _ = json.Marshal(choices)
		}
	}
	if !changed || t.blocked != "" {
		return body, true
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return body, false
	}
	return out, true
}

// historyToolCalls runs the local guardrails that read tool calls over the
// assistant's own tool calls in the request history, on the fields the
// input walk rewrote, and merges what they did into scan.
func historyToolCalls(capability string, fields map[string]json.RawMessage, scan *guardScan) {
	var rails []config.Guardrail
	for _, g := range scan.active {
		if g.ReadsToolCalls() {
			rails = append(rails, g)
		}
	}
	if len(rails) == 0 {
		return
	}
	t := newToolArgScan(rails)
	t.vault = scan.vault
	t.history(capability, fields)
	for id, n := range t.total {
		scan.total[id] += n
	}
	if len(t.monitor) > 0 && scan.monitor == nil {
		scan.monitor = map[string]int{}
	}
	for id, n := range t.monitor {
		scan.monitor[id] += n
	}
	if t.blocked != "" {
		scan.blocked = t.blocked
		return
	}
	scan.changed = scan.changed || t.changed
}

// history walks the assistant's own tool calls in the fields of a request,
// writing back the fields a rewrite changed unless a guardrail blocked.
func (t *toolArgScan) history(capability string, fields map[string]json.RawMessage) {
	switch capability {
	case "chat":
		var items []map[string]json.RawMessage
		if json.Unmarshal(fields["messages"], &items) != nil {
			return
		}
		changed := false
		for _, m := range items {
			// The request is the client's own history: arguments that are
			// not JSON are rewritten as text.
			changed = t.chatToolCalls(m, true) || changed
		}
		if changed && t.blocked == "" {
			fields["messages"], _ = json.Marshal(items)
		}
	case "messages":
		var items []map[string]json.RawMessage
		if json.Unmarshal(fields["messages"], &items) != nil {
			return
		}
		changed := false
		for _, m := range items {
			if out, did := t.messagesToolUses(m["content"]); did {
				m["content"], changed = out, true
			}
		}
		if changed && t.blocked == "" {
			fields["messages"], _ = json.Marshal(items)
		}
	case "responses":
		if out, did := t.responsesToolItems(fields["input"], true); did && t.blocked == "" {
			fields["input"] = out
		}
	case "interactions":
		if out, did := t.interactionsToolCalls(fields["input"], 0); did && t.blocked == "" {
			fields["input"] = out
		}
	}
}

// toolCallText reads streamed tool-call text the way a tool will: the JSON
// string escapes of partial arguments decoded (\n, \", \uXXXX), so a value
// split by an escape is scanned as the characters it stands for. Text that
// is not inside a string is kept as it is.
func toolCallText(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' || i+1 >= len(s) {
			b.WriteByte(c)
			continue
		}
		i++
		switch s[i] {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case 'b', 'f':
			b.WriteByte(' ')
		case 'u':
			if i+4 < len(s) {
				if r, ok := hexRune(s[i+1 : i+5]); ok {
					if !utf8.ValidRune(r) {
						r = utf8.RuneError
					}
					b.WriteRune(r)
					i += 4
					continue
				}
			}
			b.WriteString(`\u`)
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// hexRune reads the four hexadecimal digits of a \u escape.
func hexRune(digits string) (rune, bool) {
	var r rune
	for _, c := range digits {
		switch {
		case c >= '0' && c <= '9':
			r = r*16 + c - '0'
		case c >= 'a' && c <= 'f':
			r = r*16 + c - 'a' + 10
		case c >= 'A' && c <= 'F':
			r = r*16 + c - 'A' + 10
		default:
			return 0, false
		}
	}
	return r, true
}

// guardErrorBody passes an upstream error body (status 300 and above)
// through the local output guardrails of the alias, before the relay copies
// it: a provider may write into its error what it was sent, and an error goes
// to the client like an answer. A mask rewrites the string values of a JSON
// body in place (or a text body as text). A block, a finding a mask cannot
// rewrite, or a body too large to read withholds it: the client gets the
// upstream status with the gateway's own error instead. The body is replaced,
// not written, so the relay's own bookkeeping (usage, caches, monitors) runs
// as for any error. Nothing changes while the flag is off or no local
// guardrail checks answers of the alias.
func (s *Server) guardErrorBody(w http.ResponseWriter, r *http.Request, upstream *http.Response, alias, capability string) {
	if upstream.StatusCode < 300 || !guardToolCalls(s.current(r)) {
		return
	}
	switch capability {
	case "chat", "messages", "responses", "interactions":
	default:
		return
	}
	var local []config.Guardrail
	enforcing := false
	for _, g := range s.answerGuardrails(r, alias) {
		if g.Provider == nil {
			local = append(local, g)
			enforcing = enforcing || !g.Monitor()
		}
	}
	if len(local) == 0 {
		return
	}
	original := upstream.Body
	body, err := io.ReadAll(io.LimitReader(original, guardedAnswerLimit+1))
	withhold := func(code, message string) {
		noteProblemCode(w, code)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Del("Content-Length")
		out, _ := json.Marshal(map[string]any{"error": map[string]string{"code": code, "message": message}})
		upstream.Body = io.NopCloser(bytes.NewReader(append(out, '\n')))
	}
	if err != nil || len(body) > guardedAnswerLimit {
		if !enforcing {
			for _, g := range local {
				noteGuardrail(r, g.ID, "output", "error_allowed", 0)
			}
			upstream.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body), original))
			return
		}
		for _, g := range local {
			noteGuardrail(r, g.ID, "output", "unavailable", 0)
		}
		cause := "upstream error body exceeds output inspection limit"
		if err != nil {
			cause = upstreamCause(err)
		}
		s.log.WarnContext(r.Context(), "guardrail_output_unavailable", "request_id", requestIDOf(r), "stage", "output", "upstream_status", upstream.StatusCode, "error", cause)
		withhold("guardrail_output_unavailable", "The provider's error could not be inspected by output guardrails")
		return
	}
	t := newToolArgScan(local)
	out := []byte(t.document(string(body), true))
	for _, g := range local {
		if g.Monitor() {
			s.recordMonitor(r, g, "output", "", t.monitor[g.ID])
			continue
		}
		outcome := "passed"
		switch {
		case g.ID == t.blocked:
			outcome = "blocked"
		case t.blocked != "":
			outcome = "incomplete"
		case t.total[g.ID] > 0:
			outcome = "masked"
		}
		noteGuardrail(r, g.ID, "output", outcome, t.total[g.ID])
	}
	for id, n := range t.total {
		outcome := "masked"
		if id == t.blocked {
			outcome = "blocked"
		}
		s.metrics.Guardrail(id, outcome, n)
	}
	if len(t.total) > 0 {
		w.Header().Set("X-Gateway-Guardrails-Output", guardrailSummary(t.total))
	}
	if t.blocked != "" {
		s.log.InfoContext(r.Context(), "guardrail_blocked_output", "request_id", requestIDOf(r), "guardrail_id", t.blocked, "stage", "output", "upstream_status", upstream.StatusCode, "action", "error_withheld")
		withhold("guardrail_blocked_output", "The provider's error was withheld by guardrail "+t.blocked)
		return
	}
	if t.changed {
		w.Header().Del("Content-Length")
	}
	upstream.Body = io.NopCloser(bytes.NewReader(out))
}
