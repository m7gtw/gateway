package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// guardScan walks request text for one request. Block guardrails stop at the
// first finding; mask guardrails rewrite the text in place. Only counts per
// guardrail reach the response header and logs, never the content.
type guardScan struct {
	active  []config.Guardrail
	total   map[string]int
	blocked string
	changed bool
	// monitor counts the findings of mode: monitor guardrails, which
	// never rewrite or stop the text and stay out of total.
	monitor map[string]int
	// collected keeps the text after local masking, for external
	// guardrails: a value masked here never reaches the safety service.
	collected []string
	collect   bool
	// replace, when set, makes the walk put replace[next] in place of each
	// text in order: an extension guardrail's redaction applied to
	// the same fields the scan collected.
	replace []string
	next    int
	// unreadable says the walk met a value nested deeper than it reads;
	// the request is then refused rather than sent on unchecked.
	unreadable bool
	// thirdParty makes the walk read what tools, searches and files
	// returned. The request walk sets it; an answer's own tool results stay
	// values a local guardrail cannot rewrite, so a finding there holds the
	// answer as before.
	thirdParty bool
	// notText says the walk met input that is not text at all (embeddings
	// given as token IDs): nothing in it can be read, so an enforcing
	// guardrail refuses the request instead of sending it unchecked.
	notText bool
	// vault, when set, is where the request's reversible masks keep the
	// values they replace (guardrail_reversible.go); without it they mask
	// for good, like any other.
	vault *placeholderVault
	// rewrite, when set, replaces the guardrails: every text the walk
	// visits becomes what it returns. Reversible masking walks with it, to
	// put values back in an answer and to mask known values in a request.
	rewrite func(string) string
}

// inputInspected says whether the input stage reads the request text of an
// operation (walkGuardedInput). Moderation is left out on purpose: it is
// the guardrail, and checking it with itself would loop. OCR reads a
// document (a PDF or an image), not text, and is inspected at the output
// stage; a realtime session is refused instead (refuseUninspectedOutput).
func inputInspected(capability string) bool {
	switch capability {
	case "chat", "messages", "responses", "interactions", "generate_content",
		"embeddings", "images", "image_edits", "audio_speech", "audio_transcriptions", "video", "rerank",
		"decisions", "systemone", "gemini_decisions",
		// Calls to an agent or an MCP tool (guardrail_agents.go).
		"a2a", "ag_ui", "mcp_call":
		return true
	}
	return false
}

// guardedOperation says whether a guardrail can run on an operation at
// either stage, so a key may add one to it per request (request_guardrails).
func guardedOperation(capability string) bool {
	return inputInspected(capability) || capability == "ocr"
}

func (g *guardScan) text(in string) string {
	if g.rewrite != nil {
		out := g.rewrite(in)
		g.changed = g.changed || out != in
		return out
	}
	if g.replace != nil {
		g.next++
		if g.next <= len(g.replace) {
			return g.replace[g.next-1]
		}
		return in
	}
	out := g.localText(in)
	if g.collect && g.blocked == "" {
		g.collected = append(g.collected, out)
	}
	return out
}

func (g *guardScan) localText(in string) string {
	for _, rail := range g.active {
		out, hits := railScan(rail, in, g.vault)
		n := 0
		for _, v := range hits {
			n += v
		}
		if n == 0 {
			continue
		}
		if rail.Monitor() {
			if g.monitor == nil {
				g.monitor = map[string]int{}
			}
			g.monitor[rail.ID] += n
			continue
		}
		g.total[rail.ID] += n
		if rail.Mode == "block" {
			g.blocked = rail.ID
			return in
		}
		in, g.changed = out, true
	}
	return in
}

// content handles a string or an array of typed parts whose text lives in
// "text" (chat "text", Anthropic "text", Responses "input_text"), and the
// parts that carry text a third party wrote: a tool's result, a search
// result, a document. That is where an indirect prompt injection arrives.
func (g *guardScan) content(raw json.RawMessage) json.RawMessage {
	// A null content (an assistant turn that only calls tools) carries no
	// text and stays null: a rewrite must not turn it into "".
	if strings.TrimSpace(string(raw)) == "null" {
		return raw
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		out, _ := json.Marshal(g.text(text))
		return out
	}
	var parts []map[string]json.RawMessage
	if json.Unmarshal(raw, &parts) != nil {
		return raw
	}
	for _, p := range parts {
		var kind, value string
		if json.Unmarshal(p["type"], &kind) != nil {
			continue
		}
		if g.thirdParty && thirdPartyPart(kind) {
			// The part is walked as the object it is, so its texts are
			// visited in one fixed order on every pass.
			whole, _ := json.Marshal(p)
			var walked map[string]json.RawMessage
			if json.Unmarshal(g.toolText(whole, 0), &walked) == nil {
				for name, member := range walked {
					p[name] = member
				}
			}
			if g.blocked != "" || g.unreadable {
				return raw
			}
			continue
		}
		if (kind != "text" && kind != "input_text" && kind != "output_text") || json.Unmarshal(p["text"], &value) != nil {
			continue
		}
		p["text"], _ = json.Marshal(g.text(value))
		if g.blocked != "" {
			return raw
		}
	}
	out, _ := json.Marshal(parts)
	return out
}

// thirdPartyPart says whether a content part holds what a tool, a search or
// a file returned: Anthropic's tool_result and every hosted tool's
// *_tool_result (MCP, web fetch, web search, code execution), a search
// result and a document.
func thirdPartyPart(kind string) bool {
	return kind == "tool_result" || kind == "search_result" || kind == "document" || strings.HasSuffix(kind, "_tool_result")
}

// notToolText names the members of a tool's result that are never text to
// inspect: identifiers, types, addresses, and the carriers of binary or
// sealed data. Rewriting one would break the request, and none is read by a
// model as prose.
var notToolText = map[string]bool{
	"type": true, "id": true, "tool_use_id": true, "call_id": true, "name": true, "server_label": true, "status": true,
	"media_type": true, "url": true, "image_url": true, "file_id": true, "file_url": true, "file_data": true, "filename": true,
	"container_id": true, "encrypted_content": true, "encrypted_index": true, "signature": true, "cache_control": true,
	// A tool's schema is a contract the model reads as structure: an enum
	// or default rewritten by a mask would change what the tool accepts.
	"input_schema": true, "parameters": true, "annotations": true,
}

// toolResultDepth bounds the walk of a tool's result. No API nests one this
// deep; a deeper value is refused rather than sent on unread.
const toolResultDepth = 12

// toolText passes every text of a tool's result through the scan, in the
// order a decoder with sorted keys visits them: a string, the strings of a
// list, and the members of an object other than notToolText. An object's
// "data" is text only when the object says so (a document source of type
// "text"): otherwise it is base64. Member names never change.
func (g *guardScan) toolText(raw json.RawMessage, depth int) json.RawMessage {
	if g.blocked != "" || g.unreadable {
		return raw
	}
	if depth > toolResultDepth {
		g.unreadable = true
		return raw
	}
	// A null member (no error, no logs, no title) is not an empty text: it
	// stays null, or a rewrite would send the provider another type.
	if strings.TrimSpace(string(raw)) == "null" {
		return raw
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		out, _ := json.Marshal(g.text(text))
		return out
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) == nil {
		for i := range list {
			list[i] = g.toolText(list[i], depth+1)
		}
		out, _ := json.Marshal(list)
		return out
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil || object == nil {
		return raw
	}
	var kind string
	_ = json.Unmarshal(object["type"], &kind)
	names := make([]string, 0, len(object))
	for name := range object {
		if notToolText[name] || strings.HasPrefix(name, "encrypted_") || (name == "data" && kind != "text") {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		object[name] = g.toolText(object[name], depth+1)
	}
	out, _ := json.Marshal(object)
	return out
}

// toolOutputMembers are the members of a Responses item that carry what a
// tool returned: the output of a function, shell or MCP call, an MCP call's
// error, the logs of the code interpreter, the passages of a file search and
// the tool descriptions an MCP server lists.
var toolOutputMembers = []string{"error", "output", "outputs", "results", "tools"}

// messages handles an array of objects that carry "content", and the
// Responses items that carry a tool's text in other members. A generated
// image is base64 in "result" and is not text.
func (g *guardScan) messages(raw json.RawMessage) (json.RawMessage, bool) {
	var items []map[string]json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return raw, false
	}
	for _, m := range items {
		if c, ok := m["content"]; ok {
			m["content"] = g.content(c)
			if g.blocked != "" || g.unreadable {
				return raw, true
			}
		}
		for _, name := range toolOutputMembers {
			if member, ok := m[name]; ok && g.thirdParty {
				m[name] = g.toolText(member, 1)
				if g.blocked != "" || g.unreadable {
					return raw, true
				}
			}
		}
	}
	out, _ := json.Marshal(items)
	return out, true
}

func (s *Server) applyChatGuardrails(w http.ResponseWriter, r *http.Request, alias string, body map[string]json.RawMessage, precheck guardrailQuotaPrecheck) bool {
	return s.applyInputGuardrails(w, r, []string{alias}, "chat", body, precheck)
}

// applyGuardrailsTo runs every input guardrail of any of the aliases once.
// Content stored for later turns (conversation items) can reach
// the model through any alias that serves it, so all of their rules apply.
func (s *Server) applyGuardrailsTo(w http.ResponseWriter, r *http.Request, aliases []string, capability string, body map[string]json.RawMessage) bool {
	return s.applyInputGuardrails(w, r, aliases, capability, body, nil)
}

// applyInputGuardrails is applyGuardrailsTo for a request whose quota
// admission follows the guardrails: precheck, when set, runs once right
// before the first moderation check, enforcing or monitor, so
// a request the admission is certain to refuse does not pay for one.
// Local guardrails run first and keep their answer; the precheck's 429
// comes before the moderation verdict, and before the provider checks
// listed after the first moderation guardrail.
func (s *Server) applyInputGuardrails(w http.ResponseWriter, r *http.Request, aliases []string, capability string, body map[string]json.RawMessage, precheck guardrailQuotaPrecheck) bool {
	// The content tap gets the body the stage let through: only
	// a request that passed has a sent view, and the body is encoded only
	// for a request whose record keeps one.
	if !s.runInputGuardrails(w, r, aliases, capability, body, precheck) {
		return false
	}
	s.notePromptLeak(r, aliases, capability, body)
	if body != nil {
		noteSentView(r, capability, body)
		// The shape of the conversation, without its text, for the request
		// span (span_structural_items).
		s.noteStructure(r, capability, body)
		// The coding-agent run the request belongs to (agent_recognition).
		s.noteAgentRun(r, capability, body)
	}
	return true
}

// runInputGuardrails is the input stage itself.
func (s *Server) runInputGuardrails(w http.ResponseWriter, r *http.Request, aliases []string, capability string, body map[string]json.RawMessage, precheck guardrailQuotaPrecheck) bool {
	if providerBatchReplay(r) {
		// The input guardrails of a provider batch line ran when it was
		// staged: what the provider ran is what they let through.
		return true
	}
	c := s.current(r)
	// Guardrails a key adds to this request are admitted or
	// refused before anything runs.
	if guardedOperation(capability) && !s.admitRequestGuardrails(w, r, c, aliases) {
		return false
	}
	// Only these operations carry inspected text; deciding first keeps a
	// monitor's sample draw for requests it can evaluate.
	if !c.Features["guardrails"] || body == nil || !inputInspected(capability) {
		return true
	}
	scan := &guardScan{total: map[string]int{}}
	var external, monitored []config.Guardrail
	runs := s.policyFilter(r, c, aliases)
	for _, g := range s.guardrailOrder(r, c, aliases) {
		if slices.ContainsFunc(aliases, g.AppliesTo) && g.RunsAt("input") && runs(g) && s.guardrailSampled(g) {
			switch {
			case g.Provider != nil && g.Monitor():
				monitored = append(monitored, g)
			case g.Provider != nil:
				external = append(external, g)
			default:
				scan.active = append(scan.active, g)
			}
		}
	}
	if len(scan.active)+len(external)+len(monitored) == 0 {
		return true
	}
	scan.collect = len(external)+len(monitored) > 0
	// A reversible mask writes placeholders the answer is restored from,
	// where this request's answer can be restored.
	if reversibleAmong(scan.active, external) {
		scan.vault = s.reversibleVault(r, c, capability, body)
	}
	// The local guardrails run in one scan of the text and share its time;
	// each provider check below is timed on its own.
	spanGuardrailMark(r)
	rewritten, ok := walkGuardedInput(capability, body, scan)
	if ok && scan.notText {
		return s.notTextInput(w, r, scan.active, external, monitored)
	}
	if !ok {
		if agentCapability(capability) {
			problem(w, 400, "invalid_request", agentUnreadable(capability))
			return false
		}
		if capability == "generate_content" && !scan.unreadable {
			problem(w, 400, "invalid_request", "contents and systemInstruction must be objects whose parts the guardrails can read")
			return false
		}
		if scan.unreadable && capability != "interactions" {
			nested := "a tool result is nested deeper than the guardrails can read"
			if capability != "chat" && capability != "messages" && capability != "responses" && capability != "generate_content" {
				nested = "a request value is nested deeper than the guardrails can read"
			}
			problem(w, 400, "invalid_request", nested)
			return false
		}
		if capability == "interactions" {
			problem(w, 400, "invalid_request", "input must be a string or a list of content blocks and turns the guardrails can read")
			return false
		}
		problem(w, 400, "invalid_request", "messages must be an array of objects")
		return false
	}
	// The assistant's own tool calls in the history, for the guardrails
	// that read them (tool_calls; guardrail_tool_calls).
	if scan.blocked == "" && guardToolCalls(c) {
		historyToolCalls(capability, rewritten, scan)
	}
	// The request event lists what each guardrail did: IDs, stage,
	// outcome and finding counts, never the matched text.
	for _, g := range scan.active {
		if g.Monitor() {
			outcome := ""
			if scan.blocked != "" && scan.monitor[g.ID] == 0 {
				outcome = "incomplete"
			}
			s.recordMonitor(r, g, "input", outcome, scan.monitor[g.ID])
			continue
		}
		outcome := "passed"
		switch {
		case g.ID == scan.blocked:
			outcome = "blocked"
		case scan.total[g.ID] > 0:
			outcome = "masked"
		case scan.blocked != "":
			// Another guardrail blocked first; the scan may have stopped
			// before this one saw all of the text.
			outcome = "incomplete"
		}
		noteGuardrail(r, g.ID, "input", outcome, scan.total[g.ID])
	}
	if scan.blocked != "" {
		s.guardrailBlocked(w, r, scan.blocked, scan.total)
		return false
	}
	// A monitor that never ran because an enforcing check refused the
	// request first is recorded as incomplete.
	stopped := func() {
		for _, g := range monitored {
			noteGuardrail(r, g.ID, "input", "incomplete", 0)
		}
	}
	// refusedForQuota runs the precheck before g when g is the first
	// moderation check. The margin covers every provider check of this
	// stage (each guardrail's timeout, plus the usage record of an internal
	// call) and the admission itself, with room to spare.
	refusedForQuota := func(g config.Guardrail) bool {
		if precheck == nil || g.Provider == nil || g.Provider.Type != "moderation" {
			return false
		}
		margin := 5 * time.Second
		for _, rail := range append(append([]config.Guardrail{}, external...), monitored...) {
			margin += rail.Provider.CheckTimeout() + 2*time.Second
		}
		refused := !precheck(margin)
		precheck = nil
		return refused
	}
	// Extension guardrails run before the external services, so a
	// redaction reaches none of them.
	external, ok = s.applyExtensionInput(w, r, aliases, capability, body, rewritten, scan, external)
	if !ok {
		stopped()
		return false
	}
	// Only a request with provider checks pays for what follows.
	if len(external) > 0 {
		// callFor is what a provider check may know about the request. The
		// alias reported to the guardrail is the first of the request's aliases
		// it covers; content for several (conversation items) names one.
		callFor := func(g config.Guardrail) guardCall {
			call := guardCall{requestID: requestIDOf(r), traceID: telemetry.FromContext(r.Context()).TraceID}
			if i := slices.IndexFunc(aliases, g.AppliesTo); i >= 0 {
				call.alias = aliases[i]
			}
			if u := usageFor(r); u != nil {
				call.caller, call.team, call.endUser = u.caller, u.team, u.endUser
			}
			return call
		}
		// settle acts on one check's verdict and records its outcome. It
		// reports whether the verdict refused the request; the response is then
		// written.
		settle := func(g config.Guardrail, n int, redaction genericVerdict, err error) bool {
			if err != nil {
				cause := errors.New(upstreamCause(err))
				if g.Provider.FailureMode() != "allow" || errors.Is(err, errGuardrailCheckPanicked) || clientCanceled(r.Context()) || stoppedByPanic(r.Context()) {
					noteGuardrail(r, g.ID, "input", "unavailable", 0)
					stopped()
					s.failAs(w, r, "guardrail_provider_failed", 503, "guardrail_unavailable", "A required guardrail could not check the request", cause, slog.String("guardrail", g.ID), slog.String("stage", "input"))
					return true
				}
				s.log.WarnContext(r.Context(), "guardrail_provider_failed", "guardrail", g.ID, "stage", "input", "error", cause)
				noteGuardrail(r, g.ID, "input", "error_allowed", 0)
				return false
			}
			if n > 0 {
				scan.total[g.ID] += n
				noteGuardrail(r, g.ID, "input", "blocked", scan.total[g.ID])
				stopped()
				s.guardrailBlocked(w, r, g.ID, scan.total)
				return true
			}
			if redaction.changed > 0 {
				// The service's texts replace the request text;
				// the next checks and the provider see the redacted text.
				if !replaceInputTexts(capability, body, rewritten, scan, redaction.texts) {
					noteGuardrail(r, g.ID, "input", "unavailable", 0)
					stopped()
					s.failAs(w, r, "guardrail_provider_failed", 503, "guardrail_unavailable", "A required guardrail could not check the request", errGenericRedaction, slog.String("guardrail", g.ID), slog.String("stage", "input"))
					return true
				}
				scan.total[g.ID] += redaction.findings
				noteGuardrail(r, g.ID, "input", "masked", redaction.findings)
				s.log.InfoContext(r.Context(), "guardrail_redaction_applied", "request_id", requestIDOf(r), "guardrail_id", g.ID, "stage", "input", "texts_changed", redaction.changed, "texts_checked", len(redaction.texts))
				return false
			}
			noteGuardrail(r, g.ID, "input", "passed", 0)
			return false
		}
		together := c.Features[config.ConcurrentChecksFlag]
		for i := 0; i < len(external); {
			// With guardrail_concurrent_checks the checks that only block are
			// made together (checkTogether); otherwise, and for a check that
			// rewrites the text, one at a time in the declared order.
			group := external[i : i+blockRun(external[i:], together)]
			for _, g := range group {
				if refusedForQuota(g) {
					// Nothing of this run was sent yet, nor of what follows it.
					for _, unchecked := range external[i:] {
						noteGuardrail(r, unchecked.ID, "input", "incomplete", 0)
					}
					stopped()
					return false
				}
			}
			i += len(group)
			// Each check's span runs from here to its verdict.
			spanGuardrailMark(r)
			if len(group) > 1 {
				refused := false
				settled := s.checkTogether(r.Context(), group, scan.collected, callFor, func(k, n int, _ []string, err error) bool {
					refused = settle(group[k], n, genericVerdict{}, err)
					return refused
				})
				if refused {
					// The checks the refusal cut short never gave a verdict.
					for k, g := range group {
						if !settled[k] {
							noteGuardrail(r, g.ID, "input", "incomplete", 0)
						}
					}
					return false
				}
				continue
			}
			g := group[0]
			var n int
			var err error
			var redaction genericVerdict
			switch {
			case g.MasksWithProvider():
				var masked presidioMasked
				var placeholder func(entity, found string) string
				if g.Reversible && scan.vault != nil {
					placeholder = scan.vault.placeholder
				}
				masked, err = s.presidioMask(r.Context(), g, scan.collected, scan.vault, placeholder)
				redaction = masked.verdict()
			case g.Provider.Type == "generic_api" && g.Provider.ApplyRedactions:
				redaction, err = s.genericRedactions(r.Context(), g, scan.collected, callFor(g))
				if redaction.blocked {
					n = 1
				}
			default:
				n, err = s.checkSafety(r.Context(), g, scan.collected, callFor(g))
			}
			if settle(g, n, redaction, err) {
				return false
			}
		}
	}
	for _, g := range monitored {
		if refusedForQuota(g) {
			stopped()
			return false
		}
	}
	s.runMonitoredChecks(r, monitored, scan.collected, aliases, "input")
	for id, n := range scan.total {
		s.metrics.Guardrail(id, "masked", n)
	}
	if len(scan.total) > 0 {
		w.Header().Set("X-Gateway-Guardrails", guardrailSummary(scan.total))
		s.log.InfoContext(r.Context(), "guardrail_applied", "request_id", requestIDOf(r), "findings", guardrailSummary(scan.total))
	}
	if scan.vault != nil && scan.vault.size() > 0 {
		// A value the vault holds leaves as its placeholder wherever else
		// the request says it, and the answer to this request is restored
		// on its way to the client.
		maskKnownInput(capability, body, rewritten, scan)
		usageFor(r).answer.restoreWith(scan.vault, restoredDialect(r))
	}
	if scan.changed {
		for key, value := range rewritten {
			body[key] = value
		}
	}
	return true
}

// walkGuardedInput passes every inspected text of the request through scan,
// in a fixed order, and returns the rewritten fields. ok is false for a
// Chat Completions body whose messages is not an array of objects.
func walkGuardedInput(capability string, body map[string]json.RawMessage, scan *guardScan) (map[string]json.RawMessage, bool) {
	rewritten := map[string]json.RawMessage{}
	scan.thirdParty = true
	defer func() { scan.thirdParty = false }()
	switch capability {
	case "chat":
		out, ok := scan.messages(body["messages"])
		if !ok {
			return nil, false
		}
		rewritten["messages"] = out
	case "messages":
		if raw, ok := body["system"]; ok {
			rewritten["system"] = scan.content(raw)
		}
		if scan.blocked == "" {
			if out, ok := scan.messages(body["messages"]); ok {
				rewritten["messages"] = out
			}
		}
	case "interactions":
		// The Interactions API: the system instruction, then every
		// text of the input in order, tool results included.
		if raw, ok := body["system_instruction"]; ok && responseFieldPresent(raw) {
			// Documented as a string; any other shape is checked string
			// by string rather than let through.
			rewritten["system_instruction"] = scan.strings(raw, 0)
		}
		if raw, ok := body["input"]; ok && scan.blocked == "" {
			out, known := scan.interactionInput(raw, 0)
			if !known {
				return nil, false
			}
			rewritten["input"] = out
		}
		if scan.unreadable {
			return nil, false
		}
	case "responses":
		if raw, ok := body["instructions"]; ok {
			rewritten["instructions"] = scan.content(raw)
		}
		if raw, ok := body["input"]; ok && scan.blocked == "" {
			if out, isList := scan.messages(raw); isList {
				rewritten["input"] = out
			} else {
				rewritten["input"] = scan.content(raw)
			}
		}
	case "generate_content":
		// Native Gemini: the system instruction, then every part of
		// every turn. Gemini reads its JSON members in either spelling, so
		// both are walked.
		for _, name := range []string{"systemInstruction", "system_instruction"} {
			if raw, ok := body[name]; ok && responseFieldPresent(raw) && scan.blocked == "" {
				out, known := scan.geminiContent(raw)
				if !known {
					return nil, false
				}
				rewritten[name] = out
			}
		}
		if raw, ok := body["contents"]; ok && scan.blocked == "" {
			var contents []json.RawMessage
			if json.Unmarshal(raw, &contents) != nil {
				return nil, false
			}
			for i := range contents {
				out, known := scan.geminiContent(contents[i])
				if !known {
					return nil, false
				}
				contents[i] = out
				if scan.blocked != "" || scan.unreadable {
					break
				}
			}
			rewritten["contents"], _ = json.Marshal(contents)
		}
	case "embeddings":
		// A string or a list of strings is text; token IDs (a list of
		// integers, or of lists of them) are not, and nothing reads them.
		if raw, ok := body["input"]; ok && responseFieldPresent(raw) {
			if !embeddingText(raw) {
				scan.notText = true
				break
			}
			rewritten["input"] = scan.fieldTexts(raw, 0)
		}
	case "images", "image_edits", "audio_transcriptions":
		// The prompt; a transcription's prompt is the text that guides it.
		scan.fields(body, rewritten, "prompt")
	case "video":
		// prompt (the OpenAI shape) and promptText (Runway's).
		scan.fields(body, rewritten, "prompt", "promptText")
	case "audio_speech":
		scan.fields(body, rewritten, "input", "instructions")
	case "rerank":
		// The documents are client text sent to the provider as well as the
		// query, so both are read: a document is where an injection or a
		// leaked value travels. An object document is read string by string.
		scan.fields(body, rewritten, "query", "documents")
	case "decisions", "gemini_decisions":
		for _, name := range []string{"input", "questions"} {
			if raw, ok := body[name]; ok && scan.blocked == "" {
				rewritten[name] = scan.decisionTexts(raw, 0)
			}
		}
	case "systemone":
		// The state is the caller's data in any shape: every string of it.
		scan.fields(body, rewritten, "state")
		if raw, ok := body["questions"]; ok && scan.blocked == "" {
			rewritten["questions"] = scan.decisionTexts(raw, 0)
		}
	case "a2a", "ag_ui", "mcp_call":
		// Calls to an agent or an MCP tool (guardrail_agents.go).
		if !scan.agentInput(capability, body, rewritten) {
			return nil, false
		}
	}
	if scan.unreadable {
		return nil, false
	}
	return rewritten, true
}

// fields passes the named members of body, each in any JSON shape, through
// the scan in order (fieldTexts), into rewritten.
func (g *guardScan) fields(body, rewritten map[string]json.RawMessage, names ...string) {
	for _, name := range names {
		if raw, ok := body[name]; ok && responseFieldPresent(raw) && g.blocked == "" {
			rewritten[name] = g.fieldTexts(raw, 0)
		}
	}
}

// fieldTexts passes every string of a request value through the scan, in
// the order a decoder with sorted keys visits them. Member names, numbers,
// booleans and null stay as sent.
func (g *guardScan) fieldTexts(raw json.RawMessage, depth int) json.RawMessage {
	if g.blocked != "" || g.unreadable || !responseFieldPresent(raw) {
		return raw
	}
	if depth > 16 {
		g.unreadable = true
		return raw
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		out, _ := json.Marshal(g.text(text))
		return out
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) == nil {
		for i := range list {
			list[i] = g.fieldTexts(list[i], depth+1)
		}
		out, _ := json.Marshal(list)
		return out
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil || object == nil {
		return raw
	}
	names := make([]string, 0, len(object))
	for name := range object {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		object[name] = g.fieldTexts(object[name], depth+1)
	}
	out, _ := json.Marshal(object)
	return out
}

// memberTexts passes one member of each object of a list through the scan
// (a transcript's segments or words, an OCR page's images). Other members,
// and a value that is not a list of objects, stay as sent.
func (g *guardScan) memberTexts(raw json.RawMessage, member string) json.RawMessage {
	var items []map[string]json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return raw
	}
	for _, item := range items {
		if value, ok := item[member]; ok && g.blocked == "" {
			item[member] = g.fieldTexts(value, 0)
		}
	}
	out, _ := json.Marshal(items)
	return out
}

// embeddingText says whether an embeddings input is text: a string, or a
// list of strings or objects. A number or a nested list is a token ID.
func embeddingText(raw json.RawMessage) bool {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return true
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) != nil {
		return false
	}
	for _, item := range list {
		if trimmed := strings.TrimSpace(string(item)); trimmed == "" || (trimmed[0] != '"' && trimmed[0] != '{') {
			return false
		}
	}
	return true
}

// decisionStructure names the members of a decision request that are not
// text a model reads: identifiers, roles and the descriptors of media.
var decisionStructure = map[string]bool{"type": true, "role": true, "name": true, "id": true, "mime_type": true, "media_type": true,
	"resolution": true, "detail": true, "format": true, "uri": true, "url": true, "image_url": true, "file_id": true, "file_url": true, "file_data": true}

// decisionTexts passes the texts of a decision request's input or questions
// through the scan: plain strings, text blocks and parts, instructions,
// choice values and level labels, every string of structured data (an
// input_json part's data, a question's criteria). Media blocks keep their
// data and addresses, which are not text.
func (g *guardScan) decisionTexts(raw json.RawMessage, depth int) json.RawMessage {
	if g.blocked != "" || g.unreadable || !responseFieldPresent(raw) {
		return raw
	}
	if depth > 16 {
		g.unreadable = true
		return raw
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) == nil {
		for i := range list {
			list[i] = g.decisionTexts(list[i], depth+1)
		}
		out, _ := json.Marshal(list)
		return out
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil || object == nil {
		return g.fieldTexts(raw, depth)
	}
	kind := stringField(object, "type")
	names := make([]string, 0, len(object))
	for name := range object {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		switch {
		case decisionStructure[name], name == "data" && kind != "text" && kind != "input_json":
		case name == "data" || name == "criteria":
			object[name] = g.fieldTexts(object[name], depth+1)
		default:
			object[name] = g.decisionTexts(object[name], depth+1)
		}
	}
	out, _ := json.Marshal(object)
	return out
}

// geminiContent passes the texts of one Gemini content (a turn or the system
// instruction) through the scan: each part's text, and the string leaves of
// what a function or the code executor returned, like a tool's result
// elsewhere. Inline and file data, function calls and code the model wrote
// stay as sent. ok is false for a content that is not an object or whose
// parts are not a list of objects.
func (g *guardScan) geminiContent(raw json.RawMessage) (json.RawMessage, bool) {
	var content map[string]json.RawMessage
	if json.Unmarshal(raw, &content) != nil || content == nil {
		return raw, false
	}
	if !responseFieldPresent(content["parts"]) {
		return raw, true
	}
	var parts []map[string]json.RawMessage
	if json.Unmarshal(content["parts"], &parts) != nil {
		return raw, false
	}
	for _, p := range parts {
		if p == nil {
			return raw, false
		}
		if text, ok := p["text"]; ok && responseFieldPresent(text) {
			var value string
			if json.Unmarshal(text, &value) != nil {
				return raw, false
			}
			p["text"], _ = json.Marshal(g.text(value))
		}
		for _, name := range []string{"functionResponse", "function_response", "codeExecutionResult", "code_execution_result"} {
			result, ok := p[name]
			if !ok || !responseFieldPresent(result) {
				continue
			}
			var fields map[string]json.RawMessage
			if json.Unmarshal(result, &fields) != nil || fields == nil {
				return raw, false
			}
			// A function's response object, or the executor's output.
			for _, member := range []string{"response", "output"} {
				if value, ok := fields[member]; ok {
					fields[member] = g.toolText(value, 1)
				}
			}
			p[name], _ = json.Marshal(fields)
		}
		if g.blocked != "" || g.unreadable {
			return raw, true
		}
	}
	content["parts"], _ = json.Marshal(parts)
	out, _ := json.Marshal(content)
	return out, true
}

// notTextInput answers a request whose input the walk found to be no text
// at all (embeddings given as token IDs). An enforcing guardrail cannot
// vouch for what it cannot read, so the request is refused before
// dispatch; monitors alone let it through and record that they could not
// evaluate it. It returns false when it answered.
func (s *Server) notTextInput(w http.ResponseWriter, r *http.Request, local, external, monitored []config.Guardrail) bool {
	id := ""
	if i := slices.IndexFunc(local, func(g config.Guardrail) bool { return !g.Monitor() }); i >= 0 {
		id = local[i].ID
	} else if len(external) > 0 {
		id = external[0].ID
	}
	if id != "" {
		s.log.InfoContext(r.Context(), "guardrail_input_uninspectable", "request_id", requestIDOf(r), "guardrail_id", id, "reason", "token_ids")
		problem(w, 400, "guardrail_input_unsupported", "Guardrail "+id+" checks request text: an input given as token IDs cannot be read; send the input as text")
		return false
	}
	for _, g := range local {
		s.recordMonitor(r, g, "input", "incomplete", 0)
	}
	for _, g := range monitored {
		noteGuardrail(r, g.ID, "input", "incomplete", 0)
	}
	return true
}

func guardrailSummary(total map[string]int) string {
	ids := make([]string, 0, len(total))
	for id := range total {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, id+"="+strconv.Itoa(total[id]))
	}
	return strings.Join(parts, ",")
}

func (s *Server) guardrailBlocked(w http.ResponseWriter, r *http.Request, id string, total map[string]int) {
	model := ""
	if u := usageFor(r); u != nil {
		model = u.model
	}
	s.recordAlertEvent(s.current(r), "guardrail_blocked", id, map[string]string{"model": model}, time.Minute)
	w.Header().Set("X-Gateway-Guardrails", guardrailSummary(total))
	s.metrics.Guardrail(id, "blocked", total[id])
	s.log.InfoContext(r.Context(), "guardrail_blocked", "request_id", requestIDOf(r), "guardrail_id", id)
	problem(w, 400, "guardrail_blocked", "Request blocked by guardrail "+id)
}

func (s *Server) guardrailsReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	c := s.current(r)
	if !c.Features["guardrails"] || (write && !c.Features["guardrail_management"]) {
		problem(w, 404, "feature_disabled", "Guardrails are disabled")
		return false
	}
	if write && s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Control storage unavailable", errNoStorage)
		return false
	}
	return true
}

func (s *Server) listGuardrails(w http.ResponseWriter, r *http.Request) {
	if !s.guardrailsReady(w, r, false) {
		return
	}
	s.controlMu.Lock()
	c, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	type view struct {
		config.Guardrail
		Declared bool `json:"declared"`
	}
	items := make([]view, 0, len(c.Guardrails))
	for _, g := range c.Guardrails {
		if g.Source == "" {
			g.Source = "yaml"
		}
		// A YAML guardrail without detectors (an external check, or
		// patterns only) decodes to nil; the contract is an array, and the
		// console editor spreads it.
		if g.Detectors == nil {
			g.Detectors = []string{}
		}
		declared := false
		for _, base := range s.base.Guardrails {
			declared = declared || base.ID == g.ID
		}
		items = append(items, view{Guardrail: g, Declared: declared})
	}
	scope := "Request text of Chat Completions, Anthropic Messages, OpenAI Responses, Gemini Interactions and GenerateContent, token counting, embeddings, image, video and transcription prompts, speech input, rerank query and documents, and decisions; with the output stage, the non-streaming answers of the text routes and GenerateContent, transcripts and OCR text"
	if c.Features["guardrail_streaming"] {
		scope += ", and the streamed answers of Chat Completions, Messages and Responses, in bounded windows"
	}
	scope += "; A2A and AG-UI agent calls and MCP tool calls (agent:<id>, mcp:<server_id>), with the output stage A2A and MCP answers that are not streamed. Realtime sessions, native GenerateContent streams and agent streams are refused on a target with an enforcing guardrail"
	// The boot window settings, read-only here: the console shows
	// them next to each guardrail's stream setting.
	boundary := "bytes"
	if c.GuardrailStreaming.SentenceBoundary() {
		boundary = "sentence"
	}
	streaming := map[string]any{"enabled": c.Features["guardrail_streaming"], "window_bytes": c.GuardrailStreaming.Window(), "holdback_bytes": c.GuardrailStreaming.Holdback(),
		"boundary": boundary, "max_held_bytes": c.GuardrailStreaming.MaxHeld(), "responses_mask": c.Features["guardrail_stream_responses_mask"]}
	detectors := config.GuardrailDetectors()
	if !c.Features[config.SystemPromptLeakFlag] {
		// Offered only with its flag; a guardrail naming it is refused
		// without the flag.
		detectors = slices.DeleteFunc(detectors, func(d string) bool { return d == config.PromptLeakDetector })
	}
	if !c.Features[config.GenericSecretFlag] {
		// The same for the opt-in generic_secret detector.
		detectors = slices.DeleteFunc(detectors, func(d string) bool { return d == config.GenericSecretDetector })
	}
	corekit.WriteJSON(w, 200, map[string]any{"version": version, "data": items, "detectors": detectors, "scope": scope, "guardrail_streaming": streaming, "targets": guardrailAgentTargets(c)})
}

var guardrailFields = map[string]map[string]bool{"version": nil, "guardrail": {"id": true, "name": true, "mode": true, "detectors": true, "patterns": true, "models": true, "stages": true, "provider": true, "refusal": true, "monitor_action": true, "sample_percent": true, "stream": true, "tool_calls": true, "reversible": true, "disabled": true, "default_on": true}}

func (s *Server) modelSet(c *config.Config) map[string]bool {
	models := map[string]bool{}
	for _, m := range c.Models {
		// A guardrail names canonical models; their aliases inherit it.
		if !m.IsAlias() {
			models[m.ID] = true
		}
	}
	// And the agents and MCP servers, as agent:<id> and mcp:<id>.
	return c.GuardrailTargets(models)
}

func (s *Server) upsertGuardrail(w http.ResponseWriter, r *http.Request) {
	if !s.guardrailsReady(w, r, true) {
		return
	}
	var input struct {
		Version   *int64           `json:"version"`
		Guardrail config.Guardrail `json:"guardrail"`
	}
	if !decodeCanonical(w, r, &input, guardrailFields) {
		return
	}
	input.Guardrail.Name = strings.TrimSpace(input.Guardrail.Name)
	input.Guardrail.Source = ""
	if input.Version == nil || input.Guardrail.ID != r.PathValue("id") {
		problem(w, 400, "invalid_guardrail", "Version and matching guardrail ID are required")
		return
	}
	c, err := cloneConfig(s.config.Load())
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	replaced := false
	for i := range c.Guardrails {
		if c.Guardrails[i].ID == input.Guardrail.ID {
			c.Guardrails[i], replaced = input.Guardrail, true
		}
	}
	if !replaced {
		c.Guardrails = append(c.Guardrails, input.Guardrail)
	}
	if err = c.Validate(); err != nil {
		problem(w, 422, "invalid_guardrail", err.Error())
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	version, err := s.store.UpsertGuardrail(ctx, input.Guardrail, *input.Version, requestIDOf(r))
	if !s.guardrailMutation(w, ctx, err) {
		return
	}
	corekit.WriteJSON(w, 200, map[string]any{"version": version, "guardrail": input.Guardrail})
}

func (s *Server) guardrailMutation(w http.ResponseWriter, ctx context.Context, err error) bool {
	switch {
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return false
	case errors.Is(err, store.ErrGuardrailNotFound):
		problem(w, 404, "guardrail_not_found", "No console guardrail override")
		return false
	case err != nil:
		s.failCtx(w, ctx, 503, "storage_unavailable", "Guardrail could not be saved", err)
		return false
	}
	if err = s.RefreshControl(ctx); err != nil {
		s.failCtx(w, ctx, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return false
	}
	return true
}

func (s *Server) deleteGuardrail(w http.ResponseWriter, r *http.Request) {
	if !s.guardrailsReady(w, r, true) {
		return
	}
	var input struct {
		Version *int64 `json:"version"`
	}
	if !decodeCanonical(w, r, &input, map[string]map[string]bool{"version": nil}) {
		return
	}
	if input.Version == nil {
		problem(w, 400, "invalid_version", "Version is required")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	version, err := s.store.DeleteGuardrailOverride(ctx, r.PathValue("id"), *input.Version, requestIDOf(r))
	if !s.guardrailMutation(w, ctx, err) {
		return
	}
	corekit.WriteJSON(w, 200, map[string]any{"version": version})
}

// simulateGuardrail runs a draft guardrail on sample text. Nothing is sent
// upstream, stored or logged; the text stays in this response only.
func (s *Server) simulateGuardrail(w http.ResponseWriter, r *http.Request) {
	if !s.guardrailsReady(w, r, true) {
		return
	}
	var input struct {
		Guardrail config.Guardrail `json:"guardrail"`
		Text      string           `json:"text"`
	}
	fields := map[string]map[string]bool{"text": nil, "guardrail": guardrailFields["guardrail"]}
	if !decodeCanonical(w, r, &input, fields) {
		return
	}
	if len(input.Text) > 8<<10 {
		problem(w, 400, "invalid_request", "Sample text is limited to 8 KiB")
		return
	}
	input.Guardrail.Disabled = false
	c := s.current(r)
	if err := input.Guardrail.Validate(s.modelSet(c)); err != nil {
		problem(w, 422, "invalid_guardrail", err.Error())
		return
	}
	// A draft is held to the same flags as a saved guardrail.
	if err := c.GuardrailDetectorFlags(input.Guardrail); err != nil {
		problem(w, 422, "invalid_guardrail", err.Error())
		return
	}
	out, hits := input.Guardrail.Scan(input.Text)
	blocked := input.Guardrail.Mode == "block" && len(hits) > 0
	outcome := "passed"
	switch {
	case len(hits) == 0:
	case input.Guardrail.Monitor():
		// A monitor changes nothing: the sample comes back as sent.
		outcome, out = input.Guardrail.MonitorOutcome(), input.Text
	case blocked:
		outcome, out = "blocked", ""
	default:
		outcome = "masked"
	}
	w.Header().Set("Cache-Control", "private, no-store")
	corekit.WriteJSON(w, 200, map[string]any{"findings": hits, "blocked": blocked, "output": out, "outcome": outcome})
}

// outputGuardrails lists the guardrails that enforce on answers for an
// alias: mask and block. Monitor guardrails are left out, because
// they never change an answer: they do not enter the semantic cache key,
// refuse a stream or keep a stream out of the cache.
func (s *Server) outputGuardrails(r *http.Request, alias string) []config.Guardrail {
	return s.outputRails(r, alias, false)
}

// answerGuardrails are the guardrails that inspect this answer: the
// enforcing ones and the monitors this request sampled.
func (s *Server) answerGuardrails(r *http.Request, alias string) []config.Guardrail {
	return s.outputRails(r, alias, true)
}

func (s *Server) outputRails(r *http.Request, alias string, monitors bool) []config.Guardrail {
	c := s.current(r)
	if !c.Features["guardrails"] {
		return nil
	}
	var out []config.Guardrail
	runs := s.policyFilter(r, c, []string{alias})
	for _, g := range s.guardrailOrder(r, c, []string{alias}) {
		if !g.AppliesTo(alias) || !g.RunsAt("output") || !runs(g) {
			continue
		}
		if !g.Monitor() || (monitors && s.guardrailSampled(g)) {
			out = append(out, g)
		}
	}
	return promptLeakRails(r, out)
}

// scanAnswerMonitored is scanAnswer that also returns the findings of the
// monitor guardrails among active, which never change the answer.
func scanAnswerMonitored(active []config.Guardrail, capability string, body []byte) ([]byte, string, map[string]int, map[string]int, bool) {
	scan := &guardScan{active: active, total: map[string]int{}, monitor: map[string]int{}}
	out, blocked, total, ok := scanAnswerWith(scan, capability, body)
	return out, blocked, total, scan.monitor, ok
}

func scanAnswerWith(scan *guardScan, capability string, body []byte) ([]byte, string, map[string]int, bool) {
	if capability == "audio_transcriptions_text" {
		// A transcript in text, srt or vtt: the body is one text.
		out := scan.text(string(body))
		switch {
		case scan.blocked != "":
			return nil, scan.blocked, scan.total, true
		case !scan.changed:
			return body, "", scan.total, true
		}
		return []byte(out), "", scan.total, true
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(body, &doc) != nil {
		return body, "", scan.total, false
	}
	switch capability {
	case "a2a", "mcp_call":
		return scanAgentAnswer(scan, capability, doc, body)
	case "audio_transcriptions":
		// The transcript, each segment's text and each word.
		if _, ok := doc["text"]; !ok {
			return body, "", scan.total, false
		}
		doc["text"] = scan.fieldTexts(doc["text"], 0)
		for _, list := range [][2]string{{"segments", "text"}, {"words", "word"}} {
			if raw, ok := doc[list[0]]; ok && scan.blocked == "" {
				doc[list[0]] = scan.memberTexts(raw, list[1])
			}
		}
		return finishAnswer(scan, doc, body)
	case "ocr":
		// Every page's markdown and image annotation, and the document's
		// annotation.
		var pages []map[string]json.RawMessage
		if json.Unmarshal(doc["pages"], &pages) != nil {
			return body, "", scan.total, false
		}
		for _, page := range pages {
			if page == nil || scan.blocked != "" {
				continue
			}
			if raw, ok := page["markdown"]; ok {
				page["markdown"] = scan.fieldTexts(raw, 0)
			}
			if raw, ok := page["images"]; ok && scan.blocked == "" {
				page["images"] = scan.memberTexts(raw, "image_annotation")
			}
		}
		doc["pages"], _ = json.Marshal(pages)
		if raw, ok := doc["document_annotation"]; ok && scan.blocked == "" {
			doc["document_annotation"] = scan.fieldTexts(raw, 0)
		}
		return finishAnswer(scan, doc, body)
	case "generate_content":
		// The text of every candidate's parts; a thought summary is read
		// by the external checks only (answerTexts).
		var candidates []map[string]json.RawMessage
		if raw, ok := doc["candidates"]; ok && json.Unmarshal(raw, &candidates) != nil {
			return body, "", scan.total, false
		}
		for _, candidate := range candidates {
			var content map[string]json.RawMessage
			if candidate == nil || scan.blocked != "" || json.Unmarshal(candidate["content"], &content) != nil || content == nil {
				continue
			}
			var parts []map[string]json.RawMessage
			if json.Unmarshal(content["parts"], &parts) != nil {
				continue
			}
			for _, part := range parts {
				if raw, ok := part["text"]; ok && part != nil && !jsonTrue(part["thought"]) && scan.blocked == "" {
					part["text"] = scan.fieldTexts(raw, 0)
				}
			}
			content["parts"], _ = json.Marshal(parts)
			candidate["content"], _ = json.Marshal(content)
		}
		if candidates != nil {
			doc["candidates"], _ = json.Marshal(candidates)
		}
		return finishAnswer(scan, doc, body)
	case "interactions":
		// The text of every model_output step.
		var steps []map[string]json.RawMessage
		if json.Unmarshal(doc["steps"], &steps) != nil {
			return body, "", scan.total, false
		}
		for _, step := range steps {
			if stringField(step, "type") != "model_output" {
				continue
			}
			if raw, ok := step["content"]; ok {
				step["content"] = scan.content(raw)
				if scan.blocked != "" {
					break
				}
			}
		}
		doc["steps"], _ = json.Marshal(steps)
		return finishAnswer(scan, doc, body)
	case "messages":
		raw, ok := doc["content"]
		if !ok {
			return body, "", scan.total, false
		}
		doc["content"] = scan.content(raw)
		return finishAnswer(scan, doc, body)
	case "responses":
		raw, ok := doc["output"]
		if !ok {
			return body, "", scan.total, false
		}
		out, isList := scan.messages(raw)
		if !isList {
			return body, "", scan.total, false
		}
		doc["output"] = out
		return finishAnswer(scan, doc, body)
	}
	var choices []map[string]json.RawMessage
	if json.Unmarshal(doc["choices"], &choices) != nil {
		return body, "", scan.total, false
	}
	for _, choice := range choices {
		var message map[string]json.RawMessage
		if json.Unmarshal(choice["message"], &message) != nil {
			continue
		}
		if raw, ok := message["content"]; ok {
			message["content"] = scan.content(raw)
			if scan.blocked != "" {
				return nil, scan.blocked, scan.total, true
			}
		}
		choice["message"], _ = json.Marshal(message)
	}
	if !scan.changed {
		return body, "", scan.total, true
	}
	doc["choices"], _ = json.Marshal(choices)
	out, err := json.Marshal(doc)
	if err != nil {
		return body, "", scan.total, false
	}
	return out, "", scan.total, true
}

func finishAnswer(scan *guardScan, doc map[string]json.RawMessage, original []byte) ([]byte, string, map[string]int, bool) {
	if scan.blocked != "" {
		return nil, scan.blocked, scan.total, true
	}
	if !scan.changed {
		return original, "", scan.total, true
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return original, "", scan.total, false
	}
	return out, "", scan.total, true
}

// policyFilter applies guardrail policies for the request's team
// and key: a guardrail runs when it is active for any of the aliases the
// request touches. Without the flag only default_on decides.
func (s *Server) policyFilter(r *http.Request, c *config.Config, aliases []string) func(config.Guardrail) bool {
	added := s.requestAddedGuardrails(r, c, aliases)
	base := s.basePolicyFilter(r, c, aliases)
	// A judge's own model call (an evaluator, an experiment or a judge
	// guardrail) is never checked by a judge guardrail: a
	// guardrail on the judge's alias would otherwise call itself.
	judged := judgeCall(r.Context())
	return func(g config.Guardrail) bool {
		if judged && g.Provider != nil && g.Provider.Type == "judge" {
			return false
		}
		return base(g) || added[g.ID]
	}
}

// guardrailOrder is the configured order with the guardrails only a request
// added moved last: an added mask never rewrites text before a
// configured guardrail has seen it, so adding stays add-only.
func (s *Server) guardrailOrder(r *http.Request, c *config.Config, aliases []string) []config.Guardrail {
	added := s.requestAddedGuardrails(r, c, aliases)
	if len(added) == 0 {
		return c.Guardrails
	}
	base := s.basePolicyFilter(r, c, aliases)
	out := make([]config.Guardrail, 0, len(c.Guardrails))
	var late []config.Guardrail
	for _, g := range c.Guardrails {
		if added[g.ID] && !base(g) {
			late = append(late, g)
			continue
		}
		out = append(out, g)
	}
	return append(out, late...)
}

// basePolicyFilter is what the configuration runs for this request, before
// anything the request added.
func (s *Server) basePolicyFilter(r *http.Request, c *config.Config, aliases []string) func(config.Guardrail) bool {
	if !c.Features["guardrail_policies"] {
		return func(g config.Guardrail) bool { return g.On() }
	}
	team, key := "", ""
	if u := usageFor(r); u != nil {
		team, key = u.team, u.keyID
	}
	active := map[string]bool{}
	for _, alias := range aliases {
		on, _, _ := c.ActiveGuardrails(team, key, alias)
		for id, yes := range on {
			active[id] = active[id] || yes
		}
	}
	return func(g config.Guardrail) bool { return active[g.ID] }
}

// interactionInput passes the texts of an Interactions input through the
// scan, in document order: a string, text blocks, the content of turns and
// the result of function results. A result is the tool's own data in any
// shape (a string, text blocks, or a structured value), so every string in
// it is a text. Media blocks and function call arguments are not text the
// caller wrote and stay as sent. ok is false for a shape the walk does not
// know (an item that is not an object, nesting past the documented depth):
// text it cannot find must not reach the provider unchecked.
func (g *guardScan) interactionInput(raw json.RawMessage, depth int) (json.RawMessage, bool) {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		out, _ := json.Marshal(g.text(text))
		return out, true
	}
	var items []map[string]json.RawMessage
	if depth > 3 || json.Unmarshal(raw, &items) != nil {
		return raw, false
	}
	for _, item := range items {
		if g.blocked != "" {
			return raw, true
		}
		if item == nil {
			return raw, false
		}
		var value string
		if text, has := item["text"]; has {
			if json.Unmarshal(text, &value) != nil {
				return raw, false
			}
			item["text"], _ = json.Marshal(g.text(value))
		}
		if content, ok := item["content"]; ok {
			out, known := g.interactionInput(content, depth+1)
			if !known {
				return raw, false
			}
			item["content"] = out
		}
		if result, ok := item["result"]; ok {
			item["result"] = g.strings(result, 0)
		}
	}
	out, _ := json.Marshal(items)
	return out, true
}

// strings passes every string value of a JSON value through the scan, in
// the order a decoder with sorted keys visits them, and returns the value
// with the results in place. Member names are never changed.
func (g *guardScan) strings(raw json.RawMessage, depth int) json.RawMessage {
	if g.blocked != "" {
		return raw
	}
	if depth > 16 {
		g.unreadable = true
		return raw
	}
	// A null is not an empty text: it stays null, or a rewrite elsewhere
	// in the value would send a string where the caller sent null.
	if strings.TrimSpace(string(raw)) == "null" {
		return raw
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		out, _ := json.Marshal(g.text(text))
		return out
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) == nil {
		for i := range list {
			list[i] = g.strings(list[i], depth+1)
		}
		out, _ := json.Marshal(list)
		return out
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) == nil && object != nil {
		names := make([]string, 0, len(object))
		for name := range object {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			object[name] = g.strings(object[name], depth+1)
		}
		out, _ := json.Marshal(object)
		return out
	}
	return raw
}
