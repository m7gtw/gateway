package main

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

const nav = "// items: [\"record\"]\nexport const navigation=[{items: [\"guide\"]}];\nexport function pages() {}"

func fixture(body string) fstest.MapFS {
	return fstest.MapFS{
		"docs-site/navigation.mjs": {Data: []byte(nav)},
		"docs/guide.md":            {Data: []byte("# Guide\n\nShort paragraph.\n\n- One step.\n\n" + body)},
		"docs/record.md":           {Data: []byte(strings.Repeat("verylong ", 100))},
	}
}

func TestPublishedProse(t *testing.T) {
	long := strings.TrimSpace(strings.Repeat("word ", 95))
	back := strings.Repeat(string(rune(96)), 3)
	for _, tc := range []struct{ body, want string }{
		{"Short text.", ""}, {long, "docs/guide.md:7: paragraph of 95 words"}, {"- " + long, "docs/guide.md:7: list item of 95 words"},
		{"12. " + long, "docs/guide.md:7: list item of 95 words"}, {"> " + long, "docs/guide.md:7: paragraph of 95 words"},
		{":::note\n" + long + "\n:::", "docs/guide.md:8: paragraph of 95 words"},
		{strings.ReplaceAll(long, " ", "\n"), "docs/guide.md:7: paragraph of 95 words"},
		{"- " + strings.Repeat("test ", 50) + "\n  - " + strings.Repeat("test ", 50), ""},
		{"- \n  " + long, "docs/guide.md:7: list item of 95 words"},
		{strings.Repeat("[w](https://example.org/a/b) ", 80) + "→ — <span>x</span>", ""},
		{back + "text\n" + long + "\n" + back + "\n| " + long + " |", ""},
		{back + "yaml\nx\n" + back + " and text", "broken code fence"}, {back + "sh\nx", "opened and never closed"},
		{"> " + back + "sh\n> test\n> " + back, ""},
		{"- step\n  " + back + "sh\n  x\n  " + back, ""},
		{back + string(rune(96)) + "md\n" + back + "yaml\nx\n" + back + "\n" + back + string(rune(96)), ""},
		{"~~~~text\nx\n~~~~", ""}, {back + "sh\nx\n" + back + back, ""},
	} {
		err := check(fixture(tc.body), false, io.Discard)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("body %.30q: want %q, got %v", tc.body, tc.want, err)
		}
	}
}

func TestAllowanceAndReport(t *testing.T) {
	long := strings.Repeat("word ", 95)
	f := fixture(long)
	var out bytes.Buffer
	if err := check(f, true, &out); err == nil || !strings.Contains(out.String(), "1 long blocks on 1 pages") {
		t.Fatalf("%q: %v", out.String(), err)
	}
	f[allowPath] = &fstest.MapFile{Data: []byte("docs/guide.md | word word | quotation")}
	out.Reset()
	if err := check(f, false, &out); err != nil || !strings.Contains(out.String(), "1 allowed") {
		t.Fatalf("%q: %v", out.String(), err)
	}
	f["docs/guide.md"].Data = []byte("short")
	if err := check(f, false, io.Discard); err == nil || !strings.Contains(err.Error(), "matches no block") {
		t.Fatal(err)
	}
	f[allowPath].Data = []byte("docs/guide.md | word")
	if err := check(f, false, io.Discard); err == nil || !strings.Contains(err.Error(), "opening words | reason") {
		t.Fatal(err)
	}
}

func TestPublishedRepository(t *testing.T) {
	root, err := os.OpenRoot("../..")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := check(root.FS(), false, io.Discard); err != nil {
		t.Fatal(err)
	}
}

func TestUnicodeInputs(t *testing.T) {
	half := strings.TrimSpace(strings.Repeat("word ", 50))
	for _, page := range []string{"١. " + half + "\n٢. " + half, "-\u00a0" + half + "\n-\u00a0" + half, half + "\u2029\u2029" + half} {
		if err := check(fixture(page), false, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	if err := check(fixture(strings.Repeat("word\x1f", 91)), false, io.Discard); err == nil {
		t.Fatal("accepted a long paragraph")
	}
	f := fixture("short")
	f["docs-site/navigation.mjs"].Data = []byte(nav[:strings.Index(nav, "export function")] + "items:\u00a0[\"record\"]")
	if err := check(f, false, io.Discard); err == nil || !strings.Contains(err.Error(), "docs/record.md") {
		t.Fatalf("missed published page: %v", err)
	}
	for _, name := range []string{"docs/guide.md", "docs-site/navigation.mjs", allowPath} {
		bad := fixture("short")
		bad[name] = &fstest.MapFile{Data: []byte{0xff}}
		if err := check(bad, false, io.Discard); err == nil || !strings.Contains(err.Error(), "UTF-8") {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
