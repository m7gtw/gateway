package config

import "testing"

func TestSecretManagerCloudValidation(t *testing.T) {
	ok := []SecretManagerConfig{
		{Kind: "aws_secrets_manager", Region: "us-east-1"},
		{Kind: "aws_secrets_manager", Region: "eu-central-2", Credential: "web_identity", PathPrefix: "prod/m7gtw"},
		{Kind: "gcp_secret_manager", Project: "example-gke-project"},
		{Kind: "azure_key_vault", Address: "https://m7gtw-kv.vault.azure.net", Credential: "workload_identity"},
	}
	for i, c := range ok {
		if err := c.validate(); err != nil {
			t.Fatalf("ok %d: %v", i, err)
		}
	}
	bad := []SecretManagerConfig{
		{Kind: "aws_secrets_manager"},
		{Kind: "aws_secrets_manager", Region: "us-east-1/../x"},
		{Kind: "aws_secrets_manager", Region: "us-east-1", Address: "http://evil.example"},
		{Kind: "gcp_secret_manager"},
		{Kind: "gcp_secret_manager", Project: "my-project-01", PathPrefix: "a/b"},
		{Kind: "azure_key_vault"},
		{Kind: "azure_key_vault", Address: "https://kv.vault.azure.net", PathPrefix: "a/b"},
		{Kind: "azure_key_vault", Address: "https://kv.vault.azure.net", Credential: "root"},
		{Kind: "aws_secrets_manager", Region: "us-east-1", Field: "a.b"},
	}
	for i, c := range bad {
		if c.validate() == nil {
			t.Fatalf("bad %d accepted", i)
		}
	}
}
