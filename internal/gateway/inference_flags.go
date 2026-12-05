package gateway

import (
	"github.com/m7gtw/gateway/internal/config"
	"net/http"
)

// Called before authentication, buffering or upstream I/O. A switch cannot
// authorize the caller and a disabled route cannot consume provider quota.
func (s *Server) inferenceEnabled(w http.ResponseWriter, r *http.Request, capability string) bool {
	if !config.InferenceEnabled(s.current(r).Features, capability) {
		problem(w, http.StatusNotFound, "feature_disabled", "Inference capability is disabled")
		return false
	}
	return true
}
