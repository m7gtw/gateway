package secretmanager

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/cloudauth"
	"github.com/m7gtw/gateway/internal/config"
)

// flakyCloudCredential fails while failing is set, as a metadata endpoint
// does during a node restart.
type flakyCloudCredential struct{ failing atomic.Bool }

func (f *flakyCloudCredential) Credentials(context.Context) (cloudauth.AWSCredentials, error) {
	if f.failing.Load() {
		return cloudauth.AWSCredentials{}, errors.New("metadata endpoint: connection refused")
	}
	return cloudauth.AWSCredentials{AccessKeyID: "AKIDTEST", SecretAccessKey: "test-secret-key"}, nil
}

func (f *flakyCloudCredential) Token(context.Context) (string, error) {
	if f.failing.Load() {
		return "", errors.New("metadata endpoint: connection refused")
	}
	return "token", nil
}

func secretEntry(name string) config.SecretManagerEntry {
	for _, e := range config.SecretManagerState().Entries {
		if e.Name == name {
			return e
		}
	}
	return config.SecretManagerEntry{}
}

// A cloud credential the gateway cannot obtain is not a refusal by the
// secret manager: it is reported as credential_unavailable, the last good
// value keeps being served, and the next fetch recovers it.
func TestSecretManagerCloudCredentialFailureIsTransient(t *testing.T) {
	cred := &flakyCloudCredential{}
	aws, google, azure := newAWSCredentials, newGoogleTokens, newAzureTokens
	newAWSCredentials = func(string, string, string) cloudauth.AWSSource { return cred }
	newGoogleTokens = func() cloudauth.TokenSource { return cred }
	newAzureTokens = func(string) cloudauth.TokenSource { return cred }
	t.Cleanup(func() { newAWSCredentials, newGoogleTokens, newAzureTokens = aws, google, azure })
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Header.Get("X-Amz-Target") != "":
			io.WriteString(w, `{"SecretString":"value"}`)
		case r.URL.Query().Get("api-version") != "":
			io.WriteString(w, `{"value":"value","attributes":{"enabled":true}}`)
		default:
			io.WriteString(w, `{"payload":{"data":"`+base64.StdEncoding.EncodeToString([]byte("value"))+`"}}`)
		}
	}))
	defer store.Close()
	t.Setenv("CLOUD_KEY", "")
	t.Setenv("FIRST_KEY", "")
	for _, cfg := range []config.SecretManagerConfig{
		{Kind: "aws_secrets_manager", Region: "us-east-1", Address: store.URL, AllowInsecureHTTP: true},
		{Kind: "gcp_secret_manager", Project: "m7gtw-test", Address: store.URL, AllowInsecureHTTP: true},
		{Kind: "azure_key_vault", Address: store.URL, AllowInsecureHTTP: true},
	} {
		cred.failing.Store(false)
		useSecretManager(t, cfg)
		if config.Secret("CLOUD_KEY") != "value" {
			t.Fatal(cfg.Kind, "first read")
		}
		cred.failing.Store(true)
		config.RefreshSecretManager()
		if e := secretEntry("CLOUD_KEY"); e.Error != "credential_unavailable" || !e.Resolved {
			t.Fatalf("%s: %+v", cfg.Kind, e)
		}
		if config.Secret("CLOUD_KEY") != "value" {
			t.Fatal(cfg.Kind, "last good value lost")
		}
		// A name never fetched fails closed and says why.
		if config.Secret("FIRST_KEY") != "" || secretEntry("FIRST_KEY").Error != "credential_unavailable" {
			t.Fatalf("%s: first fetch %+v", cfg.Kind, secretEntry("FIRST_KEY"))
		}
		cred.failing.Store(false)
		config.RefreshSecretManager()
		if e := secretEntry("FIRST_KEY"); !e.Resolved || e.Error != "" || config.Secret("FIRST_KEY") != "value" {
			t.Fatalf("%s: recovery %+v", cfg.Kind, e)
		}
	}
}
