package main

import (
	"strings"
	"testing"
)

func TestCodeQLInputs(t *testing.T) {
	for _, tc := range []struct {
		names []string
		g, j  bool
	}{
		{nil, true, true}, {[]string{"docs/performance/trajectory-routing.md", "docs-site/public/performance/trajectory-routing.md", "docs-site/src/content/docs/performance/trajectory-routing.md"}, false, false},
		{[]string{"internal/gateway/handler.go", "docs/quickstart.md"}, true, false}, {[]string{"web/src/pages/Keys.tsx", "site/landing/app.mjs"}, false, true}, {[]string{"internal/config/a.go", "web/src/app.ts"}, true, true},
		{[]string{"docs/AGENTS.md"}, true, true}, {[]string{"go.mod"}, true, true}, {[]string{"docs-site/public/extra/note.md"}, true, true}, {[]string{"docs-site/public/extra/\nfile.md"}, true, true}, {[]string{".github/workflows/codeql.yml"}, true, true}, {[]string{"web/package.json"}, true, true},
	} {
		g, j := codeQL(tc.names)
		if g != tc.g || j != tc.j {
			t.Errorf("%q selected go=%t js=%t", tc.names, g, j)
		}
	}
	var b strings.Builder
	if err := writeCodeQL(&b, nil); err != nil || b.String() != "go=true\njs=true\n" {
		t.Fatal(b.String(), err)
	}
}
