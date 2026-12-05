package gateway

import (
	"encoding/json"
	"net/http"
	"sort"
	"strconv"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"github.com/m7gtw/gateway/internal/store"
)

// Budget fallbacks (budget_fallbacks). Before a generation request
// (Chat Completions, Messages, Responses, GenerateContent) is reserved, the
// gateway reads the counters of the budget policies with fallback tiers
// that apply to it. When one has reached a tier's percentage, the request
// is served by that tier's alias from here on: the rest of the pipeline
// (feature rights, the alias's rate limit, request ceilings, guardrails,
// the quota reservation and the attempts) runs on that alias exactly as if
// the client had named it, so the reservation prices the model that runs.
// The spend is the counter the reservation charges: settled requests plus
// every open reservation of the window. One switch per request; the budget
// itself still refuses at 100%.

// budgetFallbackHeader names the policy and the tier that switched.
const budgetFallbackHeader = "X-Gateway-Budget-Fallback"

// budgetFallbackFacts is the switch, for the request event.
type budgetFallbackFacts struct {
	policy    string
	atPercent int
	from, to  string
}

type budgetTier struct {
	use  quotarepo.QuotaBudgetUse
	tier config.QuotaBudgetFallback
}

// crossedBudgetTier is the tier with the highest percentage that the
// counters reached and that switches one of names; ties go to the policy
// whose ID sorts first. A threshold is reached at ceil(limit × percent /
// 100), as the budget alerts count it.
func crossedBudgetTier(uses []quotarepo.QuotaBudgetUse, names ...string) (budgetTier, bool) {
	var best budgetTier
	found := false
	sort.SliceStable(uses, func(i, j int) bool { return uses[i].PolicyID < uses[j].PolicyID })
	for _, use := range uses {
		if use.Limit <= 0 {
			continue
		}
		for _, tier := range use.Fallbacks {
			at := int64(tier.AtPercent)
			target := use.Limit/100*at + (use.Limit%100*at+99)/100
			if use.Used < target || !tier.Applies(names...) {
				continue
			}
			if !found || tier.AtPercent > best.tier.AtPercent {
				best, found = budgetTier{use: use, tier: tier}, true
			}
		}
	}
	return best, found
}

// applyBudgetFallback returns the alias and model that serve the request:
// the ones it named, or a budget tier's. It writes the problem and returns
// false when a tier applies and its alias cannot serve this request.
func (s *Server) applyBudgetFallback(w http.ResponseWriter, r *http.Request, k *config.Key, alias string, model *config.Model, capability string, body map[string]json.RawMessage, size int, jsonBody bool) (string, *config.Model, bool) {
	c := s.current(r)
	if !c.Features[config.BudgetFallbacksFlag] || !c.Features["budget_limits"] || k == nil || k.GuardrailCall || model == nil || shadowCall(r) || providerBatchPass(r) || guardrailModerationCall(r, capability) {
		return alias, model, true
	}
	u := usageFor(r)
	reader, ok := s.quotaRepository().(quotarepo.BudgetUseReader)
	if u == nil || !ok {
		// The reservation itself answers a missing quota store.
		return alias, model, true
	}
	if u.budgetFallback != nil {
		// One switch per request.
		return alias, model, true
	}
	if body != nil {
		s.captureBodyEndUser(r, body)
	}
	if !s.captureAttribution(w, r) {
		return "", nil, false
	}
	a := store.QuotaAdmission{}
	s.quotaIdentity(r, u, model, &a)
	a.Model = alias
	seen := map[string]bool{}
	for _, t := range model.Targets {
		if !seen[t.Provider] {
			seen[t.Provider] = true
			a.ProviderCandidates = append(a.ProviderCandidates, t.Provider)
		}
	}
	ctx, cancel := s.admissionContext(r.Context())
	uses, err := reader.QuotaBudgetUse(ctx, c.Quotas, a)
	cancel()
	if err != nil {
		// The reservation is the authority: it refuses what it must (a
		// storage failure, a disabled subject) with its own answer, and
		// the budget's ceiling still holds.
		s.log.WarnContext(r.Context(), "budget_fallback_unread", "request_id", requestIDOf(r), "error", err.Error())
		return alias, model, true
	}
	requested := servedRequestedName(r, alias)
	tier, found := crossedBudgetTier(uses, requested, alias, model.ID)
	if !found {
		return alias, model, true
	}
	target := tier.tier.Model
	refuse := func(code, detail string) (string, *config.Model, bool) {
		s.refuseFallback(w, r, "budget", code)
		problem(w, 422, "budget_fallback_unavailable", "Quota policy "+tier.use.PolicyID+" reached "+strconv.Itoa(tier.tier.AtPercent)+"% of its budget and sends this request to "+target+", which "+detail+" (reason: "+code+")")
		return "", nil, false
	}
	if !allowed(k, target) {
		return refuse("model_forbidden", "this key may not use")
	}
	destination, _ := c.ResolveModel(target)
	if destination == nil || destination.Disabled || destination.AutoRoute != nil {
		return refuse("model_unavailable", "is not a configured, enabled alias that is not auto-routed")
	}
	if !destination.Supports(capability) {
		return refuse("capability_unsupported", "does not serve "+budgetCapabilityText(capability))
	}
	if model.SystemPrompt != nil && !config.EqualSystemPromptPolicy(model.SystemPrompt, destination.SystemPrompt) {
		return refuse("system_prompt_unavailable", "does not carry the requested alias's mandatory system prompt")
	}
	if !modelPlanAllows(r, c, destination, capability) {
		return refuse("model_forbidden", "the team's plan does not grant")
	}
	// An alias_of entry serves as its canonical model, as servedName does.
	served := destination.ID
	w.Header().Set("X-Gateway-Fallback", "budget:"+served)
	w.Header().Set(budgetFallbackHeader, "policy="+tier.use.PolicyID+"; at_percent="+strconv.Itoa(tier.tier.AtPercent))
	if !s.withinModelBodyLimit(w, r, destination, jsonBody, size) {
		return "", nil, false
	}
	if !s.requireModelFeatures(w, r, k, destination, capability) {
		return "", nil, false
	}
	u.requestedModel = requested
	u.model = served
	u.budgetFallback = &budgetFallbackFacts{policy: tier.use.PolicyID, atPercent: tier.tier.AtPercent, from: requested, to: served}
	s.metrics.Fallback(metricModel(c, model.ID), "budget", 1)
	s.log.InfoContext(r.Context(), "budget_fallback", "request_id", requestIDOf(r), "policy_id", tier.use.PolicyID, "at_percent", tier.tier.AtPercent, "from", requested, "to", served)
	return served, destination, true
}

// servedRequestedName is the name the client asked for: the requested
// model a model alias recorded, or the alias itself.
func servedRequestedName(r *http.Request, alias string) string {
	if u := usageFor(r); u != nil && u.requestedModel != "" {
		return u.requestedModel
	}
	return alias
}

func budgetCapabilityText(capability string) string {
	switch capability {
	case "chat":
		return "Chat Completions"
	case "messages":
		return "Messages"
	case "responses":
		return "Responses"
	case "generate_content":
		return "Gemini GenerateContent"
	}
	return capability
}
