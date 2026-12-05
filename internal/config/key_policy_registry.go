package config

type keyExpiryDefinition struct {
	Default                *string  `json:"default"`
	Fields                 []string `json:"fields"`
	Exclusive              bool     `json:"exclusive"`
	NeverOnOmissionOrNull  bool     `json:"never_on_omission_or_null"`
	DurationPattern        string   `json:"duration_pattern"`
	DurationMaximumSeconds int64    `json:"duration_maximum_seconds"`
}
type keyTagDefinition struct {
	MaxItems          int  `json:"max_items"`
	MaxNameBytes      int  `json:"max_name_bytes"`
	MaxValueBytes     int  `json:"max_value_bytes"`
	PropagatesToUsage bool `json:"propagates_to_usage"`
}
type KeyPolicyDefinition struct {
	Key                    string              `json:"key"`
	Group                  string              `json:"group"`
	Kind                   string              `json:"kind"`
	Default                KeyPolicy           `json:"default"`
	Expiry                 keyExpiryDefinition `json:"expiry"`
	Tags                   keyTagDefinition    `json:"tags"`
	MaximumLifetimeSeconds int64               `json:"maximum_lifetime_seconds"`
	Sources                []string            `json:"sources"`
	RestartRequired        bool                `json:"restart_required"`
	YAMLRequiresRestart    bool                `json:"yaml_requires_restart"`
}

func (KeyPolicyDefinition) parameterDescriptor()         {}
func (d KeyPolicyDefinition) bootSpec() (string, string) { return d.Key, "" }
func KeyPolicyMetadata() KeyPolicyDefinition {
	return KeyPolicyDefinition{Key: "security.key_policy", Group: "security", Kind: "managed_key_policy", Default: KeyPolicy{}.Normalized(), Expiry: keyExpiryDefinition{Fields: []string{"expires_at", "expires_in"}, Exclusive: true, NeverOnOmissionOrNull: true, DurationPattern: `^[1-9][0-9]*[smhdw]$`, DurationMaximumSeconds: MaxKeyDurationSeconds}, Tags: keyTagDefinition{MaxKeyTags, MaxKeyTagBytes, MaxKeyTagBytes, false}, MaximumLifetimeSeconds: MaxKeyDurationSeconds, Sources: []string{"default", "yaml", "console"}, YAMLRequiresRestart: true}
}

type keyLifecycleBound struct {
	Default string `json:"default"`
	Minimum string `json:"minimum"`
	Maximum string `json:"maximum"`
}
type keyLifecycleBatch struct {
	Default int `json:"default"`
	Minimum int `json:"minimum"`
	Maximum int `json:"maximum"`
}
type keyWarningsDefinition struct {
	Default        []string `json:"default"`
	MaximumItems   int      `json:"maximum_items"`
	MaximumSeconds int64    `json:"maximum_seconds"`
	ZeroMeans      string   `json:"zero_means"`
}
type KeyLifecycleDefinition struct {
	Key                 string                `json:"key"`
	Group               string                `json:"group"`
	Kind                string                `json:"kind"`
	Interval            keyLifecycleBound     `json:"interval"`
	StateTimeout        keyLifecycleBound     `json:"state_timeout"`
	BatchSize           keyLifecycleBatch     `json:"batch_size"`
	WarningBefore       keyWarningsDefinition `json:"warning_before"`
	OneShot             bool                  `json:"one_shot"`
	ConfirmationBytes   int                   `json:"confirmation_bytes"`
	SecretRetrieval     bool                  `json:"secret_retrieval"`
	ExpiryAnchor        string                `json:"expiry_anchor"`
	Sources             []string              `json:"sources"`
	RestartRequired     bool                  `json:"restart_required"`
	YAMLRequiresRestart bool                  `json:"yaml_requires_restart"`
}

func (KeyLifecycleDefinition) parameterDescriptor()         {}
func (d KeyLifecycleDefinition) bootSpec() (string, string) { return d.Key, "" }
func KeyLifecycleMetadata() KeyLifecycleDefinition {
	return KeyLifecycleDefinition{Key: "security.key_lifecycle", Group: "security", Kind: "key_lifecycle", Interval: keyLifecycleBound{"30s", "1s", "1h"}, StateTimeout: keyLifecycleBound{"5s", "100ms", "1m"}, BatchSize: keyLifecycleBatch{100, 1, 1000}, WarningBefore: keyWarningsDefinition{[]string{"168h", "24h", "0s"}, 8, 31536000, "expired_notice"}, OneShot: true, ConfirmationBytes: 32, ExpiryAnchor: "actual_activation", Sources: []string{"default", "yaml", "console"}, YAMLRequiresRestart: true}
}

type BootstrapExpiryDefinition struct {
	Key                 string   `json:"key"`
	Group               string   `json:"group"`
	Kind                string   `json:"kind"`
	Default             *string  `json:"default"`
	Format              string   `json:"format"`
	Relative            bool     `json:"relative"`
	Sources             []string `json:"sources"`
	RestartRequired     bool     `json:"restart_required"`
	YAMLRequiresRestart bool     `json:"yaml_requires_restart"`
}

func (BootstrapExpiryDefinition) parameterDescriptor()         {}
func (d BootstrapExpiryDefinition) bootSpec() (string, string) { return d.Key, "" }
func BootstrapExpiryMetadata() BootstrapExpiryDefinition {
	return BootstrapExpiryDefinition{Key: "keys[].expires_at", Group: "security", Kind: "bootstrap_key_expiry", Format: "RFC3339", Sources: []string{"yaml"}, RestartRequired: true, YAMLRequiresRestart: true}
}
func ParameterDefinitionsV24() ParameterCatalogV2 {
	out := ParameterDefinitionsV23()
	out.Version = 24
	out.Parameters = append(out.Parameters, BootstrapExpiryMetadata(), KeyPolicyMetadata(), KeyLifecycleMetadata())
	return out
}
