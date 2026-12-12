// Package evals is the evaluation family of the gateway, under the m7gtw
// Enterprise License: datasets, experiments and their runs,
// evaluators (LLM judges, code, rules) and their live runs, evaluation
// results and their analytics, judge guardrails, experiment traces, remote
// experiments, annotation queues, review and its automations, and the
// public evaluation API. The core mounts the routes, starts the workers
// and reaches a result, a capture or a judge through internal/eehooks
// (EvalsHooks); the module reaches the gateway through its host
// (EvalsHost) and is itself the host of the evaluation modules built on it.
package evals

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/m7gtw/gateway/internal/clickhousestore"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/consolesession"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// module is the evaluation family on one gateway: the host it runs on.
// Its state is the host's, kept there under the module's name.
type module struct{ eehooks.EvalsHost }

func (s *module) st() *state {
	return s.ModuleState("evals", func() any { return &state{} }).(*state)
}

func init() {
	eehooks.Evals = &eehooks.EvalsHooks{
		CheckPromptPaths: checkPromptPaths,
		PlaceholderField: placeholderField,
		ResumeEvalRuns: func(h eehooks.EvalsHost, ctx context.Context) {
			(&module{h}).ResumeEvalRuns(ctx)
		},
		StartWorkers: func(h eehooks.EvalsHost, ctx context.Context, run func(name string, loop func(context.Context))) {
			(&module{h}).startWorkers(ctx, run)
		},
		RecoverJobs: func(h eehooks.EvalsHost, ctx context.Context) { (&module{h}).recoverJobs(ctx) },
		CaptureTarget: func(h eehooks.EvalsHost, r *http.Request, k *config.Key, alias string) (store.CapturePolicy, bool) {
			return (&module{h}).captureTarget(r, k, alias)
		},
		CheckEvaluatorDefinition: func(h eehooks.EvalsHost, c *config.Config, e *store.EvalEvaluator) (evaltypes.EvaluatorOutput, error) {
			return (&module{h}).checkEvaluatorDefinition(c, e)
		},
		CheckJudge: func(h eehooks.EvalsHost, ctx context.Context, g config.Guardrail, texts []string, call eehooks.GuardCall) (int, []string, error) {
			return (&module{h}).checkJudge(ctx, g, texts, call)
		},
		CodeEvaluatorAllowed: func(h eehooks.EvalsHost, w http.ResponseWriter, r *http.Request, def store.EvalEvaluator) bool {
			return (&module{h}).codeEvaluatorAllowed(w, r, def)
		},
		DatasetItemsFromCaptures: func(h eehooks.EvalsHost, w http.ResponseWriter, r *http.Request) {
			(&module{h}).datasetItemsFromCaptures(w, r)
		},
		EvalLiveRoutes: func(h eehooks.EvalsHost, mux *http.ServeMux) {
			(&module{h}).evalLiveRoutes(mux)
		},
		EvalRoutes: func(h eehooks.EvalsHost, mux *http.ServeMux) {
			(&module{h}).evalRoutes(mux)
		},
		EvaluationAnalytics: func(h eehooks.EvalsHost, w http.ResponseWriter, r *http.Request, uq store.UsageQuery, echo map[string]any) {
			(&module{h}).evaluationAnalytics(w, r, uq, echo)
		},
		EvaluationSettings: func(h eehooks.EvalsHost, w http.ResponseWriter, r *http.Request) {
			(&module{h}).evaluationSettings(w, r)
		},
		EvaluatorRoutes: func(h eehooks.EvalsHost, mux *http.ServeMux) {
			(&module{h}).evaluatorRoutes(mux)
		},
		EvaluatorSpecText: func(h eehooks.EvalsHost, c *config.Config, e store.EvalEvaluator) string {
			return (&module{h}).evaluatorSpecText(c, e)
		},
		EvaluatorViewOf: func(h eehooks.EvalsHost, c *config.Config, e store.EvalEvaluator) evaltypes.EvaluatorView {
			return (&module{h}).evaluatorViewOf(c, e)
		},
		EvaluatorWriteProblem: func(h eehooks.EvalsHost, w http.ResponseWriter, r *http.Request, err error) {
			(&module{h}).evaluatorWriteProblem(w, r, err)
		},
		EvaluatorsHealth: func(h eehooks.EvalsHost, ctx context.Context, all bool, teams []string, evaluators []store.EvalEvaluator, costShown bool) (map[string]evaltypes.EvaluatorHealth, error) {
			return (&module{h}).evaluatorsHealth(ctx, all, teams, evaluators, costShown)
		},
		ExperimentOfTrace: func(h eehooks.EvalsHost, r *http.Request, teams []string, traceID string, traceTeam string, spans []store.SpanRow) *store.ExperimentOfTrace {
			return (&module{h}).experimentOfTrace(r, teams, traceID, traceTeam, spans)
		},
		JudgeFieldHider: func(h eehooks.EvalsHost, r *http.Request, session consolesession.Session) func(*store.EvalScore) {
			return (&module{h}).judgeFieldHider(r, session)
		},
		JudgeOf: func(h eehooks.EvalsHost, r *http.Request, session consolesession.Session, teams []string, traceID string, spans []store.SpanRow) (*evaltypes.JudgeOfView, []evaltypes.EvaluationView) {
			return (&module{h}).judgeOf(r, session, teams, traceID, spans)
		},
		RefreshLiveEvaluators: func(h eehooks.EvalsHost, ctx context.Context) {
			(&module{h}).refreshLiveEvaluators(ctx)
		},
		ListResults: func(h eehooks.EvalsHost, ctx context.Context, f store.EvaluationFilter) ([]store.EvalScore, error) {
			return (&module{h}).listResults(ctx, f)
		},
		ObserveEvaluatorSpans: func(h eehooks.EvalsHost, rows []store.SpanRow) {
			(&module{h}).observeEvaluatorSpans(rows)
		},
		OpenCapture: func(h eehooks.EvalsHost, c store.Capture) (evaltypes.CaptureContent, error) {
			return (&module{h}).openCapture(c)
		},
		PendingEvaluationsOf: func(h eehooks.EvalsHost, r *http.Request, session consolesession.Session, teams []string, traceID string, sessionID string) []store.PendingEvaluation {
			return (&module{h}).pendingEvaluationsOf(r, session, teams, traceID, sessionID)
		},
		PublishRefusedByGuardrail: func(h eehooks.EvalsHost, w http.ResponseWriter, c *config.Config, evaluator string, def store.EvalEvaluator, out evaltypes.EvaluatorOutput) bool {
			return (&module{h}).refuseUnguardablePublish(w, c, evaluator, def, out)
		},
		QueueTopicEvaluators: func(h eehooks.EvalsHost, ctx context.Context, m store.TopicMap, team string, unitID string) {
			(&module{h}).queueTopicEvaluators(ctx, m, team, unitID)
		},
		ReadVersion: func(h eehooks.EvalsHost, ctx context.Context, c *config.Config, id string, version int64) (store.EvaluatorVersion, error) {
			return (&module{h}).readVersion(ctx, c, id, version)
		},
		RegisterPublicReviewRoutes: func(h eehooks.EvalsHost, mux *http.ServeMux) {
			(&module{h}).registerPublicReviewRoutes(mux)
		},
		ResultReaderTeams: func(h eehooks.EvalsHost, r *http.Request, session consolesession.Session, teams []string) ([]string, bool) {
			return (&module{h}).resultReaderTeams(r, session, teams)
		},
		ResultSinkFor: func(h eehooks.EvalsHost, ctx context.Context, teams []string) (clickhousestore.ResultSink, error) {
			return (&module{h}).resultSinkFor(ctx, teams)
		},
		ResultsFor: func(h eehooks.EvalsHost, r *http.Request, session consolesession.Session, teams []string, f store.EvaluationFilter) ([]evaltypes.EvaluationView, error) {
			return (&module{h}).resultsFor(r, session, teams, f)
		},
		ReviewRoutes: func(h eehooks.EvalsHost, mux *http.ServeMux) {
			(&module{h}).reviewRoutes(mux)
		},
		SaveCapture: func(h eehooks.EvalsHost, team string, organization string, alias string, requestID string, policy store.CapturePolicy, facts evaltypes.CaptureFacts, messages json.RawMessage, response []byte) {
			(&module{h}).saveCapture(team, organization, alias, requestID, policy, facts, messages, response)
		},
		SessionTracing: func(h eehooks.EvalsHost, r *http.Request, team string) bool {
			return (&module{h}).sessionTracing(r, team)
		},
		TeamResultsOn: func(h eehooks.EvalsHost, ctx context.Context, team string) (bool, error) {
			return (&module{h}).teamResultsOn(ctx, team)
		},
	}
}
