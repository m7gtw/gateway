// Package agentevals is the Enterprise record of agent evaluations
// (agent_evaluations), under the m7gtw Enterprise License: the plan
// of an evaluation, the trial outcomes its runner reports and the scorecard
// read from the gateway's own usage ledger.
package agentevals

import (
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"net/http"
	"sort"
	"strings"
	"unicode/utf8"

	"fmt"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

// Agent evaluations (flag agent_evaluations; reader page
// https://m7gtw.com/docs/features/agent-evaluations/). The runner lives in the client (the Python
// client's m7gtw_prompts.agent_eval): it runs every task against every
// target for a number of trials, sends each trial's model calls through the
// gateway under one traceparent of its own, checks the outcome on the
// client (predicate, judge and command checks) and records it here. The
// gateway never executes agent code or a check: it keeps the plan and the
// outcomes, and reads the cost, tokens and model calls of each trial from
// its own usage ledger by the trial's trace, so the client reports only
// what it alone knows (the outcome, its wall-clock duration, the tool calls
// its harness made and each check's verdict).

const (
	maxAgentTargets = 10
	maxAgentTasks   = 500
	maxAgentTrials  = 10
	maxAgentResults = 100
	maxAgentChecks  = 20
)

var (
	agentLabel        = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._-]{0,39}$`)
	agentFailureClass = lazyregexp.New(`^[a-z][a-z0-9_]{0,39}$`)
	agentTraceID      = lazyregexp.New(`^[0-9a-f]{32}$`)
	agentKinds        = map[string]bool{"model": true, "claude_agent_sdk": true, "openai_agents_sdk": true, "custom": true}
	agentCheckKinds   = map[string]bool{"predicate": true, "judge": true, "command": true}
)

type module struct{ h eehooks.EvalHost }

func init() {
	route := func(pattern string, handler func(*module) http.HandlerFunc) eehooks.EvalRoute {
		return eehooks.EvalRoute{Pattern: pattern, Handler: func(h eehooks.EvalHost) http.HandlerFunc { return handler(&module{h: h}) }}
	}
	eehooks.EvalRoutes = append(eehooks.EvalRoutes,
		route("POST /v1/agent-evals", func(m *module) http.HandlerFunc { return m.createAgentEval }),
		route("GET /v1/agent-evals/{id}", func(m *module) http.HandlerFunc { return m.getAgentEvalPublic }),
		route("POST /v1/agent-evals/{id}/results", func(m *module) http.HandlerFunc { return m.recordAgentResults }),
		route("GET /api/admin/evals/agent-evals/{id}", func(m *module) http.HandlerFunc { return m.getAgentEvalAdmin }),
	)
}

func invalid(msg string) error { return eehooks.EvalInvalidInput{Msg: msg} }

func invalidf(format string, args ...any) error {
	return eehooks.EvalInvalidInput{Msg: fmt.Sprintf(format, args...)}
}

// agentEvalKey is evalKey plus the flag and the key's team plan. The flag
// answers first, before the key is read, as the other public eval routes.
func (m *module) agentEvalKey(w http.ResponseWriter, r *http.Request, scope string) *config.Key {
	if !m.h.AgentEvaluationsOn(m.h.Config(r)) {
		m.h.Problem(w, 404, "feature_disabled", "Agent evaluations (agent_evaluations) are disabled")
		return nil
	}
	k := m.h.EvalKey(w, r, scope)
	if k == nil {
		return nil
	}
	if !m.h.TeamExperimentTraces(r.Context(), k.Team) || !m.h.TeamFeatureOn(r.Context(), m.h.Config(r), evaltypes.AgentEvaluationsFlag, k.Team) {
		m.h.Problem(w, 404, "feature_disabled", "The key's team plan does not include agent_evaluations and experiment_traces")
		return nil
	}
	return k
}

type agentTaskIn struct {
	ID             string          `json:"id"`
	Input          json.RawMessage `json:"input"`
	ExpectedOutput json.RawMessage `json:"expected_output"`
	Metadata       json.RawMessage `json:"metadata"`
}

type agentEvalIn struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	DatasetName string          `json:"dataset_name"`
	Trials      int             `json:"trials"`
	Tasks       []agentTaskIn   `json:"tasks"`
	TaskIDs     []string        `json:"task_ids"`
	Targets     []agentTargetIn `json:"targets"`
	Runner      json.RawMessage `json:"runner"`
}

// agentTargetIn is a target as the runner declares it (its run is the
// gateway's).
type agentTargetIn struct {
	Label    string          `json:"label"`
	Kind     string          `json:"kind"`
	Model    string          `json:"model"`
	Settings json.RawMessage `json:"settings"`
}

// validJSONObject reports whether raw is absent or a JSON object of at most
// limit bytes.
func validJSONObject(raw json.RawMessage, limit int) bool {
	if len(raw) == 0 || string(raw) == "null" {
		return true
	}
	var obj map[string]any
	return len(raw) <= limit && json.Unmarshal(raw, &obj) == nil
}

func (m *module) validateAgentEval(in *agentEvalIn) error {
	if !m.h.ValidEvalName(in.Name, 120) {
		return invalid("name must be 1-120 characters")
	}
	if utf8.RuneCountInString(in.Description) > 1000 {
		return invalid("description is limited to 1000 characters")
	}
	if !m.h.ValidEvalName(in.DatasetName, 120) {
		return invalid("dataset_name must be 1-120 characters")
	}
	if in.Trials == 0 {
		in.Trials = 1
	}
	if in.Trials < 1 || in.Trials > maxAgentTrials {
		return invalidf("trials is 1-%d", maxAgentTrials)
	}
	if (len(in.Tasks) == 0) == (len(in.TaskIDs) == 0) {
		return invalid("send tasks (written to a dataset the runner keeps) or task_ids (items of an existing dataset), not both")
	}
	seen := map[string]bool{}
	ids := in.TaskIDs
	if len(in.Tasks) > 0 {
		ids = nil
		for _, t := range in.Tasks {
			ids = append(ids, t.ID)
			var v any
			if len(t.Input) == 0 || len(t.Input) > 64<<10 || json.Unmarshal(t.Input, &v) != nil || v == nil {
				return invalidf("task %q: input is a JSON value of at most 64 KiB", t.ID)
			}
			if len(t.ExpectedOutput) > 64<<10 || (len(t.ExpectedOutput) > 0 && json.Unmarshal(t.ExpectedOutput, &v) != nil) {
				return invalidf("task %q: expected_output is a JSON value of at most 64 KiB", t.ID)
			}
			if !validJSONObject(t.Metadata, 4096) {
				return invalidf("task %q: metadata is a JSON object of at most 4 KiB", t.ID)
			}
		}
	}
	if len(ids) > maxAgentTasks {
		return invalidf("at most %d tasks", maxAgentTasks)
	}
	for _, id := range ids {
		if !m.h.ValidDatasetItemID(id) {
			return invalid("a task id is 1-64 characters: letters, digits, dash, underscore, dot")
		}
		if seen[id] {
			return invalidf("task %q is listed twice", id)
		}
		seen[id] = true
	}
	if len(ids)*in.Trials > m.h.PublicRunMaxItems() {
		return invalidf("tasks x trials is at most %d per target", m.h.PublicRunMaxItems())
	}
	in.TaskIDs = ids
	if len(in.Targets) == 0 || len(in.Targets) > maxAgentTargets {
		return invalidf("targets: 1-%d", maxAgentTargets)
	}
	labels := map[string]bool{}
	for _, t := range in.Targets {
		if !agentLabel.MatchString(t.Label) {
			return invalid("a target label is 1-40 characters: letters, digits, dot, dash, underscore, starting with a letter or digit")
		}
		if labels[t.Label] {
			return invalidf("target %q is listed twice", t.Label)
		}
		labels[t.Label] = true
		if !agentKinds[t.Kind] {
			return invalidf("target %q: kind is model, claude_agent_sdk, openai_agents_sdk or custom", t.Label)
		}
		if t.Model != "" && !m.h.ValidEvalName(t.Model, 120) {
			return invalidf("target %q: model is a label of at most 120 characters", t.Label)
		}
		if !validJSONObject(t.Settings, 2048) {
			return invalidf("target %q: settings is a JSON object of at most 2 KiB", t.Label)
		}
	}
	if !validJSONObject(in.Runner, 512) {
		return invalid("runner is a JSON object of at most 512 bytes")
	}
	return nil
}

// createAgentEval plans an evaluation: with tasks, they are written to the
// team's dataset of that name (created and kept by the runner; a console
// dataset of that name is refused, so a key never rewrites the ground
// truth of the console); with task_ids, they are items of an existing
// dataset of the team, read as they are. A single API run per target, at
// one dataset instant.
func (m *module) createAgentEval(w http.ResponseWriter, r *http.Request) {
	k := m.agentEvalKey(w, r, "evals:write")
	if k == nil {
		return
	}
	var in agentEvalIn
	if !m.h.DecodeEvalBody(w, r, &in, 4<<20) {
		return
	}
	if err := m.validateAgentEval(&in); err != nil {
		m.h.InputProblem(w, r, err, 400, "invalid_request")
		return
	}
	actor := "key:" + k.ID
	var d store.EvalDataset
	var err error
	if len(in.Tasks) > 0 {
		items := make([]store.EvalDatasetItem, 0, len(in.Tasks))
		for _, t := range in.Tasks {
			items = append(items, store.EvalDatasetItem{ID: t.ID, Input: t.Input, ExpectedOutput: t.ExpectedOutput, Metadata: t.Metadata})
		}
		d, err = m.h.Store().SyncAgentDataset(r.Context(), k.Team, m.h.NewEvalID("ds"), in.DatasetName, items, actor, m.h.RequestID(r))
		if errors.Is(err, store.ErrIdentityExists) {
			m.h.Problem(w, 409, "dataset_not_runner_kept", "A dataset of this name exists and was not created by an agent evaluation; send task_ids to run its items, or use another dataset_name")
			return
		}
	} else {
		d, err = m.h.Store().DatasetByName(r.Context(), k.Team, in.DatasetName)
	}
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	org, err := m.h.RecordedOrganization(r.Context(), k.Team)
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	ev := store.AgentEval{ID: m.h.NewEvalID("aev"), TeamID: k.Team, OrganizationID: org, Name: in.Name, Description: in.Description, DatasetID: d.ID, DatasetName: d.Name, Trials: in.Trials, TaskIDs: in.TaskIDs, Runner: in.Runner, CreatedBy: actor}
	for _, t := range in.Targets {
		ev.Targets = append(ev.Targets, store.AgentTarget{Label: t.Label, Kind: t.Kind, Model: t.Model, Settings: t.Settings, RunID: m.h.NewEvalID("run")})
	}
	if len(in.Tasks) > 0 {
		for _, t := range in.Tasks {
			ev.Tasks = append(ev.Tasks, store.EvalDatasetItem{ID: t.ID, Input: t.Input, ExpectedOutput: t.ExpectedOutput, Metadata: t.Metadata})
		}
	}
	ev, err = m.h.Store().CreateAgentEval(r.Context(), ev, m.h.RequestID(r))
	switch {
	case errors.Is(err, store.ErrIdentityNotFound):
		m.h.Problem(w, 404, "task_not_found", "A task is not an item of the dataset")
		return
	case errors.Is(err, store.ErrIdentityExists):
		m.h.Problem(w, 409, "duplicate", "The team already has an agent evaluation of this name, or the dataset a run of one of its names")
		return
	case errors.Is(err, store.ErrTasksChanged):
		m.h.Problem(w, 409, "tasks_changed", "The dataset's tasks changed while the plan was made (another runner of this dataset); plan again")
		return
	case err != nil:
		m.h.EvalProblem(w, r, err)
		return
	}
	m.h.JSON(w, 201, ev)
}

type agentResultsIn struct {
	Results []store.AgentResult `json:"results"`
}

func (m *module) validateAgentResults(ev store.AgentEval, in []store.AgentResult) error {
	if len(in) == 0 || len(in) > maxAgentResults {
		return invalidf("results: 1-%d", maxAgentResults)
	}
	targets, tasks := map[string]bool{}, map[string]bool{}
	for _, t := range ev.Targets {
		targets[t.Label] = true
	}
	for _, id := range ev.TaskIDs {
		tasks[id] = true
	}
	seen := map[string]bool{}
	for i := range in {
		res := &in[i]
		where := res.Target + "/" + res.TaskID
		if !targets[res.Target] {
			return invalidf("result %d: target is not a target of this evaluation", i)
		}
		if !tasks[res.TaskID] {
			return invalidf("result %d: task_id is not a task of this evaluation", i)
		}
		if res.Trial < 1 || res.Trial > ev.Trials {
			return invalidf("%s: trial is 1-%d", where, ev.Trials)
		}
		key := store.AgentTrialItemID(res.Target+"\x00"+res.TaskID, res.Trial)
		if seen[key] {
			return invalidf("%s trial %d is listed twice", where, res.Trial)
		}
		seen[key] = true
		switch res.Outcome {
		case "pass":
			if res.FailureClass != "" {
				return invalidf("%s: a passing trial has no failure_class", where)
			}
		case "fail":
			if res.FailureClass == "" {
				res.FailureClass = "wrong_answer"
			}
		case "error":
			if res.FailureClass == "" {
				res.FailureClass = "error"
			}
		default:
			return invalidf("%s: outcome is pass, fail or error", where)
		}
		if res.FailureClass != "" && !agentFailureClass.MatchString(res.FailureClass) {
			return invalidf("%s: failure_class is 1-40 lowercase letters, digits and underscores", where)
		}
		if len(res.Output) > 64<<10 {
			return invalidf("%s: output is limited to 64 KiB", where)
		}
		if utf8.RuneCountInString(res.Error) > 2000 {
			return invalidf("%s: error is limited to 2000 characters", where)
		}
		if res.LatencyMS < 0 || res.LatencyMS > 86_400_000 {
			return invalidf("%s: latency_ms is 0-86400000", where)
		}
		if res.ToolCalls != nil && (*res.ToolCalls < 0 || *res.ToolCalls > 100000) {
			return invalidf("%s: tool_calls is 0-100000", where)
		}
		for _, trace := range []string{res.TraceID, res.JudgeTraceID} {
			if trace != "" && (!agentTraceID.MatchString(trace) || trace == strings.Repeat("0", 32)) {
				return invalidf("%s: a trace ID is 32 lowercase hex digits, not all zero", where)
			}
		}
		if res.TraceID != "" && res.TraceID == res.JudgeTraceID {
			return invalidf("%s: the judge checks run in their own trace", where)
		}
		if len(res.Checks) > maxAgentChecks {
			return invalidf("%s: at most %d checks", where, maxAgentChecks)
		}
		for _, c := range res.Checks {
			if !m.h.ValidEvalName(c.Name, 80) || !agentCheckKinds[c.Kind] {
				return invalidf("%s: a check has a name of 1-80 characters and a kind predicate, judge or command", where)
			}
			if utf8.RuneCountInString(c.Detail) > 500 {
				return invalidf("%s: a check's detail is limited to 500 characters", where)
			}
		}
	}
	return nil
}

// recordAgentResults records up to 100 trial outcomes. A trial recorded
// again replaces the earlier outcome (a resumed runner); a trace that
// another trial of the evaluation holds is refused, so a trial's calls are
// counted once.
func (m *module) recordAgentResults(w http.ResponseWriter, r *http.Request) {
	k := m.agentEvalKey(w, r, "evals:write")
	if k == nil {
		return
	}
	ev, err := m.h.Store().GetAgentEval(r.Context(), r.PathValue("id"), false, []string{k.Team})
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	var in agentResultsIn
	if !m.h.DecodeEvalBody(w, r, &in, 8<<20) {
		return
	}
	if err := m.validateAgentResults(ev, in.Results); err != nil {
		m.h.InputProblem(w, r, err, 400, "invalid_result")
		return
	}
	created, err := m.h.Store().RecordAgentResults(r.Context(), ev, in.Results)
	if errors.Is(err, store.ErrTraceClaimed) {
		m.h.Problem(w, 409, "trace_claimed", "A trace is already the trace of another trial of the team")
		return
	}
	if errors.Is(err, store.ErrTrialRecorded) {
		m.h.Problem(w, 409, "trial_recorded", "The trial is already recorded with another trace; a trial's attempt is final")
		return
	}
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	m.h.JSON(w, 200, map[string]int{"recorded": len(in.Results), "created": created})
}

func (m *module) getAgentEvalPublic(w http.ResponseWriter, r *http.Request) {
	k := m.agentEvalKey(w, r, "evals:read")
	if k == nil {
		return
	}
	ev, err := m.h.Store().GetAgentEval(r.Context(), r.PathValue("id"), false, []string{k.Team})
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	m.writeAgentScorecard(w, r, ev)
}

// getAgentEvalAdmin is the console's read: a reader of the evaluation's
// team, whose plan includes the flag.
func (m *module) getAgentEvalAdmin(w http.ResponseWriter, r *http.Request) {
	if !m.h.AgentEvaluationsOn(m.h.Config(r)) {
		m.h.Problem(w, 404, "feature_disabled", "Agent evaluations (agent_evaluations) are disabled")
		return
	}
	scope, ok := m.h.EvalReady(w, r, false)
	if !ok {
		return
	}
	ev, err := m.h.Store().GetAgentEval(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	if !m.h.SessionExperimentTraces(r, ev.TeamID) || !m.h.KeyTeamFeature(r, ev.TeamID, evaltypes.AgentEvaluationsFlag) {
		m.h.Problem(w, 404, "feature_disabled", "The team's plan does not include agent_evaluations")
		return
	}
	m.writeAgentScorecard(w, r, ev)
}

func (m *module) writeAgentScorecard(w http.ResponseWriter, r *http.Request, ev store.AgentEval) {
	include := r.URL.Query().Get("trials")
	if include != "" && !agentLabel.MatchString(include) {
		m.h.Problem(w, 400, "invalid_request", "trials names one target label")
		return
	}
	trials, err := m.h.Store().AgentTrials(r.Context(), ev)
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	card := agentScorecard(ev, trials, m.h.Config(r).Features["durable_usage"])
	body := map[string]any{"agent_eval": ev, "scorecard": card}
	if include != "" {
		runID := ""
		for _, t := range ev.Targets {
			if t.Label == include {
				runID = t.RunID
			}
		}
		if runID == "" {
			m.h.Problem(w, 404, "not_found", "No target of this label")
			return
		}
		list := []store.AgentTrial{}
		for _, t := range trials {
			if t.RunID == runID {
				list = append(list, t)
			}
		}
		body["trials"] = list
	}
	m.h.JSON(w, 200, body)
}

// --- scorecard ---

// agentCost sums ledger costs exactly: known amounts as decimals, and the
// state from the parts (known when every request is valued, partial when
// some amount is known, unknown when none is; never zero for unknown).
type agentCost struct {
	known    *big.Rat
	requests int
	unvalued int
	anyKnown bool
	// unmeasured counts trials with a verdict and no ledger call, and
	// calls accepted whose usage event is not written yet: their cost is
	// not known, so the sum is at most a lower bound.
	unmeasured int
}

func newAgentCost() agentCost { return agentCost{known: new(big.Rat)} }

func (c *agentCost) add(l store.LedgerCost) {
	if l.Requests == 0 {
		return
	}
	c.requests += l.Requests
	c.unvalued += l.UnvaluedRequests
	if l.State == "known" || l.State == "partial" {
		c.anyKnown = true
	}
	if v, ok := new(big.Rat).SetString(l.KnownUSD); ok {
		c.known.Add(c.known, v)
	}
}

func (c agentCost) merge(o agentCost) agentCost {
	return agentCost{known: new(big.Rat).Add(c.known, o.known), requests: c.requests + o.requests, unvalued: c.unvalued + o.unvalued, anyKnown: c.anyKnown || o.anyKnown, unmeasured: c.unmeasured + o.unmeasured}
}

func (c agentCost) state() string {
	switch {
	case c.requests == 0 && c.unmeasured > 0:
		return "unknown"
	case c.requests == 0:
		return "none"
	case c.unvalued == 0 && c.unmeasured == 0:
		return "known"
	case c.anyKnown:
		return "partial"
	default:
		return "unknown"
	}
}

func decimalString(v *big.Rat) string {
	s := v.FloatString(12)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	if s == "" || s == "-0" {
		return "0"
	}
	return s
}

func (c agentCost) view() store.LedgerCost {
	return store.LedgerCost{State: c.state(), KnownUSD: decimalString(c.known), Requests: c.requests, UnvaluedRequests: c.unvalued}
}

type agentLatency struct {
	MeanMS *float64 `json:"mean_ms"`
	P50MS  *int64   `json:"p50_ms"`
	P95MS  *int64   `json:"p95_ms"`
}

// latencyOf is the mean and the nearest-rank p50 and p95 of durations.
func latencyOf(d []int64) agentLatency {
	if len(d) == 0 {
		return agentLatency{}
	}
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
	var sum float64
	for _, v := range d {
		sum += float64(v)
	}
	mean := math.Round(sum/float64(len(d))*10) / 10
	rank := func(p float64) *int64 {
		i := int(math.Ceil(p*float64(len(d)))) - 1
		if i < 0 {
			i = 0
		}
		v := d[i]
		return &v
	}
	return agentLatency{MeanMS: &mean, P50MS: rank(0.5), P95MS: rank(0.95)}
}

type agentTaskScore struct {
	TaskID   string `json:"task_id"`
	Recorded int    `json:"recorded"`
	Passed   int    `json:"passed"`
	Errors   int    `json:"errors"`
}

type agentTargetScore struct {
	Label    string `json:"label"`
	Kind     string `json:"kind"`
	Model    string `json:"model,omitempty"`
	RunID    string `json:"run_id"`
	Planned  int    `json:"planned"`
	Recorded int    `json:"recorded"`
	Passed   int    `json:"passed"`
	Failed   int    `json:"failed"`
	Errors   int    `json:"errors"`
	Missing  int    `json:"missing"`
	// PassRate counts errors and missing trials as not passed.
	PassRate float64 `json:"pass_rate"`
	// PassAtK is the share of tasks with at least one passing trial,
	// PassAllK the share whose every planned trial passed.
	PassAtK        float64          `json:"pass_at_k"`
	PassAllK       float64          `json:"pass_all_k"`
	AgentCost      store.LedgerCost `json:"agent_cost"`
	JudgeCost      store.LedgerCost `json:"judge_cost"`
	TotalCost      store.LedgerCost `json:"total_cost"`
	CostPerSuccess *string          `json:"cost_per_success_usd"`
	// CostPerSuccessState is the state of the total it divides: partial
	// makes it a lower bound; with unknown or no passing trial it is null.
	CostPerSuccessState string         `json:"cost_per_success_state"`
	InputTokens         int64          `json:"input_tokens"`
	OutputTokens        int64          `json:"output_tokens"`
	ModelCalls          int            `json:"model_calls"`
	ToolCalls           int            `json:"tool_calls"`
	Latency             agentLatency   `json:"latency"`
	ModelLatency        agentLatency   `json:"model_latency"`
	FailureClasses      map[string]int `json:"failure_classes"`
	// PendingCalls counts the calls of the trials' traces and judge
	// traces that the gateway accepted (a durable receipt) and whose
	// usage event is not written yet: the figures above do not hold them.
	PendingCalls int `json:"pending_calls"`
	// MetricsState says whether the figures are final (metricsComplete
	// and the states next to it); MetricsComplete is true only for
	// "complete".
	MetricsState    string           `json:"metrics_state"`
	MetricsComplete bool             `json:"metrics_complete"`
	Tasks           []agentTaskScore `json:"tasks"`
	costPerSuccess  *big.Rat
}

type agentScorecardView struct {
	Targets []agentTargetScore `json:"targets"`
	// Recommended is the target with the lowest cost per success among
	// those within five points of the best pass rate (by pass rate alone
	// when a cost is not known), and why.
	Recommended       string `json:"recommended,omitempty"`
	RecommendedReason string `json:"recommended_reason,omitempty"`
}

// The states of a target's metrics. Only "complete" declares the figures
// final: unknown is not zero, and a ledger that may still grow is not
// complete.
const (
	// Every planned trial is recorded, every verdict has a call in the
	// ledger, no cost is unknown or partial, and every call the gateway
	// accepted for the trials' traces is in the ledger.
	metricsComplete = "complete"
	// A call the gateway accepted for a trial's trace is not in the
	// ledger yet (its answer was served, its usage event is being
	// written): the figures will grow. It ends by itself, when the call
	// is written or its receipt's lease expires (then with unknown cost).
	metricsPending = "pending"
	// A trial is missing, a verdict has no call in the ledger, or a cost
	// is unknown or partial.
	metricsIncomplete = "incomplete"
	// Nothing is known to be missing, and nothing proves it: without
	// durable receipts (durable_usage) the gateway holds no record of a
	// call before its usage event, so a call still being written cannot
	// be told from a call never made.
	metricsUnverified = "unverified"
)

// metricsState decides a target's state from what is known to be missing
// (gaps), the calls accepted and not yet written (pending) and whether
// the gateway writes durable receipts, without which "no pending call"
// proves nothing.
func metricsState(gaps bool, pending int, receipts bool) string {
	switch {
	case pending > 0:
		return metricsPending
	case gaps:
		return metricsIncomplete
	case !receipts:
		return metricsUnverified
	default:
		return metricsComplete
	}
}

func agentRatio(n, d int) float64 {
	if d == 0 {
		return 0
	}
	return math.Round(float64(n)/float64(d)*10000) / 10000
}

// agentScorecard reads the scorecard of the recorded trials. receipts
// says whether the gateway writes a durable receipt before each call
// (durable_usage): only then does a trace with no pending call have every
// accepted call in its ledger.
func agentScorecard(ev store.AgentEval, trials []store.AgentTrial, receipts bool) agentScorecardView {
	byRun := map[string][]store.AgentTrial{}
	for _, t := range trials {
		byRun[t.RunID] = append(byRun[t.RunID], t)
	}
	out := agentScorecardView{Targets: []agentTargetScore{}}
	for _, target := range ev.Targets {
		sc := agentTargetScore{Label: target.Label, Kind: target.Kind, Model: target.Model, RunID: target.RunID, Planned: len(ev.TaskIDs) * ev.Trials, FailureClasses: map[string]int{}, Tasks: []agentTaskScore{}}
		agent, judge := newAgentCost(), newAgentCost()
		perTask := map[string]*agentTaskScore{}
		for _, id := range ev.TaskIDs {
			perTask[id] = &agentTaskScore{TaskID: id}
		}
		var durations, modelDurations []int64
		complete := true
		for _, t := range byRun[target.RunID] {
			task := perTask[t.TaskID]
			if task == nil || t.Trial < 1 || t.Trial > ev.Trials {
				continue
			}
			sc.Recorded++
			task.Recorded++
			switch t.Outcome {
			case "pass":
				sc.Passed++
				task.Passed++
			case "fail":
				sc.Failed++
			default:
				sc.Errors++
				task.Errors++
			}
			if t.FailureClass != "" {
				sc.FailureClasses[t.FailureClass]++
			}
			agent.add(t.Agent.LedgerCost)
			judge.add(t.Judge.LedgerCost)
			sc.InputTokens += t.Agent.InputTokens
			sc.OutputTokens += t.Agent.OutputTokens
			sc.ModelCalls += t.Agent.ModelCalls
			// A call accepted and not yet written has a cost the sum
			// does not hold: until it is written the sum is a lower
			// bound (partial), never a known total.
			sc.PendingCalls += t.Agent.PendingCalls + t.Judge.PendingCalls
			agent.unmeasured += t.Agent.PendingCalls
			judge.unmeasured += t.Judge.PendingCalls
			if t.ToolCalls != nil {
				sc.ToolCalls += *t.ToolCalls
			}
			durations = append(durations, t.LatencyMS)
			if t.Agent.ModelCalls > 0 {
				modelDurations = append(modelDurations, t.Agent.ModelDurationMS)
			} else if t.Outcome != "error" {
				// A verdict with no recorded model call: the trial's
				// cost is not in the ledger (a call outside the gateway,
				// or one not yet written), so the target's is not known.
				complete = false
				agent.unmeasured++
			}
		}
		sc.Missing = sc.Planned - sc.Recorded
		sc.PassRate = agentRatio(sc.Passed, sc.Planned)
		anyPass, allPass := 0, 0
		for _, id := range ev.TaskIDs {
			task := perTask[id]
			sc.Tasks = append(sc.Tasks, *task)
			if task.Passed > 0 {
				anyPass++
			}
			if task.Passed == ev.Trials {
				allPass++
			}
		}
		sc.PassAtK, sc.PassAllK = agentRatio(anyPass, len(ev.TaskIDs)), agentRatio(allPass, len(ev.TaskIDs))
		total := agent.merge(judge)
		sc.AgentCost, sc.JudgeCost, sc.TotalCost = agent.view(), judge.view(), total.view()
		sc.CostPerSuccessState = total.state()
		if sc.Passed > 0 && (total.state() == "known" || total.state() == "partial") {
			per := new(big.Rat).Quo(total.known, new(big.Rat).SetInt64(int64(sc.Passed)))
			v := decimalString(per)
			sc.CostPerSuccess, sc.costPerSuccess = &v, per
		}
		sc.Latency, sc.ModelLatency = latencyOf(durations), latencyOf(modelDurations)
		// One call of a trial in the ledger does not make the trial's
		// ledger whole: a trial of two calls would read as complete while
		// the second is still being written. What decides is the calls
		// the gateway accepted for the trial (metricsState).
		gaps := !complete || sc.Missing != 0 || total.state() == "partial" || total.state() == "unknown"
		sc.MetricsState = metricsState(gaps, sc.PendingCalls, receipts)
		sc.MetricsComplete = sc.MetricsState == metricsComplete
		out.Targets = append(out.Targets, sc)
	}
	out.Recommended, out.RecommendedReason = recommendTarget(out.Targets)
	return out
}

// recommendTarget picks, among targets with a passing trial, the lowest
// cost per success within five points of the best pass rate; when a
// candidate's cost is not known exactly, the best pass rate alone.
func recommendTarget(targets []agentTargetScore) (string, string) {
	best := -1.0
	for _, t := range targets {
		if t.Passed > 0 && t.PassRate > best {
			best = t.PassRate
		}
	}
	if best < 0 {
		return "", ""
	}
	var candidates []agentTargetScore
	costed := true
	for _, t := range targets {
		if t.Passed > 0 && t.PassRate >= best-0.05 {
			candidates = append(candidates, t)
			if t.costPerSuccess == nil || t.CostPerSuccessState != "known" {
				costed = false
			}
		}
	}
	if !costed {
		top := candidates[0]
		for _, t := range candidates[1:] {
			if t.PassRate > top.PassRate {
				top = t
			}
		}
		return top.Label, "best pass rate (the cost per success of a candidate is not known exactly)"
	}
	top := candidates[0]
	for _, t := range candidates[1:] {
		if c := t.costPerSuccess.Cmp(top.costPerSuccess); c < 0 || (c == 0 && t.PassRate > top.PassRate) {
			top = t
		}
	}
	return top.Label, "lowest cost per success within five points of the best pass rate"
}
