package gateway

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"sync"
)

// Routing pin and bucket IDs are keyed digests, never plain hashes:
// a database reader of the shared routing state cannot test a guessed
// session value, key ID or team against a stored pin. The key is derived,
// in this order, from the current provider encryption key (the same on
// every replica of a deployment), the session signing key, or else a
// random per-process key (pins then stay on the replica that wrote them).
// Rotating the source key changes every ID once: pins form again on the
// next answer and canary buckets are drawn again.
type routingSecret struct {
	once   sync.Once
	key    []byte
	source string
}

func (s *Server) routingKey() ([]byte, string) {
	rs := &s.routingSecretState
	rs.once.Do(func() {
		if s.base != nil {
			if ring, err := s.base.ProviderSecretRing(); err == nil && ring != nil {
				rs.key, rs.source = ring.Derive("gateway-routing-pin:v2"), "provider_encryption_key"
				return
			}
			if key := s.base.SessionSigningKey(); len(key) > 0 {
				mac := hmac.New(sha256.New, key)
				_, _ = mac.Write([]byte("gateway-routing-pin:v2"))
				rs.key, rs.source = mac.Sum(nil), "session_signing_key"
				return
			}
		}
		rs.key = make([]byte, 32)
		_, _ = rand.Read(rs.key)
		rs.source = "process"
	})
	return rs.key, rs.source
}

// routingDigest is the keyed digest of one routing scope tuple.
func (s *Server) routingDigest(raw []byte) [32]byte {
	key, _ := s.routingKey()
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(raw)
	var out [32]byte
	copy(out[:], mac.Sum(nil))
	return out
}
