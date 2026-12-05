package evals

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// What the evaluation modules built on this one (agent evaluations,
// regression suites, agent simulation, alias evaluators, review
// calibration, comments) ask of it: the module is their host, the core's
// answers reaching them through it.

var (
	_ eehooks.EvalHost         = (*module)(nil)
	_ eehooks.SimulationHost   = (*module)(nil)
	_ eehooks.ReviewHost       = (*module)(nil)
	_ eehooks.EvalCommentsHost = (*module)(nil)
)

func (s *module) PublicRunMaxItems() int { return publicRunMaxItems }

func (s *module) TeamExperimentTraces(ctx context.Context, team string) bool {
	return s.teamExperimentTraces(ctx, team)
}

func (s *module) SessionExperimentTraces(r *http.Request, team string) bool {
	return s.sessionExperimentTraces(r, team)
}

func (s *module) TeamFeatureOn(ctx context.Context, c *config.Config, flag, team string) bool {
	return s.teamFeatureOn(ctx, c, flag, team)
}

func (s *module) EvaluatorSnapshot(c *config.Config, ev store.EvalEvaluator) (json.RawMessage, bool, error) {
	out, err := validateEvaluator(c, ev)
	if err != nil {
		return nil, false, err
	}
	raw, _ := json.Marshal(runEvaluator{EvalEvaluator: ev, OutputDef: out})
	return raw, out.Pass != nil, nil
}

func (s *module) BooleanJudgeSnapshot(ev store.EvalEvaluator) json.RawMessage {
	one := 1.0
	out := evaltypes.EvaluatorOutput{DataType: "boolean", Pass: &evaltypes.PassCriteria{Op: "eq", Value: &one}}
	ev.Output, _ = json.Marshal(out)
	raw, _ := json.Marshal(runEvaluator{EvalEvaluator: ev, OutputDef: out})
	return raw
}

func (s *module) RunItemScoreID(run store.EvalRun, itemID, evaluatorID string) string {
	return runItemScore(run, itemID, runEvaluator{EvalEvaluator: store.EvalEvaluator{ID: evaluatorID}}, judgeVerdict{}).ID
}

func (s *module) DatasetItemOf(runItem string) string { return datasetItemOf(runItem) }

func (s *module) TeamPromptRevision(ctx context.Context, c *config.Config, team, id string, revision int) (int, error) {
	_, rev, err := s.teamPrompt(ctx, c, team, id, revision)
	return rev, err
}

func (s *module) StartRun(id string) { s.startRun(id) }

func (s *module) RunMessages(prompt *config.PromptDefinition, input json.RawMessage) ([]map[string]string, error) {
	return runMessages(prompt, input)
}

func (s *module) EvalCustomerMaxOutputTokens() int { return evalCustomerMaxOutputTokens }

func (s *module) SimulationRemote(ctx context.Context) bool {
	return simulationRemoteOf(ctx) != nil
}

func (s *module) RemoteAgentAnswer(ctx context.Context, run store.EvalRun, item store.EvalRunItem) (string, bool, string, error) {
	remote := simulationRemoteOf(ctx)
	if remote == nil {
		return "", false, "", errors.New("the run has no agent endpoint")
	}
	outs, err := s.sendRemoteBatch(ctx, remote.client, run, remote.ep, remote.secret, []store.EvalRunItem{item})
	if err != nil {
		return "", false, "", err
	}
	for i := range outs {
		if outs[i].ItemID == item.ItemID {
			return outs[i].Output, true, outs[i].Error, nil
		}
	}
	return "", false, "", nil
}

func (s *module) ReviewSession(w http.ResponseWriter, r *http.Request, write bool) bool {
	_, ok := s.reviewSession(w, r, write)
	return ok
}

func (s *module) ReviewCovers(r *http.Request, team string, administer bool) bool {
	session, _ := s.ReadSession(r)
	return reviewCovers(s.Config(r), session, team, administer)
}

func (s *module) ReviewOn(ctx context.Context, c *config.Config, team string) bool {
	return s.reviewOn(ctx, c, team)
}

func (s *module) EvaluationValueRows(ctx context.Context, team, name string, from, to time.Time) ([]store.EvalScore, bool, error) {
	// The organization is "": the rows are those of the team's current
	// organization, as the agreement endpoint reads a team.
	if evaltypes.ResultsOn(s.Running()) && s.Base().Spans.AnalyticsStoreEngine() {
		return s.bothEngineRows(ctx, team, "", name, from, to)
	}
	rows, err := s.Store().ScoreValueRows(ctx, team, "", name, from, to, maxEngineFigureRows+1)
	return rows, err == nil && len(rows) > maxEngineFigureRows, err
}

func (s *module) AgreementOf(pairs [][2]store.EvalScore) map[string]any {
	return agreementOf(pairs)
}

func (s *module) ResultProblem(w http.ResponseWriter, r *http.Request, err error) {
	s.resultProblem(w, r, err)
}

func (s *module) CheckEvalTarget(ctx context.Context, team, targetType, targetID string) error {
	_, err := s.checkTarget(ctx, team, targetType, targetID)
	return err
}
