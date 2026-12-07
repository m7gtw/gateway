package config

import (
	"errors"
	"strconv"

	"go.yaml.in/yaml/v3"
)

// These value-only origins belong to the existing boot blocks. They capture
// effective YAML presence, never keys, targets, secrets or live service state.
type domainOrigins struct {
	known    bool
	explicit [6]bool
}

type DomainPolicySettings struct {
	Enabled  bool          `json:"enabled"`
	Settings []BootSetting `json:"settings"`
}
type SecretPolicySettings struct {
	Enabled    bool          `json:"enabled"`
	Configured *bool         `json:"configured"`
	Kind       *string       `json:"kind"`
	Settings   []BootSetting `json:"settings"`
}
type LogPolicyEntry struct {
	Type     *string       `json:"type"`
	Settings []BootSetting `json:"settings"`
}
type LogPolicySettings struct {
	Enabled         bool             `json:"enabled"`
	ConfiguredCount *int             `json:"configured_count"`
	Entries         []LogPolicyEntry `json:"entries"`
}
type IntegrationPolicySettings struct {
	SecretManager   SecretPolicySettings `json:"secret_manager"`
	LogDestinations LogPolicySettings    `json:"log_destinations"`
}

func markDomainOrigins(doc *yaml.Node, c *Config) error {
	var selected struct {
		Realtime struct {
			MaxSession string          `yaml:"max_session"`
			Sessions   *int            `yaml:"max_sessions_per_key"`
			Keys       *map[string]int `yaml:"key_session_limits"`
			Output     *int64          `yaml:"default_max_output_tokens"`
		} `yaml:"realtime"`
		Vector struct {
			Stores    *int   `yaml:"max_stores_per_team"`
			Documents *int   `yaml:"max_documents"`
			Bytes     *int64 `yaml:"max_bytes"`
			Chunks    *int   `yaml:"max_chunks"`
			Chars     *int   `yaml:"chunk_chars"`
			Overlap   *int   `yaml:"chunk_overlap"`
		} `yaml:"vector_stores"`
		Secret struct {
			Refresh *int `yaml:"refresh_seconds"`
		} `yaml:"secret_manager"`
		Logs []struct {
			Flush *int `yaml:"flush_seconds"`
			Batch *int `yaml:"max_batch"`
		} `yaml:"log_destinations"`
	}
	if err := doc.Decode(&selected); err != nil {
		return errors.New("application policy provenance is unavailable")
	}
	r, v := selected.Realtime, selected.Vector
	c.Realtime.metadata = domainOrigins{known: true, explicit: [6]bool{r.MaxSession != "", r.Sessions != nil, r.Keys != nil, r.Output != nil}}
	c.VectorStores.metadata = domainOrigins{known: true, explicit: [6]bool{v.Stores != nil, v.Documents != nil, v.Bytes != nil, v.Chunks != nil, v.Chars != nil, v.Overlap != nil}}
	c.SecretManager.metadata = domainOrigins{known: true, explicit: [6]bool{selected.Secret.Refresh != nil}}
	if len(selected.Logs) != len(c.LogDestinations) {
		return errors.New("integration policy provenance is unavailable")
	}
	for i, d := range selected.Logs {
		c.LogDestinations[i].metadata = domainOrigins{known: true, explicit: [6]bool{d.Flush != nil, d.Batch != nil}}
	}
	return nil
}

func domainRow(group, key, fallback, value string, origins domainOrigins, index int, valid bool) BootSetting {
	row := BootSetting{Key: group + "." + key, Group: group, Default: fallback, RestartRequired: true}
	if origins.known && valid {
		source := "default"
		if origins.explicit[index] {
			source = "yaml"
		}
		row.Value, row.Source = &value, &source
	}
	return row
}

// PolicySettings is a boot-policy projection, not a live session inventory.
// Per-key identifiers and values are never enumerated; only their count is safe.
func (r RealtimeConfig) PolicySettings(enabled bool) DomainPolicySettings {
	r.runtime = nil // This row is immutable startup policy, never the live editor.
	valid := r.Validate() == nil
	session := r.MaxSessionsPerKey
	if session == 0 {
		session = int(applicationPolicies[realtimeSessionsPolicy].integerDefault)
	}
	return DomainPolicySettings{Enabled: enabled, Settings: []BootSetting{
		domainRow("realtime", "max_session", applicationPolicies[realtimeSessionPolicy].fallback, httpDurationString(r.SessionCeiling()), r.metadata, 0, valid),
		domainRow("realtime", "max_sessions_per_key", applicationPolicies[realtimeSessionsPolicy].fallback, strconv.Itoa(session), r.metadata, 1, valid),
		domainRow("realtime", "key_session_limits", "0", strconv.Itoa(len(r.KeySessionLimits)), r.metadata, 2, valid),
		domainRow("realtime", "default_max_output_tokens", applicationPolicies[realtimeOutputPolicy].fallback, strconv.FormatInt(r.MaxOutputTokens(), 10), r.metadata, 3, valid),
	}}
}

// VectorPolicySettings describes the consumed capacity/chunking policy, not a
// new vector engine, stored content, OCR alias or team inventory.
func (c *Config) VectorPolicySettings() DomainPolicySettings {
	v := c.VectorStores
	limits := c.VectorStoreLimits()
	valid := validVectorScalarPolicy(v)
	keys := [6]string{"max_stores_per_team", "max_documents", "max_bytes", "max_chunks", "chunk_chars", "chunk_overlap"}
	defaults := [6]string{applicationPolicies[vectorStoresPolicy].fallback, applicationPolicies[vectorDocumentsPolicy].fallback, applicationPolicies[vectorBytesPolicy].fallback, applicationPolicies[vectorChunksPolicy].fallback, applicationPolicies[vectorCharactersPolicy].fallback, applicationPolicies[vectorOverlapPolicy].fallback}
	values := [6]int64{int64(limits.MaxStoresPerTeam), int64(limits.MaxDocuments), limits.MaxBytes, int64(limits.MaxChunks), int64(limits.ChunkChars), int64(limits.ChunkOverlap)}
	out := DomainPolicySettings{Enabled: c.Features["vector_stores"], Settings: make([]BootSetting, 6)}
	for i, key := range keys {
		out.Settings[i] = domainRow("vector_stores", key, defaults[i], strconv.FormatInt(values[i], 10), v.metadata, i, valid)
	}
	return out
}

// IntegrationPolicySettings never resolves a secret or probes a destination.
// Configured means declared in the decoded boot policy, not healthy/connected.
func (c *Config) IntegrationPolicySettings() IntegrationPolicySettings {
	s := c.SecretManager
	refresh := s.RefreshSeconds
	if refresh == 0 {
		refresh = int(applicationPolicies[secretRefreshPolicy].integerDefault)
	}
	secret := SecretPolicySettings{Enabled: c.Features["secret_manager"], Settings: []BootSetting{domainRow("secret_manager", "refresh_seconds", applicationPolicies[secretRefreshPolicy].fallback, strconv.Itoa(refresh), s.metadata, 0, validApplicationInteger(secretRefreshPolicy, int64(refresh)))}}
	if s.metadata.known {
		configured := s.Kind != ""
		known := !configured
		switch s.Kind {
		case "hashicorp_vault", "cyberark_conjur", "aws_secrets_manager", "gcp_secret_manager", "azure_key_vault":
			known = true
			kind := s.Kind
			secret.Kind = &kind
		}
		if known {
			secret.Configured = &configured
		}
	}
	logs := LogPolicySettings{Enabled: c.Features["log_destinations"], Entries: []LogPolicyEntry{}}
	// An empty decoded list is known through the existing boot block's origin.
	if s.metadata.known {
		n := len(c.LogDestinations)
		if n <= 10 {
			logs.ConfiguredCount = &n
		}
	}
	if len(c.LogDestinations) <= 10 {
		for _, d := range c.LogDestinations {
			entry := LogPolicyEntry{Settings: []BootSetting{
				domainRow("log_destinations", "flush_seconds", applicationPolicies[destinationFlushPolicy].fallback, strconv.Itoa(d.Flush()), d.metadata, 0, validApplicationInteger(destinationFlushPolicy, int64(d.Flush()))),
				domainRow("log_destinations", "max_batch", applicationPolicies[destinationBatchPolicy].fallback, strconv.Itoa(d.Batch()), d.metadata, 1, validApplicationInteger(destinationBatchPolicy, int64(d.Batch()))),
			}}
			if d.metadata.known {
				switch d.Type {
				case "s3", "gcs", "azure_blob", "langfuse", "datadog", "http":
					kind := d.Type
					entry.Type = &kind
				}
			}
			logs.Entries = append(logs.Entries, entry)
		}
	}
	if c.logDestinationRuntime != nil {
		logs = cloneLogPolicySettings(c.logDestinationRuntime.boot)
		logs.Enabled = c.Features["log_destinations"]
	}
	return IntegrationPolicySettings{SecretManager: secret, LogDestinations: logs}
}
