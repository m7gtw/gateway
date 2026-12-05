//go:build unix

package config

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A <NAME>_FILE that names a FIFO with no writer used to block the caller in
// open(2); it now fails closed at once, like a mounted certificate.
func TestSecretFileFIFOFailsClosedWithoutBlocking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "provider-key")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_SECRET_FIFO", "")
	t.Setenv("TEST_SECRET_FIFO_FILE", path)
	secretFiles.Store(true)
	defer secretFiles.Store(false)
	done := make(chan string, 1)
	go func() { done <- Secret("TEST_SECRET_FIFO") }()
	select {
	case got := <-done:
		if got != "" {
			t.Fatalf("FIFO yielded %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reading a FIFO secret blocked")
	}
}
