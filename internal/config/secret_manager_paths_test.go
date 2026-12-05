package config

import (
	"strings"
	"testing"
)

// secret_manager.paths names are allowed even when names lists others, and
// names restricts the per-name layout only. Where each name is read
// (the path, the field) is the client's, tested in ee/secretmanager.
func TestSecretManagerPathsWidenTheAllowList(t *testing.T) {
	src := fakeSecretSources(t)
	for name, value := range map[string]string{"OPENAI_API_KEY": "sk-openai", "GEMINI_API_KEY": "g-key", "ANTHROPIC_API_KEY": "sk-ant", "DB_PASSWORD": "db-pass", "OTHER": "must-not-be-read"} {
		src.set(name, value)
		t.Setenv(name, "")
	}
	t.Setenv("MISSING_FIELD", "")
	useSecretManager(t, SecretManagerConfig{Kind: "hashicorp_vault", Address: "https://vault.example:8200", Auth: "token", TokenEnv: "VAULT_TOKEN_PATHS", PathPrefix: "m7gtw", RefreshSeconds: 10,
		Names: []string{"ANTHROPIC_API_KEY"},
		Paths: map[string]string{"OPENAI_API_KEY": "app#openai_token", "GEMINI_API_KEY": "app#gemini_token", "DB_PASSWORD": "shared/db", "MISSING_FIELD": "app#nope"}})
	want := map[string]string{"OPENAI_API_KEY": "sk-openai", "GEMINI_API_KEY": "g-key", "ANTHROPIC_API_KEY": "sk-ant", "DB_PASSWORD": "db-pass", "MISSING_FIELD": ""}
	for name, value := range want {
		if got := Secret(name); got != value {
			t.Fatalf("%s = %q, want %q", name, got, value)
		}
	}
	for _, e := range SecretManagerState().Entries {
		if e.Name == "MISSING_FIELD" && (e.Error != "not_found" || e.Location != "app#nope") {
			t.Fatalf("missing field class %+v", e)
		}
	}
	// names restricts the per-name layout, not the names paths declares.
	before := src.fetches.Load()
	if Secret("OTHER") != "" || src.fetches.Load() != before {
		t.Fatal("a name outside names and paths resolved")
	}
}

func TestSecretManagerPathsValidation(t *testing.T) {
	vault := SecretManagerConfig{Kind: "hashicorp_vault", Address: "https://vault.example:8200", Auth: "token", TokenEnv: "T"}
	for location, ok := range map[string]bool{"app#openai_token": true, "team/app": true, "app#": false, "../app#x": false, "app#a b": false, "a//b#x": false} {
		c := vault
		c.Paths = map[string]string{"OPENAI_API_KEY": location}
		if err := c.validate(); (err == nil) != ok {
			t.Fatalf("vault %q: %v", location, err)
		}
	}
	c := vault
	c.Paths = map[string]string{"bad-name": "app#x"}
	if err := c.validate(); err == nil || !strings.Contains(err.Error(), "bad-name") {
		t.Fatalf("bad name: %v", err)
	}
	conjur := SecretManagerConfig{Kind: "cyberark_conjur", Address: "https://conjur.example", Account: "a", Login: "l", APIKeyEnv: "K", Paths: map[string]string{"X": "prod/x#field"}}
	if err := conjur.validate(); err == nil || !strings.Contains(err.Error(), "Conjur") {
		t.Fatalf("conjur field: %v", err)
	}
	azure := SecretManagerConfig{Kind: "azure_key_vault", Address: "https://v.vault.azure.net", Paths: map[string]string{"X": "gateway-keys#x"}}
	if err := azure.validate(); err != nil {
		t.Fatalf("azure: %v", err)
	}
	azure.Paths = map[string]string{"X": "gateway_keys#x"}
	if err := azure.validate(); err == nil || !strings.Contains(err.Error(), "azure_key_vault") {
		t.Fatalf("azure name with underscore: %v", err)
	}
}

// The status names the configured names and where each path name is read,
// and the startup diagnosis says which location failed.
func TestSecretManagerPathsStatusAndDiagnosis(t *testing.T) {
	fakeSecretSources(t) // holds nothing: every name is not_found
	t.Setenv("A_KEY", "")
	t.Setenv("B_KEY", "")
	t.Setenv("VAULT_TOKEN_PATHS", "root")
	useSecretManager(t, SecretManagerConfig{Kind: "hashicorp_vault", Address: "https://vault.example:8200", Auth: "token", TokenEnv: "VAULT_TOKEN_PATHS", RefreshSeconds: 10,
		Names: []string{"C_KEY"}, Paths: map[string]string{"B_KEY": "app#b_token", "A_KEY": "shared/db"}})
	Secret("A_KEY")
	Secret("B_KEY")
	st := SecretManagerState()
	// names echoes the YAML list; paths names the others it widens it with.
	if strings.Join(st.Names, ",") != "C_KEY" || st.Paths["A_KEY"] != "shared/db" || st.Paths["B_KEY"] != "app#b_token" {
		t.Fatalf("names %v paths %v", st.Names, st.Paths)
	}
	if st.Auth != "token" || st.Mount != "" || st.Region != "" {
		t.Fatalf("selectors %+v", st)
	}
	where := map[string]string{}
	for _, e := range st.Entries {
		where[e.Name] = e.Location
	}
	if where["A_KEY"] != "shared/db#key" || where["B_KEY"] != "app#b_token" {
		t.Fatalf("locations %v", where)
	}
	if d := SecretManagerDiagnosis(); !strings.Contains(d, "A_KEY at shared/db#key (not_found)") || !strings.Contains(d, "B_KEY at app#b_token (not_found)") {
		t.Fatalf("diagnosis %q", d)
	}
	aws := SecretManagerConfig{Kind: "aws_secrets_manager", Region: "us-east-1"}
	for location, ok := range map[string]bool{"arn:aws:secretsmanager:us-east-1:123456789012:secret:prod/db-AbCdEf#password": true, "prod/db@main+v=2": true, "prod/../x": false, "a b": false, "app#api-key": false} {
		c := aws
		c.Paths = map[string]string{"X": location}
		if err := c.validate(); (err == nil) != ok {
			t.Fatalf("aws %q: %v", location, err)
		}
	}
}
