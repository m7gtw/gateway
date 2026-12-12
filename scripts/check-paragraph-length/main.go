// Command check-paragraph-length checks prose blocks on the published Markdown pages.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const bound = 90
const allowPath = "scripts/paragraph-length-allowed.txt"

// Markdown and navigation accept Unicode whitespace, including the information separators.
const spaceClass = `[\s\p{Z}\x{0085}\x0b\x1c-\x1f]`

var (
	breaks   = regexp.MustCompile(`\r\n|[\n\r\v\f\x1c-\x1e\x{0085}\x{2028}\x{2029}]`)
	items    = regexp.MustCompile(`items:` + spaceClass + `*\[([^\]]*)\]`)
	quoted   = regexp.MustCompile(`"([^"]+)"`)
	comment  = regexp.MustCompile(`(?m)^` + spaceClass + `*//.*$`)
	listItem = regexp.MustCompile(`^` + spaceClass + `*(?:[-*+]|\p{Nd}+[.)])` + spaceClass + `+(.*)$`)
	markup   = regexp.MustCompile(`<[^>]+>`)
	target   = regexp.MustCompile(`\]\([^)]*\)`)
	word     = regexp.MustCompile(`[A-Za-z0-9]`)
)

type block struct {
	line       int
	kind, body string
}
type exception struct{ page, prefix, reason string }
type finding struct {
	page string
	block
	size int
}

func readText(root fs.FS, name string) ([]byte, error) {
	raw, err := fs.ReadFile(root, name)
	if err == nil && !utf8.Valid(raw) {
		return nil, fmt.Errorf("%s is not valid UTF-8", name)
	}
	return raw, err
}
func whitespace(r rune) bool     { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) }
func trim(s string) string       { return strings.TrimFunc(s, whitespace) }
func fieldsOf(s string) []string { return strings.FieldsFunc(s, whitespace) }

func lines(text string) []string {
	text = breaks.ReplaceAllString(text, "\n")
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

func blocks(text string) []block {
	rows := lines(text)
	start := 0
	if len(rows) > 0 && trim(rows[0]) == "---" {
		for i := 1; i < len(rows); i++ {
			if trim(rows[i]) == "---" {
				start = i + 1
				break
			}
		}
	}
	var out []block
	var current block
	var tokens []string
	flush := func() {
		if len(tokens) > 0 {
			current.body = strings.Join(tokens, " ")
			out = append(out, current)
			tokens = nil
		}
	}
	fence := ""
	for i := start; i < len(rows); i++ {
		source := rows[i]
		for {
			indent := strings.TrimLeftFunc(source, whitespace)
			if !strings.HasPrefix(indent, ">") {
				break
			}
			source = indent[1:]
			source = strings.TrimPrefix(source, " ")
		}
		line := trim(source)
		marker := ""
		if line != "" && (line[0] == 0x60 || line[0] == '~') {
			end := 1
			for end < len(line) && line[end] == line[0] {
				end++
			}
			if end >= 3 {
				marker = line[:end]
			}
		}
		if fence != "" {
			if strings.HasPrefix(marker, fence) {
				if trim(line[len(marker):]) != "" {
					out = append(out, block{i + 1, "broken fence", trim(rows[i])})
				}
				fence = ""
			}
			continue
		}
		if marker != "" {
			flush()
			fence = marker
			continue
		}
		if line == "" || strings.ContainsAny(line[:1], "#|<") || strings.HasPrefix(line, ":::") {
			flush()
			continue
		}
		if item := listItem.FindStringSubmatch(source); item != nil {
			flush()
			current = block{line: i + 1, kind: "list item"}
			tokens = append(tokens, item[1])
			continue
		}
		if len(tokens) == 0 {
			current = block{line: i + 1, kind: "paragraph"}
		}
		tokens = append(tokens, line)
	}
	flush()
	if fence != "" {
		out = append(out, block{len(rows), "broken fence", fence + " opened and never closed"})
	}
	return out
}

func allowances(root fs.FS) ([]exception, error) {
	raw, err := readText(root, allowPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var entries []exception
	for i, line := range lines(string(raw)) {
		line = trim(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, "|")
		for j := range parts {
			parts[j] = trim(parts[j])
		}
		if len(parts) != 3 || slices.Contains(parts, "") {
			return nil, fmt.Errorf("%s:%d: use 'docs/<page>.md | opening words | reason'", allowPath, i+1)
		}
		entries = append(entries, exception{parts[0], parts[1], parts[2]})
	}
	return entries, nil
}

func published(root fs.FS) ([]string, error) {
	raw, err := readText(root, "docs-site/navigation.mjs")
	if err != nil {
		return nil, err
	}
	nav, _, _ := strings.Cut(string(raw), "export function")
	files := map[string]bool{}
	for _, group := range items.FindAllStringSubmatch(comment.ReplaceAllString(nav, ""), -1) {
		for _, entry := range quoted.FindAllStringSubmatch(group[1], -1) {
			if !fs.ValidPath(entry[1]) {
				return nil, fmt.Errorf("invalid page name %q", entry[1])
			}
			name := path.Join("docs", entry[1]+".md")
			info, err := fs.Stat(root, name)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if info.Mode().IsRegular() {
				files[name] = true
			}
		}
	}
	if len(files) == 0 {
		return nil, errors.New("no published page found through docs-site/navigation.mjs")
	}
	return slices.Sorted(maps.Keys(files)), nil
}

func check(root fs.FS, report bool, out io.Writer) error {
	allowed, err := allowances(root)
	if err != nil {
		return err
	}
	pages, err := published(root)
	if err != nil {
		return err
	}
	used := map[exception]bool{}
	var failures []finding
	counts := map[string]int{}
	for _, page := range pages {
		data, err := readText(root, page)
		if err != nil {
			return err
		}
		for _, b := range blocks(string(data)) {
			size := 0
			if b.kind != "broken fence" {
				for _, token := range fieldsOf(markup.ReplaceAllString(target.ReplaceAllString(b.body, "]"), " ")) {
					if word.MatchString(token) {
						size++
					}
				}
				if size <= bound {
					continue
				}
				fields := fieldsOf(b.body)
				normalized := strings.Join(fields, " ")
				index := slices.IndexFunc(allowed, func(e exception) bool { return e.page == page && strings.HasPrefix(normalized, e.prefix) })
				if index >= 0 {
					used[allowed[index]] = true
					continue
				}
				b.body = strings.Join(fields[:min(8, len(fields))], " ")
			}
			failures = append(failures, finding{page, b, size})
			counts[page]++
		}
	}
	if report {
		names := slices.Sorted(maps.Keys(counts))
		slices.SortStableFunc(names, func(a, b string) int { return counts[b] - counts[a] })
		for _, page := range names {
			fmt.Fprintf(out, "%4d %s\n", counts[page], page)
		}
		fmt.Fprintf(out, "%d long blocks on %d pages\n", len(failures), len(counts))
	}
	var messages []string
	for _, f := range failures {
		if f.kind == "broken fence" {
			messages = append(messages, fmt.Sprintf("%s:%d: broken code fence, the rest of the page renders as code: %s", f.page, f.line, f.body))
			continue
		}
		messages = append(messages, fmt.Sprintf("%s:%d: %s of %d words (bound %d): %s...", f.page, f.line, f.kind, f.size, bound, f.body))
	}
	for _, e := range allowed {
		if !used[e] {
			messages = append(messages, fmt.Sprintf("%s: '%s | %s' matches no block over %d words; remove it", allowPath, e.page, e.prefix, bound))
		}
	}
	if len(messages) > 0 {
		return errors.New(strings.Join(messages, "\n") + "\nRestructure each block: short paragraphs of one idea, lists for steps and options, tables for numbers, asides for warnings.")
	}
	fmt.Fprintf(out, "paragraph length OK: no prose block over %d words on %d published pages (%d allowed)\n", bound, len(pages), len(used))
	return nil
}

func main() {
	root := flag.String("root", ".", "repository root")
	report := flag.Bool("report", false, "summarize long blocks by page")
	flag.Parse()
	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	dir, err := os.OpenRoot(*root)
	if err == nil {
		defer dir.Close()
		err = check(dir.FS(), *report, os.Stdout)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
