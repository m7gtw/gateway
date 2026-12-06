package evals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/extensions"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

// JavaScript code evaluators (features.code_evaluators). A team
// writes function evaluate(data); the gateway runs it on the span, the
// trace or the session the evaluator judges, given as plain JSON, in the
// extension runtime's QuickJS sandbox with no host operation and a fresh
// instance per run, under evaluation.code. It is a judge that calls no
// model: everywhere an evaluator runs (live, on demand, backfill, the test
// pane, experiments) the same function runs.
//
// What it may return: true/false (boolean output; a numeric output scores
// its max or min), a number (numeric output, within min and max; boolean
// output 0 or 1), a non-empty string (one of the categories), null or
// undefined (no result: skipped code_no_result), or an object {value,
// assessment, reasoning, metadata}. Anything else is an error result
// code_invalid_result. The reasoning is judge reasoning (stored encrypted,
// content readers only); console output and metadata are shown by the
// test pane only and never stored.

const codeEvaluatorsFlag = "code_evaluators"

// codeEvaluatorsOn is the gateway-wide switch.
func codeEvaluatorsOn(c *config.Config) bool {
	return evaltypes.EvaluatorsOn(c) && c.Features[codeEvaluatorsFlag]
}

// teamCodeEvaluatorsOn reports whether a team may run code evaluators,
// templates and on-demand runs: the flag, the licence and the team's plan,
// cached as the evaluators right is.
func (s *module) teamCodeEvaluatorsOn(ctx context.Context, team string) bool {
	c := s.Running()
	if !codeEvaluatorsOn(c) || !s.LicenseAvailable(c, codeEvaluatorsFlag) || !s.teamEvaluatorsOn(ctx, team) {
		return false
	}
	if !c.Features["feature_plan_entitlements"] {
		return true
	}
	st := s.evaluatorState()
	key := "code:" + team
	if v, ok := st.plans.Load(key); ok && time.Since(v.(planEntry).at) < evaluatorPlanTTL {
		return v.(planEntry).on
	}
	reader, ok := s.IdentityRepository().(corekit.ScopedFeatureReader)
	if !ok {
		return false
	}
	rights, err := reader.TeamFeatureAccess(ctx, c.EntitlementPolicy(), []string{team})
	if err != nil {
		s.Log().WarnContext(ctx, "code_evaluators_plan_lookup_failed", "team", team, "error", err)
		return false
	}
	on := corekit.ContainsString(rights[team], codeEvaluatorsFlag)
	st.plans.Store(key, planEntry{on: on, at: time.Now()})
	return on
}

// sessionCodeEvaluators reports whether a console session sees what the
// flag adds for a team ("" asks for the gateway-wide switch alone).
func (s *module) sessionCodeEvaluators(r *http.Request, team string) bool {
	c := s.Config(r)
	if !codeEvaluatorsOn(c) || !s.sessionEvaluators(r, team) {
		return false
	}
	if team == "" || !c.Features["feature_plan_entitlements"] {
		return s.LicenseAvailable(c, codeEvaluatorsFlag)
	}
	return s.KeyTeamFeature(r, team, codeEvaluatorsFlag)
}

// codeEvaluatorAllowed refuses a code evaluator for a team whose plan does
// not include code_evaluators.
func (s *module) codeEvaluatorAllowed(w http.ResponseWriter, r *http.Request, def store.EvalEvaluator) bool {
	if isJSEvaluator(def) && !s.sessionCodeEvaluators(r, def.TeamID) {
		s.Problem(w, 404, "feature_disabled", "The team's plan does not include code_evaluators")
		return false
	}
	return true
}

// isJSEvaluator reports a JavaScript code evaluator.
func isJSEvaluator(e store.EvalEvaluator) bool { return e.Code != "" }

// --- the runtime ---

// codeRuntime is the process's QuickJS engine for code evaluators and the
// per-team run slots.
type codeRuntime struct {
	once   sync.Once
	engine *extensions.JSEngine
	err    error
	limits config.EvaluationCodeConfig
	mu     sync.Mutex
	// slots holds one semaphore per team, of team_concurrency places.
	slots map[string]chan struct{}
}

func (s *module) codeRuntime() *codeRuntime {
	st := s.evaluatorState()
	st.codeOnce.Do(func() { st.code = &codeRuntime{slots: map[string]chan struct{}{}} })
	rt := st.code
	rt.once.Do(func() {
		l := s.Running().Evaluation.Code.Effective()
		rt.limits = l
		rt.engine, rt.err = extensions.NewJSEngine(context.Background(), extensions.JSLimits{MemoryPages: l.MemoryPages, HeapBytes: l.HeapBytes, StackBytes: 256 << 10,
			Timeout: time.Duration(l.TimeoutMS) * time.Millisecond, MaxProgramBytes: l.MaxProgramBytes, MaxResultBytes: l.MaxResultBytes})
	})
	return rt
}

// slotWait bounds how long a run waits for one of its team's slots: a run
// holds one for at most timeout_ms, so a test pane's batch or a burst of
// live jobs queues briefly instead of failing (without the wait, an
// automatic test of three targets with two slots lost its third row).
func (rt *codeRuntime) slotWait() time.Duration {
	return 4*time.Duration(rt.limits.TimeoutMS)*time.Millisecond + time.Second
}

// slot takes one of the team's run slots, waiting up to slotWait (and the
// context); false when none freed in time.
func (rt *codeRuntime) slot(ctx context.Context, team string) (func(), bool) {
	rt.mu.Lock()
	sem, ok := rt.slots[team]
	if !ok {
		sem = make(chan struct{}, rt.limits.TeamConcurrency)
		rt.slots[team] = sem
	}
	rt.mu.Unlock()
	t := time.NewTimer(rt.slotWait())
	defer t.Stop()
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, true
	case <-ctx.Done():
		return nil, false
	case <-t.C:
		return nil, false
	}
}

// codeOutcome is a code run that wrote no value: status error or skipped
// with its reason. retry marks what may heal (a busy team, a stopped run).
type codeOutcome struct {
	status, reason, msg string
	// detail is text the team's program controls (what it threw, a key
	// or a value it returned): it may hold captured content, so it is
	// never stored and only a content reader's test pane shows it.
	detail   string
	retry    bool
	logs     []string
	duration time.Duration
}

func (e *codeOutcome) Error() string { return e.msg }

// codeReasons maps the sandbox's statuses to result reasons.
var codeReasons = map[string]string{
	extensions.StatusTimeout:      "code_timeout",
	extensions.StatusMemoryLimit:  "code_memory_limit",
	extensions.StatusOutputLimit:  "code_output_limit",
	extensions.StatusProgramError: "code_error",
	extensions.StatusProgramSize:  "code_invalid_program",
}

// checkCodeSource compiles a source without running it.
func (s *module) checkCodeSource(src string) error {
	rt := s.codeRuntime()
	if rt.err != nil {
		return errors.New("the JavaScript engine is unavailable")
	}
	if len(src) > rt.limits.MaxProgramBytes {
		return fmt.Errorf("code is up to %d bytes (evaluation.code.max_program_bytes)", rt.limits.MaxProgramBytes)
	}
	// timeout-policy:local compiling the source in the in-process code engine does no I/O
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	switch out := rt.engine.CheckEvaluator(ctx, src); out.Status {
	case extensions.StatusOK:
		return nil
	case extensions.StatusProgramError:
		return errors.New("code does not compile: " + out.Error)
	default:
		return errors.New("code could not be compiled within evaluation.code (" + out.Status + ")")
	}
}

// codeReadsContent: what a source reads of the captured content. A run
// that reads none never opens a capture.
var codeReadsContent = lazyregexp.New(`\b(input|input_text|output|expected|traces|transcript|tools)\b`)

// --- the data a run reads ---

// codeSpan is one span as a code evaluator reads it: the span fields of a
// judge's path variables, its attributes and tags. Never the end user or
// the customer identity.
func codeSpan(r *store.SpanRow) map[string]any {
	if r == nil {
		return nil
	}
	m := map[string]any{}
	for name, read := range spanPathFields {
		m[name] = read(r)
	}
	if r.CostUSD != nil {
		var cost float64
		if _, err := fmt.Sscan(*r.CostUSD, &cost); err == nil {
			m["cost_usd"] = cost
		}
	}
	var attrs map[string]any
	if len(r.Attributes) > 0 && json.Unmarshal(r.Attributes, &attrs) == nil {
		m["attributes"] = attrs
	} else {
		m["attributes"] = map[string]any{}
	}
	if r.Tags != nil {
		m["tags"] = r.Tags
	} else {
		m["tags"] = map[string]string{}
	}
	return m
}

func rawOrNull(raw json.RawMessage) any {
	if len(raw) == 0 || !json.Valid(raw) {
		return nil
	}
	return raw
}

// codeData is what evaluate(data) receives: the target as plain JSON, its
// captured content when the source reads it, the expected output of an
// experiment item.
func codeData(src judgeSources) map[string]any {
	output := func(s string) any {
		if v, ok := src.Overrides["output"]; ok {
			return v
		}
		return s
	}
	inputText := func(raw json.RawMessage) any {
		if v, ok := src.Overrides["input"]; ok {
			return v
		}
		if len(raw) == 0 {
			return nil
		}
		return turnUserText(raw)
	}
	t := src.Target
	if t == nil {
		// A dataset item of an experiment, or a hand-typed sample.
		var meta any = map[string]any{}
		if len(src.Metadata) > 0 && json.Valid(src.Metadata) {
			meta = src.Metadata
		}
		return map[string]any{"scope": "item", "input": rawOrNull(src.Input), "input_text": inputText(src.Input), "output": output(src.Output), "expected": rawOrNull(src.Expected), "metadata": meta}
	}
	content := t.ContentReason == "" && (len(t.Input) > 0 || t.Output != "")
	in, text, out, tools := any(nil), any(nil), any(nil), any(nil)
	if content {
		in, text, out, tools = rawOrNull(src.Input), inputText(src.Input), output(src.Output), rawOrNull(src.Tools)
	} else if v, ok := src.Overrides["output"]; ok {
		out = v
	}
	switch t.Scope {
	case store.EvaluatorScopeTrace:
		spans := make([]map[string]any, 0, len(t.Spans))
		for i := range t.Spans {
			spans = append(spans, codeSpan(&t.Spans[i]))
		}
		return map[string]any{"scope": "trace", "trace_id": t.TraceID, "session_id": t.SessionID, "root": codeSpan(t.Span), "spans": spans, "input": in, "input_text": text, "output": out, "tools": tools}
	case store.EvaluatorScopeSession:
		traces := make([]map[string]any, 0, len(t.Turns))
		for _, turn := range t.Turns {
			traces = append(traces, map[string]any{"request_id": turn.RequestID, "input": rawOrNull(turn.Input), "input_text": turnUserText(turn.Input), "output": turn.Output})
		}
		return map[string]any{"scope": "session", "session_id": t.SessionID, "traces": traces, "input": in, "input_text": text, "output": out}
	}
	var tags any = map[string]string{}
	if t.Span != nil && t.Span.Tags != nil {
		tags = t.Span.Tags
	}
	return map[string]any{"scope": "span", "trace_id": t.TraceID, "span_id": t.SpanID, "request_id": t.RequestID, "session_id": t.SessionID, "span": codeSpan(t.Span),
		"input": in, "input_text": text, "output": out, "tools": tools, "expected": nil, "metadata": tags}
}

// --- the verdict ---

// codeVerdict runs a code evaluator on src.
func (s *module) codeVerdict(ctx context.Context, ev store.EvalEvaluator, out evaltypes.EvaluatorOutput, src judgeSources) (judgeVerdict, error) {
	rt := s.codeRuntime()
	if rt.err != nil {
		return judgeVerdict{}, &codeOutcome{status: "error", reason: "code_unavailable", msg: "the JavaScript engine is unavailable", retry: true}
	}
	data, err := json.Marshal(codeData(src))
	if err != nil {
		return judgeVerdict{}, &codeOutcome{status: "error", reason: "code_invalid_input", msg: "the target could not be written as JSON"}
	}
	if len(data) > rt.limits.MaxInputBytes {
		return judgeVerdict{}, &codeOutcome{status: "skipped", reason: "content_truncated", msg: fmt.Sprintf("the data is %d bytes, more than evaluation.code.max_input_bytes (%d)", len(data), rt.limits.MaxInputBytes)}
	}
	release, ok := rt.slot(ctx, ev.TeamID)
	if !ok {
		return judgeVerdict{}, &codeOutcome{status: "error", reason: "code_busy", msg: fmt.Sprintf("the team already runs %d code evaluators (evaluation.code.team_concurrency)", rt.limits.TeamConcurrency), retry: true}
	}
	run := rt.engine.RunEvaluator(ctx, ev.Code, data)
	release()
	if run.Status == extensions.StatusCanceled || ctx.Err() != nil && run.Status != extensions.StatusOK && run.Status != extensions.StatusTimeout {
		return judgeVerdict{}, &codeOutcome{status: "error", reason: "code_cancelled", msg: "the run was stopped", retry: true, logs: run.Logs, duration: run.Duration}
	}
	if run.Status != extensions.StatusOK {
		reason := codeReasons[run.Status]
		if reason == "" {
			reason = "code_error"
		}
		msg := map[string]string{
			"code_timeout":         fmt.Sprintf("evaluate(data) ran past evaluation.code.timeout_ms (%d ms)", rt.limits.TimeoutMS),
			"code_memory_limit":    "evaluate(data) ran out of memory (evaluation.code.heap_bytes) or recursed too deep",
			"code_output_limit":    fmt.Sprintf("evaluate(data) returned more than evaluation.code.max_result_bytes (%d bytes)", rt.limits.MaxResultBytes),
			"code_invalid_program": fmt.Sprintf("the source is larger than evaluation.code.max_program_bytes (%d bytes)", rt.limits.MaxProgramBytes),
		}[reason]
		detail := ""
		if msg == "" {
			msg, detail = "evaluate(data) threw an exception", run.Error
			if run.Error == "" {
				msg = "evaluate(data) failed (" + run.Status + ")"
			}
		}
		return judgeVerdict{}, &codeOutcome{status: "error", reason: reason, msg: msg, detail: detail, logs: run.Logs, duration: run.Duration}
	}
	v, err := codeValue(run.Value, out)
	v.Logs, v.LatencyMS, v.Raw = run.Logs, run.Duration.Milliseconds(), string(run.Value)
	if err != nil {
		var co *codeOutcome
		if errors.As(err, &co) {
			co.logs, co.duration = run.Logs, run.Duration
		}
		return v, err
	}
	return v, nil
}

// codeValue reads what evaluate returned against the evaluator's output.
func codeValue(raw json.RawMessage, out evaltypes.EvaluatorOutput) (judgeVerdict, error) {
	invalid := func(msg string) (judgeVerdict, error) {
		return judgeVerdict{}, &codeOutcome{status: "error", reason: "code_invalid_result", msg: msg}
	}
	var v judgeVerdict
	var value any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if dec.Decode(&value) != nil {
		return invalid("evaluate(data) returned a value that is not JSON")
	}
	if obj, ok := value.(map[string]any); ok {
		for k := range obj {
			switch k {
			case "value", "assessment", "reasoning", "metadata":
			default:
				co := &codeOutcome{status: "error", reason: "code_invalid_result", msg: "evaluate(data) returned an object with a field other than value, assessment, reasoning and metadata", detail: clipText(k, 80)}
				return judgeVerdict{}, co
			}
		}
		_, hasValue := obj["value"]
		a, hasAssessment := obj["assessment"]
		if !hasValue && !hasAssessment {
			return invalid("evaluate(data) returned an object without value or assessment")
		}
		if hasAssessment {
			s, ok := a.(string)
			if !ok || s != "pass" && s != "fail" && s != "none" {
				return invalid("assessment must be \"pass\", \"fail\" or \"none\"")
			}
			v.Assessment = s
		}
		if r, ok := obj["reasoning"]; ok && r != nil {
			s, ok := r.(string)
			if !ok {
				return invalid("reasoning must be a string")
			}
			if utf8.RuneCountInString(s) > 4000 {
				s = string([]rune(s)[:4000])
			}
			v.Explanation = s
		}
		if m, ok := obj["metadata"]; ok && m != nil {
			if _, ok := m.(map[string]any); !ok {
				return invalid("metadata must be an object")
			}
			v.Metadata, _ = json.Marshal(m)
		}
		value = obj["value"]
		if value == nil {
			// An assessment alone: a boolean output takes it as its value.
			if out.DataType != "boolean" || v.Assessment == "" || v.Assessment == "none" {
				return invalid("value is missing; only a boolean evaluator may answer an assessment alone")
			}
			value = v.Assessment == "pass"
		}
	}
	switch x := value.(type) {
	case nil:
		return judgeVerdict{}, &codeOutcome{status: "skipped", reason: "code_no_result", msg: "evaluate(data) returned no result"}
	case []any:
		return invalid("evaluate(data) returned an array; return one value or {value, assessment, reasoning, metadata}")
	case map[string]any:
		return invalid("value must be a boolean, a number or a string")
	case bool:
		switch out.DataType {
		case "boolean":
			f := map[bool]float64{true: 1, false: 0}[x]
			v.Value = &f
		case "numeric":
			f := *out.Min
			if x {
				f = *out.Max
			}
			v.Value = &f
		default:
			return invalid("a categorical evaluator returns one of its categories, not a boolean")
		}
	case json.Number:
		f, err := x.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return invalid("value must be a finite number")
		}
		switch out.DataType {
		case "numeric":
			if f < *out.Min || f > *out.Max {
				return invalid(fmt.Sprintf("value %v is outside the output's range %v to %v", f, *out.Min, *out.Max))
			}
		case "boolean":
			if f != 0 && f != 1 {
				return invalid("a boolean evaluator returns true, false, 1 or 0")
			}
		default:
			return invalid("a categorical evaluator returns one of its categories, not a number")
		}
		v.Value = &f
	case string:
		if x == "" {
			return judgeVerdict{}, &codeOutcome{status: "skipped", reason: "code_no_result", msg: "evaluate(data) returned an empty string"}
		}
		if out.DataType != "categorical" || !corekit.ContainsString(out.Categories, x) {
			return judgeVerdict{}, &codeOutcome{status: "error", reason: "code_invalid_result", msg: "the value is not one of the categories", detail: clipText(x, 80)}
		}
		v.StringValue = x
	default:
		return invalid("value must be a boolean, a number or a string")
	}
	return v, nil
}

// --- validation ---

// validateJSEvaluator checks a code evaluator's definition (the source is
// compiled apart, by checkCodeSource).
func validateJSEvaluator(c *config.Config, e store.EvalEvaluator) (evaltypes.EvaluatorOutput, error) {
	var out evaltypes.EvaluatorOutput
	if !codeEvaluatorsOn(c) {
		return out, errors.New("code evaluators need the code_evaluators feature, which is off")
	}
	if !corekit.ValidName(e.Name, 80) {
		return out, errors.New("name must be 1-80 characters")
	}
	if e.JudgeModel != "" || e.Prompt != "" || len(e.Rule) > 0 && string(e.Rule) != "null" || len(e.Variables) > 0 && string(e.Variables) != "null" ||
		len(e.Messages) > 0 && string(e.Messages) != "null" || e.Multimodal || e.IncludeReasoning {
		return out, errors.New("a code evaluator has code instead of judge_model, prompt, rule, variables, messages, images and reasoning")
	}
	limit := c.Evaluation.Code.Effective().MaxProgramBytes
	if !utf8.ValidString(e.Code) || strings.ContainsRune(e.Code, 0) || len(e.Code) > limit || len(strings.TrimSpace(e.Code)) < 10 {
		return out, fmt.Errorf("code is 10 to %d bytes of text (evaluation.code.max_program_bytes)", limit)
	}
	if !strings.Contains(e.Code, "evaluate") {
		return out, errors.New("code must define function evaluate(data)")
	}
	if json.Unmarshal(e.Output, &out) != nil {
		return out, errors.New("output must describe the result")
	}
	if out.Question != "" || len(out.Options) > 0 {
		return out, errors.New("question and options are for decision models")
	}
	switch out.DataType {
	case "boolean", "categorical":
	case "numeric":
		if out.Min == nil || out.Max == nil || *out.Min >= *out.Max {
			return out, errors.New("a numeric code evaluator needs min below max")
		}
	default:
		return out, errors.New("code evaluators produce boolean, numeric or categorical results")
	}
	if err := validatePass(out); err != nil {
		return out, err
	}
	return out, validateScoreConfig(store.EvalScoreConfig{DataType: out.DataType, Min: out.Min, Max: out.Max, Categories: out.Categories})
}

// --- evaluators declared in the configuration file ---

// applyDeclaredEvaluators writes the evaluators of evaluation.evaluators:
// each is checked by the rules of a save, saved as a new
// version when its definition changed, published at once with its status,
// and managed by the file. One that does not pass is left out with the
// reason in the log (and disabled if an earlier boot applied it); one no
// longer declared is disabled. It runs when the worker starts.
func (s *module) applyDeclaredEvaluators(ctx context.Context) {
	c := s.Running()
	if s.Store() == nil || !evaltypes.EvaluatorsOn(c) {
		return
	}
	keep := []string{}
	// Only an entry applied now is kept: one that no longer passes is
	// disabled with the removed ones, so a broken edit stops its old
	// version instead of leaving it judging.
	for _, d := range c.Evaluation.Evaluators {
		out, _ := json.Marshal(d.Output)
		e := store.EvalEvaluator{ID: d.ID, TeamID: d.TeamID, Name: d.Name, JudgeModel: d.JudgeModel, Prompt: d.Prompt, Code: d.Code, Output: out,
			EvaluatorLive: store.EvaluatorLive{Description: d.Description, Scope: d.Scope, Filter: d.Filter, SampleRate: d.SampleRate, RunsOn: d.RunsOn}}
		if _, err := s.checkEvaluatorDefinition(c, &e); err != nil {
			s.Log().ErrorContext(ctx, "declared_evaluator_invalid", "evaluator", d.ID, "team", d.TeamID, "error", err)
			continue
		}
		if isJSEvaluator(e) && !s.teamCodeEvaluatorsOn(ctx, d.TeamID) {
			s.Log().ErrorContext(ctx, "declared_evaluator_invalid", "evaluator", d.ID, "team", d.TeamID, "error", "code evaluators are off for this team (code_evaluators)")
			continue
		}
		if field := placeholderField(e, evaltypes.EvaluatorOutput{}); field != "" || hasPlaceholder(string(out)) {
			s.Log().ErrorContext(ctx, "declared_evaluator_invalid", "evaluator", d.ID, "team", d.TeamID, "error", "a template placeholder is not filled")
			continue
		}
		status := d.Status
		if status == "" {
			status = store.EvaluatorActive
		}
		wctx, cancel := s.BackgroundStoreContext(ctx, 10*time.Second)
		_, changed, err := s.Store().ApplyDeclaredEvaluator(wctx, e, s.evaluatorSpecText(c, e), status)
		cancel()
		switch {
		case errors.Is(err, store.ErrIdentityExists):
			s.Log().ErrorContext(ctx, "declared_evaluator_conflict", "evaluator", d.ID, "team", d.TeamID, "error", "the ID or the name is taken by an evaluator the configuration file does not manage")
		case err != nil:
			s.Log().ErrorContext(ctx, "declared_evaluator_not_applied", "evaluator", d.ID, "error", err)
		case changed:
			keep = append(keep, d.ID)
			s.Log().InfoContext(ctx, "declared_evaluator_applied", "evaluator", d.ID, "team", d.TeamID, "status", status)
		default:
			keep = append(keep, d.ID)
		}
	}
	wctx, cancel := s.BackgroundStoreContext(ctx, 10*time.Second)
	defer cancel()
	if n, err := s.Store().RetireDeclaredEvaluators(wctx, keep); err != nil {
		s.Log().ErrorContext(ctx, "declared_evaluators_not_retired", "error", err)
	} else if n > 0 {
		s.Log().InfoContext(ctx, "declared_evaluators_retired", "count", n)
	}
	s.refreshLiveEvaluators(ctx)
}
