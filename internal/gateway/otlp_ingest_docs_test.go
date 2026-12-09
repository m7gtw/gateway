package gateway

// Tests that read the documentation pages, which live in the private
// repository only: scripts/public-export/manifest.txt does not export
// *_docs_test.go files, and the private gate runs them.

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestOTLPIssueCodesMatchTheReaderPage: the issue table of the reader page
// is the code's, row by row (code, attribute).
func TestOTLPIssueCodesMatchTheReaderPage(t *testing.T) {
	raw, err := os.ReadFile("../../docs/otlp-ingest.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	start := strings.Index(text, "## Instrumentation issues")
	if start < 0 {
		t.Fatal("docs/otlp-ingest.md has no Instrumentation issues section")
	}
	text = text[start:]
	if end := strings.Index(text[3:], "\n## "); end > 0 {
		text = text[:end+3]
	}
	row := regexp.MustCompile("(?m)^\\| `([a-z_]+)` \\| (`[^`]*`|—) \\|")
	got := map[string]string{}
	for _, m := range row.FindAllStringSubmatch(text, -1) {
		got[m[1]] = strings.Trim(m[2], "`")
	}
	for _, is := range otlpIssueCatalog {
		want := is.Attribute
		if want == "" {
			want = "—"
		}
		if got[is.Code] != want {
			t.Errorf("docs/otlp-ingest.md: issue %s attribute %q, code says %q", is.Code, got[is.Code], want)
		}
	}
	if len(got) != len(otlpIssueCatalog) {
		t.Errorf("docs/otlp-ingest.md lists %d issue codes, the code %d", len(got), len(otlpIssueCatalog))
	}
}
