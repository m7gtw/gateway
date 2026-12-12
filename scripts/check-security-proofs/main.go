// Command check-security-proofs verifies the test citations in the security guide.
package main

import (
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

var pages = []string{"docs/threat-model.md", "docs/security-assessment.md", "docs/owasp-llm-top-10.md"}
var risks = []string{
	"LLM01: Prompt injection", "LLM02: Sensitive information disclosure", "LLM03: Supply chain", "LLM04: Data and model poisoning",
	"LLM05: Improper output handling", "LLM06: Excessive agency", "LLM07: System prompt leakage", "LLM08: Vector and embedding weaknesses",
	"LLM09: Misinformation", "LLM10: Unbounded consumption",
}
var skip = []string{".git", "node_modules", "dist", "dist-hosted", "test-results", ".venv", "docs-internal"}
var declaredTest = regexp.MustCompile(`^Test[A-Z][A-Za-z0-9_]*$`)
var testName = regexp.MustCompile("\x60(Test[A-Z][A-Za-z0-9_]*)\x60")
var testFile = regexp.MustCompile("\x60" + `([A-Za-z0-9_./-]+(?:_test\.go|\.test\.mjs|\.spec\.mjs|/test_[A-Za-z0-9_]+\.py))` + "\x60")
var heading = regexp.MustCompile(`(?m)^## (LLM[0-9]{2}: .*)$`)

func goTests(root fs.FS) (map[string]bool, error) {
	known := map[string]bool{}
	err := fs.WalkDir(root, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && slices.Contains(skip, entry.Name()) {
			return fs.SkipDir
		}
		if !entry.Type().IsRegular() || !strings.HasSuffix(name, "_test.go") {
			return nil
		}
		data, err := fs.ReadFile(root, name)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, data, parser.SkipObjectResolution)
		if err != nil {
			return nil
		} // A malformed Go fixture does not declare usable tests.
		for _, decl := range file.Decls {
			f, ok := decl.(*ast.FuncDecl)
			if ok && f.Recv == nil && declaredTest.MatchString(f.Name.Name) {
				known[f.Name.Name] = true
			}
		}
		return nil
	})
	return known, err
}

func citations(pattern *regexp.Regexp, text string) []string {
	found := map[string]bool{}
	for _, m := range pattern.FindAllStringSubmatch(text, -1) {
		found[m[1]] = true
	}
	return slices.Sorted(maps.Keys(found))
}

func sectionErrors(page, text string) []string {
	sections := heading.FindAllStringSubmatchIndex(text, -1)
	var names []string
	for _, m := range sections {
		names = append(names, text[m[2]:m[3]])
	}
	if !slices.Equal(names, risks) {
		return []string{page + ": the sections must be exactly, in order: " + strings.Join(risks, "; ")}
	}
	var findings []string
	for i, m := range sections {
		end := len(text)
		if i+1 < len(sections) {
			end = sections[i+1][0]
		}
		body := text[m[1]:end]
		count := len(citations(testName, body)) + len(citations(testFile, body))
		if count < 2 {
			findings = append(findings, fmt.Sprintf("%s: %s cites %d proof(s), at least 2 required", page, names[i][:5], count))
		}
		if !strings.Contains(body, "**Stays with you.**") {
			findings = append(findings, fmt.Sprintf("%s: %s does not say what stays with the application", page, names[i][:5]))
		}
	}
	return findings
}

func check(root fs.FS) error {
	known, err := goTests(root)
	if err != nil {
		return err
	}
	if len(known) == 0 {
		return errors.New("no Go test found below the root: the tests were not read")
	}
	var findings []string
	for _, page := range pages {
		info, statErr := fs.Stat(root, page)
		if statErr != nil || !info.Mode().IsRegular() {
			findings = append(findings, page+": missing or not a regular file")
			continue
		}
		data, err := fs.ReadFile(root, page)
		if err != nil {
			findings = append(findings, fmt.Sprintf("%s: missing or unreadable (%v)", page, err))
			continue
		}
		if !utf8.Valid(data) {
			return fmt.Errorf("invalid UTF-8 in %s", page)
		}
		text := strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\r", "\n")
		names, files := citations(testName, text), citations(testFile, text)
		if len(names)+len(files) == 0 {
			findings = append(findings, page+": cites no test at all")
		}
		for _, name := range names {
			if !known[name] {
				findings = append(findings, fmt.Sprintf("%s: `%s` is not a Go test of this repository (renamed or removed?)", page, name))
			}
		}
		for _, file := range files {
			info, err := fs.Stat(root, path.Clean(file))
			if err != nil || !info.Mode().IsRegular() {
				findings = append(findings, fmt.Sprintf("%s: `%s` does not exist", page, file))
			}
		}
		if page == "docs/owasp-llm-top-10.md" {
			findings = append(findings, sectionErrors(page, text)...)
		}
	}
	if len(findings) > 0 {
		return fmt.Errorf("%s\n%d security proof(s) missing", strings.Join(findings, "\n"), len(findings))
	}
	return nil
}

func main() {
	root := flag.String("root", ".", "repository root")
	flag.Parse()
	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	dir, err := os.OpenRoot(*root)
	if err == nil {
		defer dir.Close()
		err = check(dir.FS())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("security proofs OK (%d pages)\n", len(pages))
}
