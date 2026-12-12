package main

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/scripts/internal/privacy"
	"github.com/m7gtw/gateway/scripts/internal/publicfiles"
)

const synthetic = "name zzproduct\nallow kept.md zzproduct-integration\n"

func checkout(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for k, v := range files {
		f := filepath.Join(root, k)
		if err := os.MkdirAll(filepath.Dir(f), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(v), 0600); err != nil {
			t.Fatal(err)
		}
	}
	c := publicfiles.Git(root, "init", "-q")
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	return root
}
func result(dir string, vars map[string]string, more ...string) (int, string) {
	var out bytes.Buffer
	status := run(append([]string{"--root", dir}, more...), func(k string) string { return vars[k] }, &out, &out)
	return status, out.String()
}
func TestNeutralNames(t *testing.T) {
	root := checkout(t, map[string]string{"a.go": "// like ZZPRODUCT here\n", "kept.md": "the zzproduct-integration sink\n", "bench/deep/page.md": "zzproduct", pathsFile: "bench/* # reviewed\n", "other/zzproduct.png": "\x00PNG"})
	for _, ci := range []string{"", "true"} {
		status, msg := result(root, map[string]string{"CI": ci, "NEUTRAL_NAMES_LIST": synthetic})
		if status != 1 || !strings.Contains(msg, "a.go:1") || strings.Contains(msg, "kept.md") || strings.Contains(msg, "page.md") || !strings.Contains(msg, "2 occurrence(s)") {
			t.Fatal(status, msg)
		}
		if ci != "" && strings.Contains(strings.ToLower(msg), "zzproduct") {
			t.Fatal("CI disclosed the name")
		}
	}
}
func TestBinaryLatin1AndLargeInputs(t *testing.T) {
	root := checkout(t, map[string]string{"notes.txt": "caf\xe9 ZZProduct", "big.txt": strings.Repeat(strings.Repeat("x", 99)+"\n", 95<<10) + "zzproduct\n", "m.wasm": "\x00asm\xff like zzproduct\x00", "noise.png": "\x00zzprod\x00"})
	status, msg := result(root, map[string]string{"NEUTRAL_NAMES_LIST": synthetic})
	if status != 1 || !strings.Contains(msg, "big.txt:97281") || !strings.Contains(msg, "notes.txt:1") || !strings.Contains(msg, "m.wasm:1") || strings.Contains(msg, "noise.png") {
		t.Fatal(status, msg)
	}
}
func TestPrivateRulesAndPrecedence(t *testing.T) {
	root := checkout(t, map[string]string{"a": "keptprefixzz keptprefixzz\n!"})
	for _, env := range []map[string]string{{"CI": "1"}, {"GITHUB_ACTIONS": "true"}} {
		if status, _ := result(root, env); status != 2 {
			t.Fatal(status)
		}
	}
	if status, msg := result(root, nil); status != 0 || !strings.Contains(msg, "SKIP") {
		t.Fatal(status, msg)
	}
	if status, _ := result(root, nil, "--require-list"); status != 2 {
		t.Fatal(status)
	}
	name := filepath.Join(t.TempDir(), "list")
	if err := os.WriteFile(name, []byte("name (?<=prefix)(?P<custom>zz)(?= )\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if status, msg := result(root, map[string]string{"NEUTRAL_NAMES_FILE": name, "NEUTRAL_NAMES_LIST": "name other"}); status != 1 || !strings.Contains(msg, "a:1") {
		t.Fatal(status, msg)
	}
	if status, msg := result(root, map[string]string{"NEUTRAL_NAMES_LIST": "name (zzsecret"}); status != 1 || strings.Contains(msg, "zzsecret") {
		t.Fatal(status, msg)
	}
}
func TestPrivatePatternSyntaxAndBudget(t *testing.T) {
	p, err := compileRules(`name ^(?P<part>é)_(?P=part)\Z`, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]bool{"É_é": true, "è_é": false, "É_é\n": false} {
		got, err := privacy.Match(p.names, text)
		if err != nil || got != want {
			t.Fatal(text, got, err)
		}
	}
	// A costly, trusted private rule must fail closed on unusual file text.
	p, err = compileRules(`name ^(a+)+$`, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if yes, err := privacy.Match(p.names, strings.Repeat("a", 64)+"!"); yes || err == nil {
		t.Fatal(yes, err)
	}
}

var requirePrivate = flag.Bool("require-private-list", false, "require the real policy for its private contract test")

func TestProtectedListContract(t *testing.T) {
	list, source, err := privacy.ReadList(os.Getenv, "NEUTRAL_NAMES_FILE", "NEUTRAL_NAMES_LIST")
	if err != nil {
		t.Fatal(err)
	}
	if source == "" {
		if *requirePrivate {
			t.Fatal("private list required under CI")
		}
		t.Skip("no private list")
	}
	p, err := compileRules(list, 250*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	plain := []string{"A single API run per target.", "One API run per target, at one dataset instant.", "Use one API key per team.", "one API for every app", "the new API surface"}
	for i, s := range plain {
		if yes, err := privacy.Match(p.names, s); err != nil || yes {
			t.Fatalf("plain-language example %d failed", i+1)
		}
	}
	one, newName := "One"+" API", "new"+"-api"
	for i, s := range []string{one + " / " + newName, one + " (" + newName + ")", "one" + "-api", "One" + "API", newName} {
		if yes, err := privacy.Match(p.names, s); err != nil || !yes {
			t.Fatalf("product spelling %d was missed", i+1)
		}
	}
}

func TestEmptyPrivateRuleRejected(t *testing.T) {
	for _, line := range []string{"name", "allow kept.md", "allow"} {
		if _, err := compileRules(synthetic+line+"\n", time.Second); err == nil {
			t.Fatal("empty rule accepted")
		}
	}
}
