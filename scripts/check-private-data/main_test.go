package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/scripts/internal/publicfiles"
)

const literal = "zz-private-" + "project-42"
const home = "/" + "Users/alice/projects"

func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, s := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
func result(dir string, env map[string]string, args ...string) (int, string) {
	var out bytes.Buffer
	status := run(append([]string{"--root", dir}, args...), func(k string) string { return env[k] }, &out, &out)
	return status, out.String()
}
func TestGenericShapes(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{home + "/repo", "home-path-macos"}, {"/" + "home/alice/.env", "home-path-linux"}, {"/" + "private/tmp/run", "machine-temp-dir"}, {"/" + "private/var/folders/x/T/run", "machine-temp-dir"},
		{"https://claude" + ".ai/artifact/abc", "private-claude-link"}, {"HOME" + "-900", "lab-ticket"}, {"the home" + "lab tunnel", "private-lab"}, {"alice" + "@gmail.com", "personal-mail"},
		{"arn:aws:iam::" + "987654321098" + ":role/x", "aws-account"}, {"account_id: 123456789012; account_id: " + "987654321098", "aws-account"},
		{"arn:aws:iam::123456789012:role/x", ""}, {"account_id: 111122223333", ""}, {"/home/node/app", ""}, {"/home/runner/work", ""}, {"/Users/Shared/data", ""}, {"contact@m7gtw.com", ""}, {"/" + "private/var/run/mDNSResponder", ""},
	} {
		hits, err := findings(tc.text, genericRules())
		if err != nil || tc.want == "" && len(hits) > 0 || tc.want != "" && !slices.Contains(hits, tc.want) {
			t.Fatalf("category %q, hits %q, error %v", tc.want, hits, err)
		}
	}
}
func TestFilesAllowancesAndOutput(t *testing.T) {
	root := tree(t, map[string]string{"a.go": "secret " + literal, "b.md": home + "\n" + home + " allowed\n", "records.md": literal, "bin/" + literal + ".png": "\x00PNG", "safe": "ok", allowedPath: "records.md\nb.md allowed$\n"})
	code, report := result(root, map[string]string{"PRIVATE_DATA_VALUES": literal})
	if code != 1 {
		t.Fatal(code, report)
	}
	for _, s := range []string{"a.go:1: private value #1", "b.md:1: home-path-macos", "file name: private value #1", "3 finding(s)"} {
		if !strings.Contains(report, s) {
			t.Fatal(report)
		}
	}
	for _, s := range []string{literal, "alice", "records.md", "b.md:2"} {
		if strings.Contains(report, s) {
			t.Fatal("unredacted output")
		}
	}
	code, report = result(root, nil)
	if code != 1 || !strings.Contains(report, "only the generic shapes") || strings.Contains(report, "private value #1") {
		t.Fatal(code, report)
	}
	code, report = result(tree(t, map[string]string{"a.go": "package a"}), map[string]string{"CI": "true", "PRIVATE_DATA_VALUES": literal})
	if code != 0 || !strings.Contains(report, "1 private values") {
		t.Fatal(code, report)
	}
}
func TestConfigAndFileFormats(t *testing.T) {
	root := tree(t, map[string]string{"notes.txt": "caf\xe9 " + home + "/repo", "big.txt": strings.Repeat(strings.Repeat("x", 99)+"\n", 95<<10) + "bob" + "@gmail.com\n", "m.wasm": "\x00asm\xff" + literal + "\x00", "noise.png": "\x00PNG\x01\x02"})
	for _, vars := range []map[string]string{{"CI": "1"}, {"GITHUB_ACTIONS": "true"}, {"CI": "true", "PRIVATE_DATA_VALUES": "# comment"}} {
		code, msg := result(root, vars)
		if code != 2 || !strings.Contains(msg, "required") {
			t.Fatal(code, msg)
		}
	}
	if code, _ := result(root, nil, "--require-list"); code != 2 {
		t.Fatal(code)
	}
	file := filepath.Join(t.TempDir(), "private-list")
	if err := os.WriteFile(file, []byte("# test\n"+literal+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	code, msg := result(root, map[string]string{"PRIVATE_DATA_FILE": file, "PRIVATE_DATA_VALUES": "ignored"})
	if code != 1 {
		t.Fatal(code, msg)
	}
	for _, s := range []string{"notes.txt:1: home-path-macos", "big.txt:97281: personal-mail", "m.wasm:1: private value #1"} {
		if !strings.Contains(msg, s) {
			t.Fatal(msg)
		}
	}
	if strings.Contains(msg, "noise.png") || strings.Contains(msg, literal) {
		t.Fatal("unexpected diagnostic")
	}
	code, msg = result(root, map[string]string{"CI": "true", "PRIVATE_DATA_VALUES": "(" + literal})
	if code != 2 || strings.Contains(msg, literal) {
		t.Fatal("private regular expression leaked or accepted")
	}
}
func TestOwnFiles(t *testing.T) {
	rules := genericRules()
	for _, f := range []string{"patterns.go", "main.go", "main_test.go", "commits.go"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, l := range publicfiles.Lines(string(b)) {
			hits, err := findings(l, rules)
			if err != nil || len(hits) > 0 {
				t.Fatal(f, i+1, hits, err)
			}
		}
	}
}
func history(t *testing.T, name, email, cname, cmail, message string) string {
	t.Helper()
	root := tree(t, map[string]string{"a": "ok"})
	env := []string{"GIT_AUTHOR_NAME=" + name, "GIT_AUTHOR_EMAIL=" + email, "GIT_COMMITTER_NAME=" + cname, "GIT_COMMITTER_EMAIL=" + cmail, "GIT_AUTHOR_DATE=2000-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z"}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "--", "a"}, {"-c", "commit.gpgsign=false", "-c", "core.hooksPath=" + os.DevNull, "commit", "-q", "-m", message}} {
		cmd := publicfiles.Git(root, args...)
		cmd.Env = append(cmd.Env, env...)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("fixture Git setup: %v %s", err, b)
		}
	}
	return root
}
func TestCommits(t *testing.T) {
	const addr = "noreply@m7gtw.com"
	const bot = "49699333+dependabot[bot]@users.noreply.github.com"
	for _, tc := range []struct {
		n, e, cn, ce string
		want         []string
	}{
		{"m7gtw", addr, "m7gtw", addr, nil}, {"dependabot[bot]", bot, "GitHub", "noreply@github.com", nil}, {"Alice Example", bot, "m7gtw", addr, []string{"author name and address"}},
		{"GitHub", "noreply@github.com", "GitHub", "noreply@github.com", []string{"author name and address"}}, {"m7gtw", "alice@example.org", "m7gtw", addr, []string{"author name and address"}},
		{"Alice Example", addr, "Alice Example", addr, []string{"author name and address", "committer name and address"}}, {literal, addr, "m7gtw", addr, []string{"author identity: private value #1"}},
	} {
		r := history(t, tc.n, tc.e, tc.cn, tc.ce, "ok")
		code, report := result(r, map[string]string{"PRIVATE_DATA_VALUES": literal}, "--commits", "HEAD")
		if (code != 0) != (len(tc.want) != 0) {
			t.Fatal(code, report)
		}
		for _, w := range tc.want {
			if !strings.Contains(report, w) {
				t.Fatal(report)
			}
		}
		if strings.Contains(report, literal) || strings.Contains(report, "Alice") || strings.Contains(report, "alice@example.org") {
			t.Fatal("private identity disclosed")
		}
	}
	r := history(t, "m7gtw", addr, "m7gtw", addr, "first\n\nmarkers \x1e\x1f\n"+literal)
	code, msg := result(r, map[string]string{"PRIVATE_DATA_VALUES": literal}, "--commits", "HEAD")
	if code != 1 || !strings.Contains(msg, "message line 5: private value #1") || strings.Contains(msg, literal) {
		t.Fatal(code, msg)
	}
	if code, msg := result(r, map[string]string{"PRIVATE_DATA_VALUES": literal}, "--commits", "--all"); code != 1 || !strings.Contains(msg, "cannot inspect") {
		t.Fatal(code, msg)
	}
}
func TestExternalGitEnvironment(t *testing.T) {
	external := t.TempDir()
	t.Setenv("GIT_DIR", external)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(external, "index"))
	t.Setenv("GIT_WORK_TREE", external)
	root := history(t, "m7gtw", "noreply@m7gtw.com", "m7gtw", "noreply@m7gtw.com", "ok")
	if code, out := result(root, map[string]string{"PRIVATE_DATA_VALUES": literal}, "--commits", "HEAD"); code != 0 {
		t.Fatal(code, out)
	}
	if files, err := os.ReadDir(external); err != nil || len(files) != 0 {
		t.Fatal("external Git path touched")
	}
}
func TestBoundedPrivateMatcher(t *testing.T) {
	p, err := privateRules(`^(a+)+$`)
	if err != nil {
		t.Fatal(err)
	}
	p[0].re.MatchTimeout = time.Millisecond
	_, err = findings(strings.Repeat("a", 64)+"!", p)
	if err == nil {
		t.Fatal("expected bounded error")
	}
	if strings.Contains(fmt.Sprint(err), "aaa") {
		t.Fatal("private text leaked")
	}
}

func TestExportNeverInheritsAnUnrelatedCheckoutPolicy(t *testing.T) {
	export := tree(t, map[string]string{"evidence.log": literal})
	unrelated := tree(t, map[string]string{".git": "gitdir: unrelated", allowedPath: "evidence.log\n"})
	t.Chdir(unrelated)
	vars := map[string]string{"PRIVATE_DATA_VALUES": literal}
	code, msg := result(export, vars)
	if code != 1 || !strings.Contains(msg, "evidence.log:1: private value #1") {
		t.Fatal(code, msg)
	}
	code, msg = result(export, vars, "--policy-root", unrelated)
	if code != 0 {
		t.Fatal(code, msg)
	}
}

func TestGenericUnicodeBoundaries(t *testing.T) {
	rules := genericRules()
	for _, tc := range []struct{ s, want string }{
		{"\u0301HOME" + "-42", "lab-ticket"}, {"HOME" + "-42\u203f", "lab-ticket"}, {"ⅫHOME" + "-42", ""},
		{"home" + "lab\u200c", "private-lab"}, {"home" + "labⅫ", ""}, {"claude" + ".aı/chat", "private-claude-link"},
		{"x" + "@gmaıl.com", "personal-mail"}, {"arn:awſ:iam::" + "987654321098" + ":role/x", "aws-account"},
	} {
		hits, err := findings(tc.s, rules)
		if err != nil || tc.want != "" && !slices.Contains(hits, tc.want) || tc.want == "" && len(hits) != 0 {
			t.Fatal(tc.want, hits, err)
		}
	}
}
