package config

import (
	"strconv"
	"time"
)

// Managed policies reuse existing hot workflows. A YAML edit still needs a
// rollout. Required values and inherited values deliberately have no fallback.
type managedPolicyID uint8

const (
	streamFirstBytePolicy   managedPolicyID = 0
	streamIdlePolicy        managedPolicyID = 1
	streamMaxPolicy         managedPolicyID = 2
	streamWritePolicy       managedPolicyID = 3
	modelRequestPolicy      managedPolicyID = 4
	modelFirstBytePolicy    managedPolicyID = 5
	modelIdlePolicy         managedPolicyID = 6
	modelMaxPolicy          managedPolicyID = 7
	modelWritePolicy        managedPolicyID = 8
	retryAttemptsPolicy     managedPolicyID = 9
	retryInitialPolicy      managedPolicyID = 10
	retryMaximumPolicy      managedPolicyID = 11
	latencyAgePolicy        managedPolicyID = 12
	latencyProbePolicy      managedPolicyID = 13
	targetConcurrencyPolicy managedPolicyID = 14
	targetQueuePolicy       managedPolicyID = 15
	targetTimeoutPolicy     managedPolicyID = 16
	breakerThresholdPolicy  managedPolicyID = 17
	breakerOpenPolicy       managedPolicyID = 18
)

type managedPolicy struct {
	key, group, kind, presence       string
	fallback, minimum, maximum       string
	inheritFrom, preset, minimumFrom string
	maxBytes                         int
}

var managedPolicies = [...]managedPolicy{
	{"network.stream_first_byte_timeout", "stream_clocks", "managed_duration", "default", "1m", "100ms", "30m", "", "", "", 16},
	{"network.stream_idle_timeout", "stream_clocks", "managed_duration", "default", "2m", "0s", "30m", "", "", "", 16},
	{"network.stream_max_duration", "stream_clocks", "managed_duration", "default", "30m", "1s", "24h0m", "", "", "", 16},
	{"network.client_write_stall_timeout", "stream_clocks", "managed_duration", "default", "1m", "100ms", "30m", "", "", "", 16},
	{"models[].request_timeout", "routing", "managed_duration", "inherit", "", "100ms", "30m", "network.request_timeout", "", "", 0},
	{"models[].stream_timeouts.first_byte", "stream_clocks", "managed_duration", "inherit", "", "100ms", "30m", "network.stream_first_byte_timeout", "", "", 16},
	{"models[].stream_timeouts.idle", "stream_clocks", "managed_duration", "inherit", "", "0s", "30m", "network.stream_idle_timeout", "", "", 16},
	{"models[].stream_timeouts.max_duration", "stream_clocks", "managed_duration", "inherit", "", "1s", "24h0m", "network.stream_max_duration", "", "", 16},
	{"models[].stream_timeouts.write_stall", "stream_clocks", "managed_duration", "inherit", "", "100ms", "30m", "network.client_write_stall_timeout", "", "", 16},
	{"models[].retry.max_attempts", "routing", "managed_integer", "required", "", "2", "3", "", "2", "", 0},
	{"models[].retry.initial_backoff", "routing", "managed_duration", "required", "", "10ms", "1s", "", "100ms", "", 0},
	{"models[].retry.max_backoff", "routing", "managed_duration", "required", "", "10ms", "10s", "", "2s", "models[].retry.initial_backoff", 0},
	{"models[].latency_routing.max_age", "routing", "managed_duration", "required", "", "1s", "15m", "", "1m", "", 0},
	{"models[].latency_routing.probe_every", "routing", "managed_integer", "required", "", "2", "1000", "", "10", "", 0},
	{"models[].targets[].admission.max_concurrency", "routing", "managed_integer", "required", "", "1", "1024", "", "1", "", 0},
	{"models[].targets[].admission.queue_capacity", "routing", "managed_integer", "default", "0", "0", "1024", "", "0", "", 0},
	{"models[].targets[].admission.queue_timeout", "routing", "managed_duration", "default", "1s", "1ms", "30s", "", "1s", "", 0},
	{"resiliency.circuit_breaker.failure_threshold", "resilience", "managed_integer", "default", "3", "1", "100", "", "", "", 0},
	{"resiliency.circuit_breaker.open_duration", "resilience", "managed_duration", "default", "30s", "1s", "10m", "", "", "", 0},
}

func managedDuration(id managedPolicyID, raw string) time.Duration {
	if raw == "" {
		raw = managedPolicies[id].fallback
	}
	d, _ := time.ParseDuration(raw)
	return d
}
func validManagedDuration(id managedPolicyID, d time.Duration) bool {
	s := managedPolicies[id]
	lo, _ := time.ParseDuration(s.minimum)
	hi, _ := time.ParseDuration(s.maximum)
	return d >= lo && d <= hi
}
func validManagedInteger(id managedPolicyID, value int) bool {
	s := managedPolicies[id]
	lo, _ := strconv.Atoi(s.minimum)
	hi, _ := strconv.Atoi(s.maximum)
	return value >= lo && value <= hi
}
func managedIntegerDefault(id managedPolicyID) int {
	v, _ := strconv.Atoi(managedPolicies[id].fallback)
	return v
}
func nullablePolicyText(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

type ManagedDurationParameterDefinition struct {
	Key                 string   `json:"key"`
	Group               string   `json:"group"`
	Kind                string   `json:"kind"`
	Default             *string  `json:"default"`
	Minimum             string   `json:"minimum"`
	Maximum             string   `json:"maximum"`
	Presence            string   `json:"presence"`
	InheritFrom         *string  `json:"inherit_from"`
	CreationPreset      *string  `json:"creation_preset"`
	MaximumTextLength   *int     `json:"maximum_text_length"` // UTF-8 bytes, matching Go len.
	MinimumFrom         *string  `json:"minimum_from"`
	Sources             []string `json:"sources"`
	RestartRequired     bool     `json:"restart_required"`
	YAMLRequiresRestart bool     `json:"yaml_requires_restart"`
}

func (d ManagedDurationParameterDefinition) parameterDescriptor() {}
func (d ManagedDurationParameterDefinition) bootSpec() (string, string) {
	if d.Default == nil {
		return d.Key, ""
	}
	return d.Key, *d.Default
}

type ManagedIntegerParameterDefinition struct {
	Key                 string   `json:"key"`
	Group               string   `json:"group"`
	Kind                string   `json:"kind"`
	Default             *string  `json:"default"`
	Minimum             string   `json:"minimum"`
	Maximum             string   `json:"maximum"`
	Presence            string   `json:"presence"`
	CreationPreset      *string  `json:"creation_preset"`
	Sources             []string `json:"sources"`
	RestartRequired     bool     `json:"restart_required"`
	YAMLRequiresRestart bool     `json:"yaml_requires_restart"`
}

func (d ManagedIntegerParameterDefinition) parameterDescriptor() {}
func (d ManagedIntegerParameterDefinition) bootSpec() (string, string) {
	if d.Default == nil {
		return d.Key, ""
	}
	return d.Key, *d.Default
}
func ParameterDefinitionsV6() ParameterCatalogV2 {
	out := ParameterDefinitionsV5()
	out.Version = 6
	for _, s := range managedPolicies {
		sources := []string{"yaml", "console"}
		if s.presence == "default" {
			sources = append([]string{"default"}, sources...)
		}
		if s.presence == "inherit" {
			sources = append([]string{"inherited"}, sources...)
		}
		if s.kind == "managed_duration" {
			var length *int
			if s.maxBytes != 0 {
				n := s.maxBytes
				length = &n
			}
			out.Parameters = append(out.Parameters, ManagedDurationParameterDefinition{Key: s.key, Group: s.group, Kind: s.kind, Default: nullablePolicyText(s.fallback), Minimum: s.minimum, Maximum: s.maximum, Presence: s.presence, InheritFrom: nullablePolicyText(s.inheritFrom), CreationPreset: nullablePolicyText(s.preset), MaximumTextLength: length, MinimumFrom: nullablePolicyText(s.minimumFrom), Sources: sources, YAMLRequiresRestart: true})
		} else {
			out.Parameters = append(out.Parameters, ManagedIntegerParameterDefinition{Key: s.key, Group: s.group, Kind: s.kind, Default: nullablePolicyText(s.fallback), Minimum: s.minimum, Maximum: s.maximum, Presence: s.presence, CreationPreset: nullablePolicyText(s.preset), Sources: sources, YAMLRequiresRestart: true})
		}
	}
	return out
}
