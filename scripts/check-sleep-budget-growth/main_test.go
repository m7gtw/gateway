package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fixture struct {
	dir, base string
	t         *testing.T
}

func newTree(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{dir: t.TempDir(), t: t}
	f.git("init", "-q", "-b", "main")
	f.git("config", "user.email", "test@example.invalid")
	f.git("config", "user.name", "test")
	f.commit(`{"a_test.go":2,"b_test.go":1}`, "base")
	f.base = f.git("rev-parse", "HEAD")
	f.git("update-ref", "refs/remotes/origin/main", f.base)
	f.git("checkout", "-q", "-b", "change")
	return f
}
func (f *fixture) git(args ...string) string {
	f.t.Helper()
	out, err := git(f.dir, args...)
	if err != nil {
		f.t.Fatalf("git %v: %v", args, err)
	}
	return out
}
func (f *fixture) write(body string) {
	f.t.Helper()
	path := filepath.Join(f.dir, budgetPath)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0644); err != nil {
		f.t.Fatal(err)
	}
}
func (f *fixture) commit(body, msg string) {
	f.write(body)
	f.git("add", "-A")
	f.git("commit", "-q", "--allow-empty", "-m", msg)
}
func (f *fixture) expect(env map[string]string, wantErr bool, contains string) {
	f.t.Helper()
	note, err := check(f.dir, func(key string) string { return env[key] })
	if err != nil {
		note = err.Error()
	}
	if (err != nil) != wantErr || !strings.Contains(note, contains) {
		f.t.Fatalf("got %q (%v), want error %t and text %q", note, err, wantErr, contains)
	}
}
func TestGrowth(t *testing.T) {
	for _, tc := range []struct {
		budget, reason string
		fail           bool
		want           string
	}{
		{`{"a_test.go":3}`, "more sleeps", true, "a_test.go 2 -> 3"},
		{`{"c_test.go":1}`, "new sleep", true, "c_test.go 0 -> 1"},
		{`{"a_test.go":1}`, "less", false, "not grown since"},
		{`{"a_test.go":3}`, "more sleeps\n\nSleep-Budget-Growth: a real clock is under test", false, "a real clock is under test): a_test.go 2 -> 3"},
	} {
		t.Run(tc.reason, func(t *testing.T) { f := newTree(t); f.commit(tc.budget, tc.reason); f.expect(nil, tc.fail, tc.want) })
	}
}
func TestUncommittedAndExplicitBase(t *testing.T) {
	f := newTree(t)
	f.write(`{"a_test.go":5}`)
	f.expect(nil, true, "raised since "+f.base[:12])
	f.commit(`{"a_test.go":3}`, "more sleeps")
	raised := f.git("rev-parse", "HEAD")
	f.expect(map[string]string{"GATEWAY_PARITY_BASE_REF": raised + "^"}, true, "raised since "+f.base[:12])
	f.commit(`{"a_test.go":3}`, "unrelated")
	f.expect(map[string]string{"GATEWAY_PARITY_BASE_REF": raised}, false, "not grown since "+raised[:12])
}
func TestMissingBase(t *testing.T) {
	f := newTree(t)
	f.git("update-ref", "-d", "refs/remotes/origin/main")
	for _, explicit := range []string{"", "unknown-ref"} {
		for _, ci := range []bool{false, true} {
			env := map[string]string{"GATEWAY_PARITY_BASE_REF": explicit}
			if ci {
				env["GITHUB_ACTIONS"] = "true"
			}
			if ci {
				f.expect(env, true, "no base commit")
			} else {
				f.expect(env, false, "sleep budget not compared")
			}
		}
	}
}
func TestNewBudget(t *testing.T) {
	f := newTree(t)
	f.git("rm", "-q", budgetPath)
	f.git("commit", "-qm", "no budget")
	bare := f.git("rev-parse", "HEAD")
	f.commit(`{"a_test.go":9}`, "budget again")
	f.expect(map[string]string{"GATEWAY_PARITY_BASE_REF": bare}, false, "absent at the base")
}
func TestMalformedBudget(t *testing.T) {
	f := newTree(t)
	for _, data := range []string{"null", `{"a_test.go":null}`, "[1]", `{"a_test.go":-1}`} {
		f.write(data)
		f.expect(nil, true, "unreadable")
	}
}

func TestNestedWorkingDirectory(t *testing.T) {
	f := newTree(t)
	module := filepath.Join(f.dir, "gateway")
	marker := filepath.Join(module, "scripts", "check-sleep-budget-growth", "main.go")
	if err := os.MkdirAll(filepath.Dir(marker), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("package main\n"), 0644); err != nil {
		t.Fatal(err)
	}
	docs := filepath.Join(module, "docs")
	if err := os.Mkdir(docs, 0755); err != nil {
		t.Fatal(err)
	}
	f.dir = module
	f.commit(`{"nested_test.go":1}`, "nested base")
	base := f.git("rev-parse", "HEAD")
	f.write(`{"nested_test.go":2}`)
	resolved, err := projectRoot(docs)
	if err != nil || resolved != module {
		t.Fatalf("resolved %q, want %q (%v)", resolved, module, err)
	}
	_, err = check(resolved, func(k string) string {
		if k == "GATEWAY_PARITY_BASE_REF" {
			return base
		}
		return ""
	})
	if err == nil || !strings.Contains(err.Error(), "nested_test.go 1 -> 2") {
		t.Fatalf("missed nested budget: %v", err)
	}
}

func TestRejectsBudgetOutsideCheckout(t *testing.T) {
	f := newTree(t)
	external := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(external, []byte(`{"a_test.go":0}`), 0600); err != nil {
		t.Fatal(err)
	}
	budget := filepath.Join(f.dir, budgetPath)
	if err := os.Remove(budget); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, budget); err != nil {
		t.Fatal(err)
	}
	f.expect(nil, true, "unreadable")
}
