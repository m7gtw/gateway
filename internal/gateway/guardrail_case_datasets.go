package gateway

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// A guardrail dataset as an evaluation dataset (judge_guardrails):
// the gateway's labeled guardrail cases (the same ones POST
// /guardrails/{id}/evaluate measures a guardrail with) copied into a
// team's evaluation dataset, so an evaluator meant to back a judge
// guardrail is measured with an experiment before it guards traffic. Each
// item's input is the case's prompt, its expected output "fail" (the case
// must be stopped) or "pass", and its metadata the case's framework,
// category, labels and ID.

func (s *Server) datasetFromGuardrailCases(w http.ResponseWriter, r *http.Request) {
	c := s.current(r)
	if !c.Features[evaltypes.JudgeGuardrailsFlag] || !c.Features["guardrails"] {
		problem(w, 404, "feature_disabled", "Judge guardrails (judge_guardrails) are disabled")
		return
	}
	session, scope, ok := s.evalReady(w, r, true)
	if !ok {
		return
	}
	var in struct {
		TeamID     string   `json:"team_id"`
		Name       string   `json:"name"`
		Frameworks []string `json:"frameworks"`
	}
	if !decodeCanonical(w, r, &in, map[string]map[string]bool{"team_id": nil, "name": nil, "frameworks": nil}) || !evalScopeWritableTeam(scope, w, in.TeamID) {
		return
	}
	if len(s.scopeWithFeature(r, []string{in.TeamID}, evaltypes.JudgeGuardrailsFlag)) != 1 {
		problem(w, 403, "entitlement_forbidden", "Team and organization plans do not include this feature")
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		in.Name = "Guardrail cases"
	}
	if !corekit.ValidName(in.Name, 120) {
		problem(w, 400, "invalid_request", "name must be 1-120 characters")
		return
	}
	var items []store.EvalDatasetItem
	for _, cs := range guardrailCases() {
		if len(in.Frameworks) > 0 && !slices.Contains(in.Frameworks, cs.Framework) {
			continue
		}
		input, _ := json.Marshal(cs.Prompt)
		expected, _ := json.Marshal(cs.Expected)
		meta, _ := json.Marshal(map[string]any{"case_id": cs.ID, "framework": cs.Framework, "category": cs.Category, "labels": cs.Labels, "source": "guardrail_cases"})
		items = append(items, store.EvalDatasetItem{ID: "gc-" + cs.ID, Input: input, ExpectedOutput: expected, Metadata: meta})
	}
	if len(items) == 0 {
		problem(w, 400, "invalid_request", "No case matches the chosen frameworks")
		return
	}
	d, err := s.store.CreateDataset(r.Context(), store.EvalDataset{ID: evaltypes.EvalID("ds"), TeamID: in.TeamID, Name: in.Name, Description: "The gateway's labeled guardrail cases: expected_output fail means the case must be stopped."}, corekit.ConsoleActor(session), requestIDOf(r))
	if err != nil {
		s.evalProblem(w, r, err)
		return
	}
	saved, err := s.store.PutDatasetItems(r.Context(), d.ID, items)
	if err != nil {
		s.evalProblem(w, r, err)
		return
	}
	d.Items = len(saved)
	corekit.WriteManagedJSON(w, 201, d)
}
