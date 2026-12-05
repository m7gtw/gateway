package evals

import (
	"context"
	"errors"
	"hash/fnv"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/clickhousestore"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Where evaluation results live. They follow the span engine, so the
// analytics store holds them whenever it is configured: with spans.engine database
// every result is in PostgreSQL; with spans.engine analytics_store the
// automated telemetry results (sources llm, code, api and feedback on a
// span, trace or session) are written straight to the analytics store,
// while human results and experiment results stay in PostgreSQL, because
// other features join on them in SQL there (annotated-trace retention,
// review queues, corrections, experiment runs and their aggregates), as
// the design keeps in the database what other features join on. A result
// written before a switch stays where it was written and is still read
// and edited there; every read answers from both engines, each result
// once.

// resultInAnalyticsStore reports whether a stamped result belongs in the
// analytics store.
func (s *module) resultInAnalyticsStore(sc store.EvalScore) bool {
	// An experiment's results stay with its run in the database, its
	// per-session results included.
	if !s.Base().Spans.AnalyticsStoreEngine() || !evaltypes.ResultsOn(s.Running()) || sc.RunID != "" {
		return false
	}
	switch sc.Scope {
	case "span", "trace", "session":
	default:
		return false
	}
	switch sc.Source {
	case "llm", "code", "api", "feedback":
		return true
	}
	return false
}

// results is the analytics store's result tables, created once.
func (s *module) results(ctx context.Context) (clickhousestore.ResultSink, error) {
	if s.AnalyticsStore() == nil {
		return clickhousestore.ResultSink{}, &evaltypes.CopyReadError{Err: evaltypes.ErrNoAnalyticsStore}
	}
	sink := s.AnalyticsStore().Results()
	if !s.st().resultSchema.Load() {
		if err := sink.EnsureSchema(ctx); err != nil {
			return sink, &evaltypes.CopyReadError{Err: err}
		}
		s.st().resultSchema.Store(true)
	}
	return sink, nil
}

// resultSinkFor is results for a reader of teams (nil: unscoped), with each
// team's current organization (see engineSpansFor).
func (s *module) resultSinkFor(ctx context.Context, teams []string) (clickhousestore.ResultSink, error) {
	sink, err := s.results(ctx)
	if err != nil {
		return sink, err
	}
	orgs, err := s.Store().CurrentOrganizations(ctx, teams)
	if err != nil {
		return sink, err
	}
	return sink.In(orgs), nil
}

// scopedTeams is the team list of an (all, teams) scope: nil for a reader
// of every team.
func scopedTeams(all bool, teams []string) []string {
	if all {
		return nil
	}
	if teams == nil {
		return []string{}
	}
	return teams
}

// resultLocks serializes writes of one result ID within a replica for the
// analytics store engine, whose read-then-insert has no row lock: a fixed
// set of mutexes chosen by a hash of the ID, never created or removed.
var resultLocks [256]sync.Mutex

func lockResult(id string) func() {
	h := fnv.New32a()
	_, _ = h.Write([]byte(id))
	m := &resultLocks[h.Sum32()%uint32(len(resultLocks))]
	m.Lock()
	return m.Unlock
}

// writeResult stores a stamped result in its engine: an ID already in the
// database stays there; another team's, target's or name's ID is refused;
// a changed value keeps the earlier one as a revision.
func (s *module) writeResult(ctx context.Context, sc store.EvalScore) (store.EvalScore, error) {
	if !s.resultInAnalyticsStore(sc) {
		if s.Base().Spans.AnalyticsStoreEngine() && evaltypes.ResultsOn(s.Running()) && sc.Scope != "run_item" && sc.Scope != "run" && sc.RunID == "" {
			// An ID the analytics store holds stays there: one result is
			// never in both engines (experiment results have their own
			// IDs and never go there). While the analytics store cannot be
			// read, a database write goes on: those writes never need it.
			if ch, err := s.results(ctx); err != nil {
				s.Log().WarnContext(ctx, "evaluation_id_check_skipped", "evaluation_id", sc.ID, "error_class", "analytics_store_unavailable")
			} else if prev, found, err := ch.ByID(ctx, sc.ID); err != nil {
				s.Log().WarnContext(ctx, "evaluation_id_check_skipped", "evaluation_id", sc.ID, "error_class", "analytics_store_unavailable")
			} else if found {
				if prev.TeamID != sc.TeamID || prev.TargetID != sc.TargetID || prev.Name != sc.Name {
					return sc, store.ErrIdentityExists
				}
				return s.writeAnalyticsResult(ctx, ch, sc)
			}
		}
		out, err := s.Store().UpsertScore(ctx, sc)
		if err == nil {
			s.exportResult(ctx, out)
		}
		return out, err
	}
	if _, err := s.Store().GetScore(ctx, sc.ID, true, nil); err == nil {
		out, err := s.Store().UpsertScore(ctx, sc)
		if err == nil {
			s.exportResult(ctx, out)
		}
		return out, err
	} else if !errors.Is(err, store.ErrIdentityNotFound) {
		return sc, err
	}
	ch, err := s.results(ctx)
	if err != nil {
		return sc, err
	}
	return s.writeAnalyticsResult(ctx, ch, sc)
}

// writeAnalyticsResult inserts a result's new version in the analytics
// store, keeping a changed value as a revision.
func (s *module) writeAnalyticsResult(ctx context.Context, ch clickhousestore.ResultSink, sc store.EvalScore) (store.EvalScore, error) {
	unlock := lockResult(sc.ID)
	defer unlock()
	prev, found, err := ch.ByID(ctx, sc.ID)
	if err != nil {
		return sc, &evaltypes.CopyReadError{Err: err}
	}
	sc.Valid, sc.Revision = true, 0
	if sc.Assessment == "" {
		sc.Assessment = "none"
	}
	if sc.Status == "" {
		sc.Status = "ok"
	}
	if found {
		if prev.TeamID != sc.TeamID || prev.TargetID != sc.TargetID || prev.Name != sc.Name {
			return sc, store.ErrIdentityExists
		}
		// A replay keeps a withdrawal and the last edit's marks.
		sc.CreatedAt, sc.Revision, sc.Valid, sc.Updated, sc.UpdatedBy = prev.CreatedAt, prev.Revision, prev.Valid, prev.Updated, prev.UpdatedBy
		if store.ResultChanged(prev, sc) {
			if err := ch.InsertRevision(ctx, store.RevisionOf(prev, sc.CreatedBy, "replaced by a new write of the same result")); err != nil {
				return sc, &evaltypes.CopyReadError{Err: err}
			}
			sc.Revision = prev.Revision + 1
			now := time.Now().UTC().Truncate(time.Microsecond)
			sc.Updated, sc.UpdatedBy = &now, sc.CreatedBy
		}
		if sc.ReasoningRef == "" {
			sc.ReasoningRef = prev.ReasoningRef
		}
		if sc.Value == nil && sc.DataType == "categorical" {
			sc.Value = prev.Value
		}
	} else {
		sc.CreatedAt = time.Now().UTC().Truncate(time.Microsecond)
	}
	if sc.DataType == "categorical" && sc.Value == nil && sc.StringVal != "" {
		if cfg, err := s.Store().ScoreConfigByName(ctx, sc.TeamID, sc.Name); err == nil && !cfg.Archived {
			for i, c := range cfg.Categories {
				if c == sc.StringVal && i < len(cfg.CategoryValues) {
					v := cfg.CategoryValues[i]
					sc.Value = &v
				}
			}
		}
	}
	if err := ch.Insert(ctx, []store.EvalScore{sc}); err != nil {
		return sc, &evaltypes.CopyReadError{Err: err}
	}
	sc.Inserted = !found || prev.Status != "ok" && sc.Status == "ok"
	s.exportResult(ctx, sc)
	return sc, nil
}

// getResult reads one result of the reader's teams from either engine.
func (s *module) getResult(ctx context.Context, id string, all bool, teams []string) (store.EvalScore, error) {
	sc, err := s.Store().GetScore(ctx, id, all, teams)
	if err == nil || !errors.Is(err, store.ErrIdentityNotFound) || !s.Base().Spans.AnalyticsStoreEngine() {
		return sc, err
	}
	ch, cerr := s.resultSinkFor(ctx, scopedTeams(all, teams))
	if cerr != nil {
		return sc, cerr
	}
	f := store.EvaluationFilter{All: all, Teams: teams, IDs: []string{id}, IncludeInvalid: true, Limit: 1}
	rows, cerr := ch.List(ctx, f)
	if cerr != nil {
		return sc, &evaltypes.CopyReadError{Err: cerr}
	}
	if len(rows) == 0 {
		return sc, store.ErrIdentityNotFound
	}
	return rows[0], nil
}

// listResults reads a page from both engines and merges it newest first;
// both use the same keyset, so the merge is exact.
func (s *module) listResults(ctx context.Context, f store.EvaluationFilter) ([]store.EvalScore, error) {
	rows, err := s.Store().ListEvaluations(ctx, f)
	if err != nil || !s.Base().Spans.AnalyticsStoreEngine() {
		return rows, err
	}
	ch, err := s.resultSinkFor(ctx, scopedTeams(f.All, f.Teams))
	if err != nil {
		return nil, err
	}
	more, err := ch.List(ctx, f)
	if err != nil {
		return nil, &evaltypes.CopyReadError{Err: err}
	}
	rows = append(rows, more...)
	sort.SliceStable(rows, func(i, j int) bool {
		if !rows[i].CreatedAt.Equal(rows[j].CreatedAt) {
			return rows[i].CreatedAt.After(rows[j].CreatedAt)
		}
		return rows[i].ID > rows[j].ID
	})
	if f.Limit > 0 && len(rows) > f.Limit {
		rows = rows[:f.Limit]
	}
	return rows, nil
}

// patchResult edits a result where it lives.
func (s *module) patchResult(ctx context.Context, id string, all bool, teams []string, p store.EvaluationPatch, editor, requestID string) (store.EvalScore, error) {
	out, err := s.Store().PatchScore(ctx, id, all, teams, p, editor, requestID)
	if err == nil {
		s.exportResult(ctx, out)
	}
	if err == nil || !errors.Is(err, store.ErrIdentityNotFound) || !s.Base().Spans.AnalyticsStoreEngine() {
		return out, err
	}
	ch, err := s.resultSinkFor(ctx, scopedTeams(all, teams))
	if err != nil {
		return out, err
	}
	unlock := lockResult(id)
	defer unlock()
	rows, err := ch.List(ctx, store.EvaluationFilter{All: all, Teams: teams, IDs: []string{id}, IncludeInvalid: true, Limit: 1})
	if err != nil {
		return out, &evaltypes.CopyReadError{Err: err}
	}
	if len(rows) == 0 {
		return out, store.ErrIdentityNotFound
	}
	cur := rows[0]
	next, err := store.ApplyEvaluationPatch(cur, p, editor)
	if err != nil {
		return cur, err
	}
	if err := ch.InsertRevision(ctx, store.RevisionOf(cur, editor, p.Reason)); err != nil {
		return cur, &evaltypes.CopyReadError{Err: err}
	}
	if err := ch.Insert(ctx, []store.EvalScore{next}); err != nil {
		return cur, &evaltypes.CopyReadError{Err: err}
	}
	if err := s.Store().AuditEvaluationEdit(ctx, id, next.Revision, editor, requestID); err != nil {
		s.Log().ErrorContext(ctx, "evaluation_edit_audit_failed", "evaluation_id", id, "error", err)
	}
	s.exportResult(ctx, next)
	return next, nil
}

// resultRevisions lists a result's revisions from the engine holding it.
func (s *module) resultRevisions(ctx context.Context, res store.EvalScore, all bool, teams []string) ([]store.EvaluationRevision, error) {
	// The result was read under the reader's scope, which may reach it
	// through its organization; its history is that same result's, named
	// by its ID and its team (the revisions record no organization).
	if !all {
		teams = []string{res.TeamID}
	}
	revs, err := s.Store().ScoreRevisions(ctx, res.ID, all, teams)
	if err != nil || len(revs) > 0 || !s.Base().Spans.AnalyticsStoreEngine() {
		return revs, err
	}
	ch, err := s.results(ctx)
	if err != nil {
		return nil, err
	}
	var scope []string
	if !all {
		scope = teams
	}
	revs, err = ch.Revisions(ctx, res.ID, scope)
	if err != nil {
		return nil, &evaltypes.CopyReadError{Err: err}
	}
	return revs, nil
}

// listScoresBothEngines answers the deprecated /evals/scores (offset
// pages) when results live in both engines: it walks the merged keyset in
// pages of 1,000 up to the offset (bounded by maxScoreOffset) and counts
// both engines.
func (s *module) listScoresBothEngines(w http.ResponseWriter, r *http.Request, scope evaltypes.Scope, limit, offset int) {
	q := r.URL.Query()
	f := store.EvaluationFilter{All: scope.All, Teams: scope.Teams, Name: q.Get("name"), TargetType: q.Get("target_type"), TargetID: q.Get("target_id"), RunID: q.Get("run_id"), Source: sourceFilter(q.Get("source")), IncludeInvalid: true}
	var page []store.EvalScore
	skip := offset
	for {
		f.Limit = min(1000, skip+limit)
		rows, err := s.listResults(r.Context(), f)
		if err != nil {
			s.resultProblem(w, r, err)
			return
		}
		if skip >= len(rows) {
			skip -= len(rows)
			if len(rows) < f.Limit {
				break
			}
			last := rows[len(rows)-1]
			f.AfterAt, f.AfterID = last.CreatedAt, last.ID
			continue
		}
		page = append(page, rows[skip:min(len(rows), skip+limit-len(page))]...)
		skip = 0
		if len(page) >= limit || len(rows) < f.Limit {
			break
		}
		last := rows[len(rows)-1]
		f.AfterAt, f.AfterID = last.CreatedAt, last.ID
	}
	if page == nil {
		page = []store.EvalScore{}
	}
	total, err := s.countResults(r.Context(), f)
	if err != nil {
		s.resultProblem(w, r, err)
		return
	}
	session, _ := s.ReadSession(r)
	hide := s.judgeFieldHider(r, session)
	for i := range page {
		hide(&page[i])
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": page, "total": total, "offset": offset, "limit": limit, "has_more": offset+len(page) < total})
}

// countResults counts the results of a filter (no cursor) in both engines.
func (s *module) countResults(ctx context.Context, f store.EvaluationFilter) (int, error) {
	f.AfterID, f.AfterAt = "", time.Time{}
	n, err := s.Store().CountEvaluations(ctx, f)
	if err != nil || !s.Base().Spans.AnalyticsStoreEngine() {
		return n, err
	}
	ch, err := s.resultSinkFor(ctx, scopedTeams(f.All, f.Teams))
	if err != nil {
		return 0, err
	}
	m, err := ch.Count(ctx, f)
	if err != nil {
		return 0, &evaltypes.CopyReadError{Err: err}
	}
	return n + m, nil
}

// externalEvaluators lists the result names the API and feedback wrote
// with no evaluator behind them: each appears with the
// evaluators, with its scopes and a pass rate from its assessments.
func (s *module) externalEvaluators(ctx context.Context, scope evaltypes.Scope) ([]store.ExternalEvaluator, error) {
	rows, err := s.Store().ExternalEvaluators(ctx, scope.All, scope.Teams)
	if err != nil {
		return nil, err
	}
	if s.Base().Spans.AnalyticsStoreEngine() {
		ch, err := s.resultSinkFor(ctx, scopedTeams(scope.All, scope.Teams))
		if err != nil {
			return nil, err
		}
		var teams []string
		if !scope.All {
			teams = scope.Teams
		}
		more, err := ch.ExternalStats(ctx, teams)
		if err != nil {
			return nil, &evaltypes.CopyReadError{Err: err}
		}
		byKey := map[[2]string]int{}
		for i, e := range rows {
			byKey[[2]string{e.TeamID, e.Name}] = i
		}
		for _, e := range more {
			i, ok := byKey[[2]string{e.TeamID, e.Name}]
			if !ok {
				byKey[[2]string{e.TeamID, e.Name}] = len(rows)
				rows = append(rows, e)
				continue
			}
			r := &rows[i]
			if e.FirstSeen.Before(r.FirstSeen) {
				r.FirstSeen = e.FirstSeen
			}
			r.Results, r.Pass, r.Fail, r.Errors = r.Results+e.Results, r.Pass+e.Pass, r.Fail+e.Fail, r.Errors+e.Errors
			r.Scopes, r.Sources = corekit.UnionStrings(r.Scopes, e.Scopes), corekit.UnionStrings(r.Sources, e.Sources)
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
	}
	for i := range rows {
		if n := rows[i].Pass + rows[i].Fail; n > 0 {
			rate := float64(rows[i].Pass) / float64(n)
			rows[i].PassRate = &rate
		}
	}
	return rows, nil
}
