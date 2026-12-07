package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// A provider credential missing from the environment is read from
// the secret manager by name; the console sees names and state, never values.
func TestProviderCredentialFromSecretManager(t *testing.T) {
	var seen atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer upstream.Close()
	var reads atomic.Int32
	vault := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Vault-Token") != "vault-dev-token" || r.URL.Path != "/v1/secret/data/m7gtw/TEST_PROVIDER_KEY" {
			w.WriteHeader(404)
			return
		}
		reads.Add(1)
		_, _ = w.Write([]byte(`{"data":{"data":{"key":"vault-held-secret"}}}`))
	}))
	defer vault.Close()
	s, admin := adminFixture(t)
	csrf := strings.Split(admin, ".")[1]
	c := s.config.Load()
	c.Providers[0].BaseURL = upstream.URL
	t.Setenv("TEST_PROVIDER_KEY", "")
	t.Setenv("TEST_VAULT_TOKEN", "vault-dev-token")
	// Validate runs below; the analytics flags of adminFixture need storage.
	c.Features["usage_analytics"], c.Features["request_logs"] = false, false
	c.Features["secret_manager"] = true
	c.SecretManager = config.SecretManagerConfig{Kind: "hashicorp_vault", Address: vault.URL, AllowInsecureHTTP: true, Auth: "token", TokenEnv: "TEST_VAULT_TOKEN", PathPrefix: "m7gtw"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		c.Features["secret_manager"] = false
		t.Setenv("TEST_PROVIDER_KEY", "upstream-secret")
		_ = c.Validate()
	}()
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if got.Code != 200 || seen.Load() != "Bearer vault-held-secret" || strings.Contains(got.Body.String(), "vault-held-secret") {
		t.Fatal(got.Code, got.Body.String(), seen.Load())
	}
	st := adminGet(s, "/api/v1/admin/secret-manager", admin)
	body := st.Body.String()
	if st.Code != 200 || !strings.Contains(body, `"name":"TEST_PROVIDER_KEY","resolved":true`) || !strings.Contains(body, `"kind":"hashicorp_vault"`) || strings.Contains(body, "vault-held-secret") || strings.Contains(body, "vault-dev-token") {
		t.Fatal(st.Code, body)
	}
	before := reads.Load()
	if r := adminProviderRequest(s, "POST", "/api/v1/admin/secret-manager/refresh", admin, csrf, ""); r.Code != 200 || reads.Load() != before+1 {
		t.Fatal("refresh", r.Code, reads.Load())
	}
	if r := adminProviderRequest(s, "POST", "/api/v1/admin/secret-manager/refresh", admin, "", ""); r.Code != 403 {
		t.Fatal("refresh without CSRF", r.Code)
	}
	if adminGet(s, "/api/v1/admin/secret-manager", "").Code != 401 {
		t.Fatal("anonymous status")
	}
	// Without the manager the key is gone: the configuration still loads,
	// and the provider is reported as missing its credential (requests to it
	// are refused), never served with a stale secret.
	c.Features["secret_manager"] = false
	if err := c.Validate(); err != nil || config.Secret("TEST_PROVIDER_KEY") != "" || len(c.ProvidersMissingCredential()) != 1 {
		t.Fatal("manager still active with the flag off", err, c.ProvidersMissingCredential())
	}
	if adminGet(s, "/api/v1/admin/secret-manager", admin).Code != 404 {
		t.Fatal("flag off")
	}
}
