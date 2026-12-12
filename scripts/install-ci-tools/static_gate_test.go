package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestRejectedStaticcheckStopsBeforeAnalysis(t *testing.T) {
	root := t.TempDir()
	script, err := os.ReadFile("../ci/static.sh")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "static.sh"), script, 0600); err != nil {
		t.Fatal(err)
	}
	// Run the actual job's control flow. Only the verifier and the services
	// from lib.sh are replaced. The analysis must never be invoked.
	lib := `set -eu
tools=.
ci_go_toolchain() { :; }
ci_console() { :; }
try() { "$@" || true; }
ci_verdict() { :; }
`
	if err := os.WriteFile(filepath.Join(root, "lib.sh"), []byte(lib), 0600); err != nil {
		t.Fatal(err)
	}
	probe := `#!/bin/sh
case "$1" in
  scripts/check-security-inputs.py) exit 1 ;;
  *) touch analysis-ran; exit 0 ;;
esac
`
	if err := os.WriteFile(filepath.Join(root, "python3"), []byte(probe), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "static.sh", "deprecated")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "PATH="+root+":"+os.Getenv("PATH"))
	if err := cmd.Run(); err == nil {
		t.Fatal("a rejected scanner passed the job")
	}
	if _, err := os.Stat(filepath.Join(root, "analysis-ran")); !os.IsNotExist(err) {
		t.Fatal("an unverified scanner was invoked", err)
	}
}
