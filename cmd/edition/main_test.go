package main

import (
	"bytes"
	"github.com/m7gtw/gateway/internal/config"
	"go.yaml.in/yaml/v3"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestGenerateMatchingDefaultProfiles(t *testing.T) {
	root := "../.."
	out := filepath.Join(t.TempDir(), "edition")
	if err := generate(root, out); err != nil {
		t.Fatal(err)
	}
	base, _ := os.ReadFile(filepath.Join(root, "config/gateway.yaml"))
	want, err := config.BundledProfileYAML(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"config/gateway.yaml", "deploy/helm/gateway/files/gateway.yaml"} {
		got, err := os.ReadFile(filepath.Join(out, p))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("profile differs %s: %v", p, err)
		}
	}
	manifest, _ := os.ReadFile(filepath.Join(out, "config/edition-defaults.json"))
	if _, err := config.ParseEditionManifest(manifest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, "deploy/docker/.env.local")); !os.IsNotExist(err) {
		t.Fatal("unallowlisted file copied")
	}
	if err := generate(root, out); err == nil {
		t.Fatal("existing output overwritten")
	}
}
func TestEditionModesRejectAmbiguity(t *testing.T) {
	for _, args := range [][]string{{}, {"-catalog", "-template"}, {"-check", "extra"}} {
		if err := execute(args); err == nil {
			t.Fatal("ambiguous mode accepted")
		}
	}
}

func TestGeneratedComposeUsesPrebuiltImageWithoutMissingBuildContext(t *testing.T) {
	out := filepath.Join(t.TempDir(), "edition")
	if err := generate("../..", out); err != nil {
		t.Fatal(err)
	}
	source, _ := os.ReadFile("../../deploy/docker/compose.yaml")
	generated, _ := os.ReadFile(filepath.Join(out, "deploy/docker/compose.yaml"))
	var before, after map[string]any
	if err := yaml.Unmarshal(source, &before); err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(generated, &after); err != nil {
		t.Fatal(err)
	}
	gateway := before["services"].(map[string]any)["gateway"].(map[string]any)
	if _, exists := gateway["build"]; !exists {
		t.Fatal("fixture no longer exercises developer source build")
	}
	delete(gateway, "build")
	if !reflect.DeepEqual(before, after) {
		t.Fatal("generated Compose changed fields beyond the unavailable checkout build context")
	}
	if _, exists := after["services"].(map[string]any)["gateway"].(map[string]any)["build"]; exists {
		t.Fatal("generated Compose references absent source build context")
	}
}
