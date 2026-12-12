//go:build unix

package main

import (
	"os"
	"syscall"
	"testing"
	"time"
)

func TestFileReplacedWithFIFOAfterStat(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("input", []byte("verified bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	fi, err := root.Lstat("input")
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Remove("input"); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(dir+"/input", 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		f, e := openChecked(root, "input", fi)
		if f != nil {
			_ = f.Close()
		}
		done <- e
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("accepted FIFO")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("blocked opening substituted FIFO")
	}
}
