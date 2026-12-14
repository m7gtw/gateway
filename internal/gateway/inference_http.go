package gateway

import "github.com/m7gtw/gateway/internal/config"

// inferenceHTTPView is the inference HTTP surface as read at startup: what a
// client request may send, what the gateway adds to its streams,
// which response headers it adds and which browser origins
// may call it. An explicit allowlist like the rest of the
// infrastructure view.
func inferenceHTTPView(c *config.Config) map[string]any {
	var keepalive any
	if d := c.Network.ClientKeepalive(); d > 0 {
		keepalive = d.String()
	}
	return map[string]any{
		"restart_required": true,
		"request_body":     map[string]any{"chat_mib": c.Network.RequestBodyBytes(true) >> 20, "other_mib": c.Network.RequestBodyBytes(false) >> 20, "source": c.Network.RequestBodySource(), "min_mib": config.MinRequestBodyMiB, "max_mib": config.MaxRequestBodyMiB},
		"response_headers": map[string]any{"provider_rate_limits": c.Server.ResponseHeaders.ProviderRateLimits, "attempts": c.Server.ResponseHeaders.Attempts, "served_target": c.Server.ResponseHeaders.ServedTarget, "cost": c.Server.ResponseHeaders.Cost, "stream_cost": c.Server.ResponseHeaders.StreamCost, "body_cost": c.Server.ResponseHeaders.BodyCost, "quota_remaining": c.Server.ResponseHeaders.QuotaRemaining},
		"cors":             map[string]any{"enabled": c.Server.CORS.Enabled(), "allowed_origins": append([]string{}, c.Server.CORS.AllowedOrigins...), "allowed_headers": append([]string{}, c.Server.CORS.Headers()...), "max_age": c.Server.CORS.MaxAgeDuration().String(), "allow_credentials": c.Server.CORS.AllowCredentials},
		"client_keepalive": map[string]any{"interval": keepalive, "source": c.Network.ClientKeepaliveSource(), "min": config.MinClientKeepaliveInterval.String(), "max": config.MaxClientKeepaliveInterval.String()},
	}
}
