package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type gitFixture struct {
	t        *testing.T
	top, dir string
}

func repo(t *testing.T, nested bool) *gitFixture {
	t.Helper()
	top := t.TempDir()
	dir := top
	if nested {
		dir = filepath.Join(top, "gateway")
	}
	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0755); err != nil {
		t.Fatal(err)
	}
	g := &gitFixture{t, top, dir}
	g.git("init", "-q", "-b", "main")
	g.git("config", "user.name", "fixture")
	g.git("config", "user.email", "fixture@example.invalid")
	g.git("config", "commit.gpgsign", "false")
	return g
}
func (g *gitFixture) git(args ...string) string {
	g.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = g.top
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
	b, err := cmd.CombinedOutput()
	if err != nil {
		g.t.Fatal(args, err, string(b))
	}
	return strings.TrimSpace(string(b))
}
func (g *gitFixture) write(s string) {
	g.t.Helper()
	if err := os.WriteFile(filepath.Join(g.dir, baselinePath), []byte(s), 0600); err != nil {
		g.t.Fatal(err)
	}
}
func (g *gitFixture) commit(msg string) string {
	g.t.Helper()
	g.git("add", "-A")
	g.git("commit", "-q", "--allow-empty", "-m", msg)
	return g.git("rev-parse", "HEAD")
}
func (g *gitFixture) check(env map[string]string) *ratchet {
	g.t.Helper()
	r := &ratchet{dir: g.dir}
	r.selectBase(func(k string) string { return env[k] })
	now, err := readBaseline(os.DirFS(g.dir))
	if err != nil {
		g.t.Fatal(err)
	}
	if err = r.compare(now); err != nil {
		r.failures = append(r.failures, err.Error())
	}
	return r
}
func contains(ss []string, text string) bool {
	return slices.ContainsFunc(ss, func(s string) bool { return strings.Contains(s, text) })
}

func TestBaselineHistory(t *testing.T) {
	const one = `{"api":["a"],"console":["a"]}`
	const two = `{"api":["a","b"],"console":["a"]}`
	for _, nested := range []bool{false, true} {
		g := repo(t, nested)
		g.write(one)
		base := g.commit("base")
		env := map[string]string{"GITHUB_ACTIONS": "true", "GATEWAY_PARITY_BASE_REF": base}
		g.write(two)
		g.commit("undocumented baseline growth")
		r := g.check(env)
		if len(r.failures) != 1 || !contains(r.failures, "'b' was added") {
			t.Fatal(nested, r)
		}
		g.git("commit", "-q", "--amend", "-m", "change\n\nParity-Baseline-Growth: new measurement")
		r = g.check(env)
		if len(r.failures) != 0 || !contains(r.notes, "new measurement): api b") {
			t.Fatal(r)
		}
		g.write(`{"api":["a","b","c"],"console":["a"]}`)
		g.commit("another line")
		r = g.check(env)
		if len(r.failures) != 1 || !contains(r.failures, "'c' was added") {
			t.Fatal(r)
		}
		g.write(one)
		g.commit("remove b and c")
		g.write(two)
		g.commit("reintroduce b")
		r = g.check(env)
		if len(r.failures) != 1 || !contains(r.failures, "'b' was added") {
			t.Fatal(r)
		}
		// A line present at the base must earn its trailer again after removal.
		g.write(`{}`)
		g.commit("remove all")
		g.write(one)
		g.commit("reintroduce base without a trailer")
		r = g.check(env)
		if len(r.failures) != 2 {
			t.Fatal(r)
		}
	}
}

func TestSourceOfBaseline(t *testing.T) {
	g := repo(t, false)
	g.write(`{}`)
	head := g.commit("base")
	for _, env := range []map[string]string{
		{"GITHUB_ACTIONS": "true"}, {"GATEWAY_PARITY_BASE_REF": "unresolvable"}, {"GATEWAY_PARITY_BASE_REF": head}, {"GATEWAY_PARITY_BASE_REF": "--show-toplevel"},
	} {
		if r := g.check(env); len(r.failures) != 1 {
			t.Fatal(env, r)
		}
	}
	if r := g.check(nil); len(r.failures) > 0 || !contains(r.notes, "no base") {
		t.Fatal(r)
	}
	g.git("tag", "v0.1.0")
	g.git("update-ref", "refs/remotes/origin/work", head)
	g.write(`{"api":["b"]}`)
	g.commit("add b")
	if r := g.check(map[string]string{"GITHUB_BASE_REF": "work"}); r.base != head || !contains(r.failures, "'b' was added") {
		t.Fatal(r)
	}
	g.git("update-ref", "refs/remotes/origin/main", "HEAD")
	for _, tag := range []bool{false, true} {
		if tag {
			g.git("tag", "v0.2.0")
		}
		r := g.check(map[string]string{"GITHUB_ACTIONS": "true"})
		if r.base != head || !contains(r.failures, "'b' was added") {
			t.Fatal(r)
		}
	}
}

func TestBaselineIntroducedAfterBase(t *testing.T) {
	g := repo(t, true)
	anchor := g.commit("prehistory")
	env := map[string]string{"GATEWAY_PARITY_BASE_REF": anchor}
	g.write(`{}`)
	intro := g.commit("add baseline")
	if r := g.check(env); len(r.failures) != 0 || !contains(r.notes, "new at HEAD") {
		t.Fatal(r)
	}
	g.write(`{"console":["b"]}`)
	g.commit("add b")
	r := g.check(env)
	if r.base != intro || !contains(r.failures, "'b' was added") || !contains(r.notes, "introduced it") {
		t.Fatal(r)
	}
	g.write("bad")
	bad := g.commit("invalid historical baseline")
	g.write(`{}`)
	g.commit("fix it")
	r = g.check(map[string]string{"GATEWAY_PARITY_BASE_REF": bad})
	if len(r.failures) == 0 {
		t.Fatal("invalid historical JSON accepted", r)
	}
}

func TestGitUnavailableAndWorkingTreeGrowth(t *testing.T) {
	dir := t.TempDir()
	g := gitFixture{t, dir, dir}
	if r := g.check(map[string]string{"GITHUB_ACTIONS": "true"}); !contains(r.failures, "cannot read HEAD") {
		t.Fatal(r)
	}
	if r := g.check(nil); !contains(r.notes, "no git history") {
		t.Fatal(r)
	}
	repo := repo(t, false)
	repo.write(`{}`)
	head := repo.commit("base")
	repo.commit("unrelated")
	repo.write(`{"api":["a"]}`)
	r := repo.check(map[string]string{"GATEWAY_PARITY_BASE_REF": head})
	if !contains(r.failures, "'a' was added") {
		t.Fatal(r)
	}
}
