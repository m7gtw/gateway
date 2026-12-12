package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise the workflow's real ancestry step with a release line whose
// required jobs have diverged from main and an unrelated unintegrated commit.
func TestPreflightChecksOutTheProtectedCandidate(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("the preflight runs on Ubuntu with bash")
	}
	raw, err := os.ReadFile("../../.github/workflows/release-preflight.yml")
	if err != nil {
		t.Fatal(err)
	}
	_, script, ok := strings.Cut(string(raw), "        run: |\n")
	if !ok {
		t.Fatal("missing ancestry step")
	}
	script, _, ok = strings.Cut(script, "      - uses: actions/setup-go@")
	if !ok {
		t.Fatal("expected checkout before Go setup")
	}
	dir := t.TempDir()
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=gateway", "GIT_COMMITTER_NAME=gateway", "GIT_AUTHOR_EMAIL=test@example.invalid", "GIT_COMMITTER_EMAIL=test@example.invalid"}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %s: %v", args[0], out, err)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	if err := os.Mkdir(filepath.Join(dir, "release"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "release/next-version"), []byte("1.2.3\n"), 0600); err != nil {
		t.Fatal(err)
	}
	inventory := filepath.Join(dir, "required-jobs")
	commit := func(value string) string {
		t.Helper()
		if err := os.WriteFile(inventory, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		git("add", ".")
		git("commit", "-qm", "Update job inventory")
		return git("rev-parse", "HEAD")
	}
	base := commit("shared")
	latest := commit("main policy")
	git("update-ref", "refs/remotes/origin/main", latest)
	git("switch", "--detach", base)
	candidate := commit("maintenance policy")
	git("update-ref", "refs/remotes/origin/release/1.2", candidate)
	other := commit("unintegrated policy")
	check := func(sha string, allowed bool) {
		t.Helper()
		git("switch", "--detach", latest)
		dest := filepath.Join(t.TempDir(), "outputs")
		cmd := exec.Command("bash", "-c", script)
		cmd.Dir = dir
		cmd.Env = append(env, "SHA="+sha, "GITHUB_OUTPUT="+dest)
		out, err := cmd.CombinedOutput()
		if (err == nil) != allowed {
			t.Fatalf("preflight for %s: %s, %v", sha, out, err)
		}
		if !allowed {
			if git("rev-parse", "HEAD") != latest {
				t.Fatal("checked out an unintegrated commit")
			}
			return
		}
		got, err := os.ReadFile(dest)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "branches=release/1.2\nparent="+base+"\n" || git("rev-parse", "HEAD") != candidate {
			t.Fatalf("wrong protected range: %s", got)
		}
		policy, err := os.ReadFile(inventory)
		if err != nil || string(policy) != "maintenance policy" {
			t.Fatal("preflight loaded main's job policy", err)
		}
	}
	check(candidate, true)
	// An older maintenance tag reads its own legacy evidence implementation.
	// The integrated-push check can then use trusted main if the line predates it.
	_, verify, ok := strings.Cut(string(raw), "      - name: Verify candidate and integrated push without publishing")
	if !ok {
		t.Fatal("missing preflight verification")
	}
	_, verify, ok = strings.Cut(verify, "        run: |\n")
	if !ok {
		t.Fatal("missing verification script")
	}
	bin := t.TempDir()
	for _, tool := range []string{"go", "python3"} {
		text := "#!/bin/sh\nset -eu\nprintf '%s %s %s\\n' \"$(git rev-parse HEAD)\" \"${0##*/}\" \"$*\" >> \"$TRACE\"\n"
		if err := os.WriteFile(filepath.Join(bin, tool), []byte(text), 0700); err != nil {
			t.Fatal(err)
		}
	}
	trace := filepath.Join(t.TempDir(), "commands")
	cmd := exec.Command("bash", "-c", verify)
	cmd.Dir = dir
	cmd.Env = append(env, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "SHA="+candidate, "PARENT="+base, "TRUSTED_SHA="+latest,
		"BRANCHES=release/1.2", "REPO=example/gateway", "TRACE="+trace, "GITHUB_STEP_SUMMARY="+filepath.Join(t.TempDir(), "summary"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("legacy verification: %s: %v", out, err)
	}
	commands, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(commands), candidate+" python3 -I ") || !strings.Contains(string(commands), latest+" go run ./scripts/check-integrated-ci --repository example/gateway --sha "+candidate+" --branches release/1.2") {
		t.Fatalf("unexpected preflight commands: %s", commands)
	}
	check(other, false)
	check("HEAD", false)
}
