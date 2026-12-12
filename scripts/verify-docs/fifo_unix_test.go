//go:build unix

package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestRejectsSpecialSourceBeforeReading(t *testing.T) {
	for _, name := range []string{"pipe.md", "alias.md"} {
		t.Run(name, func(t *testing.T) {
			root := repo(t)
			src := filepath.Join(root, name)
			if name == "alias.md" {
				src = filepath.Join(root, "fifo")
				if err := os.Symlink("fifo", filepath.Join(root, name)); err != nil {
					t.Fatal(err)
				}
			}
			if err := unix.Mkfifo(src, 0600); err != nil {
				t.Fatal(err)
			}
			if err := verify(root, io.Discard); err == nil || !strings.Contains(err.Error(), name+": Markdown source must be a regular file") {
				t.Fatal(err)
			}
		})
	}
}
