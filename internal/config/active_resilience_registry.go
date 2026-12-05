package config

type healthMethodDefinition struct {
	Default string   `json:"default"`
	Values  []string `json:"values"`
}
type healthStatusesDefinition struct {
	Default      []int `json:"default"`
	MinimumItems int   `json:"minimum_items"`
	MaximumItems int   `json:"maximum_items"`
	Minimum      int   `json:"minimum"`
	Maximum      int   `json:"maximum"`
	Duplicates   bool  `json:"duplicates"`
}
type TargetHealthDefinition struct {
	Key                 string                    `json:"key"`
	Group               string                    `json:"group"`
	Kind                string                    `json:"kind"`
	Default             *string                   `json:"default"`
	Method              healthMethodDefinition    `json:"method"`
	Path                passthroughPathDefinition `json:"path"`
	SuccessStatuses     healthStatusesDefinition  `json:"success_statuses"`
	Sources             []string                  `json:"sources"`
	RestartRequired     bool                      `json:"restart_required"`
	YAMLRequiresRestart bool                      `json:"yaml_requires_restart"`
}

func (TargetHealthDefinition) parameterDescriptor()         {}
func (d TargetHealthDefinition) bootSpec() (string, string) { return d.Key, "" }
func TargetHealthMetadata() TargetHealthDefinition {
	return TargetHealthDefinition{Key: "models[].targets[].health_check", Group: "resilience", Kind: "target_health_check", Method: healthMethodDefinition{"GET", []string{"GET", "HEAD"}}, Path: passthroughPathDefinition{1, PassthroughPathMaxBytes}, SuccessStatuses: healthStatusesDefinition{[]int{200}, 1, 16, 200, 299, false}, Sources: []string{"yaml", "console"}, YAMLRequiresRestart: true}
}

type activeSettingDefinition struct {
	Key     string   `json:"key"`
	Kind    string   `json:"kind"`
	Default string   `json:"default"`
	Minimum string   `json:"minimum,omitempty"`
	Maximum string   `json:"maximum,omitempty"`
	Values  []string `json:"values,omitempty"`
}
type ActiveResilienceDefinition struct {
	Key                 string                    `json:"key"`
	Group               string                    `json:"group"`
	Kind                string                    `json:"kind"`
	Fields              []activeSettingDefinition `json:"fields"`
	Sources             []string                  `json:"sources"`
	RestartRequired     bool                      `json:"restart_required"`
	YAMLRequiresRestart bool                      `json:"yaml_requires_restart"`
}

func (ActiveResilienceDefinition) parameterDescriptor()         {}
func (d ActiveResilienceDefinition) bootSpec() (string, string) { return d.Key, "" }
func ActiveResilienceMetadata() ActiveResilienceDefinition {
	return ActiveResilienceDefinition{Key: "resiliency", Group: "resilience", Kind: "active_resilience", Fields: []activeSettingDefinition{{Key: "state_timeout", Kind: "duration", Default: "2s", Minimum: "100ms", Maximum: "1m"}, {Key: "state_retention", Kind: "duration", Default: "24h", Minimum: "10m", Maximum: "720h"}, {Key: "health_checks.interval", Kind: "duration", Default: "30s", Minimum: "1s", Maximum: "1h"}, {Key: "health_checks.timeout", Kind: "duration", Default: "5s", Minimum: "100ms", Maximum: "1m"}, {Key: "health_checks.stale_after", Kind: "duration", Default: "90s", Minimum: "1s", Maximum: "24h"}, {Key: "health_checks.max_concurrent", Kind: "integer", Default: "4", Minimum: "1", Maximum: "64"}, {Key: "health_checks.failure_threshold", Kind: "integer", Default: "2", Minimum: "1", Maximum: "100"}, {Key: "health_checks.success_threshold", Kind: "integer", Default: "1", Minimum: "1", Maximum: "100"}, {Key: "health_checks.unknown_policy", Kind: "enum", Default: "deny", Values: []string{"deny", "allow"}}, {Key: "shared_circuit.half_open_lease", Kind: "duration", Default: "30s", Minimum: "1s", Maximum: "10m"}}, Sources: []string{"yaml", "console"}, YAMLRequiresRestart: true}
}
func ParameterDefinitionsV23() ParameterCatalogV2 {
	out := ParameterDefinitionsV22()
	out.Version = 23
	out.Parameters = append(out.Parameters, TargetHealthMetadata(), ActiveResilienceMetadata())
	return out
}
