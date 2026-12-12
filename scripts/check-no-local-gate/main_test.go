package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRules(t *testing.T) {
	for _, tc := range []struct{ name, body, rule string }{
		{"guide", "sandbox.py --tree x gate", "launcher-gate"},
		{"guide", "python3 -I -S \"$main/scripts/sandbox.py\" gate --tree here", "launcher-gate"},
		{"guide", "sandbox --mode local", "gate-mode"},
		{"guide", "x --mode=pre", "gate-mode"},
		{"guide", "scripts/quality-gate.sh changed", "local-gate"},
		{"guide", "quality-gate.sh fast", "local-gate"},
		{"guide", "quality-gate.sh\u00a0local", "local-gate"},
		{"guide", "quality-gate.sh localé", ""},
		{"guide", "quality-gate.sh\u2028local", ""},
		{"guide", "quality-gate.sh\rlocal", ""},
		{"guide", "git config core.hooksPath .githooks", "git-hook"},
		{".githooks/pre-commit", "", "git-hook"},
		{"guide", "quality-gate.sh public-release", ""},
		{"guide", "sandbox.py run -- go test ./...", ""},
		{"guide", "\x00quality-gate.sh local", ""},
		{".github/workflows/job.yml", "quality-gate.sh fast", ""},
	} {
		t.Run(tc.name+"/"+tc.body, func(t *testing.T) {
			root, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			if err := root.MkdirAll(".github/workflows", 0700); err != nil {
				t.Fatal(err)
			}
			if err := root.MkdirAll(".githooks", 0700); err != nil {
				t.Fatal(err)
			}
			if err := root.WriteFile(tc.name, []byte(tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			n, err := scanFile(root, tc.name, &out)
			if err != nil || (tc.rule == "" && n != 0) || (tc.rule != "" && (n != 1 || !strings.Contains(out.String(), tc.rule))) {
				t.Fatalf("n=%d err=%v output=%q", n, err, out.String())
			}
		})
	}
}
func TestTrackedInventory(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %s: %v", b, err)
		}
	}
	git("init", "--quiet")
	for name, contents := range map[string]string{".gitignore": "ignored\n", "ignored": "quality-gate.sh local", "loose": "sandbox.py gate", "guide": "use the CI"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("add", ".gitignore", "guide")
	if err := check(dir, io.Discard); err != nil {
		t.Fatal(err)
	}
	git("add", "loose")
	var out bytes.Buffer
	if err := check(dir, &out); err == nil || !strings.Contains(out.String(), "loose:1: launcher-gate") {
		t.Fatal(out.String(), err)
	}
}
