package gateway

import (
	"github.com/m7gtw/gateway/internal/config"
	"net/http"
)

func (s *Server) requireEntitlement(w http.ResponseWriter, r *http.Request, key *config.Key, right string) bool {
	if !config.ValidEntitlementRight(right) {
		problem(w, 403, "entitlement_forbidden", "Operation has no supported plan entitlement")
		return false
	}
	if s.current(r).Features["feature_plan_entitlements"] {
		return s.requireFeatureRight(w, r, key, right)
	}
	if !s.current(r).Features["plan_entitlements"] {
		return true
	}
	if key == nil || key.Team == "" {
		problem(w, 403, "entitlement_forbidden", "An active team plan is required for this operation")
		return false
	}
	if s.identityRepository() == nil {
		s.fail(w, r, 503, "entitlement_unavailable", "Plan entitlement storage unavailable", errNoStorage)
		return false
	}
	ctx, cancel := s.admissionContext(r.Context())
	defer cancel()
	granted, err := s.identityRepository().TeamEntitled(ctx, s.current(r).EntitlementPolicy(), key.Team, right)
	if err != nil {
		s.fail(w, r, 503, "entitlement_unavailable", "Plan entitlement lookup temporarily unavailable", err)
		return false
	}
	if !granted {
		problem(w, 403, "entitlement_forbidden", "Team plan does not include this operation")
		return false
	}
	return true
}

// cacheCandidate is also used by prepareExactCache; the entitlement check must
// run before reading a cached response, with the already-authorized caller.
func (s *Server) enforceCacheEntitlement(w http.ResponseWriter, r *http.Request, key *config.Key, model *config.Model, capability string, payload []byte) bool {
	if !s.current(r).Features["exact_cache"] || !cacheCandidate(r, model, capability, payload) {
		return true
	}
	return s.requireEntitlement(w, r, key, "exact_cache")
}
