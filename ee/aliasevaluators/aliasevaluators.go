// Package aliasevaluators is the Enterprise list of the evaluators and the
// judge guardrails that use a model alias (alias_evaluator_usage), under
// the m7gtw Enterprise License.
package aliasevaluators

import (
	"net/http"
	"slices"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/evaltypes"
)

// Evaluators by alias (alias_evaluator_usage): a model alias
// lists the evaluators that use it as their judge route, so an operator
// sees what a change or a deletion of the alias reaches. The list is the
// reader's: only the evaluators of teams the session reads evaluations of,
// and the count says nothing of other teams.

type module struct{ h eehooks.EvalHost }

func init() {
	eehooks.EvalRoutes = append(eehooks.EvalRoutes, eehooks.EvalRoute{Pattern: "GET /api/admin/models/{id}/evaluators", Handler: func(h eehooks.EvalHost) http.HandlerFunc { return (&module{h: h}).aliasEvaluators }})
}

func (m *module) aliasEvaluators(w http.ResponseWriter, r *http.Request) {
	c := m.h.Config(r)
	if !c.Features[evaltypes.AliasEvaluatorUsageFlag] || !c.Features["evaluators"] {
		m.h.Problem(w, 404, "feature_disabled", "Evaluators by alias (alias_evaluator_usage) are disabled")
		return
	}
	scope, ok := m.h.EvalReady(w, r, false)
	if !ok {
		return
	}
	alias := r.PathValue("id")
	if alias == "" || len(alias) > 256 {
		m.h.Problem(w, 400, "invalid_model", "Invalid model ID")
		return
	}
	items, err := m.h.Store().EvaluatorsByJudge(r.Context(), scope.All, scope.Teams, alias, evaltypes.MaxAliasEvaluators)
	if err != nil {
		m.h.EvalProblem(w, r, err)
		return
	}
	truncated := len(items) > evaltypes.MaxAliasEvaluators
	if truncated {
		items = items[:evaltypes.MaxAliasEvaluators]
	}
	out := map[string]any{"model": alias, "evaluators": items, "count": len(items), "truncated": truncated}
	if c.Features[evaltypes.JudgeGuardrailsFlag] {
		// The judge guardrails backed by an evaluator that judges
		// on this alias, among the evaluators the reader sees; and, for a
		// reader of guardrails, every guardrail that checks the alias.
		judging := map[string]string{}
		for _, ev := range items {
			judging[ev.ID] = ev.Name
		}
		readsGuardrails := slices.Contains(m.h.SessionPermissions(r), "guardrails:read")
		judges, applied := []aliasGuardrail{}, []aliasGuardrail{}
		for i, g := range c.Guardrails {
			row := aliasGuardrailRow(g, i+1)
			if g.Provider != nil && g.Provider.Type == "judge" {
				if name, ok := judging[g.Provider.Evaluator]; ok {
					row.EvaluatorName = name
					judges = append(judges, row)
				}
			}
			if readsGuardrails && !g.Disabled && g.AppliesTo(alias) {
				applied = append(applied, row)
			}
		}
		out["judge_guardrails"] = judges
		if readsGuardrails {
			out["guardrails"] = applied
		}
	}
	m.h.JSON(w, 200, out)
}

// aliasGuardrail is a guardrail as the alias's Used by lists it: what it
// is and where it runs, never its configuration.
type aliasGuardrail struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Type          string   `json:"type"`
	Mode          string   `json:"mode"`
	Stages        []string `json:"stages"`
	Order         int      `json:"order"`
	Evaluator     string   `json:"evaluator_id,omitempty"`
	EvaluatorName string   `json:"evaluator_name,omitempty"`
	OnError       string   `json:"on_error,omitempty"`
	Disabled      bool     `json:"disabled,omitempty"`
}

func aliasGuardrailRow(g config.Guardrail, order int) aliasGuardrail {
	row := aliasGuardrail{ID: g.ID, Name: g.Name, Type: "local", Mode: g.Mode, Order: order, Disabled: g.Disabled, Stages: []string{}}
	for _, st := range []string{"input", "output"} {
		if g.RunsAt(st) {
			row.Stages = append(row.Stages, st)
		}
	}
	if g.Provider != nil {
		row.Type, row.OnError = g.Provider.Type, g.Provider.FailureMode()
		if g.Provider.Type == "judge" {
			row.Evaluator = g.Provider.Evaluator
		}
	}
	return row
}
