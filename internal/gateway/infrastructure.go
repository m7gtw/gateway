package gateway

import (
	"github.com/m7gtw/gateway/internal/config"
	"time"
)

// infrastructureView is an explicit allowlist. URLs, hosts, environment names,
// credential material and mounted secret paths never enter the console.
func infrastructureView(c *config.Config, l config.AdmissionLimits) map[string]any {
	sources := map[string]string{"max_buffered_request_mib": l.BufferedRequestSource}
	var count, buffer, percent, reservation, over any
	if l.Enabled {
		count, buffer, percent, reservation, over = l.RelayStreams, l.RelayBufferBytes>>20, l.MemoryPercent, l.StreamReservationBytes>>10, l.OverShare
		sources["max_relay_streams"], sources["max_relay_buffer_mib"] = l.RelayStreamsSource, l.RelayBufferSource
		sources["admission_memory_percent"], sources["stream_reservation_kib"] = l.MemoryPercentSource, l.StreamReservationSource
	}
	var firstByte, idle, maxDuration, writeStall any
	clockSources := map[string]string{}
	if c.Features["stream_timeouts"] {
		clocks, sources := c.StreamClocks(nil), c.StreamClockSources()
		firstByte, idle, maxDuration, writeStall = clocks.FirstByte.String(), clocks.Idle.String(), clocks.MaxDuration.String(), clocks.WriteStall.String()
		for i, key := range []string{"stream_first_byte_timeout", "stream_idle_timeout", "stream_max_duration", "client_write_stall_timeout"} {
			clockSources[key] = sources[i]
		}
	}
	p := c.Storage.Database.Normalized()
	// A failover URL whose connect_timeout does not fit the request bound:
	// null when the URL lists one host or the timeouts fit.
	var failoverWarning any
	if w, risky := c.Storage.Database.FailoverTimeoutRisk(); risky {
		failoverWarning = w
	}
	// The step bounds and pool shares in effect: a console override adopted
	// at boot is already in c (AdoptStepBounds); the dedicated database
	// settings view (GET /api/admin/database-settings) gives each source.
	shares := c.Storage.Database.ConnectionShares()
	// The bounds applied: a derived admin_timeout (left out, raised to
	// admission_timeout) shows the value derived, not the 5 s default.
	bounds := c.Storage.Database.AppliedStepBounds()
	level := c.Logging.Level
	if level == "" {
		level = "info"
	}
	view := map[string]any{
		"source_ip":      sourceIPView(c),
		"key_rotation":   keyRotationView(c, time.Now()),
		"source":         "Startup YAML / Secret references; infrastructure rollout required",
		"network":        map[string]any{"request_timeout": c.Network.TotalTimeout().String(), "response_header_timeout": c.Network.HeaderTimeout().String(), "connect_timeout": c.Network.DialTimeout().String(), "proxy_configured": c.Network.ProxyURLEnv != "", "custom_ca_configured": c.Network.CAFileEnv != "", "client_certificate_configured": c.Network.ClientCertFileEnv != "", "force_ipv4": c.Network.ForceIPv4, "max_request_body_mib": c.Network.MaxRequestBodyMiB, "client_keepalive_interval": c.Network.ClientKeepaliveInterval, "max_inflight_requests": c.Network.InflightLimit(), "max_buffered_request_mib": l.BufferedRequestBytes >> 20, "inflight_wait": c.Network.AdmissionWait().String(), "stream_admission_enabled": l.Enabled, "max_relay_streams": count, "max_relay_buffer_mib": buffer, "admission_memory_percent": percent, "stream_reservation_kib": reservation, "over_memory_share": over, "memory_limit_mib": l.MemoryLimit >> 20, "admission_sources": sources, "stream_timeouts_enabled": c.Features["stream_timeouts"], "stream_first_byte_timeout": firstByte, "stream_idle_timeout": idle, "stream_max_duration": maxDuration, "client_write_stall_timeout": writeStall, "stream_timeout_sources": clockSources},
		"database":       map[string]any{"engine": string(p.Engine), "engine_source": c.Storage.Database.EngineSource(), "configured": c.Storage.DatabaseURLEnv != "", "max_connections": p.MaxConns, "min_connections": *p.MinConns, "connect_timeout": p.ConnectTimeout, "acquire_timeout": p.AcquireTimeout, "admission_timeout": bounds.AdmissionTimeout, "admin_timeout": bounds.AdminTimeout, "background_timeout": bounds.BackgroundTimeout, "lock_timeout": c.Storage.Database.LockTimeoutText(), "admission_reserved_connections": shares.Reserved, "admin_max_connections": shares.Admin, "background_max_connections": shares.Background, "failover_warning": failoverWarning, "tls_mode": p.TLS.Mode},
		"cache":          map[string]any{"source": cacheSource(c), "backend": c.CacheBackend.Kind(), "shared": c.CacheBackend.Kind() != "memory", "enabled": c.Features["exact_cache"] && (c.CacheBackend.Kind() == "memory" || c.Features["distributed_exact_cache"]), "semantic_shared": c.Features["semantic_cache"] && c.Features["distributed_semantic_cache"]},
		"logging":        map[string]any{"level": level, "format": "json"},
		"telemetry":      c.Telemetry.Summary(c.Features["otlp_logs"], c.Features["otlp_traces"], c.Features["otlp_metrics"]),
		"inference_http": inferenceHTTPView(c),
		// admin.token_login and admin.token_bearer: read at startup
		// like every admin.* field.
		"listen": c.Server.ListenSummary(),
		"admin":  map[string]any{"allow_insecure_http": c.Admin.AllowInsecureHTTP, "allow_insecure_http_source": c.Admin.AllowInsecureHTTPSource(), "token_login": c.Admin.TokenLoginEnabled(), "source": c.Admin.TokenLoginSource(), "default": true, "restart_required": true, "methods": c.ConsoleLoginMethods(), "token_bearer": c.Admin.TokenBearerEnabled(), "token_bearer_source": c.Admin.TokenBearerSource(), "token_bearer_default": false, "login_lockout": loginLockoutView(c.Admin.LoginLockoutPolicy())},
	}
	if c.Features["boot_settings_view"] {
		view["parameter_catalog"] = config.ParameterDefinitions()
		view["settings"] = c.Server.Settings()
		view["lifecycle_settings"] = c.Lifecycle.Settings()
		view["runtime_settings"] = c.Runtime.Summary()
		view["pool_settings"] = c.PoolSettings()
		view["network_settings"] = c.Network.Settings()
		view["database_settings"] = c.Storage.Database.Settings()
		view["logging_settings"] = c.Logging.Settings()
		view["healthcheck_target"] = c.Server.HealthcheckSummary()
		view["model_registry_settings"] = map[string]any{"effective": c.ModelRegistry.Effective(), "sources": c.ModelRegistry.PolicySources(), "defaults": config.ModelRegistryConfig{}.Effective(), "fetch_timeout_minimum": "1s", "fetch_timeout_maximum": "2m", "cache_ttl_minimum": "1m", "cache_ttl_maximum": "24h", "restart_required": false, "yaml_requires_restart": true}
		view["model_rankings_settings"] = map[string]any{"effective": c.ModelRankings.Effective(), "sources": c.ModelRankings.Sources(), "defaults": config.ModelRankingsConfig{}.Effective(), "fetch_timeout_minimum": "1s", "fetch_timeout_maximum": "2m", "cache_ttl_minimum": "1m", "cache_ttl_maximum": "24h", "restart_required": false, "yaml_requires_restart": true}
		view["realtime_settings"] = c.Realtime.PolicySettings(c.Features["realtime"])
		view["vector_settings"] = c.VectorPolicySettings()
		view["integration_settings"] = c.IntegrationPolicySettings()
	}
	return view
}

func cacheSource(c *config.Config) string {
	if c.CacheBackend.Source == "" {
		return "yaml"
	}
	return c.CacheBackend.Source
}

// loginLockoutView is admin.login_lockout as read at startup.
func loginLockoutView(p config.LoginLockoutPolicy) map[string]any {
	return map[string]any{"enabled": p.Enabled(), "max_failures": p.MaxFailures, "window": p.Window.String(), "lockout": p.Lockout.String(), "source": p.Source}
}
