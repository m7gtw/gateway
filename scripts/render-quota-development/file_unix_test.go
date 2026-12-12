//go:build unix && !aix && !solaris

package main

import (
	"path/filepath"
	"syscall"
	"testing"
)

func TestFIFOIsRejected(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "fifo"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := publicFile(openRoot(t, dir), "fifo"); err == nil {
		t.Fatal("FIFO accepted as manifest input")
	}
}
