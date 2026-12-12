//go:build unix

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestRejectsNonregularDocumentation(t *testing.T) {
	for _, name := range []string{"docs/extra.md", "docs/variables.md", "docs/edition-comparison.json"} {
		t.Run(name, func(t *testing.T) {
			root, catalog := fixture(t)
			if err := unix.Mkfifo(filepath.Join(root.Name(), name), 0600); err != nil {
				t.Fatal(err)
			}
			if code, err := invoke(t, root, catalog, true); code != 1 || !strings.Contains(err, "regular file") {
				t.Fatal(code, err)
			}
			if err := write(root, output{path: name}); err == nil || !strings.Contains(err.Error(), "regular file") {
				t.Fatal(err)
			}
			if err := root.Remove(name); err != nil {
				t.Fatal(err)
			}
			if err := unix.Mkfifo(filepath.Join(root.Name(), "stream"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("../stream", filepath.Join(root.Name(), name)); err != nil {
				t.Fatal(err)
			}
			if code, err := invoke(t, root, catalog, true); code != 1 || !strings.Contains(err, "regular file") {
				t.Fatal(code, err)
			}
		})
	}
}
