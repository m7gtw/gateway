package gateway

import (
	"crypto/sha256"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Routing pin IDs are keyed by the deployment: the same provider
// encryption key gives every replica the same ID, another key another one,
// and none of them is the plain sha256 a database reader could recompute.
func TestRoutingDigestIsKeyedByTheDeployment(t *testing.T) {
	t.Setenv("TEST_PIN_KEY_A", strings.Repeat("ab", 32))
	t.Setenv("TEST_PIN_KEY_B", strings.Repeat("cd", 32))
	server := func(env string) *Server {
		c := &config.Config{Features: map[string]bool{}}
		c.Storage.ProviderEncryptionKeyEnv = env
		if env != "" {
			if err := c.CaptureProviderKeyring(); err != nil {
				t.Fatal(err)
			}
		}
		return &Server{base: c}
	}
	raw := []byte(`["routing-affinity-v2","key","org","team","vk_1","chat","chat",""]`)
	a1, a2, b := server("TEST_PIN_KEY_A"), server("TEST_PIN_KEY_A"), server("TEST_PIN_KEY_B")
	if a1.routingDigest(raw) != a2.routingDigest(raw) {
		t.Fatal("two replicas with one key disagree")
	}
	if a1.routingDigest(raw) == b.routingDigest(raw) {
		t.Fatal("another deployment key gives the same pin ID")
	}
	if a1.routingDigest(raw) == sha256.Sum256(raw) {
		t.Fatal("pin ID is an unsalted sha256")
	}
	if _, source := a1.routingKey(); source != "provider_encryption_key" {
		t.Fatal("source", source)
	}
	// No key material: a random per-process key, still not the plain hash.
	p1, p2 := server(""), server("")
	if p1.routingDigest(raw) == p2.routingDigest(raw) || p1.routingDigest(raw) == sha256.Sum256(raw) {
		t.Fatal("process key not random")
	}
	if _, source := p1.routingKey(); source != "process" {
		t.Fatal("source", source)
	}
}
