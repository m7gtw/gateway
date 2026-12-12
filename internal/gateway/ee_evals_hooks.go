package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/m7gtw/gateway/internal/clickhousestore"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/consolesession"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Where the core hands over to the evaluation module (ee/evals).
// Without the module (eehooks.Evals is nil) each of these answers as with
// the feature off.

func (s *Server) ResumeEvalRuns(ctx context.Context) {
	if eehooks.Evals == nil {
		return
	}
	eehooks.Evals.ResumeEvalRuns(serverHost{s}, ctx)
}

func (s *Server) captureTarget(r *http.Request, k *config.Key, alias string) (r0 store.CapturePolicy, r1 bool) {
	if eehooks.Evals == nil {
		return
	}
	return eehooks.Evals.CaptureTarget(serverHost{s}, r, k, alias)
}

func (s *Server) checkEvaluatorDefinition(c *config.Config, e *store.EvalEvaluator) (r0 evaltypes.EvaluatorOutput, r1 error) {
	if eehooks.Evals == nil {
		return evaltypes.EvaluatorOutput{}, errEvalsNotBuilt
	}
	return eehooks.Evals.CheckEvaluatorDefinition(serverHost{s}, c, e)
}

// checkJudge without the module fails as with judge_guardrails off: the
// guardrail's on_error decides what the request does.
func (s *Server) checkJudge(ctx context.Context, g config.Guardrail, texts []string, call eehooks.GuardCall) (r0 int, r1 []string, r2 error) {
	if eehooks.Evals == nil {
		return 0, nil, errJudgeGuardrailsOff
	}
	return eehooks.Evals.CheckJudge(serverHost{s}, ctx, g, texts, call)
}

func (s *Server) codeEvaluatorAllowed(w http.ResponseWriter, r *http.Request, def store.EvalEvaluator) (r0 bool) {
	if eehooks.Evals == nil {
		problem(w, 404, "feature_disabled", "Evaluators are disabled")
		return false
	}
	return eehooks.Evals.CodeEvaluatorAllowed(serverHost{s}, w, r, def)
}

func (s *Server) datasetItemsFromCaptures(w http.ResponseWriter, r *http.Request) {
	if eehooks.Evals == nil {
		problem(w, 404, "feature_disabled", "Evals are disabled")
		return
	}
	eehooks.Evals.DatasetItemsFromCaptures(serverHost{s}, w, r)
}

func (s *Server) evalLiveRoutes(mux *http.ServeMux) {
	if eehooks.Evals == nil {
		return
	}
	eehooks.Evals.EvalLiveRoutes(serverHost{s}, mux)
}

func (s *Server) evalRoutes(mux *http.ServeMux) {
	if eehooks.Evals == nil {
		return
	}
	eehooks.Evals.EvalRoutes(serverHost{s}, mux)
}

func (s *Server) evaluationAnalytics(w http.ResponseWriter, r *http.Request, uq store.UsageQuery, echo map[string]any) {
	if eehooks.Evals == nil {
		problem(w, 400, "feature_disabled", "Evaluation metrics and dimensions require the evaluation_metrics flag")
		return
	}
	eehooks.Evals.EvaluationAnalytics(serverHost{s}, w, r, uq, echo)
}

func (s *Server) evaluationSettings(w http.ResponseWriter, r *http.Request) {
	if eehooks.Evals == nil {
		if s.requireSession(w, r, false) {
			problem(w, 404, "feature_disabled", "Evaluators, evaluation metrics and evaluation monitors are disabled")
		}
		return
	}
	eehooks.Evals.EvaluationSettings(serverHost{s}, w, r)
}

func (s *Server) evaluatorRoutes(mux *http.ServeMux) {
	if eehooks.Evals == nil {
		return
	}
	eehooks.Evals.EvaluatorRoutes(serverHost{s}, mux)
}

func (s *Server) evaluatorSpecText(c *config.Config, e store.EvalEvaluator) (r0 string) {
	if eehooks.Evals == nil {
		return
	}
	return eehooks.Evals.EvaluatorSpecText(serverHost{s}, c, e)
}

func (s *Server) evaluatorViewOf(c *config.Config, e store.EvalEvaluator) (r0 evaltypes.EvaluatorView) {
	if eehooks.Evals == nil {
		return
	}
	return eehooks.Evals.EvaluatorViewOf(serverHost{s}, c, e)
}

func (s *Server) evaluatorWriteProblem(w http.ResponseWriter, r *http.Request, err error) {
	if eehooks.Evals == nil {
		s.evalProblem(w, r, err)
		return
	}
	eehooks.Evals.EvaluatorWriteProblem(serverHost{s}, w, r, err)
}

func (s *Server) evaluatorsHealth(ctx context.Context, all bool, teams []string, evaluators []store.EvalEvaluator, costShown bool) (r0 map[string]evaltypes.EvaluatorHealth, r1 error) {
	if eehooks.Evals == nil {
		return
	}
	return eehooks.Evals.EvaluatorsHealth(serverHost{s}, ctx, all, teams, evaluators, costShown)
}

func (s *Server) experimentOfTrace(r *http.Request, teams []string, traceID string, traceTeam string, spans []store.SpanRow) (r0 *store.ExperimentOfTrace) {
	if eehooks.Evals == nil {
		return
	}
	return eehooks.Evals.ExperimentOfTrace(serverHost{s}, r, teams, traceID, traceTeam, spans)
}

func (s *Server) judgeFieldHider(r *http.Request, session consolesession.Session) (r0 func(*store.EvalScore)) {
	if eehooks.Evals == nil {
		return func(*store.EvalScore) {}
	}
	return eehooks.Evals.JudgeFieldHider(serverHost{s}, r, session)
}

func (s *Server) judgeOf(r *http.Request, session consolesession.Session, teams []string, traceID string, spans []store.SpanRow) (r0 *evaltypes.JudgeOfView, r1 []evaltypes.EvaluationView) {
	if eehooks.Evals == nil {
		return
	}
	return eehooks.Evals.JudgeOf(serverHost{s}, r, session, teams, traceID, spans)
}

func (s *Server) refreshLiveEvaluators(ctx context.Context) {
	if eehooks.Evals == nil {
		return
	}
	eehooks.Evals.RefreshLiveEvaluators(serverHost{s}, ctx)
}

func (s *Server) listResults(ctx context.Context, f store.EvaluationFilter) (r0 []store.EvalScore, r1 error) {
	if eehooks.Evals == nil {
		return
	}
	return eehooks.Evals.ListResults(serverHost{s}, ctx, f)
}

func (s *Server) observeEvaluatorSpans(rows []store.SpanRow) {
	if eehooks.Evals == nil {
		return
	}
	eehooks.Evals.ObserveEvaluatorSpans(serverHost{s}, rows)
}

func (s *Server) openCapture(c store.Capture) (r0 evaltypes.CaptureContent, r1 error) {
	if eehooks.Evals == nil {
		return evaltypes.CaptureContent{}, evaltypes.ErrCaptureNotForEvaluation
	}
	return eehooks.Evals.OpenCapture(serverHost{s}, c)
}

func (s *Server) pendingEvaluationsOf(r *http.Request, session consolesession.Session, teams []string, traceID string, sessionID string) (r0 []store.PendingEvaluation) {
	if eehooks.Evals == nil {
		return
	}
	return eehooks.Evals.PendingEvaluationsOf(serverHost{s}, r, session, teams, traceID, sessionID)
}

// publishRefusedByGuardrail without the module refuses nothing: judge
// guardrails are then off, and none can depend on an evaluator.
func (s *Server) publishRefusedByGuardrail(w http.ResponseWriter, c *config.Config, evaluator string, def store.EvalEvaluator, out evaltypes.EvaluatorOutput) (r0 bool) {
	if eehooks.Evals == nil {
		return
	}
	return eehooks.Evals.PublishRefusedByGuardrail(serverHost{s}, w, c, evaluator, def, out)
}

func (s *Server) queueTopicEvaluators(ctx context.Context, m store.TopicMap, team string, unitID string) {
	if eehooks.Evals == nil {
		return
	}
	eehooks.Evals.QueueTopicEvaluators(serverHost{s}, ctx, m, team, unitID)
}

func (s *Server) readVersion(ctx context.Context, c *config.Config, id string, version int64) (r0 store.EvaluatorVersion, r1 error) {
	if eehooks.Evals == nil {
		return store.EvaluatorVersion{}, errEvalsNotBuilt
	}
	return eehooks.Evals.ReadVersion(serverHost{s}, ctx, c, id, version)
}

func (s *Server) registerPublicReviewRoutes(mux *http.ServeMux) {
	if eehooks.Evals == nil {
		return
	}
	eehooks.Evals.RegisterPublicReviewRoutes(serverHost{s}, mux)
}

func (s *Server) resultReaderTeams(r *http.Request, session consolesession.Session, teams []string) (r0 []string, r1 bool) {
	if eehooks.Evals == nil {
		return
	}
	return eehooks.Evals.ResultReaderTeams(serverHost{s}, r, session, teams)
}

// resultSinkFor is asked only where resultsInAnalyticsStore holds.
func (s *Server) resultSinkFor(ctx context.Context, teams []string) (r0 clickhousestore.ResultSink, r1 error) {
	if eehooks.Evals == nil {
		return clickhousestore.ResultSink{}, errNoAnalyticsStore
	}
	return eehooks.Evals.ResultSinkFor(serverHost{s}, ctx, teams)
}

func (s *Server) resultsFor(r *http.Request, session consolesession.Session, teams []string, f store.EvaluationFilter) (r0 []evaltypes.EvaluationView, r1 error) {
	if eehooks.Evals == nil {
		return
	}
	return eehooks.Evals.ResultsFor(serverHost{s}, r, session, teams, f)
}

func (s *Server) reviewRoutes(mux *http.ServeMux) {
	if eehooks.Evals == nil {
		return
	}
	eehooks.Evals.ReviewRoutes(serverHost{s}, mux)
}

func (s *Server) saveCapture(team string, organization string, alias string, requestID string, policy store.CapturePolicy, facts evaltypes.CaptureFacts, messages json.RawMessage, response []byte) {
	if eehooks.Evals == nil {
		return
	}
	eehooks.Evals.SaveCapture(serverHost{s}, team, organization, alias, requestID, policy, facts, messages, response)
}

func (s *Server) sessionTracing(r *http.Request, team string) (r0 bool) {
	if eehooks.Evals == nil {
		return
	}
	return eehooks.Evals.SessionTracing(serverHost{s}, r, team)
}

func (s *Server) teamResultsOn(ctx context.Context, team string) (r0 bool, r1 error) {
	if eehooks.Evals == nil {
		return
	}
	return eehooks.Evals.TeamResultsOn(serverHost{s}, ctx, team)
}

// errEvalsNotBuilt answers a call that only the evaluation module can
// serve; the routes that reach one are refused before, as with the flag off.
var errEvalsNotBuilt = errors.New("evaluations are not in this build")

// errJudgeGuardrailsOff is the error of a judge guardrail the gateway
// cannot run.
var errJudgeGuardrailsOff = errors.New("judge guardrails are off (judge_guardrails or evaluators)")

// resultsInAnalyticsStore reports whether evaluation results are also kept
// in the analytics store: with that engine, and the module that writes them.
func (s *Server) resultsInAnalyticsStore() bool {
	return eehooks.Evals != nil && s.base.Spans.AnalyticsStoreEngine()
}

func (s *Server) checkPromptPaths(c *config.Config, e store.EvalEvaluator) error {
	if eehooks.Evals == nil {
		return nil
	}
	return eehooks.Evals.CheckPromptPaths(c, e)
}

func (s *Server) placeholderField(e store.EvalEvaluator, out evaltypes.EvaluatorOutput) string {
	if eehooks.Evals == nil {
		return ""
	}
	return eehooks.Evals.PlaceholderField(e, out)
}
