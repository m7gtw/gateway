package secretmanager

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// secret_manager.paths reads several names from one secret, each from its
// own field, without path_prefix; other names keep the per-name layout.
func TestSecretManagerPathsReadFieldsOfOneSecret(t *testing.T) {
	vault := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/secret/data/app":
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": map[string]any{"openai_token": "sk-openai", "gemini_token": "g-key", "key": "unused"}}})
		case "/v1/secret/data/m7gtw/ANTHROPIC_API_KEY":
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": map[string]any{"key": "sk-ant"}}})
		case "/v1/secret/data/shared/db":
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": map[string]any{"key": "db-pass"}}})
		default:
			w.WriteHeader(404)
		}
	}))
	defer vault.Close()
	for _, n := range []string{"OPENAI_API_KEY", "GEMINI_API_KEY", "ANTHROPIC_API_KEY", "DB_PASSWORD", "MISSING_FIELD"} {
		t.Setenv(n, "")
	}
	t.Setenv("VAULT_TOKEN_PATHS", "root")
	useSecretManager(t, config.SecretManagerConfig{Kind: "hashicorp_vault", Address: vault.URL, AllowInsecureHTTP: true, Auth: "token", TokenEnv: "VAULT_TOKEN_PATHS", PathPrefix: "m7gtw", RefreshSeconds: 10,
		Names: []string{"ANTHROPIC_API_KEY"},
		Paths: map[string]string{"OPENAI_API_KEY": "app#openai_token", "GEMINI_API_KEY": "app#gemini_token", "DB_PASSWORD": "shared/db", "MISSING_FIELD": "app#nope"}})
	want := map[string]string{"OPENAI_API_KEY": "sk-openai", "GEMINI_API_KEY": "g-key", "ANTHROPIC_API_KEY": "sk-ant", "DB_PASSWORD": "db-pass", "MISSING_FIELD": ""}
	for name, value := range want {
		if got := config.Secret(name); got != value {
			t.Fatalf("%s = %q, want %q", name, got, value)
		}
	}
	for _, e := range config.SecretManagerState().Entries {
		if e.Name == "MISSING_FIELD" && e.Error != "not_found" {
			t.Fatalf("missing field class %+v", e)
		}
	}
	// names restricts the per-name layout, not the names paths declares.
	if config.Secret("OTHER") != "" {
		t.Fatal("a name outside names and paths resolved")
	}
}

func TestSecretManagerPathsAWSJSONField(t *testing.T) {
	standIn(t)
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct{ SecretId string }
		json.NewDecoder(r.Body).Decode(&q)
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		if q.SecretId != "prod/gateway" {
			w.WriteHeader(400)
			w.Write([]byte(`{"__type":"ResourceNotFoundException"}`))
			return
		}
		w.Write([]byte(`{"SecretString":"{\"openai\":\"sk-a\",\"gemini\":\"g-a\"}"}`))
	}))
	defer store.Close()
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("GEMINI_API_KEY", "")
	useSecretManager(t, config.SecretManagerConfig{Kind: "aws_secrets_manager", Region: "us-east-1", Address: store.URL, AllowInsecureHTTP: true, PathPrefix: "m7gtw", Field: "key",
		Paths: map[string]string{"OPENAI_API_KEY": "prod/gateway#openai", "GEMINI_API_KEY": "prod/gateway#gemini"}})
	if config.Secret("OPENAI_API_KEY") != "sk-a" || config.Secret("GEMINI_API_KEY") != "g-a" {
		t.Fatal("aws paths")
	}
}
