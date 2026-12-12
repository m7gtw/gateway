//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"
)

// The child exits before it can clean up. Its lock must be available on
// the very next attempt, even if it left temporary recovery data behind.
func TestKilledGeneratorReleasesDirectoryLock(t *testing.T) {
	const key = "M7GTW_TEST_GENERATOR_LOCK_DIR"
	if dir := os.Getenv(key); dir != "" {
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		release, err := lockEE(root)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if _, err := os.Stdout.Write([]byte("L")); err != nil {
			t.Fatal(err)
		}
		_, err = io.Copy(io.Discard, os.Stdin)
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir("ee", 0700); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestKilledGeneratorReleasesDirectoryLock$")
	cmd.Env = append(os.Environ(), key+"="+dir)
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var ready [1]byte
	if _, err := io.ReadFull(out, ready[:]); err != nil || ready[0] != 'L' {
		cancel()
		_ = cmd.Wait()
		t.Fatal("child could not take the generator lock", err)
	}
	if err := cmd.Process.Kill(); err != nil {
		cancel()
		_ = cmd.Wait()
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("child survived forced exit")
	}
	release, err := lockEE(root)
	if err != nil {
		t.Fatal("child left a permanent lock", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
}
