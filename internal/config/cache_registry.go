package config

import (
	"math"
	"strconv"
	"time"
)

// Only existing cache policies are registered. Connection identities and trust
// references remain private schema; none is an administrative observation.
type cacheDurationID uint8

const (
	cacheTimeoutPolicy cacheDurationID = iota
	exactTTLPolicy
	semanticTTLPolicy
)

type cacheIntegerID uint8

const (
	cacheEntriesPolicy cacheIntegerID = iota
	cacheBytesPolicy
	cacheResponsePolicy
	cacheConcurrencyPolicy
	semanticInputPolicy
)

type cacheEnumID uint8

const (
	cacheBackendPolicy cacheEnumID = iota
	semanticScopePolicy
)

type cacheDurationSpec struct{ key, fallback, minimum, maximum, preset string }
type cacheIntegerSpec struct {
	key                        string
	fallback, minimum, maximum int
}
type cacheEnumSpec struct {
	key, fallback string
	values        []string
}

var cacheDurations = [...]cacheDurationSpec{
	{"cache_backend.timeout", "250ms", "10ms", "2s", ""},
	{"models[].cache.ttl", "", "1s", "5m", "30s"},
	{"models[].semantic_cache.ttl", "", "1s", "24h0m", "1h"},
}
var cacheIntegers = [...]cacheIntegerSpec{
	{"cache_backend.max_entries", 256, 1, 256},
	{"cache_backend.max_bytes", 33554432, 2048, 33554432},
	{"cache_backend.max_response_bytes", 65536, 256, 65536},
	{"cache_backend.max_concurrency", 16, 1, 64},
	{"models[].semantic_cache.max_input_chars", 2000, 1, 8000},
}
var cacheEnums = [...]cacheEnumSpec{
	{"cache_backend.backend", "memory", []string{"memory", "redis", "memcached"}},
	{"models[].semantic_cache.scope", "key", []string{"key", "team"}},
}

const (
	cacheNamespaceMaxLength  = 48
	cacheAddressLimit        = 8
	cacheContentKeyBytes     = 32
	cacheManagedCABytes      = 64 << 10
	cacheSlotOverhead        = 1024
	semanticThresholdMinimum = 0.5
	semanticThresholdMaximum = 1.0
	semanticThresholdPreset  = "0.95"
)

func cacheDuration(id cacheDurationID, raw string) time.Duration {
	if raw == "" {
		raw = cacheDurations[id].fallback
	}
	d, _ := time.ParseDuration(raw)
	return d
}
func validCacheDuration(id cacheDurationID, d time.Duration) bool {
	s := cacheDurations[id]
	lo, _ := time.ParseDuration(s.minimum)
	hi, _ := time.ParseDuration(s.maximum)
	return d >= lo && d <= hi
}
func cacheInteger(id cacheIntegerID, raw int) int {
	if raw == 0 {
		return cacheIntegers[id].fallback
	}
	return raw
}
func validCacheInteger(id cacheIntegerID, value int) bool {
	s := cacheIntegers[id]
	return value >= s.minimum && value <= s.maximum
}
func cacheEnum(id cacheEnumID, raw string) string {
	if raw == "" {
		return cacheEnums[id].fallback
	}
	return raw
}
func validCacheEnum(id cacheEnumID, value string) bool {
	for _, v := range cacheEnums[id].values {
		if value == v {
			return true
		}
	}
	return false
}
func validSemanticThreshold(value float64, embedded bool) bool {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return false
	}
	if !embedded {
		return value == 0
	}
	return value >= semanticThresholdMinimum && value <= semanticThresholdMaximum
}

type DefaultedIntegerParameterDefinition struct {
	Key                 string   `json:"key"`
	Group               string   `json:"group"`
	Kind                string   `json:"kind"`
	Default             string   `json:"default"`
	Minimum             string   `json:"minimum"`
	Maximum             string   `json:"maximum"`
	ZeroIsDefault       bool     `json:"zero_is_default"`
	Sources             []string `json:"sources"`
	RestartRequired     bool     `json:"restart_required"`
	YAMLRequiresRestart bool     `json:"yaml_requires_restart"`
}

func (d DefaultedIntegerParameterDefinition) parameterDescriptor()       {}
func (d DefaultedIntegerParameterDefinition) bootSpec() (string, string) { return d.Key, d.Default }

type ManagedEnumParameterDefinition struct {
	Key                 string   `json:"key"`
	Group               string   `json:"group"`
	Kind                string   `json:"kind"`
	Default             string   `json:"default"`
	Values              []string `json:"values"`
	Sources             []string `json:"sources"`
	RestartRequired     bool     `json:"restart_required"`
	YAMLRequiresRestart bool     `json:"yaml_requires_restart"`
}

func (d ManagedEnumParameterDefinition) parameterDescriptor()       {}
func (d ManagedEnumParameterDefinition) bootSpec() (string, string) { return d.Key, d.Default }

type ConditionalFractionParameterDefinition struct {
	Key                 string   `json:"key"`
	Group               string   `json:"group"`
	Kind                string   `json:"kind"`
	Default             *string  `json:"default"`
	Minimum             string   `json:"minimum"`
	Maximum             string   `json:"maximum"`
	RequiredWhen        string   `json:"required_when"`
	InactiveValue       string   `json:"inactive_value"`
	CreationPreset      string   `json:"creation_preset"`
	Sources             []string `json:"sources"`
	RestartRequired     bool     `json:"restart_required"`
	YAMLRequiresRestart bool     `json:"yaml_requires_restart"`
}

func (d ConditionalFractionParameterDefinition) parameterDescriptor()       {}
func (d ConditionalFractionParameterDefinition) bootSpec() (string, string) { return d.Key, "" }
func cacheDurationDefinition(id cacheDurationID) ParameterDescriptor {
	s := cacheDurations[id]
	presence := "required"
	sources := []string{"yaml", "console"}
	if s.fallback != "" {
		presence = "default"
		sources = append([]string{"default"}, sources...)
	}
	return ManagedDurationParameterDefinition{Key: s.key, Group: "cache", Kind: "managed_duration", Default: nullablePolicyText(s.fallback), Minimum: s.minimum, Maximum: s.maximum, Presence: presence, CreationPreset: nullablePolicyText(s.preset), Sources: sources, YAMLRequiresRestart: true}
}
func cacheIntegerDefinition(id cacheIntegerID) ParameterDescriptor {
	s := cacheIntegers[id]
	return DefaultedIntegerParameterDefinition{Key: s.key, Group: "cache", Kind: "defaulted_integer", Default: strconv.Itoa(s.fallback), Minimum: strconv.Itoa(s.minimum), Maximum: strconv.Itoa(s.maximum), ZeroIsDefault: true, Sources: []string{"default", "yaml", "console"}, YAMLRequiresRestart: true}
}
func cacheEnumDefinition(id cacheEnumID) ParameterDescriptor {
	s := cacheEnums[id]
	return ManagedEnumParameterDefinition{Key: s.key, Group: "cache", Kind: "managed_enum", Default: s.fallback, Values: append([]string(nil), s.values...), Sources: []string{"default", "yaml", "console"}, YAMLRequiresRestart: true}
}
func ParameterDefinitionsV7() ParameterCatalogV2 {
	out := ParameterDefinitionsV6()
	out.Version = 7
	out.Parameters = append(out.Parameters, cacheDurationDefinition(cacheTimeoutPolicy), cacheIntegerDefinition(cacheEntriesPolicy), cacheIntegerDefinition(cacheBytesPolicy), cacheIntegerDefinition(cacheResponsePolicy), cacheIntegerDefinition(cacheConcurrencyPolicy), cacheEnumDefinition(cacheBackendPolicy), cacheDurationDefinition(exactTTLPolicy), cacheDurationDefinition(semanticTTLPolicy), cacheIntegerDefinition(semanticInputPolicy), ConditionalFractionParameterDefinition{Key: "models[].semantic_cache.threshold", Group: "cache", Kind: "conditional_fraction", Minimum: strconv.FormatFloat(semanticThresholdMinimum, 'g', -1, 64), Maximum: strconv.FormatFloat(semanticThresholdMaximum, 'g', -1, 64), RequiredWhen: "models[].semantic_cache.embedding_model", InactiveValue: "0", CreationPreset: semanticThresholdPreset, Sources: []string{"yaml", "console"}, YAMLRequiresRestart: true}, cacheEnumDefinition(semanticScopePolicy))
	return out
}
