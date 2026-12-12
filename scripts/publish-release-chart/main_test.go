package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkflow(t *testing.T) {
	body, err := os.ReadFile("../../.github/workflows/release.yml")
	if err != nil {
		t.Fatal(err)
	}
	push := bytes.Index(body, []byte("scripts/publish-release-image.sh"))
	chart := bytes.Index(body, []byte("scripts/publish-release-chart.sh"))
	if push < 0 || chart <= push || !bytes.Contains(body, []byte("helm registry login ghcr.io")) {
		t.Fatal("chart must follow the image and authenticate to GHCR")
	}
}
func TestRefusesInvalidArgumentsBeforePublication(t *testing.T) {
	for _, args := range [][]string{{"example", "latest", "out"}, {"Example/../prod", "1.2.3", "out"}, {"example", "1.2.3", "out", "--dryrun"}} {
		if got := run(".", args, io.Discard, io.Discard); got != 2 {
			t.Errorf("%v: exit %d, want 2", args, got)
		}
	}
}
func TestPackage(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		if os.Getenv("GATEWAY_TEST_CHART_REGISTRY") == "1" {
			t.Fatal("the chart test requires helm in CI")
		}
		t.Skip("helm unavailable")
	}
	out := t.TempDir()
	var diag bytes.Buffer
	if got := run("../..", []string{"Example/lab", "1.2.3", out, "--dry-run"}, io.Discard, &diag); got != 0 {
		t.Fatalf("exit %d: %s", got, diag.String())
	}
	pkg, err := os.Open(filepath.Join(out, "gateway-1.2.3.tgz"))
	if err != nil {
		t.Fatal(err)
	}
	defer pkg.Close()
	gz, err := gzip.NewReader(pkg)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	files := map[string]string{}
	archive := tar.NewReader(gz)
	for {
		h, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Name != "gateway/values.yaml" && h.Name != "gateway/Chart.yaml" {
			continue
		}
		data, err := io.ReadAll(archive)
		if err != nil {
			t.Fatal(err)
		}
		files[h.Name] = string(data)
	}
	for _, test := range []struct{ file, line string }{
		{"gateway/values.yaml", "  repository: ghcr.io/example/lab/gateway\n"},
		{"gateway/values.yaml", "  tag: \"\"\n"},
		{"gateway/Chart.yaml", "version: 1.2.3\n"},
		{"gateway/Chart.yaml", "appVersion: 1.2.3\n"},
	} {
		if !strings.Contains(files[test.file], test.line) {
			t.Errorf("%s lacks %q", test.file, test.line)
		}
	}
	values, err := os.ReadFile("../../deploy/helm/gateway/values.yaml")
	if err != nil || !bytes.Contains(values, []byte(localImage)) {
		t.Fatal("source chart must retain the local image", err)
	}
}

func TestPrepareRejectsLinks(t *testing.T) {
	for _, whole := range []bool{false, true} {
		root := t.TempDir()
		parent := filepath.Join(root, "deploy", "helm")
		if err := os.MkdirAll(parent, 0700); err != nil {
			t.Fatal(err)
		}
		chart := filepath.Join(parent, "gateway")
		external := t.TempDir()
		if whole {
			if err := os.Symlink(external, chart); err != nil {
				t.Fatal(err)
			}
			chart = external
		} else {
			if err := os.Mkdir(chart, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(external, filepath.Join(chart, "dependency")); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(chart, "values.yaml"), []byte(localImage), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := prepare(root, t.TempDir(), "example"); err == nil {
			t.Errorf("accepted a chart with a link (whole chart %v)", whole)
		}
	}
}
