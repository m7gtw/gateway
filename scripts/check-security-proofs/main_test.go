package main

import (
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

const mark = "\x60"

func fixture() fstest.MapFS {
	refs := mark + "TestAlpha" + mark + " " + mark + "web/tests/safe.test.mjs" + mark
	var page strings.Builder
	for _, name := range risks {
		page.WriteString("## " + name + "\n\n" + refs + "\n**Stays with you.**\n")
	}
	return fstest.MapFS{
		"internal/a/a_test.go":           {Data: []byte("package a\nfunc TestAlpha(t *testing.T) {}\nfunc TestBeta(t *testing.T) {}\n")},
		"web/node_modules/pkg/b_test.go": {Data: []byte("package b\nfunc TestElsewhere(t *testing.T) {}\n")},
		"web/tests/safe.test.mjs":        {}, "scripts/test_tool.py": {},
		pages[0]: {Data: []byte(mark + "TestAlpha" + mark)}, pages[1]: {Data: []byte(mark + "scripts/test_tool.py" + mark)}, pages[2]: {Data: []byte(page.String())},
	}
}

func TestCitedProofs(t *testing.T) {
	update := func(f fstest.MapFS, path, txt string) { f[path] = &fstest.MapFile{Data: []byte(txt)} }
	for _, tc := range []struct {
		name, want string
		change     func(fstest.MapFS)
	}{
		{"valid", "", func(f fstest.MapFS) {}},
		{"normalized relative citations", "", func(f fstest.MapFS) {
			update(f, pages[1], mark+"./scripts/test_tool.py"+mark+" "+mark+"scripts//test_tool.py"+mark)
		}},
		{"outside root", "does not exist", func(f fstest.MapFS) { update(f, pages[1], mark+"../scripts/test_tool.py"+mark) }},
		{"renamed", "TestRenamed", func(f fstest.MapFS) { update(f, pages[0], mark+"TestRenamed"+mark) }},
		{"installed tree", "TestElsewhere", func(f fstest.MapFS) { update(f, pages[0], mark+"TestElsewhere"+mark) }},
		{"non-test", "TestBeta", func(f fstest.MapFS) {
			update(f, pages[0], mark+"TestBeta"+mark)
			update(f, "internal/a/a_test.go", "package a\nfunc TestAlpha() {}\nfunc testBeta() {}\n")
		}},
		{"missing JS file", "safe.test.mjs", func(f fstest.MapFS) { delete(f, "web/tests/safe.test.mjs") }},
		{"empty page", "cites no test", func(f fstest.MapFS) { update(f, pages[1], "Nothing tested.") }},
		{"missing page", "missing", func(f fstest.MapFS) { delete(f, pages[1]) }},
		{"missing section", "exactly, in order", func(f fstest.MapFS) {
			update(f, pages[2], strings.ReplaceAll(string(f[pages[2]].Data), risks[9], "Other"))
		}},
		{"order", "exactly, in order", func(f fstest.MapFS) {
			update(f, pages[2], strings.NewReplacer(risks[0], risks[1], risks[1], risks[0]).Replace(string(f[pages[2]].Data)))
		}},
		{"one proof", "LLM10 cites 1 proof(s)", func(f fstest.MapFS) {
			update(f, pages[2], strings.ReplaceAll(string(f[pages[2]].Data), mark+"web/tests/safe.test.mjs"+mark, mark+"TestAlpha"+mark))
		}},
		{"limits", "LLM03 does not say what stays", func(f fstest.MapFS) {
			update(f, pages[2], strings.ReplaceAll(string(f[pages[2]].Data), "**Stays with you.**", ""))
		}},
		{"no tests", "no Go test found", func(f fstest.MapFS) { delete(f, "internal/a/a_test.go") }},
		{"malformed page", "invalid UTF-8", func(f fstest.MapFS) { update(f, pages[0], "\xff") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fixture()
			tc.change(f)
			err := check(f)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
		})
	}
	for _, path := range []string{"scripts/test_gone.py", "internal/a/gone_test.go", "web/tests/browser/gone.spec.mjs"} {
		f := fixture()
		update(f, pages[1], mark+path+mark)
		if err := check(f); err == nil || !strings.Contains(err.Error(), path) {
			t.Fatalf("expected missing %s, got %v", path, err)
		}
	}
}

func TestRepository(t *testing.T) {
	root, err := os.OpenRoot("../..")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err = check(root.FS()); err != nil {
		t.Fatal(err)
	}
}
