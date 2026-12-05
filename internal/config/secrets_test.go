package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSecretFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "provider-key")
	if err := os.WriteFile(path, []byte("first-secret-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_SECRET_KEY", "")
	t.Setenv("TEST_SECRET_KEY_FILE", path)
	secretFiles.Store(false)
	if Secret("TEST_SECRET_KEY") != "" {
		t.Fatal("file read with the flag off")
	}
	secretFiles.Store(true)
	defer secretFiles.Store(false)
	if got := Secret("TEST_SECRET_KEY"); got != "first-secret-value" {
		t.Fatalf("file value %q", got)
	}
	// The environment value wins over the file.
	t.Setenv("TEST_SECRET_KEY", "env-value")
	if Secret("TEST_SECRET_KEY") != "env-value" {
		t.Fatal("environment must take precedence")
	}
	t.Setenv("TEST_SECRET_KEY", "")
	// Rotation is picked up after the cache window.
	if err := os.WriteFile(path, []byte("rotated-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretCache.Store(path, cachedSecret{value: "first-secret-value", readAt: time.Now().Add(-time.Minute)})
	if got := Secret("TEST_SECRET_KEY"); got != "rotated-secret" {
		t.Fatalf("rotation %q", got)
	}
	// Directories, missing and oversized files fail closed.
	for name, target := range map[string]string{"dir": dir, "missing": filepath.Join(dir, "nope")} {
		t.Setenv("TEST_SECRET_OTHER_FILE", target)
		if Secret("TEST_SECRET_OTHER") != "" {
			t.Fatal("accepted", name)
		}
	}
	big := filepath.Join(dir, "big")
	os.WriteFile(big, make([]byte, 64<<10+1), 0o600)
	t.Setenv("TEST_SECRET_OTHER_FILE", big)
	if Secret("TEST_SECRET_OTHER") != "" {
		t.Fatal("oversized file accepted")
	}
	if RuntimeMutableFeature("secret_files") {
		t.Fatal("secret_files must be boot-only")
	}
}
