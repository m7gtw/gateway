package config

import (
	"fmt"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// ProviderRequestLabelsConfig (provider_request_labels) names the
// request labels the gateway adds to generateContent calls on Vertex AI
// targets, so the cloud bill can be broken down by the gateway's own
// organization, team and key. Every field is optional and is read on each
// request, so a change applies without a restart.
type ProviderRequestLabelsConfig struct {
	// Organization, Team and KeyID are the label keys (defaults
	// organization, team and key_id). Each follows the provider's rule for
	// a label key: 1 to 63 characters, a lowercase letter first, then
	// lowercase letters, digits, underscores and dashes.
	Organization string `yaml:"organization,omitempty" json:"organization,omitempty"`
	Team         string `yaml:"team,omitempty" json:"team,omitempty"`
	KeyID        string `yaml:"key_id,omitempty" json:"key_id,omitempty"`
	// Values says how the identifiers are written: policy (default) sends
	// them as they are unless the caller's team has a content capture
	// policy with identifiers: hashed; hashed always sends a keyed digest.
	Values string `yaml:"values,omitempty" json:"values,omitempty"`
}

const (
	ProviderRequestLabelValuesPolicy = "policy"
	ProviderRequestLabelValuesHashed = "hashed"
	// ProviderRequestLabelMaxLength and ProviderRequestLabelMaxCount are
	// the provider's limits for one generateContent call.
	ProviderRequestLabelMaxLength = 63
	ProviderRequestLabelMaxCount  = 64
)

var providerRequestLabelKey = lazyregexp.New(`^[a-z][a-z0-9_-]{0,62}$`)

// ValidProviderRequestLabelKey reports whether name is a label key the
// provider accepts.
func ValidProviderRequestLabelKey(name string) bool {
	return providerRequestLabelKey.MatchString(name)
}

func labelName(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

// OrganizationLabel, TeamLabel and KeyIDLabel are the effective label keys.
func (l ProviderRequestLabelsConfig) OrganizationLabel() string {
	return labelName(l.Organization, "organization")
}

func (l ProviderRequestLabelsConfig) TeamLabel() string { return labelName(l.Team, "team") }

func (l ProviderRequestLabelsConfig) KeyIDLabel() string { return labelName(l.KeyID, "key_id") }

// ValuesMode is the effective values setting.
func (l ProviderRequestLabelsConfig) ValuesMode() string {
	return labelName(l.Values, ProviderRequestLabelValuesPolicy)
}

// ValidateProviderRequestLabels checks the block even with the flag off,
// so turning the flag on never sends a label the provider refuses.
func (c *Config) ValidateProviderRequestLabels() error {
	l := c.ProviderRequestLabels
	names := []struct{ field, value string }{
		{"organization", l.OrganizationLabel()},
		{"team", l.TeamLabel()},
		{"key_id", l.KeyIDLabel()},
	}
	seen := map[string]string{}
	for _, n := range names {
		if !ValidProviderRequestLabelKey(n.value) {
			return fmt.Errorf("provider_request_labels.%s must be a label key of 1 to %d characters: a lowercase letter, then lowercase letters, digits, underscores or dashes", n.field, ProviderRequestLabelMaxLength)
		}
		if other, dup := seen[n.value]; dup {
			return fmt.Errorf("provider_request_labels.%s and provider_request_labels.%s must be different label keys", other, n.field)
		}
		seen[n.value] = n.field
	}
	switch l.ValuesMode() {
	case ProviderRequestLabelValuesPolicy, ProviderRequestLabelValuesHashed:
	default:
		return fmt.Errorf("provider_request_labels.values must be policy or hashed")
	}
	for _, p := range c.Providers {
		if err := validateProviderStaticLabels(p, seen); err != nil {
			return err
		}
	}
	return nil
}

// ProviderStaticLabelMaxCount is how many static labels one connection may
// declare: the provider's 64 less the three the gateway's request
// labels may add, so both always fit in one call.
const ProviderStaticLabelMaxCount = ProviderRequestLabelMaxCount - 3

var providerRequestLabelValue = lazyregexp.New(`^[a-z0-9_-]{0,63}$`)

// validateProviderStaticLabels checks providers[].request_labels
// (provider_static_labels) even with the flag off: only a connection whose
// API carries request labels (Vertex AI generateContent) may declare them,
// each key and value follows the provider's rule, and no key is one of the
// gateway's own request label keys (reserved), which always win.
func validateProviderStaticLabels(p Provider, reserved map[string]string) error {
	if len(p.RequestLabels) == 0 {
		return nil
	}
	if !p.VertexGemini() {
		return fmt.Errorf("provider %q: request_labels need a connection whose API carries request labels: protocol gemini with a Vertex AI base URL (generateContent); the %s API of this connection has none", p.ID, providerLabelMode(p))
	}
	if len(p.RequestLabels) > ProviderStaticLabelMaxCount {
		return fmt.Errorf("provider %q: request_labels holds at most %d labels", p.ID, ProviderStaticLabelMaxCount)
	}
	for name, value := range p.RequestLabels {
		if !ValidProviderRequestLabelKey(name) {
			return fmt.Errorf("provider %q: request_labels key %q must be 1 to %d characters: a lowercase letter, then lowercase letters, digits, underscores or dashes", p.ID, name, ProviderRequestLabelMaxLength)
		}
		if !providerRequestLabelValue.MatchString(value) {
			return fmt.Errorf("provider %q: request_labels.%s must be up to %d lowercase letters, digits, underscores or dashes", p.ID, name, ProviderRequestLabelMaxLength)
		}
		if field, taken := reserved[name]; taken {
			return fmt.Errorf("provider %q: request_labels key %q is the key of provider_request_labels.%s; choose another", p.ID, name, field)
		}
	}
	return nil
}

// providerLabelMode names the API of a connection for the request_labels
// error.
func providerLabelMode(p Provider) string {
	switch {
	case p.Protocol == "gemini":
		return "Gemini API (generativelanguage.googleapis.com)"
	case p.Preset != "":
		return p.Preset
	}
	return p.Protocol
}
