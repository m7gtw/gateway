package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRegistryPublication(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("CHART_TEST_REGISTRY", dir)
	write := func(path, content string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, path), []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("crane", `#!/bin/sh
if [ -f "$CHART_TEST_REGISTRY/error" ]; then cat "$CHART_TEST_REGISTRY/error" >&2; exit 1; fi
if [ -f "$CHART_TEST_REGISTRY/manifest" ]; then cat "$CHART_TEST_REGISTRY/manifest"; exit 0; fi
echo 'Error: fetching manifest ghcr.io/org/charts/gateway:1.2.3: GET https://ghcr.io/v2/org/charts/gateway/manifests/1.2.3: MANIFEST_UNKNOWN: manifest unknown' >&2
exit 1
`, 0755)
	write("helm", `#!/bin/sh
[ "$1" = push ] || exit 2
echo push >> "$CHART_TEST_REGISTRY/pushes"
cp "$CHART_TEST_REGISTRY/new-manifest" "$CHART_TEST_REGISTRY/manifest"
`, 0755)
	chart := "archive"
	write("package.tgz", chart, 0600)
	manifest := fmt.Sprintf(`{"schemaVersion":2,"config":{"mediaType":"application/vnd.cncf.helm.config.v1+json"},"layers":[{"mediaType":"application/vnd.cncf.helm.chart.content.v1.tar+gzip","digest":"sha256:%x","size":%d}]}`, sha256.Sum256([]byte(chart)), len(chart))
	write("new-manifest", manifest, 0600)
	push := func() error {
		return pushVerified(filepath.Join(dir, "package.tgz"), "ghcr.io/org/charts", "1.2.3", io.Discard)
	}
	if err := push(); err != nil {
		t.Fatal(err)
	}
	if err := push(); err != nil {
		t.Fatalf("same content retry: %v", err)
	}
	write("package.tgz", "different", 0600)
	if err := push(); err == nil {
		t.Fatal("overwrote divergent content")
	}
	write("error", "Error: GET https://ghcr.io/: DENIED: permission denied\n", 0600)
	if err := push(); err == nil {
		t.Fatal("treated a registry denial as a missing tag")
	}
	log, err := os.ReadFile(filepath.Join(dir, "pushes"))
	if err != nil || !bytes.Equal(log, []byte("push\n")) {
		t.Fatalf("want exactly one push, got %q (%v)", log, err)
	}
}

func TestRejectsOversizedArchiveMember(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "gateway/values.yaml", Mode: 0644, Size: 33 << 20}); err != nil {
		t.Fatal(err)
	}
	// Only the header is needed. The check must reject the advertised size
	// before it tries to read the missing file contents.
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "chart.tgz")
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if err := reproduciblePackage(path); err == nil || !strings.Contains(err.Error(), "size or entry limit") {
		t.Fatalf("expected size rejection, got %v", err)
	}
}
