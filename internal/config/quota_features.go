package config

import "fmt"

func (c *Config) ValidateQuotaExtensions() error {
	for _, flag := range []string{"quota_streaming", "quota_native_protocols", "quota_embeddings", "quota_media"} {
		if c.Features[flag] && !c.Features["budget_limits"] && !c.Features["tpm_limits"] {
			return fmt.Errorf("%s requires budget_limits or tpm_limits", flag)
		}
	}
	if c.Features["quota_streaming"] && !c.Features["stream_usage"] {
		return fmt.Errorf("quota_streaming requires stream_usage")
	}
	if c.Features["quota_finance"] && (!c.Features["quota_management"] || !c.Features["durable_usage"]) {
		return fmt.Errorf("quota_finance requires quota_management and durable_usage")
	}
	if c.Features["quota_manual_release"] && !c.Features["quota_finance"] {
		return fmt.Errorf("quota_manual_release requires quota_finance")
	}
	if c.Features["stream_settle_on_disconnect"] && !c.Features["stream_usage"] {
		return fmt.Errorf("stream_settle_on_disconnect requires stream_usage")
	}
	if c.Features["stream_settle_overrides"] && !c.Features["stream_usage"] {
		return fmt.Errorf("stream_settle_overrides requires stream_usage")
	}
	return nil
}
