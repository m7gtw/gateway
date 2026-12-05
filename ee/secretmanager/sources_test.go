package secretmanager

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// useSecretManager installs the manager of internal/config with the real
// source of cfg.Kind, as Validate does at boot. The manager's own cache and
// refresh rules are tested in internal/config, against a fake source.
func useSecretManager(t *testing.T, cfg config.SecretManagerConfig) {
	t.Helper()
	off := func() { _ = config.ConfigureSecretManager(false, config.SecretManagerConfig{}) }
	off()
	if err := config.ConfigureSecretManager(true, cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(off)
}

func TestSecretManagerVaultAppRoleKV2(t *testing.T) {
	var logins, reads, gets atomic.Int32
	var value atomic.Value
	value.Store("sk-from-vault-1")
	vault := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			gets.Add(1)
		}
		if r.Header.Get("X-Vault-Namespace") != "team-a" {
			t.Error("namespace header missing")
		}
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/auth/approle/login":
			var body map[string]string
			json.NewDecoder(r.Body).Decode(&body)
			if body["role_id"] != "role-1" || body["secret_id"] != "secret-1" {
				w.WriteHeader(400)
				return
			}
			n := logins.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"auth": map[string]any{"client_token": "tok-" + string(rune('0'+n)), "lease_duration": 3600}})
		case r.Method == "GET" && r.URL.Path == "/v1/kv/data/m7gtw/OPENAI_API_KEY":
			reads.Add(1)
			if r.Header.Get("X-Vault-Token") == "tok-1" && reads.Load() == 3 {
				w.WriteHeader(403) // the first token was revoked
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": map[string]any{"key": value.Load()}}})
		default:
			w.WriteHeader(404)
		}
	}))
	defer vault.Close()
	t.Setenv("VAULT_ROLE", "role-1")
	t.Setenv("VAULT_SECRET", "secret-1")
	t.Setenv("OPENAI_API_KEY", "")
	useSecretManager(t, config.SecretManagerConfig{Kind: "hashicorp_vault", Address: vault.URL, AllowInsecureHTTP: true, Auth: "approle", RoleIDEnv: "VAULT_ROLE", SecretIDEnv: "VAULT_SECRET", Mount: "kv", PathPrefix: "m7gtw", Namespace: "team-a", RefreshSeconds: 10})
	if got := config.Secret("OPENAI_API_KEY"); got != "sk-from-vault-1" {
		t.Fatalf("first read %q", got)
	}
	if config.Secret("OPENAI_API_KEY") != "sk-from-vault-1" || reads.Load() != 1 {
		t.Fatal("cached value refetched", reads.Load())
	}
	// The environment still wins over the manager.
	t.Setenv("OPENAI_API_KEY", "sk-env")
	if config.Secret("OPENAI_API_KEY") != "sk-env" {
		t.Fatal("env must win")
	}
	t.Setenv("OPENAI_API_KEY", "")
	// A rotated value arrives with the next refresh (the stale-while-refresh
	// rule itself is the manager's, tested in internal/config).
	value.Store("sk-from-vault-2")
	if st := config.RefreshSecretManager(); logins.Load() != 1 || config.Secret("OPENAI_API_KEY") != "sk-from-vault-2" || !st.Entries[0].Resolved {
		t.Fatalf("rotation logins=%d %+v", logins.Load(), st)
	}
	// The read after that hits the revoked token: one login again, no failure.
	st := config.RefreshSecretManager()
	if logins.Load() != 2 || len(st.Entries) != 1 || !st.Entries[0].Resolved || config.Secret("OPENAI_API_KEY") != "sk-from-vault-2" {
		t.Fatalf("relogin logins=%d %+v", logins.Load(), st)
	}
	// A name outside the store resolves to "" and is reported, never retried
	// on the request path.
	if config.Secret("MISSING_KEY") != "" {
		t.Fatal("missing name resolved")
	}
	before := gets.Load()
	for range 5 {
		config.Secret("MISSING_KEY")
	}
	st = config.SecretManagerState()
	if gets.Load() != before || st.Entries[0].Name != "MISSING_KEY" || st.Entries[0].Error != "not_found" || st.Entries[0].Resolved {
		t.Fatalf("missing name %+v reads %d->%d", st.Entries, before, reads.Load())
	}
	if strings.Contains(mustJSON(st), "sk-from-vault") {
		t.Fatal("status leaked a value")
	}
}

func TestSecretManagerVaultOutageKeepsLastValue(t *testing.T) {
	var down atomic.Bool
	vault := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			w.WriteHeader(503)
			return
		}
		if r.Header.Get("X-Vault-Token") != "static-token" {
			w.WriteHeader(403)
			return
		}
		io.WriteString(w, `{"data":{"data":{"api":"sk-static"}}}`)
	}))
	defer vault.Close()
	t.Setenv("VAULT_TOKEN_TEST", "static-token")
	t.Setenv("ANTHROPIC_KEY_T", "")
	useSecretManager(t, config.SecretManagerConfig{Kind: "hashicorp_vault", Address: vault.URL, AllowInsecureHTTP: true, Auth: "token", TokenEnv: "VAULT_TOKEN_TEST", Field: "api", RefreshSeconds: 10})
	if config.Secret("ANTHROPIC_KEY_T") != "sk-static" {
		t.Fatal("token auth read")
	}
	down.Store(true)
	st := config.RefreshSecretManager()
	if config.Secret("ANTHROPIC_KEY_T") != "sk-static" || st.Entries[0].Error != "unavailable" || !st.Entries[0].Resolved {
		t.Fatalf("outage dropped the value %+v", st.Entries)
	}
	// A wrong token is reported as denied, without the token.
	down.Store(false)
	t.Setenv("VAULT_TOKEN_TEST", "wrong-token")
	st = config.RefreshSecretManager()
	if st.Entries[0].Error != "denied" || strings.Contains(mustJSON(st), "wrong-token") {
		t.Fatalf("denied %+v", st.Entries)
	}
}

func TestSecretManagerConjur(t *testing.T) {
	var logins atomic.Int32
	var accepted atomic.Value
	accepted.Store("dG9rZW4tMQ==")
	conjur := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.EscapedPath() == "/authn/myorg/host%2Fm7gtw/authenticate":
			body, _ := io.ReadAll(r.Body)
			if string(body) != "conjur-api-key" || r.Header.Get("Accept-Encoding") != "base64" {
				w.WriteHeader(401)
				return
			}
			if logins.Add(1) == 1 {
				io.WriteString(w, "dG9rZW4tMQ==")
			} else {
				io.WriteString(w, "dG9rZW4tMg==")
			}
		case r.Method == "GET" && r.URL.EscapedPath() == "/secrets/myorg/variable/m7gtw%2Fprod%2FGEMINI_API_KEY":
			if r.Header.Get("Authorization") != `Token token="`+accepted.Load().(string)+`"` {
				w.WriteHeader(401)
				return
			}
			io.WriteString(w, "gemini-from-conjur")
		default:
			w.WriteHeader(404)
		}
	}))
	defer conjur.Close()
	t.Setenv("CONJUR_KEY_T", "conjur-api-key")
	t.Setenv("GEMINI_API_KEY", "")
	cfg := config.SecretManagerConfig{Kind: "cyberark_conjur", Address: conjur.URL, AllowInsecureHTTP: true, Account: "myorg", Login: "host/m7gtw", APIKeyEnv: "CONJUR_KEY_T", PathPrefix: "m7gtw/prod", Names: []string{"GEMINI_API_KEY", "OTHER"}}
	useSecretManager(t, cfg)
	if got := config.Secret("GEMINI_API_KEY"); got != "gemini-from-conjur" {
		t.Fatalf("conjur read %q", got)
	}
	if config.Secret("NOT_ALLOWED") != "" {
		t.Fatal("name outside the allowlist reached the manager")
	}
	if st := config.SecretManagerState(); len(st.Entries) != 1 || logins.Load() != 1 {
		t.Fatalf("allowlist %+v", st.Entries)
	}
	// An expired access token answers 401: one new login, no failure.
	accepted.Store("dG9rZW4tMg==")
	if st := config.RefreshSecretManager(); logins.Load() != 2 || st.Entries[0].Error != "" || !st.Entries[0].Resolved {
		t.Fatalf("relogin logins=%d %+v", logins.Load(), st.Entries)
	}
	// Validate runs on every reload; an unchanged block keeps the cache.
	if err := config.ConfigureSecretManager(true, cfg); err != nil || len(config.SecretManagerState().Entries) != 1 {
		t.Fatal("unchanged configuration dropped the cache")
	}
	cfg.RefreshSeconds = 60
	if err := config.ConfigureSecretManager(true, cfg); err != nil || len(config.SecretManagerState().Entries) != 0 {
		t.Fatal("changed configuration kept the old manager")
	}
}

func mustJSON(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

// Every kind the configuration accepts has a client in this package.
func TestSecretSourcesRegisterEveryKind(t *testing.T) {
	standIn(t)
	for _, cfg := range []config.SecretManagerConfig{
		{Kind: "hashicorp_vault", Address: "https://vault.example:8200", Auth: "token", TokenEnv: "T"},
		{Kind: "cyberark_conjur", Address: "https://conjur.example", Account: "a", Login: "l", APIKeyEnv: "K"},
		{Kind: "aws_secrets_manager", Region: "us-east-1"},
		{Kind: "gcp_secret_manager", Project: "my-project-01"},
		{Kind: "azure_key_vault", Address: "https://v.vault.azure.net"},
	} {
		useSecretManager(t, cfg)
		if st := config.SecretManagerState(); !st.Enabled || st.Kind != cfg.Kind {
			t.Fatalf("%s: %+v", cfg.Kind, st)
		}
	}
}
