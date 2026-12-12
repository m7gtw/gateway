package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func openRoot(t *testing.T, path string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

func TestEnableOnlyDocumentedFlags(t *testing.T) {
	base, err := publicFile(openRoot(t, "../.."), "config/gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	enabled, err := enable(base)
	if err != nil {
		t.Fatal(err)
	}
	restored := string(enabled)
	for _, flag := range flags {
		restored = strings.Replace(restored, "  "+flag+": true", "  "+flag+": false", 1)
	}
	if restored != string(normalizeLines(base)) || bytes.Equal(enabled, normalizeLines(base)) {
		t.Fatal("changes outside the quota flags or no change")
	}
	for _, ending := range []string{"\r", "\r\n"} {
		converted := bytes.ReplaceAll(normalizeLines(base), []byte("\n"), []byte(ending))
		got, err := enable(converted)
		if err != nil || !bytes.Equal(got, enabled) {
			t.Fatalf("quota flags with %q line endings: %v", ending, err)
		}
	}
	for _, bad := range []string{
		"features:\n  quota_management: false\n", string(base) + "\nextra:\n  budget_limits: true\n",
		strings.Replace(string(base), "  budget_limits: false", "  budget_limits: false trailing", 1),
		strings.Replace(string(base), "  budget_limits: false", "  budget_limits: true", 1),
	} {
		if _, err := enable([]byte(bad)); err == nil {
			t.Fatal("accepted a missing, duplicate or nonboolean flag")
		}
	}
}

func TestStageStagesOnlyPublicInputsAndChecksTotal(t *testing.T) {
	root := openRoot(t, "../..")
	dest := t.TempDir()
	if err := stage(root, dest, 16); err == nil {
		t.Fatal("accepted excessive total")
	}
	if err := stage(root, dest, maxTotal); err != nil {
		t.Fatal(err)
	}
	want := []string{"config/gateway.yaml", "deploy/base/gateway.yaml", "deploy/base/namespace.yaml", "deploy/datastore/kustomization.yaml", "deploy/datastore/postgres.yaml", "kustomization.yaml"}
	var files []string
	err := filepath.Walk(dest, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() {
			rel, err := filepath.Rel(dest, p)
			if err != nil {
				return err
			}
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(want, files) {
		t.Fatalf("staged %v", files)
	}
}

func TestKustomizationsRejectUnreviewedInputs(t *testing.T) {
	root := openRoot(t, "../..")
	for name := range kustomizations {
		data, err := publicFile(root, name)
		if err != nil {
			t.Fatal(err)
		}
		if err := validate(name, data); err != nil {
			t.Fatal(err)
		}
		for _, sep := range []string{"\r", "\r\n", "\u0085", "\u2028", "\u2029"} {
			if err := validate(name, []byte(string(data)+"\n# comment"+sep+"namePrefix: local-\n")); err == nil {
				t.Fatalf("%s ignored an unreviewed directive across %q", name, sep)
			}
		}
		for _, bad := range []string{
			string(data) + "\ngenerators:\n- exec-plugin.yaml\n", strings.Replace(string(data), "namespace: m7gtw", "namespace: other", 1),
			strings.Replace(string(data), "resources:", "resources:\n- https://example.invalid/base", 1),
		} {
			if err := validate(name, []byte(bad)); err == nil {
				t.Fatalf("accepted changed %s", name)
			}
		}
		if name == "kustomization.yaml" && validate(name, bytes.ReplaceAll(data, []byte("gateway.yaml=config/gateway.yaml"), []byte("gateway.yaml=../secret"))) == nil {
			t.Fatal("accepted unreviewed generator input")
		}
	}
}

func TestPublicFileRejectsSymlinksAndOversize(t *testing.T) {
	dir := t.TempDir()
	root := openRoot(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "regular"), []byte("public"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "oversized"), make([]byte, maxFile+1), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("regular", filepath.Join(dir, "link")); err != nil {
		t.Skipf("symlink required: %v", err)
	}
	if err := os.Symlink(".", filepath.Join(dir, "parent")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"link", "parent/regular", "oversized", "missing"} {
		if _, err := publicFile(root, name); err == nil {
			t.Fatalf("read %s", name)
		}
	}
	got, err := publicFile(root, "regular")
	if err != nil || string(got) != "public" {
		t.Fatalf("regular input: %q, %v", got, err)
	}
}

func TestCLIRejectsExtraOptions(t *testing.T) {
	for _, arg := range []string{"--context=other", "--kubeconfig=/tmp/secret", "--chec"} {
		var stderr bytes.Buffer
		if run([]string{arg}, io.Discard, &stderr) != 2 || !strings.Contains(stderr.String(), "unrecognized arguments") {
			t.Errorf("accepted %q", arg)
		}
	}
}

func TestFindProfileFromOverlay(t *testing.T) {
	t.Chdir("../../deploy/overlays/quotas-development")
	root, err := profileRoot()
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err := publicFile(root, "config/gateway.yaml"); err != nil {
		t.Fatal(err)
	}
}

func TestRealKubectlProducesDeterministicProfile(t *testing.T) {
	if _, err := exec.LookPath("kubectl"); err != nil {
		t.Skip("kubectl required for real render")
	}
	root := openRoot(t, "../..")
	a, err := render(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	b, err := render(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) || bytes.Contains(a, []byte("kind: Secret")) {
		t.Fatal("nondeterministic profile or unexpected Secret")
	}
	matches := regexp.MustCompile("name: ((?:gateway-config|otel-config)-[a-z0-9]+)").FindAllSubmatch(a, -1)
	if len(matches) < 2 {
		t.Fatal("expected a generated ConfigMap and references")
	}
	for _, m := range matches {
		if !bytes.Equal(m[1], matches[0][1]) || !bytes.HasPrefix(m[1], []byte("gateway-config-")) {
			t.Fatal("unexpected ConfigMap")
		}
	}
	for _, flag := range flags {
		if !bytes.Contains(a, []byte("  "+flag+": true")) {
			t.Fatalf("flag missing: %s", flag)
		}
	}
}
