package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestWrapperIdentity(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable fixture")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "denynet")
	original := `#!/bin/sh
case "$1" in
  -from-fd) shift ;;
  -workdir) cd "$2" || exit 1; shift 2 ;;
esac
printf '%s %s\n' "$PWD" "$1"
`
	if err := os.WriteFile(path, []byte(original), 0700); err != nil {
		t.Fatal(err)
	}
	w, err := openWrapper(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer w.file.Close()
	work := t.TempDir()
	check := func(out []byte, err error, arg string) {
		t.Helper()
		if err != nil || string(out) != work+" "+arg+"\n" {
			t.Fatalf("invocation: %q, %v", out, err)
		}
	}
	out, err := w.command(t.Context(), work, "-prove").Output()
	check(out, err, "-prove")
	// Check the named, private-directory launch used on macOS as well.
	out, err = w.directoryCommand(t.Context(), work, "-prove").Output()
	check(out, err, "-prove")
	// Replacing the directory entry must never execute the replacement.
	other := filepath.Join(dir, "second")
	if err := os.WriteFile(other, []byte("#!/bin/sh\necho second\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(other, path); err != nil {
		t.Fatal(err)
	}
	if err := w.directoryCommand(t.Context(), work, "after").Run(); err == nil {
		t.Fatal("named wrapper identity changed")
	}
	out, err = w.command(t.Context(), work, "after").Output()
	if runtime.GOOS == "linux" {
		check(out, err, "after")
	} else if err == nil {
		t.Fatal("accepted replaced executable")
	}
}

func TestRejectWrapperSubstitutionAtOpen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "denynet")
	if err := os.WriteFile(path, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := openWrapper(dir); err == nil {
		t.Fatal("accepted non-executable")
	}
	if runtime.GOOS == "windows" {
		return
	}
	if err := os.Rename(path, filepath.Join(dir, "real")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "real"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", path); err != nil {
		t.Fatal(err)
	}
	if _, err := openWrapper(dir); err == nil {
		t.Fatal("accepted symlink")
	}
}
