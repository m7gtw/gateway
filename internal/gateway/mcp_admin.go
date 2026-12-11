package gateway

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

var safeMCPID = lazyregexp.New(`^[a-z][a-z0-9_-]{0,63}$`)

func (s *Server) mcpManagementEnabled(w http.ResponseWriter, r *http.Request) bool {
	if !s.requireSession(w, r, true) {
		return false
	}
	if !s.current(r).Features["mcp_management"] {
		problem(w, 404, "feature_disabled", "MCP management is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration storage unavailable", errNoStorage)
		return false
	}
	return true
}

func (s *Server) upsertMCP(w http.ResponseWriter, r *http.Request) {
	if !s.mcpManagementEnabled(w, r) {
		return
	}
	id := r.PathValue("id")
	if !safeMCPID.MatchString(id) {
		problem(w, 400, "invalid_mcp_server", "Invalid MCP server ID")
		return
	}
	var input struct {
		Version int64            `json:"version"`
		Server  config.MCPServer `json:"server"`
	}
	if !decodeIdentity(w, r, &input) {
		return
	}
	input.Server.Name = strings.TrimSpace(input.Server.Name)
	if input.Server.ID != id || !config.ValidMCPTransport(input.Server.Transport) || input.Server.Source != "" {
		problem(w, 400, "invalid_mcp_server", "Invalid MCP server payload")
		return
	}
	u, err := url.Parse(input.Server.URL)
	if err != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		problem(w, 422, "invalid_mcp_server", "MCP URL must not contain query or fragment")
		return
	}
	c, err := cloneConfig(s.current(r))
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	exists := false
	for i := range c.MCP {
		if c.MCP[i].ID == id {
			exists = true
			if c.MCP[i].URL != sanitizedURL(c.MCP[i].URL) {
				problem(w, 422, "invalid_mcp_server", "YAML MCP URL contains hidden query or fragment; remove it before editing")
				return
			}
			c.MCP[i] = input.Server
			break
		}
	}
	if !exists {
		c.MCP = append(c.MCP, input.Server)
	}
	if err := c.Validate(); err != nil {
		problem(w, 422, "invalid_mcp_server", err.Error())
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	version, err := s.store.UpsertMCP(ctx, input.Server, input.Version, requestIDOf(r))
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if err != nil {
		s.failAs(w, r, "mcp_update_failed", 503, "storage_unavailable", "MCP update failed", err, slog.String("server", id))
		return
	}
	if err := s.RefreshControl(ctx); err != nil {
		s.failAs(w, r, "config_refresh_failed", 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if !exists {
		w.WriteHeader(201)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"version": version, "server": map[string]any{"id": id, "name": input.Server.Name, "transport": input.Server.Transport, "url": input.Server.URL, "scopes": input.Server.Scopes, "disabled": input.Server.Disabled, "source": "console"}})
}

func (s *Server) deleteMCP(w http.ResponseWriter, r *http.Request) {
	if !s.mcpManagementEnabled(w, r) {
		return
	}
	id := r.PathValue("id")
	if !safeMCPID.MatchString(id) {
		problem(w, 400, "invalid_mcp_server", "Invalid MCP server ID")
		return
	}
	var input struct {
		Version int64 `json:"version"`
	}
	if !decodeIdentity(w, r, &input) {
		return
	}
	c, err := cloneConfig(s.current(r))
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	index := -1
	for i := range c.MCP {
		if c.MCP[i].ID == id {
			index = i
			break
		}
	}
	if index < 0 {
		problem(w, 404, "mcp_server_not_found", "MCP server not found")
		return
	}
	if c.MCP[index].Source != "console" {
		problem(w, 409, "yaml_owned", "MCP server is controlled by YAML")
		return
	}
	// A guardrail that names the server (mcp:<id>) keeps it: without it the
	// configuration would not load on any replica. A YAML server comes back
	// when its override goes.
	c.MCP = append(c.MCP[:index], c.MCP[index+1:]...)
	for _, base := range s.base.MCP {
		if base.ID == id {
			c.MCP = append(c.MCP, base)
		}
	}
	if err = c.Validate(); err != nil {
		problem(w, 422, "mcp_server_in_use", err.Error())
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	_, err = s.store.DeleteMCPOverride(ctx, id, input.Version, requestIDOf(r))
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before deleting")
		return
	}
	if errors.Is(err, store.ErrMCPNotFound) {
		problem(w, 404, "mcp_server_not_found", "MCP override not found")
		return
	}
	if err != nil {
		s.failAs(w, r, "mcp_delete_failed", 503, "storage_unavailable", "MCP deletion failed", err, slog.String("server", id))
		return
	}
	if err := s.RefreshControl(ctx); err != nil {
		s.failAs(w, r, "config_refresh_failed", 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	w.WriteHeader(204)
}
