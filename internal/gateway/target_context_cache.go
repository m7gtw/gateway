package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
)

// Contextual restrictions do not appear in the original request bytes. Keep
// the established key for an unchanged set, and add only a private hash when
// filtering changed eligible destinations (including legacy tag routing).
func eligibleTargetCacheIdentity(c *config.Config, m *config.Model) []byte {
	if m == nil {
		return nil
	}
	original, _ := c.ResolveModel(m.ID)
	if original == nil {
		return nil
	}
	declared, _ := json.Marshal(original.Targets)
	eligible, _ := json.Marshal(m.Targets)
	if bytes.Equal(declared, eligible) {
		return nil
	}
	digest := sha256.Sum256(eligible)
	return digest[:]
}
