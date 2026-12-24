package gateway

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"net/http"
	"strconv"
)

// requestAttributes reads what request conditions compare (targets[].when
// .request) from a Chat Completions, Messages or Responses body: whether it
// declares tools, carries image input or streams, and its output limit. It
// reads types and one number; no content is copied or kept.
//
// Images fails closed: it is true for an image part and also for a part
// the scan cannot tell is text (a type it does not know, a member that
// carries media), so a target kept for requests without images is never
// chosen for one that may carry one.
func requestAttributes(capability string, body map[string]json.RawMessage) *config.RequestAttributes {
	out := &config.RequestAttributes{Stream: isStream(body), Images: requestParts(capability, body)&(modalityImage|modalityUnclear) != 0}
	declares := func(member string) bool {
		var list []json.RawMessage
		return json.Unmarshal(body[member], &list) == nil && len(list) > 0
	}
	out.Tools = declares("tools")
	limit := body["max_tokens"]
	switch capability {
	case "responses":
		limit = body["max_output_tokens"]
	case "chat":
		// The older name for tools still declares them.
		out.Tools = out.Tools || declares("functions")
		// The newer name wins when a client sends both, as upstream; a
		// null one is absent and leaves the older name in charge.
		if raw := body["max_completion_tokens"]; len(raw) > 0 && string(raw) != "null" {
			limit = raw
		}
	}
	if len(limit) > 0 && string(limit) != "null" {
		// A whole number as the JSON text has it: 4096.0, "4096" and 1e3
		// are not read as limits, so no threshold matches them.
		n, err := strconv.ParseInt(string(limit), 10, 64)
		out.MaxTokens, out.MaxTokensSet, out.MaxTokensInvalid = n, err == nil && n >= 0, err != nil || n < 0
	}
	return out
}

// requestConditionAttributes reads the attributes only for a model that
// has a request condition, so every other request pays nothing.
func requestConditionAttributes(m *config.Model, capability string, body map[string]json.RawMessage) *config.RequestAttributes {
	if body == nil || capability != "chat" && capability != "messages" && capability != "responses" || !config.ModelHasTargetRequestWhen(m) {
		return nil
	}
	return requestAttributes(capability, body)
}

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
//
// request is what the surface read of the request for request conditions,
// nil where none is read: a target with a request condition is then not
// eligible, and never unrestricted.
func eligibleTargets(c *config.Config, m *config.Model, keyID, teamID string, tags map[string]string, request *config.RequestAttributes) (*config.Model, string) {
	conditioned := config.ModelHasTargetWhen(m)
	if conditioned && !c.Features["conditional_routing"] {
		return nil, "conditional_routing_disabled"
	}
	if config.ModelHasTargetRequestWhen(m) && !c.Features["request_attribute_routing"] {
		return nil, "request_attribute_routing_disabled"
	}
	conditional := []config.Target{}
	for _, t := range m.Targets {
		if t.When == nil || t.When.Matches(keyID, teamID, tags, request) {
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
	case "request_attribute_routing_disabled":
		// gateway:problem-policy operator flag intentionally refuses request-conditioned work
		problem(w, 503, code, "Request attribute routing is disabled")
	case "conditional_routing_tags_unavailable":
		// gateway:problem-policy required admitted-tag policy is disabled
		problem(w, 503, code, "Conditional routing requires admitted usage tags")
	case "no_target_for_tags":
		problem(w, 403, code, "No target of this model serves the request's tags")
	default:
		problem(w, 403, "no_target_for_conditions", "No target of this model serves the authenticated routing context")
	}
}
func (s *Server) tagTargets(w http.ResponseWriter, r *http.Request, m *config.Model, request *config.RequestAttributes) (*config.Model, bool) {
	c := s.current(r)
	if probe := modelTestTargetFor(r); probe != nil {
		if c != probe.snapshot || m.ID != probe.model.ID || probe.index >= len(m.Targets) {
			problem(w, 409, "model_test_target_changed", "The tested route changed. Refresh the catalog and try again.")
			return nil, false
		}
		// Keep this target's admission and wire policy. A retry, alternate
		// alias or shadow must never turn its failure into a passing test.
		pinned := *m
		pinned.Targets = m.Targets[probe.index : probe.index+1 : probe.index+1]
		pinned.Retry, pinned.Affinity, pinned.Canary = nil, nil, nil
		pinned.LatencyRouting, pinned.AdaptiveRouting, pinned.ContextOverflow = nil, nil, nil
		pinned.ContextWindowFallback, pinned.ContentPolicyFallback = "", ""
		m = &pinned
	}
	conditioned := config.ModelHasTargetWhen(m)
	if conditioned && !c.Features["conditional_routing"] {
		s.targetConditionFailure(w, r, "conditional_routing_disabled")
		return nil, false
	}
	if config.ModelHasTargetRequestWhen(m) && !c.Features["request_attribute_routing"] {
		s.targetConditionFailure(w, r, "request_attribute_routing_disabled")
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
	filtered, code := eligibleTargets(c, m, u.keyID, u.team, u.tags, request)
	if code != "" {
		s.targetConditionFailure(w, r, code)
		return nil, false
	}
	return s.filterHealthyTargets(w, r, filtered)
}
