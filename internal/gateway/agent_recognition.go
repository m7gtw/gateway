package gateway

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Coding-agent runs recognized from traffic alone
// (agent_recognition). A coding agent sends its whole conversation with
// every model call, in a shape and with headers of its own. From one
// request, and nothing set up on the client, the gateway reads:
//
//   - which client made it (a rule over its User-Agent, a header it alone
//     sends, or a phrase of its system prompt);
//   - which run it belongs to: the client's own run ID when the request
//     carries one, else a keyed digest of what a run keeps sending
//     unchanged (the messages up to the first thing the user typed);
//   - whether it is the main agent, a subagent, a context compaction or a
//     helper call, and which run spawned it;
//   - the task the user typed, as a keyed hash (and as text only under
//     agent_recognition.task_capture);
//   - the tool steps the trailing part of the conversation reports, by
//     name and call ID, never their arguments or results. Which of them
//     are new is decided where the run is folded, against the call IDs the
//     run already counted (agent_runs.go).
//
// Everything is read from the body the input guardrails let through, after
// authentication. Nothing here is authentication or authorization: like
// the session header, these are labels of the caller's own traffic, kept
// within its key's team and organization. No text of the conversation is
// stored by this file; agentRun.taskText leaves it only through
// sealAgentTask.

const agentRecognitionFlag = "agent_recognition"

// Recognition bounds.
const (
	// agentSystemScan is how much of a system prompt a rule may match in.
	agentSystemScan = 64 << 10
	// agentTaskHashBytes bounds the task text that is hashed.
	agentTaskHashBytes = 64 << 10
	agentMaxSpawns     = 16
	// agentMaxToolCandidates bounds the tool results one request offers as
	// possibly new, and the call IDs a run remembers as counted.
	agentMaxToolCandidates = 256
)

// agentRun is what recognition read from one request.
type agentRun struct {
	client      string
	clientBasis string // user_agent, header, system_prompt or user_agent_product
	runID       string
	runBasis    string // store.AgentRunBasis*; empty when the request joins no run
	// baseRunID is the digest of a derived run before its generation is
	// resolved (agentRunGeneration): two runs that begin with the same
	// bytes share it. freshStart marks the request that begins a run: the
	// first typed message is its last item and the model has not answered.
	baseRunID   string
	freshStart  bool
	parentRunID string
	parentBasis string
	agentType   string
	class       string
	// turn counts what the user typed in the context window the request
	// was built from; turnStart marks the first call after the user typed.
	turn      int
	turnStart bool
	// compacted: the window continues an earlier, summarized one.
	compacted bool
	windowID  string
	taskHash  string
	taskText  string
	// candidates are the tool results of the conversation's trailing block,
	// oldest first: the ones this request may be the first to report.
	candidates []agentToolStep
	// tools are the candidates the run had not counted when the request
	// was read, for its trace (countAgentRunTools); toolsDropped counts
	// those past agent_recognition.max_tool_steps. The run's count does
	// not depend on them (recordAgentRun).
	tools        []agentToolStep
	toolsDropped int
	// toolsCounted is set once the run's counted calls were read for the
	// request's trace (countAgentRunTools).
	toolsCounted bool
	spawnHashes  []string
	// notedAt is when the request was read: the time of its tool spans.
	notedAt time.Time
}

// agentToolStep is one tool the client ran and reported in this request.
type agentToolStep struct {
	name, callID string
	failed       bool
	// tail: reported after the model's last message. A result without a
	// usable call ID cannot be told from one already counted, so it counts
	// only there.
	tail bool
}

// agentScope is whose traffic a digest belongs to: the same bytes under
// another organization, team or key give another digest.
type agentScope struct{ organization, team, keyID string }

// agentDigest is a keyed digest of parts under a label, as lowercase hex.
func agentDigest(key []byte, label string, parts ...string) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(label))
	// Each part is written with its length, so no two lists of parts
	// read as the same bytes.
	var size [8]byte
	for _, p := range parts {
		binary.BigEndian.PutUint64(size[:], uint64(len(p)))
		_, _ = mac.Write(size[:])
		_, _ = mac.Write([]byte(p))
	}
	return hex.EncodeToString(mac.Sum(nil))
}

// agentRunKey is the key of the run and task digests, derived from the
// same source as the routing pins under its own label, so every replica
// derives the same run ID and a digest says nothing about a routing pin.
func (s *Server) agentRunKey() ([]byte, string) {
	root, source := s.routingKey()
	mac := hmac.New(sha256.New, root)
	_, _ = mac.Write([]byte("gateway-agent-run:v1"))
	return mac.Sum(nil), source
}

// agentTaskDigest is the keyed hash of a task text within a scope: what a
// run stores of its task by default, and what links a subagent to the tool
// call that started it. The key is not part of it: a subagent may use
// another key of the same team.
func agentTaskDigest(key []byte, scope agentScope, text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	if len(text) > agentTaskHashBytes {
		text = text[:agentTaskHashBytes]
	}
	return agentDigest(key, "task", scope.organization, scope.team, text)[:48]
}

// --- conversation, in one shape for the four dialects ---

type convCall struct {
	id, name string
	input    json.RawMessage
}

type convResult struct {
	id, name string
	failed   bool
}

// convItem is one message or item: its role, its text blocks, the tool
// calls the model made in it and the tool results the client reports in it.
type convItem struct {
	role    string // system, user, assistant or tool
	texts   []string
	calls   []convCall
	results []convResult
}

type conversation struct {
	system string
	items  []convItem
}

// textOf reads a content field that is a string or a list of text parts.
func textsOf(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var s string
	if raw[0] == '"' {
		if json.Unmarshal(raw, &s) == nil && s != "" {
			return []string{s}
		}
		return nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return nil
	}
	var out []string
	for _, p := range parts {
		if p.Text != "" && (p.Type == "" || p.Type == "text" || p.Type == "input_text" || p.Type == "output_text") {
			out = append(out, p.Text)
		}
	}
	return out
}

func appendSystem(c *conversation, texts []string) {
	for _, t := range texts {
		if len(c.system) >= agentSystemScan {
			return
		}
		if c.system != "" {
			c.system += "\n"
		}
		c.system += t
	}
	if len(c.system) > agentSystemScan {
		c.system = c.system[:agentSystemScan]
	}
}

// parseConversation reads a request body of one of the four dialects.
func parseConversation(dialect string, body map[string]json.RawMessage) *conversation {
	c := &conversation{}
	switch dialect {
	case "messages":
		appendSystem(c, textsOf(body["system"]))
		var messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(body["messages"], &messages) != nil {
			return nil
		}
		for _, m := range messages {
			item := convItem{role: m.Role}
			if len(m.Content) > 0 && m.Content[0] == '"' {
				item.texts = textsOf(m.Content)
			} else {
				var blocks []struct {
					Type      string          `json:"type"`
					Text      string          `json:"text"`
					ID        string          `json:"id"`
					Name      string          `json:"name"`
					Input     json.RawMessage `json:"input"`
					ToolUseID string          `json:"tool_use_id"`
					IsError   bool            `json:"is_error"`
				}
				_ = json.Unmarshal(m.Content, &blocks)
				for _, b := range blocks {
					switch b.Type {
					case "text":
						if b.Text != "" {
							item.texts = append(item.texts, b.Text)
						}
					case "tool_use", "server_tool_use", "mcp_tool_use":
						item.calls = append(item.calls, convCall{id: b.ID, name: b.Name, input: b.Input})
					case "tool_result":
						item.results = append(item.results, convResult{id: b.ToolUseID, failed: b.IsError})
					}
				}
			}
			c.items = append(c.items, item)
		}
	case "chat":
		var messages []struct {
			Role       string          `json:"role"`
			Content    json.RawMessage `json:"content"`
			ToolCallID string          `json:"tool_call_id"`
			ToolCalls  []struct {
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		}
		if json.Unmarshal(body["messages"], &messages) != nil {
			return nil
		}
		for _, m := range messages {
			texts := textsOf(m.Content)
			switch m.Role {
			case "system", "developer":
				if len(c.items) == 0 {
					appendSystem(c, texts)
					continue
				}
				c.items = append(c.items, convItem{role: "system", texts: texts})
			case "tool", "function":
				c.items = append(c.items, convItem{role: "tool", results: []convResult{{id: m.ToolCallID}}})
			default:
				item := convItem{role: m.Role, texts: texts}
				for _, call := range m.ToolCalls {
					item.calls = append(item.calls, convCall{id: call.ID, name: call.Function.Name, input: json.RawMessage(call.Function.Arguments)})
				}
				c.items = append(c.items, item)
			}
		}
	case "responses":
		var instructions string
		if json.Unmarshal(body["instructions"], &instructions) == nil && instructions != "" {
			appendSystem(c, []string{instructions})
		}
		raw := body["input"]
		if len(raw) > 0 && raw[0] == '"' {
			c.items = append(c.items, convItem{role: "user", texts: textsOf(raw)})
			break
		}
		var items []struct {
			Type      string          `json:"type"`
			Role      string          `json:"role"`
			Content   json.RawMessage `json:"content"`
			ID        string          `json:"id"`
			CallID    string          `json:"call_id"`
			Name      string          `json:"name"`
			Arguments string          `json:"arguments"`
			Input     json.RawMessage `json:"input"`
		}
		if json.Unmarshal(raw, &items) != nil {
			return nil
		}
		for _, it := range items {
			switch {
			case it.Type == "message" || it.Type == "" && it.Role != "":
				texts := textsOf(it.Content)
				switch it.Role {
				case "system", "developer":
					if len(c.items) == 0 {
						appendSystem(c, texts)
						continue
					}
					c.items = append(c.items, convItem{role: "system", texts: texts})
				default:
					c.items = append(c.items, convItem{role: it.Role, texts: texts})
				}
			case strings.HasSuffix(it.Type, "_call_output"):
				c.items = append(c.items, convItem{role: "tool", results: []convResult{{id: it.CallID}}})
			case strings.HasSuffix(it.Type, "_call"):
				id := it.CallID
				if id == "" {
					id = it.ID
				}
				input := it.Input
				if it.Arguments != "" {
					input = json.RawMessage(it.Arguments)
				}
				name := it.Name
				if name == "" {
					// A built-in tool call names itself by its type.
					name = strings.TrimSuffix(it.Type, "_call")
				}
				c.items = append(c.items, convItem{role: "assistant", calls: []convCall{{id: id, name: name, input: input}}})
			}
		}
	case "generate_content":
		for _, field := range []string{"systemInstruction", "system_instruction"} {
			var sys struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			}
			if json.Unmarshal(body[field], &sys) == nil {
				for _, p := range sys.Parts {
					if p.Text != "" {
						appendSystem(c, []string{p.Text})
					}
				}
			}
		}
		var contents []struct {
			Role  string `json:"role"`
			Parts []struct {
				Text         string `json:"text"`
				FunctionCall *struct {
					ID   string          `json:"id"`
					Name string          `json:"name"`
					Args json.RawMessage `json:"args"`
				} `json:"functionCall"`
				FunctionResponse *struct {
					ID   string `json:"id"`
					Name string `json:"name"`
				} `json:"functionResponse"`
			} `json:"parts"`
		}
		if json.Unmarshal(body["contents"], &contents) != nil {
			return nil
		}
		for _, m := range contents {
			item := convItem{role: m.Role}
			if m.Role == "model" {
				item.role = "assistant"
			}
			if item.role == "" {
				item.role = "user"
			}
			for _, p := range m.Parts {
				switch {
				case p.FunctionCall != nil:
					item.calls = append(item.calls, convCall{id: p.FunctionCall.ID, name: p.FunctionCall.Name, input: p.FunctionCall.Args})
				case p.FunctionResponse != nil:
					item.results = append(item.results, convResult{id: p.FunctionResponse.ID, name: p.FunctionResponse.Name})
				case p.Text != "":
					item.texts = append(item.texts, p.Text)
				}
			}
			c.items = append(c.items, item)
		}
	default:
		return nil
	}
	return c
}

// systemTextOf reads only the system prompt of a body, for the rules that
// recognize a client by it: a request no rule matches pays for its system
// prompt, never for its conversation.
func systemTextOf(dialect string, body map[string]json.RawMessage) string {
	c := &conversation{}
	leading := func(raw json.RawMessage) {
		// The first elements of the list, decoded one at a time.
		dec := json.NewDecoder(bytes.NewReader(raw))
		if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
			return
		}
		for n := 0; n < 4 && dec.More(); n++ {
			var m struct {
				Type    string          `json:"type"`
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			}
			if dec.Decode(&m) != nil || m.Role != "system" && m.Role != "developer" {
				return
			}
			appendSystem(c, textsOf(m.Content))
		}
	}
	switch dialect {
	case "messages":
		appendSystem(c, textsOf(body["system"]))
	case "chat":
		leading(body["messages"])
	case "responses":
		var instructions string
		if json.Unmarshal(body["instructions"], &instructions) == nil && instructions != "" {
			appendSystem(c, []string{instructions})
		}
		if raw := body["input"]; len(raw) > 0 && raw[0] == '[' {
			leading(raw)
		}
	case "generate_content":
		if p := parseConversation(dialect, map[string]json.RawMessage{"systemInstruction": body["systemInstruction"], "system_instruction": body["system_instruction"], "contents": json.RawMessage(`[]`)}); p != nil {
			return p.system
		}
	}
	return c.system
}

// --- rules ---

// agentHeader is the first of names the request carries with one usable
// value (1–128 printable characters, as a session ID).
func agentHeader(h http.Header, names []string) string {
	for _, name := range names {
		if values := h.Values(name); len(values) == 1 && corekit.ValidEndUser(values[0]) {
			return values[0]
		}
	}
	return ""
}

// agentBodyField reads a string body field by a dotted path; ">" reads the
// string so far as a JSON document and goes on inside it.
func agentBodyField(body map[string]json.RawMessage, path string) string {
	doc := body
	stages := strings.Split(path, ">")
	for si, stage := range stages {
		var raw json.RawMessage
		fields := strings.Split(stage, ".")
		for fi, field := range fields {
			v, ok := doc[field]
			if !ok {
				return ""
			}
			raw = v
			if fi < len(fields)-1 {
				var next map[string]json.RawMessage
				if json.Unmarshal(raw, &next) != nil {
					return ""
				}
				doc = next
			}
		}
		var text string
		if json.Unmarshal(raw, &text) != nil {
			return ""
		}
		if si == len(stages)-1 {
			if corekit.ValidEndUser(text) {
				return text
			}
			return ""
		}
		var next map[string]json.RawMessage
		if len(text) > 4096 || json.Unmarshal([]byte(text), &next) != nil {
			return ""
		}
		doc = next
	}
	return ""
}

func hasAnyPrefix(text string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(text, p) {
			return true
		}
	}
	return false
}

func containsAny(text string, needles []string) bool {
	for _, n := range needles {
		if strings.Contains(text, n) {
			return true
		}
	}
	return false
}

// matchAgentRule finds the first rule that names the request's client, and
// by what. system is read only when a rule needs it.
func matchAgentRule(rules []config.AgentClientRule, h http.Header, system func() string) (*config.AgentClientRule, string) {
	ua := h.Get("User-Agent")
	for i := range rules {
		r := &rules[i]
		if ua != "" && hasAnyPrefix(ua, r.UserAgentPrefixes) {
			return r, "user_agent"
		}
		for _, name := range r.IdentityHeaders {
			if h.Get(name) != "" {
				return r, "header"
			}
		}
		if len(r.SystemPromptContains) > 0 && containsAny(system(), r.SystemPromptContains) {
			return r, "system_prompt"
		}
	}
	return nil, ""
}

// userAgentProduct is the product token of a User-Agent as an agent name:
// lowercase letters, digits, dots, underscores and dashes, at most 64.
func userAgentProduct(ua string) string {
	end := strings.IndexAny(ua, "/ (")
	if end >= 0 {
		ua = ua[:end]
	}
	var b strings.Builder
	for _, c := range strings.ToLower(ua) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-' {
			b.WriteRune(c)
		}
		if b.Len() >= 64 {
			break
		}
	}
	return b.String()
}

// unwrapTask drops a client's task wrapper: the text inside
// <tag>…</tag> when the text holds one.
func unwrapTask(text string, wrappers []string) string {
	for _, tag := range wrappers {
		open, close := "<"+tag+">", "</"+tag+">"
		if i := strings.Index(text, open); i >= 0 {
			if j := strings.Index(text[i+len(open):], close); j >= 0 {
				return strings.TrimSpace(text[i+len(open) : i+len(open)+j])
			}
		}
	}
	return strings.TrimSpace(text)
}

// truncateRunes cuts text to at most n characters, on a character boundary.
func truncateRunes(text string, n int) string {
	if n <= 0 {
		return ""
	}
	if utf8.RuneCountInString(text) <= n {
		return text
	}
	count := 0
	for i := range text {
		if count == n {
			return text[:i]
		}
		count++
	}
	return text
}

// recognizeAgentRun reads one request. declared is the session the client
// declared with the gateway's own header, which always wins over anything
// read here. nil when no rule names the client.
func recognizeAgentRun(cfg *config.AgentRecognitionConfig, key []byte, scope agentScope, h http.Header, dialect string, body map[string]json.RawMessage, declared string) *agentRun {
	var conv *conversation
	// Read once, however many rules ask for it.
	systemRead, systemText := false, ""
	system := func() string {
		if !systemRead {
			systemRead, systemText = true, systemTextOf(dialect, body)
		}
		return systemText
	}
	rule, basis := matchAgentRule(cfg.Rules(), h, system)
	if rule == nil {
		if cfg.UnknownClientMode() != config.AgentUnknownClientUserAgent {
			return nil
		}
		name := userAgentProduct(h.Get("User-Agent"))
		if name == "" {
			return nil
		}
		// A name only: nothing is known of how this client shapes a run.
		run := &agentRun{client: name, clientBasis: "user_agent_product", class: config.AgentClassMain}
		if declared != "" {
			run.runID, run.runBasis = declared, store.AgentRunBasisDeclared
		}
		return run
	}
	conv = parseConversation(dialect, body)
	if conv == nil {
		return nil
	}
	run := &agentRun{client: rule.Name, clientBasis: basis, class: config.AgentClassMain}

	// What the user typed, apart from the context the client adds and from
	// the summary a compaction leaves.
	isContext := func(text string) bool {
		trimmed := strings.TrimLeft(text, " \t\r\n")
		// The client's own request for a summary is not typed either.
		return hasAnyPrefix(trimmed, rule.ContextPrefixes) || hasAnyPrefix(trimmed, rule.CompactionRequestPrefixes)
	}
	isCompactionRequest := func(text string) bool {
		return hasAnyPrefix(strings.TrimLeft(text, " \t\r\n"), rule.CompactionRequestPrefixes)
	}
	isContinuation := func(text string) bool {
		return hasAnyPrefix(strings.TrimLeft(text, " \t\r\n"), rule.ContinuationPrefixes)
	}
	typedOf := func(item *convItem) []string {
		if item.role != "user" {
			return nil
		}
		var out []string
		for _, t := range item.texts {
			if strings.TrimSpace(t) != "" && !isContext(t) && !isContinuation(t) {
				out = append(out, t)
			}
		}
		return out
	}
	// The anchor is what every call of a run sends unchanged: the user
	// messages up to and including the first typed one. The window adds
	// the summaries a compaction left, so a compacted context is another
	// window of the same run.
	var anchor, continuations, firstUser []string
	anchored, seenUser := false, false
	firstTask := ""
	for i := range conv.items {
		item := &conv.items[i]
		if item.role != "user" {
			continue
		}
		typed := typedOf(item)
		if len(typed) > 0 {
			run.turn++
		}
		for _, t := range item.texts {
			if isContinuation(t) {
				continuations = append(continuations, t)
			}
		}
		if !seenUser {
			seenUser, firstUser = true, item.texts
		}
		if !anchored {
			anchor = append(anchor, item.texts...)
			if len(typed) > 0 {
				anchored = true
				// The task is the first thing typed, unless a summary came
				// first: then this window does not show how the run began.
				if len(continuations) == 0 {
					firstTask = unwrapTask(typed[0], rule.TaskWrappers)
				}
			}
		}
	}
	// Nothing typed yet: the first user message alone is the anchor, so the
	// messages a run adds before the user types do not move it.
	if !anchored {
		anchor = firstUser
	}
	switch {
	case len(continuations) > 0:
		// A compacted window is named by the summaries that began it,
		// which stay as they are while the window grows.
		run.compacted = true
		run.windowID = agentDigest(key, "window", append([]string{scope.organization, scope.team, "compacted"}, continuations...)...)[:16]
	case len(anchor) > 0:
		run.windowID = agentDigest(key, "window", append([]string{scope.organization, scope.team, "first"}, anchor...)...)[:16]
	}
	if firstTask != "" {
		run.taskHash = agentTaskDigest(key, scope, firstTask)
		if n := cfg.TaskCaptureChars(); n > 0 {
			run.taskText = truncateRunes(firstTask, n)
		}
	}

	// The trailing part of the conversation: what is new in this call.
	last := len(conv.items) - 1
	for last >= 0 && conv.items[last].role == "system" {
		last--
	}
	// A client may put a message of its own context after the one the user
	// typed (OpenClaw's runtime context, Nod's owner context): the typed
	// message before it is still what is new.
	// A compaction request is the tail itself, never context to step over.
	contextOnly := func(item *convItem) bool {
		if item.role != "user" || len(item.results) > 0 {
			return false
		}
		found := false
		for _, t := range item.texts {
			if strings.TrimSpace(t) == "" {
				continue
			}
			if !isContext(t) || isCompactionRequest(t) {
				return false
			}
			found = true
		}
		return found
	}
	for last > 0 && conv.items[last-1].role == "user" && contextOnly(&conv.items[last]) {
		last--
	}
	compactionRequest := false
	if last >= 0 {
		tail := &conv.items[last]
		if tail.role == "user" && len(tail.results) == 0 && len(typedOf(tail)) > 0 {
			run.turnStart = true
		}
		if tail.role == "user" {
			for _, t := range tail.texts {
				compactionRequest = compactionRequest || isCompactionRequest(t)
			}
		}
	}

	// Class: the client's own header first, then its fixed texts.
	subagent := false
	if rule.ClassHeader != "" {
		if v := h.Get(rule.ClassHeader); v != "" {
			switch rule.ClassValues[v] {
			case config.AgentClassCompaction:
				run.class = config.AgentClassCompaction
			case config.AgentClassAuxiliary:
				run.class = config.AgentClassAuxiliary
			case config.AgentClassSubagent:
				subagent = true
			}
		}
	}
	if run.class == config.AgentClassMain && compactionRequest {
		run.class = config.AgentClassCompaction
	}
	if run.class == config.AgentClassMain && hasAnyPrefix(strings.TrimLeft(conv.system, " \t\r\n"), rule.AuxiliarySystemPrefixes) {
		run.class = config.AgentClassAuxiliary
	}
	if containsAny(conv.system, rule.SubagentSystemContains) {
		subagent = true
	}
	if run.class == config.AgentClassCompaction || run.class == config.AgentClassAuxiliary {
		run.turnStart = false
	}

	// The model's messages: the last one bounds what is new, and its calls
	// name the results.
	lastAssistant := -1
	names := map[string]string{}
	for i := range conv.items {
		item := &conv.items[i]
		if item.role == "assistant" {
			lastAssistant = i
			for _, call := range item.calls {
				if call.id != "" {
					names[call.id] = call.name
				}
			}
		}
	}
	// The request that begins a run has a shape no later one has: one typed
	// message, last, and nothing from the model. A compacted window starts
	// the same way and begins nothing.
	run.freshStart = lastAssistant < 0 && run.turn == 1 && run.turnStart && !run.compacted

	// The run: declared, the client's own, or derived.
	clientRun := agentHeader(h, rule.RunHeaders)
	if clientRun == "" {
		for _, field := range rule.RunBodyFields {
			if clientRun = agentBodyField(body, field); clientRun != "" {
				break
			}
		}
	}
	switch {
	case declared != "":
		run.runID, run.runBasis = declared, store.AgentRunBasisDeclared
	case clientRun != "":
		run.runID, run.runBasis = clientRun, store.AgentRunBasisClient
		// A client that keeps one run ID for all its agents names the
		// agent apart: each subagent is its own run under the main one.
		agent := agentHeader(h, rule.AgentHeaders)
		parentAgent := agentHeader(h, rule.ParentAgentHeaders)
		child := ""
		switch {
		// An agent ID with the separator in it could name another run's
		// child: it is not used.
		case agent != "" && agent != clientRun && !strings.Contains(agent, "."):
			child = clientRun + "." + agent
		case agent == "" && subagent && len(rule.ParentRunHeaders) == 0 && run.windowID != "":
			// A subagent the client did not name: its own window names it.
			child = clientRun + ".w" + run.windowID
		}
		if child != "" && corekit.ValidEndUser(child) {
			run.runID, run.parentRunID, run.parentBasis = child, clientRun, store.AgentRunBasisClient
			if parentAgent != "" && parentAgent != clientRun && !strings.Contains(parentAgent, ".") && corekit.ValidEndUser(clientRun+"."+parentAgent) {
				run.parentRunID = clientRun + "." + parentAgent
			}
			subagent = true
		}
		if parent := agentHeader(h, rule.ParentRunHeaders); parent != "" && parent != run.runID {
			run.parentRunID, run.parentBasis = parent, store.AgentRunBasisClient
			subagent = true
		}
	case cfg.DerivesRun() && run.class != config.AgentClassAuxiliary && len(anchor) > 0:
		// The system prompt is part of it: a client that sends no run ID
		// keeps its system prompt for the whole run, and most write the
		// day and the working directory in it, which tells two runs that
		// begin with the same words apart.
		run.runID = "derived-" + agentDigest(key, "run", append([]string{scope.organization, scope.team, scope.keyID, rule.Name, conv.system}, anchor...)...)[:32]
		run.runBasis, run.baseRunID = store.AgentRunBasisDerived, run.runID
	}
	if subagent && run.class == config.AgentClassMain {
		run.class = config.AgentClassSubagent
	}
	if subagent {
		run.agentType = corekit.BoundText(agentHeader(h, rule.AgentTypeHeaders), 64)
	}

	// Tool steps: the results of the trailing block of the conversation,
	// named by the calls the model made. Walking back from the end, the
	// block runs over tool results and over model messages made only of
	// tool calls, up to a model message with text or to what the user
	// typed. A client that writes each call next to its result (call,
	// result, call, result) and a model that calls tools without a word
	// both put several steps there, some reported before: the run's counted
	// call IDs tell them apart when it is folded.
	// A compaction or a helper call sends the conversation again: what it
	// carries was reported by the call it repeats.
	if lastAssistant >= 0 && run.class != config.AgentClassCompaction && run.class != config.AgentClassAuxiliary {
	block:
		for i := last; i >= 0; i-- {
			item := &conv.items[i]
			switch item.role {
			case "system":
				continue
			case "assistant":
				for _, t := range item.texts {
					if strings.TrimSpace(t) != "" {
						break block
					}
				}
				continue
			}
			for j := len(item.results) - 1; j >= 0; j-- {
				if len(run.candidates) >= agentMaxToolCandidates {
					// The latest are kept.
					break block
				}
				res := item.results[j]
				name := res.name
				if name == "" {
					name = names[res.id]
				}
				run.candidates = append(run.candidates, agentToolStep{name: structureName(name), callID: boundCallID(res.id), failed: res.failed, tail: i > lastAssistant})
			}
			if len(typedOf(item)) > 0 {
				break
			}
		}
		// Collected newest first.
		for i, j := 0, len(run.candidates)-1; i < j; i, j = i+1, j-1 {
			run.candidates[i], run.candidates[j] = run.candidates[j], run.candidates[i]
		}
		// The subagents the model's last message started: the task each was
		// given, hashed as a run hashes its own.
		if len(rule.SpawnTools) > 0 {
			for i := lastAssistant; i >= 0 && conv.items[i].role == "assistant"; i-- {
				for _, call := range conv.items[i].calls {
					if !corekit.ContainsString(rule.SpawnTools, call.name) || len(run.spawnHashes) >= agentMaxSpawns {
						continue
					}
					var input map[string]json.RawMessage
					if json.Unmarshal(call.input, &input) != nil {
						continue
					}
					for _, field := range rule.SpawnPromptFields {
						var prompt string
						if json.Unmarshal(input[field], &prompt) == nil {
							if hash := agentTaskDigest(key, scope, prompt); hash != "" {
								run.spawnHashes = append(run.spawnHashes, hash)
							}
							break
						}
					}
				}
			}
		}
	}
	return run
}

// boundCallID keeps a tool call ID that is a short identifier; anything
// else (a model may be handed any string) is not recorded.
func boundCallID(id string) string {
	if id == "" || len(id) > 128 {
		return ""
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' || c == ':') {
			return ""
		}
	}
	return id
}

// freshAgentTools are the candidates a run has not counted: those whose
// call ID is not among counted (nor repeated in the request), and those
// without a usable call ID that follow the model's last message. At most
// limit become tool steps; the rest are dropped, and still counted. ids are
// the call IDs the run counts from now on, kept and dropped alike.
func freshAgentTools(candidates []agentToolStep, counted []string, limit int) (tools []agentToolStep, dropped int, ids []string) {
	if len(candidates) == 0 {
		return nil, 0, nil
	}
	seen := make(map[string]bool, len(counted)+len(candidates))
	for _, id := range counted {
		seen[id] = true
	}
	for _, c := range candidates {
		if c.callID == "" {
			if !c.tail {
				continue
			}
		} else if seen[c.callID] {
			continue
		} else {
			seen[c.callID] = true
			ids = append(ids, c.callID)
		}
		if len(tools) >= limit {
			dropped++
			continue
		}
		tools = append(tools, c)
	}
	return tools, dropped, ids
}
