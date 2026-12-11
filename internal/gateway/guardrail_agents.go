package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

// Guardrails on calls that reach an agent or an MCP tool instead of a model:
// A2A (POST /a2a/{agent_id}), AG-UI (POST /ag-ui/{agent_id}) and MCP tool
// calls (mcpExecute, behind the REST route, the MCP ingress, composition and
// code mode). They run through the stages a model request runs through
// (runInputGuardrails, writeGuardedAnswer) under a target name in place of a
// model alias: agent:<agent_id> for an agent, mcp:<server_id> for an MCP
// server. A guardrail whose models list is empty covers them too; guardrail
// policies attach to the same names.
//
// What each call has read, and what is not read and why, is written next to
// the walk that reads it. Where an answer cannot be inspected (an A2A stream,
// every AG-UI run), an enforcing output guardrail refuses the call before the
// agent is called; monitors alone never refuse.

// agentCapability reports whether a guardrail capability is a call to an
// agent or an MCP tool: a2a, ag_ui or mcp_call.
func agentCapability(capability string) bool {
	return capability == "a2a" || capability == "ag_ui" || capability == "mcp_call"
}

func agentGuardrailAlias(id string) string { return config.GuardrailAgentPrefix + id }

func mcpGuardrailAlias(id string) string { return config.GuardrailMCPPrefix + id }

// agentUnreadable is the 400 detail of a call whose text the walk cannot
// find: it is refused rather than sent on unchecked.
func agentUnreadable(capability string) string {
	switch capability {
	case "a2a":
		return "params.message must be an object whose parts are objects the guardrails can read"
	case "ag_ui":
		return "messages and context must be arrays of objects the guardrails can read"
	}
	return "arguments are nested deeper than the guardrails can read"
}

// guardrailAgentTargets lists the agent and MCP server names a guardrail's
// models list may hold, for the console's editor.
func guardrailAgentTargets(c *config.Config) []string {
	out := make([]string, 0, len(c.Agents)+len(c.MCP))
	for _, a := range c.Agents {
		out = append(out, agentGuardrailAlias(a.ID))
	}
	for _, m := range c.MCP {
		out = append(out, mcpGuardrailAlias(m.ID))
	}
	return out
}

// guardrailsAsked reports whether the guardrail stages have anything to do
// for this request: the feature is on, or the request names guardrails to
// add (which the input stage then refuses or admits). Off, a call pays
// nothing for them.
func (s *Server) guardrailsAsked(r *http.Request) bool {
	return s.current(r).Features["guardrails"] || r.Header.Get(requestGuardrailsHeader) != ""
}

// targetAnswerGuardrails is answerGuardrails for an agent or an MCP server
// (prefix and id make its target name), with nothing allocated while
// guardrails are off.
func (s *Server) targetAnswerGuardrails(r *http.Request, prefix, id string) []config.Guardrail {
	if !s.current(r).Features["guardrails"] {
		return nil
	}
	return s.answerGuardrails(r, prefix+id)
}

// inputGuarded reports whether an input guardrail covers alias for this
// request, monitors included before their sample draw: the input stage will
// read the call.
func (s *Server) inputGuarded(r *http.Request, alias string) bool {
	c := s.current(r)
	if !c.Features["guardrails"] {
		return false
	}
	aliases := []string{alias}
	runs := s.policyFilter(r, c, aliases)
	for _, g := range s.guardrailOrder(r, c, aliases) {
		if g.AppliesTo(alias) && g.RunsAt("input") && runs(g) {
			return true
		}
	}
	return false
}

// misnamed reports whether a JSON object names a member twice, comparing
// names with case folded, or names one of names in another spelling. The
// guardrails read members by exact name; a decoder that matches names
// without case (Go's) or keeps the first of two would read a value they
// never saw. A value that is not an object is not misnamed.
func misnamed(raw json.RawMessage, names ...string) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		name, isName := tok.(string)
		var value json.RawMessage
		if err != nil || !isName || dec.Decode(&value) != nil {
			// Malformed: the walk's own decoding refuses it.
			return false
		}
		folded := foldName(name)
		if seen[folded] {
			return true
		}
		seen[folded] = true
		for _, n := range names {
			if name != n && folded == foldName(n) {
				return true
			}
		}
	}
	return false
}

// decodedString decodes a JSON string; null and every other value are not one.
func decodedString(raw json.RawMessage) (string, bool) {
	var text string
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' || json.Unmarshal(trimmed, &text) != nil {
		return "", false
	}
	return text, true
}

// agentInput is walkGuardedInput for a call to an agent or a tool. It
// returns false for a shape the walk cannot read.
func (g *guardScan) agentInput(capability string, body, rewritten map[string]json.RawMessage) bool {
	switch capability {
	case "mcp_call":
		// Every string of the arguments: the tool reads them as its input,
		// whatever its schema calls them.
		rewritten["arguments"] = g.strings(body["arguments"], 0)
	case "a2a":
		// The message a call sends (params.message; params.request in the
		// A2A 1.0 drafts): its parts. The message's IDs, role, metadata and
		// extensions are protocol data, not text a model reads.
		var params map[string]json.RawMessage
		if json.Unmarshal(body["params"], &params) != nil || params == nil {
			return false
		}
		for _, name := range []string{"message", "request"} {
			raw, ok := params[name]
			if !ok || g.blocked != "" {
				continue
			}
			var message map[string]json.RawMessage
			if json.Unmarshal(raw, &message) != nil || message == nil {
				return false
			}
			if parts, ok := message["parts"]; ok {
				message["parts"] = g.a2aParts(parts)
			}
			params[name], _ = json.Marshal(message)
		}
		rewritten["params"], _ = json.Marshal(params)
	case "ag_ui":
		// A RunAgentInput's messages (a string content, or the text of its
		// content parts, tool results included) and its context values,
		// which agents add to their prompt. state and forwardedProps are
		// not read: they are the application's structured state and the
		// frontend's configuration, which the agent keeps or passes on as
		// data; text meant for the model travels in messages or context.
		if raw, ok := body["messages"]; ok {
			var messages []map[string]json.RawMessage
			if json.Unmarshal(raw, &messages) != nil {
				return false
			}
			for _, m := range messages {
				if m == nil {
					return false
				}
				content, has := m["content"]
				if !has {
					continue
				}
				if trimmed := bytes.TrimSpace(content); len(trimmed) > 0 && trimmed[0] == '{' {
					// An activity message carries a structured object:
					// every string of it.
					m["content"] = g.strings(content, 0)
				} else {
					m["content"] = g.content(content)
				}
				if g.blocked != "" || g.unreadable {
					break
				}
			}
			rewritten["messages"], _ = json.Marshal(messages)
		}
		if raw, ok := body["context"]; ok && g.blocked == "" {
			var items []map[string]json.RawMessage
			if json.Unmarshal(raw, &items) != nil {
				return false
			}
			for _, item := range items {
				if item == nil {
					return false
				}
				if value, has := item["value"]; has {
					item["value"] = g.strings(value, 0)
				}
				if g.blocked != "" || g.unreadable {
					break
				}
			}
			rewritten["context"], _ = json.Marshal(items)
		}
	}
	return !g.unreadable
}

// a2aPartKind names an A2A part: its kind (0.3) or type, else the member
// that carries its content (1.0): text, data, or a file's bytes or address.
func a2aPartKind(p map[string]json.RawMessage) string {
	for _, member := range []string{"kind", "type"} {
		if kind, ok := decodedString(p[member]); ok && kind != "" {
			return kind
		}
	}
	switch {
	case p["text"] != nil:
		return "text"
	case p["data"] != nil:
		return "data"
	case p["file"] != nil || p["raw"] != nil || p["url"] != nil:
		return "file"
	}
	return ""
}

// a2aParts passes the text of A2A message parts through the scan: a text
// part's text and every string of a data part's data (a tool's result, a
// form). A file part carries bytes or an address, not text. A part of a kind
// the walk does not know is read like a tool's result: every string but its
// type, identifiers and addresses.
func (g *guardScan) a2aParts(raw json.RawMessage) json.RawMessage {
	var parts []map[string]json.RawMessage
	if json.Unmarshal(raw, &parts) != nil {
		g.unreadable = true
		return raw
	}
	for i, p := range parts {
		if p == nil {
			g.unreadable = true
			return raw
		}
		switch a2aPartKind(p) {
		case "text":
			text, ok := decodedString(p["text"])
			if !ok {
				g.unreadable = true
				return raw
			}
			p["text"], _ = json.Marshal(g.text(text))
		case "data":
			p["data"] = g.strings(p["data"], 0)
		case "file":
		default:
			whole, _ := json.Marshal(p)
			var walked map[string]json.RawMessage
			if json.Unmarshal(g.toolText(whole, 1), &walked) == nil {
				parts[i] = walked
			}
		}
		if g.blocked != "" || g.unreadable {
			return raw
		}
	}
	out, _ := json.Marshal(parts)
	return out
}

// a2aAnswerDepth bounds the walk of an agent's answer: a list of tasks nests
// a message's parts five levels down; a deeper answer is not read, and an
// enforcing output guardrail then withholds it.
const a2aAnswerDepth = 8

// a2aOpaque are the members of an A2A object the answer walk does not enter:
// extension data keyed by the agent's own extensions, and their URIs.
var a2aOpaque = map[string]bool{"metadata": true, "extensions": true}

// a2aAnswerMembers lists an object's members in a fixed order, without the
// opaque ones.
func a2aAnswerMembers(object map[string]json.RawMessage) []string {
	names := make([]string, 0, len(object))
	for name := range object {
		if !a2aOpaque[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// a2aAnswer passes the parts of every message in an agent's result through
// the scan: a Message's parts, a Task's status.message, artifacts and
// history, the tasks of a list. Identifiers, states and timestamps are not
// text.
func (g *guardScan) a2aAnswer(raw json.RawMessage, depth int) json.RawMessage {
	if g.blocked != "" || g.unreadable {
		return raw
	}
	if depth > a2aAnswerDepth {
		g.unreadable = true
		return raw
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) == nil {
		for i := range list {
			list[i] = g.a2aAnswer(list[i], depth+1)
		}
		out, _ := json.Marshal(list)
		return out
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil || object == nil {
		return raw
	}
	for _, name := range a2aAnswerMembers(object) {
		if name == "parts" {
			object[name] = g.a2aParts(object[name])
		} else {
			object[name] = g.a2aAnswer(object[name], depth+1)
		}
	}
	out, _ := json.Marshal(object)
	return out
}

// mcpContent passes the text of an MCP tool result's content through the
// scan: text items and the text of an embedded text resource. Images, audio
// and blob resources are base64; a resource link is an address the client
// follows itself. An item of a type the walk does not know is read like a
// tool's result.
func (g *guardScan) mcpContent(raw json.RawMessage) json.RawMessage {
	var items []map[string]json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		g.unreadable = true
		return raw
	}
	for i, item := range items {
		if item == nil {
			g.unreadable = true
			return raw
		}
		kind, _ := decodedString(item["type"])
		switch kind {
		case "text":
			text, ok := decodedString(item["text"])
			if !ok {
				g.unreadable = true
				return raw
			}
			item["text"], _ = json.Marshal(g.text(text))
		case "resource":
			var resource map[string]json.RawMessage
			if json.Unmarshal(item["resource"], &resource) == nil && resource != nil {
				if text, ok := decodedString(resource["text"]); ok {
					resource["text"], _ = json.Marshal(g.text(text))
					item["resource"], _ = json.Marshal(resource)
				}
			}
		case "image", "audio", "resource_link":
		default:
			whole, _ := json.Marshal(item)
			var walked map[string]json.RawMessage
			if json.Unmarshal(g.toolText(whole, 1), &walked) == nil {
				items[i] = walked
			}
		}
		if g.blocked != "" || g.unreadable {
			return raw
		}
	}
	out, _ := json.Marshal(items)
	return out
}

// scanAgentAnswer is scanAnswerWith for an agent's JSON-RPC answer (a2a: its
// result, or its error's message) and an MCP tool call's answer (mcp_call:
// the result's content and every string of its structuredContent).
func scanAgentAnswer(scan *guardScan, capability string, doc map[string]json.RawMessage, body []byte) ([]byte, string, map[string]int, bool) {
	if capability == "mcp_call" {
		var result map[string]json.RawMessage
		if json.Unmarshal(doc["result"], &result) != nil || result == nil {
			return body, "", scan.total, false
		}
		if raw, ok := result["content"]; ok {
			result["content"] = scan.mcpContent(raw)
		}
		if raw, ok := result["structuredContent"]; ok && scan.blocked == "" {
			result["structuredContent"] = scan.strings(raw, 0)
		}
		doc["result"], _ = json.Marshal(result)
	} else {
		result, answered := doc["result"]
		failure, failed := doc["error"]
		if !answered && !failed {
			return body, "", scan.total, false
		}
		if answered {
			doc["result"] = scan.a2aAnswer(result, 0)
		}
		var e map[string]json.RawMessage
		if failed && scan.blocked == "" && json.Unmarshal(failure, &e) == nil && e != nil {
			if message, ok := decodedString(e["message"]); ok {
				e["message"], _ = json.Marshal(scan.text(message))
				doc["error"], _ = json.Marshal(e)
			}
		}
	}
	if scan.unreadable {
		return body, "", scan.total, false
	}
	return finishAnswer(scan, doc, body)
}

// mcpResultFields are the members of a tool result the walk knows; _meta is
// the protocol's metadata (progress tokens, related task IDs).
var mcpResultFields = fieldSet("content", "structuredContent", "isError", "_meta")

// agentAnswer is answerWalk.answer for an agent's or a tool's answer: the
// texts external guardrails check, in a fixed order. Text parts, text items,
// a text resource and an error message can take a redaction; a data part
// and structuredContent go as their JSON and cannot.
func (a *answerWalk) agentAnswer(capability string, doc map[string]json.RawMessage) bool {
	if capability == "mcp_call" {
		var result map[string]json.RawMessage
		if json.Unmarshal(doc["result"], &result) != nil || result == nil {
			return false
		}
		before := a.changed
		var items []map[string]json.RawMessage
		if raw, ok := result["content"]; ok && json.Unmarshal(raw, &items) != nil {
			return false
		}
		for _, item := range items {
			if item == nil {
				return false
			}
			switch kind, _ := decodedString(item["type"]); kind {
			case "text":
				setPresent(item, "text", a.text(item["text"], true))
			case "resource":
				var resource map[string]json.RawMessage
				if json.Unmarshal(item["resource"], &resource) == nil && resource != nil {
					if _, ok := resource["text"]; ok {
						was := a.changed
						resource["text"] = a.text(resource["text"], true)
						if a.changed > was {
							item["resource"], _ = json.Marshal(resource)
						}
					}
				}
			case "image", "audio", "resource_link":
			default:
				a.stray(mustJSON(item))
			}
		}
		if raw, ok := result["structuredContent"]; ok {
			a.whole(raw)
		}
		a.unknown(result, mcpResultFields)
		if a.changed > before {
			result["content"], _ = json.Marshal(items)
			doc["result"], _ = json.Marshal(result)
		}
		return true
	}
	result, answered := doc["result"]
	failure, failed := doc["error"]
	if !answered && !failed {
		return false
	}
	if answered {
		out, ok := a.a2aValue(result, 0)
		if !ok {
			return false
		}
		doc["result"] = out
	}
	if failed {
		var e map[string]json.RawMessage
		if json.Unmarshal(failure, &e) != nil || e == nil {
			a.stray(failure)
			return true
		}
		before := a.changed
		setPresent(e, "message", a.text(e["message"], true))
		if a.changed > before {
			doc["error"], _ = json.Marshal(e)
		}
	}
	return true
}

// a2aValue is a2aAnswer for answerWalk. ok is false for an answer nested
// deeper than the walk reads or parts that are not objects.
func (a *answerWalk) a2aValue(raw json.RawMessage, depth int) (json.RawMessage, bool) {
	if depth > a2aAnswerDepth {
		return raw, false
	}
	before := a.changed
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) == nil {
		for i := range list {
			out, ok := a.a2aValue(list[i], depth+1)
			if !ok {
				return raw, false
			}
			list[i] = out
		}
		if a.changed == before {
			return raw, true
		}
		out, _ := json.Marshal(list)
		return out, true
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil || object == nil {
		return raw, true
	}
	for _, name := range a2aAnswerMembers(object) {
		var out json.RawMessage
		ok := true
		if name == "parts" {
			out, ok = a.a2aParts(object[name])
		} else {
			out, ok = a.a2aValue(object[name], depth+1)
		}
		if !ok {
			return raw, false
		}
		object[name] = out
	}
	if a.changed == before {
		return raw, true
	}
	out, _ := json.Marshal(object)
	return out, true
}

func (a *answerWalk) a2aParts(raw json.RawMessage) (json.RawMessage, bool) {
	var parts []map[string]json.RawMessage
	if json.Unmarshal(raw, &parts) != nil {
		return raw, false
	}
	before := a.changed
	for _, p := range parts {
		if p == nil {
			return raw, false
		}
		switch a2aPartKind(p) {
		case "text":
			setPresent(p, "text", a.text(p["text"], true))
		case "data":
			a.whole(p["data"])
		case "file":
		default:
			a.stray(mustJSON(p))
		}
	}
	if a.changed == before {
		return raw, true
	}
	out, _ := json.Marshal(parts)
	return out, true
}

// Guardrail refusals as JSON-RPC errors. rpcGuardrailBlocked is an
// application code outside the range JSON-RPC reserves (-32768 to -32000),
// where the A2A protocol and the MCP 2026-07-28 revision define their own
// errors: the A2A route and the ingress's stateless revision use it. The
// ingress's 2025-11-25 sessions keep their refusals in the gateway's
// server-error range (rpcRefused, rpcUnavailable) and use
// rpcSessionGuardrailBlocked. a2aUnsupportedOperation is A2A's own error
// for an operation the server does not support: a stream refused because
// it cannot be inspected.
const (
	rpcGuardrailBlocked        = -31003
	rpcSessionGuardrailBlocked = -32003
	a2aUnsupportedOperation    = -32004
)

// guardrailRPCData is the data of a JSON-RPC guardrail error: the problem
// code, the guardrail and the stage, never the text it found.
func guardrailRPCData(code, guardrail, stage string, status int) map[string]any {
	data := map[string]any{"code": code}
	if guardrail != "" {
		data["guardrail"] = guardrail
	}
	if stage != "" {
		data["stage"] = stage
	}
	if status != 0 {
		data["http_status"] = status
	}
	return data
}

// blockedGuardrail reads the guardrail a block problem names: the input
// stage's "Request blocked by guardrail <id>" and the output stage's "The
// answer was blocked by guardrail <id>".
func blockedGuardrail(message string) string {
	_, id, found := strings.Cut(message, "blocked by guardrail ")
	if !found || !config.ValidGuardrailID(id) {
		return ""
	}
	return id
}

// agentRefusal replaces an answer a guardrail with a refusal blocked: for an
// agent, a JSON-RPC error whose message is the refusal; for a tool, a result
// marked isError whose only content is the refusal.
func agentRefusal(capability string, doc map[string]json.RawMessage, text, guardrail string) ([]byte, error) {
	if capability == "mcp_call" {
		out := map[string]any{"result": map[string]any{"content": []any{map[string]string{"type": "text", "text": text}}, "isError": true}}
		for _, field := range []string{"protocol_version", "upstream_protocol_version"} {
			if v, ok := doc[field]; ok {
				out[field] = v
			}
		}
		return json.Marshal(out)
	}
	id := doc["id"]
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	return json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": rpcGuardrailBlocked, "message": text, "data": guardrailRPCData("guardrail_blocked_output", guardrail, "output", 0)}})
}

// a2aStreamMethods answer with a stream of events, which the gateway relays
// without parsing: an enforcing output guardrail cannot inspect them.
var a2aStreamMethods = map[string]bool{"message/stream": true, "SendStreamingMessage": true, "tasks/resubscribe": true, "SubscribeToTask": true}

// a2aCardMethods return the agent's extended card: the agent's own
// description, which the gateway passes on like the card route (GET
// .well-known/agent-card.json) and does not inspect. The card is the
// operator's registered agent describing itself, not an answer to the
// caller's text.
var a2aCardMethods = map[string]bool{"agent/getAuthenticatedExtendedCard": true, "GetExtendedAgentCard": true}

// a2aCarriesMessage reports whether an A2A call's params name a message,
// in any spelling: such a call goes through the input stage, which refuses
// a spelling it does not read.
func a2aCarriesMessage(params json.RawMessage) bool {
	var p map[string]json.RawMessage
	_ = json.Unmarshal(params, &p)
	for name := range p {
		if f := foldName(name); f == foldName("message") || f == foldName("request") {
			return true
		}
	}
	return false
}

// a2aMisnamed reports whether an A2A call names a member the guardrails
// read twice or in another spelling, at any level of that path: the call,
// its params, the message and each of its parts.
func a2aMisnamed(raw []byte, params json.RawMessage) bool {
	if misnamed(raw, "params") || misnamed(params, "message", "request") {
		return true
	}
	var p map[string]json.RawMessage
	_ = json.Unmarshal(params, &p)
	for _, name := range []string{"message", "request"} {
		if misnamed(p[name], "parts") {
			return true
		}
		var message map[string]json.RawMessage
		_ = json.Unmarshal(p[name], &message)
		var parts []json.RawMessage
		_ = json.Unmarshal(message["parts"], &parts)
		for _, part := range parts {
			if misnamed(part, "kind", "type", "text", "data") {
				return true
			}
		}
	}
	return false
}

// a2aGuardCall applies the agent's guardrails to an A2A call before the
// agent is called: a streamed answer is refused under an enforcing output
// guardrail, then the input stage reads a call that carries a message; a
// call without one (a task read, a cancellation, a card) carries no text,
// and only the guardrails it adds per request are checked. It returns the
// body to send, re-encoded when a guardrail rewrote it; false means the call
// was answered.
func (s *Server) a2aGuardCall(w http.ResponseWriter, r *http.Request, a *config.Agent, method string, call map[string]json.RawMessage, raw []byte) ([]byte, bool) {
	if !s.guardrailsAsked(r) {
		return raw, true
	}
	alias := agentGuardrailAlias(a.ID)
	if a2aStreamMethods[method] {
		if rails := s.outputGuardrails(r, alias); len(rails) > 0 {
			s.log.InfoContext(r.Context(), "guardrail_output_uninspectable", "request_id", requestIDOf(r), "guardrail_id", rails[0].ID, "reason", "agent_stream")
			s.a2aGuardrailError(w, call["id"], http.StatusBadRequest, "guardrail_output_unsupported", "Guardrail "+rails[0].ID+" checks answers: a streamed agent answer is not inspected; send message/send")
			return nil, false
		}
	}
	aliases := []string{alias}
	params := call["params"]
	capture := newMCPCapture()
	passed := true
	if a2aCarriesMessage(params) {
		if s.inputGuarded(r, alias) && a2aMisnamed(raw, params) {
			jsonRPCError(w, call["id"], -32600, "Invalid Request: a member the guardrails read is named twice or in another spelling")
			return nil, false
		}
		passed = s.runInputGuardrails(capture, r, aliases, "a2a", call, nil)
	} else {
		passed = s.admitRequestGuardrails(capture, r, s.current(r), aliases)
	}
	if v := capture.header.Get("X-Gateway-Guardrails"); v != "" {
		w.Header().Set("X-Gateway-Guardrails", v)
	}
	if !passed {
		s.a2aCapturedRefusal(w, call["id"], capture)
		return nil, false
	}
	if bytes.Equal(params, call["params"]) {
		return raw, true
	}
	out, _ := json.Marshal(call)
	return out, true
}

// a2aGuardAnswer writes an agent's JSON answer through the agent's output
// guardrails: masked, or blocked as a JSON-RPC error. The extended card is
// not inspected (a2aCardMethods).
func (s *Server) a2aGuardAnswer(w http.ResponseWriter, r *http.Request, a *config.Agent, method string, id json.RawMessage, status int, body []byte) {
	var rails []config.Guardrail
	if !a2aCardMethods[method] {
		rails = s.targetAnswerGuardrails(r, config.GuardrailAgentPrefix, a.ID)
	}
	if len(rails) == 0 {
		w.Header().Set("Content-Type", "application/json")
		// gateway:problem-logged a2a_response_failed owns finite upstream HTTP failure metadata
		w.WriteHeader(status)
		_, _ = w.Write(body)
		return
	}
	capture := newMCPCapture()
	s.writeGuardedAnswer(capture, r, &http.Response{StatusCode: status, Body: io.NopCloser(bytes.NewReader(body))}, rails, "a2a", true)
	if v := capture.header.Get("X-Gateway-Guardrails-Output"); v != "" {
		w.Header().Set("X-Gateway-Guardrails-Output", v)
	}
	// A problem the output stage wrote (not the agent's own answer, which
	// passes unchanged) becomes a JSON-RPC error.
	if !bytes.Equal(capture.body.Bytes(), body) && problemCodeOf(capture.body.Bytes()) != "" {
		s.a2aCapturedRefusal(w, id, capture)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	// gateway:problem-logged a2a_response_failed owns finite upstream HTTP failure metadata; the guardrails kept its status
	w.WriteHeader(capture.status)
	_, _ = w.Write(capture.body.Bytes())
}

// problemCodeOf is the code of a gateway problem body ({"error": {"code":
// "...", "message": "..."}}), or empty for anything else: a JSON-RPC answer
// always carries jsonrpc, and its error code is a number.
func problemCodeOf(body []byte) string {
	var p struct {
		JSONRPC json.RawMessage `json:"jsonrpc"`
		Error   struct {
			Code    json.RawMessage `json:"code"`
			Message string          `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &p) != nil || p.JSONRPC != nil {
		return ""
	}
	code, _ := decodedString(p.Error.Code)
	return code
}

// a2aCapturedRefusal answers, as a JSON-RPC error with the problem's HTTP
// status, a refusal the guardrail stages wrote as a problem.
func (s *Server) a2aCapturedRefusal(w http.ResponseWriter, id json.RawMessage, capture *mcpCapture) {
	var p struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(capture.body.Bytes(), &p)
	status := capture.status
	if status == 0 {
		status = http.StatusInternalServerError
	}
	s.a2aGuardrailError(w, id, status, p.Error.Code, p.Error.Message)
}

// a2aGuardrailError writes a guardrail refusal on the A2A route: a JSON-RPC
// error carrying the HTTP status the same refusal has on the model routes,
// as a2a.go answers its own failures (a2aOwnershipFailed). Its data names
// the problem code and, for a block, the guardrail and the stage.
func (s *Server) a2aGuardrailError(w http.ResponseWriter, id json.RawMessage, status int, code, message string) {
	noteProblemCode(w, code)
	rpc := -32603
	stage, guardrail := "", ""
	switch {
	case code == "guardrail_blocked":
		rpc, stage, guardrail = rpcGuardrailBlocked, "input", blockedGuardrail(message)
	case code == "guardrail_blocked_output":
		rpc, stage, guardrail = rpcGuardrailBlocked, "output", blockedGuardrail(message)
	case code == "guardrail_output_unsupported":
		rpc = a2aUnsupportedOperation
	case status < 500:
		rpc = -32600
	}
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	// gateway:problem-logged the guardrail stage that refused the call wrote and logged this problem first
	corekit.WriteManagedJSON(w, status, map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": rpc, "message": message, "data": guardrailRPCData(code, guardrail, stage, status)}})
}

// aguiGuardRun applies the agent's guardrails to an AG-UI run before the
// agent is called. A run always answers with a stream of events the gateway
// relays without reading, so an enforcing output guardrail refuses the run;
// then the input stage reads its messages and context. It returns the input
// to send, re-encoded when a guardrail rewrote it; false means the run was
// answered.
func (s *Server) aguiGuardRun(w http.ResponseWriter, r *http.Request, a *config.Agent, raw []byte) ([]byte, bool) {
	if !s.guardrailsAsked(r) {
		return raw, true
	}
	alias := agentGuardrailAlias(a.ID)
	if rails := s.outputGuardrails(r, alias); len(rails) > 0 {
		s.log.InfoContext(r.Context(), "guardrail_output_uninspectable", "request_id", requestIDOf(r), "guardrail_id", rails[0].ID, "reason", "agent_stream")
		problem(w, 400, "guardrail_output_unsupported", "Guardrail "+rails[0].ID+" checks answers: an AG-UI run answers with a stream of events, which is not inspected")
		return nil, false
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(raw, &body) != nil || body == nil {
		problem(w, 400, "invalid_run_input", "The body must be one JSON object: an AG-UI RunAgentInput")
		return nil, false
	}
	if s.inputGuarded(r, alias) && aguiMisnamed(raw, body) {
		problem(w, 400, "invalid_run_input", "A member the guardrails read is named twice or in another spelling")
		return nil, false
	}
	messages, context := body["messages"], body["context"]
	if !s.runInputGuardrails(w, r, []string{alias}, "ag_ui", body, nil) {
		return nil, false
	}
	if bytes.Equal(messages, body["messages"]) && bytes.Equal(context, body["context"]) {
		return raw, true
	}
	out, _ := json.Marshal(body)
	return out, true
}

// aguiMisnamed reports whether a run input names a member the guardrails
// read twice or in another spelling: the input's messages and context, a
// message's content, a content part's type and text, a context item's value.
func aguiMisnamed(raw []byte, body map[string]json.RawMessage) bool {
	if misnamed(raw, "messages", "context") {
		return true
	}
	var messages []json.RawMessage
	_ = json.Unmarshal(body["messages"], &messages)
	for _, m := range messages {
		if misnamed(m, "content") {
			return true
		}
		var message map[string]json.RawMessage
		_ = json.Unmarshal(m, &message)
		var parts []json.RawMessage
		_ = json.Unmarshal(message["content"], &parts)
		for _, part := range parts {
			if misnamed(part, "type", "text") {
				return true
			}
		}
	}
	var items []json.RawMessage
	_ = json.Unmarshal(body["context"], &items)
	for _, item := range items {
		if misnamed(item, "value") {
			return true
		}
	}
	return false
}

// mcpGuardArguments runs the server's input guardrails on a tool call's
// arguments and returns the arguments to send: rewritten by a mask, and
// re-encoded only then. false means the call was answered (400
// guardrail_blocked, or the stage's other refusals).
func (s *Server) mcpGuardArguments(w http.ResponseWriter, r *http.Request, serverID string, args json.RawMessage) (json.RawMessage, bool) {
	if !s.guardrailsAsked(r) {
		return args, true
	}
	body := map[string]json.RawMessage{"arguments": args}
	if !s.runInputGuardrails(w, r, []string{mcpGuardrailAlias(serverID)}, "mcp_call", body, nil) {
		return nil, false
	}
	return body["arguments"], true
}

// mcpWriteAnswer writes a tool call's answer through the server's output
// guardrails (rails, from answerGuardrails) and returns the status written.
// What the client gets is what the execution record measures: the record
// keeps sizes, never text (mcp_execution_audit.go).
func (s *Server) mcpWriteAnswer(w http.ResponseWriter, r *http.Request, rails []config.Guardrail, answer map[string]any) int {
	if len(rails) == 0 {
		_ = json.NewEncoder(w).Encode(answer)
		return http.StatusOK
	}
	body, _ := json.Marshal(answer)
	s.writeGuardedAnswer(w, r, &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body))}, rails, "mcp_call", true)
	if audited, ok := w.(*mcpAuditWriter); ok && audited.status != 0 {
		return audited.status
	}
	return http.StatusOK
}
