package config

import "encoding/hex"

// Serving candidates retain the boot trust instead of rereading a changed
// environment, mounted file or secret-manager value during unrelated edits.
func (c *Config) providerEncryptionKeyValid() bool {
	if c.ProviderKeyringCaptured() {
		return c.ProviderCurrentKeyAvailable()
	}
	key, err := hex.DecodeString(Secret(c.Storage.ProviderEncryptionKeyEnv))
	defer clear(key)
	return err == nil && len(key) == 32
}
