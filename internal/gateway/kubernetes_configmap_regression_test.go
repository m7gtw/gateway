package gateway

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

// ConfigMap permits 1 MiB, and client-side apply copies the whole resource
// into a 256 KiB annotation; renders stay server-side applied and small. The
// OpenAPI contract ships inside the binary and is served at /openapi.yaml and
// /docs/swagger/, so no render carries it as a ConfigMap.
func reviewKubernetesConfigMaps(rendered string) error {
	decoder := yaml.NewDecoder(strings.NewReader(rendered))
	for {
		var resource struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name        string            `yaml:"name"`
				Annotations map[string]string `yaml:"annotations"`
			} `yaml:"metadata"`
			Data       map[string]string `yaml:"data"`
			BinaryData map[string]string `yaml:"binaryData"`
		}
		if err := decoder.Decode(&resource); err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		if resource.Kind != "ConfigMap" {
			continue
		}
		if _, exists := resource.Metadata.Annotations["kubectl.kubernetes.io/last-applied-configuration"]; exists {
			return fmt.Errorf("%s must not carry client-side apply state", resource.Metadata.Name)
		}
		size := 0
		for key, value := range resource.Data {
			size += len(key) + len(value)
		}
		for key, value := range resource.BinaryData {
			raw, err := base64.StdEncoding.DecodeString(value)
			if err != nil {
				return err
			}
			size += len(key) + len(raw)
		}
		if size > 1<<20 {
			return fmt.Errorf("%s exceeds 1 MiB ConfigMap limit", resource.Metadata.Name)
		}
		if _, exists := resource.Data["openapi.yaml"]; exists {
			return fmt.Errorf("%s copies the OpenAPI contract, which ships in the binary", resource.Metadata.Name)
		}
	}
}

func TestKubernetesConfigMapReviewPortableRendersAreSmallAndServerSide(t *testing.T) {
	for _, command := range []string{"kubectl", "helm", "python3"} {
		if _, err := exec.LookPath(command); err != nil {
			t.Skipf("%s required for deploy render review", command)
		}
	}
	for _, command := range [][]string{
		{"kubectl", "kustomize", "."},
		{"python3", "scripts/render-quota-development.py"},
		{"helm", "template", "gateway", "deploy/helm/gateway", "--namespace", "m7gtw"},
	} {
		t.Run(strings.Join(command[:2], "_"), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, command[0], command[1:]...)
			cmd.Dir = "../.."
			rendered, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			if err = reviewKubernetesConfigMaps(string(rendered)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestKubernetesConfigMapReviewRejectsContractCopyOversizeAndClientApplyState(t *testing.T) {
	valid := map[string]any{"kind": "ConfigMap", "metadata": map[string]any{"name": "gateway-config"}, "data": map[string]string{"gateway.yaml": "version: 1\n"}}
	render := func(v any) string {
		raw, err := yaml.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	if err := reviewKubernetesConfigMaps(render(valid)); err != nil {
		t.Fatal(err)
	}
	for name, resource := range map[string]any{
		"contract copy": map[string]any{"kind": "ConfigMap", "data": map[string]string{"openapi.yaml": "openapi: 3.1.0\n"}},
		"annotation":    map[string]any{"kind": "ConfigMap", "metadata": map[string]any{"annotations": map[string]string{"kubectl.kubernetes.io/last-applied-configuration": "large"}}, "data": map[string]string{"gateway.yaml": "version: 1\n"}},
		"oversize":      map[string]any{"kind": "ConfigMap", "data": map[string]string{"gateway.yaml": "version: 1\n", "extra": strings.Repeat("x", 1<<20)}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := reviewKubernetesConfigMaps(render(resource)); err == nil {
				t.Fatal("unsafe manifest accepted")
			}
		})
	}
}
