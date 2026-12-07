package config

type ratePolicyCountDefinition struct {
	Default        *int `json:"default"`
	Minimum        int  `json:"minimum"`
	Maximum        int  `json:"maximum"`
	CreationPreset int  `json:"creation_preset"`
}
type ratePolicyRPMDefinition struct {
	Minimum        int `json:"minimum"`
	Maximum        int `json:"maximum"`
	CreationPreset int `json:"creation_preset"`
}
type ratePolicyConcurrencyDefinition struct {
	Default  int      `json:"default"`
	Minimum  int      `json:"minimum"`
	Maximum  int      `json:"maximum"`
	Scope    string   `json:"scope"`
	Subjects []string `json:"subjects"`
}
type ratePolicyWindowDefinition struct {
	Default string   `json:"default"`
	Values  []string `json:"values"`
}
type ratePolicyModelDefinition struct {
	CanonicalExact bool `json:"canonical_exact"`
	Wildcards      bool `json:"wildcards"`
}
type RatePolicyDefinition struct {
	Key                 string                          `json:"key"`
	Group               string                          `json:"group"`
	Kind                string                          `json:"kind"`
	Sources             []string                        `json:"sources"`
	RestartRequired     bool                            `json:"restart_required"`
	YAMLRequiresRestart bool                            `json:"yaml_requires_restart"`
	LegacySubjects      []string                        `json:"legacy_subjects"`
	ModelSubjects       []string                        `json:"model_subjects"`
	RPM                 ratePolicyRPMDefinition         `json:"rpm"`
	MaxConcurrent       ratePolicyConcurrencyDefinition `json:"max_concurrent"`
	RequestsPerWindow   ratePolicyCountDefinition       `json:"requests_per_window"`
	Window              ratePolicyWindowDefinition      `json:"window"`
	ModelReference      ratePolicyModelDefinition       `json:"model_reference"`
}

func (RatePolicyDefinition) parameterDescriptor()         {}
func (d RatePolicyDefinition) bootSpec() (string, string) { return d.Key, "" }
func RatePolicyMetadata() RatePolicyDefinition {
	return RatePolicyDefinition{
		Key: "rate_policies[]", Group: "rates", Kind: "rate_policy", Sources: []string{"yaml", "console"}, YAMLRequiresRestart: true,
		LegacySubjects: []string{"key", "team", "end_user"}, ModelSubjects: []string{"model", "key_model"},
		RPM:               ratePolicyRPMDefinition{0, MaxRateRequestsPerWindow, 60},
		MaxConcurrent:     ratePolicyConcurrencyDefinition{0, 0, MaxRateConcurrency, "process", []string{"key", "team", "tenant"}},
		RequestsPerWindow: ratePolicyCountDefinition{nil, 1, MaxRateRequestsPerWindow, 60},
		Window:            ratePolicyWindowDefinition{DefaultRateWindow, []string{"1m", "1h", "1d"}},
		ModelReference:    ratePolicyModelDefinition{true, false},
	}
}

// Append only; every previously published catalog remains byte-identical.
func ParameterDefinitionsV14() ParameterCatalogV2 {
	out := ParameterDefinitionsV13()
	out.Version = 14
	out.Parameters = append(out.Parameters, RatePolicyMetadata())
	return out
}
