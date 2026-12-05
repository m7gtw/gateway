package config

import "fmt"

// ValidateQuotaVideo separates the asynchronous job lifecycle from generic
// passthrough video routes and from token denominated TPM.
func (c *Config) ValidateQuotaVideo() error {
	if c.Features["quota_video"] && (!c.Features["quota_media"] || !c.Features["durable_usage"] || !c.Features["video_generation"]) {
		return fmt.Errorf("quota_video requires quota_media, durable_usage and video_generation")
	}
	return nil
}
