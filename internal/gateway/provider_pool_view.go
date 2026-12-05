package gateway

import "github.com/m7gtw/gateway/internal/config"

func addProviderPoolView(view map[string]any, p config.Provider, source string) {
	if !p.HasCredentialPool() {
		return
	}
	fieldSource := func(explicit bool) string {
		if explicit {
			return source
		}
		return "default"
	}
	entries := make([]map[string]any, 0, len(p.Credentials))
	for _, entry := range p.Credentials {
		materialSource := "unconfigured"
		if entry.APIKey != "" {
			materialSource = "console"
		} else if entry.APIKeyEnv != "" {
			materialSource = "yaml"
		}
		configured := entry.APIKey != "" || (entry.APIKeyEnv != "" && config.Secret(entry.APIKeyEnv) != "")
		entries = append(entries, map[string]any{"id": entry.ID, "weight": entry.EffectiveWeight(), "weight_source": fieldSource(entry.Weight != nil), "cooldown": entry.CooldownDuration().String(), "cooldown_source": fieldSource(entry.Cooldown != ""), "disabled": entry.Disabled, "credential_configured": configured, "credential_source": materialSource})
		if entry.ID == p.PrimaryCredentialID {
			view["credential_configured"] = configured
		}
	}
	view["credentials"] = entries
	view["primary_credential_id"] = p.PrimaryCredentialID
	view["credential_pool_source"] = source
	view["credential_cooldown_statuses"] = p.EffectiveCredentialCooldownStatuses()
	view["credential_cooldown_statuses_source"] = fieldSource(p.CredentialCooldownStatuses != nil)
	view["credential_selection_max_body_bytes"] = p.CredentialSelectionBodyLimit()
	view["credential_selection_max_body_bytes_source"] = fieldSource(p.CredentialSelectionMaxBodyBytes != 0)
}
