// Package sessionkey seals the short-lived states the console derives from
// the session signing key (sign-in flows, pending challenges): one AES-GCM
// key per domain, opened under every key the rotation still verifies.
package sessionkey

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"errors"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// Derive is the key of one domain under the session signing key.
func Derive(key []byte, domain string) []byte {
	if len(key) == 0 {
		return nil
	}
	sum := sha256.Sum256(append([]byte(domain), key...))
	return sum[:]
}

// AEAD is the cipher of one domain under key.
func AEAD(key []byte, domain string) (cipher.AEAD, error) {
	if len(key) == 0 {
		return nil, errors.New("session key unavailable")
	}
	block, err := aes.NewCipher(Derive(key, domain))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// OpenAEAD opens raw (nonce, then ciphertext) under any key c still
// verifies at now.
func OpenAEAD(c *config.Config, domain string, raw, aad []byte, now time.Time) ([]byte, error) {
	for _, key := range c.SessionVerificationKeys(now) {
		a, err := AEAD(key, domain)
		if err != nil || len(raw) < a.NonceSize() {
			continue
		}
		if body, err := a.Open(nil, raw[:a.NonceSize()], raw[a.NonceSize():], aad); err == nil {
			return body, nil
		}
	}
	return nil, errors.New("invalid sealed session state")
}
