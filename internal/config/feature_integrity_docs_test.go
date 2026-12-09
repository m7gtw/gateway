package config

// Tests that read the documentation pages, which live in the private
// repository only: scripts/public-export/manifest.txt does not export
// *_docs_test.go files, and the private gate runs them.

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestFeatureIntegrityDocsWarn: the docs block of every integrity flag
// carries a "Data integrity" warning (rule 4).
func TestFeatureIntegrityDocsWarn(t *testing.T) {
	pages, err := filepath.Glob(filepath.Join("..", "..", "docs", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	texts := map[string]string{}
	for _, p := range pages {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		texts[p] = string(b)
	}
	for _, id := range IntegrityFlags() {
		head := regexp.MustCompile("(?m)^(#{2,4}) `" + regexp.QuoteMeta(id) + "` flag\\s*$")
		found := false
		for p, text := range texts {
			loc := head.FindStringSubmatchIndex(text)
			if loc == nil {
				continue
			}
			level := text[loc[2]:loc[3]]
			block := text[loc[1]:]
			if next := regexp.MustCompile("(?m)^#{2," + string(rune('0'+len(level))) + "} ").FindStringIndex(block); next != nil {
				block = block[:next[0]]
			}
			found = true
			if !strings.Contains(block, "Data integrity") {
				t.Errorf("%s: the `%s` flag block needs a \"Data integrity\" warning", filepath.Base(p), id)
			}
		}
		if !found {
			t.Errorf("no docs block for the integrity flag %s", id)
		}
	}
}
