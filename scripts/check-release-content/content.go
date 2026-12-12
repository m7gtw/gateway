// Command check-release-content checks the changelog, documentation and blog against the last final release.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/scripts/internal/featurecatalog"
	"github.com/m7gtw/gateway/scripts/internal/publicfiles"
)

const changelog = "CHANGELOG.md"
const publicLog = "scripts/public-export/CHANGELOG.md"
const baselineFile = "scripts/release-content-baseline.json"
const docsDir = "docs-site/src/content/docs/"
const blogDir = "site/landing/src/content/blog/en"
const packageFile = "deploy/npx/package.json"
const grandfathered = "0.0.1"
const taxonomy = "site/landing/src/blog/taxonomy.ts"
const authors = "site/landing/src/content/authors.json"
const blogURL = "https://m7gtw.com/blog/"
const releaseBase = "https://github.com/m7gtw/gateway/releases/tag/v"
const ws = "[\\s\\p{Z}\\x{0085}\\x{001c}-\\x{001f}]"

var sectionRE = regexp.MustCompile("^## \\[([^\\]]+)\\](?: - ([0-9]{4}-[0-9]{2}-[0-9]{2}))?" + ws + "*$")
var finalRE = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
var versionRE = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-rc\.[1-9][0-9]*)?$`)
var commitRE = regexp.MustCompile(`^[0-9a-f]{40}$`)
var listItem = regexp.MustCompile("^" + ws + "*[-*] ")
var contributorRE = regexp.MustCompile("^(?:T[0-9]+(?:\\.[0-9]+)*[a-z]?(?:," + ws + "*T[0-9]+(?:\\.[0-9]+)*[a-z]?)*:" + ws + "*)?\\*\\*[^*]+\\*\\*" + ws + "*\\(contributors\\)")
var docsRE = regexp.MustCompile("https://m7gtw\\.com/docs/([^\\s\\p{Z}\\x{0085})\"'>`\\]]*)")
var blogRE = regexp.MustCompile(`https://m7gtw\.com/blog/([a-z0-9]+(?:-[a-z0-9]+)*)/`)
var codeRE = regexp.MustCompile("`([^`]+)`")
var fmRE = regexp.MustCompile(`(?s)^---\n(.*?)\n---\n`)
var topRE = regexp.MustCompile(`^([A-Za-z]+):\s*(.*)$`)
var hrefRE = regexp.MustCompile(`^(?:- )?href:\s*(.+)$`)
var headingRE = regexp.MustCompile("^#{2,6}" + ws + "+(.*?)" + ws + "*#*" + ws + "*$")
var headingLink = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
var trailingRE = regexp.MustCompile(`\s*\((?:\[(?:docs|post)\]\([^)\s]+\)(?:,\s*|\s+and\s+)?)+\)\s*\.?\s*$`)

type tree struct {
	*os.Root
	changedPages map[string]bool
	anchors      map[string]map[string]bool
}

func readRaw(r *os.Root, name string) (string, error) {
	b, exists, err := publicfiles.Read(r, name)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", fmt.Errorf("missing or nonregular input %s", name)
	}
	if !utf8.Valid(b) {
		return "", fmt.Errorf("invalid UTF-8 in %s", name)
	}
	return string(b), nil
}
func read(r *os.Root, name string) (string, error) { s, e := readRaw(r, name); return normalize(s), e }
func (t *tree) publicLog() (string, error) {
	_, err := t.Lstat(publicLog)
	if errors.Is(err, fs.ErrNotExist) {
		return changelog, nil
	}
	return publicLog, err
}

type entry struct {
	section, category, text string
	line                    int
}
type section struct {
	name, date string
	entries    []entry
}

func (e entry) head() string {
	r := []rune(e.text)
	if len(r) > 90 {
		return string(r[:90]) + "…"
	}
	return e.text
}
func (e entry) prefix(label string) string {
	return fmt.Sprintf("%s:%d [%s] %s", label, e.line, e.section, e.head())
}
func groups(re *regexp.Regexp, text string, unique bool) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(text, -1) {
		if !unique || !seen[m[1]] {
			out = append(out, m[1])
			seen[m[1]] = true
		}
	}
	return out
}
func parseLog(text string) []section {
	var sections []section
	var current *section
	var item *entry
	var category string
	for i, line := range publicfiles.Lines(text) {
		if m := sectionRE.FindStringSubmatch(line); m != nil {
			sections = append(sections, section{name: m[1], date: m[2]})
			current = &sections[len(sections)-1]
			item = nil
			category = ""
			continue
		}
		if current == nil {
			continue
		}
		switch {
		case strings.HasPrefix(line, "### "):
			category = strings.TrimSpace(line[4:])
			item = nil
		case listItem.MatchString(line) && category != "":
			current.entries = append(current.entries, entry{current.name, category, listItem.ReplaceAllString(line, ""), i + 1})
			item = &current.entries[len(current.entries)-1]
		case item != nil && strings.TrimSpace(line) != "" && !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "["):
			item.text += " " + strings.TrimSpace(line)
		default:
			item = nil
		}
	}
	return sections
}
func pending(ss []section, version string) ([]section, bool) {
	for i, s := range ss {
		if s.name == version {
			return ss[:i], true
		}
	}
	return ss, false
}
func findSection(ss []section, name string) (section, bool) {
	for _, s := range ss {
		if s.name == name {
			return s, true
		}
	}
	return section{}, false
}
func shipped(ss []section, version string) []string {
	var slugs []string
	seen := map[string]bool{}
	for _, s := range ss {
		if s.name != version && !strings.HasPrefix(s.name, version+"-rc.") {
			continue
		}
		for _, e := range s.entries {
			for _, slug := range groups(blogRE, e.text, true) {
				if !seen[slug] {
					slugs = append(slugs, slug)
					seen[slug] = true
				}
			}
		}
	}
	return slugs
}
func breaking(text string) []string {
	_, s, found := strings.Cut(text, "\n## [Unreleased]")
	if !found {
		return nil
	}
	s, _, _ = strings.Cut(s, "\n## ")
	var result []string
	for l := range strings.SplitSeq(s, "\n") {
		if strings.Contains(l, "**Breaking") {
			result = append(result, groups(codeRE, l, false)...)
		}
	}
	return result
}

type baseline struct {
	Version string   `json:"version"`
	Commit  string   `json:"commit"`
	Flags   []string `json:"flags"`
}

func declared(t *tree) (string, error) {
	data, err := read(t.Root, packageFile)
	if err != nil {
		return "", err
	}
	var o map[string]json.RawMessage
	var version string
	if json.Unmarshal([]byte(data), &o) != nil || json.Unmarshal(o["version"], &version) != nil || !versionRE.MatchString(version) {
		return "", errors.New("invalid declared version")
	}
	return version, nil
}
func flags(t *tree) ([]string, error) {
	values, _, err := featurecatalog.Read(t.FS(), 1)
	return slices.Sorted(maps.Keys(values)), err
}
func loadBaseline(t *tree) (baseline, error) {
	var b baseline
	text, err := read(t.Root, baselineFile)
	if err != nil {
		return b, err
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal([]byte(text), &raw) != nil || json.Unmarshal(raw["version"], &b.Version) != nil || !versionRE.MatchString(b.Version) || json.Unmarshal(raw["commit"], &b.Commit) != nil || !commitRE.MatchString(b.Commit) || json.Unmarshal(raw["flags"], &b.Flags) != nil || b.Flags == nil {
		return b, errors.New("invalid release content baseline")
	}
	if publicfiles.Git(t.Name(), "cat-file", "-e", b.Commit+"^{commit}").Run() != nil {
		out, err := publicfiles.Git(t.Name(), "rev-parse", "--verify", "--quiet", "--end-of-options", "refs/tags/v"+b.Version+"^{commit}").Output()
		if err != nil || !commitRE.MatchString(strings.TrimSpace(string(out))) {
			return b, fmt.Errorf("the last release's commit %s is not in this clone; fetch the whole history", b.Commit)
		}
		b.Commit = strings.TrimSpace(string(out))
	}
	return b, nil
}
func (t *tree) changed(commit, name string) (bool, error) {
	if value, ok := t.changedPages[name]; ok {
		return value, nil
	}
	diff := publicfiles.Git(t.Name(), "--literal-pathspecs", "diff", "--quiet", "--no-ext-diff", "--no-textconv", commit, "--", name).Run()
	var exit *exec.ExitError
	if diff != nil && (!errors.As(diff, &exit) || exit.ExitCode() != 1) {
		return false, diff
	}
	untracked, err := publicfiles.Git(t.Name(), "--literal-pathspecs", "ls-files", "-z", "--others", "--exclude-standard", "--", name).Output()
	value := diff != nil || len(untracked) > 0
	t.changedPages[name] = value
	return value, err
}
func anchors(text string) map[string]bool {
	found := map[string]bool{}
	counts := map[string]int{}
	fenced := false
	for _, line := range publicfiles.Lines(text) {
		l := strings.TrimLeftFunc(line, unicode.IsSpace)
		if strings.HasPrefix(l, "```") || strings.HasPrefix(l, "~~~") {
			fenced = !fenced
			continue
		}
		m := headingRE.FindStringSubmatch(line)
		if fenced || m == nil {
			continue
		}
		heading := strings.ToLower(strings.TrimSpace(strings.NewReplacer("`", "", "*", "").Replace(headingLink.ReplaceAllString(m[1], "$1"))))
		slug := strings.Map(func(r rune) rune {
			if r == ' ' {
				return '-'
			}
			if r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsNumber(r) {
				return r
			}
			return -1
		}, heading)
		n := counts[slug]
		counts[slug]++
		if n > 0 {
			slug = fmt.Sprintf("%s-%d", slug, n)
		}
		found[slug] = true
	}
	return found
}
func (t *tree) docsPage(link string) (string, string) {
	route, anchor, _ := strings.Cut(link, "#")
	route, _, _ = strings.Cut(route, "?")
	route = strings.Trim(route, "/")
	if route == "" {
		return "", "links the docs home, not a page"
	}
	if strings.HasPrefix(route, "api") || strings.HasPrefix(route, "downloads") {
		return "", fmt.Sprintf("links /docs/%s/, which is generated, not a guide page", route)
	}
	if !fs.ValidPath(route) || strings.Contains(route, "\\") {
		return "", "invalid docs path"
	}
	for _, suffix := range []string{".md", ".mdx", "/index.md", "/index.mdx"} {
		rel := docsDir + route + suffix
		st, err := t.Stat(rel)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err.Error()
		}
		if !st.Mode().IsRegular() {
			continue
		}
		if anchor != "" {
			a, ok := t.anchors[rel]
			if !ok {
				raw, err := read(t.Root, rel)
				if err != nil {
					return "", err.Error()
				}
				a = anchors(raw)
				t.anchors[rel] = a
			}
			if !a[anchor] {
				return "", fmt.Sprintf("links /docs/%s/#%s, a heading the page does not have", route, anchor)
			}
		}
		return rel, ""
	}
	return "", fmt.Sprintf("links /docs/%s/, a page that does not exist", route)
}

type post struct {
	slug, rel, body, text, raw string
	front                      map[string]string
	tags, hrefs                []string
}

func (p post) draft() bool {
	v, ok := p.front["draft"]
	v, _, _ = strings.Cut(v, "#")
	return ok && !strings.EqualFold(strings.Trim(strings.TrimSpace(v), "'\042"), "false")
}
func parsePost(slug, rel, text string) (post, error) {
	p := post{slug: slug, rel: rel, text: text, body: text, front: map[string]string{}}
	m := fmRE.FindStringSubmatch(text)
	if m == nil {
		return p, nil
	}
	p.body = text[len(m[0]):]
	key := ""
	for _, line := range publicfiles.Lines(m[1]) {
		if pair := topRE.FindStringSubmatch(line); pair != nil {
			key = pair[1]
			if _, ok := p.front[key]; ok {
				return p, fmt.Errorf("%s has duplicate front matter key %q", rel, key)
			}
			value := strings.TrimSpace(pair[2])
			p.front[key] = strings.Trim(value, "\"")
			if key == "tags" && strings.HasPrefix(value, "[") {
				for v := range strings.SplitSeq(strings.Trim(value, "[]"), ",") {
					if v = strings.TrimSpace(v); v != "" {
						p.tags = append(p.tags, strings.Trim(v, "'\""))
					}
				}
			}
			continue
		}
		item := strings.TrimSpace(line)
		if key == "tags" && strings.HasPrefix(item, "- ") {
			p.tags = append(p.tags, strings.Trim(strings.TrimSpace(item[2:]), "'\""))
		}
		if key == "docs" {
			if h := hrefRE.FindStringSubmatch(item); h != nil {
				p.hrefs = append(p.hrefs, strings.Trim(strings.TrimSpace(h[1]), "'\""))
			}
		}
	}
	return p, nil
}
func readPosts(t *tree) (map[string]post, error) {
	files, err := fs.ReadDir(t.FS(), blogDir)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]post{}, nil
	}
	if err != nil {
		return nil, err
	}
	posts := map[string]post{}
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".md") {
			continue
		}
		rel := path.Join(blogDir, f.Name())
		text, err := readRaw(t.Root, rel)
		if err != nil {
			return nil, err
		}
		slug := strings.TrimSuffix(f.Name(), ".md")
		p, err := parsePost(slug, rel, normalize(text))
		if err != nil {
			return nil, err
		}
		p.raw = text
		posts[slug] = p
	}
	return posts, nil
}
func linksRelease(text, version string) bool {
	for {
		_, rest, ok := strings.Cut(text, releaseBase+version)
		if !ok {
			return false
		}
		if rest == "" {
			return true
		}
		c := rest[0]
		if !(c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '-' || c == '.' && len(rest) > 1 && rest[1] >= '0' && rest[1] <= '9') {
			return true
		}
		text = rest
	}
}
