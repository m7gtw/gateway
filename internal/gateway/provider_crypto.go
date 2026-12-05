package gateway

import "github.com/m7gtw/gateway/internal/config"

func encryptProviderSecret(c *config.Config, id, secret string) ([]byte, error) {
	ring, e := c.ProviderSecretRing()
	if e != nil {
		return nil, e
	}
	return ring.Seal(id, []byte(secret))
}
func decryptProviderSecret(c *config.Config, id string, encrypted []byte) (string, error) {
	ring, e := c.ProviderSecretRing()
	if e != nil {
		return "", e
	}
	plain, e := ring.Open(id, encrypted)
	if e != nil {
		return "", e
	}
	defer clear(plain)
	return string(plain), nil
}

func encryptProviderPoolSecret(c *config.Config, providerID, credentialID, secret string) ([]byte, error) {
	return encryptProviderSecret(c, "provider-credential:v1:"+providerID+":"+credentialID, secret)
}
func decryptProviderPoolSecret(c *config.Config, providerID, credentialID string, encrypted []byte) (string, error) {
	return decryptProviderSecret(c, "provider-credential:v1:"+providerID+":"+credentialID, encrypted)
}
