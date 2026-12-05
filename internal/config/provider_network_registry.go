package config

type providerNoProxyDefinition struct {
	Default                []string `json:"default"`
	MaxItems               int      `json:"max_items"`
	MaxBytes               int      `json:"max_bytes"`
	DNS                    string   `json:"dns"`
	IPLiterals             bool     `json:"ip_literals"`
	CIDRs                  bool     `json:"cidrs"`
	Ports                  bool     `json:"ports"`
	DNSResolution          bool     `json:"dns_resolution"`
	ImplicitLoopbackBypass bool     `json:"implicit_loopback_bypass"`
}
type ProviderNetworkDefinition struct {
	Key                 string                    `json:"key"`
	Group               string                    `json:"group"`
	Kind                string                    `json:"kind"`
	Default             *string                   `json:"default"`
	Presence            string                    `json:"presence"`
	Inheritance         string                    `json:"inheritance"`
	Fields              []string                  `json:"fields"`
	ReferencePattern    string                    `json:"reference_pattern"`
	ReferenceMaxBytes   int                       `json:"reference_max_bytes"`
	ReferenceScope      string                    `json:"reference_scope"`
	FileMaxBytes        int                       `json:"file_max_bytes"`
	ProxySchemes        []string                  `json:"proxy_schemes"`
	NoProxy             providerNoProxyDefinition `json:"no_proxy"`
	Sources             []string                  `json:"sources"`
	RestartRequired     bool                      `json:"restart_required"`
	YAMLRequiresRestart bool                      `json:"yaml_requires_restart"`
}

func (ProviderNetworkDefinition) parameterDescriptor()         {}
func (d ProviderNetworkDefinition) bootSpec() (string, string) { return d.Key, "" }
func ProviderNetworkMetadata() ProviderNetworkDefinition {
	return ProviderNetworkDefinition{Key: "providers[].network", Group: "provider", Kind: "provider_network", Presence: "optional", Inheritance: "whole_profile", Fields: []string{"ca_file_env", "client_cert_file_env", "client_key_file_env", "proxy_url_env", "no_proxy"}, ReferencePattern: networkEnvName.String(), ReferenceMaxBytes: 128, ReferenceScope: "boot_same_provider_slot_or_global_slot", FileMaxBytes: 1 << 20, ProxySchemes: []string{"http", "https"}, NoProxy: providerNoProxyDefinition{Default: []string{}, MaxItems: ProviderNoProxyMaxItems, MaxBytes: ProviderNoProxyMaxBytes, DNS: "exact_or_subdomains_only", IPLiterals: true, CIDRs: true, Ports: true}, Sources: []string{"yaml", "console"}, YAMLRequiresRestart: true}
}
func ParameterDefinitionsV21() ParameterCatalogV2 {
	out := ParameterDefinitionsV20()
	out.Version = 21
	out.Parameters = append(out.Parameters, ProviderNetworkMetadata())
	return out
}
