package config

import (
	"strconv"
	"time"
)

// Definitions cover existing policy consumers only. Domain references remain
// validated by their dedicated schemas and are never captured in this catalog.
type applicationPolicyID uint8

const (
	loggingLevelPolicy      applicationPolicyID = 0
	retentionDaysPolicy     applicationPolicyID = 1
	retentionBatchPolicy    applicationPolicyID = 2
	retentionIntervalPolicy applicationPolicyID = 3
	realtimeSessionPolicy   applicationPolicyID = 4
	realtimeSessionsPolicy  applicationPolicyID = 5
	realtimeOutputPolicy    applicationPolicyID = 6
	realtimeKeysPolicy      applicationPolicyID = 7
	vectorStoresPolicy      applicationPolicyID = 8
	vectorDocumentsPolicy   applicationPolicyID = 9
	vectorBytesPolicy       applicationPolicyID = 10
	vectorChunksPolicy      applicationPolicyID = 11
	vectorCharactersPolicy  applicationPolicyID = 12
	vectorOverlapPolicy     applicationPolicyID = 13
	secretRefreshPolicy     applicationPolicyID = 14
	destinationFlushPolicy  applicationPolicyID = 15
	destinationBatchPolicy  applicationPolicyID = 16
)

type applicationPolicy struct {
	key, group, kind, fallback, minimum, maximum, feature string
	integerDefault, integerMinimum, integerMaximum        int64
	durationDefault, durationMinimum, durationMaximum     time.Duration
	values                                                []string
	hot, joint                                            bool
}

func applicationSpec(key, group, kind, fallback, minimum, maximum, feature string, hot, joint bool, values []string) applicationPolicy {
	p := applicationPolicy{key: key, group: group, kind: kind, fallback: fallback, minimum: minimum, maximum: maximum, feature: feature, hot: hot, joint: joint, values: values}
	if kind == "managed_duration" {
		p.durationDefault, _ = time.ParseDuration(fallback)
		p.durationMinimum, _ = time.ParseDuration(minimum)
		p.durationMaximum, _ = time.ParseDuration(maximum)
	} else {
		p.integerDefault, _ = strconv.ParseInt(fallback, 10, 64)
		p.integerMinimum, _ = strconv.ParseInt(minimum, 10, 64)
		p.integerMaximum, _ = strconv.ParseInt(maximum, 10, 64)
	}
	return p
}

var applicationPolicies = [...]applicationPolicy{
	applicationSpec("logging.level", "logging", "managed_enum", "info", "", "", "", false, false, []string{"info", "warn", "error"}),
	applicationSpec("metadata_retention.retain_days", "metadata_retention", "preserving_integer", "0", "7", "3650", "", true, false, nil),
	applicationSpec("metadata_retention.batch_size", "metadata_retention", "defaulted_integer", "250", "1", "1000", "", true, false, nil),
	applicationSpec("metadata_retention.interval", "metadata_retention", "managed_duration", "10m", "1m", "24h0m", "", true, false, nil),
	applicationSpec("realtime.max_session", "realtime", "managed_duration", httpDurationString(DefaultRealtimeMaxSession), httpDurationString(realtimeMinSession), httpDurationString(realtimeMaxSession), "", false, false, nil),
	applicationSpec("realtime.max_sessions_per_key", "realtime", "defaulted_integer", strconv.Itoa(DefaultRealtimeSessionsPerKey), "1", strconv.Itoa(realtimeMaxSessionsPerKey), "", false, false, nil),
	applicationSpec("realtime.default_max_output_tokens", "realtime", "defaulted_integer", strconv.Itoa(DefaultRealtimeMaxOutputTokens), "1", strconv.Itoa(realtimeMaxOutputTokensCeiling), "", false, false, nil),
	applicationSpec("realtime.key_session_limits", "realtime", "bounded_map", "", "", "", "", false, false, nil),
	applicationSpec("vector_stores.max_stores_per_team", "vector_stores", "vector_integer", "20", "1", "1000", "vector_stores", false, false, nil),
	applicationSpec("vector_stores.max_documents", "vector_stores", "vector_integer", "1000", "1", "100000", "vector_stores", false, false, nil),
	applicationSpec("vector_stores.max_bytes", "vector_stores", "vector_integer", "52428800", "1", "1073741824", "vector_stores", false, false, nil),
	applicationSpec("vector_stores.max_chunks", "vector_stores", "vector_integer", "5000", "1", "50000", "vector_stores", false, false, nil),
	applicationSpec("vector_stores.chunk_chars", "vector_stores", "vector_integer", "1000", "200", "8000", "vector_stores", false, false, nil),
	applicationSpec("vector_stores.chunk_overlap", "vector_stores", "vector_integer", "150", "1", "3999", "vector_stores", false, true, nil),
	applicationSpec("secret_manager.refresh_seconds", "secret_manager", "defaulted_integer", "300", "10", "86400", "secret_manager", false, false, nil),
	applicationSpec("log_destinations[].flush_seconds", "log_destinations", "defaulted_integer", "10", "1", "300", "", false, false, nil),
	applicationSpec("log_destinations[].max_batch", "log_destinations", "defaulted_integer", "500", "1", "5000", "", false, false, nil),
}

func applicationInteger(id applicationPolicyID, raw int64) int64 {
	if raw == 0 {
		return applicationPolicies[id].integerDefault
	}
	return raw
}
func applicationPositiveInteger(id applicationPolicyID, raw int64) int64 {
	if raw <= 0 {
		return applicationPolicies[id].integerDefault
	}
	return raw
}
func validApplicationInteger(id applicationPolicyID, value int64) bool {
	p := applicationPolicies[id]
	return value >= p.integerMinimum && value <= p.integerMaximum
}
func applicationDuration(id applicationPolicyID, raw string) (time.Duration, error) {
	if raw == "" {
		raw = applicationPolicies[id].fallback
	}
	return time.ParseDuration(raw)
}
func validApplicationDuration(id applicationPolicyID, value time.Duration) bool {
	p := applicationPolicies[id]
	return value >= p.durationMinimum && value <= p.durationMaximum
}
func loggingLevel(raw string) string {
	if raw == "" {
		return applicationPolicies[loggingLevelPolicy].fallback
	}
	return raw
}
func validLoggingLevel(value string) bool {
	for _, v := range applicationPolicies[loggingLevelPolicy].values {
		if value == v {
			return true
		}
	}
	return false
}
func (l Logging) EffectiveLevel() string {
	if l.runtimeLevel != "" {
		return l.runtimeLevel
	}
	return loggingLevel(l.Level)
}
func validRetentionDays(value int) bool {
	return value == 0 || validApplicationInteger(retentionDaysPolicy, int64(value))
}
func normalizedVectorPolicy(v VectorStoresConfig) VectorStoresConfig {
	v.MaxStoresPerTeam = int(applicationInteger(vectorStoresPolicy, int64(v.MaxStoresPerTeam)))
	v.MaxDocuments = int(applicationInteger(vectorDocumentsPolicy, int64(v.MaxDocuments)))
	v.MaxBytes = applicationInteger(vectorBytesPolicy, v.MaxBytes)
	v.MaxChunks = int(applicationInteger(vectorChunksPolicy, int64(v.MaxChunks)))
	v.ChunkChars = int(applicationInteger(vectorCharactersPolicy, int64(v.ChunkChars)))
	v.ChunkOverlap = int(applicationInteger(vectorOverlapPolicy, int64(v.ChunkOverlap)))
	return v
}
func validVectorScalarPolicy(v VectorStoresConfig) bool {
	n := normalizedVectorPolicy(v)
	return validApplicationInteger(vectorStoresPolicy, int64(n.MaxStoresPerTeam)) && validApplicationInteger(vectorDocumentsPolicy, int64(n.MaxDocuments)) && validApplicationInteger(vectorBytesPolicy, n.MaxBytes) && validApplicationInteger(vectorChunksPolicy, int64(n.MaxChunks)) && validApplicationInteger(vectorCharactersPolicy, int64(n.ChunkChars)) && validApplicationInteger(vectorOverlapPolicy, int64(n.ChunkOverlap)) && n.ChunkOverlap < n.ChunkChars/2
}

type ApplicationConditionalIntegerDefinition struct {
	DefaultedIntegerParameterDefinition
	ValidationFeature string `json:"validation_feature"`
}

func (d ApplicationConditionalIntegerDefinition) parameterDescriptor()       {}
func (d ApplicationConditionalIntegerDefinition) bootSpec() (string, string) { return d.Key, d.Default }

type PreservingIntegerParameterDefinition struct {
	Key                 string   `json:"key"`
	Group               string   `json:"group"`
	Kind                string   `json:"kind"`
	Default             string   `json:"default"`
	Minimum             string   `json:"minimum"`
	Maximum             string   `json:"maximum"`
	ZeroIsPreserve      bool     `json:"zero_is_preserve"`
	Sources             []string `json:"sources"`
	RestartRequired     bool     `json:"restart_required"`
	YAMLRequiresRestart bool     `json:"yaml_requires_restart"`
}

func (d PreservingIntegerParameterDefinition) parameterDescriptor()       {}
func (d PreservingIntegerParameterDefinition) bootSpec() (string, string) { return d.Key, d.Default }

type VectorIntegerParameterDefinition struct {
	Key                 string   `json:"key"`
	Group               string   `json:"group"`
	Kind                string   `json:"kind"`
	Default             string   `json:"default"`
	Minimum             string   `json:"minimum"`
	Maximum             string   `json:"maximum"`
	ZeroIsDefault       bool     `json:"zero_is_default"`
	ValidationFeature   string   `json:"validation_feature"`
	MaximumFrom         *string  `json:"maximum_from"`
	MaximumDivisor      *int     `json:"maximum_divisor"`
	MaximumExclusive    *bool    `json:"maximum_exclusive"`
	Sources             []string `json:"sources"`
	RestartRequired     bool     `json:"restart_required"`
	YAMLRequiresRestart bool     `json:"yaml_requires_restart"`
}

func (d VectorIntegerParameterDefinition) parameterDescriptor()       {}
func (d VectorIntegerParameterDefinition) bootSpec() (string, string) { return d.Key, d.Default }

type BoundedMapParameterDefinition struct {
	Key                 string   `json:"key"`
	Group               string   `json:"group"`
	Kind                string   `json:"kind"`
	Default             *string  `json:"default"`
	MaximumEntries      int      `json:"maximum_entries"`
	MaximumKeyBytes     int      `json:"maximum_key_bytes"`
	MinimumValue        string   `json:"minimum_value"`
	MaximumValue        string   `json:"maximum_value"`
	Sources             []string `json:"sources"`
	RestartRequired     bool     `json:"restart_required"`
	YAMLRequiresRestart bool     `json:"yaml_requires_restart"`
}

func (d BoundedMapParameterDefinition) parameterDescriptor()       {}
func (d BoundedMapParameterDefinition) bootSpec() (string, string) { return d.Key, "" }
func ParameterDefinitionsV8() ParameterCatalogV2 {
	out := ParameterDefinitionsV7()
	out.Version = 8
	for _, p := range applicationPolicies {
		sources := []string{"default", "yaml"}
		if p.hot {
			sources = append(sources, "console")
		}
		switch p.kind {
		case "managed_enum":
			out.Parameters = append(out.Parameters, ManagedEnumParameterDefinition{Key: p.key, Group: p.group, Kind: p.kind, Default: p.fallback, Values: append([]string(nil), p.values...), Sources: sources, RestartRequired: !p.hot, YAMLRequiresRestart: true})
		case "managed_duration":
			out.Parameters = append(out.Parameters, ManagedDurationParameterDefinition{Key: p.key, Group: p.group, Kind: p.kind, Default: nullablePolicyText(p.fallback), Minimum: p.minimum, Maximum: p.maximum, Presence: "default", Sources: sources, RestartRequired: !p.hot, YAMLRequiresRestart: true})
		case "defaulted_integer":
			d := DefaultedIntegerParameterDefinition{Key: p.key, Group: p.group, Kind: p.kind, Default: p.fallback, Minimum: p.minimum, Maximum: p.maximum, ZeroIsDefault: true, Sources: sources, RestartRequired: !p.hot, YAMLRequiresRestart: true}
			if p.feature != "" {
				out.Parameters = append(out.Parameters, ApplicationConditionalIntegerDefinition{DefaultedIntegerParameterDefinition: d, ValidationFeature: p.feature})
			} else {
				out.Parameters = append(out.Parameters, d)
			}
		case "preserving_integer":
			out.Parameters = append(out.Parameters, PreservingIntegerParameterDefinition{Key: p.key, Group: p.group, Kind: p.kind, Default: p.fallback, Minimum: p.minimum, Maximum: p.maximum, ZeroIsPreserve: true, Sources: sources, RestartRequired: !p.hot, YAMLRequiresRestart: true})
		case "vector_integer":
			var from *string
			var divisor *int
			var exclusive *bool
			if p.joint {
				v, n, b := "vector_stores.chunk_chars", 2, true
				from, divisor, exclusive = &v, &n, &b
			}
			out.Parameters = append(out.Parameters, VectorIntegerParameterDefinition{Key: p.key, Group: p.group, Kind: p.kind, Default: p.fallback, Minimum: p.minimum, Maximum: p.maximum, ZeroIsDefault: true, ValidationFeature: p.feature, MaximumFrom: from, MaximumDivisor: divisor, MaximumExclusive: exclusive, Sources: sources, RestartRequired: !p.hot, YAMLRequiresRestart: true})
		case "bounded_map":
			out.Parameters = append(out.Parameters, BoundedMapParameterDefinition{Key: p.key, Group: p.group, Kind: p.kind, MaximumEntries: realtimeMaxKeySessionLimits, MaximumKeyBytes: realtimeKeySessionLimitIDLength, MinimumValue: applicationPolicies[realtimeSessionsPolicy].minimum, MaximumValue: applicationPolicies[realtimeSessionsPolicy].maximum, Sources: sources, RestartRequired: true, YAMLRequiresRestart: true})
		}
	}
	return out
}
