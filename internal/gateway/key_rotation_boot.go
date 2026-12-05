package gateway

import "github.com/m7gtw/gateway/internal/config"

// Configuration loading captures trust in production. Explicit constructors
// also fail closed for enabled rotation in manually assembled configurations.
func captureRotationKeyrings(c *config.Config) error {
	if c.Features["provider_key_rotation"] {
		if err := c.CaptureProviderKeyring(); err != nil {
			return err
		}
	}
	if c.Features["session_key_rotation"] {
		if err := c.CaptureSessionKeyring(); err != nil {
			return err
		}
	}
	return nil
}
