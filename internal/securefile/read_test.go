package securefile

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// These run on every platform; on Windows the temporary directory's default
// access control lists must already satisfy the trusted-account contract.
func TestReadBoundedRegularFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(path, []byte("material"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Read(path, 8)
	if err != nil || !bytes.Equal(got, []byte("material")) {
		t.Fatalf("Read = %q, %v", got, err)
	}
	if _, err := Read(path, 7); err == nil || errors.Is(err, ErrUnsafe) {
		t.Fatalf("a file over the limit must fail as too large, got %v", err)
	}
	if _, err := Read(path, 0); err == nil {
		t.Fatal("a zero limit must be refused")
	}
	if _, err := Read(dir, 1<<20); err == nil || errors.Is(err, ErrUnsafe) {
		t.Fatalf("a directory must be refused as not regular, got %v", err)
	}
	if _, err := Read(filepath.Join(dir, "missing.pem"), 1<<20); err == nil || errors.Is(err, ErrUnsafe) {
		t.Fatalf("a missing file must fail to open, got %v", err)
	}
}

func TestReadErrorsNeverCarryThePath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "never-in-errors.pem")
	for _, p := range []string{path, dir} {
		if _, err := Read(p, 1<<20); err == nil || bytes.Contains([]byte(err.Error()), []byte("never-in-errors")) || bytes.Contains([]byte(err.Error()), []byte(dir)) {
			t.Fatalf("error must not carry the path: %v", err)
		}
	}
}
