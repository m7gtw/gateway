package evals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/consolesession"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// Evaluators: the definition, its versions and the admin API
// (flag evaluators).

func (s *module) evaluatorRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/admin/evals/evaluators/preview", s.previewEvaluatorDraft)
	mux.HandleFunc("POST /api/admin/evals/evaluators/fold-rules", s.foldRulesNow)
	mux.HandleFunc("GET /api/admin/evals/evaluators/{id}", s.getEvaluator)
	mux.HandleFunc("GET /api/admin/evals/evaluators/{id}/versions", s.listEvaluatorVersions)
	mux.HandleFunc("GET /api/admin/evals/evaluators/{id}/versions/{version}", s.getEvaluatorVersion)
	mux.HandleFunc("GET /api/admin/evals/evaluators/{id}/compare", s.compareEvaluatorVersions)
	mux.HandleFunc("POST /api/admin/evals/evaluators/{id}/publish", s.publishEvaluator)
	mux.HandleFunc("POST /api/admin/evals/evaluators/{id}/restore/{version}", s.restoreEvaluatorVersion)
	mux.HandleFunc("POST /api/admin/evals/evaluators/{id}/status", s.setEvaluatorStatus)
	mux.HandleFunc("GET /api/admin/evals/evaluators/{id}/preview", s.previewEvaluator)
	mux.HandleFunc("POST /api/admin/evals/evaluators/{id}/test", s.testEvaluatorOnTraffic)
	mux.HandleFunc("GET /api/admin/evals/evaluators/{id}/results", s.evaluatorResults)
	mux.HandleFunc("GET /api/admin/evals/evaluators/{id}/health", s.evaluatorHealthDetail)
	mux.HandleFunc("GET /api/admin/evals/evaluators/{id}/jobs", s.listEvaluatorJobs)
	mux.HandleFunc("POST /api/admin/evals/evaluators/{id}/backfill", s.backfillEvaluator)
	// On-demand runs and the code runtime.
	mux.HandleFunc("POST /api/admin/evals/evaluators/{id}/run", s.runEvaluator)
	mux.HandleFunc("GET /api/admin/evals/evaluators/{id}/runs", s.listEvaluatorRuns)
	mux.HandleFunc("GET /api/admin/evals/evaluators/{id}/runs/{run}", s.getEvaluatorRun)
	mux.HandleFunc("POST /api/admin/evals/evaluators/{id}/runs/{run}/cancel", s.cancelEvaluatorRun)
	mux.HandleFunc("GET /api/admin/evals/code-builtins", s.codeBuiltins)
}

// evaluatorsReady admits a request to the evaluator surface: the flag, then the
// session and its scope as every evals route.
func (s *module) evaluatorsReady(w http.ResponseWriter, r *http.Request, write bool) (consolesession.Session, evaltypes.Scope, bool) {
	if !evaltypes.EvaluatorsOn(s.Config(r)) {
		s.Problem(w, 404, "feature_disabled", "Evaluators are disabled (evaluators)")
		return consolesession.Session{}, evaltypes.Scope{}, false
	}
	return s.EvalSession(w, r, write)
}

// scopedEvaluator reads the evaluator of the path in the session's scope,
// for a team whose plan includes evaluators.
func (s *module) scopedEvaluator(w http.ResponseWriter, r *http.Request, write bool) (consolesession.Session, evaltypes.Scope, store.EvalEvaluator, bool) {
	session, scope, ok := s.evaluatorsReady(w, r, write)
	if !ok {
		return session, scope, store.EvalEvaluator{}, false
	}
	ev, err := s.Store().GetEvaluator(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return session, scope, ev, false
	}
	if !s.sessionEvaluators(r, ev.TeamID) {
		s.Problem(w, 404, "feature_disabled", "The team's plan does not include evaluators")
		return session, scope, ev, false
	}
	return session, scope, ev, true
}

// --- the definition ---

// promptReadsTarget reports whether a trace or session evaluator reads its
// target by path: the spans of the trace or the turns of the session.
func promptReadsTarget(e store.EvalEvaluator, text string) bool {
	if e.Scope != store.EvaluatorScopeTrace && e.Scope != store.EvaluatorScopeSession {
		return false
	}
	for _, expr := range pathVariables(text) {
		if strings.HasPrefix(expr, "spans[") || pathReadsContent(expr) {
			return true
		}
	}
	return false
}

// checkEvaluatorDefinition validates a definition, live configuration included, and
// fills their defaults and the computed type.
func (s *module) checkEvaluatorDefinition(c *config.Config, e *store.EvalEvaluator) (evaltypes.EvaluatorOutput, error) {
	if e.Scope == "" {
		e.Scope = store.EvaluatorScopeSpan
	}
	if e.SampleRate == 0 {
		e.SampleRate = 1
	}
	if e.RunsOn == "" {
		e.RunsOn = "live"
	}
	if e.Tracing == nil {
		on := true
		e.Tracing = &on
	}
	e.Description = strings.TrimSpace(e.Description)
	e.Filter = strings.TrimSpace(e.Filter)
	var out evaltypes.EvaluatorOutput
	switch {
	case e.Scope != store.EvaluatorScopeSpan && e.Scope != store.EvaluatorScopeTrace && e.Scope != store.EvaluatorScopeSession:
		return out, errors.New("scope must be span, trace or session")
	case !(e.SampleRate > 0 && e.SampleRate <= 1):
		return out, errors.New("sample_rate must be greater than 0 and at most 1")
	case e.RunsOn != "live" && e.RunsOn != "experiments" && e.RunsOn != "both":
		return out, errors.New("runs_on must be live, experiments or both")
	case utf8.RuneCountInString(e.Description) > 500 || strings.ContainsAny(e.Description, "\x00"):
		return out, errors.New("description is up to 500 characters")
	case e.Temperature != nil && (*e.Temperature < 0 || *e.Temperature > 2):
		return out, errors.New("temperature must be 0 to 2")
	case e.MaxTokens != nil && (*e.MaxTokens < 16 || *e.MaxTokens > 8192):
		return out, errors.New("max_tokens must be 16 to 8192")
	case e.TraceIdleSeconds != nil && (e.Scope != store.EvaluatorScopeTrace || *e.TraceIdleSeconds < 5 || *e.TraceIdleSeconds > 86400):
		return out, errors.New("trace_idle_seconds is 5 to 86400, for a trace evaluator")
	case e.SessionIdleSeconds != nil && (e.Scope != store.EvaluatorScopeSession || *e.SessionIdleSeconds < 5 || *e.SessionIdleSeconds > 86400):
		return out, errors.New("session_idle_seconds is 5 to 86400, for a session evaluator")
	}
	if e.MaxDailyCostUSD != nil {
		amount, ok := new(big.Rat).SetString(strings.TrimSpace(*e.MaxDailyCostUSD))
		if !ok || amount.Sign() <= 0 || amount.Cmp(big.NewRat(1000000, 1)) > 0 || !decimalAmount.MatchString(strings.TrimSpace(*e.MaxDailyCostUSD)) {
			return out, errors.New("max_daily_cost_usd is a decimal amount greater than 0 and at most 1000000, with up to 6 decimal places")
		}
		clean := strings.TrimSpace(*e.MaxDailyCostUSD)
		e.MaxDailyCostUSD = &clean
	}
	filter, err := parseEvaluatorFilter(e.Scope, e.Filter)
	if err != nil {
		return out, fmt.Errorf("filter: %w", err)
	}
	// A topic term needs Topics: its units are known only once
	// they are assigned, and the run is queued then.
	if filter != nil && filter.Has(querylang.KindTopic) && !s.TopicsOn(c) {
		return out, errors.New("filter: topic terms need the topics feature, which is off")
	}
	out, err = validateEvaluator(c, *e)
	if err != nil {
		return out, err
	}
	rule := len(e.Rule) > 0 && string(e.Rule) != "null"
	if !rule {
		// Paths over the target are the evaluator notation: a definition of before
		// that happens to hold {{a.b}} as text keeps it as text.
		messages, _ := decodeJudgeMessages(e.Messages)
		for _, expr := range pathVariables(judgeText(e.Prompt, messages)) {
			if err := validatePathVariable(e.Scope, expr); err != nil {
				return out, err
			}
		}
	}
	switch {
	case isJSEvaluator(*e):
		e.Type = store.EvaluatorTypeCode
		if e.Temperature != nil || e.MaxTokens != nil || e.MaxDailyCostUSD != nil {
			return out, errors.New("a code evaluator calls no model: it takes no temperature, max_tokens or cost ceiling")
		}
		if err := s.checkCodeSource(e.Code); err != nil {
			return out, err
		}
	case rule:
		e.Type = store.EvaluatorTypeRule
		if e.Scope != store.EvaluatorScopeSpan {
			return out, errors.New("a rule evaluator judges one answer: its scope is span")
		}
		if e.Temperature != nil || e.MaxTokens != nil || e.MaxDailyCostUSD != nil {
			return out, errors.New("a rule evaluator calls no model: it takes no temperature, max_tokens or cost ceiling")
		}
	case s.decisionJudge(e.JudgeModel):
		e.Type = store.EvaluatorTypeDecision
		if e.Temperature != nil || e.MaxTokens != nil {
			return out, errors.New("a decision model takes no temperature or max_tokens")
		}
	default:
		e.Type = store.EvaluatorTypeLLM
	}
	return out, nil
}

// evaluatorSpecText writes a definition as the readable spec a version
// keeps: one fact per line, then the prompts. Two versions are compared by
// the difference of these texts.
func (s *module) evaluatorSpecText(c *config.Config, e store.EvalEvaluator) string {
	var b strings.Builder
	line := func(k, v string) { b.WriteString(k + ": " + v + "\n") }
	typ := e.Type
	if typ == "" {
		typ = s.evaluatorType(e)
		if typ == "code" && !isJSEvaluator(e) {
			typ = store.EvaluatorTypeRule
		}
	}
	noModel := typ == store.EvaluatorTypeRule || typ == store.EvaluatorTypeCode
	line("Name", e.Name)
	if e.Description != "" {
		line("Description", e.Description)
	}
	line("Type", typ)
	if !noModel {
		line("Judge route", e.JudgeModel+" (gateway alias)")
	}
	if typ == store.EvaluatorTypeLLM {
		temperature, maxTokens := 0.0, defaultJudgeMaxTokens
		if e.Temperature != nil {
			temperature = *e.Temperature
		}
		if e.MaxTokens != nil {
			maxTokens = *e.MaxTokens
		}
		line("Temperature", strconv.FormatFloat(temperature, 'f', -1, 64))
		line("Max tokens", strconv.Itoa(maxTokens))
	}
	scope := e.Scope
	if scope == "" {
		scope = store.EvaluatorScopeSpan
	}
	line("Scope", scope)
	runsOn := e.RunsOn
	if runsOn == "" {
		runsOn = "live"
	}
	line("Runs on", runsOn)
	rate := e.SampleRate
	if rate == 0 {
		rate = 1
	}
	line("Sampling", strconv.FormatFloat(rate*100, 'f', -1, 64)+"%")
	filter := e.Filter
	if filter == "" {
		filter = "(everything)"
	}
	line("Filter", filter)
	if e.TraceIdleSeconds != nil {
		line("Trace idle", strconv.Itoa(*e.TraceIdleSeconds)+"s")
	}
	if e.SessionIdleSeconds != nil {
		line("Session idle", strconv.Itoa(*e.SessionIdleSeconds)+"s")
	}
	line("Tracing", map[bool]string{true: "enabled", false: "disabled"}[e.TracingOn()])
	var out evaltypes.EvaluatorOutput
	_ = json.Unmarshal(e.Output, &out)
	switch out.DataType {
	case "categorical":
		line("Output", "categorical ["+strings.Join(out.Categories, ", ")+"]")
	case "numeric":
		lo, hi := "", ""
		if out.Min != nil {
			lo = strconv.FormatFloat(*out.Min, 'f', -1, 64)
		}
		if out.Max != nil {
			hi = strconv.FormatFloat(*out.Max, 'f', -1, 64)
		}
		line("Output", "score "+lo+" to "+hi)
	default:
		line("Output", out.DataType)
	}
	line("Pass criteria", passText(out))
	if out.Question != "" {
		line("Question", out.Question)
	}
	if len(out.Options) > 0 {
		for _, c := range out.Categories {
			if d := out.Options[c]; d != "" {
				line("Option "+c, d)
			}
		}
	}
	if !noModel {
		line("Model reasoning", map[bool]string{true: "read by the judge", false: "not read"}[e.IncludeReasoning])
		line("Images", map[bool]string{true: "sent to the judge", false: "not sent"}[e.Multimodal])
		ceiling := "none"
		if e.MaxDailyCostUSD != nil {
			ceiling = "US$" + *e.MaxDailyCostUSD
		}
		line("Daily cost ceiling", ceiling)
	}
	if vars, _ := decodeJudgeVariables(e.Variables); len(vars) > 0 {
		names := make([]string, 0, len(vars))
		for name := range vars {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			v := vars[name]
			from := v.From
			if v.Path != "" {
				from += " " + v.Path
			}
			line("Variable "+name, from)
		}
	}
	if typ == store.EvaluatorTypeCode {
		b.WriteString("## Code\n")
		b.WriteString(strings.TrimRight(e.Code, "\n") + "\n")
		return b.String()
	}
	if typ == store.EvaluatorTypeRule {
		var rule map[string]any
		_ = json.Unmarshal(e.Rule, &rule)
		keys := make([]string, 0, len(rule))
		for k := range rule {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			line("Rule "+k, valueText(rule[k]))
		}
		return b.String()
	}
	messages, _ := decodeJudgeMessages(e.Messages)
	for i, m := range messages {
		switch m.Role {
		case "system":
			b.WriteString("## System prompt\n")
		default:
			b.WriteString("## Example " + strconv.Itoa(i+1) + " (" + m.Role + ")\n")
		}
		b.WriteString(strings.TrimRight(m.Content, "\n") + "\n")
	}
	b.WriteString("## User prompt\n")
	b.WriteString(strings.TrimRight(e.Prompt, "\n") + "\n")
	return b.String()
}

// passText writes an output's pass criteria as a sentence.
func passText(out evaltypes.EvaluatorOutput) string {
	p := out.Pass
	if p == nil {
		return "none (results carry no pass or fail)"
	}
	if len(p.Labels) > 0 {
		return strings.Join(p.Labels, ", ")
	}
	if p.Value == nil {
		return "none"
	}
	if out.DataType == "boolean" {
		return map[bool]string{true: "true passes", false: "false passes"}[*p.Value == 1]
	}
	op := map[string]string{"gte": ">=", "gt": ">", "lte": "<=", "lt": "<", "eq": "="}[p.Op]
	return "score " + op + " " + strconv.FormatFloat(*p.Value, 'f', -1, 64)
}

// diffLine is one line of the difference of two specs.
type diffLine struct {
	// Op is equal, delete (only in a) or insert (only in b).
	Op   string `json:"op"`
	Text string `json:"text"`
}

// diffLines is the line difference of two texts by their longest common
// subsequence. Texts too long to compare line by line are answered as one
// whole replacement.
func diffLines(a, b string) []diffLine {
	x, y := strings.Split(strings.TrimRight(a, "\n"), "\n"), strings.Split(strings.TrimRight(b, "\n"), "\n")
	out := []diffLine{}
	if len(x)*len(y) > 1_000_000 {
		for _, l := range x {
			out = append(out, diffLine{"delete", l})
		}
		for _, l := range y {
			out = append(out, diffLine{"insert", l})
		}
		return out
	}
	lcs := make([][]int32, len(x)+1)
	for i := range lcs {
		lcs[i] = make([]int32, len(y)+1)
	}
	for i := len(x) - 1; i >= 0; i-- {
		for j := len(y) - 1; j >= 0; j-- {
			if x[i] == y[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	i, j := 0, 0
	for i < len(x) && j < len(y) {
		switch {
		case x[i] == y[j]:
			out = append(out, diffLine{"equal", x[i]})
			i, j = i+1, j+1
		case lcs[i+1][j] >= lcs[i][j+1]:
			out = append(out, diffLine{"delete", x[i]})
			i++
		default:
			out = append(out, diffLine{"insert", y[j]})
			j++
		}
	}
	for ; i < len(x); i++ {
		out = append(out, diffLine{"delete", x[i]})
	}
	for ; j < len(y); j++ {
		out = append(out, diffLine{"insert", y[j]})
	}
	return out
}

func (s *module) evaluatorViewOf(c *config.Config, e store.EvalEvaluator) evaltypes.EvaluatorView {
	if e.Type == store.EvaluatorTypeLLM && s.decisionJudge(e.JudgeModel) {
		e.Type = store.EvaluatorTypeDecision
	}
	v := evaltypes.EvaluatorView{EvalEvaluator: e, DraftAhead: e.PublishedVersion == nil || *e.PublishedVersion < e.Version}
	if e.Scope != store.EvaluatorScopeSpan {
		v.EffectiveIdleSeconds = int(evaluatorIdle(c, e) / time.Second)
	}
	return v
}

func (s *module) getEvaluator(w http.ResponseWriter, r *http.Request) {
	_, _, ev, ok := s.scopedEvaluator(w, r, false)
	if !ok {
		return
	}
	corekit.WriteManagedJSON(w, 200, s.evaluatorViewOf(s.Config(r), ev))
}

// evaluatorVersionView is a version without its JSON spec, for the list.
func evaluatorVersionView(v store.EvaluatorVersion, published *int64, withSpec bool) map[string]any {
	out := map[string]any{"version": v.Version, "source": v.Source, "created_by": v.CreatedBy, "created_at": v.CreatedAt.UTC(), "published": published != nil && *published == v.Version}
	if v.Note != "" {
		out["note"] = v.Note
	}
	if v.RestoredFrom != nil {
		out["restored_from"] = *v.RestoredFrom
	}
	if v.PublishedAt != nil {
		out["published_at"], out["published_by"] = v.PublishedAt.UTC(), v.PublishedBy
	}
	if withSpec {
		out["spec"], out["spec_text"] = v.Spec, v.SpecText
	}
	return out
}

func (s *module) listEvaluatorVersions(w http.ResponseWriter, r *http.Request) {
	_, _, ev, ok := s.scopedEvaluator(w, r, false)
	if !ok {
		return
	}
	versions, err := s.Store().EvaluatorVersions(r.Context(), ev.ID, 500)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	data := make([]map[string]any, 0, len(versions))
	for _, v := range versions {
		data = append(data, evaluatorVersionView(v, ev.PublishedVersion, false))
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": data, "version": ev.Version, "published_version": ev.PublishedVersion})
}

// readVersion reads a version with its readable spec, writing the spec of
// a version saved without one (a migrated or recovered definition) once.
func (s *module) readVersion(ctx context.Context, c *config.Config, id string, version int64) (store.EvaluatorVersion, error) {
	v, err := s.Store().EvaluatorVersionOf(ctx, id, version)
	if err != nil || v.SpecText != "" {
		return v, err
	}
	def, err := v.Evaluator()
	if err != nil {
		return v, nil
	}
	v.SpecText = s.evaluatorSpecText(c, def)
	if err := s.Store().SetVersionSpecText(ctx, id, version, v.SpecText); err != nil {
		s.Log().WarnContext(ctx, "evaluator_spec_text_not_stored", "evaluator", id, "version", version, "error", err)
	}
	return v, nil
}

func (s *module) pathVersion(w http.ResponseWriter, raw string) (int64, bool) {
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 1 {
		s.Problem(w, 400, "invalid_request", "version is a positive integer")
		return 0, false
	}
	return n, true
}

func (s *module) getEvaluatorVersion(w http.ResponseWriter, r *http.Request) {
	_, _, ev, ok := s.scopedEvaluator(w, r, false)
	if !ok {
		return
	}
	n, ok := s.pathVersion(w, r.PathValue("version"))
	if !ok {
		return
	}
	v, err := s.readVersion(r.Context(), s.Config(r), ev.ID, n)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, evaluatorVersionView(v, ev.PublishedVersion, true))
}

// versionStats are the figures of one version's results and judge calls.
type versionStats struct {
	// Results are the judged ones (ok); Errors and Skipped the rest.
	Results  int64    `json:"results"`
	Pass     int64    `json:"pass"`
	Fail     int64    `json:"fail"`
	Errors   int64    `json:"errors"`
	Skipped  int64    `json:"skipped"`
	PassRate *float64 `json:"pass_rate,omitempty"`
	// The judge calls of the version, from the ledger; absent for a reader
	// who may not see costs.
	Cost             *store.LedgerCost `json:"cost,omitempty"`
	CostPerResultUSD string            `json:"cost_per_result_usd,omitempty"`
	InputTokens      *int64            `json:"input_tokens,omitempty"`
	OutputTokens     *int64            `json:"output_tokens,omitempty"`
	AvgTokens        *float64          `json:"avg_tokens,omitempty"`
}

// evaluatorGroups reads an evaluator's result groups from the database
// and, with the analytics store engine, from the results it holds.
func (s *module) evaluatorGroups(ctx context.Context, all bool, teams []string, id string, from, to time.Time, step string) ([]store.EvaluatorResultGroup, error) {
	groups, err := s.Store().EvaluatorResultGroups(ctx, all, teams, id, from, to, step)
	if err != nil || !s.Base().Spans.AnalyticsStoreEngine() {
		return groups, err
	}
	ch, err := s.resultSinkFor(ctx, scopedTeams(all, teams))
	if err != nil {
		return nil, err
	}
	var scoped []string
	if !all {
		scoped = append([]string{}, teams...)
	}
	more, err := ch.EvaluatorGroups(ctx, scoped, id, from, to, step)
	if err != nil {
		return nil, &evaltypes.CopyReadError{Err: err}
	}
	return append(groups, more...), nil
}

// foldVersionStats sums result groups per version.
func foldVersionStats(groups []store.EvaluatorResultGroup) map[int64]*versionStats {
	out := map[int64]*versionStats{}
	for _, g := range groups {
		st := out[g.Version]
		if st == nil {
			st = &versionStats{}
			out[g.Version] = st
		}
		switch g.Status {
		case "ok":
			st.Results += g.Count
			switch g.Assessment {
			case "pass":
				st.Pass += g.Count
			case "fail":
				st.Fail += g.Count
			}
		case "error":
			st.Errors += g.Count
		case "skipped":
			st.Skipped += g.Count
		}
	}
	for _, st := range out {
		if assessed := st.Pass + st.Fail; assessed > 0 {
			rate := float64(st.Pass) / float64(assessed)
			st.PassRate = &rate
		}
	}
	return out
}

func (s *module) compareEvaluatorVersions(w http.ResponseWriter, r *http.Request) {
	session, scope, ev, ok := s.scopedEvaluator(w, r, false)
	if !ok {
		return
	}
	a, okA := s.pathVersion(w, r.URL.Query().Get("a"))
	if !okA {
		return
	}
	b, okB := s.pathVersion(w, r.URL.Query().Get("b"))
	if !okB {
		return
	}
	c := s.Config(r)
	va, err := s.readVersion(r.Context(), c, ev.ID, a)
	if err == nil {
		var vb store.EvaluatorVersion
		if vb, err = s.readVersion(r.Context(), c, ev.ID, b); err == nil {
			from := va.CreatedAt
			if vb.CreatedAt.Before(from) {
				from = vb.CreatedAt
			}
			now := time.Now()
			if oldest := now.Add(-365 * 24 * time.Hour); from.Before(oldest) {
				from = oldest
			}
			groups, gerr := s.evaluatorGroups(r.Context(), scope.All, scope.Teams, ev.ID, from, now.Add(time.Minute), "day")
			if gerr != nil {
				s.resultProblem(w, r, gerr)
				return
			}
			stats := foldVersionStats(groups)
			costs := map[int64]store.EvaluatorVersionCost{}
			costShown := s.EvalCostVisibleTo(r, session)
			if costShown {
				if costs, err = s.Store().EvaluatorVersionLedger(r.Context(), ev.TeamID, ev.ID, from, !scope.All); err != nil {
					s.EvalProblem(w, r, err)
					return
				}
			}
			side := func(v store.EvaluatorVersion) map[string]any {
				st := stats[v.Version]
				if st == nil {
					st = &versionStats{}
				}
				if costShown {
					cost := store.LedgerCost{State: "known", KnownUSD: "0"}
					if c, ok := costs[v.Version]; ok {
						cost = c.LedgerCost
						st.InputTokens, st.OutputTokens = c.InputTokens, c.OutputTokens
						if judged := st.Results + st.Errors; judged > 0 {
							if c.State == "known" {
								st.CostPerResultUSD = costPerResult(c.KnownUSD, judged)
							}
							total := 0.0
							for _, p := range []*int64{c.InputTokens, c.OutputTokens} {
								if p != nil {
									total += float64(*p)
								}
							}
							avg := total / float64(judged)
							st.AvgTokens = &avg
						}
					}
					st.Cost = &cost
				}
				out := evaluatorVersionView(v, ev.PublishedVersion, false)
				out["spec_text"], out["stats"] = v.SpecText, st
				return out
			}
			corekit.WriteManagedJSON(w, 200, map[string]any{"a": side(va), "b": side(vb), "diff": diffLines(va.SpecText, vb.SpecText), "from": from.UTC(), "to": now.UTC()})
			return
		}
	}
	s.EvalProblem(w, r, err)
}

func (s *module) publishEvaluator(w http.ResponseWriter, r *http.Request) {
	session, scope, ev, ok := s.scopedEvaluator(w, r, true)
	if !ok {
		return
	}
	var in struct {
		Version int64 `json:"version"`
	}
	if r.ContentLength != 0 && !s.DecodeIdentity(w, r, &in) {
		return
	}
	if in.Version < 0 {
		s.Problem(w, 400, "invalid_request", "version is a positive integer; omit it to publish the latest")
		return
	}
	if in.Version == 0 {
		in.Version = ev.Version
	}
	c := s.Config(r)
	v, err := s.readVersion(r.Context(), c, ev.ID, in.Version)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	def, err := v.Evaluator()
	var defOut evaltypes.EvaluatorOutput
	if err == nil {
		defOut, err = s.checkEvaluatorDefinition(c, &def)
	}
	if err == nil {
		err = checkPromptPaths(c, def)
	}
	if err != nil {
		s.Problem(w, 400, "invalid_evaluator", "This version cannot run: "+err.Error())
		return
	}
	if !s.codeEvaluatorAllowed(w, r, def) {
		return
	}
	// A version a judge guardrail could not run is not
	// published while one depends on the evaluator.
	if isJSEvaluator(def) || s.decisionJudge(def.JudgeModel) && !c.Features[judgeGuardrailDecisionsFlag] || defOut.Pass == nil && defOut.DataType != "boolean" {
		if s.refuseGuardingEvaluator(w, c, ev.ID, "publish this version of") {
			return
		}
	}
	// A template's placeholder is filled before it runs.
	if field := placeholderField(def, defOut); field != "" {
		s.Problem(w, 422, "placeholder_unfilled", "Replace the template's <<FILL: ...>> placeholder in the "+field+" before publishing")
		return
	}
	// A judge that calls a model never runs on everything: the filter is
	// what bounds its spend.
	if def.Type != store.EvaluatorTypeRule && def.Type != store.EvaluatorTypeCode && def.Filter == "" {
		s.Problem(w, 422, "filter_required", "Give the evaluator a filter before publishing it: a judge that calls a model does not run on every span, trace or session")
		return
	}
	// A daily ceiling is read from the ledger: on a route with no price
	// every judge call is unvalued and the ceiling would never be reached.
	if def.MaxDailyCostUSD != nil && def.Type != store.EvaluatorTypeRule && !s.AliasRateKnown(r.Context(), c, def.JudgeModel) {
		s.Problem(w, 422, "ceiling_needs_price", "The judge route "+def.JudgeModel+" has no price: a daily cost ceiling cannot be enforced on it. Price the route or remove the ceiling")
		return
	}
	out, err := s.Store().PublishEvaluator(r.Context(), ev.ID, scope.All, scope.Teams, in.Version, corekit.ConsoleActor(session), s.RequestID(r))
	if err != nil {
		s.evaluatorWriteProblem(w, r, err)
		return
	}
	s.refreshLiveEvaluators(r.Context())
	corekit.WriteManagedJSON(w, 200, s.evaluatorViewOf(c, out))
}

// evaluatorWriteProblem answers a write the evaluator's state refuses.
func (s *module) evaluatorWriteProblem(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrEvaluatorManaged):
		s.Problem(w, 409, "managed_by_configuration", "This evaluator is declared in the configuration file and is read-only here")
	case errors.Is(err, store.ErrEvaluatorNotPublished):
		s.Problem(w, 409, "not_published", "Publish a version before activating the evaluator")
	case errors.Is(err, store.ErrIdentityExists):
		s.Problem(w, 409, "duplicate_name", "Another evaluator of this team has this name; results and metrics are named after the evaluator")
	default:
		s.EvalProblem(w, r, err)
	}
}

func (s *module) restoreEvaluatorVersion(w http.ResponseWriter, r *http.Request) {
	session, _, ev, ok := s.scopedEvaluator(w, r, true)
	if !ok {
		return
	}
	n, ok := s.pathVersion(w, r.PathValue("version"))
	if !ok {
		return
	}
	c := s.Config(r)
	v, err := s.Store().EvaluatorVersionOf(r.Context(), ev.ID, n)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	def, err := v.Evaluator()
	if err == nil {
		_, err = s.checkEvaluatorDefinition(c, &def)
	}
	if err != nil {
		s.Problem(w, 400, "invalid_evaluator", "Version "+strconv.FormatInt(n, 10)+" cannot be restored as it is: "+err.Error())
		return
	}
	out, err := s.Store().SaveEvaluator(r.Context(), def, store.EvaluatorSave{UniqueName: true, SpecText: s.evaluatorSpecText(c, def), Source: "restore", RestoredFrom: &n, Note: "restored from version " + strconv.FormatInt(n, 10)}, corekit.ConsoleActor(session), s.RequestID(r))
	if err != nil {
		s.evaluatorWriteProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 201, s.evaluatorViewOf(c, out))
}

func (s *module) setEvaluatorStatus(w http.ResponseWriter, r *http.Request) {
	session, scope, ev, ok := s.scopedEvaluator(w, r, true)
	if !ok {
		return
	}
	var in struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
	}
	if !s.DecodeIdentity(w, r, &in) {
		return
	}
	in.Reason = strings.TrimSpace(in.Reason)
	if in.Status != store.EvaluatorActive && in.Status != store.EvaluatorPaused && in.Status != store.EvaluatorDisabled || utf8.RuneCountInString(in.Reason) > 300 {
		s.Problem(w, 400, "invalid_request", "status is active, paused or disabled; reason is up to 300 characters")
		return
	}
	if in.Status == store.EvaluatorPaused && in.Reason == "" {
		in.Reason = "paused by an administrator"
	}
	if in.Status != store.EvaluatorPaused {
		in.Reason = ""
	}
	if in.Status == store.EvaluatorDisabled && s.refuseGuardingEvaluator(w, s.Config(r), ev.ID, "disable") {
		return
	}
	out, err := s.Store().SetEvaluatorStatus(r.Context(), ev.ID, scope.All, scope.Teams, in.Status, in.Reason, corekit.ConsoleActor(session), s.RequestID(r))
	if err != nil {
		s.evaluatorWriteProblem(w, r, err)
		return
	}
	s.refreshLiveEvaluators(r.Context())
	corekit.WriteManagedJSON(w, 200, s.evaluatorViewOf(s.Config(r), out))
}

// --- results, health and jobs ---

func (s *module) queryWindow(w http.ResponseWriter, r *http.Request, def, maxDays int) (from, to time.Time, ok bool) {
	to = time.Now().Add(time.Minute)
	from = to.Add(-time.Duration(def) * 24 * time.Hour)
	q := r.URL.Query()
	parse := func(name string, dst *time.Time) bool {
		v := q.Get(name)
		if v == "" {
			return true
		}
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			s.Problem(w, 400, "invalid_request", name+" is an RFC 3339 time")
			return false
		}
		*dst = t
		return true
	}
	if !parse("from", &from) || !parse("to", &to) {
		return from, to, false
	}
	if !from.Before(to) || to.Sub(from) > time.Duration(maxDays)*24*time.Hour {
		s.Problem(w, 400, "invalid_request", "from must be before to, at most "+strconv.Itoa(maxDays)+" days apart")
		return from, to, false
	}
	return from, to, true
}

type resultBucket struct {
	Bucket  time.Time `json:"bucket"`
	Pass    int64     `json:"pass"`
	Fail    int64     `json:"fail"`
	None    int64     `json:"none"`
	Errors  int64     `json:"errors"`
	Skipped int64     `json:"skipped"`
}

func (s *module) evaluatorResults(w http.ResponseWriter, r *http.Request) {
	session, scope, ev, ok := s.scopedEvaluator(w, r, false)
	if !ok {
		return
	}
	from, to, ok := s.queryWindow(w, r, 7, 90)
	if !ok {
		return
	}
	q := r.URL.Query()
	f := store.EvaluationFilter{All: scope.All, Teams: scope.Teams, EvaluatorID: ev.ID, CreatedFrom: from, CreatedTo: to, Limit: 50}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 200 {
			s.Problem(w, 400, "invalid_request", "limit is 1-200")
			return
		}
		f.Limit = n
	}
	switch v := q.Get("assessment"); v {
	case "", "pass", "fail", "none":
		f.Assessment = v
	default:
		s.Problem(w, 400, "invalid_request", "assessment is pass, fail or none")
		return
	}
	switch v := q.Get("status"); v {
	case "", "ok", "error", "skipped":
		f.Status = v
	default:
		s.Problem(w, 400, "invalid_request", "status is ok, error or skipped")
		return
	}
	if v := q.Get("version"); v != "" {
		n, ok := s.pathVersion(w, v)
		if !ok {
			return
		}
		f.EvaluatorVersion = &n
	}
	if v := q.Get("cursor"); v != "" {
		at, id, err := store.ParseEvaluationCursor(v)
		if err != nil {
			s.Problem(w, 400, "invalid_request", "cursor is not valid")
			return
		}
		f.AfterAt, f.AfterID = at, id
	}
	step := "day"
	if to.Sub(from) <= 49*time.Hour {
		step = "hour"
	}
	groups, err := s.evaluatorGroups(r.Context(), scope.All, scope.Teams, ev.ID, from, to, step)
	if err != nil {
		s.resultProblem(w, r, err)
		return
	}
	summary := versionStats{}
	buckets := map[int64]*resultBucket{}
	labels := map[string]int64{}
	type labelPoint struct {
		Bucket time.Time `json:"bucket"`
		Label  string    `json:"label"`
		Count  int64     `json:"count"`
	}
	byLabel := map[string]*labelPoint{}
	firstOf := map[int64]time.Time{}
	var valueSum float64
	for _, g := range groups {
		if f.EvaluatorVersion != nil && g.Version != *f.EvaluatorVersion {
			continue
		}
		b := buckets[g.Bucket.Unix()]
		if b == nil {
			b = &resultBucket{Bucket: g.Bucket}
			buckets[g.Bucket.Unix()] = b
		}
		if at, seen := firstOf[g.Version]; g.Version > 0 && (!seen || g.Bucket.Before(at)) {
			firstOf[g.Version] = g.Bucket
		}
		switch g.Status {
		case "ok":
			summary.Results += g.Count
			valueSum += g.ValueSum
			switch g.Assessment {
			case "pass":
				summary.Pass, b.Pass = summary.Pass+g.Count, b.Pass+g.Count
			case "fail":
				summary.Fail, b.Fail = summary.Fail+g.Count, b.Fail+g.Count
			default:
				b.None += g.Count
			}
			if g.Label != "" {
				labels[g.Label] += g.Count
				key := g.Bucket.UTC().Format(time.RFC3339) + "\x00" + g.Label
				if byLabel[key] == nil {
					byLabel[key] = &labelPoint{Bucket: g.Bucket, Label: g.Label}
				}
				byLabel[key].Count += g.Count
			}
		case "error":
			summary.Errors, b.Errors = summary.Errors+g.Count, b.Errors+g.Count
		case "skipped":
			summary.Skipped, b.Skipped = summary.Skipped+g.Count, b.Skipped+g.Count
		}
	}
	if assessed := summary.Pass + summary.Fail; assessed > 0 {
		rate := float64(summary.Pass) / float64(assessed)
		summary.PassRate = &rate
	}
	series := make([]resultBucket, 0, len(buckets))
	for _, b := range buckets {
		series = append(series, *b)
	}
	sort.Slice(series, func(i, j int) bool { return series[i].Bucket.Before(series[j].Bucket) })
	type category struct {
		Label string  `json:"label"`
		Count int64   `json:"count"`
		Share float64 `json:"share"`
	}
	categories := make([]category, 0, len(labels))
	for label, n := range labels {
		categories = append(categories, category{label, n, float64(n) / float64(max(summary.Results, 1))})
	}
	sort.Slice(categories, func(i, j int) bool {
		if categories[i].Count != categories[j].Count {
			return categories[i].Count > categories[j].Count
		}
		return categories[i].Label < categories[j].Label
	})
	if len(categories) > 20 {
		categories = categories[:20]
	}
	// The trend of each of the listed categories, bucket by bucket.
	top := map[string]bool{}
	for _, cat := range categories {
		top[cat.Label] = true
	}
	categorySeries := make([]labelPoint, 0, len(byLabel))
	for _, point := range byLabel {
		if top[point.Label] {
			categorySeries = append(categorySeries, *point)
		}
	}
	sort.Slice(categorySeries, func(i, j int) bool {
		if !categorySeries[i].Bucket.Equal(categorySeries[j].Bucket) {
			return categorySeries[i].Bucket.Before(categorySeries[j].Bucket)
		}
		return categorySeries[i].Label < categorySeries[j].Label
	})
	type marker struct {
		Version int64     `json:"version"`
		At      time.Time `json:"at"`
	}
	markers := make([]marker, 0, len(firstOf))
	for v, at := range firstOf {
		markers = append(markers, marker{v, at})
	}
	sort.Slice(markers, func(i, j int) bool { return markers[i].Version < markers[j].Version })
	f.Limit++
	rows, err := s.listResults(r.Context(), f)
	if err != nil {
		s.resultProblem(w, r, err)
		return
	}
	body := map[string]any{"from": from.UTC(), "to": to.UTC(), "step": step, "summary": summary, "series": series, "categories": categories, "category_series": categorySeries, "version_markers": markers,
		// The query that selects the same traces on the Traces screen.
		"traces_query": evaluatorTracesQuery(ev.Name)}
	if summary.Results > 0 {
		var out evaltypes.EvaluatorOutput
		if json.Unmarshal(ev.Output, &out) == nil && out.DataType == "numeric" {
			body["mean"] = valueSum / float64(summary.Results)
		}
	}
	if len(rows) == f.Limit {
		rows = rows[:f.Limit-1]
		last := rows[len(rows)-1]
		body["next_cursor"] = store.EvaluationCursor(last.CreatedAt, last.ID)
	}
	body["data"] = s.evaluationViews(r, session, rows)
	corekit.WriteManagedJSON(w, 200, body)
}

// evaluatorTracesQuery is the query that selects, on the Traces screen,
// the traces an evaluator has a result on; empty when the evaluator's name
// cannot be written as a field of the query language.
func evaluatorTracesQuery(name string) string {
	if name == "" || name == "any" || len(name) > 200 {
		return ""
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return ""
		}
	}
	return "evaluation." + name + ":*"
}

// decimalAmount is a plain decimal with up to six decimal places.
var decimalAmount = lazyregexp.New(`^[0-9]{1,7}(\.[0-9]{1,6})?$`)

func (s *module) evaluatorHealthDetail(w http.ResponseWriter, r *http.Request) {
	session, scope, ev, ok := s.scopedEvaluator(w, r, false)
	if !ok {
		return
	}
	ctx := r.Context()
	costShown := s.EvalCostVisibleTo(r, session)
	now := time.Now()
	since := now.Add(-evaluatorCostWindow)
	health, err := s.evaluatorsHealth(ctx, scope.All, scope.Teams, []store.EvalEvaluator{ev}, costShown)
	if err != nil {
		s.resultProblem(w, r, err)
		return
	}
	groups, err := s.evaluatorGroups(ctx, scope.All, scope.Teams, ev.ID, since, now.Add(time.Minute), "day")
	if err != nil {
		s.resultProblem(w, r, err)
		return
	}
	reasons := map[string]int64{}
	for _, g := range groups {
		if g.Status != "ok" {
			reason := g.StatusReason
			if reason == "" {
				reason = g.Status
			}
			reasons[g.Status+":"+reason] += g.Count
		}
	}
	type reasonCount struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
		Count  int64  `json:"count"`
	}
	byReason := make([]reasonCount, 0, len(reasons))
	for k, n := range reasons {
		status, reason, _ := strings.Cut(k, ":")
		byReason = append(byReason, reasonCount{status, reason, n})
	}
	sort.Slice(byReason, func(i, j int) bool {
		if byReason[i].Count != byReason[j].Count {
			return byReason[i].Count > byReason[j].Count
		}
		return byReason[i].Reason < byReason[j].Reason
	})
	jobs, err := s.Store().EvaluatorJobCounts(ctx, scope.All, scope.Teams, ev.ID, since)
	if err == nil {
		var events []store.EvaluatorEvent
		if events, err = s.Store().EvaluatorEvents(ctx, scope.All, scope.Teams, ev.ID, 50); err == nil {
			body := map[string]any{"health": health[ev.ID], "by_reason": byReason, "jobs": jobs, "events": events, "window_days": int(evaluatorCostWindow / (24 * time.Hour)), "status": ev.Status, "paused_reason": ev.PausedReason}
			if costShown {
				costs, cerr := s.Store().EvaluatorVersionLedger(ctx, ev.TeamID, ev.ID, since, !scope.All)
				if cerr != nil {
					s.EvalProblem(w, r, cerr)
					return
				}
				var requests int
				var total float64
				for _, c := range costs {
					requests += c.Requests
					total += c.AvgDurationMS * float64(c.Requests)
				}
				if requests > 0 {
					body["judge_latency_ms"] = total / float64(requests)
					body["judge_requests"] = requests
				}
				if ev.MaxDailyCostUSD != nil {
					day := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
					spent, _, serr := s.Store().EvaluatorSpendSince(ctx, ev.TeamID, ev.ID, day)
					if serr == nil {
						body["spent_today_usd"], body["max_daily_cost_usd"] = spent, *ev.MaxDailyCostUSD
					}
				}
			}
			corekit.WriteManagedJSON(w, 200, body)
			return
		}
	}
	s.EvalProblem(w, r, err)
}

func (s *module) listEvaluatorJobs(w http.ResponseWriter, r *http.Request) {
	_, scope, ev, ok := s.scopedEvaluator(w, r, false)
	if !ok {
		return
	}
	q := r.URL.Query()
	status := q.Get("status")
	if status != "" && status != "pending" && status != "running" && status != "done" && status != "failed" {
		s.Problem(w, 400, "invalid_request", "status is pending, running, done or failed")
		return
	}
	limit := 100
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 500 {
			s.Problem(w, 400, "invalid_request", "limit is 1-500")
			return
		}
		limit = n
	}
	jobs, err := s.Store().EvaluatorJobs(r.Context(), scope.All, scope.Teams, ev.ID, status, limit)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": jobs, "status": ev.Status, "paused_reason": ev.PausedReason})
}

// evaluatorFigures are an evaluator's numbers on the list: its results of
// the last 7 days by day, and its pass rate over them.
type evaluatorFigures struct {
	Results7d int64    `json:"results_7d"`
	PassRate  *float64 `json:"pass_rate,omitempty"`
	// Daily are the judged results of each of the last 7 UTC days, oldest
	// first.
	Daily []int64 `json:"daily"`
}

// evaluatorListFigureLimit bounds the evaluators one list reads figures
// for; a longer list answers them for the first ones.
const evaluatorListFigureLimit = 100

// evaluatorListFigures reads the list figures of the evaluators of teams
// with evaluators. Enrichment: a failed read leaves an evaluator
// without figures.
func (s *module) evaluatorListFigures(r *http.Request, scope evaltypes.Scope, items []store.EvalEvaluator, v2 map[string]bool) map[string]evaluatorFigures {
	out := map[string]evaluatorFigures{}
	now := time.Now().UTC()
	first := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).Add(-6 * 24 * time.Hour)
	read := 0
	for _, ev := range items {
		if !v2[ev.TeamID] {
			continue
		}
		if read++; read > evaluatorListFigureLimit {
			break
		}
		groups, err := s.evaluatorGroups(r.Context(), scope.All, scope.Teams, ev.ID, first, now.Add(time.Minute), "day")
		if err != nil {
			s.Log().WarnContext(r.Context(), "evaluator_figures_unavailable", "request_id", s.RequestID(r), "evaluator", ev.ID, "error", err)
			continue
		}
		f := evaluatorFigures{Daily: make([]int64, 7)}
		var pass, fail int64
		for _, g := range groups {
			if g.Status != "ok" {
				continue
			}
			f.Results7d += g.Count
			if i := int(g.Bucket.Sub(first) / (24 * time.Hour)); i >= 0 && i < 7 {
				f.Daily[i] += g.Count
			}
			switch g.Assessment {
			case "pass":
				pass += g.Count
			case "fail":
				fail += g.Count
			}
		}
		if pass+fail > 0 {
			rate := float64(pass) / float64(pass+fail)
			f.PassRate = &rate
		}
		out[ev.ID] = f
	}
	return out
}

// pendingEvaluationsOf lists the evaluator runs a trace or a session is
// still waiting for, for a reader of evaluations; nil with the flag off.
func (s *module) pendingEvaluationsOf(r *http.Request, session consolesession.Session, teams []string, traceID, sessionID string) []store.PendingEvaluation {
	if !evaltypes.EvaluatorsOn(s.Config(r)) || !s.EffectivePermissions(session)["evals:read"] {
		return nil
	}
	ctx, cancel := s.AdminStoreContext(r.Context(), 2*time.Second)
	defer cancel()
	pending, err := s.Store().PendingEvaluations(ctx, teams, traceID, sessionID, 50)
	if err != nil {
		s.Log().WarnContext(r.Context(), "pending_evaluations_unavailable", "request_id", s.RequestID(r), "error", err)
		return nil
	}
	return pending
}
