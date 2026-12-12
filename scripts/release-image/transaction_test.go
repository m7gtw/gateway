package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestSplitRestoresPriorGenerationAndCanRetry(t *testing.T) {
	for _, existing := range []bool{false, true} {
		dir := t.TempDir()
		dest, err := os.OpenRoot(dir)
		must(t, err)
		t.Cleanup(func() { dest.Close() })
		names := []string{"linux-amd64.oci.tar", "linux-arm64.oci.tar"}
		all := []string{names[0], names[1], "image.json"}
		stage := "staged"
		must(t, dest.Mkdir(stage, 0700))
		for _, name := range all {
			if existing {
				must(t, dest.WriteFile(name, []byte("previous-"+name), 0600))
			}
			if name != names[1] {
				must(t, dest.WriteFile(filepath.Join(stage, name), []byte("new-"+name), 0600))
			}
		}
		if err := promote(dest, stage, names); err == nil {
			t.Fatal("commit unexpectedly passed with missing second file")
		}
		for _, name := range all {
			data, err := dest.ReadFile(name)
			if existing {
				must(t, err)
				if string(data) != "previous-"+name {
					t.Fatal("rollback failed", name)
				}
			} else if !errors.Is(err, fs.ErrNotExist) {
				t.Fatal("partial file left behind", name, err)
			}
		}
		retry := "retry"
		must(t, dest.Mkdir(retry, 0700))
		for _, name := range all {
			must(t, dest.WriteFile(filepath.Join(retry, name), []byte("new-"+name), 0600))
		}
		must(t, promote(dest, retry, names))
		for _, name := range all {
			data, err := dest.ReadFile(name)
			must(t, err)
			if string(data) != "new-"+name {
				t.Fatal("retry failed", name)
			}
		}
	}
}
func TestInvalidDestinationPreservesOutput(t *testing.T) {
	dir := t.TempDir()
	img := makeImage(t, "amd64", "arm64")
	archive := filepath.Join(dir, "image.tar")
	out := filepath.Join(dir, "out")
	writeLayout(t, archive, img.entries)
	must(t, os.Mkdir(out, 0700))
	must(t, os.Mkdir(filepath.Join(out, "linux-arm64.oci.tar"), 0700))
	for _, name := range []string{"linux-amd64.oci.tar", "image.json"} {
		must(t, os.WriteFile(filepath.Join(out, name), []byte("keep"), 0600))
	}
	if _, err := invoke(t, "split", archive, out); err == nil {
		t.Fatal("accepted destination directory as an output file")
	}
	for _, name := range []string{"linux-amd64.oci.tar", "image.json"} {
		data, err := os.ReadFile(filepath.Join(out, name))
		must(t, err)
		if string(data) != "keep" {
			t.Fatal(name, "was overwritten before validation")
		}
	}
}
func TestRelocatedBinaryReadsInvokingCheckout(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	binary := filepath.Join(t.TempDir(), "release-image")
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, "./scripts/release-image")
	build.Dir = sourceRoot()
	build.Env = append(os.Environ(), "GOPROXY=off", "GOTOOLCHAIN=local")
	if b, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, b)
	}
	// The executable came from the real source checkout. The invoking checkout
	// has a deliberately different declaration, including when called below it.
	second := t.TempDir()
	init := exec.CommandContext(ctx, "git", "init", "-q", second)
	if b, err := init.CombinedOutput(); err != nil {
		t.Fatalf("init: %v: %s", err, b)
	}
	sub := filepath.Join(second, "release")
	must(t, os.Mkdir(sub, 0700))
	must(t, os.WriteFile(filepath.Join(sub, "next-version"), []byte("123.456.789-rc.2\n"), 0600))
	next := exec.CommandContext(ctx, binary, "next")
	next.Dir = sub
	out, err := next.CombinedOutput()
	if err != nil || string(out) != "123.456.789-rc.2\n" {
		t.Fatalf("next: %q %v", out, err)
	}
}
