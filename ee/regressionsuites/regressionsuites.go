// Package regressionsuites is the Enterprise regression suites of the
// evals (regression_suites), under the m7gtw Enterprise License: a
// team's dataset run against an alias with assertions, the verdict a CI
// reads and the console and public routes.
package regressionsuites

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Regression suites (flag regression_suites, tenant; requires
// experiment_traces). A suite runs a team's dataset against an alias, with
// assertions: an evaluator of the team passes an item when its result's
// assessment is pass; a sentence ("The answer names the refund window") is
// judged true or false by the suite's judge alias. An item adds its own
// assertions and may override the trials in its metadata:
//
//	{"assertions": [{"name": "polite", "text": "The answer is polite"},
//	                {"name": "exact", "evaluator": "exact-match"}],
//	 "execution_policy": {"runs_per_item": 3, "pass_threshold": 2}}
//
// Each item runs runs_per_item trials (1-5); it passes when at least
// pass_threshold trials pass every assertion that applies to it. The
// suite passes when the share of passing items reaches min_pass_rate.
// Verdicts: passed (exit 0), failed (exit 1), error (exit 2: the run
// failed or was canceled), running (no exit yet; poll again).

const (
	maxSuiteAssertions     = 20
	maxItemAssertions      = 5
	maxSuiteRunsPerItem    = 5
	maxSuiteTrialRunItems  = 2000
	suiteAssertionTextRune = 1000
)

const regressionSuitesFlag = "regression_suites"

type module struct{ h eehooks.EvalHost }

func init() {
	route := func(pattern string, handler func(*module) http.HandlerFunc) eehooks.EvalRoute {
		return eehooks.EvalRoute{Pattern: pattern, Handler: func(h eehooks.EvalHost) http.HandlerFunc { return handler(&module{h: h}) }}
	}
	eehooks.EvalRoutes = append(eehooks.EvalRoutes,
		route("GET /api/admin/evals/suites", func(m *module) http.HandlerFunc { return m.listSuites }),
		route("POST /api/admin/evals/suites", func(m *module) http.HandlerFunc { return m.createSuite }),
		route("GET /api/admin/evals/suites/{id}", func(m *module) http.HandlerFunc { return m.getSuite }),
		route("PUT /api/admin/evals/suites/{id}", func(m *module) http.HandlerFunc { return m.updateSuite }),
		route("DELETE /api/admin/evals/suites/{id}", func(m *module) http.HandlerFunc { return m.deleteSuite }),
		route("POST /api/admin/evals/suites/{id}/runs", func(m *module) http.HandlerFunc { return m.runSuiteAdmin }),
		route("GET /api/admin/evals/suite-runs/{run}", func(m *module) http.HandlerFunc { return m.suiteRunAdmin }),
		route("POST /v1/eval-suites/{id}/runs", func(m *module) http.HandlerFunc { return m.runSuitePublic }),
		route("GET /v1/eval-suites/runs/{run}", func(m *module) http.HandlerFunc { return m.suiteRunPublic }),
	)
	eehooks.SuiteRunJudges = func(ctx context.Context, h eehooks.EvalHost, runID string) (func(runItem string) map[string]bool, error) {
		m := &module{h: h}
		sn, err := m.runSuiteSnapshot(ctx, runID)
		if err != nil {
			return nil, err
		}
		return func(runItem string) map[string]bool { return sn.judgesOf(m.h.DatasetItemOf(runItem)) }, nil
	}
	eehooks.SuiteRunVerdict = func(ctx context.Context, h eehooks.EvalHost, run store.EvalRun) (string, error) {
		v, err := (&module{h: h}).suiteVerdictOf(ctx, run)
		return v.Verdict, err
	}
}

func invalid(msg string) error { return eehooks.EvalInvalidInput{Msg: msg} }

func invalidf(format string, args ...any) error {
	return eehooks.EvalInvalidInput{Msg: fmt.Sprintf(format, args...)}
}

func (m *module) suitesOn(c *config.Config) bool {
	return c != nil && c.Features[regressionSuitesFlag] && m.h.ExperimentTracesOn(c)
}

// sessionSuites reports whether a session sees a team's suites.
func (m *module) sessionSuites(r *http.Request, team string) bool {
	return m.suitesOn(m.h.Config(r)) && m.h.SessionExperimentTraces(r, team) && (team == "" || m.h.KeyTeamFeature(r, team, regressionSuitesFlag))
}

func (m *module) suitesReady(w http.ResponseWriter, r *http.Request, write bool) (eehooks.EvalScope, bool) {
	if !m.suitesOn(m.h.Config(r)) {
		m.h.Problem(w, 404, "feature_disabled", "Regression suites (regression_suites) are disabled")
		return eehooks.EvalScope{}, false
	}
	return m.h.EvalReady(w, r, write)
}

// suiteInput is the body of a create or an update.
type suiteInput struct {
	TeamID         string                 `json:"team_id"`
	Name           string                 `json:"name"`
	Description    string                 `json:"description"`
	DatasetID      string                 `json:"dataset_id"`
	Model          string                 `json:"model"`
	PromptID       string                 `json:"prompt_id"`
	PromptRevision int                    `json:"prompt_revision"`
	JudgeModel     string                 `json:"judge_model"`
	Assertions     []store.SuiteAssertion `json:"assertions"`
	RunsPerItem    int                    `json:"runs_per_item"`
	PassThreshold  int                    `json:"pass_threshold"`
	MinPassRate    *float64               `json:"min_pass_rate"`
}

// checkSuite validates a suite and fills its defaults (one trial, every
// trial must pass, every item must pass).
func (m *module) checkSuite(ctx context.Context, c *config.Config, in suiteInput, all bool, teams []string) (store.EvalSuite, error) {
	v := store.EvalSuite{TeamID: in.TeamID, Name: strings.TrimSpace(in.Name), Description: in.Description, DatasetID: in.DatasetID, Model: in.Model, PromptID: in.PromptID, PromptRevision: in.PromptRevision, JudgeModel: in.JudgeModel, Assertions: in.Assertions, RunsPerItem: in.RunsPerItem, PassThreshold: in.PassThreshold, MinPassRate: 1}
	if !m.h.ValidEvalName(v.Name, 120) || utf8.RuneCountInString(v.Description) > 1000 {
		return v, invalid("name must be 1-120 characters and description at most 1000")
	}
	if v.RunsPerItem == 0 {
		v.RunsPerItem = 1
	}
	if v.PassThreshold == 0 {
		v.PassThreshold = v.RunsPerItem
	}
	if v.RunsPerItem < 1 || v.RunsPerItem > maxSuiteRunsPerItem || v.PassThreshold < 1 || v.PassThreshold > v.RunsPerItem {
		return v, invalid("runs_per_item is 1-5 and pass_threshold 1 to runs_per_item")
	}
	if in.MinPassRate != nil {
		if math.IsNaN(*in.MinPassRate) || *in.MinPassRate < 0 || *in.MinPassRate > 1 {
			return v, invalid("min_pass_rate is a share from 0 to 1")
		}
		v.MinPassRate = *in.MinPassRate
	}
	if !chatAlias(c, v.Model) {
		return v, invalid("model must be an enabled chat alias")
	}
	if v.PromptRevision != 0 && v.PromptID == "" || v.PromptRevision < 0 || v.PromptRevision > config.MaxPromptRevisions {
		return v, invalid("prompt_revision needs prompt_id and is 1-100")
	}
	if v.PromptID != "" {
		if _, err := m.h.TeamPromptRevision(ctx, c, v.TeamID, v.PromptID, v.PromptRevision); err != nil {
			return v, invalid("prompt not available for this team")
		}
	}
	if len(v.Assertions) == 0 || len(v.Assertions) > maxSuiteAssertions {
		return v, invalid("a suite has 1-20 assertions")
	}
	if err := m.checkAssertions(ctx, c, v.TeamID, v.JudgeModel, v.Assertions, all, teams); err != nil {
		return v, err
	}
	return v, nil
}

// chatAlias reports an enabled chat alias of the configuration.
func chatAlias(c *config.Config, id string) bool {
	for _, m := range c.Models {
		if m.ID == id && !m.Disabled && m.Supports("chat") {
			return true
		}
	}
	return false
}

// checkAssertions validates a list of assertions of a team: unique names,
// an evaluator of the team usable on dataset items, or a sentence with a
// judge alias.
func (m *module) checkAssertions(ctx context.Context, c *config.Config, team, judge string, list []store.SuiteAssertion, all bool, teams []string) error {
	names := map[string]bool{}
	for i := range list {
		a := &list[i]
		a.Name = strings.TrimSpace(a.Name)
		if !m.h.ValidEvalName(a.Name, 80) || names[a.Name] {
			return invalidf("assertion %d: a unique name of 1-80 characters", i+1)
		}
		names[a.Name] = true
		switch {
		case a.EvaluatorID != "" && a.Text == "":
			ev, err := m.h.Store().GetEvaluator(ctx, a.EvaluatorID, all, teams)
			if err != nil || ev.TeamID != team {
				return invalidf("assertion %s: evaluator not found in the suite's team", a.Name)
			}
			_, hasPass, err := m.h.EvaluatorSnapshot(c, ev)
			if err != nil {
				return invalidf("assertion %s: %s", a.Name, err.Error())
			}
			if !hasPass {
				return invalidf("assertion %s: evaluator %s has no pass criteria, so it cannot pass or fail an item", a.Name, ev.Name)
			}
		case a.Text != "" && a.EvaluatorID == "":
			if utf8.RuneCountInString(a.Text) > suiteAssertionTextRune || strings.ContainsRune(a.Text, 0) {
				return invalidf("assertion %s: the sentence is at most 1000 characters", a.Name)
			}
			if !chatAlias(c, judge) {
				return invalidf("assertion %s: a sentence needs judge_model, an enabled chat alias", a.Name)
			}
		default:
			return invalidf("assertion %s: give evaluator_id or text, not both", a.Name)
		}
	}
	return nil
}

func (m *module) listSuites(w http.ResponseWriter, r *http.Request) {
	scope, ok := m.suitesReady(w, r, false)
	if !ok {
		return
	}
	list, err := m.h.Store().ListSuites(r.Context(), scope.All, scope.Teams)
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	shown := []store.EvalSuite{}
	for _, v := range list {
		if m.sessionSuites(r, v.TeamID) {
			shown = append(shown, v)
		}
	}
	m.h.JSON(w, 200, map[string]any{"data": shown})
}

func (m *module) createSuite(w http.ResponseWriter, r *http.Request) {
	scope, ok := m.suitesReady(w, r, true)
	if !ok {
		return
	}
	var in suiteInput
	if !m.h.DecodeJSON(w, r, &in) || !m.h.EvalWritableTeam(w, scope, in.TeamID) {
		return
	}
	if !m.sessionSuites(r, in.TeamID) {
		m.h.Problem(w, 403, "entitlement_forbidden", "The team's plan does not include regression_suites and experiment_traces")
		return
	}
	d, err := m.h.Store().GetDataset(r.Context(), in.DatasetID, scope.All, scope.Teams)
	if err == nil && d.TeamID != in.TeamID {
		err = store.ErrIdentityNotFound
	}
	if err != nil {
		m.h.Problem(w, 400, "invalid_request", "dataset_id must be a dataset of the suite's team")
		return
	}
	v, err := m.checkSuite(r.Context(), m.h.Config(r), in, scope.All, scope.Teams)
	if err != nil {
		m.h.InputProblem(w, r, err, 400, "invalid_request")
		return
	}
	v.ID, v.CreatedBy = m.h.NewEvalID("suite"), m.h.ConsoleActor(r)
	out, err := m.h.Store().CreateSuite(r.Context(), v, m.h.ConsoleActor(r), m.h.RequestID(r))
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	m.h.JSON(w, 201, out)
}

// suiteOf reads a suite of the session's scope, with the flags on for its
// team.
func (m *module) suiteOf(w http.ResponseWriter, r *http.Request, write bool) (store.EvalSuite, eehooks.EvalScope, bool) {
	scope, ok := m.suitesReady(w, r, write)
	if !ok {
		return store.EvalSuite{}, scope, false
	}
	v, err := m.h.Store().GetSuite(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err == nil && (!m.sessionSuites(r, v.TeamID) || write && !scope.All && !slices.Contains(scope.Teams, v.TeamID)) {
		err = store.ErrIdentityNotFound
	}
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return v, scope, false
	}
	return v, scope, true
}

func (m *module) getSuite(w http.ResponseWriter, r *http.Request) {
	v, scope, ok := m.suiteOf(w, r, false)
	if !ok {
		return
	}
	runs, err := m.h.Store().SuiteRuns(r.Context(), v.ID, scope.All, scope.Teams, 20)
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	type runVerdict struct {
		store.EvalRun
		Verdict *suiteVerdict `json:"verdict,omitempty"`
	}
	out := make([]runVerdict, 0, len(runs))
	for _, run := range runs {
		rv := runVerdict{EvalRun: run}
		rv.Evaluators = nil
		if verdict, err := m.suiteVerdictOf(r.Context(), run); err == nil {
			rv.Verdict = &verdict
		}
		out = append(out, rv)
	}
	m.h.JSON(w, 200, map[string]any{"suite": v, "runs": out})
}

func (m *module) updateSuite(w http.ResponseWriter, r *http.Request) {
	v, scope, ok := m.suiteOf(w, r, true)
	if !ok {
		return
	}
	var in suiteInput
	if !m.h.DecodeJSON(w, r, &in) {
		return
	}
	in.TeamID, in.DatasetID = v.TeamID, v.DatasetID
	next, err := m.checkSuite(r.Context(), m.h.Config(r), in, scope.All, scope.Teams)
	if err != nil {
		m.h.InputProblem(w, r, err, 400, "invalid_request")
		return
	}
	next.ID = v.ID
	out, err := m.h.Store().UpdateSuite(r.Context(), next, scope.All, scope.Teams, m.h.ConsoleActor(r), m.h.RequestID(r))
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	m.h.JSON(w, 200, out)
}

func (m *module) deleteSuite(w http.ResponseWriter, r *http.Request) {
	v, scope, ok := m.suiteOf(w, r, true)
	if !ok {
		return
	}
	if err := m.h.Store().DeleteSuite(r.Context(), v.ID, scope.All, scope.Teams, m.h.ConsoleActor(r), m.h.RequestID(r)); err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	w.WriteHeader(204)
}

func (m *module) runSuiteAdmin(w http.ResponseWriter, r *http.Request) {
	v, scope, ok := m.suiteOf(w, r, true)
	if !ok {
		return
	}
	run, err := m.startSuiteRun(r.Context(), m.h.Config(r), v, m.h.ConsoleActor(r), m.h.RequestID(r), "", scope.All, scope.Teams)
	if err != nil {
		m.h.InputProblem(w, r, err, 400, "invalid_request")
		return
	}
	m.h.JSON(w, 201, run)
}

func (m *module) suiteRunAdmin(w http.ResponseWriter, r *http.Request) {
	scope, ok := m.suitesReady(w, r, false)
	if !ok {
		return
	}
	run, err := m.h.Store().GetRun(r.Context(), r.PathValue("run"), scope.All, scope.Teams)
	if err == nil && (run.SuiteID == "" || !m.sessionSuites(r, run.TeamID)) {
		err = store.ErrIdentityNotFound
	}
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	verdict, err := m.suiteVerdictOf(r.Context(), run)
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	m.h.JSON(w, 200, verdict)
}

// --- public CI API ---

// suiteKey authenticates a key of a team whose plan has the suites.
func (m *module) suiteKey(w http.ResponseWriter, r *http.Request, scope string) *config.Key {
	if !m.suitesOn(m.h.Config(r)) {
		m.h.Problem(w, 404, "feature_disabled", "Regression suites (regression_suites) are disabled")
		return nil
	}
	k := m.h.EvalKey(w, r, scope)
	if k == nil {
		return nil
	}
	if !m.h.TeamExperimentTraces(r.Context(), k.Team) || !m.h.TeamFeatureOn(r.Context(), m.h.Config(r), regressionSuitesFlag, k.Team) {
		m.h.Problem(w, 404, "feature_disabled", "The key's team plan does not include regression_suites")
		return nil
	}
	return k
}

// runSuitePublic starts a suite run for CI: a key of the suite's team
// with evals:write. The request's traceparent, when valid, is recorded on
// every item's request span (experiment_ci_traceparent): each item keeps
// its own trace, joined to the CI's by that attribute.
func (m *module) runSuitePublic(w http.ResponseWriter, r *http.Request) {
	k := m.suiteKey(w, r, "evals:write")
	if k == nil {
		return
	}
	v, err := m.h.Store().GetSuite(r.Context(), r.PathValue("id"), false, []string{k.Team})
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	caller := ""
	if _, _, _, ok := telemetry.ParseTraceparent(r.Header.Get("traceparent")); ok {
		caller = r.Header.Get("traceparent")
	}
	run, err := m.startSuiteRun(r.Context(), m.h.Config(r), v, "key:"+k.ID, m.h.RequestID(r), caller, false, []string{k.Team})
	if err != nil {
		m.h.InputProblem(w, r, err, 400, "invalid_request")
		return
	}
	verdict, _ := m.suiteVerdictOf(r.Context(), run)
	m.h.JSON(w, 201, verdict)
}

func (m *module) suiteRunPublic(w http.ResponseWriter, r *http.Request) {
	k := m.suiteKey(w, r, "evals:read")
	if k == nil {
		return
	}
	run, err := m.h.Store().GetRun(r.Context(), r.PathValue("run"), false, []string{k.Team})
	if err == nil && run.SuiteID == "" {
		err = store.ErrIdentityNotFound
	}
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	verdict, err := m.suiteVerdictOf(r.Context(), run)
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	m.h.JSON(w, 200, verdict)
}

// --- execution ---

// suiteSnapshot is the suite as a run executes it: the suite, the score
// name each assertion is read from, and each item's own assertions and
// policy.
type suiteSnapshot struct {
	Suite store.EvalSuite `json:"suite"`
	// Assertions maps an assertion name to the evaluator snapshot ID that
	// judges it and the result name it writes.
	Assertions map[string]suiteJudge `json:"assertions"`
	// Items holds, per dataset item, its own assertion names and policy.
	Items map[string]suiteItemPolicy `json:"items,omitempty"`
}

type suiteJudge struct {
	EvaluatorID string `json:"evaluator_id"`
	ResultName  string `json:"result_name"`
}

type suiteItemPolicy struct {
	Assertions    []string `json:"assertions,omitempty"`
	RunsPerItem   int      `json:"runs_per_item,omitempty"`
	PassThreshold int      `json:"pass_threshold,omitempty"`
}

// policy is the trials and threshold of an item: its own, else the
// suite's.
func (sn *suiteSnapshot) policy(item string) (int, int) {
	n, k := sn.Suite.RunsPerItem, sn.Suite.PassThreshold
	if p, ok := sn.Items[item]; ok && p.RunsPerItem > 0 {
		n, k = p.RunsPerItem, p.PassThreshold
	}
	return n, k
}

// assertionsOf lists the assertion names that apply to an item.
func (sn *suiteSnapshot) assertionsOf(item string) []string {
	out := []string{}
	for _, a := range sn.Suite.Assertions {
		out = append(out, a.Name)
	}
	return append(out, sn.Items[item].Assertions...)
}

// judgesOf is the evaluator snapshot IDs that judge a dataset item.
func (sn *suiteSnapshot) judgesOf(item string) map[string]bool {
	want := map[string]bool{}
	for _, name := range sn.assertionsOf(item) {
		want[sn.Assertions[name].EvaluatorID] = true
	}
	return want
}

func (m *module) runSuiteSnapshot(ctx context.Context, runID string) (*suiteSnapshot, error) {
	raw, err := m.h.Store().RunSuiteSnapshot(ctx, runID)
	if err != nil {
		return nil, err
	}
	var sn suiteSnapshot
	if len(raw) == 0 || json.Unmarshal(raw, &sn) != nil {
		return nil, errors.New("the run's suite snapshot is unreadable")
	}
	return &sn, nil
}

// sentencePrompt is the judge prompt of a sentence assertion.
const sentencePrompt = "You check one statement about an answer.\n\nStatement:\n%s\n\nQuestion given to the assistant:\n{{input}}\n\nReference answer (may be empty):\n{{expected}}\n\nAnswer to check:\n{{output}}\n\nScore true when the statement holds for the answer, false otherwise."

// sentenceJudge is the evaluator a sentence assertion runs as: a boolean
// judge of the suite's judge alias, passing on true. It is not stored as
// an evaluator; the run's snapshot keeps it.
func (m *module) sentenceJudge(team, judge string, a store.SuiteAssertion) (string, json.RawMessage) {
	sum := sha256.Sum256([]byte(team + "\x00" + judge + "\x00" + a.Name + "\x00" + a.Text))
	id := "assert_" + hex.EncodeToString(sum[:10])
	return id, m.h.BooleanJudgeSnapshot(store.EvalEvaluator{ID: id, TeamID: team, Name: a.Name, JudgeModel: judge, Prompt: fmt.Sprintf(sentencePrompt, a.Text), Version: 1})
}

// itemAssertions reads an item's own assertions and policy from its
// metadata.
func itemAssertions(meta json.RawMessage) ([]itemAssertion, suiteItemPolicy, error) {
	var m struct {
		Assertions []itemAssertion `json:"assertions"`
		Policy     *struct {
			RunsPerItem   int `json:"runs_per_item"`
			PassThreshold int `json:"pass_threshold"`
		} `json:"execution_policy"`
	}
	var policy suiteItemPolicy
	if len(meta) == 0 || string(meta) == "null" {
		return nil, policy, nil
	}
	var keys map[string]json.RawMessage
	if json.Unmarshal(meta, &keys) != nil {
		// Metadata that is not an object names no assertion.
		return nil, policy, nil
	}
	_, hasAssertions := keys["assertions"]
	_, hasPolicy := keys["execution_policy"]
	if !hasAssertions && !hasPolicy {
		return nil, policy, nil
	}
	// An item that names its own assertions or policy must be read as it
	// says: one that cannot be is refused, never run without them.
	if err := json.Unmarshal(meta, &m); err != nil {
		return nil, policy, errors.New("assertions is a list of {name, text} or {name, evaluator} and execution_policy an object {runs_per_item, pass_threshold}")
	}
	if len(m.Assertions) > maxItemAssertions {
		return nil, policy, errors.New("an item has at most 5 assertions")
	}
	if p := m.Policy; p != nil {
		if p.RunsPerItem < 1 || p.RunsPerItem > maxSuiteRunsPerItem || p.PassThreshold < 1 || p.PassThreshold > p.RunsPerItem {
			return nil, policy, errors.New("execution_policy: runs_per_item is 1-5 and pass_threshold 1 to runs_per_item")
		}
		policy.RunsPerItem, policy.PassThreshold = p.RunsPerItem, p.PassThreshold
	}
	return m.Assertions, policy, nil
}

// itemAssertion is an item's own assertion: a sentence, or an evaluator of
// the team by name.
type itemAssertion struct {
	Name      string `json:"name"`
	Text      string `json:"text"`
	Evaluator string `json:"evaluator"`
}

// startSuiteRun snapshots a suite and starts its run: the dataset as it
// is now, each item repeated by its trials, every assertion's judge.
func (m *module) startSuiteRun(ctx context.Context, c *config.Config, v store.EvalSuite, actor, requestID, callerTraceparent string, all bool, teams []string) (store.EvalRun, error) {
	if err := m.checkAssertions(ctx, c, v.TeamID, v.JudgeModel, v.Assertions, all, teams); err != nil {
		return store.EvalRun{}, err
	}
	if !chatAlias(c, v.Model) {
		return store.EvalRun{}, invalid("the suite's model is no longer an enabled chat alias")
	}
	items, asOf, err := m.h.Store().DatasetSnapshot(ctx, v.DatasetID)
	if err != nil {
		return store.EvalRun{}, err
	}
	sn := suiteSnapshot{Suite: v, Assertions: map[string]suiteJudge{}, Items: map[string]suiteItemPolicy{}}
	judges := map[string]json.RawMessage{}
	addEvaluator := func(name, evaluatorID string) error {
		ev, err := m.h.Store().GetEvaluator(ctx, evaluatorID, true, nil)
		if err != nil || ev.TeamID != v.TeamID {
			return invalidf("assertion %s: evaluator not found in the suite's team", name)
		}
		snapshot, _, err := m.h.EvaluatorSnapshot(c, ev)
		if err != nil {
			return invalidf("assertion %s: %s", name, err.Error())
		}
		judges[ev.ID] = snapshot
		sn.Assertions[name] = suiteJudge{EvaluatorID: ev.ID, ResultName: ev.Name}
		return nil
	}
	for _, a := range v.Assertions {
		if a.EvaluatorID != "" {
			if err := addEvaluator(a.Name, a.EvaluatorID); err != nil {
				return store.EvalRun{}, err
			}
			continue
		}
		id, j := m.sentenceJudge(v.TeamID, v.JudgeModel, a)
		judges[id] = j
		sn.Assertions[a.Name] = suiteJudge{EvaluatorID: id, ResultName: a.Name}
	}
	// Each item reads its assertions by result name: two that write the
	// same name could not be told apart.
	resultNames := map[string]bool{}
	for _, j := range sn.Assertions {
		if resultNames[j.ResultName] {
			return store.EvalRun{}, invalidf("two assertions write the result %s; rename one", j.ResultName)
		}
		resultNames[j.ResultName] = true
	}
	trials := []store.EvalDatasetItem{}
	byName := map[string]string{}
	for _, it := range items {
		own, policy, err := itemAssertions(it.Metadata)
		if err != nil {
			return store.EvalRun{}, invalidf("item %s: %s", it.ID, err.Error())
		}
		ownNames, ownResults := map[string]bool{}, map[string]bool{}
		for _, a := range own {
			name := strings.TrimSpace(a.Name)
			if !m.h.ValidEvalName(name, 80) {
				return store.EvalRun{}, invalidf("item %s: an assertion needs a name of 1-80 characters", it.ID)
			}
			if ownNames[name] {
				return store.EvalRun{}, invalidf("item %s: two assertions are named %s", it.ID, name)
			}
			ownNames[name] = true
			key := it.ID + "/" + name
			if _, global := sn.Assertions[name]; global {
				return store.EvalRun{}, invalidf("item %s: assertion %s repeats a suite assertion's name", it.ID, name)
			}
			switch {
			case a.Text != "" && a.Evaluator == "":
				if !chatAlias(c, v.JudgeModel) || utf8.RuneCountInString(a.Text) > suiteAssertionTextRune {
					return store.EvalRun{}, invalidf("item %s: assertion %s needs the suite's judge_model and at most 1000 characters", it.ID, name)
				}
				id, j := m.sentenceJudge(v.TeamID, v.JudgeModel, store.SuiteAssertion{Name: name, Text: a.Text})
				judges[id] = j
				sn.Assertions[key] = suiteJudge{EvaluatorID: id, ResultName: name}
			case a.Evaluator != "" && a.Text == "":
				id, ok := byName[a.Evaluator]
				if !ok {
					list, err := m.h.Store().ListEvaluators(ctx, false, []string{v.TeamID})
					if err != nil {
						return store.EvalRun{}, err
					}
					for _, ev := range list {
						byName[ev.Name] = ev.ID
					}
					id, ok = byName[a.Evaluator]
				}
				if !ok {
					return store.EvalRun{}, invalidf("item %s: evaluator %s not found in the suite's team", it.ID, a.Evaluator)
				}
				if err := addEvaluator(key, id); err != nil {
					return store.EvalRun{}, err
				}
			default:
				return store.EvalRun{}, invalidf("item %s: assertion %s takes text or evaluator", it.ID, name)
			}
			result := sn.Assertions[key].ResultName
			if resultNames[result] || ownResults[result] {
				return store.EvalRun{}, invalidf("item %s: assertion %s writes the result %s of another assertion", it.ID, name, result)
			}
			ownResults[result] = true
			policy.Assertions = append(policy.Assertions, key)
		}
		if len(policy.Assertions) > 0 || policy.RunsPerItem > 0 {
			sn.Items[it.ID] = policy
		}
		n, _ := sn.policy(it.ID)
		for t := 1; t <= n; t++ {
			trial := it
			if n > 1 {
				trial.ID = fmt.Sprintf("%s:t%d", it.ID, t)
			}
			trials = append(trials, trial)
		}
	}
	if len(trials) == 0 || len(trials) > maxSuiteTrialRunItems {
		return store.EvalRun{}, invalid("the suite needs 1-2000 trials (items times runs_per_item)")
	}
	if len(judges) > 30 {
		return store.EvalRun{}, invalid("a suite run uses at most 30 judges, suite and item assertions together")
	}
	snapshot := make([]json.RawMessage, 0, len(judges))
	for _, j := range judges {
		snapshot = append(snapshot, j)
	}
	evaluators, _ := json.Marshal(snapshot)
	revision := v.PromptRevision
	if v.PromptID != "" {
		if rev, err := m.h.TeamPromptRevision(ctx, c, v.TeamID, v.PromptID, v.PromptRevision); err != nil {
			return store.EvalRun{}, invalid("the suite's prompt is not available")
		} else {
			revision = rev
		}
	}
	organization, err := m.h.RecordedOrganization(ctx, v.TeamID)
	if err != nil {
		return store.EvalRun{}, err
	}
	name := m.h.BoundText(v.Name, 90) + " · " + time.Now().UTC().Format("2006-01-02 15:04:05")
	raw, _ := json.Marshal(sn)
	// The snapshot is written with the run: a replica that claims the run
	// at once finds it.
	run := store.EvalRun{ID: m.h.NewEvalID("run"), TeamID: v.TeamID, OrganizationID: organization, Name: name, DatasetID: v.DatasetID, DatasetAsOf: asOf, Model: v.Model, PromptID: v.PromptID, PromptRevision: revision, Evaluators: evaluators, CreatedBy: actor, Traced: true, SuiteID: v.ID, CallerTraceparent: callerTraceparent, SuiteSnapshot: raw}
	run, err = m.h.Store().CreateRun(ctx, run, trials, actor, requestID)
	if err != nil {
		return run, err
	}
	m.h.StartRun(run.ID)
	return run, nil
}

// --- verdict ---

// suiteVerdict is the CI answer of a suite run.
type suiteVerdict struct {
	RunID       string `json:"run_id"`
	SuiteID     string `json:"suite_id"`
	SuiteName   string `json:"suite_name"`
	Status      string `json:"status"`
	Verdict     string `json:"verdict"`
	ExitCode    *int   `json:"exit_code,omitempty"`
	Items       int    `json:"items"`
	PassedItems int    `json:"passed_items"`
	// PassRate is the share of passing items; MinPassRate the suite's.
	PassRate      *float64                `json:"pass_rate,omitempty"`
	MinPassRate   float64                 `json:"min_pass_rate"`
	RunsPerItem   int                     `json:"runs_per_item"`
	PassThreshold int                     `json:"pass_threshold"`
	Assertions    []suiteAssertionOutcome `json:"assertions"`
	FailedItems   []suiteItemOutcome      `json:"failed_items"`
	DatasetAsOf   time.Time               `json:"dataset_as_of"`
}

type suiteAssertionOutcome struct {
	Name     string   `json:"name"`
	Passed   int      `json:"passed"`
	Judged   int      `json:"judged"`
	PassRate *float64 `json:"pass_rate,omitempty"`
}

type suiteItemOutcome struct {
	ItemID        string   `json:"item_id"`
	Trials        int      `json:"trials"`
	PassedTrials  int      `json:"passed_trials"`
	PassThreshold int      `json:"pass_threshold"`
	Failing       []string `json:"failing"`
}

// suiteVerdictOf judges a suite run from its items and results: a trial
// passes when its call completed and every assertion that applies to its
// item has a valid ok result assessed pass; an item passes with at least
// its threshold of passing trials.
func (m *module) suiteVerdictOf(ctx context.Context, run store.EvalRun) (suiteVerdict, error) {
	sn, err := m.runSuiteSnapshot(ctx, run.ID)
	if err != nil {
		return suiteVerdict{}, err
	}
	v := suiteVerdict{RunID: run.ID, SuiteID: run.SuiteID, SuiteName: sn.Suite.Name, Status: run.Status, MinPassRate: sn.Suite.MinPassRate, RunsPerItem: sn.Suite.RunsPerItem, PassThreshold: sn.Suite.PassThreshold, Assertions: []suiteAssertionOutcome{}, FailedItems: []suiteItemOutcome{}, DatasetAsOf: run.DatasetAsOf}
	items, err := m.h.Store().RunItems(ctx, run.ID)
	if err != nil {
		return v, err
	}
	type tally struct{ passed, judged int }
	perAssertion := map[string]*tally{}
	order := []string{}
	for _, a := range sn.Suite.Assertions {
		perAssertion[a.Name], order = &tally{}, append(order, a.Name)
	}
	type itemTally struct {
		trials, passed int
		failing        map[string]bool
	}
	perItem := map[string]*itemTally{}
	itemOrder := []string{}
	for _, it := range items {
		dsItem := m.h.DatasetItemOf(it.ItemID)
		t := perItem[dsItem]
		if t == nil {
			t = &itemTally{failing: map[string]bool{}}
			perItem[dsItem], itemOrder = t, append(itemOrder, dsItem)
		}
		t.trials++
		// A trial's results are read by their deterministic ID (its run,
		// item and judge): another result of the same name (a reviewer's,
		// an API score) never decides the verdict.
		byID := map[string]store.EvalScore{}
		for _, sc := range it.Scores {
			if sc.Valid {
				byID[sc.ID] = sc
			}
		}
		trialPass := it.Status == "completed"
		if !trialPass {
			t.failing["model call failed"] = true
		}
		for _, name := range sn.assertionsOf(dsItem) {
			judge := sn.Assertions[name]
			sc, found := byID[m.h.RunItemScoreID(run, it.ItemID, judge.EvaluatorID)]
			ok := found && sc.Status == "ok" && sc.Assessment == "pass"
			label := name
			if i := strings.Index(name, "/"); i >= 0 {
				label = name[i+1:]
			}
			if tl := perAssertion[name]; tl != nil && found && sc.Status == "ok" {
				tl.judged++
				if ok {
					tl.passed++
				}
			}
			if !ok {
				trialPass = false
				t.failing[label] = true
			}
		}
		if trialPass {
			t.passed++
		}
	}
	for _, name := range order {
		tl := perAssertion[name]
		o := suiteAssertionOutcome{Name: name, Passed: tl.passed, Judged: tl.judged}
		if tl.judged > 0 {
			rate := float64(tl.passed) / float64(tl.judged)
			o.PassRate = &rate
		}
		v.Assertions = append(v.Assertions, o)
	}
	for _, item := range itemOrder {
		t := perItem[item]
		_, threshold := sn.policy(item)
		v.Items++
		if t.passed >= threshold {
			v.PassedItems++
			continue
		}
		failing := make([]string, 0, len(t.failing))
		for f := range t.failing {
			failing = append(failing, f)
		}
		sort.Strings(failing)
		v.FailedItems = append(v.FailedItems, suiteItemOutcome{ItemID: item, Trials: t.trials, PassedTrials: t.passed, PassThreshold: threshold, Failing: failing})
	}
	if v.Items > 0 {
		rate := float64(v.PassedItems) / float64(v.Items)
		v.PassRate = &rate
	}
	code := func(n int) *int { return &n }
	switch run.Status {
	case "queued", "running":
		v.Verdict = "running"
	case "completed":
		if v.PassRate != nil && *v.PassRate+1e-9 >= v.MinPassRate {
			v.Verdict, v.ExitCode = "passed", code(0)
		} else {
			v.Verdict, v.ExitCode = "failed", code(1)
		}
	default:
		v.Verdict, v.ExitCode = "error", code(2)
	}
	return v, nil
}
