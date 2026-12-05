//go:build unix

package securefile

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestReadRefusesFIFOWithoutBlocking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := Read(path, 1<<20); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a FIFO must be refused")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reading a FIFO with no writer blocked")
	}
}

func TestReadFollowsSecretVolumeSymlinks(t *testing.T) {
	// Kubernetes Secret volumes publish each key as a symlink into ..data.
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "..data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "..data", "ca.pem"), []byte("pem"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "ca.pem")
	if err := os.Symlink(filepath.Join("..data", "ca.pem"), link); err != nil {
		t.Fatal(err)
	}
	if got, err := Read(link, 1<<20); err != nil || string(got) != "pem" {
		t.Fatalf("Read = %q, %v", got, err)
	}
}
