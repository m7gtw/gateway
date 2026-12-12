package gateway

import (
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"net/http"
)

// Only new native objects choose a home. Existing signed objects keep their
// owner/provider pin through their established lifecycle handlers.
func (s *Server) conditionalStatefulHome(w http.ResponseWriter, r *http.Request, k *config.Key, alias, title, plural, singular string) *config.Provider {
	c := s.current(r)
	if alias != "" {
		if !allowed(k, alias) {
			modelForbidden(w, r, k, alias)
			return nil
		}
		model, _ := c.ResolveModel(alias)
		if model == nil || model.Disabled {
			problem(w, 404, "model_not_found", "Unknown model")
			return nil
		}
		// The named alias scopes the usage tag defaults without
		// changing what the request records as its model.
		if u := usageFor(r); u != nil && u.model == "" {
			u.tagScopeModel = model.ID
		}
		filtered, ok := s.tagTargets(w, r, model, nil)
		if !ok {
			return nil
		}
		copy := *c
		copy.Models = append([]config.Model(nil), c.Models...)
		replaced := false
		for i := range copy.Models {
			if copy.Models[i].ID == filtered.ID {
				copy.Models[i] = *filtered
				replaced = true
				break
			}
		}
		if !replaced {
			copy.Models = append(copy.Models, *filtered)
		}
		return statefulHome(w, &copy, k, alias, title, plural, singular)
	}
	// An omitted alias still considers only models this authenticated key may
	// use; disallowed/disabled conditional alternatives cannot widen the pool.
	candidates := []config.Model{}
	disabled, requestDisabled, unavailable, conditioned, needTags := false, false, false, false, false
	for _, declared := range c.Models {
		model, ok := c.ServedModel(declared)
		if !ok || model.Disabled || model.AutoRoute != nil || !model.Supports("responses") || !allowed(k, declared.ID) {
			continue
		}
		when := config.ModelHasTargetWhen(&model)
		conditioned = conditioned || when
		if when && !c.Features["conditional_routing"] {
			disabled = true
			continue
		}
		if config.ModelHasTargetRequestWhen(&model) && !c.Features["request_attribute_routing"] {
			requestDisabled = true
			continue
		}
		if modelNeedsConditionTags(&model) && !c.Features["usage_tags"] {
			unavailable = true
			continue
		}
		needTags = needTags || modelNeedsConditionTags(&model) || c.Features["tag_routing"] && modelHasLegacyTargetTags(&model)
		candidates = append(candidates, model)
	}
	u := usageFor(r)
	if conditioned && (u == nil || u.keyID == "") {
		s.fail(w, r, 503, "conditional_routing_unavailable", "Authenticated routing context unavailable", errNoUsageContext)
		return nil
	}
	if needTags && !s.captureUsageTags(w, r) {
		return nil
	}
	var tags map[string]string
	if u != nil {
		tags = u.tags
	}
	eligible := []config.Model{}
	healthBlocked := false
	for _, model := range candidates {
		filtered, code := eligibleTargets(c, &model, k.ID, k.Team, tags, nil)
		if code == "" {
			healthy, err := s.healthyTargetSet(r.Context(), c, filtered)
			if err != nil {
				if errors.Is(err, errHealthUnavailable) {
					healthBlocked = true
					continue
				}
				s.fail(w, r, 503, "health_state_unavailable", "Target health state unavailable", safeResilienceCause(err))
				return nil
			}
			eligible = append(eligible, *healthy)
		}
	}
	if len(eligible) == 0 && healthBlocked {
		// gateway:problem-policy health refuses all available new object homes
		problem(w, 503, "target_unhealthy", "No eligible home has admissible health")
		return nil
	}
	if len(eligible) == 0 && conditioned {
		code := "no_target_for_conditions"
		if disabled {
			code = "conditional_routing_disabled"
		} else if requestDisabled {
			code = "request_attribute_routing_disabled"
		} else if unavailable {
			code = "conditional_routing_tags_unavailable"
		}
		s.targetConditionFailure(w, r, code)
		return nil
	}
	copy := *c
	copy.Models = eligible
	return statefulHome(w, &copy, k, "", title, plural, singular)
}
