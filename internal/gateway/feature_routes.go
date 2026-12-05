package gateway

import "net/http"

// featureRoute answers 404 feature_disabled when a catalog flag is off; it
// reads the flag with its catalog default (config.FeatureOn).
func (s *Server) featureRoute(w http.ResponseWriter, r *http.Request, id, name string) bool {
	if s.current(r).FeatureOn(id) {
		return true
	}
	problem(w, 404, "feature_disabled", name+" is disabled")
	return false
}
