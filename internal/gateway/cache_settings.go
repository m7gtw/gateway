package gateway

import "github.com/m7gtw/gateway/internal/config"

type cacheProcessSettings struct {
	Backend  *string               `json:"backend"`
	Enabled  bool                  `json:"enabled"`
	State    string                `json:"state"`
	Settings []config.CacheSetting `json:"settings"`
}
type cacheSettingsSummary struct {
	Configured config.CachePolicySummary `json:"configured"`
	Process    cacheProcessSettings      `json:"process"`
}

func (s *Server) cacheSettingsSnapshot(c *config.Config) cacheSettingsSummary {
	out := cacheSettingsSummary{Configured: c.CacheBackend.PolicySummary(false)}
	unknown := config.CacheBackendConfig{Backend: "unavailable"}.PolicySummary(true)
	out.Process = cacheProcessSettings{State: "unavailable", Settings: unknown.Settings}
	s.cacheApply.mu.Lock()
	defer s.cacheApply.mu.Unlock()
	m := s.exactCache.Load()
	if m == nil {
		return out
	}
	if m.initErr != nil || m.limits.Kind() != "memory" && (m.remote == nil || m.remote.Kind() != m.limits.Kind()) {
		out.Process.State = "invalid"
		return out
	}
	installed := m.limits.PolicySummary(true)
	if installed.Backend == nil {
		out.Process.State = "invalid"
		return out
	}
	out.Process.Backend, out.Process.Settings, out.Process.State = installed.Backend, installed.Settings, "constructed"
	if s.cacheApply.status.State == "pending_retry" {
		out.Process.State = "pending_retry"
	}
	out.Process.Enabled = c.Features["exact_cache"] && (*installed.Backend == "memory" || c.Features["distributed_exact_cache"])
	return out
}

func (s *Server) infrastructureView(c *config.Config) map[string]any {
	view := infrastructureView(c, s.limits)
	// logging.request_events, under infrastructure.logging like the
	// YAML block, as read at startup, and whether this
	// process has the writer: the setting alone does not prove it.
	logging, _ := view["logging"].(map[string]any)
	logging["request_events"] = map[string]any{"destination": c.Logging.RequestEventsMode(), "source": c.Logging.RequestEventsSource(), "default": config.RequestEventsOff, "restart_required": true, "active": s.requestEvents != nil, "schema_version": RequestEventSchemaVersion, "queue_capacity": requestEventQueueSize}
	// logging.write_mode as read at startup, and whether this process
	// writes its log through the asynchronous queue.
	logging["write_mode"] = s.logWritesView(c)
	if c.Features["boot_settings_view"] {
		view["cache_settings"] = s.cacheSettingsSnapshot(c)
	}
	// The configuration sync of the replica that answered: how old its
	// configuration is and how long an emergency stop takes to reach it.
	view["control_sync"] = s.controlSyncView()
	return view
}
