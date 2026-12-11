package evals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Decision-model judges: an evaluator may use a
// decision model, which answers a question with calibrated probabilities
// instead of free text. When the judge alias is a decision alias (System
// One: TypeSafe Jev, Cloudflare Clef, or OpenAI Decisions behind the
// bridge), the rendered prompt is the state and the score is one question:
// a yes/no probability for a boolean score, a choice among the categories
// for a categorical one. No JSON parsing, no retries on malformed text.

func (s *module) decisionJudge(alias string) bool {
	c := s.Running()
	for _, m := range c.Models {
		if m.ID == alias && !m.Disabled {
			return !m.Supports("chat") && m.Supports("systemone")
		}
	}
	return false
}

func judgeDecisionQuestion(out evaltypes.EvaluatorOutput) map[string]any {
	// The evaluator's own question, else the gateway's.
	instructions := "Following the evaluation instructions in the state, judge the answer."
	if out.DataType == "categorical" {
		criteria := map[string]string{}
		for _, c := range out.Categories {
			criteria[c] = c
			if d := strings.TrimSpace(out.Options[c]); d != "" {
				criteria[c] = d
			}
		}
		if out.Question != "" {
			return map[string]any{"type": "choice", "instructions": out.Question, "criteria": criteria}
		}
		return map[string]any{"type": "choice", "instructions": instructions + " Pick the category that applies.", "criteria": criteria}
	}
	if out.Question != "" {
		return map[string]any{"type": "noul", "instructions": out.Question}
	}
	return map[string]any{"type": "noul", "instructions": instructions + " Is the answer acceptable?"}
}

// judgeGuardrailDecisionsFlag lets a judge guardrail run an evaluator whose
// judge is a decision model.
const judgeGuardrailDecisionsFlag = "judge_guardrail_decision_models"

// defaultDecisionYes is the probability from which a yes/no answer counts
// as yes when nothing sets another.
const defaultDecisionYes = 0.5

// decisionScore reads the one answer: a probability for yes/no, which is
// yes from the probability yes on, or the most probable category with its
// probability.
func decisionScore(body []byte, out evaltypes.EvaluatorOutput, yes float64) (judgeVerdict, error) {
	var resp struct {
		Answers map[string]struct {
			Type          string             `json:"type"`
			Noul          *float64           `json:"noul"`
			Confidence    *float64           `json:"confidence"`
			Probabilities map[string]float64 `json:"probabilities"`
		} `json:"answers"`
	}
	if json.Unmarshal(body, &resp) != nil {
		return judgeVerdict{}, errors.New("decision answer is not System One")
	}
	a, ok := resp.Answers["verdict"]
	if !ok {
		return judgeVerdict{}, errors.New("decision answer has no verdict")
	}
	if out.DataType == "categorical" {
		labels := make([]string, 0, len(a.Probabilities))
		for l := range a.Probabilities {
			labels = append(labels, l)
		}
		sort.Strings(labels)
		best := ""
		for _, l := range labels {
			if best == "" || a.Probabilities[l] > a.Probabilities[best] {
				best = l
			}
		}
		valid := false
		for _, c := range out.Categories {
			valid = valid || c == best
		}
		if !valid {
			return judgeVerdict{}, errors.New("decision answer has no known category")
		}
		// The probabilities of every category are kept with the result.
		vj, _ := json.Marshal(map[string]any{"probabilities": a.Probabilities, "confidence": a.Probabilities[best]})
		return judgeVerdict{StringValue: best, ValueJSON: vj, Explanation: fmt.Sprintf("Decision model: %s with probability %.2f", best, a.Probabilities[best])}, nil
	}
	if a.Noul == nil || *a.Noul < 0 || *a.Noul > 1 {
		return judgeVerdict{}, errors.New("decision answer has no probability")
	}
	v := 0.0
	if *a.Noul >= yes {
		v = 1
	}
	value, explanation := map[string]any{"probability": *a.Noul}, fmt.Sprintf("Decision model: probability %.2f of yes", *a.Noul)
	if yes != defaultDecisionYes {
		// A threshold a guardrail moved is kept with the result it decided.
		value["threshold"] = yes
		explanation += fmt.Sprintf(", counted as yes from %.2f", yes)
	}
	vj, _ := json.Marshal(value)
	return judgeVerdict{Value: &v, ValueJSON: vj, Explanation: explanation}, nil
}

func (s *module) decisionVerdict(ctx context.Context, ev store.EvalEvaluator, out evaltypes.EvaluatorOutput, src judgeSources, principal, requestID string) (judgeVerdict, error) {
	vars, _ := decodeJudgeVariables(ev.Variables)
	state := strings.NewReplacer(judgeReplacements(ev.Prompt, vars, src)...).Replace(ev.Prompt)
	body, _ := json.Marshal(map[string]any{"model": ev.JudgeModel, "state": state, "questions": map[string]any{"verdict": judgeDecisionQuestion(out)}})
	caller := &config.Key{ID: principal, Principal: principal, Kind: "service_account", Team: ev.TeamID, AllowedModels: []string{ev.JudgeModel}, Scopes: []string{"route:systemone"}}
	// A judge guardrail calls as the request's own caller, narrowed to the
	// decision alias, makes one attempt, and sets the probability from which
	// a yes/no answer counts as yes.
	if k, _ := ctx.Value(judgeCallerKey{}).(*config.Key); k != nil {
		caller = k
	}
	attempts := 3
	if n, _ := ctx.Value(judgeAttemptsKey{}).(int); n > 0 {
		attempts = n
	}
	yes := defaultDecisionYes
	if t, _ := ctx.Value(judgeYesKey{}).(float64); t > 0 {
		yes = t
	}
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		started := time.Now()
		rid := requestID + "." + fmt.Sprint(attempt)
		noteJudgeRequest(ctx, rid)
		rec := s.InternalCallRecorder(ctx, "POST", "/v1/systemone", body, caller, rid)
		if err := s.judgeBudgetRefusal(ctx, "decision model", rec.Code, rec.Body.Bytes()); err != nil {
			return judgeVerdict{}, err
		}
		if judgeStatusRetried(rec.Code) {
			lastErr = fmt.Errorf("decision model answered %d", rec.Code)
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
			return judgeVerdict{}, judgeStatusError("decision model", rec.Code, evaltypes.ProblemCode(rec.Body.Bytes()))
		}
		v, err := decisionScore(rec.Body.Bytes(), out, yes)
		if err != nil {
			return judgeVerdict{}, err
		}
		v.RequestID, v.LatencyMS, v.Raw = rid, time.Since(started).Milliseconds(), rec.Body.String()
		return v, nil
	}
	return judgeVerdict{}, lastErr
}
