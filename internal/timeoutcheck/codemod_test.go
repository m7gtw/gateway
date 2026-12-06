package timeoutcheck

import (
	"bytes"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// codemodTree copies testdata/codemod into a temporary module.
func codemodTree(t *testing.T) string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir("testdata/codemod", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel("testdata/codemod", path)
		files[filepath.ToSlash(rel)] = string(raw)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return writeTree(t, files)
}

func TestCodemodRewritesOnlyProvenAdminSteps(t *testing.T) {
	root := codemodTree(t)
	result, err := Codemod(root, DefaultCodemod)
	if err != nil {
		t.Fatal(err)
	}
	var rewritten []string
	for _, r := range result.Rewrites {
		rewritten = append(rewritten, r.Function+" -> "+r.After)
	}
	sort.Strings(rewritten)
	want := []string{
		"Server.getThing -> s.adminStoreContext(withActor(r.Context(), \"admin\"), 3*time.Second)",
		"Server.listThings -> s.adminStoreContext(r.Context(), 5*time.Second)",
		"Server.putThing -> s.adminStoreContext(r.Context(), 3*time.Second)",
		"module.deleteThing -> m.AdminStoreContext(r.Context(), 5*time.Second)",
		"module.listThings -> m.h.AdminStoreContext(r.Context(), 5*time.Second)",
	}
	if strings.Join(rewritten, "\n") != strings.Join(want, "\n") {
		t.Fatalf("rewritten:\n%s\nwant:\n%s", strings.Join(rewritten, "\n"), strings.Join(want, "\n"))
	}
	refused := map[string]string{}
	for _, r := range result.Refusals {
		refused[r.File+" "+r.Function] = r.Reason
	}
	wantRefused := map[string]string{
		"internal/gateway/refused.go Server.createThing":         "registered outside /api/admin/",
		"internal/gateway/refused.go Server.both":                "registered outside /api/admin/",
		"internal/gateway/refused.go Server.askProvider":         "the context reaches a call that is not the store",
		"internal/gateway/refused.go Server.configured":          "the duration is not a constant",
		"internal/gateway/refused.go Server.refresh":             "the context reaches a call that is not the store",
		"internal/gateway/refused.go Server.plainAssign":         "not a ctx, cancel := statement",
		"internal/gateway/refused.go Server.annotated":           "an annotated exception",
		"internal/gateway/refused.go Server.noStore":             "no store call uses the context",
		"internal/gateway/refused.go Server.unregistered":        "not registered as a route handler",
		"internal/gateway/refused.go Server.helperTakingRequest": "not the request context of an HTTP handler",
		"ee/plain/plain.go module.listThings":                    "the helper is not available",
	}
	if len(refused) != len(wantRefused) {
		t.Errorf("refused %v, want %v", refused, wantRefused)
	}
	for site, reason := range wantRefused {
		if refused[site] != reason {
			t.Errorf("%s: refused for %q, want %q", site, refused[site], reason)
		}
	}
	for name, after := range result.After {
		if _, err := parser.ParseFile(token.NewFileSet(), name, after, parser.SkipObjectResolution); err != nil {
			t.Fatalf("%s: the rewrite does not parse: %v", name, err)
		}
		if formatted, err := format.Source(after); err != nil || !bytes.Equal(formatted, after) {
			t.Fatalf("%s: the rewrite is not gofmt-clean", name)
		}
	}
	list := string(result.After["internal/gateway/admin_list.go"])
	if strings.Contains(list, `"context"`) || !strings.Contains(list, "ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)") {
		t.Fatalf("admin_list.go: the unused context import must go and the call be rewritten:\n%s", list)
	}
	if kept := string(result.After["internal/gateway/admin.go"]); !strings.Contains(kept, `"context"`) {
		t.Fatal("admin.go still uses context.Context: its import must stay")
	}
	if _, touched := result.After["internal/gateway/refused.go"]; touched {
		t.Fatal("a file with only refused sites must not change")
	}
	diff := UnifiedDiff("internal/gateway/admin_list.go", result.Before["internal/gateway/admin_list.go"], result.After["internal/gateway/admin_list.go"])
	for _, line := range []string{
		"--- a/internal/gateway/admin_list.go",
		"-\t\"context\"",
		"-\tctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)",
		"+\tctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)",
	} {
		if !strings.Contains(diff, line+"\n") {
			t.Fatalf("the diff lacks %q:\n%s", line, diff)
		}
	}
}

func TestCodemodIsIdempotentAndShrinksTheBaseline(t *testing.T) {
	root := codemodTree(t)
	before, err := Tree(root)
	if err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	if code := RunCodemod(root, CodemodOptions{Helper: DefaultCodemod.Helper, EEHelper: DefaultCodemod.EEHelper, Apply: true}, &out, &errs); code != 0 {
		t.Fatal(errs.String())
	}
	if !strings.Contains(out.String(), "5 sites rewritten in 4 files, 11 refused") {
		t.Fatalf("summary: %s", out.String())
	}
	snapshot := func() map[string]string {
		files := map[string]string{}
		_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && !entry.IsDir() {
				raw, _ := os.ReadFile(path)
				files[path] = string(raw)
			}
			return nil
		})
		return files
	}
	first := snapshot()
	again, err := Codemod(root, DefaultCodemod)
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Rewrites) != 0 || len(again.After) != 0 || len(again.Refusals) != 11 {
		t.Fatalf("a second run must change nothing: %d rewrites, %d refusals", len(again.Rewrites), len(again.Refusals))
	}
	out.Reset()
	if code := RunCodemod(root, CodemodOptions{Helper: DefaultCodemod.Helper, EEHelper: DefaultCodemod.EEHelper, Apply: true}, &out, &errs); code != 0 {
		t.Fatal(errs.String())
	}
	second := snapshot()
	for path, src := range first {
		if second[path] != src {
			t.Fatalf("%s changed on the second run", path)
		}
	}
	after, err := Tree(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(before)-len(after) != 5 {
		t.Fatalf("the rewrite must remove exactly its 5 findings: %d before, %d after", len(before), len(after))
	}
}

func TestCodemodFollowsTheHelperNames(t *testing.T) {
	root := codemodTree(t)
	// A helper the server does not declare yet (before the change adding
	// it lands) refuses every gateway site instead of breaking the build.
	result, err := Codemod(root, CodemodOptions{Helper: "consoleStoreContext", EEHelper: "ConsoleStoreContext"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Rewrites) != 0 {
		t.Fatalf("no site may use a helper that does not exist: %v", result.Rewrites)
	}
	unavailable := 0
	for _, r := range result.Refusals {
		if r.Reason == "the helper is not available" {
			unavailable++
		}
	}
	if unavailable != 6 {
		t.Fatalf("the five provable sites and the plain host must wait for the helper, got %d: %v", unavailable, result.Refusals)
	}
	// Once the server declares it, the flag is all it takes.
	server := filepath.Join(root, "internal/gateway/server.go")
	raw, _ := os.ReadFile(server)
	if err := os.WriteFile(server, bytes.ReplaceAll(raw, []byte("func (s *Server) adminStoreContext("), []byte("func (s *Server) consoleStoreContext(")), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err = Codemod(root, CodemodOptions{Helper: "consoleStoreContext", EEHelper: DefaultCodemod.EEHelper})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Rewrites) != 5 || !strings.Contains(string(result.After["internal/gateway/admin_list.go"]), "s.consoleStoreContext(r.Context(), 5*time.Second)") {
		t.Fatalf("the renamed helper: %v", result.Rewrites)
	}
	if _, err := Codemod(root, CodemodOptions{}); err == nil {
		t.Fatal("empty helper names must be refused")
	}
}

func TestUnifiedDiff(t *testing.T) {
	got := UnifiedDiff("f.go", []byte("a\nb\nc\nd\n"), []byte("a\nB\nc\n"))
	want := "--- a/f.go\n+++ b/f.go\n@@ -2 +2 @@\n-b\n+B\n@@ -4 +3,0 @@\n-d\n"
	if got != want {
		t.Fatalf("diff:\n%s\nwant:\n%s", got, want)
	}
	if got := UnifiedDiff("f.go", []byte("a\n"), []byte("a\n")); got != "--- a/f.go\n+++ b/f.go\n" {
		t.Fatalf("no change: %q", got)
	}
}
