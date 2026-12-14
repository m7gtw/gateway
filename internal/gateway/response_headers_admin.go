package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// server.response_headers at run time: the admin API and the console store
// the whole block as a runtime policy (gateway_policy_overrides), which
// every replica applies from the next request after its configuration
// refresh. Every part is read per request (addResponseDetails, the cost
// writers, the quota admission), so nothing captured at startup goes
// stale; the YAML block stays the base a revert returns to.

func (s *Server) responseHeadersRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/response-headers/settings", s.getResponseHeadersSettings)
	mux.HandleFunc("PUT /api/admin/response-headers/settings", func(w http.ResponseWriter, r *http.Request) { s.writeResponseHeadersSettings(w, r, false) })
	mux.HandleFunc("DELETE /api/admin/response-headers/settings", func(w http.ResponseWriter, r *http.Request) { s.writeResponseHeadersSettings(w, r, true) })
}

func (s *Server) responseHeadersReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}

// getResponseHeadersSettings serves the block in force, the stored override
// or null, the YAML block, each part's source and the configuration
// version.
func (s *Server) getResponseHeadersSettings(w http.ResponseWriter, r *http.Request) {
	if !s.responseHeadersReady(w, r, false) {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.controlMu.Lock()
	c, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	h := c.Server.ResponseHeaders
	adminJSONResponse(w, map[string]any{"version": version, "response_headers": h.Policy(), "override": h.Override(), "yaml": s.base.Server.ResponseHeaders.Policy(), "sources": h.Sources(), "restart_required": false, "applies_to": "next_request"})
}

func (s *Server) writeResponseHeadersSettings(w http.ResponseWriter, r *http.Request, revert bool) {
	if !s.responseHeadersReady(w, r, true) {
		return
	}
	raw, ok := readAdminJSONObject(w, r, 4<<10)
	if !ok {
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for name := range fields {
		if name != "version" && (revert || name != "response_headers") {
			problem(w, 400, "invalid_response_headers_settings", "Response header settings take version and, for PUT, the whole response_headers block")
			return
		}
	}
	var input struct {
		Version *int64                        `json:"version"`
		Policy  *config.ResponseHeadersPolicy `json:"response_headers"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		problem(w, 400, "invalid_response_headers_settings", "Invalid response header settings: "+responseHeadersSettingsError(err))
		return
	}
	if input.Version == nil || *input.Version < 0 || !revert && input.Policy == nil {
		problem(w, 400, "invalid_response_headers_settings", "Version required; PUT requires the whole response_headers block; DELETE accepts version only")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.controlMu.Lock()
	base := s.config.Load()
	s.controlMu.Unlock()
	candidate, err := cloneConfig(base)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	if candidate.Server.ResponseHeaders, err = s.base.Server.ResponseHeaders.WithPolicy(input.Policy); err != nil {
		problem(w, 400, "invalid_response_headers_settings", "Invalid response header settings: "+err.Error())
		return
	}
	if err = candidate.ValidateCandidate(); err != nil {
		problem(w, 400, "invalid_response_headers_settings", "Response header settings are not valid within the configuration")
		return
	}
	actor, _ := s.readSession(r)
	_, changed, err := s.store.SetResponseHeadersPolicy(store.WithAuditActor(ctx, corekit.ConsoleActor(actor)), input.Policy, *input.Version, requestIDOf(r))
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration update unavailable", err)
		return
	}
	if changed {
		s.log.InfoContext(ctx, "response_headers_policy_changed", "request_id", requestIDOf(r), "reverted", revert)
		if err = s.RefreshControl(ctx); err != nil {
			s.fail(w, r, 503, "configuration_sync_pending", "Update committed; refresh configuration before retrying", err)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// responseHeadersSettingsError keeps a validation message, which names only
// settings, and hides decoder internals.
func responseHeadersSettingsError(err error) string {
	msg := err.Error()
	if strings.HasPrefix(msg, "response_headers") || strings.HasPrefix(msg, "unknown response_headers") || strings.HasPrefix(msg, "server.response_headers") {
		return msg
	}
	return "response_headers must be one object with every setting"
}
