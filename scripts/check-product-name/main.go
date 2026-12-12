// Command check-product-name checks current and historical product spellings.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"

	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/scripts/internal/publicfiles"
)

var (
	old      = regexp.MustCompile("A[Ii][ \\t\\x{a0}]*\\n?[ \\t\\x{a0}>#/*]*G(?:ateway|ATEWAY)|Gateway[ \\t\\x{a0}]+Console")
	previous = regexp.MustCompile("(?i)a[iİı](?:gt?w|[-_]gw|[-_]gateway)|p3-?" + "proxy|3-" + "proxy")
	released = regexp.MustCompile(`^## \[?v?[\p{Nd}]+\.[\p{Nd}]+`)
	before   = regexp.MustCompile(`[A-Z][A-Za-z0-9]* $`)
	counts   = []struct {
		path   string
		number int
	}{
		{"internal/config/provider_presets.go", 1},
		{"docs/benchmarks/unknown-spend-and-disconnects.md", 4},
		{"docs-site/src/content/docs/benchmarks/unknown-spend-and-disconnects.md", 4},
		{"docs-site/public/benchmarks/unknown-spend-and-disconnects.md", 4},
	}
	legacy = map[string]*regexp.Regexp{
		"internal/store/chain_domain.go":      regexp.MustCompile(`^[\s\pZ]*legacyChainDomain = "` + "ai" + `gw\."$`),
		"internal/store/chain_domain_test.go": regexp.MustCompile(`legacyChainDomain != "` + "ai" + `gw\." \|\| chainDomain != "m7gtw\."`),
	}
)

func folded(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case 'ſ':
			return 's'
		case 'ı', 'İ':
			return 'i'
		}
		return unicode.ToLower(r)
	}, s)
}

func machine(s string) bool {
	// Reject the common case with literal searches before running a
	// case-insensitive regular expression across a large text or binary.
	lower := strings.ToLower(s)
	if !strings.Contains(lower, "aig") && !strings.Contains(lower, "ai-") && !strings.Contains(lower, "ai_") && !strings.Contains(lower, "aı") && !strings.Contains(lower, "3pr") && !strings.Contains(lower, "3-pr") {
		return false
	}
	for _, m := range previous.FindAllStringIndex(s, -1) {
		match := folded(s[m[0]:m[1]])
		prev, _ := utf8.DecodeLastRuneInString(s[:m[0]])
		next, _ := utf8.DecodeRuneInString(s[m[1]:])
		switch match {
		case "ai" + "-gw", "ai" + "_gw":
			letter := func(r rune) bool {
				return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == 'İ' || r == 'ı' || r == 'ſ' || r == 'K'
			}
			if letter(prev) || letter(next) || next >= '0' && next <= '9' {
				continue
			}
		case "ai" + "-gateway":
			// Only the host prefix matters here. Inspect at most its length.
			tail := s[m[1]:]
			if foldedPrefix(tail, ".vercel.sh") || foldedPrefix(tail, ".helicone.ai") {
				continue
			}
		case "ai" + "_gateway":
			if publicfiles.Word(prev) {
				continue
			}
			tail := s[m[1]:]
			if end, ok := prefixEnd(tail, "_api_key"); ok {
				after, _ := utf8.DecodeRuneInString(tail[end:])
				if !publicfiles.Word(after) {
					continue
				}
			}
		}
		return true
	}
	return false
}

func prefixEnd(s, prefix string) (int, bool) {
	n := 0
	for _, want := range prefix {
		if n >= len(s) {
			return 0, false
		}
		r, width := utf8.DecodeRuneInString(s[n:])
		n += width
		if folded(string(r)) != string(want) {
			return 0, false
		}
	}
	return n, true
}

func foldedPrefix(s, prefix string) bool { _, ok := prefixEnd(s, prefix); return ok }

func excerpt(s string) string {
	s = strings.TrimSpace(s)
	end := 0
	for i := 0; i < 140 && end < len(s); i++ {
		_, n := utf8.DecodeRuneInString(s[end:])
		end += n
	}
	return s[:end]
}

func check(root *os.Root, walk bool, out, diag io.Writer) (int, error) {
	names, err := publicfiles.Inventory(root, walk, []string{".git", "node_modules", "dist", "__pycache__"})
	if err != nil {
		return 1, err
	}
	if len(names) == 0 {
		return 1, errors.New("product name: no files to check")
	}
	issues := 0
	others := map[string]int{}
	listed := map[string]bool{}
	for _, c := range counts {
		listed[c.path] = true
	}
	report := func(format string, args ...any) { fmt.Fprintf(diag, format+"\n", args...); issues++ }
	for _, name := range names {
		data, regular, err := publicfiles.Read(root, name)
		if err != nil {
			return 1, err
		}
		if !regular {
			continue
		}
		if machine(name) {
			report("%s: the path holds an earlier machine name of the product", name)
		}
		if !utf8.Valid(data) {
			// The byte policy is ASCII-insensitive. Mask high bytes so other
			// valid UTF-8 inside this binary cannot match as a Unicode alias.
			masked := bytes.Clone(data)
			for i, b := range masked {
				if b >= utf8.RuneSelf {
					masked[i] = 0xff
				}
			}
			if machine(string(masked)) {
				report("%s: binary file holds an earlier machine name of the product", name)
			}
			continue
		}
		text := string(data)
		if machine(text) {
			for i, line := range publicfiles.Lines(text) {
				if machine(line) && (legacy[name] == nil || !legacy[name].MatchString(line)) {
					report("%s:%d: earlier machine name: %s", name, i+1, excerpt(line))
				}
			}
		}
		if strings.HasPrefix(name, "docs/benchmarks/kit/gateways/") ||
			name == "scripts/check-product-name/main.go" || name == "scripts/check-product-name/main_test.go" {
			continue
		}
		var matches [][]int
		if strings.Contains(text, "Gateway") || strings.Contains(text, "GATEWAY") {
			matches = old.FindAllStringIndex(text, -1)
		}
		if len(matches) > 0 {
			lines := publicfiles.Lines(text)
			releasedLine := len(lines)
			if name == "CHANGELOG.md" || name == "RELEASED.md" {
				for i, line := range lines {
					if released.MatchString(line) {
						releasedLine = i
						break
					}
				}
			}
			// Determine the first line of each match without rescanning the
			// document prefix. The match can span a wrapped comment.
			lineIndex, start := 0, 0
			for _, m := range matches {
				if !strings.HasSuffix(text[m[0]:m[1]], "Console") {
					after, _ := utf8.DecodeRuneInString(text[m[1]:])
					if publicfiles.Word(after) {
						continue
					}
				}
				for lineIndex < len(lines) && start+len(lines[lineIndex]) < m[0] {
					start += len(lines[lineIndex])
					lineIndex++
					if start < len(text) && text[start] == '\r' && start+1 < len(text) && text[start+1] == '\n' {
						start += 2
					} else if start < len(text) {
						_, n := utf8.DecodeRuneInString(text[start:])
						start += n
					}
				}
				if lineIndex >= len(lines) {
					return 1, errors.New("unable to locate product spelling")
				}
				line := lines[lineIndex]
				if lineIndex >= releasedLine && !strings.HasPrefix(line, "#") {
					continue
				}
				if listed[name] && before.MatchString(text[start:m[0]]) {
					others[name]++
					continue
				}
				report("%s:%d: %s", name, lineIndex+1, excerpt(line))
			}
		}
	}
	for _, c := range counts {
		got := others[c.path]
		if got == c.number {
			continue
		}
		info, err := root.Stat(c.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return 1, err
		}
		if got != 0 || info.Mode().IsRegular() {
			report("%s: %d occurrence(s) name another product ending in the old name, the allow list says %d; update the list in scripts/check-product-name/main.go if that is intended", c.path, got, c.number)
		}
	}
	if issues > 0 {
		fmt.Fprintf(diag, "product name: %d occurrence(s) of the old product name; the product is called m7gtw (an AI gateway, in lowercase, is still the category)\n", issues)
		return 1, nil
	}
	fmt.Fprintf(out, "product name OK (%d files)\n", len(names))
	return 0, nil
}

func run(args []string, out, diag io.Writer) int {
	flags := flag.NewFlagSet("check-product-name", flag.ContinueOnError)
	flags.SetOutput(diag)
	dir := flags.String("root", "", "walk the files under this directory")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		return 2
	}
	walk := *dir != ""
	if !walk {
		resolved, err := publicfiles.CheckoutRoot(".")
		if err != nil {
			fmt.Fprintln(diag, err)
			return 1
		}
		*dir = resolved
	}
	root, err := os.OpenRoot(*dir)
	if err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	defer root.Close()
	code, err := check(root, walk, out, diag)
	if err != nil {
		fmt.Fprintln(diag, err)
	}
	return code
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }
