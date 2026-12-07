package deploytest

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"go.yaml.in/yaml/v3"
)

func documents(t *testing.T, data []byte) []map[string]any {
	t.Helper()
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	result := []map[string]any{}
	for {
		var document map[string]any
		err := decoder.Decode(&document)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(document) > 0 {
			result = append(result, document)
		}
	}
	return result
}
func object(t *testing.T, docs []map[string]any, kind, name string) map[string]any {
	t.Helper()
	for _, document := range docs {
		metadata, _ := document["metadata"].(map[string]any)
		if document["kind"] == kind && metadata["name"] == name {
			return document
		}
	}
	t.Fatalf("missing %s/%s", kind, name)
	return nil
}
func nested(t *testing.T, root map[string]any, keys ...string) map[string]any {
	t.Helper()
	current := root
	for _, key := range keys {
		next, ok := current[key].(map[string]any)
		if !ok {
			t.Fatalf("missing object %s", key)
		}
		current = next
	}
	return current
}
func command(t *testing.T, name string, args ...string) []byte {
	t.Helper()
	if _, err := exec.LookPath(name); err != nil {
		t.Skip(name + " required for declarative deployment tests")
	}
	output, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s failed: %v\n%s", name, err, output)
	}
	return output
}

func TestHelmHAProfileAndInvalidAvailabilityValues(t *testing.T) {
	chart := filepath.Join("..", "..", "deploy", "helm", "gateway")
	docs := documents(t, command(t, "helm", "template", "gateway", chart, "-f", filepath.Join(chart, "values-ha.yaml")))
	deployment := object(t, docs, "Deployment", "gateway-gateway")
	spec := nested(t, deployment, "spec")
	if _, set := spec["replicas"]; set {
		t.Fatal("HPA ownership conflicts with deployment replicas")
	}
	rolling := nested(t, spec, "strategy", "rollingUpdate")
	if rolling["maxUnavailable"] != 0 || rolling["maxSurge"] != 1 {
		t.Fatal("unsafe rollout defaults")
	}
	pod := nested(t, spec, "template", "spec")
	if pod["terminationGracePeriodSeconds"] != 180 {
		t.Fatal("drain budget missing")
	}
	if len(pod["topologySpreadConstraints"].([]any)) != 1 {
		t.Fatal("no topology spread")
	}
	hpa := nested(t, object(t, docs, "HorizontalPodAutoscaler", "gateway-gateway"), "spec")
	if hpa["minReplicas"] != 2 || hpa["maxReplicas"] != 6 {
		t.Fatal("HPA bounds diverged")
	}
	pdb := nested(t, object(t, docs, "PodDisruptionBudget", "gateway-gateway"), "spec")
	if pdb["maxUnavailable"] != 1 {
		t.Fatal("PDB budget diverged")
	}
	for _, settings := range [][]string{{"--set", "gateway.lifecycle.terminationGracePeriodSeconds=20"}, {"--set", "autoscaling.enabled=true", "--set", "autoscaling.minReplicas=4", "--set", "autoscaling.maxReplicas=2"}, {"--set", "podDisruptionBudget.enabled=true"}, {"--set", "autoscaling.enabled=true", "--set", "resources.requests.cpu="}} {
		args := append([]string{"template", "gateway", chart}, settings...)
		if output, err := exec.Command("helm", args...).CombinedOutput(); err == nil {
			t.Fatalf("accepted invalid profile %v\n%s", settings, output)
		}
	}
}

func TestKustomizeHAComponentPreservesSharedConfigAndSecret(t *testing.T) {
	root := filepath.Join("..", "..")
	scratch := t.TempDir()
	for _, directory := range []string{"config", "api", "deploy/base", "deploy/datastore", "deploy/profiles/ha"} {
		err := filepath.WalkDir(filepath.Join(root, directory), func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			relative, _ := filepath.Rel(root, path)
			destination := filepath.Join(scratch, relative)
			if entry.IsDir() {
				return os.MkdirAll(destination, 0700)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			return os.WriteFile(destination, data, 0600)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(filepath.Join(root, "kustomization.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var kustomization map[string]any
	if err = yaml.Unmarshal(data, &kustomization); err != nil {
		t.Fatal(err)
	}
	kustomization["components"] = []string{"deploy/profiles/ha"}
	data, err = yaml.Marshal(kustomization)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(scratch, "kustomization.yaml"), data, 0600); err != nil {
		t.Fatal(err)
	}
	docs := documents(t, command(t, "kubectl", "kustomize", scratch))
	deployment := object(t, docs, "Deployment", "m7gtw")
	spec := nested(t, deployment, "spec")
	if _, set := spec["replicas"]; set {
		t.Fatal("Kustomize HPA conflicts with replicas ownership")
	}
	hpa := nested(t, object(t, docs, "HorizontalPodAutoscaler", "m7gtw"), "spec")
	if hpa["minReplicas"] != 2 {
		t.Fatal("HA does not request two replicas")
	}
	pod := nested(t, spec, "template", "spec")
	container := pod["containers"].([]any)[0].(map[string]any)
	secret := container["envFrom"].([]any)[0].(map[string]any)["secretRef"].(map[string]any)["name"]
	if secret != "gateway-secrets" {
		t.Fatal("shared secret lost")
	}
	volumes := pod["volumes"].([]any)
	name := volumes[0].(map[string]any)["configMap"].(map[string]any)["name"].(string)
	if name == "gateway-config" {
		t.Fatal("config hash rollout lost")
	}
	_ = object(t, docs, "ConfigMap", name)
}

func TestHelmRollingImageUpdateKeepsSharedSecretsAndConfigChecksum(t *testing.T) {
	chart := filepath.Join("..", "..", "deploy", "helm", "gateway")
	render := func(tag string) map[string]any {
		return object(t, documents(t, command(t, "helm", "template", "gateway", chart, "--set", "image.tag="+tag)), "Deployment", "gateway-gateway")
	}
	first, second := render("synthetic-a"), render("synthetic-b")
	a, b := nested(t, first, "spec", "template"), nested(t, second, "spec", "template")
	aChecksum := nested(t, a, "metadata", "annotations")["checksum/config"]
	bChecksum := nested(t, b, "metadata", "annotations")["checksum/config"]
	if aChecksum != bChecksum {
		t.Fatal("image rollout changed configuration identity")
	}
	aContainer := nested(t, a, "spec")["containers"].([]any)[0].(map[string]any)
	bContainer := nested(t, b, "spec")["containers"].([]any)[0].(map[string]any)
	if aContainer["image"] == bContainer["image"] {
		t.Fatal("image rollout did not change pod template")
	}
	secret := func(container map[string]any) any {
		return container["envFrom"].([]any)[0].(map[string]any)["secretRef"].(map[string]any)["name"]
	}
	if secret(aContainer) != "gateway-secrets" || secret(bContainer) != "gateway-secrets" {
		t.Fatal("rolling update replaced shared encryption/session secret reference")
	}
}
