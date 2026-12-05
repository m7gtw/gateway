package config

type credentialIntegerBounds struct {
	Default int `json:"default"`
	Minimum int `json:"minimum"`
	Maximum int `json:"maximum"`
}
type credentialDurationBounds struct {
	Default   string `json:"default"`
	Minimum   string `json:"minimum"`
	Maximum   string `json:"maximum"`
	Precision string `json:"precision"`
}
type credentialSecretBounds struct {
	MinimumBytes int  `json:"minimum_bytes"`
	MaximumBytes int  `json:"maximum_bytes"`
	WriteOnly    bool `json:"write_only"`
}
type credentialStatusBounds struct {
	Default  []int `json:"default"`
	Minimum  int   `json:"minimum"`
	Maximum  int   `json:"maximum"`
	MaxItems int   `json:"max_items"`
}
type credentialBodyBounds struct {
	credentialIntegerBounds
	ZeroSelectsDefault bool `json:"zero_selects_default"`
}
type ProviderCredentialPoolDefinition struct {
	Key                   string                   `json:"key"`
	Group                 string                   `json:"group"`
	Kind                  string                   `json:"kind"`
	Presence              string                   `json:"presence"`
	Sources               []string                 `json:"sources"`
	RestartRequired       bool                     `json:"restart_required"`
	YAMLRequiresRestart   bool                     `json:"yaml_requires_restart"`
	MaxEntries            int                      `json:"max_entries"`
	CredentialIDPattern   string                   `json:"credential_id_pattern"`
	PrimaryRequired       bool                     `json:"primary_required"`
	StaticAuthOnly        bool                     `json:"static_auth_only"`
	Weight                credentialIntegerBounds  `json:"weight"`
	Cooldown              credentialDurationBounds `json:"cooldown"`
	Secret                credentialSecretBounds   `json:"secret"`
	CooldownStatuses      credentialStatusBounds   `json:"cooldown_statuses"`
	SelectionMaxBodyBytes credentialBodyBounds     `json:"selection_max_body_bytes"`
}

func (ProviderCredentialPoolDefinition) parameterDescriptor()         {}
func (d ProviderCredentialPoolDefinition) bootSpec() (string, string) { return d.Key, "" }
func ProviderCredentialPoolMetadata() ProviderCredentialPoolDefinition {
	return ProviderCredentialPoolDefinition{Key: "providers[].credentials", Group: "provider", Kind: "provider_credential_pool", Presence: "optional", Sources: []string{"yaml", "console"}, YAMLRequiresRestart: true, MaxEntries: MaxProviderCredentials, CredentialIDPattern: providerCredentialID.String(), PrimaryRequired: true, StaticAuthOnly: true, Weight: credentialIntegerBounds{ProviderCredential{}.EffectiveWeight(), 1, 1000}, Cooldown: credentialDurationBounds{ProviderCredential{}.CooldownDuration().String(), "0s", "1h0m0s", "milliseconds"}, Secret: credentialSecretBounds{1, 2048, true}, CooldownStatuses: credentialStatusBounds{Provider{}.EffectiveCredentialCooldownStatuses(), 400, 599, 32}, SelectionMaxBodyBytes: credentialBodyBounds{credentialIntegerBounds{int(Provider{}.CredentialSelectionBodyLimit()), 1024, 1048576}, true}}
}

// Published V1..V12 descriptors remain byte-for-byte unchanged.
func ParameterDefinitionsV13() ParameterCatalogV2 {
	out := ParameterDefinitionsV12()
	out.Version = 13
	out.Parameters = append(out.Parameters, ProviderCredentialPoolMetadata())
	return out
}
