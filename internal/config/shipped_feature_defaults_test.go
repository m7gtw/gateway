package config

import (
	"bytes"
	"os"
	"testing"
)

func TestShippedFeatureDefaults(t *testing.T) {
	base, err := os.ReadFile("../../config/gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	mirror, err := os.ReadFile("../../deploy/helm/gateway/files/gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(base, mirror) {
		t.Fatal("shipped and Helm YAML differ")
	}

	shipped, err := decodeConfig(base, true)
	if err != nil {
		t.Fatal(err)
	}
	omitted, err := decodeConfig([]byte("version: 1\n"), true)
	if err != nil {
		t.Fatal(err)
	}
	for _, flag := range FeatureCatalog {
		id := flag.ID
		if !editionDefault(id) || !omitted.FeatureOn(id) || omitted.DeclaredFeatures[id] {
			t.Errorf("%s must default on when omitted", id)
		}
		if !shipped.DeclaredFeatures[id] || !shipped.FeatureOn(id) {
			t.Errorf("%s must ship explicitly on", id)
		}
	}
	if len(shipped.DeclaredFeatures) != len(FeatureCatalog) {
		t.Fatalf("shipped profile declares %d flags, want %d", len(shipped.DeclaredFeatures), len(FeatureCatalog))
	}
}

func TestShippedOptionalFeaturesWaitForConfiguration(t *testing.T) {
	shippedEnvironment(t)
	for _, name := range []string{"GATEWAY_UI_VIEWER_SHA256", "GATEWAY_SCIM_SHA256", "GATEWAY_CONTENT_ENCRYPTION_KEY"} {
		t.Setenv(name, "")
	}
	c, err := loadShipped(t)
	if err != nil {
		t.Fatal(err)
	}
	c.CaptureOTLPExports(func(string) string { return "" })
	requirements := c.FeatureRequirements()
	for _, id := range []string{
		"admin_viewer", "scim", "scim_groups", "saml_login", "oidc_login",
		"federated_jit", "jwt_inference", "secret_manager", "external_authorization",
		"content_capture", "content_key_rotation", "distributed_exact_cache",
		"distributed_semantic_cache", "analytics_store_usage", "analytics_store_request_logs",
		"analytics_store_spans", "skill_signing", "skill_marketplace", "otlp_logs", "otlp_traces", "otlp_metrics",
	} {
		if c.FeatureOn(id) || !c.FeatureRequested(id) || requirements[id].Detail == "" || requirements[id].Doc == "" {
			t.Errorf("%s must be requested, inactive and explain its prerequisite", id)
		}
	}
	if !c.Features["ui"] || !c.Features["mcp_execution"] ||
		c.MCPExecution.UpstreamProtocol(c.Features["mcp_protocol_2026_07_28"], nil) != MCPProtocolLegacy ||
		len(c.MCP) != 0 || len(c.MCPExecution.Servers) != 0 {
		t.Fatal("console or empty MCP bootstrap changed")
	}
}
