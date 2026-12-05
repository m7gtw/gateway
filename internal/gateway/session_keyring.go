package gateway

import (
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/sessionkey"
)

func sessionMAC(key []byte, payload, binding string) string {
	if len(key) == 0 {
		return ""
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(payload + binding))
	return payload + "." + hex.EncodeToString(mac.Sum(nil))
}

func validSessionMAC(c *config.Config, payload, value, binding string, now time.Time) bool {
	for _, key := range c.SessionVerificationKeys(now) {
		if subtle.ConstantTimeCompare([]byte(sessionMAC(key, payload, binding)), []byte(value)) == 1 {
			return true
		}
	}
	return false
}

func derivedSessionKey(key []byte, domain string) []byte { return sessionkey.Derive(key, domain) }

func sessionAEAD(key []byte, domain string) (cipher.AEAD, error) {
	return sessionkey.AEAD(key, domain)
}

func responseKeyFromSession(key []byte) []byte { return derivedSessionKey(key, "gateway-response-id:") }
func conversationKeyFromResponse(key []byte) []byte {
	if len(key) == 0 {
		return nil
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("gateway-conversation-id"))
	return mac.Sum(nil)
}
