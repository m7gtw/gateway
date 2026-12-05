package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// What the core keeps of the evaluation family: the names of its
// flags and permissions, the session and scope checks of an evals route,
// and the small helpers the explorers, the request path and the family all
// use. Nothing here reads the family's own code, so the core builds without
// it; the family reaches these through its host once it is a module.

func sideBytes(side *contentSide) ([]byte, error) {
	if side.Encoding == "base64" {
		return base64.StdEncoding.DecodeString(side.Body)
	}
	return []byte(side.Body), nil
}

// evaluationInput is the conversation of a request body as a list of
// messages, the shape judges and datasets already read. Instructions that
// travel outside the list (system, instructions, systemInstruction) come
// first, as a system message.
func evaluationInput(dialect string, body []byte) (json.RawMessage, bool) {
	var req map[string]json.RawMessage
	if json.Unmarshal(body, &req) != nil {
		return nil, false
	}
	var messages []json.RawMessage
	lead := func(field string) {
		if raw, ok := req[field]; ok && string(raw) != "null" {
			m, _ := json.Marshal(map[string]json.RawMessage{"role": json.RawMessage(`"system"`), "content": raw})
			messages = append(messages, m)
		}
	}
	list := func(field string) bool {
		var items []json.RawMessage
		if json.Unmarshal(req[field], &items) != nil {
			return false
		}
		messages = append(messages, items...)
		return true
	}
	switch dialect {
	case "chat":
		if !list("messages") {
			return nil, false
		}
	case "messages":
		lead("system")
		if !list("messages") {
			return nil, false
		}
	case "responses":
		lead("instructions")
		if !list("input") {
			// A plain string input is one user message.
			var text string
			if json.Unmarshal(req["input"], &text) != nil {
				return nil, false
			}
			m, _ := json.Marshal(map[string]string{"role": "user", "content": text})
			messages = append(messages, m)
		}
	case "generate_content":
		lead("systemInstruction")
		lead("system_instruction")
		if !list("contents") {
			return nil, false
		}
	default:
		return nil, false
	}
	if len(messages) == 0 {
		return nil, false
	}
	out, err := json.Marshal(messages)
	return out, err == nil
}

// answerToolCalls renders the tool calls of a buffered answer as
// "tool call: name(arguments)" lines, in the API the client called.
func answerToolCalls(operation string, body []byte) string {
	var calls []string
	add := func(name string, args json.RawMessage) {
		if name == "" {
			return
		}
		a := strings.TrimSpace(string(args))
		var s string
		if json.Unmarshal(args, &s) == nil {
			a = s
		}
		calls = append(calls, "tool call: "+name+"("+a+")")
	}
	switch operation {
	case "chat":
		var resp struct {
			Choices []struct {
				Message struct {
					ToolCalls []struct {
						Function struct {
							Name      string          `json:"name"`
							Arguments json.RawMessage `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"message"`
			} `json:"choices"`
		}
		if json.Unmarshal(body, &resp) == nil && len(resp.Choices) > 0 {
			for _, c := range resp.Choices[0].Message.ToolCalls {
				add(c.Function.Name, c.Function.Arguments)
			}
		}
	case "messages":
		var resp struct {
			Content []struct {
				Type  string          `json:"type"`
				Name  string          `json:"name"`
				Input json.RawMessage `json:"input"`
			} `json:"content"`
		}
		if json.Unmarshal(body, &resp) == nil {
			for _, p := range resp.Content {
				if p.Type == "tool_use" {
					add(p.Name, p.Input)
				}
			}
		}
	case "responses":
		var resp struct {
			Output []struct {
				Type      string          `json:"type"`
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"output"`
		}
		if json.Unmarshal(body, &resp) == nil {
			for _, item := range resp.Output {
				if item.Type == "function_call" {
					add(item.Name, item.Arguments)
				}
			}
		}
	case "generate_content":
		var resp struct {
			Candidates []struct {
				Content struct {
					Parts []struct {
						FunctionCall *struct {
							Name string          `json:"name"`
							Args json.RawMessage `json:"args"`
						} `json:"functionCall"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		if json.Unmarshal(body, &resp) == nil && len(resp.Candidates) > 0 {
			for _, p := range resp.Candidates[0].Content.Parts {
				if p.FunctionCall != nil {
					add(p.FunctionCall.Name, p.FunctionCall.Args)
				}
			}
		}
	}
	return strings.Join(calls, "\n")
}

// answerText is the text of a buffered answer in the API the client
// called. Tool calls and reasoning are not part of it, as in a stream.
func answerText(operation string, body []byte) string {
	switch operation {
	case "chat":
		text, _, _ := evaltypes.ChatContent(body)
		return text
	case "messages":
		var resp struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		}
		if json.Unmarshal(body, &resp) != nil {
			return ""
		}
		var b strings.Builder
		for _, part := range resp.Content {
			if part.Type == "text" {
				b.WriteString(part.Text)
			}
		}
		return b.String()
	case "responses":
		var resp struct {
			Output []struct {
				Type    string `json:"type"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"output"`
		}
		if json.Unmarshal(body, &resp) != nil {
			return ""
		}
		var b strings.Builder
		for _, item := range resp.Output {
			if item.Type != "message" {
				continue
			}
			for _, part := range item.Content {
				if part.Type == "output_text" {
					b.WriteString(part.Text)
				}
			}
		}
		return b.String()
	case "generate_content":
		var resp struct {
			Candidates []struct {
				Content struct {
					Parts []struct {
						Text    string `json:"text"`
						Thought bool   `json:"thought"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		if json.Unmarshal(body, &resp) != nil || len(resp.Candidates) == 0 {
			return ""
		}
		var b strings.Builder
		for _, part := range resp.Candidates[0].Content.Parts {
			if !part.Thought {
				b.WriteString(part.Text)
			}
		}
		return b.String()
	}
	return ""
}

func (s *Server) evalReady(w http.ResponseWriter, r *http.Request, write bool) (adminSession, evaltypes.Scope, bool) {
	if !s.current(r).Features["evals"] {
		problem(w, 404, "feature_disabled", "Evals are disabled")
		return adminSession{}, evaltypes.Scope{}, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Evals storage unavailable", errNoStorage)
		return adminSession{}, evaltypes.Scope{}, false
	}
	if !s.requireSession(w, r, write) {
		return adminSession{}, evaltypes.Scope{}, false
	}
	session, _ := s.readSession(r)
	switch {
	case session.Role == "admin":
		return session, evaltypes.Scope{All: true, Store: s.store}, true
	case !write && session.Role == "viewer":
		return session, evaltypes.Scope{All: true, Store: s.store}, true
	case write:
		return session, evaltypes.Scope{Teams: corekit.KeyAdminTeams(s.current(r), session), Store: s.store}, true
	default:
		// A read: the session's teams and, for an organization
		// administrator, what was recorded in its organization.
		return session, evaltypes.Scope{Teams: readerScope(session), Store: s.store}, true
	}
}

// evalScopeNamed is the read scope for one team named by the request: the team for a
// reader of every team or of that team (as this route's own plan checks
// left the scope), and for an organization administrator whose scope still
// holds its organization, a team outside its teams as that team's rows of
// the organization. A team of the organization that a plan left out of the
// scope is refused like any team outside the session.
func evalScopeNamed(e evaltypes.Scope, session adminSession, team string) ([]string, bool) {
	if !corekit.SafeIdentityID.MatchString(team) {
		return nil, false
	}
	if e.All || corekit.ContainsString(e.Teams, team) {
		return []string{team}, true
	}
	// The organization read whole, or (a team of now left out by a plan)
	// the teams that left it one by one. A scope with neither lost the
	// organization path to a plan, or could not list the teams that left:
	// both refuse.
	if corekit.ContainsString(session.TeamIDs, team) || !corekit.ContainsString(e.Teams, store.OrganizationScope(session.OrganizationID)) && !corekit.ContainsString(e.Teams, store.OrganizationTeamScope(session.OrganizationID, team)) {
		return nil, false
	}
	return readerTeamScope(session, team)
}

// evalScopeRecordedIn resolves the one team a statistic is computed for (score
// analytics, agreement): "" for a team the scope reads as a team (its rows
// of its current organization), and the session's organization for a team
// that left it, read by its administrator as what the team recorded
// there. false: the session may not name the team.
func evalScopeRecordedIn(e evaltypes.Scope, session adminSession, team string) (string, bool) {
	if e.All {
		return "", true
	}
	named, admitted := evalScopeNamed(e, session, team)
	if !admitted {
		return "", false
	}
	if _, _, pairs := store.SplitReaderScope(named); len(pairs) == 1 {
		return pairs[0][0], true
	}
	return "", true
}

// evalScopeNarrowed applies ?team_id= to the scope of a list of recorded rows
// (runs, scores, captures): the rows of that team alone, for a team the
// scope reads or, for an organization administrator, a team that left
// (named). It answers the refusal itself.
func evalScopeNarrowed(e evaltypes.Scope, w http.ResponseWriter, r *http.Request, session adminSession) (evaltypes.Scope, bool) {
	values := r.URL.Query()["team_id"]
	if len(values) == 0 || len(values) == 1 && values[0] == "" {
		return e, true
	}
	named, admitted := evalScopeNamed(e, session, values[0])
	if len(values) != 1 || !admitted {
		problem(w, 403, "team_forbidden", "This team is outside the session's teams")
		return e, false
	}
	return evaltypes.Scope{Teams: named, Store: e.Store}, true
}

// evalScopeWritableTeam checks that the session may write objects of team and that
// the team exists: an object for a typo'd team would be orphaned.
func evalScopeWritableTeam(e evaltypes.Scope, w http.ResponseWriter, team string) bool {
	if !evalScopeWritable(e, w, team) {
		return false
	}
	ok, err := e.Store.TeamActive(context.Background(), team)
	if err != nil || !ok {
		problem(w, 400, "team_not_found", "Choose an active team")
		return false
	}
	return true
}

func evalScopeWritable(e evaltypes.Scope, w http.ResponseWriter, team string) bool {
	if team == "" || !corekit.SafeIdentityID.MatchString(team) {
		problem(w, 400, "invalid_request", "team_id is required")
		return false
	}
	if !e.All && !corekit.ContainsString(e.Teams, team) {
		problem(w, 403, "team_forbidden", "This team is outside the session administration")
		return false
	}
	return true
}

func (s *Server) evalProblem(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrIdentityNotFound):
		problem(w, 404, "not_found", "Not found")
	case errors.Is(err, store.ErrIdentityExists):
		problem(w, 409, "duplicate", "An object with this name or ID already exists")
	case errors.Is(err, store.ErrEvalState):
		problem(w, 409, "invalid_state", "The object state does not allow this action")
	case errors.Is(err, store.ErrEvalAmbiguous):
		problem(w, 409, "ambiguous_name", "Several runs have this name; use the run ID")
	case errors.Is(err, store.ErrEvalFull):
		problem(w, 409, "run_full", "The run reached its item limit (2000)")
	default:
		s.failAs(w, r, "eval_storage_failed", 503, "storage_unavailable", "Evals storage unavailable", err)
	}
}

// inputProblem answers the error of an input check: its own message for a
// validation failure; a fixed one, with the cause logged, when the database
// refused the bytes of a value; evalProblem (logged, fixed message) for
// anything else.
func (s *Server) inputProblem(w http.ResponseWriter, r *http.Request, err error, status int, code string) {
	var bad invalidInput
	switch {
	case errors.As(err, &bad):
		// gateway:problem-client input validation callers supply only status 400 or 404
		problem(w, status, code, bad.Msg)
	case store.IsInvalidInput(err):
		s.log.WarnContext(r.Context(), "eval_input_refused_by_storage", "code", code, "error", err)
		// gateway:problem-client input validation callers supply only status 400 or 404
		problem(w, status, code, "The request names a target or value that is not valid")
	default:
		s.evalProblem(w, r, err)
	}
}

// evalCostVisible says whether a reader sees experiment costs: the same
// rule as the request journey's valuation (usage_valuation and
// analytics:read), so the Evals screens never show an amount the request
// log would hide.
func (s *Server) evalCostVisible(r *http.Request, session adminSession) bool {
	return s.current(r).Features["usage_valuation"] && effectiveConsolePermissions(session)["analytics:read"]
}

// boundedBuffer keeps at most captureMaxBytes+1 bytes of a response copy.
type boundedBuffer struct{ bytes.Buffer }

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if room := evaltypes.CaptureMaxBytes + 1 - b.Len(); room > 0 {
		if len(p) > room {
			b.Buffer.Write(p[:room])
		} else {
			b.Buffer.Write(p)
		}
	}
	return len(p), nil
}

// evalKey authenticates a key with scope and requires a team: datasets and
// runs belong to teams, and the key's team is the only one it reaches.
func (s *Server) evalKey(w http.ResponseWriter, r *http.Request, scope string) *config.Key {
	c := s.current(r)
	if !c.Features["evals"] || !c.Features["evals_public_api"] {
		problem(w, 404, "feature_disabled", "The public evals API is disabled")
		return nil
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Evals storage unavailable", errNoStorage)
		return nil
	}
	k := s.callerFor(w, r, scope)
	if k == nil {
		return nil
	}
	if k.Team == "" {
		problem(w, 403, "team_required", "Datasets and runs belong to a team; use a key of a team")
		return nil
	}
	return k
}

// decodeEvalBody decodes one strict JSON object of at most limit bytes.
func decodeEvalBody(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(dst) != nil || d.Decode(new(any)) != io.EOF {
		problem(w, 400, "invalid_request", "Invalid JSON body (unknown field or too large)")
		return false
	}
	return true
}

// requestOrigin classifies a request by how it entered: the gateway's own
// judge, experiment, evaluator test, shadow copy or helper call, a console
// Playground request, or a client. Only a call the gateway makes to itself
// in process, or a request the console Playground route made from an
// authenticated session, can be anything but app: a client may send any
// X-Request-Id, header or body field, and none of them is read here.
//
// The links set by the call site come first: a helper call
// is helper whoever's key it runs as (a guardrail inside an experiment is
// the gateway's feature call, billed to the team), a fallback attempt
// keeps its caller's origin and a batch line is the submitter's app.
func requestOrigin(r *http.Request, u *usageState) string {
	internal := isInternalCall(r)
	link := callLinkOf(r.Context())
	switch {
	case shadowCall(r):
		return "shadow"
	case link != nil && link.helperKind != "":
		return "helper"
	case link != nil && link.origin != "":
		return link.origin
	case internal && strings.HasPrefix(u.keyID, "evaltest:"):
		return "playground"
	// A judge's call: a live rule's principal, or an experiment judge's
	// call, marked in its context by the judge (never read from the
	// request ID, which carries the user-chosen dataset item ID).
	case internal && (strings.HasPrefix(u.keyID, "eval:rule:") || strings.HasPrefix(u.keyID, "eval:") && (inJudgeRun(r.Context()) || judgeCall(r.Context()))):
		return "evaluation"
	case internal && strings.HasPrefix(u.keyID, "eval:"):
		return "experiment"
	case internal || u.internalOrigin:
		return "helper"
	case playgroundSessionCall(r):
		return "playground"
	}
	return "app"
}

// usageOrigin is the origin stored on the request log row: empty (read as
// app) with the flag off, so a row is exactly the row of before.
func usageOrigin(c *config.Config, r *http.Request, u *usageState) string {
	if !evaltypes.TracingOn(c) {
		return ""
	}
	return requestOrigin(r, u)
}

// validOrigin accepts the origin filter of a read.
func validOrigin(v string) bool {
	for _, o := range store.UsageOrigins {
		if v == o {
			return true
		}
	}
	return false
}

type experimentItemNextKey struct{}

type experimentItemKey struct{}

func withExperimentItem(ctx context.Context, m *evaltypes.ExperimentItemMark) context.Context {
	return context.WithValue(ctx, experimentItemNextKey{}, m)
}

// innerExperimentItem moves the mark of ctx onto the inner call's context.
func innerExperimentItem(ctx, inner context.Context) context.Context {
	m, _ := ctx.Value(experimentItemNextKey{}).(*evaltypes.ExperimentItemMark)
	return context.WithValue(context.WithValue(inner, experimentItemNextKey{}, (*evaltypes.ExperimentItemMark)(nil)), experimentItemKey{}, m)
}

func experimentItemOf(ctx context.Context) *evaltypes.ExperimentItemMark {
	m, _ := ctx.Value(experimentItemKey{}).(*evaltypes.ExperimentItemMark)
	if m == nil || callLinkOf(ctx) != nil && callLinkOf(ctx).helperKind != "" {
		return nil
	}
	return m
}

// invalidInput is a validation failure written for the client. Any other
// error of a check is a storage failure, whose text (database internals)
// must never reach the client.
type invalidInput = eehooks.EvalInvalidInput

// inJudgeRun reports a context inside a traced judge run (the evaluation
// module puts the run there, and never a nil one).
func inJudgeRun(ctx context.Context) bool {
	return evaltypes.JudgeRun(ctx) != nil
}

// judgeCall reports a call made by a judge (live rule, experiment or
// evaluator test), whatever the team's plan.
func judgeCall(ctx context.Context) bool { return evaltypes.JudgeCall(ctx) }

func captureFactsOf(r *http.Request) evaltypes.CaptureFacts {
	u := usageFor(r)
	if u == nil {
		return evaltypes.CaptureFacts{}
	}
	f := evaltypes.CaptureFacts{KeyID: u.keyID, EndUser: u.endUser, Session: u.sessionID, Tags: map[string]string{}}
	for k, v := range u.tags {
		f.Tags[k] = v
	}
	return f
}

// attachResults adds each result to the span it judged: the result's span,
// else its request's span, else the trace's root; as an event and as
// counts on the span's attributes.
func attachResults(spans []store.SpanRow, results []evaltypes.EvaluationView) {
	if len(spans) == 0 || len(results) == 0 {
		return
	}
	byID, byRequest, root := map[string]int{}, map[string]int{}, -1
	for i, sp := range spans {
		byID[sp.SpanID] = i
		if sp.Kind == store.SpanKindRequest && sp.RequestID != "" {
			byRequest[sp.RequestID] = i
		}
		if sp.ParentSpanID == "" && root < 0 {
			root = i
		}
	}
	if root < 0 {
		root = 0
	}
	type acc struct {
		events      []map[string]any
		count, fail int
		dropped     int
	}
	per := map[int]*acc{}
	for _, res := range results {
		if res.Scope == "session" || res.Scope == "run" {
			continue
		}
		// A trace result judges the whole trace: its root.
		i, ok := byID[res.SpanID]
		if !ok && res.Scope != "trace" {
			i, ok = byRequest[res.RequestID]
		}
		if !ok {
			i = root
		}
		a := per[i]
		if a == nil {
			a = &acc{}
			per[i] = a
		}
		a.count++
		if res.Assessment == "fail" && res.Status == "ok" {
			a.fail++
		}
		if len(a.events) == maxResultEventsPerSpan {
			a.dropped++
			continue
		}
		a.events = append(a.events, map[string]any{"name": "gen_ai.evaluation.result", "time": res.CreatedAt.UTC().Format(time.RFC3339Nano), "attributes": evaltypes.ResultAttributes(res.EvalScore)})
	}
	for i, a := range per {
		sp := &spans[i]
		var events []map[string]any
		if len(sp.Events) > 0 {
			_ = json.Unmarshal(sp.Events, &events)
		}
		sp.Events, _ = json.Marshal(append(events, a.events...))
		attrs := map[string]any{}
		if len(sp.Attributes) > 0 {
			_ = json.Unmarshal(sp.Attributes, &attrs)
		}
		attrs["gateway.evaluation.count"], attrs["gateway.evaluation.fail_count"] = a.count, a.fail
		if a.dropped > 0 {
			attrs["gateway.evaluation.events_dropped"] = a.dropped
		}
		sp.Attributes, _ = json.Marshal(attrs)
	}
}

// attachJudgeLinks adds, to each span a traced judge judged, the
// evaluated_by link to the judge's own span: the other side of the judge
// span's stored evaluates link, derived from the result row (a stored
// span is never rewritten). At most maxSpanLinks links per span.
func attachJudgeLinks(spans []store.SpanRow, results []evaltypes.EvaluationView) {
	if len(spans) == 0 {
		return
	}
	byID, byRequest, root := map[string]int{}, map[string]int{}, 0
	for i, sp := range spans {
		byID[sp.SpanID] = i
		if sp.Kind == store.SpanKindRequest && sp.RequestID != "" {
			byRequest[sp.RequestID] = i
		}
	}
	for i, sp := range spans {
		if sp.ParentSpanID == "" {
			root = i
			break
		}
	}
	added := map[int][]map[string]string{}
	for _, res := range results {
		if res.JudgeTraceID == "" || res.JudgeTraceID == spans[0].TraceID || res.Scope == "session" || res.Scope == "run" {
			continue
		}
		i, ok := byID[res.SpanID]
		if !ok && res.Scope != "trace" {
			i, ok = byRequest[res.RequestID]
		}
		if !ok {
			i = root
		}
		added[i] = append(added[i], map[string]string{"trace_id": res.JudgeTraceID, "span_id": evaltypes.JudgeSpanID(res.JudgeTraceID), "relation": "evaluated_by"})
	}
	for i, links := range added {
		var have []map[string]string
		if len(spans[i].Links) > 0 {
			_ = json.Unmarshal(spans[i].Links, &have)
		}
		have = append(have, links...)
		if len(have) > maxSpanLinks {
			have = have[:maxSpanLinks]
		}
		spans[i].Links, _ = json.Marshal(have)
	}
}

// maxSpanLinks is the stored span's bound on links.
const maxSpanLinks = 8

// The bounds of the result events a span carries.
const (
	maxResultEventsPerSpan = 20
)
