//go:build unix

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestOpenBuiltFileDoesNotFollowFinalLink(t *testing.T) {
	name := t.TempDir()
	root, err := os.OpenRoot(name)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("ordinary", []byte("content"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("ordinary", filepath.Join(name, "denynet")); err != nil {
		t.Fatal(err)
	}
	if f, err := openBuiltFile(root); !errors.Is(err, unix.ELOOP) {
		if f != nil {
			f.Close()
		}
		t.Fatalf("expected rejected final symlink, got %v", err)
	}
}
