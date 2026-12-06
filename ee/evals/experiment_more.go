package evals

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/consolesession"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/mcpclient"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// The follow-up of experiments as traces. Under
// experiment_traces: trials, items grouped by session and judged per
// session, the task and judge parts of the cost. Under remote_experiments:
// runs whose items a team's own endpoint executes. Under
// experiment_summaries: a comparison summary through the team's chosen
// chat alias.

const (
	remoteExperimentsFlag   = "remote_experiments"
	experimentSummariesFlag = "experiment_summaries"
	helperExperimentSummary = "experiment_summary"
	maxRunTrials            = 10
	maxRunItems             = 2000
)

func (s *module) experimentMoreRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/evals/remote-endpoints", s.listRemoteEndpoints)
	mux.HandleFunc("POST /api/admin/evals/remote-endpoints", s.createRemoteEndpoint)
	mux.HandleFunc("PUT /api/admin/evals/remote-endpoints/{id}", s.updateRemoteEndpoint)
	mux.HandleFunc("DELETE /api/admin/evals/remote-endpoints/{id}", s.deleteRemoteEndpoint)
	mux.HandleFunc("POST /api/admin/evals/remote-endpoints/{id}/rotate-secret", s.rotateRemoteEndpointSecret)
	mux.HandleFunc("POST /v1/eval-remote/runs/{run}/items", s.remoteRunCallback)
	mux.HandleFunc("GET /api/admin/evals/runs/{id}/trials", s.runTrials)
	mux.HandleFunc("GET /api/admin/evals/runs/{id}/sessions", s.runSessions)
	mux.HandleFunc("GET /api/admin/evals/summary-settings", s.summarySettings)
	mux.HandleFunc("PUT /api/admin/evals/summary-settings/{team}", s.setSummaryModel)
	mux.HandleFunc("DELETE /api/admin/evals/summary-settings/{team}", s.setSummaryModel)
	mux.HandleFunc("POST /api/admin/evals/compare-summary", s.compareSummary)
}

func runTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// --- trials and sessions ---

// runSessionID bounds a session ID so its header, exp-<run>-<session>:t<n>,
// stays within the request log's 128 characters.
var runSessionID = lazyregexp.New(`^[A-Za-z0-9._-]{1,64}$`)

// expandRunItems repeats each item by its trials (the run's, or the
// item's metadata.trials) as "<item>:t<n>", and reads each item's
// metadata.session_id; a trial of a session item is its own
// conversation ("<session>:t<n>").
func expandRunItems(items []store.EvalDatasetItem, trials int, useSessions bool) ([]store.EvalDatasetItem, int, bool, error) {
	// An item's metadata.trials counts only when the run asks for trials,
	// and metadata.session_id only when it asks for sessions: a dataset
	// that happens to carry them runs as before.
	useTrials := trials > 0
	if trials == 0 {
		trials = 1
	}
	out := []store.EvalDatasetItem{}
	sessions := false
	for _, it := range items {
		var meta struct {
			Trials    *int            `json:"trials"`
			SessionID json.RawMessage `json:"session_id"`
		}
		n, sid := trials, ""
		if len(it.Metadata) > 0 && it.Metadata[0] == '{' {
			if err := json.Unmarshal(it.Metadata, &meta); err != nil {
				return nil, 0, false, invalidf("item %s: metadata.trials is a number and metadata.session_id a string", it.ID)
			}
			if meta.Trials != nil && useTrials {
				if *meta.Trials < 1 || *meta.Trials > maxRunTrials {
					return nil, 0, false, invalidf("item %s: metadata.trials is 1-10", it.ID)
				}
				n = *meta.Trials
			}
			if useSessions && len(meta.SessionID) > 0 && string(meta.SessionID) != "null" {
				if json.Unmarshal(meta.SessionID, &sid) != nil || !runSessionID.MatchString(sid) {
					return nil, 0, false, invalidf("item %s: metadata.session_id is 1-64 letters, digits, dot, dash or underscore", it.ID)
				}
				sessions = true
			}
		}
		for t := 1; t <= n; t++ {
			trial := it
			trial.RunSession = sid
			if n > 1 {
				trial.ID, trial.RunTrial = fmt.Sprintf("%s:t%d", it.ID, t), t
				if sid != "" {
					trial.RunSession = fmt.Sprintf("%s:t%d", sid, t)
				}
			}
			out = append(out, trial)
			if len(out) > maxRunItems {
				return nil, 0, false, invalid("the run needs 1-2000 items, trials included")
			}
		}
	}
	return out, trials, sessions, nil
}

// runUnit is the work of one worker turn: a lone item, or the items of a
// session in order, with the session's items already done (their turns
// open the conversation of a resumed run).
type runUnit struct {
	session string
	done    []store.EvalRunItem
	pending []store.EvalRunItem
}

// sessionTurn is an item's place in its session: metadata.turn, else
// its position by item ID.
func sessionTurn(it store.EvalRunItem) float64 {
	var meta struct {
		Turn *float64 `json:"turn"`
	}
	if len(it.Metadata) > 0 && json.Unmarshal(it.Metadata, &meta) == nil && meta.Turn != nil {
		return *meta.Turn
	}
	return math.Inf(1)
}

// sortSession orders a session's items by metadata.turn, then item ID.
func sortSession(items []store.EvalRunItem) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := sessionTurn(items[i]), sessionTurn(items[j])
		if a != b {
			return a < b
		}
		return items[i].ItemID < items[j].ItemID
	})
}

// runUnits groups a run's pending items: each item alone, and each
// session's items together in turn order. A session whose items are all
// done but that judged has not seen yet (judged false) is a unit too: a
// run resumed after the items finished still judges it.
func runUnits(all []store.EvalRunItem, judged map[string]bool, sessionJudges bool) []runUnit {
	units := []runUnit{}
	bySession := map[string]int{}
	for _, it := range all {
		if it.SessionID == "" {
			if it.Status == "pending" {
				units = append(units, runUnit{pending: []store.EvalRunItem{it}})
			}
			continue
		}
		i, ok := bySession[it.SessionID]
		if !ok {
			units = append(units, runUnit{session: it.SessionID})
			i = len(units) - 1
			bySession[it.SessionID] = i
		}
		if it.Status == "pending" {
			units[i].pending = append(units[i].pending, it)
		} else {
			units[i].done = append(units[i].done, it)
		}
	}
	out := units[:0]
	for _, u := range units {
		sortSession(u.pending)
		sortSession(u.done)
		if len(u.pending) > 0 || u.session != "" && sessionJudges && !judged[u.session] {
			out = append(out, u)
		}
	}
	return out
}

// sessionTurns is the conversation of one session as its items run.
type sessionTurns struct {
	mu      sync.Mutex
	header  string
	history []map[string]string
}

type sessionTurnsKey struct{}

func withSessionTurns(ctx context.Context, t *sessionTurns) context.Context {
	return context.WithValue(ctx, sessionTurnsKey{}, t)
}

func sessionTurnsOf(ctx context.Context) *sessionTurns {
	t, _ := ctx.Value(sessionTurnsKey{}).(*sessionTurns)
	return t
}

// turns opens a unit's conversation with the turns its done items had.
func (u runUnit) turns(runID string, prompt *config.PromptDefinition) *sessionTurns {
	t := &sessionTurns{header: "exp-" + runID + "-" + u.session}
	for _, it := range u.done {
		if it.Status != "completed" {
			continue
		}
		if msgs, err := runMessages(prompt, it.Input); err == nil {
			t.add(t.with(msgs), it.Output)
		}
	}
	return t
}

// with puts the conversation so far before an item's messages; a system
// message of the item is kept only when the conversation has none.
func (t *sessionTurns) with(msgs []map[string]string) []map[string]string {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := append([]map[string]string{}, t.history...)
	for _, m := range msgs {
		if m["role"] == "system" && len(t.history) > 0 {
			continue
		}
		out = append(out, m)
	}
	return out
}

// add records an item's turn: its messages and the answer.
func (t *sessionTurns) add(sent []map[string]string, output string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.history = append(append([]map[string]string{}, sent...), map[string]string{"role": "assistant", "content": output})
}

// splitSessionEvaluators separates the per-item and per-session judges.
func splitSessionEvaluators(all []runEvaluator) (items, sessions []runEvaluator) {
	for _, ev := range all {
		if ev.PerSession {
			sessions = append(sessions, ev)
		} else {
			items = append(items, ev)
		}
	}
	return items, sessions
}

// judgeRunSession judges one session of a run as a whole: input is the
// conversation (every turn), output its last answer, expected the last
// item's expected output. The result targets the session
// (exp:<run>:<session>) with a deterministic ID.
func (s *module) judgeRunSession(ctx context.Context, run store.EvalRun, prompt *config.PromptDefinition, evaluators []runEvaluator, session string) {
	all, err := s.Store().RunItems(ctx, run.ID)
	if err != nil {
		return
	}
	items := []store.EvalRunItem{}
	for _, it := range all {
		if it.SessionID == session && it.Status == "completed" {
			items = append(items, it)
		}
	}
	sortSession(items)
	turns := []map[string]string{}
	var last store.EvalRunItem
	for _, it := range items {
		if msgs, err := runMessages(prompt, it.Input); err == nil {
			for _, m := range msgs {
				if m["role"] != "system" {
					turns = append(turns, m)
				}
			}
		}
		turns = append(turns, map[string]string{"role": "assistant", "content": it.Output})
		last = it
	}
	if last.ItemID == "" {
		return
	}
	input, _ := json.Marshal(map[string]any{"messages": turns})
	callCtx := s.WithInternalCustomer(ctx, run.TeamID, store.CustomerIdentity{Org: run.CustomerOrg, Team: run.CustomerTeam, Member: run.CustomerMember}, "")
	for _, ev := range evaluators {
		judgeCtx, judged := s.startJudgeRun(callCtx, run.TeamID, "eval:"+run.ID)
		// Under the last item's request ID, so the run's and the
		// evaluator's costs count it: <item>.judge.<evaluator>.r<session>.
		sessionSum := sha256.Sum256([]byte(session))
		lastRequest := last.RequestID
		if lastRequest == "" {
			lastRequest = "eval." + run.ID + "." + last.ItemID
		}
		requestID := lastRequest + ".judge." + strings.TrimSuffix(ev.ID, ".session") + ".r" + hex.EncodeToString(sessionSum[:6])
		verdict, err := s.judge(judgeCtx, ev.EvalEvaluator, ev.OutputDef, judgeSources{Input: input, Output: last.Output, Expected: last.Expected, Metadata: last.Metadata}, "eval:"+run.ID, requestID)
		s.finishJudgeRun(ctx, judged)
		results, _ := s.teamResultsOn(ctx, run.TeamID)
		if err != nil && !results {
			continue
		}
		sum := sha256.Sum256([]byte(run.ID + "\x00session\x00" + session + "\x00" + ev.ID))
		meta, _ := json.Marshal(map[string]any{"evaluator_id": strings.TrimSuffix(ev.ID, ".session"), "evaluator_version": ev.Version, "judge_request_id": verdict.RequestID, "session": session})
		score := store.EvalScore{ID: "eval_" + hex.EncodeToString(sum[:12]), TeamID: run.TeamID, Name: ev.Name, DataType: ev.OutputDef.DataType, Value: verdict.Value, StringVal: verdict.StringValue, Comment: verdict.Explanation, Source: "eval", TargetType: "session", TargetID: store.SessionTarget(run.ID, session), RunID: run.ID, Metadata: meta, CreatedBy: "evaluator:" + ev.ID}
		if results {
			if err != nil {
				status, reason := judgeFailureReason(err)
				applyFailure(&score, ev.EvalEvaluator, ev.OutputDef, status, reason, err.Error())
			} else {
				applyVerdict(&score, ev.EvalEvaluator, ev.OutputDef, verdict)
			}
			score.Scope, score.SessionID = "session", "exp-"+run.ID+"-"+session
			score.EvaluatorID = strings.TrimSuffix(ev.ID, ".session")
			judged.stamp(&score)
		}
		stored := score
		if werr := s.PersistResult(ctx, func(ctx context.Context) error {
			out, err := s.writeJudgeResult(ctx, score, nil)
			if err == nil {
				stored = out
			}
			return err
		}); werr != nil {
			s.Log().ErrorContext(ctx, "eval_session_score_failed", "run", run.ID, "session", session, "error", werr)
			continue
		}
		if judged != nil {
			s.recordJudgeSpan(ctx, judged, ev.EvalEvaluator, stored, "evaluation")
		}
	}
}

// runSessions answers the sessions of a run: each with its items in order
// and its session results.
func (s *module) runSessions(w http.ResponseWriter, r *http.Request) {
	run, session, _, ok := s.tracedRun(w, r, false)
	if !ok {
		return
	}
	items, err := s.Store().RunItems(r.Context(), run.ID)
	if err == nil {
		s.hideRunItemJudgeFields(r, session, items)
	}
	var results []store.EvalScore
	if err == nil {
		results, err = s.Store().RunSessionResults(r.Context(), run.ID)
	}
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	hide := s.judgeFieldHider(r, session)
	// Items in turn order, as they ran.
	sortSession(items)
	type sessionView struct {
		SessionID string            `json:"session_id"`
		Items     []string          `json:"items"`
		Completed int               `json:"completed"`
		Results   []store.EvalScore `json:"results"`
	}
	order, by := []string{}, map[string]*sessionView{}
	for _, it := range items {
		if it.SessionID == "" {
			continue
		}
		v := by[it.SessionID]
		if v == nil {
			v = &sessionView{SessionID: it.SessionID, Items: []string{}, Results: []store.EvalScore{}}
			by[it.SessionID], order = v, append(order, it.SessionID)
		}
		v.Items = append(v.Items, it.ItemID)
		if it.Status == "completed" {
			v.Completed++
		}
	}
	for _, res := range results {
		sid := strings.TrimPrefix(res.TargetID, "exp:"+run.ID+":")
		if v := by[sid]; v != nil {
			hide(&res)
			v.Results = append(v.Results, res)
		}
	}
	out := make([]sessionView, 0, len(order))
	for _, sid := range order {
		out = append(out, *by[sid])
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"run_id": run.ID, "sessions": out, "session_header": "exp-" + run.ID + "-<session>"})
}

// trialStat is one evaluator's figures over an item's trials.
type trialStat struct {
	Mean     *float64 `json:"mean,omitempty"`
	StdDev   *float64 `json:"stddev,omitempty"`
	Passed   int      `json:"passed"`
	Assessed int      `json:"assessed"`
	// PassAtK: at least one trial passed; PassAllK: every trial passed
	// (pass^k). Set only when the evaluator assesses.
	PassAtK  *bool `json:"pass_at_k,omitempty"`
	PassAllK *bool `json:"pass_all_k,omitempty"`
}

// runTrials answers, per dataset item, its trials' mean and spread per
// evaluator and pass@k / pass^k, and the run's share of items passing at
// least once and every time.
func (s *module) runTrials(w http.ResponseWriter, r *http.Request) {
	run, session, _, ok := s.tracedRun(w, r, false)
	if !ok {
		return
	}
	items, err := s.Store().RunItems(r.Context(), run.ID)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	s.hideRunItemJudgeFields(r, session, items)
	type acc struct {
		values           []float64
		passed, assessed int
	}
	type itemView struct {
		ItemID     string               `json:"item_id"`
		Trials     int                  `json:"trials"`
		Completed  int                  `json:"completed"`
		Evaluators map[string]trialStat `json:"evaluators"`
		acc        map[string]*acc
	}
	order, by := []string{}, map[string]*itemView{}
	for _, it := range items {
		id := datasetItemOf(it.ItemID)
		v := by[id]
		if v == nil {
			v = &itemView{ItemID: id, Evaluators: map[string]trialStat{}, acc: map[string]*acc{}}
			by[id], order = v, append(order, id)
		}
		v.Trials++
		if it.Status == "completed" {
			v.Completed++
		}
		for _, sc := range it.Scores {
			if !sc.Valid || sc.Status != "ok" {
				continue
			}
			a := v.acc[sc.Name]
			if a == nil {
				a = &acc{}
				v.acc[sc.Name] = a
			}
			if sc.Value != nil {
				a.values = append(a.values, *sc.Value)
			}
			if sc.Assessment == "pass" || sc.Assessment == "fail" {
				a.assessed++
				if sc.Assessment == "pass" {
					a.passed++
				}
			}
		}
	}
	type runStat struct {
		Items    int      `json:"items"`
		PassAtK  *float64 `json:"pass_at_k,omitempty"`
		PassAllK *float64 `json:"pass_all_k,omitempty"`
	}
	totals := map[string]*struct{ items, any, all int }{}
	out := make([]itemView, 0, len(order))
	for _, id := range order {
		v := by[id]
		for name, a := range v.acc {
			st := trialStat{Passed: a.passed, Assessed: a.assessed}
			if n := len(a.values); n > 0 {
				mean := 0.0
				for _, x := range a.values {
					mean += x
				}
				mean /= float64(n)
				variance := 0.0
				for _, x := range a.values {
					variance += (x - mean) * (x - mean)
				}
				sd := math.Sqrt(variance / float64(n))
				st.Mean, st.StdDev = &mean, &sd
			}
			if a.assessed > 0 {
				any, all := a.passed > 0, a.passed == v.Trials && a.assessed == v.Trials
				st.PassAtK, st.PassAllK = &any, &all
				t := totals[name]
				if t == nil {
					t = &struct{ items, any, all int }{}
					totals[name] = t
				}
				t.items++
				if any {
					t.any++
				}
				if all {
					t.all++
				}
			}
			v.Evaluators[name] = st
		}
		out = append(out, *v)
	}
	runs := map[string]runStat{}
	for name, t := range totals {
		a, b := float64(t.any)/float64(t.items), float64(t.all)/float64(t.items)
		runs[name] = runStat{Items: t.items, PassAtK: &a, PassAllK: &b}
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"run_id": run.ID, "trials": run.Trials, "items": out, "evaluators": runs})
}

// --- cost split ---

// attachCostSplit sets the task and judge parts of runs' and items' cost;
// a failed read leaves them out.
func (s *module) attachCostSplit(r *http.Request, runs []*store.EvalRun, items map[string][]store.EvalRunItem) {
	ctx := r.Context()
	if !evaltypes.ExperimentTracesOn(s.Config(r)) || len(runs) == 0 {
		return
	}
	// Only the runs of teams whose plan has experiment_traces.
	allowed, ids := map[string]bool{}, []string{}
	for _, run := range runs {
		ok, seen := allowed[run.TeamID]
		if !seen {
			ok = s.sessionExperimentTraces(r, run.TeamID)
			allowed[run.TeamID] = ok
		}
		if ok {
			ids = append(ids, run.ID)
		}
	}
	if len(ids) == 0 {
		return
	}
	byRun, byItem, err := s.Store().EvalLedgerCostSplit(ctx, ids)
	if err != nil {
		s.Log().WarnContext(ctx, "eval_run_cost_split_unavailable", "error", err)
		return
	}
	for _, run := range runs {
		if sp, ok := byRun[run.ID]; ok {
			task, judge := sp.Task, sp.Judge
			run.TaskCost, run.JudgeCost = costOrNil(task), costOrNil(judge)
		}
		list := items[run.ID]
		for i := range list {
			if sp, ok := byItem[run.ID][list[i].ItemID]; ok {
				task, judge := sp.Task, sp.Judge
				list[i].TaskCost, list[i].JudgeCost = costOrNil(task), costOrNil(judge)
			}
		}
	}
}

func costOrNil(c store.LedgerCost) *store.LedgerCost {
	if c.Requests == 0 {
		return nil
	}
	return &c
}

// --- remote endpoints ---

func (s *module) remoteReady(w http.ResponseWriter, r *http.Request, write bool) (consolesession.Session, evaltypes.Scope, bool) {
	c := s.Config(r)
	if !c.Features[remoteExperimentsFlag] || !evaltypes.ExperimentTracesOn(c) {
		s.Problem(w, 404, "feature_disabled", "Remote experiments (remote_experiments) are disabled")
		return consolesession.Session{}, evaltypes.Scope{}, false
	}
	return s.EvalSession(w, r, write)
}

func (s *module) sessionRemote(r *http.Request, team string) bool {
	return s.sessionExperimentTraces(r, team) && s.KeyTeamFeature(r, team, remoteExperimentsFlag)
}

type remoteEndpointInput struct {
	TeamID      string `json:"team_id"`
	Name        string `json:"name"`
	URL         string `json:"url"`
	Mode        string `json:"mode"`
	BatchSize   int    `json:"batch_size"`
	TimeoutMS   int    `json:"timeout_ms"`
	MaxRetries  *int   `json:"max_retries"`
	Concurrency int    `json:"concurrency"`
}

// checkRemoteEndpoint validates an endpoint against the configured bounds
// and the outbound URL rules, and fills its defaults.
func checkRemoteEndpoint(c *config.Config, in remoteEndpointInput) (store.RemoteEndpoint, error) {
	b := c.Evaluation.RemoteExperiments.Effective()
	v := store.RemoteEndpoint{TeamID: in.TeamID, Name: strings.TrimSpace(in.Name), URL: strings.TrimSpace(in.URL), Mode: in.Mode, BatchSize: in.BatchSize, TimeoutMS: in.TimeoutMS, Concurrency: in.Concurrency, MaxRetries: b.MaxRetries}
	if !corekit.ValidName(v.Name, 80) {
		return v, invalid("name is 1-80 characters")
	}
	if v.Mode == "" {
		v.Mode = "sync"
	}
	if v.Mode != "sync" && v.Mode != "callback" {
		return v, invalid("mode is sync or callback")
	}
	if err := validateRemoteURL(b, v.URL); err != nil {
		return v, invalid(err.Error())
	}
	if v.BatchSize == 0 {
		v.BatchSize = 1
	}
	if v.TimeoutMS == 0 {
		v.TimeoutMS = b.TimeoutMS
	}
	if v.Concurrency == 0 {
		v.Concurrency = min(4, b.MaxConcurrency)
	}
	if in.MaxRetries != nil {
		v.MaxRetries = *in.MaxRetries
	}
	switch {
	case v.BatchSize < 1 || v.BatchSize > b.MaxBatchItems:
		return v, invalidf("batch_size is 1-%d", b.MaxBatchItems)
	case v.TimeoutMS < 1000 || v.TimeoutMS > b.MaxTimeoutMS:
		return v, invalidf("timeout_ms is 1000-%d", b.MaxTimeoutMS)
	case v.MaxRetries < 0 || v.MaxRetries > b.MaxRetries:
		return v, invalidf("max_retries is 0-%d", b.MaxRetries)
	case v.Concurrency < 1 || v.Concurrency > b.MaxConcurrency:
		return v, invalidf("concurrency is 1-%d", b.MaxConcurrency)
	}
	return v, nil
}

// validateRemoteURL: an absolute https URL without credentials or
// fragment; plain http only to loopback when allowed.
func validateRemoteURL(b config.EvaluationRemoteConfig, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || len(raw) > 2048 || strings.ContainsAny(raw, " \t\r\n\\") {
		return errors.New("url must be an absolute URL without credentials, query or fragment (the signing secret authenticates the gateway)")
	}
	host := u.Hostname()
	loopback := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if u.Scheme != "https" && !(u.Scheme == "http" && b.AllowLoopbackHTTP && loopback) {
		return errors.New("url must use https")
	}
	return nil
}

// remoteHTTPClient is the outbound URL guard: every DNS answer is checked
// against the network policy (no private address outside
// allowed_private_cidrs, loopback only when allowed) and the validated
// address is dialed directly.
func (s *module) remoteHTTPClient(target string, timeout time.Duration, concurrency int) (*http.Client, error) {
	b := s.Running().Evaluation.RemoteExperiments.Effective()
	if err := validateRemoteURL(b, target); err != nil {
		return nil, err
	}
	u, _ := url.Parse(target)
	check := *u
	check.RawQuery, check.ForceQuery = "", false
	client, err := mcpclient.NewHTTPClient(check.String(), mcpclient.NetworkPolicy{AllowedOrigins: []string{u.Scheme + "://" + u.Host}, AllowedPrivateCIDRs: b.AllowedPrivateCIDRs, AllowLoopbackHTTP: b.AllowLoopbackHTTP})
	if err != nil {
		return nil, err
	}
	client.Timeout = timeout
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if tr, ok := client.Transport.(*http.Transport); ok {
		// The guarded dialer stays; a run's calls may run side by side and
		// wait as long as the endpoint's own deadline.
		tr.MaxConnsPerHost, tr.MaxIdleConnsPerHost, tr.MaxIdleConns = concurrency, concurrency, concurrency
		tr.ResponseHeaderTimeout = timeout
	}
	return client, nil
}

func remoteSecretLabel(id string) string { return "eval-remote-endpoint:" + id }

func (s *module) listRemoteEndpoints(w http.ResponseWriter, r *http.Request) {
	_, scope, ok := s.remoteReady(w, r, false)
	if !ok {
		return
	}
	list, err := s.Store().ListRemoteEndpoints(r.Context(), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	shown := []store.RemoteEndpoint{}
	for _, v := range list {
		if s.sessionRemote(r, v.TeamID) {
			shown = append(shown, v)
		}
	}
	b := s.Config(r).Evaluation.RemoteExperiments.Effective()
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": shown, "bounds": map[string]any{"max_timeout_ms": b.MaxTimeoutMS, "max_retries": b.MaxRetries, "max_concurrency": b.MaxConcurrency, "max_batch_items": b.MaxBatchItems, "callback_wait": b.CallbackWait}})
}

func (s *module) createRemoteEndpoint(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.remoteReady(w, r, true)
	if !ok {
		return
	}
	var in remoteEndpointInput
	if !s.DecodeIdentity(w, r, &in) || !s.ScopeWritableTeam(scope, w, in.TeamID) {
		return
	}
	if !s.sessionRemote(r, in.TeamID) {
		s.Problem(w, 403, "entitlement_forbidden", "The team's plan does not include remote_experiments and experiment_traces")
		return
	}
	v, err := checkRemoteEndpoint(s.Config(r), in)
	if err != nil {
		s.InputProblem(w, r, err, 400, "invalid_request")
		return
	}
	v.ID, v.CreatedBy = evaltypes.EvalID("rep"), corekit.ConsoleActor(session)
	secret := "whsec_" + corekit.RandomHex(24)
	if v.SecretCiphertext, err = s.EncryptProviderSecret(s.Config(r), remoteSecretLabel(v.ID), secret); err != nil {
		s.Fail(w, r, 503, "encryption_unavailable", "The endpoint's secret could not be sealed", err)
		return
	}
	out, err := s.Store().CreateRemoteEndpoint(r.Context(), v, corekit.ConsoleActor(session), s.RequestID(r))
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	corekit.WriteManagedJSON(w, 201, map[string]any{"endpoint": out, "signing_secret": secret})
}

func (s *module) remoteEndpointOf(w http.ResponseWriter, r *http.Request) (store.RemoteEndpoint, consolesession.Session, evaltypes.Scope, bool) {
	session, scope, ok := s.remoteReady(w, r, true)
	if !ok {
		return store.RemoteEndpoint{}, session, scope, false
	}
	v, err := s.Store().GetRemoteEndpoint(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err == nil && (!s.sessionRemote(r, v.TeamID) || !scope.All && !corekit.ContainsString(scope.Teams, v.TeamID)) {
		err = store.ErrIdentityNotFound
	}
	if err != nil {
		s.EvalProblem(w, r, err)
		return v, session, scope, false
	}
	return v, session, scope, true
}

func (s *module) updateRemoteEndpoint(w http.ResponseWriter, r *http.Request) {
	v, session, scope, ok := s.remoteEndpointOf(w, r)
	if !ok {
		return
	}
	var in remoteEndpointInput
	if !s.DecodeIdentity(w, r, &in) {
		return
	}
	in.TeamID = v.TeamID
	next, err := checkRemoteEndpoint(s.Config(r), in)
	if err != nil {
		s.InputProblem(w, r, err, 400, "invalid_request")
		return
	}
	next.ID = v.ID
	out, err := s.Store().UpdateRemoteEndpoint(r.Context(), next, scope.All, scope.Teams, corekit.ConsoleActor(session), s.RequestID(r))
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, out)
}

func (s *module) rotateRemoteEndpointSecret(w http.ResponseWriter, r *http.Request) {
	v, session, scope, ok := s.remoteEndpointOf(w, r)
	if !ok {
		return
	}
	secret := "whsec_" + corekit.RandomHex(24)
	sealed, err := s.EncryptProviderSecret(s.Config(r), remoteSecretLabel(v.ID), secret)
	if err != nil {
		s.Fail(w, r, 503, "encryption_unavailable", "The endpoint's secret could not be sealed", err)
		return
	}
	v.SecretCiphertext = sealed
	out, err := s.Store().UpdateRemoteEndpoint(r.Context(), v, scope.All, scope.Teams, corekit.ConsoleActor(session), s.RequestID(r))
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	corekit.WriteManagedJSON(w, 200, map[string]any{"endpoint": out, "signing_secret": secret})
}

func (s *module) deleteRemoteEndpoint(w http.ResponseWriter, r *http.Request) {
	v, session, scope, ok := s.remoteEndpointOf(w, r)
	if !ok {
		return
	}
	if err := s.Store().DeleteRemoteEndpoint(r.Context(), v.ID, scope.All, scope.Teams, corekit.ConsoleActor(session), s.RequestID(r)); err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	w.WriteHeader(204)
}

// remoteEndpointForRun checks that a run may use an endpoint of the
// dataset's team; it answers the refusal itself.
func (s *module) remoteEndpointForRun(w http.ResponseWriter, r *http.Request, scope evaltypes.Scope, team, id, promptID string) (store.RemoteEndpoint, bool) {
	c := s.Config(r)
	if !c.Features[remoteExperimentsFlag] || !s.sessionRemote(r, team) {
		s.Problem(w, 400, "invalid_request", "remote_endpoint_id needs remote_experiments in the team's plan")
		return store.RemoteEndpoint{}, false
	}
	if promptID != "" {
		s.Problem(w, 400, "invalid_request", "a remote run sends each item's input to its endpoint; it takes no prompt")
		return store.RemoteEndpoint{}, false
	}
	v, err := s.Store().GetRemoteEndpoint(r.Context(), id, scope.All, scope.Teams)
	if err != nil || v.TeamID != team {
		s.Problem(w, 400, "invalid_request", "remote_endpoint_id must be an endpoint of the dataset's team")
		return store.RemoteEndpoint{}, false
	}
	return v, true
}

// --- remote execution ---

type remoteItem struct {
	ItemID    string          `json:"item_id"`
	Input     json.RawMessage `json:"input"`
	Expected  json.RawMessage `json:"expected_output,omitempty"`
	Metadata  json.RawMessage `json:"metadata,omitempty"`
	SessionID string          `json:"session_id,omitempty"`
	Trial     int             `json:"trial,omitempty"`
}

type remoteOutput struct {
	ItemID    string `json:"item_id"`
	Output    string `json:"output"`
	Error     string `json:"error,omitempty"`
	LatencyMS int64  `json:"latency_ms,omitempty"`
}

// remoteSignature is X-Gateway-Signature: t=<unix>,v1=<hex HMAC-SHA256 of
// "<t>.<body>">, the alert webhooks' scheme.
func remoteSignature(secret string, at time.Time, body []byte) string {
	ts := strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "."))
	mac.Write(body)
	return "t=" + ts + ",v1=" + hex.EncodeToString(mac.Sum(nil))
}

// executeRemoteRun posts the pending items to the run's endpoint in
// batches, at most concurrency at a time, retrying a call answered 408,
// 429 or 5xx (or not answered) up to max_retries. A sync endpoint answers
// the outputs; a callback endpoint answers 2xx and posts them back with the
// run's token, and the run waits for them up to callback_wait. Each output
// becomes the item's trace (a root span for the remote call, the judges
// nested in it) and is judged like a model's.
func (s *module) executeRemoteRun(ctx context.Context, run store.EvalRun, evaluators []runEvaluator) error {
	c := s.Running()
	target, err := s.remoteRunTarget(ctx, run)
	if err != nil {
		return err
	}
	ep, secret, client := target.ep, target.secret, target.client
	if ep.Mode == "callback" && run.RunTokenHash == "" {
		return errors.New("a callback run needs its run token")
	}
	defer client.CloseIdleConnections()
	items, err := s.Store().RunItems(ctx, run.ID)
	if err != nil {
		return err
	}
	itemEvaluators, _ := splitSessionEvaluators(evaluators)
	sent := map[string]time.Time{}
	if ep.Mode == "callback" {
		if sent, err = s.Store().RemoteSentAt(ctx, run.ID); err != nil {
			return err
		}
	}
	wait := c.Evaluation.RemoteExperiments.CallbackWaitDuration()
	pending, received := []store.EvalRunItem{}, []store.EvalRunItem{}
	byID := map[string]store.EvalRunItem{}
	for _, it := range items {
		if it.Status != "pending" {
			continue
		}
		byID[it.ItemID] = it
		switch at, wasSent := sent[it.ItemID]; {
		case it.RemoteReceived:
			received = append(received, it)
		case wasSent && time.Since(at) < wait:
			// Sent before a restart, its output may still come back.
		default:
			pending = append(pending, it)
		}
	}
	// Outputs posted back before a restart are judged first.
	for _, it := range received {
		s.finishRemoteItem(ctx, run, ep, itemEvaluators, it, remoteOutput{ItemID: it.ItemID, Output: it.Output, Error: it.Error, LatencyMS: it.LatencyMS})
	}
	batches := [][]store.EvalRunItem{}
	for i := 0; i < len(pending); i += ep.BatchSize {
		batches = append(batches, pending[i:min(i+ep.BatchSize, len(pending))])
	}
	work := make(chan []store.EvalRunItem)
	var wg sync.WaitGroup
	for n := 0; n < ep.Concurrency; n++ {
		wg.Add(1)
		go func() {
			defer corekit.RecoverWorker(s.Log(), "executeRemoteRun")
			defer wg.Done()
			for batch := range work {
				if ep.Mode == "callback" {
					ids := make([]string, len(batch))
					for i, it := range batch {
						ids[i] = it.ItemID
					}
					if err := s.Store().MarkRemoteSent(context.WithoutCancel(ctx), run.ID, ids); err != nil {
						s.Log().WarnContext(ctx, "eval_remote_sent_not_recorded", "run", run.ID, "error", err)
					}
				}
				outputs, sendErr := s.sendRemoteBatch(ctx, client, run, ep, secret, batch)
				if ep.Mode == "callback" && sendErr == nil {
					continue
				}
				got := map[string]remoteOutput{}
				for _, o := range outputs {
					got[o.ItemID] = o
				}
				for _, it := range batch {
					o, ok := got[it.ItemID]
					if !ok {
						o = remoteOutput{ItemID: it.ItemID, Error: "the endpoint answered no output for this item"}
						if sendErr != nil {
							o.Error = sendErr.Error()
						}
					}
					s.finishRemoteItem(ctx, run, ep, itemEvaluators, it, o)
				}
			}
		}()
	}
	for _, b := range batches {
		if s.Stopping() || ctx.Err() != nil {
			break
		}
		select {
		case work <- b:
		case <-ctx.Done():
		}
	}
	close(work)
	wg.Wait()
	if ctx.Err() != nil {
		return nil
	}
	if s.Stopping() {
		return evaltypes.ErrWorkInterrupted
	}
	if ep.Mode == "callback" {
		deadline := time.Now().Add(wait)
		finished := map[string]bool{}
		for {
			items, err := s.Store().RunItems(ctx, run.ID)
			if err != nil {
				return err
			}
			open := 0
			for _, it := range items {
				if it.Status != "pending" {
					continue
				}
				// Each item is finished once by this loop, even when its
				// write is retried: its judges are paid once.
				if finished[it.ItemID] {
					continue
				}
				if it.RemoteReceived {
					finished[it.ItemID] = true
					s.finishRemoteItem(ctx, run, ep, itemEvaluators, it, remoteOutput{ItemID: it.ItemID, Output: it.Output, Error: it.Error, LatencyMS: it.LatencyMS})
					continue
				}
				open++
				if !time.Now().Before(deadline) {
					finished[it.ItemID] = true
					s.finishRemoteItem(ctx, run, ep, itemEvaluators, it, remoteOutput{ItemID: it.ItemID, Error: "no output was posted back within callback_wait"})
				}
			}
			if open == 0 || !time.Now().Before(deadline) {
				break
			}
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(time.Second):
			}
		}
	}
	changed, err := s.Store().SetRunStatusChanged(context.WithoutCancel(ctx), run.ID, "completed", "")
	if err != nil {
		return err
	}
	if changed {
		s.experimentFinished(ctx, run.ID)
	}
	return nil
}

// remoteRunTarget is the endpoint a run executes: as it started (URL, mode,
// bounds), with the endpoint's current secret; a removed endpoint, or one of
// another team, stops the run.
func (s *module) remoteRunTarget(ctx context.Context, run store.EvalRun) (*simulationRemote, error) {
	c := s.Running()
	if !c.Features[remoteExperimentsFlag] || !s.teamExperimentTraces(ctx, run.TeamID) || !s.teamFeatureOn(ctx, c, remoteExperimentsFlag, run.TeamID) {
		return nil, errors.New("remote experiments are disabled for the run's team")
	}
	var ep store.RemoteEndpoint
	if json.Unmarshal(run.RemoteSnapshot, &ep) != nil || ep.ID != run.RemoteEndpointID {
		return nil, errors.New("the run's remote endpoint snapshot is unreadable")
	}
	live, err := s.Store().GetRemoteEndpoint(ctx, run.RemoteEndpointID, true, nil)
	if err != nil || live.TeamID != run.TeamID {
		return nil, errors.New("the run's remote endpoint was removed")
	}
	secret, err := s.DecryptProviderSecret(c, remoteSecretLabel(live.ID), live.SecretCiphertext)
	if err != nil {
		return nil, errors.New("the remote endpoint's secret is unreadable")
	}
	client, err := s.remoteHTTPClient(ep.URL, time.Duration(ep.TimeoutMS)*time.Millisecond, ep.Concurrency)
	if err != nil {
		return nil, errors.New("the remote endpoint's URL is refused by the outbound guard")
	}
	return &simulationRemote{ep: ep, secret: secret, client: client}, nil
}

// sendRemoteBatch posts one batch, signed, with retries; a sync endpoint's
// answer is {outputs: [{item_id, output, error, latency_ms}]}.
func (s *module) sendRemoteBatch(ctx context.Context, client *http.Client, run store.EvalRun, ep store.RemoteEndpoint, secret string, batch []store.EvalRunItem) ([]remoteOutput, error) {
	items := make([]remoteItem, 0, len(batch))
	for _, it := range batch {
		items = append(items, remoteItem{ItemID: it.ItemID, Input: it.Input, Expected: it.Expected, Metadata: it.Metadata, SessionID: it.SessionID, Trial: it.Trial})
	}
	payload := map[string]any{"run_id": run.ID, "run_name": run.Name, "dataset_id": run.DatasetID, "mode": ep.Mode, "items": items}
	if ep.Mode == "callback" {
		payload["callback_path"] = "/v1/eval-remote/runs/" + run.ID + "/items"
	}
	body, _ := json.Marshal(payload)
	ids := make([]string, len(batch))
	for i, it := range batch {
		ids[i] = it.ItemID
	}
	sort.Strings(ids)
	idem := sha256.Sum256([]byte(run.ID + "\x00" + strings.Join(ids, "\x00")))
	var last error
	for attempt := 0; attempt <= ep.MaxRetries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(500<<min(attempt-1, 5)) * time.Millisecond):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.URL, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "m7gtw-remote-experiments/1")
		req.Header.Set("Idempotency-Key", hex.EncodeToString(idem[:16]))
		req.Header.Set("X-Gateway-Run-Id", run.ID)
		req.Header.Set("X-Gateway-Signature", remoteSignature(secret, time.Now(), body))
		corekit.PropagateTrace(ctx, req)
		started := time.Now()
		resp, err := client.Do(req)
		if err != nil {
			if errors.Is(err, mcpclient.ErrTrust) {
				return nil, errors.New("the endpoint's address is refused by the outbound guard")
			}
			last = errors.New("the endpoint did not answer")
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if resp.StatusCode == 408 || resp.StatusCode == 429 || resp.StatusCode >= 500 {
			last = fmt.Errorf("the endpoint answered %d", resp.StatusCode)
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("the endpoint answered %d", resp.StatusCode)
		}
		if ep.Mode == "callback" {
			return nil, nil
		}
		var answer struct {
			Outputs []remoteOutput `json:"outputs"`
		}
		if json.Unmarshal(raw, &answer) != nil {
			return nil, errors.New("the endpoint's answer is not {outputs: [...]}")
		}
		elapsed := time.Since(started).Milliseconds()
		for i := range answer.Outputs {
			if answer.Outputs[i].LatencyMS <= 0 {
				answer.Outputs[i].LatencyMS = elapsed
			}
		}
		return answer.Outputs, nil
	}
	return nil, last
}

// finishRemoteItem makes a remote output the item's trace and judges it.
func (s *module) finishRemoteItem(ctx context.Context, run store.EvalRun, ep store.RemoteEndpoint, evaluators []runEvaluator, item store.EvalRunItem, o remoteOutput) {
	result := store.EvalRunItem{RunID: run.ID, ItemID: item.ItemID, Status: "failed", LatencyMS: o.LatencyMS, RequestID: "eval." + run.ID + "." + item.ItemID}
	if utf8.RuneCountInString(o.Output) > 200000 {
		o.Output, o.Error = "", "the output exceeds 200000 characters"
	}
	if o.Error == "" && strings.TrimSpace(o.Output) == "" {
		o.Error = "the endpoint answered an empty output"
	}
	result.Output, result.Error = o.Output, corekit.BoundText(o.Error, 500)
	if o.Error == "" {
		result.Status = "completed"
	}
	root := telemetry.NewRoot("")
	ended := time.Now()
	started := ended.Add(-time.Duration(max(o.LatencyMS, 0)) * time.Millisecond)
	if run.Traced {
		result.TraceID, result.SpanID = root.TraceID, root.SpanID
		s.recordRemoteSpan(ctx, run, ep, item, root, started, ended, result.Status == "completed", result.Error)
	}
	if result.Status == "completed" {
		item.Output, item.TraceID, item.SpanID, item.RequestID = result.Output, result.TraceID, result.SpanID, result.RequestID
		for _, ev := range evaluators {
			s.judgeRunItem(ctx, run, ev, item, "")
		}
	}
	if err := s.PersistResult(ctx, func(ctx context.Context) error { return s.Store().FinishRunItem(ctx, result) }); err != nil {
		s.Log().ErrorContext(ctx, "eval_remote_item_not_stored", "run", run.ID, "item", item.ItemID, "error", err)
	}
}

// recordRemoteSpan stores the root span of a remote item's trace: an app
// span (origin experiment) carrying the join key to the run item.
func (s *module) recordRemoteSpan(ctx context.Context, run store.EvalRun, ep store.RemoteEndpoint, item store.EvalRunItem, root telemetry.SpanContext, started, ended time.Time, ok bool, errText string) {
	c := s.Running()
	attrs := map[string]any{"experiment_run_id": run.ID, "experiment_dataset_id": run.DatasetID, "experiment_item_id": datasetItemOf(item.ItemID), "experiment_dataset_version": run.DatasetAsOf.UTC().Format(time.RFC3339Nano), "experiment_remote_endpoint": ep.ID}
	if item.ItemVersion != nil {
		attrs["experiment_item_version"] = item.ItemVersion.UTC().Format(time.RFC3339Nano)
	}
	if item.SessionID != "" {
		attrs["experiment_session"] = item.SessionID
	}
	organization, _, _ := s.Store().RunOrganization(ctx, run.TeamID, run.ID)
	if c.Features["span_store"] && s.SpanWriterOn() {
		row := store.SpanRow{TeamID: run.TeamID, OrganizationID: corekit.BoundText(organization, 256), TraceID: root.TraceID, SpanID: root.SpanID, TraceSource: "gateway", RequestID: corekit.BoundText("eval."+run.ID+"."+item.ItemID, 256),
			Kind: store.SpanKindApp, Subkind: "remote_experiment", Name: corekit.BoundText("remote "+ep.Name, 200), Origin: "experiment", StartedAt: started.UTC(), DurationUS: max(ended.Sub(started).Microseconds(), 0),
			Status: corekit.SpanStatus(!ok), CostState: "none", KeyID: "eval:" + run.ID, Principal: "eval:" + run.ID, Attributes: corekit.BoundAttributes(attrs, c.Spans.Effective().MaxAttributeBytes), WrittenAt: time.Now().UTC(), CostResolved: true}
		if !ok {
			row.ErrorCode = "remote_failed"
		}
		s.OfferSpanRow(row)
	}
	if s.Tracer() != nil {
		status := 200
		if !ok {
			status = 502
		}
		s.Tracer().Record(telemetry.Span{Context: root, Name: "remote " + ep.Name, Kind: 3, Started: started, Ended: ended, StatusCode: status, Attributes: attrs})
	}
	_ = errText
}

// remoteRunCallback: POST /v1/eval-remote/runs/{run}/items, the outputs a
// callback endpoint posts back with the run's token (Authorization:
// Bearer rrt_…). Each item is accepted once; the run's worker judges it.
func (s *module) remoteRunCallback(w http.ResponseWriter, r *http.Request) {
	c := s.Config(r)
	if !c.Features[remoteExperimentsFlag] || !evaltypes.ExperimentTracesOn(c) {
		s.Problem(w, 404, "feature_disabled", "Remote experiments (remote_experiments) are disabled")
		return
	}
	if s.Store() == nil {
		s.Fail(w, r, 503, "storage_unavailable", "Evals storage unavailable", evaltypes.ErrNoStorage)
		return
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !strings.HasPrefix(token, "rrt_") || len(token) > 100 {
		s.Problem(w, 401, "unauthorized", "A run token (Bearer rrt_…) is required")
		return
	}
	run, err := s.Store().RemoteRunByToken(r.Context(), r.PathValue("run"), runTokenHash(token))
	if errors.Is(err, store.ErrIdentityNotFound) {
		s.Problem(w, 401, "unauthorized", "Unknown run token, or the run is no longer open")
		return
	}
	if err != nil {
		s.Fail(w, r, 503, "storage_unavailable", "Run unavailable", err)
		return
	}
	if !s.teamFeatureOn(r.Context(), c, remoteExperimentsFlag, run.TeamID) || !s.teamExperimentTraces(r.Context(), run.TeamID) {
		s.Problem(w, 404, "feature_disabled", "The team's plan does not include remote_experiments")
		return
	}
	var in struct {
		Items []remoteOutput `json:"items"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.Items) == 0 || len(in.Items) > 100 {
		s.Problem(w, 400, "invalid_request", "items takes 1 to 100 {item_id, output, error, latency_ms}")
		return
	}
	accepted, rejected := 0, []string{}
	for _, o := range in.Items {
		if utf8.RuneCountInString(o.Output) > 200000 {
			o.Output, o.Error = "", "the output exceeds 200000 characters"
		}
		done, err := s.Store().RecordRemoteOutput(r.Context(), run.ID, o.ItemID, o.Output, corekit.BoundText(o.Error, 500), max(o.LatencyMS, 0))
		if err != nil {
			s.Fail(w, r, 503, "storage_unavailable", "Output not recorded", err)
			return
		}
		if done {
			accepted++
		} else {
			rejected = append(rejected, corekit.BoundText(o.ItemID, 70))
		}
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"accepted": accepted, "rejected": rejected})
}

// --- comparison summaries ---

func (s *module) summaryReady(w http.ResponseWriter, r *http.Request, write bool) (consolesession.Session, evaltypes.Scope, bool) {
	c := s.Config(r)
	if !c.Features[experimentSummariesFlag] || !evaltypes.ExperimentTracesOn(c) {
		s.Problem(w, 404, "feature_disabled", "Comparison summaries (experiment_summaries) are disabled")
		return consolesession.Session{}, evaltypes.Scope{}, false
	}
	return s.EvalSession(w, r, write)
}

func (s *module) summarySettings(w http.ResponseWriter, r *http.Request) {
	_, scope, ok := s.summaryReady(w, r, false)
	if !ok {
		return
	}
	list, err := s.Store().SummarySettings(r.Context(), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"items": list})
}

func (s *module) setSummaryModel(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.summaryReady(w, r, true)
	if !ok {
		return
	}
	team := r.PathValue("team")
	if !s.ScopeWritable(scope, w, team) {
		return
	}
	if !s.KeyTeamFeature(r, team, experimentSummariesFlag) {
		s.Problem(w, 403, "entitlement_forbidden", "The team's plan does not include experiment_summaries")
		return
	}
	model := ""
	if r.Method == http.MethodPut {
		var in struct {
			Model string `json:"model"`
		}
		if !s.DecodeIdentity(w, r, &in) {
			return
		}
		m, _ := s.Config(r).ResolveModel(strings.TrimSpace(in.Model))
		if m == nil || m.Disabled || !m.Supports("chat") || m.AutoRoute != nil {
			s.Problem(w, 400, "invalid_model", "Choose an enabled chat alias")
			return
		}
		model = m.ID
	}
	err := s.Store().SetSummaryModel(r.Context(), team, model, corekit.ConsoleActor(session), s.RequestID(r))
	if errors.Is(err, store.ErrIdentityNotFound) {
		s.Problem(w, 404, "not_found", "No such team, or no alias to remove")
		return
	}
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	if model == "" {
		w.WriteHeader(204)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"team": team, "model": model})
}

const summaryInstructions = `You summarize a comparison of evaluation runs of one dataset for an engineer.
You receive JSON: the runs (name, model, prompt revision, item counts, failures, latency, cost) and, per evaluator, each run's mean or pass rate and its change against the baseline, with the counts of items that improved or regressed.
Write 3 to 6 short sentences: which run is better and on what, where it regressed, and what costs or latency changed. Use only the numbers given; do not invent causes.`

const summaryMaxTokens = 400

// compareSummary: POST /api/admin/evals/compare-summary {runs, baseline,
// dry_run}. The summary reads the runs' figures only (the comparison's
// aggregates), never an item's input, output or captured content, and is
// not stored. dry_run answers the alias and the estimate.
func (s *module) compareSummary(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.summaryReady(w, r, true)
	if !ok {
		return
	}
	var in struct {
		Runs     []string `json:"runs"`
		Baseline string   `json:"baseline"`
		DryRun   bool     `json:"dry_run"`
	}
	if !s.DecodeIdentity(w, r, &in) {
		return
	}
	if len(in.Runs) < 2 || len(in.Runs) > 5 {
		s.Problem(w, 400, "invalid_request", "runs takes 2 to 5 runs of one dataset")
		return
	}
	if in.Baseline == "" {
		in.Baseline = in.Runs[0]
	}
	runs := make([]store.EvalRun, 0, len(in.Runs))
	figures := []map[string]any{}
	var baseItems []store.EvalRunItem
	for _, id := range in.Runs {
		run, err := s.Store().GetRun(r.Context(), id, scope.All, scope.Teams)
		if err != nil {
			s.EvalProblem(w, r, err)
			return
		}
		if len(runs) > 0 && (run.DatasetID != runs[0].DatasetID || run.TeamID != runs[0].TeamID) {
			s.Problem(w, 400, "invalid_request", "the runs must be of one dataset and one team")
			return
		}
		runs = append(runs, run)
		if id == in.Baseline {
			baseItems, _ = s.Store().RunItems(r.Context(), id)
		}
	}
	team := runs[0].TeamID
	if !s.KeyTeamFeature(r, team, experimentSummariesFlag) || !scope.All && !corekit.ContainsString(scope.Teams, team) {
		s.Problem(w, 404, "feature_disabled", "The team's plan does not include experiment_summaries")
		return
	}
	model, err := s.Store().SummaryModel(r.Context(), team)
	if errors.Is(err, store.ErrIdentityNotFound) {
		s.Problem(w, 409, "summary_not_configured", "Choose the team's summary alias first; there is no default")
		return
	}
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	before := scoresByItem(baseItems)
	for _, run := range runs {
		items, err := s.Store().RunItems(r.Context(), run.ID)
		if err != nil {
			s.EvalProblem(w, r, err)
			return
		}
		agg := aggregateRun(run, items)
		scores := map[string]any{}
		names := make([]string, 0, len(agg.Scores))
		for n := range agg.Scores {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			a := agg.Scores[n]
			v := map[string]any{"results": a.Count}
			if a.Avg != nil {
				v["mean"] = math.Round(*a.Avg*1000) / 1000
			}
			if a.Assessed > 0 {
				v["pass_rate"] = math.Round(float64(a.Passed)/float64(a.Assessed)*1000) / 1000
			}
			// Labels only of a categorical or boolean score: a text
			// score's value may be content.
			if len(a.Distribution) > 0 && (a.DataType == "categorical" || a.DataType == "boolean") {
				v["labels"] = a.Distribution
			}
			if run.ID != in.Baseline {
				t := &scoreTally{}
				for item, sc := range scoresByItem(items) {
					if old, ok := before[item][n]; ok {
						if cur, ok := sc[n]; ok {
							d, changed := scoreDelta(cur, old)
							t.add(d, changed)
						}
					}
				}
				v["vs_baseline"] = t
			}
			scores[n] = v
		}
		f := map[string]any{"name": run.Name, "model": run.Model, "baseline": run.ID == in.Baseline, "items": run.Total, "completed": agg.Completed, "failed": run.Failed, "scores": scores}
		if run.PromptID != "" {
			f["prompt"] = run.PromptID + " r" + strconv.Itoa(run.PromptRevision)
		}
		if run.AverageLatency != nil {
			f["average_latency_ms"] = math.Round(*run.AverageLatency)
		}
		figures = append(figures, f)
	}
	user, _ := json.Marshal(map[string]any{"runs": figures})
	inTokens := (len(summaryInstructions)+len(user))/4 + 16
	estimate := map[string]any{"input_tokens": inTokens, "max_output_tokens": summaryMaxTokens}
	if pin, pout, ok := s.ManualPrice(s.Config(r), model); ok && s.EvalCostVisibleTo(r, session) {
		estimate["max_usd"] = strconv.FormatFloat((float64(inTokens)*pin+float64(summaryMaxTokens)*pout)/1e6, 'f', 8, 64)
	}
	if in.DryRun {
		corekit.WriteManagedJSON(w, 200, map[string]any{"model": model, "estimate": estimate})
		return
	}
	caller := &config.Key{ID: "console-experiment-summary", Principal: "console-experiment-summary:" + corekit.ConsoleActor(session), Kind: "service_account", Team: team, AllowedModels: []string{model}, Scopes: []string{"route:chat"}}
	callID := "expsum" + corekit.RandomHex(14)
	// timeout-policy:outbound the summary waits for the team's model to answer through the gateway
	cctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	rec := s.summaryChat(cctx, caller, s.RequestID(r), callID, model, string(user))
	if rec.Code != http.StatusOK {
		// gateway:problem-policy the team's own call was refused or failed; its status is relayed, never its body
		s.Problem(w, 502, "summary_failed", "The summary call through "+model+" failed ("+http.StatusText(rec.Code)+")")
		return
	}
	text, inUsed, outUsed := evaltypes.ChatContent(rec.Body.Bytes())
	w.Header().Set("Cache-Control", "no-store")
	corekit.WriteManagedJSON(w, 200, map[string]any{"model": model, "request_id": callID, "summary": strings.TrimSpace(text), "input_tokens": inUsed, "output_tokens": outUsed, "estimate": estimate})
}

// summaryChat is the summary helper's one model call, made as the team's
// caller for the console request parent.
func (s *module) summaryChat(ctx context.Context, caller *config.Key, parent, requestID, model, user string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]any{"model": model, "max_tokens": summaryMaxTokens, "messages": []map[string]string{{"role": "system", "content": summaryInstructions}, {"role": "user", "content": user}}})
	return s.InternalCallRecorder(s.HelperContext(ctx, helperExperimentSummary, parent), "POST", "/v1/chat/completions", body, caller, requestID, "X-Gateway-Cache", "bypass")
}
