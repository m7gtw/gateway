package gateway

import (
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// keyRotationView reports startup policy, never secret references, material or
// key-derived identifiers. Configured/eligible state is not a health verdict.
func keyRotationView(c *config.Config, now time.Time) map[string]any {
	providerSource := "default"
	if c.Storage.ProviderEncryptionKeyEnv != "" || c.Storage.ProviderEncryptionPreviousKeyEnv != "" || c.DeclaredFeatures["provider_key_rotation"] {
		providerSource = "yaml"
	}
	p := c.Storage.Reencrypt.Effective()
	reencryptSource := "default"
	if c.Storage.Reencrypt.PageSize != 0 || c.Storage.Reencrypt.Timeout != "" || c.Storage.Reencrypt.MaxCiphertextMiB != 0 {
		reencryptSource = "yaml"
	}
	return map[string]any{
		"provider": map[string]any{
			"enabled":               c.Features["provider_key_rotation"],
			"current_configured":    c.Storage.ProviderEncryptionKeyEnv != "",
			"previous_configured":   c.Storage.ProviderEncryptionPreviousKeyEnv != "",
			"previous_read_enabled": c.Features["provider_key_rotation"] && c.ProviderPreviousKeyAvailable(),
			"source":                providerSource,
			"restart_required":      true,
		},
		"session": c.SessionKeyringStatus(now),
		"reencrypt": map[string]any{
			"page_size":          p.PageSize,
			"timeout":            p.Duration().String(),
			"max_ciphertext_mib": p.MaxCiphertextMiB,
			"source":             reencryptSource,
			"restart_required":   false,
			"requires_offline":   true,
		},
	}
}
