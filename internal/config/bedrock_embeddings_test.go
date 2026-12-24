package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A Bedrock alias may serve embeddings only through a model family the
// gateway can translate; anything else must fail at load, not on a call.
func TestBedrockEmbeddingAliasValidation(t *testing.T) {
	fixtureValidationDatabase(t)
	load := func(model string) error {
		yaml := `version: 1
listen: ":8080"
features: {embeddings: true}
providers:
  - id: br
    preset: bedrock
    base_url: https://bedrock-runtime.us-east-1.amazonaws.com
    auth: {type: aws_sigv4, region: us-east-1, credential: process}
models:
  - id: emb
    capabilities: [embeddings]
    targets: [{provider: br, model: "` + model + `"}]
keys:
  - {id: k, principal: app, team: platform, kind: service_account, sha256: "` + strings.Repeat("a", 64) + `", allowed_models: [emb], scopes: ["route:*"]}
`
		path := filepath.Join(t.TempDir(), "gateway.yaml")
		if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(path)
		return err
	}
	if err := load("amazon.titan-embed-text-v2:0"); err != nil {
		t.Fatalf("titan rejected: %v", err)
	}
	if err := load("cohere.embed-multilingual-v3"); err != nil {
		t.Fatalf("cohere rejected: %v", err)
	}
	if err := load("amazon.titan-embed-image-v1"); err == nil || !strings.Contains(err.Error(), "incompatible protocol capabilities") {
		t.Fatalf("untranslatable model accepted: %v", err)
	}
}
