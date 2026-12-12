package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestFIFORefusedBeforeOpen(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "gateway.log"), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err = readData(root, "gateway.log", 1024); err == nil {
		t.Fatal("accepted a FIFO")
	}
}
