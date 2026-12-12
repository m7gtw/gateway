package main

import (
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"
)

var releasePost = regexp.MustCompile(`^site/landing/src/content/blog/en/m7gtw-([0-9]+)-([0-9]+)-([0-9]+)\.md$`)
var contentPost = regexp.MustCompile(`^site/landing/src/content/blog/en/[a-z0-9]+(-[a-z0-9]+)*\.md$`)

func recordPaths(files []string) bool {
	var history, baseline, post bool
	for _, p := range files {
		switch {
		case p == "RELEASED.md":
			history = true
		case p == "scripts/release-content-baseline.json":
			baseline = true
		case releasePost.MatchString(p):
			post = true
		case contentPost.MatchString(p):
		default:
			return false
		}
	}
	return history && baseline && post
}

// CodeQL analyzes Go and JavaScript/TypeScript independently. Unknown inputs,
// shared build files and an unavailable comparison select both languages.
func codeQL(paths []string) (scanGo, scanJS bool) {
	if recordPaths(paths) {
		return false, false
	} // Markdown and data only.
	if len(paths) == 0 {
		return true, true
	}
	for _, name := range paths {
		a, known := areas(name)
		if !known || a == all {
			return true, true
		}
		if a&areaSite != 0 && (doc.MatchString(name) || measuredPage(name)) {
			continue
		}
		ext := strings.ToLower(path.Ext(name))
		switch {
		case ext == ".go" && anyPrefix(name, "internal/", "cmd/", "ee/", "api/", "web/", "extensions/"):
			scanGo = true
		case anyPrefix(name, "web/", "site/", "docs-site/") && (ext == ".js" || ext == ".mjs" || ext == ".cjs" || ext == ".jsx" || ext == ".ts" || ext == ".tsx" || ext == ".mts" || ext == ".cts"):
			scanJS = true
		default:
			return true, true
		}
	}
	return scanGo, scanJS
}

func writeCodeQL(out io.Writer, paths []string) error {
	goSource, jsSource := codeQL(paths)
	_, err := fmt.Fprintf(out, "go=%t\njs=%t\n", goSource, jsSource)
	return err
}
