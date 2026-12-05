package gateway

import (
	"encoding/json"
	"net/http"
)

// adminImageInputs is the read-only view of image input translation and
// server-side download: the two flags and the effective download
// bounds. The settings are YAML (image_inputs.download).
func (s *Server) adminImageInputs(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	c := s.current(r)
	if !c.Features["image_input_translation"] && !c.Features["image_url_download"] {
		problem(w, 404, "feature_disabled", "Image input translation is disabled")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	_ = json.NewEncoder(w).Encode(imageDownloadSummary(c))
}
