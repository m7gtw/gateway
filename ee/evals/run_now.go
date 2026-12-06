package evals

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// "Run now": three passes a worker makes on its own cadence can be
// asked for at once by whoever manages the feature. Each is the worker's
// own step, under the worker's own lease or lock, so asking twice does
// nothing a second time; each answers what it did and leaves a line in
// the audit log.

// runAutomation sweeps one active automation now instead of at its next
// interval: POST /api/admin/automations/{id}/run.
func (s *module) runAutomation(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return
	}
	a, err := s.Store().GetAutomation(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	if !s.automationsOn(w, r, a.TeamID) {
		return
	}
	if a.Status != "active" {
		s.Problem(w, 409, "automation_paused", "A paused automation does not sweep; resume it first")
		return
	}
	leased, err := s.Store().LeaseAutomationByID(r.Context(), a.ID, automationLease)
	if errors.Is(err, store.ErrIdentityNotFound) {
		s.Problem(w, 409, "sweep_in_progress", "Another sweep of this automation is running; read the automation for its outcome")
		return
	}
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	// The sweep outlives a caller that gives up: its lease would hold the
	// automation until it ran out.
	ctx := context.WithoutCancel(r.Context())
	// timeout-policy:fixed the sweep ends before its lease (automationLease) runs out, so no other replica sweeps the automation at the same time
	sctx, cancel := context.WithTimeout(ctx, automationLease-automationLeaseMargin)
	result := s.sweepAutomation(sctx, s.Config(r), leased)
	cancel()
	if err := s.Store().RecordAutomationSweep(ctx, leased.ID, result); err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	if err := s.Store().AuditRunNow(store.WithAuditActor(ctx, corekit.ConsoleActor(session)), "eval.automation.run", leased.ID, s.RequestID(r)); err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	out, err := s.Store().GetAutomation(ctx, leased.ID, scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"automation": out, "matched": result.Matched, "added": out.Added - leased.Added, "paused_reason": result.PausedReason, "error": result.Error})
}

// runEvaluationBackfill migrates one batch of older scores now instead of
// at the worker's next pass: POST /api/admin/evaluations/backfill. limit
// is the batch size, at most the worker's own.
func (s *module) runEvaluationBackfill(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.evaluationsReady(w, r, true)
	if !ok {
		return
	}
	if !scope.All {
		s.Problem(w, 403, "global_role_required", "The migration covers every team; a global role runs it")
		return
	}
	limit := evaluationBackfillBatch
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > evaluationBackfillBatch {
			s.Problem(w, 400, "invalid_request", "limit is 1 to "+strconv.Itoa(evaluationBackfillBatch))
			return
		}
		limit = n
	}
	ctx := r.Context()
	if err := s.Store().EnsureEvaluationIndexes(ctx); err != nil {
		if errors.Is(err, store.ErrEvalState) {
			s.Problem(w, 409, "backfill_busy", "Another replica is building the migration's indexes; try again")
			return
		}
		s.EvalProblem(w, r, err)
		return
	}
	migrated, err := s.backfillEvaluations(ctx, limit)
	if err != nil {
		_ = s.Store().BackfillFailed(context.WithoutCancel(ctx), err.Error())
		s.EvalProblem(w, r, err)
		return
	}
	if err := s.Store().AuditRunNow(store.WithAuditActor(ctx, corekit.ConsoleActor(session)), "eval.backfill.run", "evaluations", s.RequestID(r)); err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	st, err := s.Store().BackfillState(ctx)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"migrated": migrated, "backfill": st})
}

// foldRulesNow converts the live rules of before evaluators now instead of
// at the refresh worker's next pass: POST
// /api/admin/evals/evaluators/fold-rules.
func (s *module) foldRulesNow(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.evaluatorsReady(w, r, true)
	if !ok {
		return
	}
	if !scope.All {
		s.Problem(w, 403, "global_role_required", "The conversion covers every team's rules; a global role runs it")
		return
	}
	folded := s.foldRules(r.Context())
	if folded > 0 {
		// What a rule became judges from this answer on.
		s.refreshLiveEvaluators(r.Context())
	}
	if err := s.Store().AuditRunNow(store.WithAuditActor(r.Context(), corekit.ConsoleActor(session)), "eval.rules.fold", "rules", s.RequestID(r)); err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"folded": folded})
}
