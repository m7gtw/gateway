package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestSpecialFilesAndExcludedTargets(t *testing.T) {
	dir := t.TempDir()
	for name, file := range fixture() {
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, file.Data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("web/node_modules/pkg/b_test.go", filepath.Join(dir, "linked_test.go")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe_test.go"), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	names, err := goTests(root.FS())
	if err != nil || !names["TestAlpha"] || names["TestElsewhere"] {
		t.Fatalf("names %v, err %v", names, err)
	}
	page := filepath.Join(dir, pages[0])
	if err := os.Remove(page); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(page, 0600); err != nil {
		t.Fatal(err)
	}
	if err := check(root.FS()); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatal(err)
	}
}
