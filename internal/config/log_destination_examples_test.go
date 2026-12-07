package config

import (
	"encoding/json"
	"os"
	"testing"

	"go.yaml.in/yaml/v3"
)

// The console's empty log destinations panel offers one copy-paste YAML
// block per destination type (web/src/logDestinationExamples.json). Each
// must load once pasted into a real configuration: a block that fails the
// boot check would send the operator from the console to a startup error.
func TestConsoleLogDestinationExamplesAreValid(t *testing.T) {
	raw, err := os.ReadFile("../../web/src/logDestinationExamples.json")
	if err != nil {
		t.Fatal(err)
	}
	var examples []struct {
		Type string   `json:"type"`
		YAML string   `json:"yaml"`
		Env  []string `json:"env"`
	}
	if err := json.Unmarshal(raw, &examples); err != nil {
		t.Fatal(err)
	}
	// Pasted as the console says: at the end of the shipped configuration.
	// A block that repeats a top-level key the file has (features:) makes
	// the YAML invalid, a duplicate key, and the gateway does not start.
	shipped, err := os.ReadFile("../../config/gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, e := range examples {
		var c Config
		if err := yaml.Unmarshal(append(append(append([]byte{}, shipped...), '\n'), e.YAML...), &c); err != nil {
			t.Fatalf("%s pasted into config/gateway.yaml: %v", e.Type, err)
		}
		if len(c.LogDestinations) != 1 || c.LogDestinations[0].Type != e.Type {
			t.Fatalf("%s: %+v", e.Type, c.LogDestinations)
		}
		if err := c.ValidateLogDestinations(); err != nil {
			t.Fatalf("%s: %v", e.Type, err)
		}
		d := c.LogDestinations[0]
		for _, env := range e.Env {
			if env != d.PublicKeyEnv && env != d.SecretKeyEnv && env != d.APIKeyEnv && env != d.AuthHeaderEnv {
				t.Fatalf("%s: %s is not a variable the block names", e.Type, env)
			}
		}
		seen[e.Type] = true
	}
	for _, kind := range []string{"s3", "gcs", "azure_blob", "langfuse", "datadog", "http"} {
		if !seen[kind] {
			t.Errorf("no example for %s", kind)
		}
	}
}
