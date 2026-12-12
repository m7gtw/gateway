package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func archive(t *testing.T, name string, kind byte) []byte {
	t.Helper()
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	tr := tar.NewWriter(gz)
	data := []byte("tool")
	if kind != tar.TypeReg {
		data = nil
	}
	if err := tr.WriteHeader(&tar.Header{Name: name, Typeflag: kind, Size: int64(len(data)), Linkname: "alternate"}); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return compressed.Bytes()
}

func TestRelease(t *testing.T) {
	for _, tc := range []struct {
		name, member string
		kind         byte
		tampered, ok bool
	}{
		{"standalone", "", 0, false, true}, {"tar", "crane", tar.TypeReg, false, true},
		{"absent", "other", tar.TypeReg, false, false}, {"link", "crane", tar.TypeSymlink, false, false},
		{"checksum", "crane", tar.TypeReg, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte("tool")
			if tc.member != "" {
				data = archive(t, "crane", tc.kind)
			}
			digest := fmt.Sprintf("%x", sha256.Sum256(data))
			if tc.tampered {
				data = append(data, 0)
			}
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/dir/linux/tool" {
					http.NotFound(w, r)
					return
				}
				_, _ = w.Write(data)
			}))
			defer server.Close()
			dir := t.TempDir()
			out, err := os.CreateTemp(dir, "stage")
			if err != nil {
				t.Fatal(err)
			}
			defer out.Close()
			err = installRelease(context.Background(), server.Client(), server.URL+"/dir", releaseFile{"linux/tool", digest, tc.member}, dir, out)
			if (err == nil) != tc.ok {
				t.Fatalf("success=%v err=%v", tc.ok, err)
			}
			if _, e := out.Seek(0, io.SeekStart); e != nil {
				t.Fatal(e)
			}
			got, e := io.ReadAll(out)
			if e != nil {
				t.Fatal(e)
			}
			if tc.ok && string(got) != "tool" || !tc.ok && len(got) != 0 {
				t.Fatalf("unexpected output %q", got)
			}
		})
	}
}
func TestReleasePath(t *testing.T) {
	for _, name := range []string{"../tool", "linux/../tool", "/tool", "//host/tool", "%2e%2e/tool", "tool?x", "tool#fragment", "a//b", "."} {
		if releasePath.MatchString(name) {
			t.Errorf("accepted release path %q", name)
		}
	}
	if !releasePath.MatchString("linux/amd64/kubectl") {
		t.Error("refused the pinned kubectl layout")
	}
}

func TestBound(t *testing.T) {
	for _, size := range []int{3, 4, 5} {
		if err := copyBounded(io.Discard, bytes.NewReader(make([]byte, size)), 4); (err == nil) != (size <= 4) {
			t.Fatalf("size %d: %v", size, err)
		}
	}
}
func TestFailedInstallKeepsPrevious(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "crane")
	if err := os.WriteFile(target, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := install("crane", pin{Kind: "unknown"}, dir, t.TempDir()); err == nil {
		t.Fatal("accepted invalid pin")
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "old" {
		t.Fatal(err, string(b))
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
}

func TestGoChecksumBeforeBuild(t *testing.T) {
	for _, sum := range []string{"h1:locked", "h1:wrong"} {
		t.Run(sum, func(t *testing.T) {
			work := t.TempDir()
			fake := filepath.Join(work, "go")
			const stub = `#!/bin/sh
set -eu
test "$GOENV" = off
test "$GOWORK" = off
test "$GOTOOLCHAIN" = local
test "$GOSUMDB" = sum.golang.org
test "$GOPROXY" = https://proxy.golang.org
test "$GOMODCACHE" = "$PWD/mod"
test "$GOBIN" = "$PWD/bin"
test -z "$GOPRIVATE$GONOSUMDB$GOINSECURE$GONOPROXY"
case "$1" in
  mod) printf '%s\n' '{"Sum":"h1:locked"}' ;;
  install) mkdir -p "$GOBIN"; printf 'installed' > "$GOBIN/tool" ;;
  *) exit 2 ;;
esac
`
			if err := os.WriteFile(fake, []byte(stub), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", work+string(os.PathListSeparator)+os.Getenv("PATH"))
			for _, key := range []string{"GOENV", "GOWORK", "GOTOOLCHAIN", "GOSUMDB", "GOPROXY", "GOMODCACHE", "GOBIN", "GOPRIVATE", "GONOSUMDB", "GOINSECURE", "GONOPROXY"} {
				t.Setenv(key, "untrusted")
			}
			output, err := os.CreateTemp(work, "output")
			if err != nil {
				t.Fatal(err)
			}
			defer output.Close()
			err = installGo(pin{Module: "example.org/tool/v2", Package: "example.org/tool/v2", Version: "v2.0.0", Sum: sum}, work, output)
			if (err == nil) != (sum == "h1:locked") {
				t.Fatalf("sum=%q err=%v", sum, err)
			}
			_, statErr := os.Stat(filepath.Join(work, "bin", "tool"))
			if (statErr == nil) != (sum == "h1:locked") {
				t.Fatalf("unexpected build: %v", statErr)
			}
		})
	}
}
