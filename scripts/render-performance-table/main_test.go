package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecordedPages(t *testing.T) {
	root, err := os.OpenRoot("../../docs/performance")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for name := range tables {
		t.Run(name, func(t *testing.T) {
			raw, err := root.ReadFile(name + ".json")
			if err != nil {
				t.Fatal(err)
			}
			page, err := root.ReadFile(name + ".md")
			if err != nil {
				t.Fatal(err)
			}
			got, err := render(name, raw, page)
			if err != nil || !bytes.Equal(got, page) {
				t.Fatal("recorded performance table differs", err)
			}
			extra := append(append([]byte{}, page...), []byte("<!-- end of generated table -->")...)
			if _, err := render(name, raw, extra); err == nil {
				t.Fatal("accepted duplicate end marker")
			}
		})
	}
}
func TestCheckLeavesStalePageIntact(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "docs", "performance")
	if err := os.MkdirAll(dest, 0700); err != nil {
		t.Fatal(err)
	}
	name := "trajectory-routing"
	for _, ext := range []string{".json", ".md"} {
		b, err := os.ReadFile(filepath.Join("../../docs/performance", name+ext))
		if err != nil {
			t.Fatal(err)
		}
		if ext == ".md" {
			b = bytes.Replace(b, []byte("| Chat Completions |"), []byte("| stale table cell |"), 1)
		}
		if err := os.WriteFile(filepath.Join(dest, name+ext), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	before, err := os.ReadFile(filepath.Join(dest, name+".md"))
	if err != nil {
		t.Fatal(err)
	}
	pages, check, err := arguments([]string{name, "--check"})
	if err != nil || len(pages) != 1 || !check {
		t.Fatal("check after the page must be read only", err)
	}
	if err := run(pages[0], check); err == nil {
		t.Fatal("accepted stale page")
	}
	after, err := os.ReadFile(filepath.Join(dest, name+".md"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("check changed page", err)
	}
	if err := run(name, false); err != nil {
		t.Fatal(err)
	}
	if err := run(name, true); err != nil {
		t.Fatal(err)
	}
}
func TestRequiredInputsAndRounding(t *testing.T) {
	raw, err := os.ReadFile("../../docs/performance/judge-guardrails.json")
	if err != nil {
		t.Fatal(err)
	}
	bad := strings.ReplaceAll(string(raw), `"p50_ms":`, `"absent":`)
	if _, err := tables["judge-guardrails"].decode([]byte(bad)); err == nil {
		t.Fatal("missing measurement became zero")
	}
	if integer(1234567) != "1,234,567" || rounded(1234.5) != "1,234" || rounded(1235.5) != "1,236" {
		t.Fatal("integer grouping or rounding differs")
	}
}

func TestConflictingJSONFields(t *testing.T) {
	raw, err := os.ReadFile("../../docs/performance/judge-guardrails.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{`"p50_ms":`, `"P50_MS":99,"p50_ms":`}, {`"figures":`, `"Figures":[],"figures":`}, {`"recorded":`, `"Recorded":"other","recorded":`}} {
		bad := strings.Replace(string(raw), pair[0], pair[1], 1)
		if _, err := tables["judge-guardrails"].decode([]byte(bad)); err == nil {
			t.Fatal("case alias accepted", pair[0])
		}
	}
	if pages, _, err := arguments([]string{"judge-guardrails", "typo"}); err == nil || len(pages) != 0 {
		t.Fatal("partial list from invalid arguments")
	}
}
