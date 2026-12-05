package gateway

import (
	"bytes"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"io"
	"net/http"
	"strings"
)

type resiliencyWriteInput struct {
	Version                *int64                   `json:"version"`
	Resiliency             *config.ResiliencyConfig `json:"resiliency"`
	HealthProvided         bool                     `json:"-"`
	StateTimeoutProvided   bool                     `json:"-"`
	StateRetentionProvided bool                     `json:"-"`
	SharedProvided         bool                     `json:"-"`
}

func decodeResiliencyWriteInput(w http.ResponseWriter, r *http.Request, revert bool) (resiliencyWriteInput, bool) {
	var out resiliencyWriteInput
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	raw, e := io.ReadAll(r.Body)
	if e != nil {
		problem(w, 413, "request_too_large", "Resilience policy exceeds its limit")
		return out, false
	}
	if !decodeAdminJSONBytes(w, raw, &out) {
		return out, false
	}
	bad := func() (resiliencyWriteInput, bool) {
		problem(w, 400, "invalid_resiliency", "Version and explicit circuit settings are required; new policy fields must have exact typed values")
		return out, false
	}
	if out.Version == nil || *out.Version < 0 || revert && out.Resiliency != nil || !revert && (out.Resiliency == nil || out.Resiliency.CircuitBreaker.FailureThreshold == nil || out.Resiliency.CircuitBreaker.OpenDuration == "") {
		return bad()
	}
	// Exactly one JSON document: a trailing value is a second payload, never
	// part of this policy, and is refused before anything is written.
	single := json.NewDecoder(bytes.NewReader(raw))
	var document, trailing json.RawMessage
	if single.Decode(&document) != nil || single.Decode(&trailing) != io.EOF {
		return bad()
	}
	// Legacy threshold/duration payloads retain their established decoder. Any
	// new profile occurrence activates exact duplicate/case/null inspection.
	hasProfile := false
	scan := json.NewDecoder(bytes.NewReader(raw))
	for {
		v, e := scan.Token()
		if e == io.EOF {
			break
		}
		if e != nil {
			return bad()
		}
		if s, ok := v.(string); ok && (strings.EqualFold(s, "health_checks") || strings.EqualFold(s, "shared_circuit") || strings.EqualFold(s, "state_retention") || strings.EqualFold(s, "state_timeout")) {
			hasProfile = true
		}
	}
	if !hasProfile {
		return out, true
	}
	check := r.Clone(r.Context())
	check.Body = io.NopCloser(bytes.NewReader(raw))
	if _, ok := readAdminJSONObject(w, check, int64(len(raw))); !ok {
		return out, false
	}
	root, e := exactProviderFields(raw, []string{"version", "resiliency"})
	if e != nil {
		return bad()
	}
	fields, e := exactProviderFields(root["resiliency"], []string{"circuit_breaker", "health_checks", "shared_circuit", "state_retention", "state_timeout"})
	if e != nil {
		return bad()
	}
	if raw, ok := fields["state_timeout"]; ok {
		out.StateTimeoutProvided = true
		if strings.TrimSpace(string(raw)) != "null" {
			var value string
			if json.Unmarshal(raw, &value) != nil {
				return bad()
			}
		}
	}
	if raw, ok := fields["state_retention"]; ok {
		out.StateRetentionProvided = true
		if strings.TrimSpace(string(raw)) != "null" {
			var value string
			if json.Unmarshal(raw, &value) != nil {
				return bad()
			}
		}
	}
	for _, p := range []struct {
		name     string
		provided *bool
		fields   []string
	}{{"health_checks", &out.HealthProvided, []string{"interval", "timeout", "stale_after", "max_concurrent", "failure_threshold", "success_threshold", "unknown_policy"}}, {"shared_circuit", &out.SharedProvided, []string{"half_open_lease"}}} {
		v, ok := fields[p.name]
		if !ok {
			continue
		}
		*p.provided = true
		if strings.TrimSpace(string(v)) == "null" {
			continue
		}
		object, e := exactProviderFields(v, p.fields)
		if e != nil {
			return bad()
		}
		for _, v := range object {
			if strings.TrimSpace(string(v)) == "null" {
				return bad()
			}
		}
	}
	return out, true
}
func preserveResiliencyProfiles(input *resiliencyWriteInput, current config.ResiliencyConfig) {
	if input.Resiliency == nil {
		return
	}
	if !input.StateTimeoutProvided {
		input.Resiliency.StateTimeout = current.StateTimeout
	}
	if !input.StateRetentionProvided {
		input.Resiliency.StateRetention = current.StateRetention
	}
	if !input.HealthProvided {
		input.Resiliency.HealthChecks = config.CloneHealthChecksConfig(current.HealthChecks)
	}
	if !input.SharedProvided {
		input.Resiliency.SharedCircuit = config.CloneSharedCircuitConfig(current.SharedCircuit)
	}
}
