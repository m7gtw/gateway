package parameters

import (
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

type set map[string]bool
type section struct{ names, heads set }
type Line struct{ Page, Text string }
type Guide struct {
	Pages        map[string]map[string]bool
	Lines        []Line
	names        set
	placeholders []*regexp.Regexp
	leaves       map[string][]*section
}

var (
	navItems    = regexp.MustCompile(`items:[` + whitespace + `]*\[([^\]]*)\]`)
	quoted      = regexp.MustCompile(`"([^"]+)"`)
	navComments = regexp.MustCompile(`(?m)^[` + whitespace + `]*//.*$`)
	heading     = regexp.MustCompile(`^#{1,6}[` + whitespace + `]`)
	word        = regexp.MustCompile(`[A-Za-z][A-Za-z'-]+`)
	linkDest    = regexp.MustCompile(`\]\([^)]*\)`)
	sibling     = regexp.MustCompile(`^([A-Za-z_][\w\-\[\]{}]*(?:\.[A-Za-z_][\w\-\[\]{}]*)*\.)([A-Za-z_]\w*(?:/[A-Za-z_]\w*)+)$`)
	placeholder = regexp.MustCompile(`<[A-Za-z_][\w-]*>`)
	blockHead   = regexp.MustCompile(`^[a-z_][\w.\[\]{}<>-]*$`)
	yamlBlock   = regexp.MustCompile(`^(\s*)(- )?([A-Za-z_][A-Za-z0-9_-]*):`)
	unsetMarks  = strings.NewReplacer("[]", "", "{}", "")
)

const whitespace = `\s\p{Z}\x{85}\x0b\x1c-\x1f`

var newlines = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\v", "\n", "\f", "\n", "\x1c", "\n", "\x1d", "\n", "\x1e", "\n", "\u0085", "\n", "\u2028", "\n", "\u2029", "\n")

func LoadGuide(tree fs.FS) (*Guide, error) {
	raw, err := fs.ReadFile(tree, "docs-site/navigation.mjs")
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(raw) {
		return nil, errors.New("invalid UTF-8 in docs-site/navigation.mjs")
	}
	head, _, _ := strings.Cut(newlines.Replace(string(raw)), "export function")
	pages := map[string]string{}
	for _, items := range navItems.FindAllStringSubmatch(navComments.ReplaceAllString(head, ""), -1) {
		for _, item := range quoted.FindAllStringSubmatch(items[1], -1) {
			name := "docs/" + item[1] + ".md"
			if _, ok := pages[name]; ok {
				continue
			}
			data, err := fs.ReadFile(tree, name)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if !utf8.Valid(data) {
				return nil, fmt.Errorf("invalid UTF-8 in %s", name)
			}
			pages[name] = string(data)
		}
	}
	if len(pages) == 0 {
		return nil, errors.New("no published page found through docs-site/navigation.mjs")
	}
	g := &Guide{Pages: map[string]map[string]bool{}, names: set{}, leaves: map[string][]*section{}}
	for page, text := range pages {
		g.Pages[page] = set{}
		// Index pages list keys across domains but cannot explain them.
		if page != "docs/configuration-parity.md" && page != "docs/parameter-registry.md" {
			g.index(page, text)
		}
	}
	return g, nil
}

type span struct {
	start, end int
	text       string
}

func codeSpans(line string) []span {
	var out []span
	for i := 0; i < len(line); {
		n := strings.IndexByte(line[i:], '`')
		if n < 0 {
			break
		}
		start := i + n
		j := start
		for j < len(line) && line[j] == '`' {
			j++
		}
		i = j
		for k := j; k < len(line); {
			n := strings.IndexByte(line[k:], '`')
			if n < 0 {
				break
			}
			open := k + n
			k = open
			for k < len(line) && line[k] == '`' {
				k++
			}
			if k-open == j-start && open > j {
				out = append(out, span{start, k, strings.TrimSpace(line[j:open])})
				i = k
				break
			}
		}
	}
	return out
}

func explaining(line string, spans []span) []span {
	if len(spans) == 0 {
		return nil
	}
	var prose, table strings.Builder
	last := 0
	for _, s := range spans {
		prose.WriteString(line[last:s.start])
		prose.WriteByte(' ')
		table.WriteString(line[last:s.start])
		table.WriteString(strings.ReplaceAll(line[s.start:s.end], "|", "\x00"))
		last = s.end
	}
	prose.WriteString(line[last:])
	table.WriteString(line[last:])
	if len(word.FindAllStringIndex(linkDest.ReplaceAllString(prose.String(), "]"), 3)) == 3 {
		return spans
	}
	row := strings.TrimSpace(table.String())
	if !strings.HasPrefix(row, "|") {
		return nil
	}
	cells := strings.Split(strings.Trim(row, "|"), "|")
	count := 0
	for _, c := range cells {
		if strings.TrimSpace(c) != "" {
			count++
		}
	}
	if count < 3 {
		return nil
	}
	return codeSpans(strings.ReplaceAll(cells[0], "\x00", "|"))
}

func first(span string) string {
	i := strings.IndexFunc(span, func(r rune) bool { return unicode.IsSpace(r) || r == '=' || r == ':' })
	if i >= 0 {
		return span[:i]
	}
	return span
}
func spanNames(s string) []string {
	h := first(s)
	names := []string{s, h, strings.TrimRight(strings.TrimLeft(h, "?&"), ",;")}
	if m := sibling.FindStringSubmatch(h); m != nil {
		for _, leaf := range strings.Split(m[2], "/") {
			names = append(names, m[1]+leaf)
		}
	}
	return names
}

func (g *Guide) index(page, text string) {
	var fence string
	type key struct {
		indent int
		name   string
	}
	var stack []key
	current := &section{set{}, set{}}
	sections := []*section{current}
	for line := range strings.SplitSeq(newlines.Replace(text), "\n") {
		left := strings.TrimLeftFunc(line, unicode.IsSpace)
		margin := strings.TrimLeft(line, " ")
		if len(line)-len(margin) < 4 && (strings.HasPrefix(margin, "```") || strings.HasPrefix(margin, "~~~")) {
			i := 0
			for i < len(left) && left[i] == left[0] {
				i++
			}
			if fence == "" {
				fence = left[:i]
				stack = nil
				continue
			}
			if strings.HasPrefix(left[:i], fence) && strings.TrimSpace(left[i:]) == "" {
				fence = ""
				stack = nil
				continue
			}
		}
		if fence != "" {
			if m := yamlBlock.FindStringSubmatch(line); m != nil {
				indent := len(m[1]) + len(m[2])
				for len(stack) > 0 && stack[len(stack)-1].indent >= indent {
					stack = stack[:len(stack)-1]
				}
				stack = append(stack, key{indent, m[3]})
				keys := make([]string, len(stack))
				for i, entry := range stack {
					keys[i] = entry.name
				}
				current.heads[strings.Join(keys, ".")] = true
			}
			continue
		}
		if len(line)-len(margin) >= 4 || strings.HasPrefix(margin, "\t") {
			continue
		}
		isHeading := heading.MatchString(line)
		if isHeading {
			current = &section{set{}, set{}}
			sections = append(sections, current)
		}
		if !strings.Contains(line, "`") {
			continue
		}
		spans := codeSpans(line)
		facts := explaining(line, spans)
		if len(facts) > 0 && strings.Contains(line, Admin) {
			g.Lines = append(g.Lines, Line{page, line})
		}
		for _, s := range facts {
			for _, n := range spanNames(s.text) {
				for _, name := range []string{n, unsetMarks.Replace(n)} {
					if name == "" {
						continue
					}
					if !g.names[name] && strings.Contains(name, ".") && placeholder.MatchString(name) {
						var b strings.Builder
						last := 0
						b.WriteByte('^')
						for _, m := range placeholder.FindAllStringIndex(name, -1) {
							b.WriteString(regexp.QuoteMeta(name[last:m[0]]))
							b.WriteString(`[^.\[\]{}]+`)
							last = m[1]
						}
						b.WriteString(regexp.QuoteMeta(name[last:]))
						b.WriteByte('$')
						g.placeholders = append(g.placeholders, regexp.MustCompile(b.String()))
					}
					current.names[name] = true
					g.Pages[page][name] = true
					g.names[name] = true
				}
			}
		}
		if !isHeading {
			if !strings.HasPrefix(left, "|") {
				continue
			}
			firstCell, _, _ := strings.Cut(strings.Trim(left, "|"), "|")
			spans = codeSpans(firstCell)
		}
		for _, s := range spans {
			h := first(s.text)
			if !blockHead.MatchString(h) {
				continue
			}
			keys := strings.Split(unsetMarks.Replace(h), ".")
			for i := 1; i <= len(keys); i++ {
				current.heads[strings.Join(keys[:i], ".")] = true
			}
		}
	}
	for _, s := range sections {
		for name := range s.names {
			g.leaves[name] = append(g.leaves[name], s)
		}
	}
}

func (g *Guide) Names(name string) bool { return g.names[name] }

// ParentTails counts how many trailing components uniquely identify each parent.
func ParentTails(paths []string) map[string]int {
	seen := set{}
	counts := map[string]int{}
	for _, p := range paths {
		parts := strings.Split(unsetMarks.Replace(p), ".")
		parts = parts[:len(parts)-1]
		parent := strings.Join(parts, ".")
		if seen[parent] {
			continue
		}
		seen[parent] = true
		for i := range parts {
			counts[strings.Join(parts[i:], ".")]++
		}
	}
	result := map[string]int{}
	for _, p := range paths {
		parts := strings.Split(unsetMarks.Replace(p), ".")
		parts = parts[:len(parts)-1]
		n := 1
		for n < len(parts) && counts[strings.Join(parts[len(parts)-n:], ".")] > 1 {
			n++
		}
		result[p] = n
	}
	return result
}

func (g *Guide) Key(path string, parents int) bool {
	plain := strings.Split(unsetMarks.Replace(path), ".")
	var candidates []string
	for _, parts := range [][]string{strings.Split(path, "."), plain} {
		for i := 0; i < max(1, len(parts)-parents); i++ {
			tail := strings.Join(parts[i:], ".")
			if g.names[tail] {
				return true
			}
			candidates = append(candidates, tail)
		}
	}
	keyed := strings.Split(strings.ReplaceAll(path, "{}", ".<key>"), ".")
	for i := range keyed {
		candidates = append(candidates, strings.Join(keyed[i:], "."))
	}
	for _, rx := range g.placeholders {
		if slices.ContainsFunc(candidates, rx.MatchString) {
			return true
		}
	}
	if len(plain) < 2 {
		return false
	}
	parent := plain[:len(plain)-1]
	tail := strings.Join(parent[max(0, len(parent)-parents):], ".")
	for _, s := range g.leaves[plain[len(plain)-1]] {
		if s.heads[tail] {
			return true
		}
		if parents < len(parent) {
			for name := range s.heads {
				if strings.HasSuffix(name, "."+tail) {
					return true
				}
			}
		}
	}
	return false
}
