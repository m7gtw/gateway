package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/scripts/internal/publicfiles"
)

const task = "T" + "316"
const child = task + ".001"

func TestPattern(t *testing.T) {
	for _, tc := range []struct {
		s    string
		want []string
	}{
		{"retry (" + task + ")", []string{task}}, {child + ": store", []string{child}}, {"feature/" + child + "/a", []string{child}},
		{task + " and " + "T" + "177", []string{task, "T" + "177"}}, {"fix_" + "t" + "316_001", []string{"t" + "316_001"}},
		{"TestRetry" + task + "Budget", []string{task}}, {"F-" + task + "-02", []string{"F-" + task + "-"}},
		{task + "x", []string{task}}, {child + "1", []string{task}}, {"T" + "１２３", []string{"T" + "１２３"}},
		{"A" + task, nil}, {"T" + "31", nil}, {task + "0", nil}, {"HTTP 503 after 300 ms", nil}, {"TLS 1.3 RFC 7231", nil},
	} {
		if got := publicfiles.TaskIDs(tc.s); !slices.Equal(got, tc.want) {
			t.Fatal(tc.s, got, tc.want)
		}
	}
}

func TestHistoryAndInputs(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...) // #nosec G204 -- fixed Git commands confined to an isolated fixture.
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@localhost", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@localhost"}
		data, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err, string(data))
		}
		return strings.TrimSpace(string(data))
	}
	git("init", "-q", "-b", "main")
	commit := func(message string) string {
		git("commit", "-q", "--allow-empty", "-m", message)
		return git("rev-parse", "HEAD")
	}
	base := commit("Initial commit")
	first := commit(task + ": Retry a stream")
	second := commit("Retry a stream\n\nPart of " + child + ".")
	clean := commit("Handle a clean change")
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "unrelated"))
	t.Setenv("GIT_INDEX_FILE", filepath.Join(t.TempDir(), "unrelated-index"))
	for _, tc := range []struct {
		args []string
		code int
		want []string
	}{
		{[]string{"--commits", base + ".." + clean}, 1, []string{first[:12] + ": message line 1: " + task, second[:12] + ": message line 3: " + child, "2 finding(s)"}},
		{[]string{"--commits", second + "..HEAD", "--branch", "fix/stream-retry", "--title", "Retry a stream"}, 0, []string{"1 commit(s), 1 branch name(s), 1 title(s)"}},
		{[]string{"--commits", "HEAD..HEAD"}, 0, []string{"0 commit(s)"}},
		{[]string{"--branch", task, "--branch", "clean", "--title", child}, 1, []string{"branch " + task + ": " + task, child, "2 finding(s)"}},
		{[]string{"--branch", "clean", "--branch", "second", "--title", "Retry", "--title", "Handle"}, 0, []string{"2 branch name(s), 2 title(s)"}},
		{nil, 2, []string{"nothing to check"}}, {[]string{"--branch", ""}, 2, []string{"no verdict"}},
		{[]string{"--title", " "}, 2, []string{"no verdict"}}, {[]string{"--commits=--all"}, 2, []string{"no verdict"}},
		{[]string{"--commits", " "}, 2, []string{"no verdict"}}, {[]string{"--commits", strings.Repeat("0", 40) + "..HEAD"}, 2, []string{"no verdict"}},
		{[]string{"--commits", "no-such-branch..HEAD"}, 2, []string{"no verdict"}},
	} {
		var log bytes.Buffer
		code := run(append([]string{"--root", dir}, tc.args...), &log, &log)
		if code != tc.code {
			t.Fatal(tc.args, code, log.String())
		}
		for _, want := range tc.want {
			if !strings.Contains(log.String(), want) {
				t.Fatal(tc.args, want, log.String())
			}
		}
	}
}
