package gateway

import (
	"github.com/m7gtw/gateway/internal/config"
	"net/http"
	"net/url"
)

func resilienceAPIVersion(w http.ResponseWriter, r *http.Request) (int, bool) {
	values, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil {
		problem(w, 400, "invalid_request", "version must be 1 or 2 and appear once")
		return 0, false
	}
	v, ok := values["version"]
	if !ok {
		return 1, true
	}
	if len(v) != 1 || v[0] != "1" && v[0] != "2" {
		problem(w, 400, "invalid_request", "version must be 1 or 2 and appear once")
		return 0, false
	}
	if v[0] == "2" {
		return 2, true
	}
	return 1, true
}

type legacyResiliency struct {
	CircuitBreaker config.CircuitBreakerConfig `json:"circuit_breaker"`
}

func legacyResiliencyPolicy(p config.ResiliencyConfig) legacyResiliency {
	return legacyResiliency{p.CircuitBreaker}
}

type healthPolicyEffective struct {
	Interval         string `json:"interval"`
	Timeout          string `json:"timeout"`
	StaleAfter       string `json:"stale_after"`
	MaxConcurrent    int    `json:"max_concurrent"`
	FailureThreshold int    `json:"failure_threshold"`
	SuccessThreshold int    `json:"success_threshold"`
	UnknownPolicy    string `json:"unknown_policy"`
}
type sharedPolicyEffective struct {
	HalfOpenLease string `json:"half_open_lease"`
}

func healthEffective(p config.ResiliencyConfig) healthPolicyEffective {
	h := p.HealthSettings()
	return healthPolicyEffective{h.Interval.String(), h.Timeout.String(), h.StaleAfter.String(), h.MaxConcurrent, h.FailureThreshold, h.SuccessThreshold, h.UnknownPolicy}
}
func sharedEffective(p config.ResiliencyConfig) sharedPolicyEffective {
	return sharedPolicyEffective{p.SharedCircuitLease().String()}
}
func activePolicySources(p config.ResiliencyConfig, source string) map[string]any {
	origin := func(explicit bool) string {
		if !explicit {
			return "default"
		}
		return source
	}
	h := p.HealthChecks
	health := map[string]string{"interval": "default", "timeout": "default", "stale_after": "default", "max_concurrent": "default", "failure_threshold": "default", "success_threshold": "default", "unknown_policy": "default"}
	if h != nil {
		health["interval"] = origin(h.Interval != "")
		health["timeout"] = origin(h.Timeout != "")
		health["stale_after"] = origin(h.StaleAfter != "")
		health["max_concurrent"] = origin(h.MaxConcurrent != nil)
		health["failure_threshold"] = origin(h.FailureThreshold != nil)
		health["success_threshold"] = origin(h.SuccessThreshold != nil)
		health["unknown_policy"] = origin(h.UnknownPolicy != "")
	}
	return map[string]any{"health_checks": health, "shared_circuit": map[string]string{"half_open_lease": origin(p.SharedCircuit != nil && p.SharedCircuit.HalfOpenLease != "")}, "state_retention": origin(p.StateRetention != ""), "state_timeout": origin(p.StateTimeout != "")}
}
func (s *Server) resiliencyV2View(r *http.Request, c *config.Config, version int64, source string) map[string]any {
	threshold, duration := c.Resiliency.CircuitBreaker.Settings()
	session, _ := s.readSession(r)
	view := map[string]any{"schema_version": 2, "version": version, "source": source, "resiliency": map[string]any{"circuit_breaker": c.Resiliency.CircuitBreaker, "health_checks": config.CloneHealthChecksConfig(c.Resiliency.HealthChecks), "shared_circuit": config.CloneSharedCircuitConfig(c.Resiliency.SharedCircuit), "state_retention": c.Resiliency.StateRetention, "state_timeout": c.Resiliency.StateTimeout}, "effective": map[string]any{"circuit_breaker": map[string]any{"failure_threshold": threshold, "open_duration_ms": duration.Milliseconds()}, "health_checks": healthEffective(c.Resiliency), "shared_circuit": sharedEffective(c.Resiliency), "state_retention": c.Resiliency.StateRetentionDuration().String(), "state_timeout": c.Resiliency.StateTimeoutDuration().String()}, "defaults": map[string]any{"health_checks": healthEffective(config.ResiliencyConfig{}), "shared_circuit": sharedEffective(config.ResiliencyConfig{}), "state_retention": (config.ResiliencyConfig{}).StateRetentionDuration().String(), "state_timeout": (config.ResiliencyConfig{}).StateTimeoutDuration().String()}, "sources": activePolicySources(c.Resiliency, source), "flags": map[string]bool{"active_health_checks": c.Features["active_health_checks"], "health_based_routing": c.Features["health_based_routing"], "shared_circuit_breaker": c.Features["shared_circuit_breaker"]}, "access": s.resilienceAccessView(r, c, session)}
	if c.Features["boot_settings_view"] {
		view["settings"] = c.Resiliency.Settings(c.ResiliencySource)
	}
	return view
}
