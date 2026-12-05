package config

type passthroughMethodDefinition struct {
	Default        *string  `json:"default"`
	Values         []string `json:"values"`
	CreationPreset string   `json:"creation_preset"`
}
type passthroughPathDefinition struct {
	MinimumBytes int `json:"minimum_bytes"`
	MaximumBytes int `json:"maximum_bytes"`
}
type passthroughSubpathDefinition struct {
	Default         bool `json:"default"`
	MaximumBytes    int  `json:"maximum_bytes"`
	MaximumSegments int  `json:"maximum_segments"`
}
type passthroughUsageDefinition struct {
	Default                string   `json:"default"`
	Values                 []string `json:"values"`
	JSONMaxBytes           int      `json:"json_max_bytes"`
	SSERequires            string   `json:"sse_requires"`
	FinancialQualification bool     `json:"financial_qualification"`
}
type passthroughQueryDefinition struct {
	Default           []string `json:"default"`
	MaximumItems      int      `json:"maximum_items"`
	MaximumNameBytes  int      `json:"maximum_name_bytes"`
	MaximumWireBytes  int      `json:"maximum_wire_bytes"`
	MaximumValueBytes int      `json:"maximum_value_bytes"`
	Duplicates        bool     `json:"duplicates"`
}
type PassthroughDefinition struct {
	Key                 string                       `json:"key"`
	Group               string                       `json:"group"`
	Kind                string                       `json:"kind"`
	Default             *string                      `json:"default"`
	Capabilities        []string                     `json:"capabilities"`
	AliasPattern        string                       `json:"alias_pattern"`
	Method              passthroughMethodDefinition  `json:"method"`
	UpstreamPath        passthroughPathDefinition    `json:"upstream_path"`
	IncludeSubpath      passthroughSubpathDefinition `json:"include_subpath"`
	UsageProfile        passthroughUsageDefinition   `json:"usage_profile"`
	AllowedQueryParams  passthroughQueryDefinition   `json:"allowed_query_params"`
	Sources             []string                     `json:"sources"`
	RestartRequired     bool                         `json:"restart_required"`
	YAMLRequiresRestart bool                         `json:"yaml_requires_restart"`
}

func (PassthroughDefinition) parameterDescriptor()         {}
func (d PassthroughDefinition) bootSpec() (string, string) { return d.Key, "" }
func PassthroughMetadata() PassthroughDefinition {
	return PassthroughDefinition{Key: "models[].passthrough", Group: "models", Kind: "provider_passthrough", Capabilities: []string{"passthrough"}, AliasPattern: passthroughAlias.String(), Method: passthroughMethodDefinition{Values: []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"}, CreationPreset: "POST"}, UpstreamPath: passthroughPathDefinition{1, PassthroughPathMaxBytes}, IncludeSubpath: passthroughSubpathDefinition{false, PassthroughPathMaxBytes, PassthroughSuffixMaxSegments}, UsageProfile: passthroughUsageDefinition{"none", []string{"none", "openai_chat", "openai_responses", "anthropic_messages", "gemini_generate_content"}, PassthroughJSONMaxBytes, "stream_usage", false}, AllowedQueryParams: passthroughQueryDefinition{[]string{}, PassthroughQueryMaxItems, PassthroughQueryNameMaxBytes, PassthroughQueryMaxBytes, PassthroughQueryValueMaxBytes, false}, Sources: []string{"yaml", "console"}, YAMLRequiresRestart: true}
}
func ParameterDefinitionsV22() ParameterCatalogV2 {
	out := ParameterDefinitionsV21()
	out.Version = 22
	out.Parameters = append(out.Parameters, PassthroughMetadata())
	return out
}
