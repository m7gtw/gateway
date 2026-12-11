package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
)

type featureAdmissionKey struct{}
type featureAdmission struct {
	team   string
	rights map[string]bool
}
type featureRightsReader interface {
	TeamEntitlementRights(context.Context, config.PlanEntitlementsConfig, string) ([]string, error)
}

func (s *Server) readFeatureAdmission(ctx context.Context, c *config.Config, key *config.Key) (*featureAdmission, error) {
	if !c.Features["feature_plan_entitlements"] {
		return nil, nil
	}
	if key == nil || key.Team == "" {
		return &featureAdmission{rights: map[string]bool{}}, nil
	}
	reader, ok := s.identityRepository().(featureRightsReader)
	if !ok {
		return nil, fmt.Errorf("feature entitlement storage unavailable")
	}
	ctx, cancel := s.admissionContext(ctx)
	defer cancel()
	rights, err := reader.TeamEntitlementRights(ctx, c.EntitlementPolicy(), key.Team)
	if err != nil {
		return nil, err
	}
	out := &featureAdmission{team: key.Team, rights: map[string]bool{}}
	for _, right := range rights {
		out.rights[right] = true
	}
	return out, nil
}

// Every callerFor invocation replaces inherited state, including internal calls.
// Realtime responses use readFeatureAdmission directly, never handshake grants.
func (s *Server) admitFeaturePlan(w http.ResponseWriter, r *http.Request, key *config.Key, scope string) bool {
	access, err := s.readFeatureAdmission(r.Context(), s.current(r), key)
	if err != nil {
		s.fail(w, r, 503, "entitlement_unavailable", "Feature plan lookup unavailable", err)
		return false
	}
	*r = *r.WithContext(context.WithValue(r.Context(), featureAdmissionKey{}, access))
	for _, right := range publicFeatureRights(r, scope, s.current(r)) {
		if key != nil && key.GuardrailCall && right == "moderations" {
			continue
		}
		if !s.requireFeatureRight(w, r, key, right) {
			return false
		}
	}
	return true
}
func publicFeatureRights(r *http.Request, scope string, c *config.Config) []string {
	rights := []string{}
	if flag, ok := config.InferenceCapabilityFlags[strings.TrimPrefix(scope, "route:")]; strings.HasPrefix(scope, "route:") && ok {
		rights = append(rights, flag)
	}
	switch {
	case strings.HasPrefix(scope, "batches:"):
		rights = append(rights, "batches")
	case strings.HasPrefix(scope, "vectors:") || strings.HasPrefix(scope, "vector_stores:"):
		rights = append(rights, "vector_stores")
	case strings.HasPrefix(scope, "prompts:"):
		rights = append(rights, "prompt_registry", "prompt_api")
		if scope == "prompts:render" {
			rights = append(rights, "prompt_api_render")
		}
	case strings.HasPrefix(scope, "evals:"):
		rights = append(rights, "evals", "evals_public_api")
	case scope == "scores:write":
		rights = append(rights, "evals")
	case scope == "agents:invoke":
		// GET /v1/agents lists every protocol the team's plan includes and
		// checks the rights itself (listAgentsKey).
		switch {
		case strings.HasPrefix(r.URL.Path, "/ag-ui/"):
			rights = append(rights, "ag_ui_agents")
		case r.URL.Path != "/v1/agents":
			rights = append(rights, "a2a_agents")
		}
	case scope == "traces:write":
		// With otlp_ingest (an operator control) POST /v1/traces
		// takes application spans and needs no tenant right; a transcript
		// upload then asks for its own rights itself. Without it the route
		// is the transcript ingest.
		if c == nil || !c.Features[otlpIngestFlag] {
			rights = append(rights, "agent_sessions", agentRecognitionFlag)
		}
	case scope == "traces:read" || scope == "evaluations:read" || scope == "evaluators:read" || scope == "evaluators:write" || scope == "reviews:read" || scope == "reviews:write":
		rights = append(rights, publicTraceAPIFlag)
		if strings.HasPrefix(scope, "evaluat") || strings.HasPrefix(scope, "reviews:") {
			rights = append(rights, "evals")
		}
	case scope == "skills:install":
		rights = append(rights, "skill_registry", "skill_marketplace")
	case scope == "mcp:read":
		rights = append(rights, "mcp_registry")
	case scope == "mcp:execute":
		rights = append(rights, "mcp_registry", "mcp_execution")
	}
	path := r.URL.Path
	switch {
	case strings.HasPrefix(path, "/v1/conversations"):
		rights = append(rights, "conversations")
	case strings.HasPrefix(path, "/v1/containers"):
		rights = append(rights, "containers")
	case strings.HasPrefix(path, "/v1/realtime/client_secrets"):
		rights = append(rights, "realtime_client_secrets")
	case strings.HasPrefix(path, "/v1/responses/") && path != "/v1/responses/input_tokens" && path != "/v1/responses/compact":
		rights = append(rights, "responses_lifecycle")
	case path == "/v1/model/info":
		rights = append(rights, "model_info")
	}
	return rights
}
func (s *Server) requireFeatureRight(w http.ResponseWriter, r *http.Request, key *config.Key, right string) bool {
	if !s.current(r).Features["feature_plan_entitlements"] {
		return true
	}
	if !config.TenantPlanFeature(right) {
		s.fail(w, r, 503, "entitlement_unavailable", "Operation has no tenant feature policy", fmt.Errorf("unmapped tenant feature"))
		return false
	}
	access, _ := r.Context().Value(featureAdmissionKey{}).(*featureAdmission)
	if access == nil || key == nil || access.team != key.Team {
		var err error
		access, err = s.readFeatureAdmission(r.Context(), s.current(r), key)
		if err != nil {
			s.fail(w, r, 503, "entitlement_unavailable", "Feature plan lookup unavailable", err)
			return false
		}
		*r = *r.WithContext(context.WithValue(r.Context(), featureAdmissionKey{}, access))
	}
	if access == nil || !access.rights[right] {
		problem(w, 403, "entitlement_forbidden", "Team and organization plans do not include this feature")
		return false
	}
	return true
}

// hasFeatureRight reports whether the caller's plan includes right, without
// answering; callerFor already read the plan. Without plan entitlements
// every right is included.
func (s *Server) hasFeatureRight(r *http.Request, key *config.Key, right string) bool {
	if !s.current(r).Features["feature_plan_entitlements"] {
		return true
	}
	access, _ := r.Context().Value(featureAdmissionKey{}).(*featureAdmission)
	return access != nil && key != nil && access.team == key.Team && access.rights[right]
}

func modelFeatureRights(c *config.Config, m *config.Model, capability string) []string {
	out := []string{}
	if m.Passthrough != nil && m.Passthrough.EffectiveUsageProfile() != "none" {
		out = append(out, "provider_passthrough_usage")
	}
	if m.AutoRoute != nil && c.Features["auto_routing"] {
		out = append(out, "auto_routing")
		if m.AutoRoute.EmbeddingModel != "" {
			out = append(out, "embeddings")
		}
		if m.AutoRoute.Strategy == config.AutoRouteTrajectory && c.Features["tool_aware_routing"] {
			out = append(out, "tool_aware_routing")
		}
		if _, ok := sessionHoldAlias(c, m); ok {
			out = append(out, "auto_route_session_hold")
		}
	}
	if m.SemanticCache != nil && m.SemanticCache.Enabled && c.Features["semantic_cache"] && capability == "chat" {
		out = append(out, "semantic_cache")
		if m.SemanticCache.EmbeddingModel != "" {
			out = append(out, "embeddings")
		}
	}
	if m.LatencyRouting != nil && c.Features["latency_routing"] {
		out = append(out, "latency_routing")
	}
	if m.AdaptiveRouting != nil && c.Features["adaptive_routing"] {
		out = append(out, "adaptive_routing")
	}
	if m.Affinity != nil && c.Features["routing_affinity"] {
		out = append(out, "routing_affinity")
	}
	if m.Canary != nil && c.Features["canary_routing"] {
		out = append(out, "canary_routing")
	}
	if m.PromptCompression != nil && c.Features["prompt_compression"] && capability == "chat" {
		out = append(out, "prompt_compression")
	}
	if m.ContextOverflow != nil && c.Features["context_overflow"] && (capability == "chat" || capability == "messages" || capability == "responses") {
		out = append(out, "context_overflow")
	}
	if m.RoutingStrategy != "" && c.Features["routing_strategies"] {
		out = append(out, "routing_strategies")
	}
	if c.Features["weighted_routing"] {
		for _, target := range m.Targets {
			if target.Weight != nil {
				out = append(out, "weighted_routing")
				break
			}
		}
	}
	if m.Retry != nil && c.Features["inference_retries"] {
		out = append(out, "inference_retries")
	}
	if (m.ContextWindowFallback != "" || m.ContentPolicyFallback != "") && c.Features["semantic_fallbacks"] {
		out = append(out, "semantic_fallbacks")
	}
	return out
}
func (s *Server) requireModelFeatures(w http.ResponseWriter, r *http.Request, key *config.Key, m *config.Model, capability string) bool {
	if !s.systemPromptProfile(w, r, m, capability) {
		return false
	}
	if key != nil && key.GuardrailCall {
		return true
	}
	for _, right := range modelFeatureRights(s.current(r), m, capability) {
		if !s.requireFeatureRight(w, r, key, right) {
			return false
		}
	}
	return true
}
func modelPlanVisible(r *http.Request, c *config.Config, m *config.Model) bool {
	if !c.Features["feature_plan_entitlements"] {
		return true
	}
	access, _ := r.Context().Value(featureAdmissionKey{}).(*featureAdmission)
	if access == nil {
		return false
	}
	caps := m.Capabilities
	if len(caps) == 0 {
		caps = []string{"chat"}
	}
	for _, capability := range caps {
		if planGrantsCapability(access, c, m, capability) {
			return true
		}
	}
	return false
}

// modelPlanAllows is modelPlanVisible for one capability: the team plan
// grants that inference right and every right the model needs for it.
func modelPlanAllows(r *http.Request, c *config.Config, m *config.Model, capability string) bool {
	if !c.Features["feature_plan_entitlements"] {
		return true
	}
	access, _ := r.Context().Value(featureAdmissionKey{}).(*featureAdmission)
	return access != nil && planGrantsCapability(access, c, m, capability)
}

func planGrantsCapability(access *featureAdmission, c *config.Config, m *config.Model, capability string) bool {
	if !config.InferenceEnabled(c.Features, capability) || !access.rights[config.InferenceCapabilityFlags[capability]] {
		return false
	}
	for _, right := range modelFeatureRights(c, m, capability) {
		if !access.rights[right] {
			return false
		}
	}
	return true
}

// Responses can consume state through the body, without a resource CRUD URL.
// In feature-plan mode explicitly store:false is the stateless profile.
func (s *Server) requireResponseBodyFeatures(w http.ResponseWriter, r *http.Request, k *config.Key, body map[string]json.RawMessage) bool {
	if !s.current(r).Features["feature_plan_entitlements"] {
		return true
	}
	if responseFieldPresent(body["conversation"]) && !s.requireFeatureRight(w, r, k, "conversations") {
		return false
	}
	// Counting tokens and compacting store nothing: neither takes store.
	countOnly := r.URL.Path == "/v1/responses/input_tokens" || r.URL.Path == "/v1/responses/compact"
	stored := true
	_ = json.Unmarshal(body["store"], &stored)
	var background bool
	_ = json.Unmarshal(body["background"], &background)
	if responseFieldPresent(body["previous_response_id"]) || !countOnly && (stored || background) {
		if !s.requireFeatureRight(w, r, k, "responses_lifecycle") {
			return false
		}
	}
	refs, _ := containerRefs(body)
	usesContainers := len(refs) > 0
	var tools []struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(body["tools"], &tools)
	for _, tool := range tools {
		usesContainers = usesContainers || tool.Type == "code_interpreter"
	}
	if usesContainers && !s.requireFeatureRight(w, r, k, "containers") {
		return false
	}
	return true
}
