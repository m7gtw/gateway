package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The MCP Apps content policy (mcp_execution.apps) at run time: the policy
// in force with the source of each value, the YAML base and the runtime
// override. PUT replaces the policy as a whole at the configuration version
// the editor read; DELETE returns to the YAML. A change applies from the
// next request on every replica after its configuration refresh; a request
// already running keeps the policy it started with (decideMCPApps).

func (s *Server) mcpAppsSettingsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/mcp/apps/settings", s.getMCPAppsSettings)
	mux.HandleFunc("PUT /api/admin/mcp/apps/settings", func(w http.ResponseWriter, r *http.Request) { s.writeMCPAppsSettings(w, r, false) })
	mux.HandleFunc("DELETE /api/admin/mcp/apps/settings", func(w http.ResponseWriter, r *http.Request) { s.writeMCPAppsSettings(w, r, true) })
}

func (s *Server) mcpAppsSettingsReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features["mcp_apps"] {
		problem(w, 404, "feature_disabled", "MCP Apps is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}

func (s *Server) getMCPAppsSettings(w http.ResponseWriter, r *http.Request) {
	if !s.mcpAppsSettingsReady(w, r, false) {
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
	apps := c.MCPExecution.Apps
	effective := apps.Effective()
	adminJSONResponse(w, map[string]any{"version": version,
		"apps":     config.MCPAppsPolicy{MaxResourceBytes: effective.MaxResourceBytes, AllowedDomains: effective.AllowedDomains, Permissions: effective.Permissions, ComposedAppOnlyTools: effective.ComposedAppOnlyTools},
		"override": apps.Override(), "yaml": s.base.MCPExecution.Apps.BasePolicy(), "sources": apps.Sources(),
		"restart_required": false, "applies_to": "next_request"})
}

func (s *Server) writeMCPAppsSettings(w http.ResponseWriter, r *http.Request, revert bool) {
	if !s.mcpAppsSettingsReady(w, r, true) {
		return
	}
	raw, ok := readAdminJSONObject(w, r, 32<<10)
	if !ok {
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for name := range fields {
		if name != "version" && (revert || name != "apps") {
			problem(w, 400, "invalid_mcp_apps_settings", "MCP Apps settings take version and, for PUT, the whole apps policy")
			return
		}
	}
	var input struct {
		Version *int64                `json:"version"`
		Apps    *config.MCPAppsPolicy `json:"apps"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		problem(w, 400, "invalid_mcp_apps_settings", "Invalid MCP Apps settings: "+mcpAppsSettingsError(err))
		return
	}
	if input.Version == nil || *input.Version < 0 || !revert && input.Apps == nil {
		problem(w, 400, "invalid_mcp_apps_settings", "Version required; PUT requires the whole apps policy; DELETE accepts version only")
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
	if candidate.MCPExecution.Apps, err = s.base.MCPExecution.Apps.WithPolicy(input.Apps); err != nil {
		problem(w, 400, "invalid_mcp_apps_settings", "Invalid MCP Apps settings: "+err.Error())
		return
	}
	if err = candidate.ValidateCandidate(); err != nil {
		problem(w, 400, "invalid_mcp_apps_settings", "MCP Apps settings are not valid within the configuration")
		return
	}
	actor, _ := s.readSession(r)
	_, changed, err := s.store.SetMCPAppsPolicy(store.WithAuditActor(ctx, actor.UserID), input.Apps, *input.Version, requestIDOf(r))
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration update unavailable", err)
		return
	}
	if changed {
		if err = s.RefreshControl(ctx); err != nil {
			s.fail(w, r, 503, "configuration_sync_pending", "Update committed; refresh configuration before retrying", err)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// mcpAppsSettingsError keeps a validation message, which names only
// settings and bounds, and hides decoder internals.
func mcpAppsSettingsError(err error) string {
	msg := err.Error()
	if strings.HasPrefix(msg, "mcp_execution.apps") || strings.HasPrefix(msg, "unknown mcp_execution.apps") {
		return msg
	}
	return "apps must be one object with every setting"
}
