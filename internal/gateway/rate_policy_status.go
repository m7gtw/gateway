package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
)

func rateStatusVersion(raw string) (int, bool) {
	version, seen := 1, false
	for _, part := range strings.Split(raw, "&") {
		key, value, _ := strings.Cut(part, "=")
		decoded, e := url.QueryUnescape(key)
		if e != nil || decoded != "status_version" {
			continue
		}
		if seen {
			return 0, false
		}
		seen = true
		value, e = url.QueryUnescape(value)
		if e != nil {
			return 0, false
		}
		switch value {
		case "1":
			version = 1
		case "2":
			version = 2
		default:
			return 0, false
		}
	}
	return version, true
}
func (s *Server) ratePolicyStatusV2(w http.ResponseWriter, r *http.Request) {
	s.controlMu.Lock()
	c, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	if !c.Features["rate_limits"] && !c.Features["concurrency_limits"] {
		problem(w, 404, "feature_disabled", "Rate limits are disabled")
		return
	}
	out := struct {
		SchemaVersion        int                             `json:"schema_version"`
		ConfigurationVersion int64                           `json:"configuration_version"`
		ObservedAt           *time.Time                      `json:"observed_at"`
		Items                []quotarepo.RatePolicyCounterV2 `json:"items"`
		Concurrency          *rateConcurrencyStatus          `json:"concurrency,omitempty"`
	}{SchemaVersion: 2, ConfigurationVersion: version, Items: []quotarepo.RatePolicyCounterV2{}}
	if c.Features["rate_limits"] {
		if s.store == nil {
			s.fail(w, r, 503, "storage_unavailable", "Rate policy storage unavailable", errNoStorage)
			return
		}
		policies := activeRateStatusPolicies(c)
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		status, e := s.store.CurrentRatePoliciesV2(ctx, policies)
		if e != nil {
			s.failAs(w, r, "rate_status_query_failed", 503, "storage_unavailable", "Rate policy status unavailable", e)
			return
		}
		out.ObservedAt = &status.ObservedAt
		out.Items = status.Items
	}
	if c.Features["concurrency_limits"] {
		out.Concurrency = &rateConcurrencyStatus{Scope: "process", ProcessInstanceID: s.breakers.instanceID, Items: s.concurrencyStatuses(c)}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func activeRateStatusPolicies(c *config.Config) []config.RatePolicy {
	out := []config.RatePolicy{}
	for _, p := range c.RatePolicies {
		if p.IsModelRatePolicy() {
			if c.ModelRatePolicyEnabled(p) {
				out = append(out, p)
			}
		} else if !p.Disabled && p.RPM > 0 {
			out = append(out, p)
		}
	}
	return out
}
