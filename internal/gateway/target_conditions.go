package gateway

import (
	"github.com/m7gtw/gateway/internal/config"
	"net/http"
)

func modelNeedsConditionTags(m *config.Model) bool {
	for _, t := range m.Targets {
		if t.When != nil && len(t.When.Tags) > 0 {
			return true
		}
	}
	return false
}
func modelHasLegacyTargetTags(m *config.Model) bool {
	for _, t := range m.Targets {
		if len(t.Tags) > 0 {
			return true
		}
	}
	return false
}

// eligibility is a pure restriction. Unconditional destinations retain their
// established strategy/fallback eligibility; this does not add a priority tier.
func eligibleTargets(c *config.Config, m *config.Model, keyID, teamID string, tags map[string]string) (*config.Model, string) {
	conditioned := config.ModelHasTargetWhen(m)
	if conditioned && !c.Features["conditional_routing"] {
		return nil, "conditional_routing_disabled"
	}
	conditional := []config.Target{}
	for _, t := range m.Targets {
		if t.When == nil || t.When.Matches(keyID, teamID, tags) {
			conditional = append(conditional, t)
		}
	}
	if len(conditional) == 0 {
		return nil, "no_target_for_conditions"
	}
	targets := conditional
	if c.Features["tag_routing"] && modelHasLegacyTargetTags(m) {
		matching, general := []config.Target{}, []config.Target{}
		for _, t := range conditional {
			if len(t.Tags) == 0 {
				general = append(general, t)
				continue
			}
			match := true
			for name, value := range t.Tags {
				if tags[name] != value {
					match = false
					break
				}
			}
			if match {
				matching = append(matching, t)
			}
		}
		targets = append(matching, general...)
		if len(targets) == 0 {
			return nil, "no_target_for_tags"
		}
	}
	if !conditioned && (!c.Features["tag_routing"] || !modelHasLegacyTargetTags(m)) {
		return m, ""
	}
	copy := *m
	copy.Targets = targets
	return &copy, ""
}
func (s *Server) targetConditionFailure(w http.ResponseWriter, r *http.Request, code string) {
	switch code {
	case "conditional_routing_disabled":
		// gateway:problem-policy operator flag intentionally refuses conditional work
		problem(w, 503, code, "Conditional routing is disabled")
	case "conditional_routing_tags_unavailable":
		// gateway:problem-policy required admitted-tag policy is disabled
		problem(w, 503, code, "Conditional routing requires admitted usage tags")
	case "no_target_for_tags":
		problem(w, 403, code, "No target of this model serves the request's tags")
	default:
		problem(w, 403, "no_target_for_conditions", "No target of this model serves the authenticated routing context")
	}
}
func (s *Server) tagTargets(w http.ResponseWriter, r *http.Request, m *config.Model) (*config.Model, bool) {
	c := s.current(r)
	conditioned := config.ModelHasTargetWhen(m)
	if conditioned && !c.Features["conditional_routing"] {
		s.targetConditionFailure(w, r, "conditional_routing_disabled")
		return nil, false
	}
	if !conditioned && (!c.Features["tag_routing"] || !modelHasLegacyTargetTags(m)) {
		return s.filterHealthyTargets(w, r, m)
	}
	u := usageFor(r)
	if u == nil || conditioned && u.keyID == "" {
		s.fail(w, r, 503, "conditional_routing_unavailable", "Authenticated routing context unavailable", errNoUsageContext)
		return nil, false
	}
	if modelNeedsConditionTags(m) && !c.Features["usage_tags"] {
		s.targetConditionFailure(w, r, "conditional_routing_tags_unavailable")
		return nil, false
	}
	if modelNeedsConditionTags(m) || c.Features["tag_routing"] && modelHasLegacyTargetTags(m) {
		if !s.captureUsageTags(w, r) {
			return nil, false
		}
	}
	filtered, code := eligibleTargets(c, m, u.keyID, u.team, u.tags)
	if code != "" {
		s.targetConditionFailure(w, r, code)
		return nil, false
	}
	return s.filterHealthyTargets(w, r, filtered)
}
