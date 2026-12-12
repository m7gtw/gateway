package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Output guardrails. A non-streaming answer is read whole, its usage
// recorded from the provider's own body, then the local guardrails mask or
// block its text and the provider guardrails (moderation, content safety,
// Presidio, Bedrock, Lakera, generic API) check what is left. A blocked
// answer never reaches the client: the guardrail's refusal replaces it in
// the route's own shape, or, for a local guardrail without a refusal, the
// request ends with 502 as before. Streams are inspected by streamGuard
// while features.guardrail_streaming is on; otherwise, and for the
// other answers that cannot be held, a request is refused before dispatch
// when a provider guardrail covers the answer (refuseUninspectedOutput).

const guardedAnswerLimit = 8 << 20

// writeGuardedAnswer writes the inspected answer and returns the bytes the
// semantic cache may keep, or nil when the answer must not be cached: it was
// blocked, refused, or passed only because a guardrail service failed open.
// unstored is a Responses request sent with store false: its
// answer is rewritable even when the provider does not echo store.
func (s *Server) writeGuardedAnswer(w http.ResponseWriter, r *http.Request, upstream *http.Response, output []config.Guardrail, capability string, unstored bool) []byte {
	// The output stage's spans run from here: reading and checking the
	// whole answer.
	spanGuardrailMark(r)
	body, err := io.ReadAll(io.LimitReader(upstream.Body, guardedAnswerLimit+1))
	// An agent's or an MCP tool's answer carries no model usage: its
	// request row keeps what its route measured.
	if !agentCapability(capability) {
		capture := newUsageCapture(usageFor(r))
		if capability == "generate_content" {
			// Inline media blobs are observed empty, as on the relayed path.
			_, _ = newGeminiReducingWriter(capture).Write(body)
			capture.parseGemini(usageFor(r))
		} else {
			_, _ = capture.Write(body)
			capture.parse(usageFor(r))
		}
		if u := usageFor(r); u != nil && upstream.StatusCode < 300 && strings.HasPrefix(capability, "audio_transcriptions") {
			// The audio was transcribed and billed whatever the guardrails
			// do with the transcript.
			u.mediaUnits = capture.mediaUnits("audio_transcriptions")
		}
	}
	// Monitor guardrails alone never change what the client gets:
	// an answer they cannot inspect goes out as it came, as it would
	// without them.
	enforcing := slices.ContainsFunc(output, func(g config.Guardrail) bool { return !g.Monitor() })
	if !enforcing && (err != nil || len(body) > guardedAnswerLimit) {
		for _, g := range output {
			noteGuardrail(r, g.ID, "output", "error_allowed", 0)
		}
		// gateway:problem-logged forwardMethod provider_response_failed owns upstream HTTP failures before output inspection
		w.WriteHeader(upstream.StatusCode)
		_, _ = w.Write(body)
		if err == nil {
			_, _ = relayCopy(w, upstream.Body)
		}
		return nil
	}
	if err != nil || len(body) > guardedAnswerLimit {
		for _, g := range output {
			noteGuardrail(r, g.ID, "output", "unavailable", 0)
		}
		if err == nil {
			err = errors.New("upstream response exceeds output inspection limit")
		}
		s.fail(w, r, 502, "guardrail_output_unavailable", "The answer could not be inspected by output guardrails", err)
		return nil
	}
	var local, external, monitored []config.Guardrail
	for _, g := range output {
		switch {
		case g.Provider != nil && g.Monitor():
			monitored = append(monitored, g)
		case g.Provider != nil:
			external = append(external, g)
		default:
			local = append(local, g)
		}
	}
	guarded, blocked, total, monitorFindings, ok := scanAnswerMonitored(local, capability, body)
	var categories []string
	// The arguments of the answer's tool calls, on every answer
	// (guardrail_tool_calls): a block blocks, a mask rewrites their string
	// values in place, and a finding no mask can rewrite holds the answer.
	if ok && blocked == "" && len(local) > 0 && guardToolCalls(s.current(r)) {
		t := newToolArgScan(local)
		out, parsed := scanAnswerToolCalls(t, capability, guarded)
		for id, n := range t.total {
			total[id] += n
		}
		for id, n := range t.monitor {
			monitorFindings[id] += n
		}
		switch {
		case !parsed:
			ok = false
		case t.blocked != "":
			blocked = t.blocked
			if t.held {
				categories = []string{rewriteNotApplicable}
			}
		default:
			guarded = out
		}
	}
	localBlocked := blocked
	// A local mask rewrote the answer: when the original stays
	// readable elsewhere in it (logprobs, a generated text the mask does not
	// rewrite: reasoning, a transcript, a tool call, a raw block) or through
	// it (a stored Responses answer), the answer is held instead.
	failedOpen := false
	outcomes := map[string]string{}
	if ok && blocked == "" && !bytes.Equal(guarded, body) && (rewriteLeaks(capability, body, unstored) || maskLeftFindings(local, capability, guarded)) {
		for _, g := range local {
			if !g.Monitor() && total[g.ID] > 0 {
				if blocked == "" {
					blocked, categories = g.ID, []string{rewriteNotApplicable}
				}
				outcomes[g.ID] = "blocked"
			}
		}
	}
	// A local finding in a value the gateway does not know (a provider's
	// citations or search results, an annotation, a hosted tool's result)
	// withholds the answer whether or not a mask fired on the visible text:
	// nothing can rewrite it there.
	if ok && blocked == "" {
		if id, n, read := strayFindings(local, capability, guarded); read && id != "" {
			total[id] += n
			blocked, categories = id, []string{rewriteNotApplicable}
			outcomes[id] = "blocked"
		}
	}
	// The per-request audit event names what each output guardrail
	// did: an external check that failed or never ran is not "passed".
	checked := map[string]bool{}
	for _, g := range local {
		checked[g.ID] = true
	}
	defer func() {
		for _, g := range output {
			outcome := outcomes[g.ID]
			if g.Monitor() {
				switch {
				case outcome != "":
				case !ok:
					outcome = "error_allowed"
				case !checked[g.ID], localBlocked != "" && g.Provider == nil && monitorFindings[g.ID] == 0:
					outcome = "incomplete"
				}
				s.recordMonitor(r, g, "output", outcome, monitorFindings[g.ID])
				continue
			}
			switch {
			case outcome != "":
			case !ok:
				outcome = "unavailable"
			case g.ID == blocked:
				outcome = "blocked"
			case !checked[g.ID]:
				outcome = "incomplete"
			case total[g.ID] > 0:
				outcome = "masked"
			default:
				outcome = "passed"
			}
			noteGuardrail(r, g.ID, "output", outcome, total[g.ID])
		}
	}()
	if ok && blocked == "" && len(external) > 0 {
		texts, parsed := answerTexts(capability, guarded)
		ok = parsed
		// written: a failed check already answered the client.
		written := false
		// settle acts on one check's verdict; it reports whether the stage
		// ends with it (a block, a failure that withholds the answer, an
		// answer the rewrite left unreadable).
		settle := func(g config.Guardrail, n int, labels []string, redaction genericVerdict, err error) bool {
			checked[g.ID] = true
			if err != nil {
				outcomes[g.ID] = "unavailable"
				cause := errors.New(upstreamCause(err))
				if errors.Is(err, errGuardrailTextTooLarge) {
					s.failAs(w, r, "guardrail_provider_failed", 502, "guardrail_output_unavailable", "The answer is larger than guardrail "+g.ID+" checks", cause, slog.String("guardrail", g.ID), slog.String("stage", "output"))
					written = true
					return true
				}
				if g.Provider.FailureMode() != "allow" || errors.Is(err, errGuardrailCheckPanicked) || clientCanceled(r.Context()) || stoppedByPanic(r.Context()) {
					// The provider already generated and billed the answer;
					// it is withheld because the required check did not run.
					s.failAs(w, r, "guardrail_provider_failed", 503, "guardrail_unavailable", "A required guardrail could not check the answer", cause, slog.String("guardrail", g.ID), slog.String("stage", "output"))
					written = true
					return true
				}
				s.log.WarnContext(r.Context(), "guardrail_provider_failed", "request_id", requestIDOf(r), "guardrail", g.ID, "stage", "output", "error", cause)
				outcomes[g.ID] = "error_allowed"
				failedOpen = true
				return false
			}
			if n > 0 {
				total[g.ID] += n
				blocked, categories = g.ID, labels
				return true
			}
			if redaction.changed > 0 {
				// The service's texts replace the answer's visible text.
				// A change to text the answer cannot carry
				// rewritten (reasoning, a tool call, a transcript, a raw
				// block) withholds the answer like a block: neither the
				// original nor a half-redacted answer goes out.
				out, changed, applied := replaceAnswerTexts(capability, guarded, redaction.texts)
				if !applied || rewriteLeaks(capability, guarded, unstored) {
					total[g.ID]++
					blocked, categories = g.ID, []string{rewriteNotApplicable}
					return true
				}
				if texts, ok = answerTexts(capability, out); !ok {
					return true
				}
				guarded = out
				total[g.ID] += max(changed, redaction.findings)
				outcomes[g.ID] = "masked"
				s.log.InfoContext(r.Context(), "guardrail_redaction_applied", "request_id", requestIDOf(r), "guardrail_id", g.ID, "stage", "output", "texts_changed", changed, "texts_checked", len(redaction.texts))
			}
			return false
		}
		together := s.current(r).Features[config.ConcurrentChecksFlag]
		for i := 0; ok && i < len(external); {
			// With guardrail_concurrent_checks the checks that only block
			// are made together; a check the first refusal cut short stays
			// unchecked and is recorded as incomplete.
			group := external[i : i+blockRun(external[i:], together)]
			i += len(group)
			ended := false
			if len(group) > 1 {
				s.checkTogether(r.Context(), group, texts, func(g config.Guardrail) guardCall { return s.guardCallFor(r, g, "output") }, func(k, n int, labels []string, err error) bool {
					ended = settle(group[k], n, labels, genericVerdict{}, err)
					return ended
				})
			} else {
				g := group[0]
				var n int
				var labels []string
				var err error
				var redaction genericVerdict
				switch {
				case g.MasksWithProvider():
					var masked presidioMasked
					masked, err = s.presidioMask(r.Context(), g, texts, requestVault(r), nil)
					redaction = masked.verdict()
				case g.Provider.Type == "generic_api" && g.Provider.ApplyRedactions:
					redaction, err = s.genericRedactions(r.Context(), g, texts, s.guardCallFor(r, g, "output"))
					if redaction.blocked {
						n = 1
					}
				default:
					n, labels, err = s.checkSafetyVerdict(r.Context(), g, texts, s.guardCallFor(r, g, "output"))
				}
				ended = settle(g, n, labels, redaction, err)
			}
			if written {
				return nil
			}
			if ended {
				break
			}
		}
	}
	// Monitors check the answer the client is about to get, after the
	// enforcing guardrails passed it; a failure only records error_allowed.
	if ok && blocked == "" && len(monitored) > 0 {
		if texts, parsed := answerTexts(capability, guarded); parsed {
			for _, g := range monitored {
				n, _, err := s.checkSafetyVerdict(r.Context(), g, texts, s.guardCallFor(r, g, "output"))
				checked[g.ID] = true
				if err != nil {
					outcomes[g.ID] = "error_allowed"
					s.log.WarnContext(r.Context(), "guardrail_provider_failed", "request_id", requestIDOf(r), "guardrail", g.ID, "stage", "output", "mode", "monitor", "error", upstreamCause(err))
					continue
				}
				monitorFindings[g.ID] = n
			}
		}
	}
	for id, n := range total {
		outcome := "masked"
		if id == blocked || outcomes[id] == "blocked" {
			outcome = "blocked"
		}
		s.metrics.Guardrail(id, outcome, n)
	}
	if len(total) > 0 {
		w.Header().Set("X-Gateway-Guardrails-Output", guardrailSummary(total))
	}
	if !ok && !enforcing {
		// gateway:problem-logged forwardMethod provider_response_failed owns upstream HTTP failures before output inspection
		w.WriteHeader(upstream.StatusCode)
		_, _ = w.Write(body)
		return body
	}
	if !ok {
		s.fail(w, r, 502, "guardrail_output_unavailable", "The answer could not be inspected by output guardrails", errors.New("upstream response is outside the output inspection schema"))
		return nil
	}
	if blocked != "" {
		var rail config.Guardrail
		for _, g := range output {
			if g.ID == blocked {
				rail = g
			}
		}
		refusal := rail.OutputRefusal()
		action := "error"
		if refusal != "" {
			action = "refusal"
		}
		model := ""
		if u := usageFor(r); u != nil {
			model = u.model
		}
		detail := map[string]string{"model": model, "stage": "output"}
		if len(categories) > 0 {
			detail["categories"] = strings.Join(categories, ",")
		}
		s.recordAlertEvent(s.current(r), "guardrail_blocked", blocked, detail, time.Minute)
		// Labels only: the guardrail, its categories and the request ID,
		// never the answer.
		s.log.InfoContext(r.Context(), "guardrail_blocked_output", "request_id", requestIDOf(r), "guardrail_id", blocked, "stage", "output", "categories", strings.Join(categories, ","), "action", action)
		if refusal == "" {
			// gateway:problem-policy an explicit guardrail verdict intentionally withholds the generated answer
			problem(w, 502, "guardrail_blocked_output", "The answer was blocked by guardrail "+blocked)
			return nil
		}
		out, err := refusalAnswer(capability, body, refusal, blocked)
		if err != nil {
			// gateway:problem-policy an explicit guardrail verdict intentionally withholds the generated answer
			problem(w, 502, "guardrail_blocked_output", "The answer was blocked by guardrail "+blocked)
			return nil
		}
		w.Header().Del("Content-Length")
		// gateway:problem-logged forwardMethod provider_response_failed owns upstream HTTP failures before output inspection
		w.WriteHeader(upstream.StatusCode)
		_, _ = w.Write(out)
		return nil
	}
	// gateway:problem-logged forwardMethod provider_response_failed owns upstream HTTP failures before output inspection
	w.WriteHeader(upstream.StatusCode)
	if _, err := w.Write(guarded); err != nil || failedOpen {
		return nil
	}
	return guarded
}

// guardCallFor is what an external check may know about the request.
func (s *Server) guardCallFor(r *http.Request, g config.Guardrail, stage string) guardCall {
	call := guardCall{requestID: requestIDOf(r), traceID: telemetry.FromContext(r.Context()).TraceID, stage: stage}
	if u := usageFor(r); u != nil {
		call.caller, call.team, call.endUser, call.alias = u.caller, u.team, u.endUser, u.model
	}
	return call
}

// providerOutputGuardrails are the output guardrails of an alias that call
// an external service. Their answers are checked as a whole, so an answer
// the gateway cannot hold before the client sees it is refused up front.
func (s *Server) providerOutputGuardrails(r *http.Request, alias string) []config.Guardrail {
	var out []config.Guardrail
	for _, g := range s.outputGuardrails(r, alias) {
		if g.Provider != nil {
			out = append(out, g)
		}
	}
	return out
}

// refuseUninspectedOutput refuses, before anything is sent or billed, a
// request whose answer a provider output guardrail could not inspect: a
// stream (without features.guardrail_streaming), a Responses background job (read later
// through GET /v1/responses/{id}) and a Responses answer stored in a
// conversation (readable through its items). Letting them through would
// make the moderation optional for any client that sets one field.
//
// With features.guardrail_streaming a Chat Completions, Messages or
// Responses stream is inspected instead (streamGuard), unless an enforcing
// output guardrail of the alias, local or provider, says stream: refuse.
// A realtime session, a native GenerateContent stream and a streamed
// transcription are never inspected: any enforcing guardrail of the alias
// refuses them (a realtime session for its input guardrails too).
func (s *Server) refuseUninspectedOutput(w http.ResponseWriter, r *http.Request, alias, capability string, body map[string]json.RawMessage, stream bool) bool {
	rails := s.providerOutputGuardrails(r, alias)
	inspected := stream && capability != "generate_content" && capability != "realtime" && capability != "audio_transcriptions" && s.current(r).Features["guardrail_streaming"]
	if inspected {
		for _, g := range s.outputGuardrails(r, alias) {
			if g.RefusesStreams() {
				s.log.InfoContext(r.Context(), "guardrail_output_uninspectable", "request_id", requestIDOf(r), "guardrail_id", g.ID, "reason", "stream_refused")
				problem(w, 400, "guardrail_output_unsupported", "Guardrail "+g.ID+" checks answers and refuses streams (stream: refuse); send stream false")
				return false
			}
		}
		// A stored Responses stream is refused per attempt, on the body the
		// target's request policy produced (storedGuardedStreamAllowed).
	}
	// A background answer is read later and an answer in a conversation is
	// readable through its items, outside any output guardrail: refused for
	// a local guardrail too, since its mask or block would not
	// reach them either.
	if capability == "responses" {
		if all := s.outputGuardrails(r, alias); len(all) > 0 {
			reason, detail := "", ""
			switch {
			case jsonTrue(body["background"]):
				reason, detail = "background", "a background response is read later and is not inspected; send background false"
			case responseFieldPresent(body["conversation"]):
				reason, detail = "conversation", "an answer stored in a conversation is readable outside this request; use previous_response_id or send the history"
			}
			if reason != "" {
				s.log.InfoContext(r.Context(), "guardrail_output_uninspectable", "request_id", requestIDOf(r), "guardrail_id", all[0].ID, "reason", reason)
				problem(w, 400, "guardrail_output_unsupported", "Guardrail "+all[0].ID+" checks answers: "+detail)
				return false
			}
		}
	}
	// What no guardrail can read is refused when any enforcing guardrail,
	// local or provider, covers it; monitors alone never refuse. A realtime
	// session carries audio and incremental events in both directions, and
	// the stream guard parses only Chat Completions, Messages and Responses
	// events: a native GenerateContent stream and a streamed transcription
	// would reach the client unread. This is the written exemption from
	// inspection, and the reason the session or stream is refused.
	if capability == "realtime" || stream && (capability == "generate_content" || capability == "audio_transcriptions") {
		code, id, reason, detail := "guardrail_output_unsupported", "", "stream", "a streamed answer of this route is not inspected; send it unstreamed"
		if all := s.outputGuardrails(r, alias); len(all) > 0 {
			id = all[0].ID
		} else if capability == "realtime" {
			code, id = "guardrail_input_unsupported", s.enforcingInputGuardrail(r, []string{alias})
		}
		if id == "" {
			return true
		}
		if capability == "realtime" {
			reason, detail = "realtime", "a realtime session carries audio and incremental events the guardrails cannot read, so it is refused"
		}
		s.log.InfoContext(r.Context(), "guardrail_output_uninspectable", "request_id", requestIDOf(r), "guardrail_id", id, "reason", reason)
		problem(w, 400, code, "Guardrail "+id+" checks this alias: "+detail)
		return false
	}
	if len(rails) == 0 {
		return true
	}
	reason, detail := "", ""
	switch {
	case stream && !inspected:
		reason, detail = "stream", "a streamed answer is not inspected; send stream false"
	case capability == "responses" && jsonTrue(body["background"]):
		reason, detail = "background", "a background response is read later and is not inspected; send background false"
	case capability == "responses" && responseFieldPresent(body["conversation"]):
		reason, detail = "conversation", "an answer stored in a conversation is readable outside this request; use previous_response_id or send the history"
	default:
		return true
	}
	s.log.InfoContext(r.Context(), "guardrail_output_uninspectable", "request_id", requestIDOf(r), "guardrail_id", rails[0].ID, "reason", reason)
	problem(w, 400, "guardrail_output_unsupported", "Guardrail "+rails[0].ID+" checks answers: "+detail)
	return false
}

// storedGuardedStreamAllowed refuses a Responses stream the provider would
// store while output guardrails inspect it: the stored answer could be read
// back whole through its ID after the guard cut or masked it, so such a
// stream needs store false. It runs before dispatch on the body every
// target would be sent and again on each attempt, after the
// target's request policy, which may set store either way.
func (s *Server) storedGuardedStreamAllowed(w http.ResponseWriter, r *http.Request, alias string, body map[string]json.RawMessage) bool {
	if !isStream(body) || !s.current(r).Features["guardrail_streaming"] || jsonFalse(body["store"]) {
		return true
	}
	rails := s.outputGuardrails(r, alias)
	if len(rails) == 0 {
		return true
	}
	s.log.InfoContext(r.Context(), "guardrail_output_uninspectable", "request_id", requestIDOf(r), "guardrail_id", rails[0].ID, "reason", "stored_stream")
	problem(w, 400, "guardrail_output_unsupported", "Guardrail "+rails[0].ID+" checks answers: a streamed answer the provider stores is readable later through its ID; send store false")
	return false
}

// unstoredForRewrites is the chat body an attempt sends to an openai target,
// on Chat Completions or the Responses API. With an enforcing
// output guardrail on the alias the answer may be masked, redacted or held,
// and a stored original would stay readable: through the raw resp_ ID the
// chat answer carries (continuable from a native Responses alias) or as a
// stored chat completion. So a store the client or the target's request
// policy set is forced to false; an absent store stays absent (the
// Responses encoder sends false by default). Without such a guardrail
// (monitors only, or none) the body goes as it is.
func (s *Server) unstoredForRewrites(r *http.Request, alias string, body map[string]json.RawMessage) map[string]json.RawMessage {
	raw, present := body["store"]
	if !present || jsonFalse(raw) || len(s.outputGuardrails(r, alias)) == 0 {
		return body
	}
	out := make(map[string]json.RawMessage, len(body))
	for k, v := range body {
		out[k] = v
	}
	out["store"] = json.RawMessage("false")
	return out
}

// jsonFalse is a literal false. JSON null decodes into a false bool without
// error, but a provider reads store: null as its default (stored), so null
// is not false here.
func jsonFalse(raw json.RawMessage) bool {
	return strings.TrimSpace(string(raw)) == "false"
}

func jsonTrue(raw json.RawMessage) bool {
	var on bool
	return json.Unmarshal(raw, &on) == nil && on
}

// answerTexts collects every generated text of a non-streaming answer for
// the external guardrails: the visible text, refusals, audio transcripts,
// reasoning the provider returned and tool calls. The local guardrails mask
// only the visible text (scanAnswer); an external check sees more, because
// a harmful answer can as well be written into a tool call, a transcript or
// a reasoning summary that a client displays. A block or item of a type not
// listed here (hosted tool results, code, new provider types) goes as its
// raw JSON: an unknown field must not turn into "nothing to check".
func answerTexts(capability string, body []byte) ([]string, bool) {
	walk := &answerWalk{}
	if _, ok := walk.answer(capability, body); !ok {
		return nil, false
	}
	return walk.texts, true
}

// replaceAnswerTexts puts a generic guardrail API's redaction
// into the answer: texts has one entry per answerTexts entry, in order.
// Only the visible text and refusals are rewritten, as strings in place;
// applied is false when a replacement changes anything else (reasoning,
// a transcript, a tool call, a block sent as raw JSON) or the count does
// not match, and the caller then withholds the answer.
func replaceAnswerTexts(capability string, body []byte, texts []string) ([]byte, int, bool) {
	walk := &answerWalk{replace: texts}
	out, ok := walk.answer(capability, body)
	if !ok || walk.fixed || walk.next != len(texts) {
		return nil, 0, false
	}
	return out, walk.changed, true
}

// answerWalk visits the generated texts of an answer in a fixed order. With
// replace nil it collects them; otherwise it takes replace[next] for each
// one and rewrites the editable ones that differ.
type answerWalk struct {
	texts []string
	// strays are the texts among texts that stray collected.
	strays  []string
	replace []string
	next    int
	changed int
	// fixed: a replacement differs where the answer cannot be rewritten,
	// or there are more texts than replacements.
	fixed bool
}

func (a *answerWalk) take(original string) string {
	if a.replace == nil {
		a.texts = append(a.texts, original)
		return original
	}
	if a.next >= len(a.replace) {
		a.fixed = true
		return original
	}
	a.next++
	return a.replace[a.next-1]
}

// text visits a string value; editable says whether a replacement may be
// written into it. It returns the value to keep.
func (a *answerWalk) text(raw json.RawMessage, editable bool) json.RawMessage {
	var text string
	if json.Unmarshal(raw, &text) != nil || strings.TrimSpace(text) == "" {
		return raw
	}
	next := a.take(text)
	if next == text {
		return raw
	}
	if !editable {
		a.fixed = true
		return raw
	}
	a.changed++
	out, _ := json.Marshal(next)
	return out
}

// whole visits a value sent as its JSON, which is never rewritten.
func (a *answerWalk) whole(raw json.RawMessage) {
	if trimmed := strings.TrimSpace(string(raw)); trimmed != "" && trimmed != "null" && trimmed != "{}" && trimmed != "[]" && trimmed != `""` {
		if a.take(trimmed) != trimmed {
			a.fixed = true
		}
	}
}

// stray visits, whole, a value the walk does not know: a field outside
// the route's known ones, or a block, item or part of an unlisted type (a
// hosted tool's result, a new provider type). Unlike reasoning, a tool
// call's arguments or a transcript, nothing says what such a value is, so
// a local guardrail's finding in it withholds the answer by itself.
func (a *answerWalk) stray(raw json.RawMessage) {
	if trimmed := strings.TrimSpace(string(raw)); a.replace == nil && trimmed != "" && trimmed != "null" && trimmed != "{}" && trimmed != "[]" && trimmed != `""` {
		a.strays = append(a.strays, trimmed)
	}
	a.whole(raw)
}

// setPresent writes a visited value back only where the field existed.
func setPresent(m map[string]json.RawMessage, key string, raw json.RawMessage) {
	if _, ok := m[key]; ok {
		m[key] = raw
	}
}

// The fields of an answer the walk knows, by route: the envelope a refusal
// keeps (refusalAnswer), the container the walk reads itself, and the
// structural fields beside it. A Responses answer echoes the request
// (instructions, tools, metadata): the caller's own input, not generated
// text. Every other field is one the walk does not know (a provider's
// top-level citations or search results, a new field) and goes whole:
// an unknown field must not turn into "nothing to check".
var (
	chatAnswerFields       = fieldSet("id", "object", "created", "model", "system_fingerprint", "service_tier", "choices", "usage", "provider", "obfuscation")
	chatMessageFields      = fieldSet("role", "content", "refusal", "reasoning_content", "reasoning", "audio", "tool_calls", "function_call", "name", "tool_call_id")
	chatChoiceFields       = fieldSet("index", "message", "text", "finish_reason", "logprobs")
	messagesAnswerFields   = fieldSet("id", "type", "role", "model", "content", "stop_reason", "stop_sequence", "usage", "container", "context_management")
	textBlockFields        = fieldSet("type", "text", "logprobs")
	responsesMessageFields = fieldSet("id", "type", "status", "role", "content", "phase")
	responsesAnswerFields  = fieldSet("id", "object", "created_at", "completed_at", "status", "model", "output", "usage", "incomplete_details", "previous_response_id", "conversation",
		"instructions", "max_output_tokens", "max_tool_calls", "metadata", "parallel_tool_calls", "reasoning", "service_tier", "store", "temperature", "text", "tool_choice", "tools",
		"top_logprobs", "top_p", "truncation", "user", "safety_identifier", "prompt_cache_key", "prompt_cache_retention", "prompt", "background", "billing")
	interactionAnswerFields = fieldSet("id", "object", "status", "model", "agent", "role", "usage", "created", "updated", "service_tier", "steps", "store", "previous_interaction_id")
)

func fieldSet(names ...string) map[string]bool {
	out := make(map[string]bool, len(names))
	for _, n := range names {
		out[n] = true
	}
	return out
}

// unknown visits the fields of an object that are not in known, together
// as one JSON value that is never rewritten.
func (a *answerWalk) unknown(fields map[string]json.RawMessage, known map[string]bool) {
	if rest := unknownFields(fields, known); rest != nil {
		a.stray(rest)
	}
}

// unknownFields is the JSON of the fields of an object that are not in
// known and carry something, or nil when there is none.
func unknownFields(fields map[string]json.RawMessage, known map[string]bool) json.RawMessage {
	var rest map[string]json.RawMessage
	for k, v := range fields {
		if !known[k] && carriesValue(v) {
			if rest == nil {
				rest = map[string]json.RawMessage{}
			}
			rest[k] = v
		}
	}
	if rest == nil {
		return nil
	}
	return mustJSON(rest)
}

// parts reads a string or a list of typed parts: text parts by their text,
// anything else whole. editable covers the visible text and refusal parts.
func (a *answerWalk) parts(raw json.RawMessage, editable bool) json.RawMessage {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return a.text(raw, editable)
	}
	var list []map[string]json.RawMessage
	if json.Unmarshal(raw, &list) != nil {
		a.stray(raw)
		return raw
	}
	before := a.changed
	for _, p := range list {
		var kind string
		_ = json.Unmarshal(p["type"], &kind)
		switch kind {
		case "text", "output_text", "summary_text", "reasoning_text":
			setPresent(p, "text", a.text(p["text"], editable && (kind == "text" || kind == "output_text")))
			// What a part carries beside its text (annotations, citations
			// with the cited text) is read whole; logprobs are judged by
			// rewriteLeaks.
			a.unknown(p, textBlockFields)
		case "refusal":
			setPresent(p, "refusal", a.text(p["refusal"], editable))
		default:
			a.stray(mustJSON(p))
		}
	}
	if a.changed == before {
		return raw
	}
	out, _ := json.Marshal(list)
	return out
}

// answer walks the answer and returns it with the replacements written.
func (a *answerWalk) answer(capability string, body []byte) ([]byte, bool) {
	if capability == "audio_transcriptions_text" {
		// A transcript in text, srt or vtt is one editable text.
		out, _ := json.Marshal(string(body))
		if kept := a.text(out, true); !bytes.Equal(kept, out) {
			var text string
			_ = json.Unmarshal(kept, &text)
			return []byte(text), true
		}
		return body, true
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(body, &doc) != nil {
		return nil, false
	}
	switch capability {
	case "a2a", "mcp_call":
		if !a.agentAnswer(capability, doc) {
			return nil, false
		}
		return a.finish(doc, body)
	case "audio_transcriptions":
		if _, ok := doc["text"]; !ok {
			return nil, false
		}
		setPresent(doc, "text", a.text(doc["text"], true))
		setPresent(doc, "segments", a.members(doc["segments"], "text", transcriptSegmentFields))
		setPresent(doc, "words", a.members(doc["words"], "word", transcriptWordFields))
		a.unknown(doc, transcriptionAnswerFields)
		return a.finish(doc, body)
	case "ocr":
		var pages []map[string]json.RawMessage
		if json.Unmarshal(doc["pages"], &pages) != nil {
			return nil, false
		}
		before := a.changed
		for _, page := range pages {
			if page == nil {
				continue
			}
			setPresent(page, "markdown", a.text(page["markdown"], true))
			setPresent(page, "images", a.members(page["images"], "image_annotation", ocrImageFields))
			a.unknown(page, ocrPageFields)
		}
		if a.changed > before {
			doc["pages"], _ = json.Marshal(pages)
		}
		setPresent(doc, "document_annotation", a.text(doc["document_annotation"], true))
		a.unknown(doc, ocrAnswerFields)
		return a.finish(doc, body)
	case "generate_content":
		var candidates []map[string]json.RawMessage
		if raw, ok := doc["candidates"]; ok && json.Unmarshal(raw, &candidates) != nil {
			return nil, false
		}
		before := a.changed
		for _, candidate := range candidates {
			if candidate == nil {
				continue
			}
			if raw, ok := candidate["content"]; ok {
				setPresent(candidate, "content", a.geminiContent(raw))
			}
			// Citation, grounding and URL context metadata quote their
			// sources: read whole.
			a.unknown(candidate, geminiCandidateFields)
		}
		if a.changed > before {
			doc["candidates"], _ = json.Marshal(candidates)
		}
		a.unknown(doc, geminiAnswerFields)
		return a.finish(doc, body)
	case "interactions":
		var steps []map[string]json.RawMessage
		if json.Unmarshal(doc["steps"], &steps) != nil {
			return nil, false
		}
		for _, step := range steps {
			switch stringField(step, "type") {
			case "model_output":
				setPresent(step, "content", a.parts(step["content"], true))
			case "thought":
				// Signed by the provider; a summary is generated text
				// that cannot be rewritten without breaking the pairing.
				if summary, ok := step["summary"]; ok {
					a.parts(summary, false)
				}
			case "function_call":
				a.whole(step["arguments"])
			case "user_input":
				// The caller's own input, echoed by a stored read.
			default:
				a.stray(mustJSON(step))
			}
		}
		a.unknown(doc, interactionAnswerFields)
		if a.changed > 0 {
			doc["steps"], _ = json.Marshal(steps)
		}
		return a.finish(doc, body)
	case "messages":
		var blocks []map[string]json.RawMessage
		if json.Unmarshal(doc["content"], &blocks) != nil {
			return nil, false
		}
		for _, b := range blocks {
			var kind string
			_ = json.Unmarshal(b["type"], &kind)
			switch kind {
			case "text":
				setPresent(b, "text", a.text(b["text"], true))
				// Citations quote their source beside the text.
				a.unknown(b, textBlockFields)
			case "thinking":
				// Signed by the provider: a rewrite would break the
				// signature a later turn sends back.
				a.text(b["thinking"], false)
			case "redacted_thinking":
				// Encrypted by the provider; nothing readable reaches the app.
			case "tool_use", "server_tool_use":
				a.whole(b["input"])
			default:
				a.stray(mustJSON(b))
			}
		}
		a.unknown(doc, messagesAnswerFields)
		if a.changed > 0 {
			doc["content"], _ = json.Marshal(blocks)
		}
		return a.finish(doc, body)
	case "responses":
		var items []map[string]json.RawMessage
		if json.Unmarshal(doc["output"], &items) != nil {
			return nil, false
		}
		for _, item := range items {
			var kind string
			_ = json.Unmarshal(item["type"], &kind)
			switch kind {
			case "message":
				setPresent(item, "content", a.parts(item["content"], true))
				a.unknown(item, responsesMessageFields)
			case "reasoning":
				a.parts(item["summary"], false)
				if c, ok := item["content"]; ok {
					a.parts(c, false)
				}
			case "function_call":
				a.text(item["arguments"], false)
			case "custom_tool_call":
				a.text(item["input"], false)
			default:
				a.stray(mustJSON(item))
			}
		}
		a.unknown(doc, responsesAnswerFields)
		if a.changed > 0 {
			doc["output"], _ = json.Marshal(items)
		}
		return a.finish(doc, body)
	}
	var choices []map[string]json.RawMessage
	if json.Unmarshal(doc["choices"], &choices) != nil {
		return nil, false
	}
	for _, choice := range choices {
		var message map[string]json.RawMessage
		if json.Unmarshal(choice["message"], &message) != nil || message == nil {
			// A legacy completion choice carries its text; any other
			// shape goes whole.
			if text, ok := choice["text"]; ok {
				choice["text"] = a.text(text, true)
				a.unknown(choice, chatChoiceFields)
			} else {
				a.stray(mustJSON(choice))
			}
			continue
		}
		before := a.changed
		// Fields beyond the ones read below (annotations, provider
		// extensions such as reasoning_details) go as JSON.
		a.unknown(message, chatMessageFields)
		setPresent(message, "content", a.parts(message["content"], true))
		setPresent(message, "refusal", a.text(message["refusal"], true))
		a.text(message["reasoning_content"], false)
		a.text(message["reasoning"], false)
		var audio struct {
			Transcript json.RawMessage `json:"transcript"`
		}
		if json.Unmarshal(message["audio"], &audio) == nil {
			// The audio itself says what the transcript says.
			a.text(audio.Transcript, false)
		}
		var calls []map[string]json.RawMessage
		_ = json.Unmarshal(message["tool_calls"], &calls)
		for _, c := range calls {
			var function struct {
				Arguments json.RawMessage `json:"arguments"`
			}
			if json.Unmarshal(c["function"], &function) == nil && len(function.Arguments) > 0 {
				a.text(function.Arguments, false)
				continue
			}
			a.whole(mustJSON(c))
		}
		var legacy struct {
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(message["function_call"], &legacy) == nil {
			a.text(legacy.Arguments, false)
		}
		a.unknown(choice, chatChoiceFields)
		if a.changed > before {
			choice["message"], _ = json.Marshal(message)
		}
	}
	a.unknown(doc, chatAnswerFields)
	if a.changed > 0 {
		doc["choices"], _ = json.Marshal(choices)
	}
	return a.finish(doc, body)
}

// members visits one editable text member of each object of a list (a
// transcript's segments or words, an OCR page's images); the other members
// beyond known go whole, as does a value that is not a list of objects.
func (a *answerWalk) members(raw json.RawMessage, member string, known map[string]bool) json.RawMessage {
	if !carriesValue(raw) {
		return raw
	}
	var items []map[string]json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		a.stray(raw)
		return raw
	}
	before := a.changed
	for _, item := range items {
		setPresent(item, member, a.text(item[member], true))
		a.unknown(item, known)
	}
	if a.changed == before {
		return raw
	}
	out, _ := json.Marshal(items)
	return out
}

// geminiContent visits a candidate's content: the text of its parts
// (a thought summary is read, never rewritten), a function call's
// arguments whole, inline and file data not at all, and any other part as
// one the walk does not know.
func (a *answerWalk) geminiContent(raw json.RawMessage) json.RawMessage {
	var content map[string]json.RawMessage
	if json.Unmarshal(raw, &content) != nil || content == nil {
		a.stray(raw)
		return raw
	}
	var parts []map[string]json.RawMessage
	if json.Unmarshal(content["parts"], &parts) != nil {
		a.unknown(content, fieldSet("role"))
		return raw
	}
	before := a.changed
	for _, p := range parts {
		switch {
		case p == nil:
		case p["text"] != nil:
			setPresent(p, "text", a.text(p["text"], !jsonTrue(p["thought"])))
			a.unknown(p, geminiTextPartFields)
		case p["functionCall"] != nil:
			a.whole(mustJSON(p["functionCall"]))
		case p["inlineData"] != nil || p["fileData"] != nil:
			// Media the model returned; not text.
		default:
			a.stray(mustJSON(p))
		}
	}
	a.unknown(content, fieldSet("role", "parts"))
	if a.changed == before {
		return raw
	}
	content["parts"], _ = json.Marshal(parts)
	out, _ := json.Marshal(content)
	return out
}

// The fields of the answers of transcriptions, OCR and native
// GenerateContent the walk knows (see the route fields above).
var (
	transcriptionAnswerFields = fieldSet("text", "task", "language", "duration", "segments", "words", "usage", "logprobs")
	transcriptSegmentFields   = fieldSet("id", "seek", "start", "end", "text", "tokens", "temperature", "avg_logprob", "compression_ratio", "no_speech_prob", "speaker", "type")
	transcriptWordFields      = fieldSet("word", "start", "end")
	ocrAnswerFields           = fieldSet("pages", "model", "document_annotation", "usage_info")
	ocrPageFields             = fieldSet("index", "markdown", "images", "dimensions")
	ocrImageFields            = fieldSet("id", "top_left_x", "top_left_y", "bottom_right_x", "bottom_right_y", "image_base64", "image_annotation")
	geminiAnswerFields        = fieldSet("candidates", "promptFeedback", "usageMetadata", "modelVersion", "responseId", "createTime", "modelStatus")
	geminiCandidateFields     = fieldSet("content", "finishReason", "finishMessage", "index", "safetyRatings", "avgLogprobs", "logprobsResult", "tokenCount")
	geminiTextPartFields      = fieldSet("text", "thought", "thoughtSignature")
)

// rewriteNotApplicable labels an answer held because a rewrite (a local
// mask or an applied redaction) would not remove the original from it.
const rewriteNotApplicable = "redaction_not_applicable"

// rewriteLeaks reports whether a rewrite of the answer's text would leave
// the original readable, so the answer must be held instead of
// rewritten. It is the one rule for every non-streamed output rewrite: local
// masks, applied generic redactions (an extension redact on output already
// withholds the answer). Two ways keep the original:
//   - token logprobs (a chat choice's logprobs, a legacy completion's, a
//     Responses output_text part's) spell the generated text out again;
//   - a stored Responses answer is kept by the provider as it wrote it,
//     readable through its ID (GET /v1/responses/{id}) and continued with
//     previous_response_id. The answer's own store decides; when the
//     provider leaves it out, the request's store false (unstored) does.
//
// Messages answers carry neither. An answer that cannot be parsed leaks by
// definition: the rewrite could not be checked.
func rewriteLeaks(capability string, body []byte, unstored bool) bool {
	if capability == "audio_transcriptions_text" {
		return false
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(body, &doc) != nil {
		return true
	}
	switch capability {
	case "messages", "ocr":
		return false
	case "audio_transcriptions":
		// A verbose transcript's token IDs and the logprobs of the
		// gpt-4o transcribers spell the original text out again.
		if logprobsCarry(doc["logprobs"]) {
			return true
		}
		var segments []struct {
			Tokens json.RawMessage `json:"tokens"`
		}
		_ = json.Unmarshal(doc["segments"], &segments)
		for _, segment := range segments {
			if carriesValue(segment.Tokens) {
				return true
			}
		}
		return false
	case "generate_content":
		var candidates []struct {
			Logprobs json.RawMessage `json:"logprobsResult"`
		}
		_ = json.Unmarshal(doc["candidates"], &candidates)
		for _, candidate := range candidates {
			if logprobsCarry(candidate.Logprobs) {
				return true
			}
		}
		return false
	case "interactions":
		// A stored interaction keeps the original at the provider, where
		// its ID reads it; the route forces store false under an output
		// guardrail, and an ID in the answer says that did not hold.
		return !unstored || carriesValue(doc["id"])
	case "a2a", "mcp_call":
		// Neither carries logprobs. A task an agent keeps is read back
		// through tasks/get on this gateway, whose answer passes the same
		// output guardrails.
		return false
	case "responses":
		if _, echoed := doc["store"]; echoed && !jsonFalse(doc["store"]) || !echoed && !unstored {
			return true
		}
		// An answer kept in a conversation is readable through its items.
		if carriesValue(doc["conversation"]) {
			return true
		}
		var items []struct {
			Content json.RawMessage `json:"content"`
		}
		_ = json.Unmarshal(doc["output"], &items)
		for _, item := range items {
			var parts []map[string]json.RawMessage
			if json.Unmarshal(item.Content, &parts) != nil {
				continue
			}
			for _, part := range parts {
				if logprobsCarry(part["logprobs"]) {
					return true
				}
			}
		}
		return false
	}
	var choices []map[string]json.RawMessage
	_ = json.Unmarshal(doc["choices"], &choices)
	for _, choice := range choices {
		if logprobsCarry(choice["logprobs"]) {
			return true
		}
	}
	return false
}

// strayFindings scans, with the enforcing local guardrails, the values of
// the answer the walk does not know (answerWalk.stray). The first guardrail
// that finds something there is returned with its count: such a value
// cannot be rewritten, so the answer is withheld. ok is false for an answer
// the walk cannot read.
func strayFindings(local []config.Guardrail, capability string, guarded []byte) (id string, findings int, ok bool) {
	walk := &answerWalk{}
	if _, ok := walk.answer(capability, guarded); !ok {
		return "", 0, false
	}
	for _, g := range local {
		if g.Monitor() {
			continue
		}
		for _, text := range walk.strays {
			_, hits := g.Scan(text)
			for _, n := range hits {
				findings += n
			}
		}
		if findings > 0 {
			return g.ID, findings, true
		}
	}
	return "", 0, true
}

// maskLeftFindings reports whether a local enforcing guardrail still finds
// something in the masked answer's generated texts: a mask rewrites only
// the visible text, so a finding left in reasoning, a transcript, a tool
// call or a block read whole would reach the client unmasked.
func maskLeftFindings(local []config.Guardrail, capability string, guarded []byte) bool {
	texts, ok := answerTexts(capability, guarded)
	if !ok {
		return true
	}
	for _, g := range local {
		if g.Monitor() {
			continue
		}
		for _, text := range texts {
			if _, hits := g.Scan(text); len(hits) > 0 {
				return true
			}
		}
	}
	return false
}

// logprobsCarry is a logprobs value with tokens in it: an object whose
// content, refusal or tokens are present and not empty, or a non-empty
// list. Servers that send {"content": null} or {"content": []} carry none.
func logprobsCarry(raw json.RawMessage) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) == nil {
		for _, v := range fields {
			if carriesValue(v) {
				return true
			}
		}
		return false
	}
	return carriesValue(raw)
}

// carriesValue is a field present with something in it: not absent, null,
// an empty list or an empty object.
func carriesValue(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed != "" && trimmed != "null" && trimmed != "[]" && trimmed != "{}"
}

func (a *answerWalk) finish(doc map[string]json.RawMessage, original []byte) ([]byte, bool) {
	if a.changed == 0 {
		return original, true
	}
	out, err := json.Marshal(doc)
	return out, err == nil
}

// mustJSON encodes a block or item for the external check without the
// opaque payloads it may carry (base64 images, provider-encrypted content,
// signatures): they are not readable text, and they would push an ordinary
// answer past every service's size limit.
func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	var tree any
	if json.Unmarshal(b, &tree) != nil {
		return b
	}
	out, _ := json.Marshal(withoutOpaque(tree))
	return out
}

var opaqueFields = map[string]bool{"encrypted_content": true, "signature": true, "b64_json": true, "partial_image_b64": true, "image_url": true}

func withoutOpaque(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		image := t["type"] == "image_generation_call" || t["type"] == "image"
		for k, child := range t {
			if opaqueFields[k] || (image && (k == "result" || k == "source" || k == "data")) {
				continue
			}
			out[k] = withoutOpaque(child)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, child := range t {
			out[i] = withoutOpaque(child)
		}
		return out
	}
	return v
}

// refusalAnswer builds the answer that replaces a blocked one, in the shape
// of the route: the same finish signal the gateway's own translators use
// for a content filter (chat finish_reason content_filter, Messages
// stop_reason refusal, Responses status incomplete with reason
// content_filter). Only envelope fields are kept from the provider's body,
// never a field that could carry generated content, and the usage stays:
// the provider generated and billed the answer. A Responses refusal gets a
// fresh, unsigned ID, so the stored original cannot be fetched or continued.
// An agent's answer becomes a JSON-RPC error naming guardrail, an MCP tool's
// a tool result marked isError (guardrail_agents.go).
func refusalAnswer(capability string, body []byte, text, guardrail string) ([]byte, error) {
	if capability == "audio_transcriptions_text" {
		return []byte(text), nil
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, err
	}
	keep := func(out map[string]any, fields ...string) {
		for _, f := range fields {
			if v, ok := doc[f]; ok {
				out[f] = v
			}
		}
	}
	out := map[string]any{}
	switch capability {
	case "a2a", "mcp_call":
		return agentRefusal(capability, doc, text, guardrail)
	case "audio_transcriptions":
		// The transcript is the refusal; segments and words are dropped.
		keep(out, "task", "language", "duration", "usage")
		out["text"] = text
	case "ocr":
		keep(out, "model", "usage_info")
		out["pages"] = []any{map[string]any{"index": 0, "markdown": text, "images": []any{}, "dimensions": nil}}
	case "generate_content":
		// Gemini's own finish signal for a safety filter.
		keep(out, "usageMetadata", "modelVersion", "responseId", "createTime")
		out["candidates"] = []any{map[string]any{"index": 0, "finishReason": "SAFETY", "content": map[string]any{"role": "model", "parts": []any{map[string]string{"text": text}}}}}
	case "interactions":
		// The refusal in the route's own shape: a completed interaction
		// whose only step is the refusal text, with the provider's usage.
		out["object"] = "interaction"
		keep(out, "object", "model", "usage", "created", "updated", "service_tier")
		out["status"] = "completed"
		out["steps"] = []any{map[string]any{"type": "model_output", "content": []any{map[string]string{"type": "text", "text": text}}}}
	case "messages":
		out["type"], out["role"] = "message", "assistant"
		keep(out, "id", "type", "role", "model", "usage")
		out["content"] = []any{map[string]string{"type": "text", "text": text}}
		out["stop_reason"], out["stop_sequence"] = "refusal", nil
	case "responses":
		if string(doc["object"]) == `"response.compaction"` {
			// A refused compaction keeps its own shape: the window is
			// the refusal alone, with the provider's usage.
			keep(out, "object", "created_at", "usage")
			out["id"] = "resp_" + corekit.RandomHex(16)
			out["output"] = []any{responsesMessageItem("msg_"+corekit.RandomHex(16), text, "completed")}
			break
		}
		out["object"] = "response"
		keep(out, "object", "created_at", "model", "usage", "instructions", "max_output_tokens", "max_tool_calls", "metadata", "parallel_tool_calls",
			"reasoning", "service_tier", "store", "temperature", "text", "tool_choice", "tools", "top_logprobs", "top_p", "truncation", "user",
			"safety_identifier", "prompt_cache_key", "background")
		out["id"] = "resp_" + corekit.RandomHex(16)
		out["status"], out["error"], out["previous_response_id"] = "incomplete", nil, nil
		out["incomplete_details"] = map[string]string{"reason": "content_filter"}
		out["output"] = []any{responsesMessageItem("msg_"+corekit.RandomHex(16), text, "completed")}
	default:
		out["object"] = "chat.completion"
		keep(out, "id", "object", "created", "model", "usage", "system_fingerprint", "service_tier")
		var choices []map[string]json.RawMessage
		_ = json.Unmarshal(doc["choices"], &choices)
		list := make([]any, 0, max(1, len(choices)))
		for i := 0; i < max(1, len(choices)); i++ {
			index := json.RawMessage(strconv.Itoa(i))
			if i < len(choices) {
				var n int
				if json.Unmarshal(choices[i]["index"], &n) == nil && n >= 0 {
					index = json.RawMessage(strconv.Itoa(n))
				}
			}
			list = append(list, map[string]any{"index": index, "message": map[string]any{"role": "assistant", "content": text, "refusal": nil},
				"logprobs": nil, "finish_reason": "content_filter"})
		}
		out["choices"] = list
	}
	return json.Marshal(out)
}
