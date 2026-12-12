package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type backportFixture struct{ repo, origin, script, fix string }

func gitFixtureCommand(dir, program string, args ...string) *exec.Cmd {
	cmd := exec.Command(program, args...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_ALLOW_PROTOCOL=file", "GIT_TERMINAL_PROMPT=0"}
	return cmd
}

func localGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := gitFixtureCommand(dir, "git", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", args[0], err, out)
	}
	return strings.TrimSpace(string(out))
}
func backportFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}
func newBackportFixture(t *testing.T) backportFixture {
	t.Helper()
	dir := t.TempDir()
	script, err := filepath.Abs("../backport.sh")
	if err != nil {
		t.Fatal(err)
	}
	f := backportFixture{script: script, repo: filepath.Join(dir, "work"), origin: filepath.Join(dir, "origin.git")}
	localGit(t, dir, "init", "-q", "--bare", "-b", "main", f.origin)
	localGit(t, dir, "clone", "-q", f.origin, f.repo)
	localGit(t, f.repo, "config", "user.name", "test")
	localGit(t, f.repo, "config", "user.email", "noreply@example.test")
	if err := os.Mkdir(filepath.Join(f.repo, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	backportFile(t, f.repo, "scripts/quality-gate.sh", "echo gate-ran > gate.out\n")
	backportFile(t, f.repo, ".gitignore", "gate.out\n")
	backportFile(t, f.repo, "app.txt", "v1\n")
	localGit(t, f.repo, "add", "-A")
	localGit(t, f.repo, "commit", "-qm", "base")
	localGit(t, f.repo, "tag", "v1.4.0")
	backportFile(t, f.repo, "app.txt", "v1\npatch\n")
	localGit(t, f.repo, "commit", "-qam", "fix one")
	localGit(t, f.repo, "tag", "v1.4.1")
	backportFile(t, f.repo, "feature.txt", "new\n")
	localGit(t, f.repo, "add", "-A")
	localGit(t, f.repo, "commit", "-qm", "feature")
	backportFile(t, f.repo, "app.txt", "v1\npatch\nsecurity\n")
	localGit(t, f.repo, "commit", "-qam", "security fix")
	f.fix = localGit(t, f.repo, "rev-parse", "HEAD")
	localGit(t, f.repo, "push", "-q", "origin", "main", "--tags")
	return f
}
func (f backportFixture) run(t *testing.T, code int, want string, args ...string) {
	t.Helper()
	cmd := gitFixtureCommand(f.repo, "sh", append([]string{f.script}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	stream := stdout.String()
	if code != 0 {
		stream = stderr.String()
	}
	if cmd.ProcessState.ExitCode() != code || !strings.Contains(stream, want) {
		t.Fatalf("backport %v: %v, stdout %q stderr %q", args, err, stdout.String(), stderr.String())
	}
}
func TestBackportFixFromNewestFinalTag(t *testing.T) {
	f := newBackportFixture(t)
	f.run(t, 0, "opened release/1.4 from v1.4.1", "1.4", f.fix)
	if localGit(t, f.repo, "branch", "--show-current") != "release/1.4" || !strings.Contains(localGit(t, f.repo, "log", "-1", "--format=%B"), "(cherry picked from commit "+f.fix+")") {
		t.Fatal("wrong branch or missing source commit")
	}
	b, err := os.ReadFile(filepath.Join(f.repo, "app.txt"))
	if err != nil || string(b) != "v1\npatch\nsecurity\n" {
		t.Fatal("missing patch", err)
	}
	for _, name := range []string{"feature.txt", "gate.out"} {
		if _, err := os.Stat(filepath.Join(f.repo, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: expected absent, got %v", name, err)
		}
	}
	if out := localGit(t, f.origin, "for-each-ref", "--format=%(refname)", "refs/heads/release/1.4"); out != "" {
		t.Fatal("unexpected push", out)
	}
}
func TestBackportRejectsInvalidRequests(t *testing.T) {
	f := newBackportFixture(t)
	for _, line := range []string{"1", "1.4.2", "v1.4", "1..4", ".4"} {
		f.run(t, 2, "the line is", line, f.fix)
	}
	f.run(t, 2, "usage:", "1.4")
	f.run(t, 1, "no final v2.0.* tag", "2.0", f.fix)
	backportFile(t, f.repo, "app.txt", "dirty\n")
	f.run(t, 1, "working tree has changes", "1.4", f.fix)
}
