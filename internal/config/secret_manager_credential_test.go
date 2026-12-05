package config

import (
	"errors"
	"fmt"
	"testing"
)

func secretEntry(name string) SecretManagerEntry {
	for _, e := range SecretManagerState().Entries {
		if e.Name == name {
			return e
		}
	}
	return SecretManagerEntry{}
}

// A cloud credential the gateway cannot obtain is not a refusal by the
// secret manager: a source reports it as ErrSecretCredential, the status
// says credential_unavailable, the last good value keeps being served, and
// the next fetch recovers it. (The clients that wrap the error are tested in
// ee/secretmanager.)
func TestSecretManagerCloudCredentialFailureIsTransient(t *testing.T) {
	src := fakeSecretSources(t)
	t.Setenv("CLOUD_KEY", "")
	t.Setenv("FIRST_KEY", "")
	for _, cfg := range []SecretManagerConfig{
		{Kind: "aws_secrets_manager", Region: "us-east-1"},
		{Kind: "gcp_secret_manager", Project: "m7gtw-test"},
		{Kind: "azure_key_vault", Address: "https://m7gtw-kv.vault.azure.net"},
	} {
		src.fail(nil)
		src.set("CLOUD_KEY", "value")
		src.set("FIRST_KEY", "value")
		useSecretManager(t, cfg)
		if Secret("CLOUD_KEY") != "value" {
			t.Fatal(cfg.Kind, "first read")
		}
		// The cause it wraps may look like a network error; the class is
		// still the credential's.
		src.fail(fmt.Errorf("%w: %w", ErrSecretCredential, errors.New("metadata endpoint: connection refused")))
		RefreshSecretManager()
		if e := secretEntry("CLOUD_KEY"); e.Error != "credential_unavailable" || !e.Resolved {
			t.Fatalf("%s: %+v", cfg.Kind, e)
		}
		if Secret("CLOUD_KEY") != "value" {
			t.Fatal(cfg.Kind, "last good value lost")
		}
		// A name never fetched fails closed and says why.
		if Secret("FIRST_KEY") != "" || secretEntry("FIRST_KEY").Error != "credential_unavailable" {
			t.Fatalf("%s: first fetch %+v", cfg.Kind, secretEntry("FIRST_KEY"))
		}
		src.fail(nil)
		RefreshSecretManager()
		if e := secretEntry("FIRST_KEY"); !e.Resolved || e.Error != "" || Secret("FIRST_KEY") != "value" {
			t.Fatalf("%s: recovery %+v", cfg.Kind, e)
		}
		if st := SecretManagerState(); st.Kind != cfg.Kind || st.Region != cfg.Region || st.Project != cfg.Project {
			t.Fatalf("%s: selectors %+v", cfg.Kind, st)
		}
	}
}
