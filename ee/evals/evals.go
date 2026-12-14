package evals

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/mcpclient"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Evals. Experiments and judges run through this gateway as an
// in-process caller of the owning team, so routing, quotas, budgets and the
// usage ledger apply; nothing here holds a model credential.

// maxScoreOffset bounds the scores list offset.
const maxScoreOffset = 100000

func (s *module) evalRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/scores", s.createScoreKey)
	s.publicEvalRoutes(mux)
	s.evaluationRoutes(mux)

	mux.HandleFunc("GET /api/admin/evals/score-configs", s.listScoreConfigs)
	mux.HandleFunc("POST /api/admin/evals/score-configs", s.createScoreConfig)
	mux.HandleFunc("DELETE /api/admin/evals/score-configs/{id}", s.archiveScoreConfig)
	mux.HandleFunc("PATCH /api/admin/evals/score-configs/{id}", s.updateScoreConfig)
	mux.HandleFunc("GET /api/admin/evals/scores", s.listScores)
	mux.HandleFunc("POST /api/admin/evals/scores", s.createScoreAdmin)
	mux.HandleFunc("DELETE /api/admin/evals/scores/{id}", s.deleteScore)
	for _, route := range eehooks.EvalCommentsRoutes {
		mux.HandleFunc(route.Pattern, route.Handler(s))
	}
	mux.HandleFunc("GET /api/admin/evals/datasets", s.listDatasets)
	mux.HandleFunc("POST /api/admin/evals/datasets", s.createDataset)
	mux.HandleFunc("GET /api/admin/evals/datasets/{id}", s.getDataset)
	mux.HandleFunc("PUT /api/admin/evals/datasets/{id}/items/{item}", s.putDatasetItem)
	mux.HandleFunc("DELETE /api/admin/evals/datasets/{id}/items/{item}", s.archiveDatasetItem)
	mux.HandleFunc("POST /api/admin/evals/datasets/{id}/items/import", s.importDatasetItems)
	mux.HandleFunc("POST /api/admin/evals/datasets/{id}/items/from-captures", s.datasetItemsFromCaptures)
	mux.HandleFunc("GET /api/admin/evals/evaluators", s.listEvaluators)
	mux.HandleFunc("POST /api/admin/evals/evaluators", s.createEvaluator)
	mux.HandleFunc("PUT /api/admin/evals/evaluators/{id}", s.updateEvaluator)
	mux.HandleFunc("DELETE /api/admin/evals/evaluators/{id}", s.deleteEvaluator)
	mux.HandleFunc("POST /api/admin/evals/evaluators/test", s.testEvaluator)
	mux.HandleFunc("GET /api/admin/evals/runs", s.listRuns)
	mux.HandleFunc("POST /api/admin/evals/runs", s.createRun)
	mux.HandleFunc("GET /api/admin/evals/runs/{id}", s.getRun)
	mux.HandleFunc("POST /api/admin/evals/runs/{id}/cancel", s.cancelRun)
	mux.HandleFunc("GET /api/admin/evals/runs/{id}/compare/{base}", s.compareRuns)
	mux.HandleFunc("GET /api/admin/evals/compare", s.compareExperiments)
	mux.HandleFunc("GET /api/admin/evals/score-analytics", s.scoreAnalytics)
	mux.HandleFunc("GET /api/admin/evals/evaluator-templates", s.listEvaluatorTemplates)
	s.experimentTraceRoutes(mux)
	s.experimentMoreRoutes(mux)
	// The evaluation modules linked into this binary.
	for _, route := range eehooks.EvalRoutes {
		mux.HandleFunc(route.Pattern, route.Handler(s))
	}
}

func invalid(msg string) error { return eehooks.EvalInvalidInput{Msg: msg} }

func invalidf(format string, args ...any) error {
	return eehooks.EvalInvalidInput{Msg: fmt.Sprintf(format, args...)}
}

// --- score configs ---

func (s *module) listScoreConfigs(w http.ResponseWriter, r *http.Request) {
	_, scope, ok := s.EvalSession(w, r, false)
	if !ok {
		return
	}
	items, err := s.Store().ListScoreConfigs(r.Context(), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	// The review queues whose form holds each config: changing
	// or archiving a label reviewers answer deserves a warning.
	queues, err := s.Store().ListQueues(r.Context(), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	used := map[string][]string{}
	for _, cfg := range items {
		for _, q := range queues {
			if q.TeamID == cfg.TeamID && corekit.ContainsString(q.ScoreNames, cfg.Name) {
				used[cfg.ID] = append(used[cfg.ID], q.Name)
			}
		}
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": items, "queues": used})
}

func validateScoreConfig(c store.EvalScoreConfig) error {
	switch c.DataType {
	case "numeric":
		if c.Min != nil && c.Max != nil && *c.Min >= *c.Max {
			return errors.New("min must be below max")
		}
		if len(c.Categories) > 0 || c.CategoryValues != nil {
			return errors.New("categories apply only to categorical scores")
		}
	case "categorical":
		if len(c.Categories) < 2 || len(c.Categories) > 20 {
			return errors.New("categorical scores need 2-20 categories")
		}
		seen := map[string]bool{}
		for _, cat := range c.Categories {
			if !corekit.ValidName(cat, 60) || seen[cat] {
				return errors.New("categories must be unique 1-60 character labels")
			}
			seen[cat] = true
		}
		if c.Min != nil || c.Max != nil {
			return errors.New("min and max apply only to numeric scores")
		}
		if c.CategoryValues != nil && len(c.CategoryValues) != len(c.Categories) {
			return errors.New("category_values gives one number per category")
		}
		for _, v := range c.CategoryValues {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				return errors.New("category_values must be finite numbers")
			}
		}
	case "boolean", "text":
		if c.Min != nil || c.Max != nil || len(c.Categories) > 0 || c.CategoryValues != nil {
			return errors.New("boolean and text scores take no range or categories")
		}
	default:
		return errors.New("data_type must be numeric, boolean, categorical or text")
	}
	return nil
}

func (s *module) createScoreConfig(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return
	}
	var in store.EvalScoreConfig
	if !s.DecodeIdentity(w, r, &in) || !s.ScopeWritableTeam(scope, w, in.TeamID) {
		return
	}
	if !corekit.ValidName(in.Name, 80) {
		s.Problem(w, 400, "invalid_request", "name must be 1-80 characters")
		return
	}
	if err := validateScoreConfig(in); err != nil {
		s.Problem(w, 400, "invalid_request", err.Error())
		return
	}
	in.ID = evaltypes.EvalID("sc")
	out, err := s.Store().CreateScoreConfig(r.Context(), in, corekit.ConsoleActor(session), s.RequestID(r))
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 201, out)
}

func (s *module) archiveScoreConfig(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return
	}
	if err := s.Store().ArchiveScoreConfig(r.Context(), r.PathValue("id"), scope.All, scope.Teams, corekit.ConsoleActor(session), s.RequestID(r)); err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	w.WriteHeader(204)
}

// updateScoreConfig edits the description or brings an archived config back.
func (s *module) updateScoreConfig(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return
	}
	var in struct {
		Description *string `json:"description"`
		Archived    *bool   `json:"archived"`
	}
	if !s.DecodeIdentity(w, r, &in) {
		return
	}
	if in.Description == nil && in.Archived == nil {
		s.Problem(w, 400, "invalid_request", "send description, archived or both")
		return
	}
	if in.Description != nil && utf8.RuneCountInString(*in.Description) > 1000 {
		s.Problem(w, 400, "invalid_request", "description is limited to 1000 characters")
		return
	}
	out, err := s.Store().UpdateScoreConfig(r.Context(), r.PathValue("id"), scope.All, scope.Teams, in.Description, in.Archived, corekit.ConsoleActor(session), s.RequestID(r))
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, out)
}

// --- scores ---

const (
	correctionName     = "output"
	maxCorrectionRunes = 32000
)

type scoreInput struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	DataType    string          `json:"data_type"`
	Value       *float64        `json:"value"`
	StringValue string          `json:"string_value"`
	Comment     string          `json:"comment"`
	Metadata    json.RawMessage `json:"metadata"`
	Target      struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"target"`
	// targetChecked is set when the target (a span or a trace of an
	// evaluation result) was already checked against the team.
	targetChecked bool
}

// checkScore validates a score against its config (when one exists with that
// name) before anything is stored; nothing accepted is dropped later.
func (s *module) checkScore(ctx context.Context, team string, in *scoreInput) (store.EvalScore, error) {
	sc := store.EvalScore{ID: in.ID, TeamID: team, Name: in.Name, Value: in.Value, StringVal: in.StringValue, Comment: in.Comment, Metadata: in.Metadata, TargetType: in.Target.Type, TargetID: in.Target.ID}
	if !corekit.ValidName(in.Name, 80) {
		return sc, invalid("name must be 1-80 characters")
	}
	if utf8.RuneCountInString(in.Comment) > 2000 || len(in.Metadata) > 4096 {
		return sc, invalid("comment is limited to 2000 characters and metadata to 4 KiB")
	}
	if in.ID == "" {
		sc.ID = evaltypes.EvalID("score")
	} else if !corekit.ValidName(in.ID, 128) || strings.ContainsAny(in.ID, " /") {
		return sc, invalid("id must be 1-128 characters without spaces or slashes")
	}
	cfg, err := s.Store().ScoreConfigByName(ctx, team, in.Name)
	switch {
	case err == nil:
		if in.DataType != "" && in.DataType != cfg.DataType {
			return sc, invalidf("score %q is %s by its config", in.Name, cfg.DataType)
		}
		sc.DataType, sc.ConfigID = cfg.DataType, cfg.ID
	case errors.Is(err, store.ErrIdentityNotFound):
		sc.DataType = in.DataType
	default:
		return sc, err
	}
	switch sc.DataType {
	case "numeric":
		if in.Value == nil || math.IsNaN(*in.Value) || math.IsInf(*in.Value, 0) || in.StringValue != "" {
			return sc, invalid("numeric scores need a finite value")
		}
		if cfg.Min != nil && *in.Value < *cfg.Min || cfg.Max != nil && *in.Value > *cfg.Max {
			return sc, invalidf("value outside the config range")
		}
	case "boolean":
		if in.Value == nil || (*in.Value != 0 && *in.Value != 1) || in.StringValue != "" {
			return sc, invalid("boolean scores take value 0 or 1")
		}
	case "categorical":
		if in.Value != nil || in.StringValue == "" || (len(cfg.Categories) > 0 && !corekit.ContainsString(cfg.Categories, in.StringValue)) {
			return sc, invalid("categorical scores take a string_value from the config categories")
		}
	case "text":
		if in.Value != nil || in.StringValue == "" || utf8.RuneCountInString(in.StringValue) > 2000 {
			return sc, invalid("text scores take a 1-2000 character string_value")
		}
	case "correction":
		// A reviewer's corrected output: named
		// "output", one per target, so a new correction replaces the last.
		if in.Name != correctionName || in.Value != nil || in.StringValue == "" || utf8.RuneCountInString(in.StringValue) > maxCorrectionRunes {
			return sc, invalidf("corrections are named %q and take a 1-%d character string_value", correctionName, maxCorrectionRunes)
		}
		sum := sha256.Sum256([]byte(team + "\x00" + in.Target.Type + "\x00" + in.Target.ID))
		sc.ID = "corr_" + hex.EncodeToString(sum[:12])
	default:
		return sc, invalid("data_type must be numeric, boolean, categorical, text or correction (or create a score config with this name)")
	}
	if in.targetChecked {
		return sc, nil
	}
	run, err := s.checkTarget(ctx, team, in.Target.Type, in.Target.ID)
	if err != nil {
		return sc, err
	}
	sc.RunID = run
	return sc, nil
}

// checkTarget confirms a score or comment target belongs to the team; a run
// item also names its run.
func (s *module) checkTarget(ctx context.Context, team, targetType, targetID string) (string, error) {
	switch targetType {
	case "request":
		// Asked of the team, never of the ID alone: another team, of this
		// or another organization, may hold a request under the same ID.
		ok, err := s.Store().RequestBelongsTo(ctx, team, targetID)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", invalid("target request not found for this team")
		}
		return "", nil
	case "session":
		ok, err := s.Store().SessionBelongsTo(ctx, team, targetID)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", invalid("target session not found for this team")
		}
		return "", nil
	case "run_item":
		run, item, cut := strings.Cut(targetID, "/")
		if !cut {
			return "", invalid("target run item not found for this team")
		}
		ok, err := s.Store().RunItemBelongsTo(ctx, team, run, item)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", invalid("target run item not found for this team")
		}
		return run, nil
	case "run":
		// The experiment as a whole (run-level scores).
		ok, err := s.Store().RunBelongsTo(ctx, team, targetID)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", invalid("target run not found for this team")
		}
		return targetID, nil
	}
	return "", invalid("target.type must be request, session, run_item or run")
}

// createScoreKey records end-user or application feedback with a key.
func (s *module) createScoreKey(w http.ResponseWriter, r *http.Request) {
	if !s.Config(r).Features["evals"] {
		s.Problem(w, 404, "feature_disabled", "Evals are disabled")
		return
	}
	if s.Store() == nil {
		s.Fail(w, r, 503, "storage_unavailable", "Evals storage unavailable", evaltypes.ErrNoStorage)
		return
	}
	k := s.CallerFor(w, r, "scores:write")
	if k == nil {
		return
	}
	if k.Team == "" {
		s.Problem(w, 403, "team_required", "Scores belong to a team; use a key of a team")
		return
	}
	// A team whose plan lacks evaluation results keeps the scores of
	// before, exactly.
	results := false
	if evaltypes.ResultsOn(s.Config(r)) {
		on, err := s.teamResultsOn(r.Context(), k.Team)
		if err != nil {
			s.Fail(w, r, 503, "entitlement_unavailable", "Feature plan lookup unavailable", err)
			return
		}
		results = on
	}
	inputs, batch, ok := s.decodeScoreBody(w, r, results)
	if !ok {
		return
	}
	if !results {
		// The scores of before this change, unchanged.
		in := inputs[0]
		if in.usesV2() {
			s.Problem(w, 400, "invalid_request", "Invalid JSON body")
			return
		}
		sc, err := s.checkScore(r.Context(), k.Team, &in.scoreInput)
		if err != nil {
			s.InputProblem(w, r, err, 400, "invalid_score")
			return
		}
		sc.Source, sc.CreatedBy = "api", "key:"+k.ID
		out, err := s.Store().UpsertScoreV1(r.Context(), sc)
		if err != nil {
			s.EvalProblem(w, r, err)
			return
		}
		corekit.WriteManagedJSON(w, 201, out)
		return
	}
	// A join key on several requests becomes one result on each.
	inputs, origin, fanned, err := s.expandJoinKeys(r.Context(), k.Team, inputs, batch)
	if err != nil {
		s.resultInputProblem(w, r, err)
		return
	}
	sentBatch := batch
	batch = batch || fanned
	// Every result is checked before any is stored: a batch is all or
	// nothing at validation.
	checked := make([]store.EvalScore, 0, len(inputs))
	for i := range inputs {
		in := &inputs[i]
		if in.TeamID != "" && in.TeamID != k.Team {
			s.Problem(w, 403, "team_forbidden", "A key writes results of its own team")
			return
		}
		source := in.Source
		switch source {
		case "":
			source = "api"
		case "api", "feedback":
		default:
			s.Problem(w, 400, "invalid_score", "source must be api or feedback")
			return
		}
		sc, err := s.checkResult(r.Context(), k.Team, source, in)
		if err != nil {
			if sentBatch {
				err = wrapBatchIndex(origin[i], err)
			}
			s.resultInputProblem(w, r, err)
			return
		}
		sc.CreatedBy = "key:" + k.ID
		checked = append(checked, sc)
	}
	out := make([]evaltypes.EvaluationView, 0, len(checked))
	for i, sc := range checked {
		stored, err := s.writeWithReasoning(r.Context(), sc, inputs[i].Reasoning, nil)
		if err != nil {
			s.resultProblem(w, r, err)
			return
		}
		// The writer's reasoning is stored encrypted, never echoed.
		v := evaltypes.EvaluationView{EvalScore: stored}
		if stored.ReasoningRef != "" {
			v.ReasoningState = "stored"
		}
		out = append(out, v)
	}
	if batch {
		corekit.WriteManagedJSON(w, 201, map[string]any{"data": out})
		return
	}
	corekit.WriteManagedJSON(w, 201, out[0])
}

// wrapBatchIndex names the batch item a validation failure is about.
func wrapBatchIndex(i int, err error) error {
	var bad eehooks.EvalInvalidInput
	if errors.As(err, &bad) {
		return invalidf("scores[%d]: %s", i, bad.Msg)
	}
	return err
}

func (s *module) createScoreAdmin(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return
	}
	var in struct {
		scoreInput
		TeamID string `json:"team_id"`
	}
	if !s.DecodeIdentity(w, r, &in) || !s.ScopeWritableTeam(scope, w, in.TeamID) {
		return
	}
	sc, err := s.checkScore(r.Context(), in.TeamID, &in.scoreInput)
	if err != nil {
		s.InputProblem(w, r, err, 400, "invalid_score")
		return
	}
	sc.Source, sc.CreatedBy = "annotation", corekit.ConsoleActor(session)
	out, err := s.writeHumanResult(r.Context(), sc)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 201, out)
}

func (s *module) listScores(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, false)
	if !ok {
		return
	}
	if scope, ok = s.ScopeNarrowed(scope, w, r, session); !ok {
		return
	}
	q := r.URL.Query()
	// A limit outside 1-500 reads 100, as before paging existed.
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit < 1 || limit > 500 {
		limit = 100
	}
	offset := 0
	if raw := q.Get("offset"); raw != "" {
		n, err := strconv.Atoi(raw)
		// A deep offset reads and discards every row before it: bounded.
		if err != nil || n < 0 || n > maxScoreOffset {
			s.Problem(w, 400, "invalid_request", "offset must be from 0 to 100000")
			return
		}
		offset = n
	}
	if evaltypes.ResultsOn(s.Config(r)) {
		// Kept for one minor version as an alias of /evaluations.
		w.Header().Set("Deprecation", "true")
		w.Header().Set("Link", `</api/admin/evaluations>; rel="successor-version"`)
		if s.Base().Spans.AnalyticsStoreEngine() {
			s.listScoresBothEngines(w, r, scope, limit, offset)
			return
		}
	}
	// The team filter is part of both queries, so the total never counts a
	// score the reader may not see.
	f := store.ScoreFilter{All: scope.All, Teams: scope.Teams, Name: q.Get("name"), TargetType: q.Get("target_type"), TargetID: q.Get("target_id"), RunID: q.Get("run_id"), Source: q.Get("source"), Sources: sourceFilter(q.Get("source")), Limit: limit, Offset: offset}
	items, err := s.Store().ListScores(r.Context(), f)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	total, err := s.Store().CountScores(r.Context(), f)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	// The judge fields follow evaluation_tracing and the cost visibility
	// on every read of a score.
	hide := s.judgeFieldHider(r, session)
	for i := range items {
		hide(&items[i])
	}
	// A score written between the two reads can make the page and the
	// count disagree by a row; has_more follows the count.
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": items, "total": total, "offset": offset, "limit": limit, "has_more": offset+len(items) < total})
}

func (s *module) deleteScore(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return
	}
	if err := s.Store().DeleteScore(r.Context(), r.PathValue("id"), scope.All, scope.Teams); err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	// A deleted result is audited like an edited one.
	if !evaltypes.ResultsOn(s.Config(r)) {
		w.WriteHeader(204)
		return
	}
	if err := s.Store().AuditEvaluationDelete(r.Context(), r.PathValue("id"), corekit.ConsoleActor(session), s.RequestID(r)); err != nil {
		s.Log().ErrorContext(r.Context(), "evaluation_delete_audit_failed", "evaluation_id", r.PathValue("id"), "error", err)
	}
	w.WriteHeader(204)
}

// --- datasets ---

func (s *module) listDatasets(w http.ResponseWriter, r *http.Request) {
	_, scope, ok := s.EvalSession(w, r, false)
	if !ok {
		return
	}
	items, err := s.Store().ListDatasets(r.Context(), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	out := map[string]any{"data": items}
	// With experiment_traces: versions, experiments and the
	// last run of the datasets of teams whose plan has it.
	if evaltypes.ExperimentTracesOn(s.Config(r)) {
		ids := []string{}
		for _, d := range items {
			if s.sessionExperimentTraces(r, d.TeamID) {
				ids = append(ids, d.ID)
			}
		}
		if stats, serr := s.Store().DatasetStats(r.Context(), ids, scope.All, scope.Teams); serr != nil {
			s.Log().WarnContext(r.Context(), "dataset_stats_unavailable", "error", serr)
		} else if len(ids) > 0 {
			out["stats"] = stats
		}
	}
	corekit.WriteManagedJSON(w, 200, out)
}

func (s *module) createDataset(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return
	}
	var in store.EvalDataset
	if !s.DecodeIdentity(w, r, &in) || !s.ScopeWritableTeam(scope, w, in.TeamID) {
		return
	}
	if !corekit.ValidName(in.Name, 120) || utf8.RuneCountInString(in.Description) > 1000 {
		s.Problem(w, 400, "invalid_request", "name must be 1-120 characters and description at most 1000")
		return
	}
	for _, schema := range []json.RawMessage{in.InputSchema, in.ExpectedSchema} {
		if len(schema) > 0 && string(schema) != "null" {
			if _, err := compileEvalSchema(schema); err != nil {
				s.Problem(w, 400, "invalid_schema", "Schema outside the supported JSON Schema subset: "+err.Error())
				return
			}
		}
	}
	in.ID = evaltypes.EvalID("ds")
	out, err := s.Store().CreateDataset(r.Context(), in, corekit.ConsoleActor(session), s.RequestID(r))
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 201, out)
}

func (s *module) getDataset(w http.ResponseWriter, r *http.Request) {
	_, scope, ok := s.EvalSession(w, r, false)
	if !ok {
		return
	}
	d, err := s.Store().GetDataset(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	var asOf time.Time
	if raw := r.URL.Query().Get("as_of"); raw != "" {
		if asOf, err = time.Parse(time.RFC3339Nano, raw); err != nil {
			s.Problem(w, 400, "invalid_request", "as_of must be RFC 3339")
			return
		}
	}
	items, err := s.Store().DatasetItems(r.Context(), d.ID, asOf)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"dataset": d, "items": items})
}

func compileEvalSchema(raw json.RawMessage) (*mcpclient.Schema, error) {
	return mcpclient.CompileSchema(context.Background(), raw)
}

func validateEvalValue(schema *mcpclient.Schema, value json.RawMessage) error {
	return schema.Validate(context.Background(), value)
}

// datasetSchemaViolation names the field that breaks the dataset schemas, or
// returns "". The schemas are enforced on write. The validator
// is shared with MCP and its messages name MCP, so only the field is reported.
func datasetSchemaViolation(d store.EvalDataset, input, expected json.RawMessage) string {
	for _, check := range []struct {
		schema json.RawMessage
		value  json.RawMessage
		field  string
	}{{d.InputSchema, input, "input"}, {d.ExpectedSchema, expected, "expected_output"}} {
		if len(check.schema) == 0 || string(check.schema) == "null" || len(check.value) == 0 {
			continue
		}
		schema, err := compileEvalSchema(check.schema)
		if err == nil {
			err = validateEvalValue(schema, check.value)
		}
		if err != nil {
			return check.field
		}
	}
	return ""
}

func (s *module) putDatasetItem(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return
	}
	d, err := s.Store().GetDataset(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err == nil && !scope.All && !corekit.ContainsString(scope.Teams, d.TeamID) {
		err = store.ErrIdentityNotFound
	}
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	itemID := r.PathValue("item")
	if !evaltypes.DatasetItemIDPattern.MatchString(itemID) {
		s.Problem(w, 400, "invalid_request", "item IDs are 1-64 characters: letters, digits, dash, underscore, dot")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	var in struct {
		Input          json.RawMessage `json:"input"`
		ExpectedOutput json.RawMessage `json:"expected_output"`
		Metadata       json.RawMessage `json:"metadata"`
		// Note names the version this write makes.
		Note string `json:"note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.Input) == 0 || string(in.Input) == "null" || utf8.RuneCountInString(in.Note) > 500 {
		s.Problem(w, 400, "invalid_request", "input is required (at most 256 KiB in total) and note is at most 500 characters")
		return
	}
	if field := datasetSchemaViolation(d, in.Input, in.ExpectedOutput); field != "" {
		s.Problem(w, 400, "schema_violation", field+" does not match the dataset schema")
		return
	}
	write := s.datasetWrite(r, session, d.TeamID, "manual", strings.TrimSpace(in.Note))
	written := []store.EvalDatasetItem{{ID: itemID, DatasetID: d.ID, Input: in.Input, ExpectedOutput: in.ExpectedOutput, Metadata: in.Metadata}}
	stampItems(write, written)
	saved, err := s.Store().WriteDatasetItems(r.Context(), d.ID, written, nil, write)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, saved[0])
}

func (s *module) archiveDatasetItem(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return
	}
	d, err := s.Store().GetDataset(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err == nil {
		_, err = s.Store().WriteDatasetItems(r.Context(), d.ID, nil, []string{r.PathValue("item")}, s.datasetWrite(r, session, d.TeamID, "manual", ""))
	}
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	w.WriteHeader(204)
}

// --- evaluators ---

func validateEvaluator(c *config.Config, e store.EvalEvaluator) (evaltypes.EvaluatorOutput, error) {
	if isJSEvaluator(e) {
		return validateJSEvaluator(c, e)
	}
	if len(e.Rule) > 0 && string(e.Rule) != "null" {
		if len(e.Messages) > 0 && string(e.Messages) != "null" || e.Multimodal || e.IncludeReasoning {
			return evaltypes.EvaluatorOutput{}, errors.New("code evaluators take no messages, images or reasoning")
		}
		return validateCodeEvaluator(e)
	}
	var out evaltypes.EvaluatorOutput
	if !corekit.ValidName(e.Name, 80) {
		return out, errors.New("name must be 1-80 characters")
	}
	if utf8.RuneCountInString(e.Prompt) < 10 || utf8.RuneCountInString(e.Prompt) > 20000 {
		return out, errors.New("prompt must be 10-20000 characters")
	}
	vars, err := decodeJudgeVariables(e.Variables)
	if err != nil {
		return out, err
	}
	messages, err := decodeJudgeMessages(e.Messages)
	if err != nil {
		return out, err
	}
	// Variables may appear in the system prompt and few-shot turns too.
	if err := validateJudgeVariables(judgeText(e.Prompt, messages), vars); err != nil {
		return out, err
	}
	// A trace or session evaluator may read its target by path instead:
	// the spans of the trace, the transcript of the session.
	if !promptReadsOutput(e.Prompt, vars) && !promptReadsTarget(e, judgeText(e.Prompt, messages)) {
		return out, errors.New("prompt must read the answer: {{output}} or a variable mapped from output")
	}
	model, decision := false, false
	for _, m := range c.Models {
		if m.ID == e.JudgeModel && !m.Disabled {
			model = m.Supports("chat")
			decision = !model && m.Supports("systemone") && c.Features["systemone_decisions"]
		}
	}
	if !model && !decision {
		return out, errors.New("judge_model must be an enabled chat or decision (systemone) alias")
	}
	if json.Unmarshal(e.Output, &out) != nil {
		return out, errors.New("output must describe the score")
	}
	if decision && out.DataType != "boolean" && out.DataType != "categorical" {
		return out, errors.New("decision models judge boolean or categorical scores")
	}
	if decision && (len(messages) > 0 || e.Multimodal) {
		return out, errors.New("decision models take the prompt alone, without messages or images")
	}
	// The question builder of a decision model.
	if out.Question != "" || len(out.Options) > 0 {
		if !decision {
			return out, errors.New("question and options are for decision models")
		}
		if utf8.RuneCountInString(out.Question) > 1000 || strings.ContainsRune(out.Question, 0) {
			return out, errors.New("question is up to 1000 characters")
		}
		if len(out.Options) > 0 && out.DataType != "categorical" {
			return out, errors.New("options describe the categories of a categorical decision")
		}
		for label, text := range out.Options {
			if !corekit.ContainsString(out.Categories, label) {
				return out, fmt.Errorf("option %q is not one of the categories", label)
			}
			if utf8.RuneCountInString(text) > 300 || strings.ContainsRune(text, 0) {
				return out, errors.New("an option's description is up to 300 characters")
			}
		}
	}
	cfg := store.EvalScoreConfig{DataType: out.DataType, Min: out.Min, Max: out.Max, Categories: out.Categories}
	if out.DataType == "text" {
		return out, errors.New("judges produce numeric, boolean or categorical scores")
	}
	if out.DataType == "numeric" && (out.Min == nil || out.Max == nil) {
		return out, errors.New("numeric judges need min and max")
	}
	if err := validatePass(out); err != nil {
		return out, err
	}
	return out, validateScoreConfig(cfg)
}

func (s *module) listEvaluators(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, false)
	if !ok {
		return
	}
	items, err := s.Store().ListEvaluators(r.Context(), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	// An evaluator always answers with its live configuration, its status
	// and its published version; the figures of live traffic are the
	// teams' whose plan includes evaluators.
	v2 := map[string]bool{}
	for i := range items {
		on, seen := v2[items[i].TeamID]
		if !seen {
			on = s.sessionEvaluators(r, items[i].TeamID)
			v2[items[i].TeamID] = on
		}
		_ = on
		if items[i].Type == store.EvaluatorTypeLLM && s.decisionJudge(items[i].JudgeModel) {
			items[i].Type = store.EvaluatorTypeDecision
		}
	}
	body := map[string]any{"data": items}
	if evaltypes.EvaluatorsOn(s.Config(r)) {
		body["figures"] = s.evaluatorListFigures(r, scope, items, v2)
		// What each published version runs on live traffic: the row itself
		// is the latest definition, which may be a draft ahead of it.
		ids := []string{}
		for _, ev := range items {
			if v2[ev.TeamID] && ev.PublishedVersion != nil {
				ids = append(ids, ev.ID)
			}
		}
		if live, err := s.Store().PublishedConfigurations(r.Context(), ids); err != nil {
			s.Log().WarnContext(r.Context(), "evaluator_published_configuration_unavailable", "request_id", s.RequestID(r), "error", err)
		} else {
			body["live"] = live
		}
	}
	if evaltypes.ResultsOn(s.Config(r)) {
		// Only teams whose plan includes evaluation results.
		if !scope.All && s.Config(r).Features["feature_plan_entitlements"] {
			scope.Teams = s.ScopeWithFeature(r, scope.Teams, evaltypes.EvaluationResultsFlag)
		}
		external, err := s.externalEvaluators(r.Context(), scope)
		if err != nil {
			s.resultProblem(w, r, err)
			return
		}
		body["external"] = external
	}
	if evaltypes.TracingOn(s.Config(r)) {
		// Health and 7-day cost, for the teams whose plan
		// includes evaluation tracing; costs follow the cost visibility.
		kept, shown := []store.EvalEvaluator{}, map[string]bool{}
		for _, ev := range items {
			on, ok := shown[ev.TeamID]
			if !ok {
				on = s.sessionTracing(r, ev.TeamID)
				shown[ev.TeamID] = on
			}
			if on {
				kept = append(kept, ev)
			}
		}
		// Enrichment: a failed read leaves the list without health.
		if health, err := s.evaluatorsHealth(r.Context(), scope.All, scope.Teams, kept, s.EvalCostVisibleTo(r, session)); err != nil {
			s.Log().WarnContext(r.Context(), "evaluator_health_unavailable", "request_id", s.RequestID(r), "error", err)
		} else {
			body["health"] = health
		}
	}
	corekit.WriteManagedJSON(w, 200, body)
}

func (s *module) putEvaluator(w http.ResponseWriter, r *http.Request, id string, created bool) {
	session, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return
	}
	var in store.EvalEvaluator
	if !s.DecodeIdentity(w, r, &in) || !s.ScopeWritableTeam(scope, w, in.TeamID) {
		return
	}
	// The ID names the evaluator in its judge requests
	// (evaluator.<id>.v<version>...), which the ledger reads back by
	// version: letters, digits, _ and - only.
	if !evaltypes.EvaluatorIDPattern.MatchString(id) || id == "draft" || id == "preview" || id == "test" {
		// An evaluator saved under such an ID before the rule keeps being
		// saved; no new one takes it.
		if _, err := s.Store().GetEvaluator(r.Context(), id, scope.All, scope.Teams); err != nil {
			s.Problem(w, 400, "invalid_request", "The evaluator ID is 1-64 letters, digits, _ or -")
			return
		}
	}
	in.ID = id
	// The state of an evaluator is never a field of its definition: a save
	// changes neither its status nor what is published.
	in.Status, in.PausedReason, in.PublishedVersion, in.ManagedBy, in.UpdatedAt, in.UpdatedBy, in.Version = "", "", nil, "", nil, "", 0
	// One model: the definition carries its live configuration, the
	// name is the team's alone, and the save is a draft version with its
	// readable spec. Live traffic keeps the published version.
	if !s.codeEvaluatorAllowed(w, r, in) {
		return
	}
	c := s.Config(r)
	if _, err := s.checkEvaluatorDefinition(c, &in); err != nil {
		s.Problem(w, 400, "invalid_evaluator", err.Error())
		return
	}
	if err := checkPromptPaths(c, in); err != nil {
		s.Problem(w, 400, "invalid_evaluator", err.Error())
		return
	}
	out, err := s.Store().SaveEvaluator(r.Context(), in, store.EvaluatorSave{UniqueName: true, SpecText: s.evaluatorSpecText(c, in)}, corekit.ConsoleActor(session), s.RequestID(r))
	if err != nil {
		s.evaluatorWriteProblem(w, r, err)
		return
	}
	if created {
		corekit.WriteManagedJSON(w, http.StatusCreated, s.evaluatorViewOf(c, out))
		return
	}
	corekit.WriteManagedJSON(w, http.StatusOK, s.evaluatorViewOf(c, out))
}

func (s *module) createEvaluator(w http.ResponseWriter, r *http.Request) {
	s.putEvaluator(w, r, evaltypes.EvalID("ev"), true)
}

func (s *module) updateEvaluator(w http.ResponseWriter, r *http.Request) {
	s.putEvaluator(w, r, r.PathValue("id"), false)
}

func (s *module) deleteEvaluator(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return
	}
	// An evaluator a judge guardrail runs is not deleted; the
	// check is made only on an evaluator the session may delete.
	if ids := guardedBy(s.Config(r), r.PathValue("id")); len(ids) > 0 {
		if _, err := s.Store().GetEvaluator(r.Context(), r.PathValue("id"), scope.All, scope.Teams); err != nil {
			s.evaluatorWriteProblem(w, r, err)
			return
		}
		if s.refuseGuardingEvaluator(w, s.Config(r), r.PathValue("id"), "delete") {
			return
		}
	}
	// Audited, with the evaluator's own event; an evaluator the
	// configuration file declares is not deleted here.
	if err := s.Store().DeleteEvaluatorAudited(r.Context(), r.PathValue("id"), scope.All, scope.Teams, corekit.ConsoleActor(session), s.RequestID(r)); err != nil {
		s.evaluatorWriteProblem(w, r, err)
		return
	}
	s.refreshLiveEvaluators(r.Context())
	w.WriteHeader(204)
}

// testEvaluator runs a judge on one sample before it is saved, so a
// reviewer sees the score.
func (s *module) testEvaluator(w http.ResponseWriter, r *http.Request) {
	_, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return
	}
	var in struct {
		Evaluator store.EvalEvaluator `json:"evaluator"`
		Input     json.RawMessage     `json:"input"`
		Output    string              `json:"output"`
		Expected  json.RawMessage     `json:"expected_output"`
		Metadata  json.RawMessage     `json:"metadata"`
	}
	if !s.DecodeIdentity(w, r, &in) || !s.ScopeWritableTeam(scope, w, in.Evaluator.TeamID) {
		return
	}
	out, err := validateEvaluator(s.Config(r), in.Evaluator)
	if err != nil {
		s.Problem(w, 400, "invalid_evaluator", err.Error())
		return
	}
	// timeout-policy:outbound the evaluator test waits for the judge model's answer; its database steps take their own bounds
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	verdict, err := s.judge(ctx, in.Evaluator, out, judgeSources{Input: in.Input, Output: in.Output, Expected: in.Expected, Metadata: in.Metadata}, "evaltest:"+corekit.RandomHex(6), s.RequestID(r)+".judge")
	if err != nil {
		s.Fail(w, r, 502, "judge_failed", err.Error(), err)
		return
	}
	corekit.WriteManagedJSON(w, 200, verdict)
}

// --- judge ---

type judgeVerdict struct {
	Value       *float64 `json:"value,omitempty"`
	StringValue string   `json:"string_value,omitempty"`
	Explanation string   `json:"explanation"`
	RequestID   string   `json:"request_id"`
	LatencyMS   int64    `json:"latency_ms"`
	// Raw is the judge's reply as it came, for the evaluator editor's
	// test pane; a result never stores it.
	Raw string `json:"-"`
	// Assessment is a code evaluator's own pass or fail; empty
	// means the pass criteria decide.
	Assessment string `json:"assessment,omitempty"`
	// ValueJSON is stored with the result: a decision model's
	// probabilities.
	ValueJSON json.RawMessage `json:"value_json,omitempty"`
	// Logs and Metadata are a code run's console output and metadata, for
	// the test pane only; a result never stores them.
	Logs     []string        `json:"-"`
	Metadata json.RawMessage `json:"-"`
}

// defaultJudgeMaxTokens is a judge's output token limit when its evaluator
// sets none.
const defaultJudgeMaxTokens = 600

func asText(raw json.RawMessage) string {
	var str string
	if json.Unmarshal(raw, &str) == nil {
		return str
	}
	return string(raw)
}

func judgeSchema(out evaltypes.EvaluatorOutput) map[string]any {
	score := map[string]any{"type": "number"}
	switch out.DataType {
	case "numeric":
		score["minimum"], score["maximum"] = *out.Min, *out.Max
	case "boolean":
		score = map[string]any{"type": "boolean"}
	case "categorical":
		score = map[string]any{"type": "string", "enum": out.Categories}
	}
	return map[string]any{"type": "object", "additionalProperties": false, "required": []string{"explanation", "score"}, "properties": map[string]any{"explanation": map[string]any{"type": "string"}, "score": score}}
}

func (s *module) judge(ctx context.Context, ev store.EvalEvaluator, out evaltypes.EvaluatorOutput, src judgeSources, principal, requestID string) (judgeVerdict, error) {
	// The judge's model calls are marked as such in their context: a
	// dataset item ID may contain ".judge.", so the request ID alone never
	// tells a judge call from an item's.
	ctx = evaltypes.WithJudgeCall(ctx)
	if isJSEvaluator(ev) {
		return s.codeVerdict(ctx, ev, out, src)
	}
	if len(ev.Rule) > 0 && string(ev.Rule) != "null" {
		return codeVerdict(ev.Rule, out, src)
	}
	if s.decisionJudge(ev.JudgeModel) {
		return s.decisionVerdict(ctx, ev, out, src, principal, requestID)
	}
	// A definition saved before has no mapping; the built-ins apply.
	vars, _ := decodeJudgeVariables(ev.Variables)
	extra, _ := decodeJudgeMessages(ev.Messages)
	replacer := strings.NewReplacer(judgeReplacements(judgeText(ev.Prompt, extra), vars, src)...)
	prompt := replacer.Replace(ev.Prompt)
	// An evaluator that asked for it reads the model's reasoning after the
	// prompt, labelled, so it is never taken for the answer.
	if ev.IncludeReasoning && src.Reasoning != "" {
		prompt += "\n\nThe model's reasoning before it answered (not part of the answer):\n" + src.Reasoning
	}
	// The explanation comes first (reasoning before the verdict), so it is
	// kept short: a truncated reply would lose the score itself.
	instructions := "Answer only with JSON: a brief explanation of at most three sentences, then the score."
	// A system prompt of the evaluator comes first; the JSON rule stays last
	// in it, so the verdict keeps its shape. Few-shot turns precede the
	// prompt.
	system, turns := instructions, []map[string]string{}
	for _, m := range extra {
		if m.Role == "system" {
			system = replacer.Replace(m.Content) + "\n\n" + instructions
			continue
		}
		turns = append(turns, map[string]string{"role": m.Role, "content": replacer.Replace(m.Content)})
	}
	chat := []any{map[string]string{"role": "system", "content": system}}
	for _, turn := range turns {
		chat = append(chat, turn)
	}
	// A multimodal judge sees the images of the input with the prompt.
	if images := inputImages(src.Input); ev.Multimodal && len(images) > 0 {
		parts := []any{map[string]string{"type": "text", "text": prompt}}
		for _, url := range images {
			parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]string{"url": url}})
		}
		chat = append(chat, map[string]any{"role": "user", "content": parts})
	} else {
		chat = append(chat, map[string]string{"role": "user", "content": prompt})
	}
	// The evaluator's own model parameters, else the judge's
	// defaults: temperature 0 and room for a short explanation.
	temperature, maxTokens := 0.0, defaultJudgeMaxTokens
	if ev.Temperature != nil {
		temperature = *ev.Temperature
	}
	if ev.MaxTokens != nil {
		maxTokens = *ev.MaxTokens
	}
	body, _ := json.Marshal(map[string]any{
		"model":       ev.JudgeModel,
		"temperature": temperature,
		"max_tokens":  maxTokens,
		"messages":    chat,
		"response_format": map[string]any{"type": "json_schema", "json_schema": map[string]any{
			"name": "evaluation", "strict": true, "schema": judgeSchema(out)}},
	})
	caller := &config.Key{ID: principal, Principal: principal, Kind: "service_account", Team: ev.TeamID, AllowedModels: []string{ev.JudgeModel}, Scopes: []string{"route:chat"}}
	// A judge guardrail calls as the request's own caller,
	// narrowed to the judge alias, and makes one attempt: it runs inside
	// the request, under the guardrail's timeout.
	if k, _ := ctx.Value(judgeCallerKey{}).(*config.Key); k != nil {
		caller = k
	}
	attempts := 3
	if n, _ := ctx.Value(judgeAttemptsKey{}).(int); n > 0 {
		attempts = n
	}
	var lastErr error
	// An invalid reply is retried once;
	// rate limits and upstream errors back off. A 499 means this run's
	// context was cancelled: the wait below returns at once.
	for attempt := 0; attempt < attempts; attempt++ {
		started := time.Now()
		rid := requestID + "." + strconv.Itoa(attempt)
		noteJudgeRequest(ctx, rid)
		rec := s.InternalCallRecorder(ctx, "POST", "/v1/chat/completions", body, caller, rid)
		if err := s.judgeBudgetRefusal(ctx, "judge model", rec.Code, rec.Body.Bytes()); err != nil {
			return judgeVerdict{}, err
		}
		if judgeStatusRetried(rec.Code) {
			lastErr = fmt.Errorf("judge model answered %d", rec.Code)
			if attempt+1 == attempts {
				// Nothing follows the last attempt: no backoff to wait out.
				break
			}
			select {
			case <-ctx.Done():
				return judgeVerdict{}, ctx.Err()
			case <-time.After(time.Duration(attempt+1) * 2 * time.Second):
			}
			continue
		}
		if rec.Code != 200 {
			return judgeVerdict{}, judgeStatusError("judge model", rec.Code, evaltypes.ProblemCode(rec.Body.Bytes()))
		}
		content, _, _ := evaltypes.ChatContent(rec.Body.Bytes())
		verdict, err := parseVerdict(content, out)
		if err != nil {
			lastErr = err
			continue
		}
		verdict.RequestID, verdict.LatencyMS, verdict.Raw = rid, time.Since(started).Milliseconds(), content
		return verdict, nil
	}
	return judgeVerdict{}, lastErr
}

// judgeStatusRetried reports whether a judge's answer is retried at once,
// with a short backoff, within one run: a rate limit, a request timeout, an
// upstream failure, or a run cancelled by the worker.
func judgeStatusRetried(code int) bool {
	return code == 429 || code == 408 || code >= 500 || code == corekit.StatusClientClosedRequest
}

// judgeStatusPauses reports whether a judge's answer will not change by
// itself: the judge's credentials or access (401, 403), a model or route
// that does not exist (404), or a request the judge cannot take (400, 405,
// 413, 415, 422). A live evaluator pauses on these, and on nothing else; a
// budget refusal (quota_exceeded) is the other pausing case, decided where
// the quota answers.
func judgeStatusPauses(code int) bool {
	switch code {
	case 400, 401, 403, 404, 405, 413, 415, 422:
		return true
	}
	return false
}

// judgeError is a judge answer that is neither a verdict nor retried at
// once. Callers decide with errors.As on its fields, never on its text:
// the text carries the provider's own error code, which may read as
// anything ("request_refused", "cannot_parse").
type judgeError struct {
	who     string
	status  int
	problem string
	// refused: the answer will not change by itself (a pausing status, or
	// budget); budget: the team's quota or a customer ceiling refused it.
	refused, budget bool
}

func (e *judgeError) Error() string {
	switch {
	case e.budget:
		return e.who + " refused: quota_exceeded"
	case e.refused:
		return fmt.Sprintf("%s refused (%d): %s", e.who, e.status, e.problem)
	}
	return fmt.Sprintf("%s answered %d: %s", e.who, e.status, e.problem)
}

// judgeStatusError is the error of a judge answer that is neither a
// verdict nor retried at once. A pausing status is a refusal (the callers
// read it as "will not heal"); any other 4xx (409, 425, a 402 of the
// provider's billing) is an error the job retries with its own backoff and
// fails after its last attempt, without pausing.
func judgeStatusError(who string, code int, problem string) error {
	return &judgeError{who: who, status: code, problem: problem, refused: judgeStatusPauses(code)}
}

// judgeBudgetRefusal is the budget refusal of a judge call: a customer's
// exhausted ceiling, or a quota that refuses for good, does not lift in
// seconds, so the judgement is refused instead of retried. A judge request
// whose reservation alone is larger than a policy's whole limit (422
// quota_request_exceeds_limit) fits no window at all, so it is always one.
// nil otherwise. The LLM and the decision judge both ask it before any
// retry.
func (s *module) judgeBudgetRefusal(ctx context.Context, who string, code int, body []byte) error {
	problem := corekit.ProblemCodeOf(body)
	if code == 422 && problem == "quota_request_exceeds_limit" {
		return &judgeError{who: who, status: code, problem: problem, refused: true, budget: true}
	}
	customer := s.HasInternalCustomer(ctx)
	final, _ := ctx.Value(quotaRefusesKey{}).(bool)
	if (customer || final) && code == 429 && problem == "quota_exceeded" {
		return &judgeError{who: who, status: code, problem: problem, refused: true, budget: true}
	}
	return nil
}

// judgeRefusal reports whether a judge error will not heal by itself (the
// evaluator or rule pauses) and whether it was the budget.
func judgeRefusal(err error) (refused, budget bool) {
	var je *judgeError
	if errors.As(err, &je) {
		return je.refused, je.budget
	}
	return false, false
}

func parseVerdict(content string, out evaltypes.EvaluatorOutput) (judgeVerdict, error) {
	content = strings.TrimSpace(content)
	content = strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(content, "```json"), "```"), "```")
	var raw struct {
		Explanation string          `json:"explanation"`
		Score       json.RawMessage `json:"score"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(content)), &raw) != nil || len(raw.Score) == 0 {
		return judgeVerdict{}, errors.New("judge reply is not the requested JSON")
	}
	v := judgeVerdict{Explanation: raw.Explanation}
	if utf8.RuneCountInString(v.Explanation) > 2000 {
		v.Explanation = string([]rune(v.Explanation)[:2000])
	}
	switch out.DataType {
	case "numeric":
		var n float64
		if json.Unmarshal(raw.Score, &n) != nil || n < *out.Min || n > *out.Max || math.IsNaN(n) {
			return v, errors.New("judge score outside the declared range")
		}
		v.Value = &n
	case "boolean":
		// Judges commonly answer 1/0 even when asked for a boolean.
		var b bool
		if json.Unmarshal(raw.Score, &b) != nil {
			var n float64
			if json.Unmarshal(raw.Score, &n) != nil || (n != 0 && n != 1) {
				return v, errors.New("judge score is not a boolean")
			}
			b = n == 1
		}
		n := 0.0
		if b {
			n = 1
		}
		v.Value = &n
	case "categorical":
		var c string
		if json.Unmarshal(raw.Score, &c) != nil || !corekit.ContainsString(out.Categories, c) {
			return v, errors.New("judge score is not one of the categories")
		}
		v.StringValue = c
	}
	return v, nil
}

// --- runs ---

func (s *module) listRuns(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, false)
	if !ok {
		return
	}
	if scope, ok = s.ScopeNarrowed(scope, w, r, session); !ok {
		return
	}
	items, err := s.Store().ListRuns(r.Context(), scope.All, scope.Teams, r.URL.Query().Get("dataset_id"))
	if err == nil && s.EvalCostVisibleTo(r, session) {
		ids := make([]string, len(items))
		for i := range items {
			ids[i] = items[i].ID
		}
		// Cost is an extra on the list: a ledger read that fails leaves the
		// runs without it instead of failing the page.
		if costs, _, cerr := s.Store().EvalLedgerCosts(r.Context(), ids); cerr != nil {
			s.Log().Warn("eval_run_cost_unavailable", "error", cerr)
		} else {
			for i := range items {
				if c, ok := costs[items[i].ID]; ok {
					items[i].Cost = &c
				}
			}
			// The task and judge parts.
			ptrs := make([]*store.EvalRun, len(items))
			for i := range items {
				ptrs[i] = &items[i]
			}
			s.attachCostSplit(r, ptrs, nil)
		}
	}
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": items})
}

type runEvaluator struct {
	store.EvalEvaluator
	OutputDef evaltypes.EvaluatorOutput `json:"output_definition"`
	// PerSession judges each session of the run as a whole instead of
	// each item.
	PerSession bool `json:"per_session,omitempty"`
}

func (s *module) createRun(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return
	}
	var in struct {
		Name      string `json:"name"`
		DatasetID string `json:"dataset_id"`
		Model     string `json:"model"`
		PromptID  string `json:"prompt_id"`
		// PromptRevision runs one stored revision of the prompt instead of
		// its publication (prompt_tracking): Run experiment
		// from a revision of the prompt page.
		PromptRevision int      `json:"prompt_revision"`
		EvaluatorIDs   []string `json:"evaluator_ids"`
		// DatasetAsOf runs an older version of the dataset
		// (experiment_traces): an instant of its version history.
		DatasetAsOf string `json:"dataset_as_of"`
		// DryRun checks the run before it starts: which items
		// render with the prompt and what the judges should cost.
		DryRun bool `json:"dry_run"`
		// Trials runs each item 1-10 times; an item's
		// metadata.trials overrides it.
		Trials int `json:"trials"`
		// SessionEvaluatorIDs judge each session of the run as a whole:
		// items carrying metadata.session_id.
		SessionEvaluatorIDs []string `json:"session_evaluator_ids"`
		// RemoteEndpointID makes the team's endpoint execute the items
		// (remote_experiments) instead of a model.
		RemoteEndpointID string `json:"remote_endpoint_id"`
		// Sessions runs the items carrying metadata.session_id as
		// conversations; session_evaluator_ids imply it.
		Sessions bool `json:"sessions"`
		// Simulation makes each item a scenario played by a simulated
		// user against the run's model (agent_simulation).
		Simulation *eehooks.SimulationConfig `json:"simulation"`
		// Customer charges the run's model calls to a customer
		// of the dataset's team.
		Customer *struct {
			Org    string `json:"org"`
			Team   string `json:"team"`
			Member string `json:"member"`
		} `json:"customer"`
	}
	if !s.DecodeIdentity(w, r, &in) {
		return
	}
	d, err := s.Store().GetDataset(r.Context(), in.DatasetID, scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	if !s.ScopeWritableTeam(scope, w, d.TeamID) {
		return
	}
	traced := s.sessionExperimentTraces(r, d.TeamID)
	if traced && strings.TrimSpace(in.Name) == "" {
		// A readable default name: the dataset and the instant.
		in.Name = corekit.BoundText(d.Name, 90) + " · " + time.Now().UTC().Format("2006-01-02 15:04:05")
	}
	var pinned time.Time
	if in.DryRun && !traced {
		s.Problem(w, 400, "invalid_request", "dry_run needs experiment_traces")
		return
	}
	if in.DatasetAsOf != "" {
		at, ok := parseInstant(in.DatasetAsOf)
		if !traced || !ok || at.After(time.Now()) {
			s.Problem(w, 400, "invalid_request", "dataset_as_of is a past instant (RFC 3339) of the dataset's history and needs experiment_traces")
			return
		}
		pinned = at
	}
	if !corekit.ValidName(in.Name, 120) || len(in.EvaluatorIDs) > 10 {
		s.Problem(w, 400, "invalid_request", "name must be 1-120 characters, with at most 10 evaluators")
		return
	}
	c := s.Config(r)
	if (in.Trials != 0 || in.Sessions || len(in.SessionEvaluatorIDs) > 0) && !traced {
		s.Problem(w, 400, "invalid_request", "trials and session_evaluator_ids need experiment_traces")
		return
	}
	if in.Trials < 0 || in.Trials > maxRunTrials || len(in.SessionEvaluatorIDs) > 10 {
		s.Problem(w, 400, "invalid_request", "trials is 1-10 and session_evaluator_ids at most 10")
		return
	}
	var remote *store.RemoteEndpoint
	if in.RemoteEndpointID != "" && (len(in.SessionEvaluatorIDs) > 0 || in.Sessions) {
		s.Problem(w, 400, "invalid_request", "a remote run sends items to its endpoint independently; sessions and session_evaluator_ids are for model runs")
		return
	}
	if in.RemoteEndpointID != "" {
		ep, ok := s.remoteEndpointForRun(w, r, scope, d.TeamID, in.RemoteEndpointID, in.PromptID)
		if !ok {
			return
		}
		remote = &ep
		in.Model = "remote:" + ep.Name
	}
	chat := remote != nil
	for _, m := range c.Models {
		chat = chat || (m.ID == in.Model && !m.Disabled && m.Supports("chat"))
	}
	if !chat {
		s.Problem(w, 400, "invalid_request", "model must be an enabled chat alias")
		return
	}
	revision := 0
	switch {
	case in.PromptRevision != 0 && (in.PromptID == "" || !evaltypes.PromptTrackingOn(c)):
		s.Problem(w, 400, "invalid_request", "prompt_revision needs prompt_id and the prompt_tracking feature")
		return
	case in.PromptRevision < 0 || in.PromptRevision > config.MaxPromptRevisions:
		s.Problem(w, 400, "invalid_request", "prompt_revision must be a revision from 1 to 100")
		return
	case in.PromptRevision > 0:
		// A stored revision of a prompt the dataset's team owns, read as
		// the run will read it when it executes, in a team whose plan
		// includes prompt_tracking.
		if entitled, err := s.PromptTrackingEntitled(r.Context(), c, d.TeamID); err != nil {
			s.Fail(w, r, 503, "entitlement_unavailable", "Feature plan lookup unavailable", err)
			return
		} else if !entitled {
			s.Problem(w, 403, "entitlement_forbidden", "The team's plan does not include prompt tracking")
			return
		}
		p, rev, err := s.teamPrompt(r.Context(), c, d.TeamID, in.PromptID, in.PromptRevision)
		if err != nil || p.Disabled || rev != in.PromptRevision {
			s.Problem(w, 400, "invalid_request", "prompt revision not available for this team")
			return
		}
		revision = rev
	case in.PromptID != "":
		_, rev, err := s.teamPrompt(r.Context(), c, d.TeamID, in.PromptID, 0)
		if err != nil {
			s.Problem(w, 400, "invalid_request", err.Error())
			return
		}
		revision = rev
	}
	snapshot := []runEvaluator{}
	perSession := map[string]bool{}
	ids := append([]string{}, in.EvaluatorIDs...)
	for _, id := range in.SessionEvaluatorIDs {
		perSession[id] = true
		if !corekit.ContainsString(ids, id) {
			ids = append(ids, id)
		}
	}
	for _, id := range ids {
		ev, err := s.Store().GetEvaluator(r.Context(), id, scope.All, scope.Teams)
		if err == nil && ev.TeamID != d.TeamID {
			err = store.ErrIdentityNotFound
		}
		if err != nil {
			s.EvalProblem(w, r, err)
			return
		}
		out, err := validateEvaluator(c, ev)
		if err != nil {
			s.Problem(w, 400, "invalid_evaluator", ev.Name+": "+err.Error())
			return
		}
		if isJSEvaluator(ev) && !s.sessionCodeEvaluators(r, ev.TeamID) {
			s.Problem(w, 400, "invalid_evaluator", ev.Name+": the team's plan does not include code_evaluators")
			return
		}
		// An experiment judges a dataset item, which has no span, trace or
		// session behind it for a path to read.
		messages, _ := decodeJudgeMessages(ev.Messages)
		if paths := pathVariables(judgeText(ev.Prompt, messages)); len(paths) > 0 {
			s.Problem(w, 400, "invalid_evaluator", ev.Name+": the prompt reads {{"+paths[0]+"}}, which exists on live traffic only; an experiment judges dataset items")
			return
		}
		snapshot = append(snapshot, runEvaluator{EvalEvaluator: ev, OutputDef: out, PerSession: perSession[id] && !corekit.ContainsString(in.EvaluatorIDs, id)})
		if perSession[id] && corekit.ContainsString(in.EvaluatorIDs, id) {
			// One evaluator per item and per session: a second snapshot
			// of it judges the sessions.
			copyEv := runEvaluator{EvalEvaluator: ev, OutputDef: out, PerSession: true}
			copyEv.ID = ev.ID + ".session"
			snapshot = append(snapshot, copyEv)
		}
	}
	var items []store.EvalDatasetItem
	var asOf time.Time
	if pinned.IsZero() {
		items, asOf, err = s.Store().DatasetSnapshot(r.Context(), d.ID)
	} else {
		items, err = s.Store().DatasetItems(r.Context(), d.ID, pinned)
		asOf = pinned
	}
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	if len(items) == 0 || len(items) > 2000 {
		s.Problem(w, 400, "invalid_request", "the dataset needs 1-2000 items")
		return
	}
	trials, sessions := 1, false
	if traced {
		var err error
		if items, trials, sessions, err = expandRunItems(items, in.Trials, in.Sessions || len(in.SessionEvaluatorIDs) > 0); err != nil {
			s.InputProblem(w, r, err, 400, "invalid_request")
			return
		}
	}
	if len(in.SessionEvaluatorIDs) > 0 && !sessions {
		s.Problem(w, 400, "invalid_request", "session_evaluator_ids need items with metadata.session_id")
		return
	}
	var runMeta json.RawMessage
	if in.Simulation != nil {
		// A simulation run: its items are scenarios, each one
		// conversation judged as a whole by the run's evaluators.
		if eehooks.Simulation == nil || !eehooks.Simulation.SessionAllowed(s, r, d.TeamID) {
			s.Problem(w, 400, "invalid_request", "simulation needs agent_simulation, experiment_traces and session_tracking for the team")
			return
		}
		if in.Sessions || sessions || len(in.SessionEvaluatorIDs) > 0 {
			s.Problem(w, 400, "invalid_request", "a simulation run judges each conversation with evaluator_ids; it takes no sessions or session_evaluator_ids")
			return
		}
		if in.DryRun {
			// The precheck renders items as one model call each; a
			// scenario is checked here instead, when the run is created.
			s.Problem(w, 400, "invalid_request", "dry_run does not apply to a simulation run: its scenarios are checked when the run is created")
			return
		}
		if remote != nil && remote.Mode != "sync" {
			s.Problem(w, 400, "invalid_request", "a simulation's agent endpoint answers each turn: it must be a sync endpoint")
			return
		}
		if err := eehooks.Simulation.Check(c, in.Simulation, items); err != nil {
			s.Problem(w, 400, "invalid_request", err.Error())
			return
		}
		runMeta, _ = json.Marshal(map[string]any{"simulation": in.Simulation})
	}
	if in.DryRun {
		s.experimentPrecheck(w, r, c, d.TeamID, in.PromptID, revision, items, snapshot)
		return
	}
	var customer store.CustomerIdentity
	if in.Customer != nil {
		var ok bool
		if customer, ok = s.EvalRunCustomer(w, r, d.TeamID, store.CustomerIdentity{Org: in.Customer.Org, Team: in.Customer.Team, Member: in.Customer.Member}); !ok {
			return
		}
	}
	evaluators, _ := json.Marshal(snapshot)
	runOrganization, orgErr := s.RecordedOrganization(r.Context(), d.TeamID)
	if orgErr != nil {
		s.EvalProblem(w, r, orgErr)
		return
	}
	newRun := store.EvalRun{ID: evaltypes.EvalID("run"), TeamID: d.TeamID, OrganizationID: runOrganization, Name: in.Name, DatasetID: d.ID, DatasetAsOf: asOf, Model: in.Model, PromptID: in.PromptID, PromptRevision: revision, Evaluators: evaluators, CreatedBy: corekit.ConsoleActor(session), CustomerOrg: customer.Org, CustomerTeam: customer.Team, CustomerMember: customer.Member, Traced: traced, Trials: trials, Sessions: sessions, Metadata: runMeta}
	token := ""
	if remote != nil {
		newRun.RemoteEndpointID, newRun.RemoteSnapshot = remote.ID, store.RemoteSnapshotJSON(*remote)
		if remote.Mode == "callback" {
			token = "rrt_" + corekit.RandomHex(24)
			newRun.RunTokenHash = runTokenHash(token)
		}
	}
	run, err := s.Store().CreateRun(r.Context(), newRun, items, corekit.ConsoleActor(session), s.RequestID(r))
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	s.startRun(run.ID)
	if token != "" {
		// The run's callback token, shown once: the endpoint posts its
		// outputs back with it.
		w.Header().Set("Cache-Control", "no-store")
		corekit.WriteManagedJSON(w, 201, struct {
			store.EvalRun
			RunToken string `json:"run_token"`
		}{run, token})
		return
	}
	corekit.WriteManagedJSON(w, 201, run)
}

// teamPrompt returns a team prompt at revision (0: the published revision,
// else the current one). Runs record the revision so a resume or a rerun
// renders exactly the same template.
func (s *module) teamPrompt(ctx context.Context, c *config.Config, team, id string, revision int) (config.PromptDefinition, int, error) {
	access := store.PromptProfileAccess{JSONSchema: c.Features["prompt_json_schema"], Published: true}
	if c.Features["feature_plan_entitlements"] {
		policy := c.EntitlementPolicy()
		access.Entitlements = &policy
	}
	state, version, err := s.Store().PromptDetail(ctx, id, team, revision, access)
	if err == nil {
		if state.Team != team || state.Disabled || state.Deleted {
			return config.PromptDefinition{}, 0, errors.New("prompt not found for this team")
		}
		return version.Prompt, version.Revision, nil
	}
	if errors.Is(err, store.ErrPromptProfileDisabled) || errors.Is(err, store.ErrPromptEntitlement) {
		return config.PromptDefinition{}, 0, err
	}
	for _, p := range c.Prompts {
		if p.ID == id && p.Team == team && !p.Disabled {
			if p.SchemaProfile == config.PromptJSONSchemaProfile {
				if e := s.Store().CheckPromptProfileAccess(ctx, p, access); e != nil {
					return config.PromptDefinition{}, 0, e
				}
			}
			return p, 0, nil
		}
	}
	return config.PromptDefinition{}, 0, errors.New("prompt not found for this team")
}

func (s *module) getRun(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, false)
	if !ok {
		return
	}
	run, err := s.Store().GetRun(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	items, err := s.Store().RunItems(r.Context(), run.ID)
	s.hideRunItemJudgeFields(r, session, items)
	if err == nil && s.EvalCostVisibleTo(r, session) {
		// Same as the list: a failed ledger read drops the cost, not the run.
		if runCosts, itemCosts, cerr := s.Store().EvalLedgerCosts(r.Context(), []string{run.ID}); cerr != nil {
			s.Log().Warn("eval_run_cost_unavailable", "run_id", run.ID, "error", cerr)
		} else {
			if c, ok := runCosts[run.ID]; ok {
				run.Cost = &c
			}
			for i := range items {
				if c, ok := itemCosts[run.ID][items[i].ItemID]; ok {
					items[i].Cost = &c
				}
			}
			s.attachCostSplit(r, []*store.EvalRun{&run}, map[string][]store.EvalRunItem{run.ID: items})
		}
	}
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	out := map[string]any{"run": run, "items": items}
	if sim := runSimulation(run); sim != nil && eehooks.Simulation != nil {
		// The simulator check: how the conversations ended.
		out["simulation"] = map[string]any{"config": sim, "ends": eehooks.Simulation.Ends(items)}
	}
	corekit.WriteManagedJSON(w, 200, out)
}

func (s *module) cancelRun(w http.ResponseWriter, r *http.Request) {
	_, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return
	}
	run, err := s.Store().GetRun(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	if !scope.All && !corekit.ContainsString(scope.Teams, run.TeamID) {
		s.EvalProblem(w, r, store.ErrIdentityNotFound)
		return
	}
	// As for batches: the state first, which also stops a worker on another
	// replica at its next lease renewal.
	changed, err := s.Store().SetRunStatusChanged(r.Context(), run.ID, "canceled", "")
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	s.CancelLocalWork(run.ID)
	if changed {
		// Only the call that ended the run reports it.
		s.experimentFinished(r.Context(), run.ID)
	}
	w.WriteHeader(204)
}

// compareRuns counts, per score name, items that improved or regressed
// against a baseline run on the same dataset.
func (s *module) compareRuns(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, false)
	if !ok {
		return
	}
	run, err := s.Store().GetRun(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	base, err := s.Store().GetRun(r.Context(), r.PathValue("base"), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	if base.DatasetID != run.DatasetID {
		s.Problem(w, 400, "invalid_request", "runs must use the same dataset")
		return
	}
	runItems, err := s.Store().RunItems(r.Context(), run.ID)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	baseItems, err := s.Store().RunItems(r.Context(), base.ID)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	s.hideRunItemJudgeFields(r, session, runItems)
	s.hideRunItemJudgeFields(r, session, baseItems)
	now, before := scoresByItem(runItems), scoresByItem(baseItems)
	totals := map[string]*scoreTally{}
	type row struct {
		ItemID string                     `json:"item_id"`
		Delta  map[string]*float64        `json:"delta"`
		Base   map[string]store.EvalScore `json:"base"`
		Run    map[string]store.EvalScore `json:"run"`
	}
	rows := []row{}
	for item, scores := range now {
		previous, ok := before[item]
		if !ok {
			continue
		}
		rw := row{ItemID: item, Delta: map[string]*float64{}, Base: previous, Run: scores}
		for name, sc := range scores {
			old, ok := previous[name]
			if !ok {
				continue
			}
			t := totals[name]
			if t == nil {
				t = &scoreTally{}
				totals[name] = t
			}
			delta, changed := scoreDelta(sc, old)
			if delta != nil {
				rw.Delta[name] = delta
			}
			t.add(delta, changed)
		}
		rows = append(rows, rw)
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"run": run, "base": base, "summary": totals, "items": rows})
}

// --- runner ---

// evalRunWork is an evaluation run as the lease runner sees it.
func (s *module) evalRunWork() eehooks.LeasedWork {
	return eehooks.LeasedWork{Kind: "eval_run", Claim: s.Store().ClaimEvalRun, Renew: s.Store().RenewEvalRunLease, Release: s.Store().ReleaseEvalRunLease, Execute: s.executeRun,
		Fail: func(ctx context.Context, id, reason string) error {
			changed, err := s.Store().SetRunStatusChanged(ctx, id, "failed", reason)
			if err == nil && changed {
				s.experimentFinished(ctx, id)
			}
			return err
		}}
}

// startRun executes a run in the background under its lease; a restart or
// another replica resumes it from the items still pending.
func (s *module) startRun(id string) { s.StartWork(s.evalRunWork(), id, false) }

// ResumeEvalRuns claims queued or running runs whose lease is free or
// expired and runs them; the eval worker calls it periodically.
func (s *module) ResumeEvalRuns(ctx context.Context) {
	if s.Store() == nil || !s.Running().Features["evals"] {
		return
	}
	s.ResumeWork(ctx, s.evalRunWork(), s.Store().ClaimEvalRuns)
	if evaltypes.ExperimentTracesOn(s.Running()) {
		s.ResumeWork(ctx, s.runEvaluationWork(), s.Store().ClaimRunEvaluations)
	}
}

func (s *module) executeRun(ctx context.Context, id string) error {
	run, err := s.Store().GetRun(ctx, id, true, nil)
	if err != nil {
		return err
	}
	var evaluators []runEvaluator
	if err := json.Unmarshal(run.Evaluators, &evaluators); err != nil {
		return errors.New("run evaluators are unreadable")
	}
	var prompt *config.PromptDefinition
	if run.PromptID != "" {
		p, _, err := s.teamPrompt(ctx, s.Running(), run.TeamID, run.PromptID, run.PromptRevision)
		if err != nil {
			return err
		}
		prompt = &p
	}
	if err := s.Store().SetRunStatus(ctx, id, "running", ""); err != nil {
		return err
	}
	sim := runSimulation(run)
	if run.RemoteEndpointID != "" && sim == nil {
		return s.executeRemoteRun(ctx, run, evaluators)
	}
	if run.RemoteEndpointID != "" {
		// A simulation whose agent under test is the team's endpoint.
		target, err := s.remoteRunTarget(ctx, run)
		if err != nil {
			return err
		}
		defer target.client.CloseIdleConnections()
		ctx = withSimulationRemote(ctx, target)
	}
	all, err := s.Store().RunItems(ctx, id)
	if err != nil {
		return err
	}
	itemEvaluators, sessionEvaluators := splitSessionEvaluators(evaluators)
	judged := map[string]bool{}
	if len(sessionEvaluators) > 0 {
		results, err := s.Store().RunSessionResults(ctx, id)
		if err != nil {
			return err
		}
		for _, res := range results {
			judged[strings.TrimPrefix(res.TargetID, "exp:"+id+":")] = true
		}
	}
	units := runUnits(all, judged, len(sessionEvaluators) > 0)
	caller := &config.Key{ID: "eval:" + run.ID, Principal: "eval:" + run.ID, Kind: "service_account", Team: run.TeamID, AllowedModels: []string{run.Model}, Scopes: []string{"route:chat"}}
	workers := 2
	if sim != nil {
		// The simulated user is a model of its own, and the simulation sets
		// how many conversations run at once.
		caller.AllowedModels = append(caller.AllowedModels, sim.UserModel)
		workers = max(sim.Concurrency, 1)
		ctx = s.WithSimulationSpend(ctx)
	}
	// A suite run judges each item with the suite's assertions and the
	// item's own.
	var suiteJudges func(runItem string) map[string]bool
	if run.SuiteID != "" {
		if eehooks.SuiteRunJudges == nil {
			return errors.New("regression suites are not in this build")
		}
		if suiteJudges, err = eehooks.SuiteRunJudges(ctx, s, run.ID); err != nil {
			return err
		}
	}
	work := make(chan runUnit)
	var wg sync.WaitGroup
	var unsaved atomic.Bool
	var interrupted atomic.Bool
	// Two items at a time (a simulation's concurrency): the gateway's own
	// admission limits still apply.
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func() {
			defer corekit.RecoverWorker(s.Log(), "executeRun")
			defer wg.Done()
			for unit := range work {
				// A unit handed over while the drain began is not sent.
				if s.Stopping() {
					interrupted.Store(true)
					continue
				}
				// A session's items run in order as one conversation,
				// each call carrying the turns before it.
				uctx := ctx
				if unit.session != "" {
					uctx = withSessionTurns(ctx, unit.turns(run.ID, prompt))
				}
				// A session is judged once every one of its items ran in
				// this unit (or before it).
				whole := true
				for _, item := range unit.pending {
					if s.Stopping() || ctx.Err() != nil {
						interrupted.Store(true)
						whole = false
						break
					}
					evs := itemEvaluators
					if suiteJudges != nil {
						// Of the run's evaluators, those that judge this item.
						want := suiteJudges(item.ItemID)
						evs = []runEvaluator{}
						for _, ev := range evaluators {
							if want[ev.ID] {
								evs = append(evs, ev)
							}
						}
					}
					if s.executeRunItem(uctx, run, prompt, evs, caller, item) != nil {
						unsaved.Store(true)
						whole = false
					}
				}
				if unit.session != "" && len(sessionEvaluators) > 0 && whole {
					s.judgeRunSession(ctx, run, prompt, sessionEvaluators, unit.session)
				}
			}
		}()
	}
	for _, unit := range units {
		// Draining: units already sent finish; the rest stays pending.
		if s.Stopping() {
			interrupted.Store(true)
			break
		}
		if !s.WaitWhilePanicked(ctx) {
			break
		}
		select {
		case work <- unit:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
	}
	close(work)
	wg.Wait()
	if ctx.Err() != nil {
		return nil
	}
	if interrupted.Load() || unsaved.Load() {
		return evaltypes.ErrWorkInterrupted
	}
	changed, err := s.Store().SetRunStatusChanged(context.WithoutCancel(ctx), id, "completed", "")
	if err != nil {
		return err
	}
	if changed {
		s.experimentFinished(ctx, id)
	}
	return nil
}

// runMessages builds the chat messages of an item: the team prompt rendered
// with the item's variables, or the item's own messages or text.
func runMessages(prompt *config.PromptDefinition, input json.RawMessage) ([]map[string]string, error) {
	if prompt != nil {
		rendered, err := config.RenderPromptJSON(*prompt, input)
		if err != nil {
			return nil, err
		}
		out := make([]map[string]string, 0, len(rendered))
		for _, m := range rendered {
			out = append(out, map[string]string{"role": m.Role, "content": m.Content})
		}
		return out, nil
	}
	var text string
	if json.Unmarshal(input, &text) == nil && text != "" {
		return []map[string]string{{"role": "user", "content": text}}, nil
	}
	var wrapped struct {
		Messages []map[string]string `json:"messages"`
	}
	if json.Unmarshal(input, &wrapped) == nil && len(wrapped.Messages) > 0 {
		return wrapped.Messages, nil
	}
	return nil, errors.New("input must be text, {\"messages\": [...]} or prompt variables")
}

// evalCustomerMaxOutputTokens bounds the answer of a run's model call when
// the run is charged to a customer, so its budget reservation is bounded.
const evalCustomerMaxOutputTokens = 4096

// executeRunItem runs one dataset item and its evaluators. It returns an
// error only when the result could not be stored: the item then stays
// pending, resumable.
func (s *module) executeRunItem(ctx context.Context, run store.EvalRun, prompt *config.PromptDefinition, evaluators []runEvaluator, caller *config.Key, item store.EvalRunItem) error {
	result := store.EvalRunItem{RunID: run.ID, ItemID: item.ItemID, Status: "failed"}
	finish := func() error {
		if err := s.PersistResult(ctx, func(ctx context.Context) error { return s.Store().FinishRunItem(ctx, result) }); err != nil {
			s.Log().ErrorContext(ctx, "eval_run_item_result_not_stored", "run", run.ID, "item", item.ItemID, "request_id", result.RequestID, "status", result.Status, "error", err)
			return err
		}
		return nil
	}
	sim := runSimulation(run)
	messages, err := runMessages(prompt, item.Input)
	if err != nil && sim == nil {
		// Never send an unrendered template: the item fails before any call.
		result.Error = err.Error()
		return finish()
	}
	// A session's item continues its conversation.
	turns := sessionTurnsOf(ctx)
	sessionHeaders := []string{}
	if turns != nil {
		messages = turns.with(messages)
		sessionHeaders = []string{corekit.SessionHeader, turns.header}
	}
	call := map[string]any{"model": run.Model, "messages": messages}
	if run.CustomerOrg != "" {
		// Customer traffic is budgeted: its reservation needs an explicit
		// output bound, as every budgeted request does.
		call["max_completion_tokens"] = evalCustomerMaxOutputTokens
	}
	body, _ := json.Marshal(call)
	requestID := "eval." + run.ID + "." + item.ItemID
	started := time.Now()
	// The model call is charged to the run's customer.
	callCtx := s.WithInternalCustomer(ctx, run.TeamID, store.CustomerIdentity{Org: run.CustomerOrg, Team: run.CustomerTeam, Member: run.CustomerMember}, "")
	itemCtx := callCtx
	if run.Traced {
		// The item's request span carries the join key to its run item
		// and the traceparent of a CI that started the run.
		itemCtx = s.WithExperimentItem(callCtx, experimentMark(run, item))
	}
	// The judges read the item's input, or a simulation's whole transcript.
	judgeInput := item.Input
	answeredTrace := ""
	if sim != nil {
		// A simulated conversation instead of one call.
		if eehooks.Simulation == nil {
			result.Error = "agent simulation is not in this build"
			return finish()
		}
		var ok bool
		judgeInput, ok = eehooks.Simulation.Converse(ctx, itemCtx, s, run, prompt, sim, caller, item, requestID, &result)
		if ctx.Err() != nil {
			return nil
		}
		if !ok {
			return finish()
		}
		answeredTrace = result.TraceID
	} else {
		rec := s.InternalCallRecorder(itemCtx, "POST", "/v1/chat/completions", body, caller, requestID, sessionHeaders...)
		result.LatencyMS, result.RequestID = time.Since(started).Milliseconds(), requestID
		// The item's trace and request span, from the answer's traceparent.
		var answeredSpan string
		answeredTrace, answeredSpan, _, _ = telemetry.ParseTraceparent(rec.Header().Get("Traceparent"))
		if run.Traced && answeredSpan != "" {
			result.TraceID, result.SpanID = answeredTrace, answeredSpan
		}
		if ctx.Err() != nil {
			return nil
		}
		if rec.Code != 200 {
			result.Error = fmt.Sprintf("model answered %d: %s", rec.Code, evaltypes.ProblemCode(rec.Body.Bytes()))
			return finish()
		}
		result.Output, result.InputTokens, result.OutputTokens = evaltypes.ChatContent(rec.Body.Bytes())
		if turns != nil {
			turns.add(messages, result.Output)
		}
	}
	result.Status = "completed"
	// The item's own span may still be in the span writer's queue when
	// its first judge finishes: it is waited for once per item.
	spanWait := 2 * time.Second
	itemTrace, itemSpan := "", ""
	// A trace the span store's sampling drops is not waited for.
	for _, ev := range evaluators {
		// Judge calls are charged to the run's customer too: reserved and
		// settled on the same ledger, refused when its budget is exhausted.
		// With evaluation_tracing the judge runs in its own trace, linked
		// to the item's request.
		var judgeCtx context.Context
		var judged *judgeRun
		if result.SpanID != "" {
			// A traced run: the judge is a span of the item's trace.
			judgeCtx, judged = s.startNestedJudgeRun(callCtx, run.TeamID, "eval:"+run.ID, result.TraceID, result.SpanID)
		} else {
			judgeCtx, judged = s.startJudgeRun(callCtx, run.TeamID, "eval:"+run.ID)
		}
		verdict, err := s.judge(judgeCtx, ev.EvalEvaluator, ev.OutputDef, judgeSources{Input: judgeInput, Output: result.Output, Expected: item.Expected, Metadata: item.Metadata}, "eval:"+run.ID, requestID+".judge."+ev.ID)
		s.finishJudgeRun(ctx, judged)
		// A failed plan lookup makes the write below fail and retry.
		results, _ := s.teamResultsOn(ctx, run.TeamID)
		if err != nil {
			s.Log().WarnContext(ctx, "eval_judge_failed", "run", run.ID, "item", item.ItemID, "evaluator", ev.ID, "error", err)
			if !results {
				continue
			}
		}
		score := runItemScore(run, item.ItemID, ev, verdict)
		failedReason := ""
		if results {
			// An evaluation result: a failed judgement is an
			// error result, visible and left out of every figure.
			if err != nil {
				status, reason := judgeFailureReason(err)
				applyFailure(&score, ev.EvalEvaluator, ev.OutputDef, status, reason, err.Error())
				failedReason = reason
			} else {
				applyVerdict(&score, ev.EvalEvaluator, ev.OutputDef, verdict)
			}
			judged.stamp(&score)
		}
		if result.SpanID != "" {
			score.TraceID, score.SpanID = result.TraceID, result.SpanID
		}
		stored := score
		if err := s.PersistResult(ctx, func(ctx context.Context) error {
			out, err := s.writeJudgeResult(ctx, score, nil)
			if err == nil {
				stored = out
			}
			return err
		}); err != nil {
			s.Log().ErrorContext(ctx, "eval_score_failed", "run", run.ID, "item", item.ItemID, "evaluator", ev.ID, "error", err)
		}
		if failedReason != "" {
			s.alertEvaluatorHealth(ctx, s.Running(), ev.EvalEvaluator, "degraded", failedReason)
		}
		if judged != nil && result.SpanID != "" {
			stored.TraceID, stored.SpanID = result.TraceID, result.SpanID
			s.recordJudgeSpan(ctx, judged, ev.EvalEvaluator, stored, "evaluation")
		} else if judged != nil {
			if itemSpan != "" && (stored.TraceID == "" || stored.TraceID == itemTrace) {
				stored.TraceID, stored.SpanID = itemTrace, itemSpan
			} else {
				if stored.TraceID == "" {
					stored.TraceID = answeredTrace
				}
				s.resolveJudgedSpan(ctx, &stored, spanWait)
				itemTrace, itemSpan, spanWait = stored.TraceID, stored.SpanID, 0
			}
			s.recordJudgeSpan(ctx, judged, ev.EvalEvaluator, stored, "evaluation")
		}
	}
	return finish()
}

// runItemScore is the result of an evaluator on a run item. Its ID is
// deterministic: judging the item again with the evaluator (a resumed run,
// a run evaluation) updates it, never duplicates it.
func runItemScore(run store.EvalRun, itemID string, ev runEvaluator, verdict judgeVerdict) store.EvalScore {
	sum := sha256.Sum256([]byte(run.ID + "\x00" + itemID + "\x00" + ev.ID))
	meta, _ := json.Marshal(map[string]any{"evaluator_id": ev.ID, "evaluator_version": ev.Version, "judge_request_id": verdict.RequestID})
	return store.EvalScore{ID: "eval_" + hex.EncodeToString(sum[:12]), TeamID: run.TeamID, Name: ev.Name, DataType: ev.OutputDef.DataType, Value: verdict.Value, StringVal: verdict.StringValue, Comment: verdict.Explanation, Source: "eval", TargetType: "run_item", TargetID: run.ID + "/" + itemID, RunID: run.ID, Metadata: meta, CreatedBy: "evaluator:" + ev.ID}
}
