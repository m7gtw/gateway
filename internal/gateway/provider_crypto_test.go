package gateway

import (
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestProviderCredentialEncryptionBindsIdentity(t *testing.T) {
	t.Setenv("TEST_PROVIDER_ENCRYPTION_KEY", strings.Repeat("ab", 32))
	c := &config.Config{Storage: config.Storage{ProviderEncryptionKeyEnv: "TEST_PROVIDER_ENCRYPTION_KEY"}}
	secret := "provider-secret-example"
	ciphertext, err := encryptProviderSecret(c, "deepinfra", secret)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ciphertext), secret) {
		t.Fatal("plaintext persisted")
	}
	plain, err := decryptProviderSecret(c, "deepinfra", ciphertext)
	if err != nil || plain != secret {
		t.Fatalf("decrypt = %q %v", plain, err)
	}
	if _, err := decryptProviderSecret(c, "openrouter", ciphertext); err == nil {
		t.Fatal("credential reusable under another provider ID")
	}
	ciphertext[len(ciphertext)-1] ^= 1
	if _, err := decryptProviderSecret(c, "deepinfra", ciphertext); err == nil {
		t.Fatal("tampered credential accepted")
	}
}
