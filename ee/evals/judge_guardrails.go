package evals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Judge-backed guardrails (judge_guardrails). A guardrail with
// provider type judge runs one of the gateway's evaluators on the text it
// checks, inside the request, through the same provider-guardrail path as
// every other external check: block or monitor mode, input or output
// stage, the guardrail's timeout, and on_error for a judge that cannot
// answer. The evaluator's published version decides: a fail assessment is
// one finding, a pass or none is no finding, so a request is blocked only
// on a verdict or by the explicit on_error: block.
//
// The judge's model call is a helper call (kind guardrail) of the
// request's own team, made as the caller narrowed to the judge alias, so
// it is budgeted, rate-limited and priced like any traffic of the team; it
// carries the request as its parent and is the child of the guardrail's
// span. A call a judge makes (judgeCall) is never checked by a judge
// guardrail, so a guardrail on the judge's own alias cannot recurse.
// Every decision is written, off the request path, as an evaluation
// result on the request with its judge cost from the ledger.

// judgeGuardrailCacheTTL bounds how long a resolved evaluator is reused:
// a publish or a pause reaches the request path within it.
const judgeGuardrailCacheTTL = 15 * time.Second

// judgeGuardrailWriteSlots bounds the result writes in flight; past it a
// result is dropped (counted), never the request held.
const judgeGuardrailWriteSlots = 64

var (
	errJudgeGuardrailOff        = errors.New("judge guardrails are off (judge_guardrails or evaluators)")
	errJudgeGuardrailPlan       = errors.New("the team's plan does not include judge_guardrails")
	errJudgeGuardrailEvaluator  = errors.New("the guardrail's evaluator does not exist, is not published or is disabled")
	errJudgeGuardrailScope      = errors.New("the guardrail's evaluator belongs to another organization than the request's team")
	errJudgeGuardrailType       = errors.New("the guardrail's evaluator is JavaScript, or a decision model while judge_guardrail_decision_models is off")
	errJudgeGuardrailAssessment = errors.New("the guardrail's evaluator has no pass criteria, so its verdict is neither pass nor fail")
)

// judgeGuardrailReason is the bounded reason a failed check records.
func judgeGuardrailReason(err error) string {
	switch {
	case errors.Is(err, errJudgeGuardrailOff):
		return "judge_guardrails_off"
	case errors.Is(err, errJudgeGuardrailPlan):
		return "not_entitled"
	case errors.Is(err, errJudgeGuardrailEvaluator):
		return "evaluator_unavailable"
	case errors.Is(err, errJudgeGuardrailScope):
		return "evaluator_out_of_scope"
	case errors.Is(err, errJudgeGuardrailType):
		return "evaluator_type_unsupported"
	case errors.Is(err, errJudgeGuardrailAssessment):
		return "no_pass_criteria"
	case errors.Is(err, evaltypes.ErrGuardrailTextTooLarge):
		return "text_too_large"
	case errors.Is(err, evaltypes.ErrGuardrailCheckCutShort):
		return "cut_short"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	}
	if refused, budget := judgeRefusal(err); budget {
		return "judge_budget_refused"
	} else if refused {
		return "judge_refused"
	}
	return "judge_failed"
}

type judgeGuardEntry struct {
	def store.EvalEvaluator
	out evaltypes.EvaluatorOutput
	err error
	at  time.Time
	// snapshot is the configuration the definition was checked against:
	// a new one checks it again.
	snapshot any
}

// judgeGuardrailState holds the resolved evaluators and the write slots.
type judgeGuardrailState struct {
	mu      sync.Mutex
	entries map[string]judgeGuardEntry
	slots   chan struct{}
	dropped atomic.Uint64
	// warned rate-limits the misconfiguration warning.
	warned map[string]time.Time
	// now and onResult are test seams.
	now func() time.Time
}

func (s *module) judgeGuardState() *judgeGuardrailState {
	if st := s.st().judgeGuards.Load(); st != nil {
		return st
	}
	s.st().judgeGuards.CompareAndSwap(nil, &judgeGuardrailState{entries: map[string]judgeGuardEntry{}, slots: make(chan struct{}, judgeGuardrailWriteSlots), now: time.Now})
	return s.st().judgeGuards.Load()
}

// judgeGuardEvaluator resolves the published version of an evaluator,
// cached for judgeGuardrailCacheTTL (a failed read is not cached).
func (s *module) judgeGuardEvaluator(ctx context.Context, c *config.Config, id string) (store.EvalEvaluator, evaltypes.EvaluatorOutput, error) {
	st := s.judgeGuardState()
	st.mu.Lock()
	e, ok := st.entries[id]
	st.mu.Unlock()
	if ok && st.now().Sub(e.at) < judgeGuardrailCacheTTL && e.snapshot == any(c.Snapshot()) {
		return e.def, e.out, e.err
	}
	def, out, err := s.loadJudgeGuardEvaluator(ctx, c, id)
	var storage bool
	if err != nil && !errors.Is(err, errJudgeGuardrailEvaluator) && !errors.Is(err, errJudgeGuardrailType) && !errors.Is(err, errJudgeGuardrailAssessment) {
		storage = true
	}
	if !storage {
		st.mu.Lock()
		if len(st.entries) >= 256 {
			st.entries = map[string]judgeGuardEntry{}
		}
		st.entries[id] = judgeGuardEntry{def: def, out: out, err: err, at: st.now(), snapshot: c.Snapshot()}
		st.mu.Unlock()
	}
	return def, out, err
}

func (s *module) loadJudgeGuardEvaluator(ctx context.Context, c *config.Config, id string) (store.EvalEvaluator, evaltypes.EvaluatorOutput, error) {
	if s.Store() == nil {
		return store.EvalEvaluator{}, evaltypes.EvaluatorOutput{}, errJudgeGuardrailEvaluator
	}
	head, err := s.Store().GetEvaluator(ctx, id, true, nil)
	if errors.Is(err, store.ErrIdentityNotFound) {
		return head, evaltypes.EvaluatorOutput{}, errJudgeGuardrailEvaluator
	}
	if err != nil {
		return head, evaltypes.EvaluatorOutput{}, err
	}
	if head.PublishedVersion == nil || head.Status == store.EvaluatorDisabled || head.Status == "draft" {
		return head, evaltypes.EvaluatorOutput{}, errJudgeGuardrailEvaluator
	}
	version, err := s.Store().EvaluatorVersionOf(ctx, id, *head.PublishedVersion)
	if errors.Is(err, store.ErrIdentityNotFound) {
		return head, evaltypes.EvaluatorOutput{}, errJudgeGuardrailEvaluator
	}
	if err != nil {
		return head, evaltypes.EvaluatorOutput{}, err
	}
	def, err := version.Evaluator()
	if err != nil {
		return head, evaltypes.EvaluatorOutput{}, errJudgeGuardrailEvaluator
	}
	if isJSEvaluator(def) || s.decisionJudge(def.JudgeModel) && !c.Features[judgeGuardrailDecisionsFlag] {
		return def, evaltypes.EvaluatorOutput{}, errJudgeGuardrailType
	}
	out, err := s.checkEvaluatorDefinition(c, &def)
	if err != nil {
		return def, out, errJudgeGuardrailEvaluator
	}
	if out.Pass == nil && out.DataType != "boolean" {
		return def, out, errJudgeGuardrailAssessment
	}
	return def, out, nil
}

// judgeGuardrailPlanOn reports whether the request's team may run judge
// guardrails: with plan entitlements, its plan must include the right.
func (s *module) judgeGuardrailPlanOn(ctx context.Context, c *config.Config, team string) (bool, error) {
	if !c.Features["feature_plan_entitlements"] {
		return true, nil
	}
	if on, known := s.AdmittedFeature(ctx, team, evaltypes.JudgeGuardrailsFlag); known {
		return on, nil
	}
	teams, err := s.TeamsWithPlanFeature(ctx, c, evaltypes.JudgeGuardrailsFlag, []string{team})
	return len(teams) == 1, err
}

// judgeGuardrailInScope: an evaluator of the request's team, or of a team
// in the same organization as the request's team. Nothing else may judge
// a team's text: a definition is the tenant's.
func (s *module) judgeGuardrailInScope(ctx context.Context, evaluatorTeam, team string) (bool, error) {
	if evaluatorTeam == team {
		return true, nil
	}
	if team == "" || evaluatorTeam == "" {
		return false, nil
	}
	a, err := s.RecordedOrganization(ctx, evaluatorTeam)
	if err != nil {
		return false, err
	}
	b, err := s.RecordedOrganization(ctx, team)
	if err != nil {
		return false, err
	}
	return a != "" && a == b, nil
}

// checkJudge is the judge provider type: one evaluator run on the checked
// text, a fail assessment being one finding. It never returns findings
// without a verdict.
func (s *module) checkJudge(ctx context.Context, g config.Guardrail, texts []string, call eehooks.GuardCall) (int, []string, error) {
	started := time.Now()
	c := s.Running()
	stage := "input"
	if call.Output() {
		stage = "output"
	}
	// The guardrail's own span: the judge's request is its child.
	parent := telemetry.FromContext(ctx)
	span := parent.Child()
	if parent.TraceID == "" {
		span = telemetry.SpanContext{}
	}
	fact := evaltypes.JudgeGuardFact{Guardrail: g.ID, Stage: stage, SpanID: span.SpanID, Evaluator: g.Provider.Evaluator}
	var def store.EvalEvaluator
	var out evaltypes.EvaluatorOutput
	var verdict judgeVerdict
	assessment, err := func() (string, error) {
		switch {
		case !c.Features[evaltypes.JudgeGuardrailsFlag] || !evaltypes.EvaluatorsOn(c):
			return "", errJudgeGuardrailOff
		case call.Caller == nil:
			return "", errors.New("a judge guardrail needs an authenticated caller")
		}
		var err error
		def, out, err = s.judgeGuardEvaluator(ctx, c, g.Provider.Evaluator)
		if err != nil {
			return "", err
		}
		caller := *call.Caller
		team := call.Team
		if call.Console && team == "" {
			// A console test of the guardrail runs the judge as the
			// evaluator's own service account, as the evaluator's test
			// pane does: no client team is involved.
			principal := evaluatorPrincipal(def.ID)
			caller, team = config.Key{ID: principal, Principal: principal, Kind: "service_account", Team: def.TeamID}, def.TeamID
		}
		on, err := s.judgeGuardrailPlanOn(ctx, c, team)
		if err != nil {
			return "", err
		}
		if !on {
			return "", errJudgeGuardrailPlan
		}
		inScope, err := s.judgeGuardrailInScope(ctx, def.TeamID, team)
		if err != nil {
			return "", err
		}
		if !inScope {
			return "", errJudgeGuardrailScope
		}
		text := strings.TrimSpace(strings.Join(texts, "\n"))
		if utf8.RuneCountInString(text) > g.Provider.JudgeMaxInputChars() {
			return "", fmt.Errorf("%w: the judge guardrail reads at most %d characters", evaltypes.ErrGuardrailTextTooLarge, g.Provider.JudgeMaxInputChars())
		}
		// What the evaluator reads: {{output}} is the checked text at
		// either stage; {{input}} is the request text at input and empty
		// at output (the answer is judged on its own).
		src := judgeSources{Output: text}
		if !call.Output() {
			src.Input, _ = json.Marshal(text)
		}
		judged := def
		maxTokens := g.Provider.JudgeMaxTokens()
		judged.MaxTokens = &maxTokens
		narrowed := caller
		narrowed.AllowedModels = []string{def.JudgeModel}
		narrowed.Scopes = []string{"route:chat"}
		if s.decisionJudge(def.JudgeModel) {
			// A decision model answers on its own route.
			narrowed.Scopes = []string{"route:systemone"}
		}
		// Not a GuardrailCall: unlike a moderation alias, which the
		// operator chooses, the judge alias comes from a tenant's
		// evaluator, so the team's ceiling, its plan and the alias's
		// model policies all apply to it; a refusal goes through on_error.
		jctx := s.HelperContext(ctx, evaltypes.HelperGuardrail, call.RequestID)
		if span.TraceID != "" {
			jctx = telemetry.ContextWithSpan(jctx, span)
		}
		jctx = context.WithValue(context.WithValue(jctx, judgeCallerKey{}, &narrowed), judgeAttemptsKey{}, 1)
		jctx = context.WithValue(jctx, judgeYesKey{}, g.Provider.MinScore())
		rid := call.RequestID + ".guardrail-judge"
		if call.Output() {
			rid = call.RequestID + ".guardrail-judge-output"
		}
		verdict, err = s.judge(jctx, judged, out, src, narrowed.Principal, rid)
		if err != nil {
			// The judge's one attempt was sent: its row (if any) carries
			// the attempt suffix. A check that failed before it sent
			// anything names no judge request and records no cost.
			verdict.RequestID = rid + ".0"
			return "", err
		}
		fact.JudgeRequest = verdict.RequestID
		sc := store.EvalScore{}
		applyVerdict(&sc, def, out, verdict)
		return sc.Assessment, nil
	}()
	if err != nil && errors.Is(context.Cause(ctx), evaltypes.ErrGuardrailCheckCutShort) {
		// Another check of the stage refused the request while this judge
		// was still answering: no verdict and no failure of the judge.
		err = evaltypes.ErrGuardrailCheckCutShort
	}
	ended := time.Now()
	cutShort := errors.Is(err, evaltypes.ErrGuardrailCheckCutShort)
	fact.Assessment = assessment
	switch {
	case cutShort:
		fact.Assessment = "none"
	case err != nil:
		fact.Assessment = "error"
	}
	s.NoteJudgeGuardFact(ctx, fact)
	if span.TraceID != "" && s.Tracer() != nil {
		status := 200
		if err != nil && !cutShort {
			status = 500
		}
		attrs := map[string]any{"gateway.guardrail.id": g.ID, "gateway.guardrail.stage": stage, "gateway.guardrail.mode": map[bool]string{true: "monitor", false: "block"}[g.Monitor()],
			"gateway.evaluation.evaluator.id": g.Provider.Evaluator, "gateway.evaluation.assessment": fact.Assessment}
		if err != nil {
			attrs["gateway.guardrail.error"] = judgeGuardrailReason(err)
		}
		s.Tracer().Record(telemetry.Span{Context: span, Name: corekit.BoundText("guardrail "+g.ID+" "+stage, 200), Kind: 1, Started: started, Ended: ended, StatusCode: status, RequestID: call.RequestID, Attributes: attrs})
	}
	switch {
	case errors.Is(err, errJudgeGuardrailOff), errors.Is(err, errJudgeGuardrailPlan), errors.Is(err, errJudgeGuardrailEvaluator), errors.Is(err, errJudgeGuardrailScope), errors.Is(err, errJudgeGuardrailType), errors.Is(err, errJudgeGuardrailAssessment):
		s.judgeGuardMisconfigured(ctx, g, judgeGuardrailReason(err))
	}
	s.recordJudgeGuardResult(ctx, g, stage, call, def, out, verdict, assessment, err, ended.Sub(started), parent)
	if err != nil {
		return 0, nil, err
	}
	if assessment == "fail" {
		return 1, []string{"judge_fail"}, nil
	}
	return 0, nil, nil
}

// judgeCallerKey makes a judge call as this caller instead of the
// evaluator's own service account (a judge guardrail bills the request's
// team); judgeAttemptsKey bounds the judge's attempts; judgeYesKey is the
// probability from which a decision model's yes/no answer counts as yes
// (the guardrail's score_threshold).
type judgeCallerKey struct{}
type judgeAttemptsKey struct{}
type judgeYesKey struct{}

// recordJudgeGuardResult writes the check as an evaluation result on the
// request, off the request path, with the judge's cost from the ledger.
// A check that never reached an evaluator (off, not entitled, unknown or
// out-of-scope evaluator) writes none: there is no evaluator to own it.
func (s *module) recordJudgeGuardResult(ctx context.Context, g config.Guardrail, stage string, call eehooks.GuardCall, def store.EvalEvaluator, out evaltypes.EvaluatorOutput, verdict judgeVerdict, assessment string, checkErr error, took time.Duration, parent telemetry.SpanContext) {
	if s.Store() == nil || def.ID == "" || call.Team == "" || call.RequestID == "" || call.Console {
		return
	}
	switch {
	case errors.Is(checkErr, errJudgeGuardrailOff), errors.Is(checkErr, errJudgeGuardrailPlan), errors.Is(checkErr, errJudgeGuardrailEvaluator), errors.Is(checkErr, errJudgeGuardrailScope), errors.Is(checkErr, errJudgeGuardrailType), errors.Is(checkErr, errJudgeGuardrailAssessment):
		return
	case errors.Is(checkErr, evaltypes.ErrGuardrailCheckCutShort):
		// A check cut short decided nothing: the request records it as
		// incomplete, and the evaluator gets no result for it.
		return
	}
	st := s.judgeGuardState()
	select {
	case st.slots <- struct{}{}:
	default:
		st.dropped.Add(1)
		s.Log().WarnContext(ctx, "judge_guardrail_result_dropped", "guardrail_id", g.ID, "request_id", call.RequestID)
		return
	}
	decision := "pass"
	switch {
	case checkErr != nil && g.Provider.FailureMode() == "allow":
		decision = "error_allowed"
	case checkErr != nil:
		decision = "error_blocked"
	case assessment == "fail" && g.Monitor():
		decision = "would_block"
	case assessment == "fail":
		decision = "blocked"
	}
	meta, _ := json.Marshal(map[string]any{"guardrail_id": g.ID, "stage": stage, "mode": map[bool]string{true: "monitor", false: "block"}[g.Monitor()], "decision": decision,
		"evaluator_id": def.ID, "evaluator_version": def.Version, "judge_request_id": verdict.RequestID, "latency_ms": took.Milliseconds()})
	sc := store.EvalScore{ID: evaluatorResultID(def.ID, "guardrail:"+g.ID+":"+stage, call.RequestID), TeamID: call.Team, Name: def.Name, DataType: out.DataType, Metadata: meta,
		CreatedBy: "guardrail:" + g.ID, TargetType: "request", TargetID: call.RequestID}
	sc.TraceID, sc.SpanID = parent.TraceID, parent.SpanID
	if call.Caller != nil {
		sc.KeyID, sc.Principal = call.Caller.ID, call.Caller.Principal
	}
	sc.Model, sc.EndUser = call.Alias, call.EndUser
	if checkErr != nil {
		applyFailure(&sc, def, out, "error", judgeGuardrailReason(checkErr), checkErr.Error())
		sc.JudgeRequestID = verdict.RequestID
	} else {
		sc.Value, sc.StringVal, sc.Comment = verdict.Value, verdict.StringValue, verdict.Explanation
		applyVerdict(&sc, def, out, verdict)
	}
	judgeRequest := verdict.RequestID
	done := s.BeginBackground()
	go func() {
		defer func() { <-st.slots }()
		defer corekit.RecoverWorker(s.Log(), "judge_guardrail_result")
		defer done()
		base := context.WithoutCancel(ctx)
		if judgeRequest != "" {
			read := func() (store.JudgeRunCost, error) {
				rctx, cancel := s.BackgroundStoreContext(base, 5*time.Second)
				defer cancel()
				return s.Store().RequestLedgerCost(rctx, call.Team, judgeRequest)
			}
			cost, err := read()
			// timeout-policy:local an in-process wait for the usage retry queue; each retry has its own database bound
			if err == nil && cost.Requests == 0 && s.awaitJudgeUsage(base, []string{judgeRequest}, judgeGuardCostWait) {
				// The row a slow database left to the retry.
				cost, err = read()
			}
			if err != nil {
				cost = store.JudgeRunCost{LedgerCost: store.LedgerCost{State: "unknown"}}
			}
			// A judge request with no row in the ledger (usage writes off or
			// failed) cost an unknown amount, never zero.
			cost = completeRunCost(cost, 1)
			sc.JudgeCostState = cost.State
			if cost.State != "unknown" {
				usd := cost.KnownUSD
				sc.JudgeCostUSD = &usd
			}
		}
		if err := s.PersistResult(base, func(wctx context.Context) error {
			_, err := s.writeJudgeResult(wctx, sc, nil)
			return err
		}); err != nil {
			s.Log().ErrorContext(base, "judge_guardrail_result_not_stored", "guardrail_id", g.ID, "request_id", call.RequestID, "error", err)
		}
	}()
}

// guardedBy lists the enabled judge guardrails that run an evaluator: an
// evaluator in use cannot be disabled or deleted, nor publish a version a
// guardrail cannot run, while one depends on it.
func guardedBy(c *config.Config, evaluator string) []string {
	var out []string
	for _, g := range c.Guardrails {
		if !g.Disabled && g.Provider != nil && g.Provider.Type == "judge" && g.Provider.Evaluator == evaluator {
			out = append(out, g.ID)
		}
	}
	return out
}

// refuseGuardingEvaluator answers 409 evaluator_in_use when the evaluator
// backs an enabled judge guardrail; it reports whether it answered.
func (s *module) refuseGuardingEvaluator(w http.ResponseWriter, c *config.Config, evaluator, action string) bool {
	if ids := guardedBy(c, evaluator); len(ids) > 0 && c.Features[evaltypes.JudgeGuardrailsFlag] {
		s.Problem(w, 409, "evaluator_in_use", "This evaluator backs the judge guardrail "+strings.Join(ids, ", ")+": change or disable the guardrail before you "+action+" it")
		return true
	}
	return false
}

// refuseUnguardablePublish answers 409 evaluator_in_use when the version
// being published is one a judge guardrail could not run (JavaScript, a
// decision model without its flag, a score with no pass criteria) while an
// enabled guardrail depends on the evaluator: that guardrail would fail
// every check from the publish on. It reports whether it answered. Every
// publish path asks here (the console's and, through the hook, the public
// API's), so the two cannot drift.
func (s *module) refuseUnguardablePublish(w http.ResponseWriter, c *config.Config, evaluator string, def store.EvalEvaluator, out evaltypes.EvaluatorOutput) bool {
	if isJSEvaluator(def) || s.decisionJudge(def.JudgeModel) && !c.Features[judgeGuardrailDecisionsFlag] || out.Pass == nil && out.DataType != "boolean" {
		return s.refuseGuardingEvaluator(w, c, evaluator, "publish this version of")
	}
	return false
}

// judgeGuardMisconfigured counts and logs, at most once a minute per
// guardrail and reason, a judge guardrail that cannot reach a decision
// for a reason of configuration (the flag, the plan, the evaluator):
// on_error then decides every check, which an operator must see.
func (s *module) judgeGuardMisconfigured(ctx context.Context, g config.Guardrail, reason string) {
	s.Metrics().Guardrail(g.ID, "misconfigured", 1)
	st := s.judgeGuardState()
	key := g.ID + "\x00" + reason
	st.mu.Lock()
	if st.warned == nil {
		st.warned = map[string]time.Time{}
	}
	last, seen := st.warned[key]
	now := st.now()
	if seen && now.Sub(last) < time.Minute {
		st.mu.Unlock()
		return
	}
	if len(st.warned) >= 256 {
		st.warned = map[string]time.Time{}
	}
	st.warned[key] = now
	st.mu.Unlock()
	s.Log().WarnContext(ctx, "judge_guardrail_misconfigured", "guardrail_id", g.ID, "evaluator", g.Provider.Evaluator, "reason", reason, "on_error", g.Provider.FailureMode())
}
