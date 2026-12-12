// Command verify-docs checks titles, local links and the release changelog.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

var (
	skipped           = []string{".git", ".claude", "node_modules", "dist", "build", ".next", "test-results", "playwright-report", ".playwright-mcp"}
	copies            = []string{"docs-site/src/content", "docs-site/public", "internal/gateway/third_party"}
	frontmatterTitles = []string{"site/landing/src/content/blog", "site/landing/test/fixtures", "release/notes"}
	version           = regexp.MustCompile(`^## \[\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?\] - \d{4}-\d{2}-\d{2}$`)
	breaks            = regexp.MustCompile(`\r\n|[\n\r\v\f\x1c-\x1e\x{85}\x{2028}\x{2029}]`)
	link              = regexp.MustCompile(`!?\[[^\]]*\]\(([^)\n]+)\)`)
	scheme            = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.\-]*:`)
	linkTitle         = regexp.MustCompile(`[\s\pZ\x0b\x{85}]+["']`)
	percent           = regexp.MustCompile(`%[[:xdigit:]]{2}`)
)

func under(name string, dirs []string) bool {
	name = filepath.ToSlash(name)
	for _, dir := range dirs {
		if name == dir || strings.HasPrefix(name, dir+"/") {
			return true
		}
	}
	return false
}

func checkTitle(lines []string) string {
	if len(lines) > 0 && lines[0] == "---" {
		i := slices.Index(lines[1:], "---")
		if i < 0 {
			return "YAML frontmatter is not closed"
		}
		lines = lines[i+2:]
		for len(lines) > 0 && lines[0] == "" {
			lines = lines[1:]
		}
	}
	if len(lines) == 0 || !strings.HasPrefix(lines[0], "# ") {
		return "missing H1 title at the top"
	}
	return ""
}

func checkChangelog(lines []string) string {
	var sections []string
	for _, line := range lines {
		if strings.HasPrefix(line, "## ") {
			sections = append(sections, line)
		}
	}
	if len(sections) == 0 || sections[0] != "## [Unreleased]" {
		return "first section must be ## [Unreleased]"
	}
	allowed := []string{"Added", "Changed", "Deprecated", "Removed", "Fixed", "Security"}
	for _, line := range lines {
		if category, ok := strings.CutPrefix(line, "### "); ok && !slices.Contains(allowed, category) {
			return "category outside Keep a Changelog: " + category
		}
	}
	for _, line := range sections[1:] {
		if !version.MatchString(line) {
			return "invalid version section: " + line
		}
	}
	return ""
}

type target struct {
	line            int
	local, resolved string
}

func localLink(raw string) string {
	raw = strings.TrimSpace(raw)
	if end := strings.IndexByte(raw, '>'); strings.HasPrefix(raw, "<") && end > 0 {
		raw = raw[1:end]
	} else if loc := linkTitle.FindStringIndex(raw); loc != nil {
		raw = raw[:loc[0]]
	}
	if scheme.MatchString(raw) {
		return ""
	}
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	// Markdown permits ordinary '%' characters. Decode only valid octets.
	return strings.ToValidUTF8(percent.ReplaceAllStringFunc(raw, func(s string) string {
		n, _ := strconv.ParseUint(s[1:], 16, 8)
		return string([]byte{byte(n)})
	}), "\uFFFD")
}

func links(lines []string) []target {
	var result []target
	var fence string
	for number, line := range lines {
		head := strings.TrimLeft(line, " ")
		marker := ""
		if len(line)-len(head) < 4 && (strings.HasPrefix(head, "```") || strings.HasPrefix(head, "~~~")) {
			i := 0
			for i < len(head) && head[i] == head[0] {
				i++
			}
			marker = head[:i]
		}
		if fence != "" {
			if strings.HasPrefix(marker, fence) && strings.TrimSpace(head[len(marker):]) == "" {
				fence = ""
			}
			continue
		}
		if marker != "" {
			fence = marker
			continue
		}
		for _, m := range link.FindAllStringSubmatch(line, -1) {
			if local := localLink(m[1]); local != "" {
				result = append(result, target{line: number + 1, local: local})
			}
		}
	}
	return result
}

// ignored queries all names in one call, preserving spaces and newlines in paths.
func ignored(root string, paths map[string]bool) (map[string]bool, error) {
	result := map[string]bool{}
	var input bytes.Buffer
	for name := range paths {
		if filepath.IsLocal(name) {
			input.WriteString("./" + filepath.ToSlash(name))
			input.WriteByte(0)
		}
	}
	if input.Len() == 0 {
		return result, nil
	}
	cmd := exec.Command("git", "check-ignore", "--stdin", "-z")
	cmd.Dir = root
	cmd.Stdin = &input
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	var status *exec.ExitError
	if err != nil && !(errors.As(err, &status) && status.ExitCode() == 1) {
		return nil, fmt.Errorf("git check-ignore failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	for _, name := range strings.Split(string(data), "\x00") {
		if name != "" {
			result[filepath.Clean(name)] = true
		}
	}
	return result, nil
}

type page struct {
	name, title string
	links       []target
}

func verify(root string, out io.Writer) error {
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	// WalkDir prunes third-party, built and generated trees before walking them.
	// A readable Markdown source belongs to this checkout, including symlink targets.
	scope, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer scope.Close()
	var paths []string
	sources := map[string]bool{}
	var aliases []string
	err = fs.WalkDir(scope.FS(), ".", func(name string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if slices.Contains(skipped, d.Name()) || under(name, copies) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".md") {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			aliases = append(aliases, name)
		}
		paths = append(paths, name)
		sources[name] = true
		return nil
	})
	if err != nil {
		return err
	}
	hidden, err := ignored(root, sources)
	if err != nil {
		return err
	}
	realNames := map[string]string{}
	targets := map[string]bool{}
	for _, name := range aliases {
		if hidden[name] {
			continue
		}
		target, err := filepath.EvalSymlinks(filepath.Join(root, name))
		if err != nil {
			return err
		}
		real, err := filepath.Rel(root, target)
		if err != nil {
			return err
		}
		if !filepath.IsLocal(real) {
			return fmt.Errorf("%s: Markdown source is outside the checkout", name)
		}
		realNames[name] = real
		targets[real] = true
	}
	hiddenTargets, err := ignored(root, targets)
	if err != nil {
		return err
	}
	var pages []page
	existing := map[string]bool{}
	resolved := map[string]string{}
	var changelog []string
	for _, name := range paths {
		real := name
		if alias, ok := realNames[name]; ok {
			real = alias
		}
		if hidden[name] || hiddenTargets[real] {
			continue
		}
		info, err := scope.Stat(real)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s: Markdown source must be a regular file", name)
		}
		raw, err := scope.ReadFile(real)
		if err != nil {
			return err
		}
		if !utf8.Valid(raw) {
			return fmt.Errorf("%s: invalid UTF-8", name)
		}
		lines := breaks.Split(string(raw), -1)
		if name == "CHANGELOG.md" {
			changelog = lines
		}
		p := page{name: name, links: links(lines)}
		if !under(name, frontmatterTitles) {
			p.title = checkTitle(lines)
		}
		for j, target := range p.links {
			path := target.local
			if !filepath.IsAbs(path) {
				// Joining would clean '..' before following a symlink.
				path = filepath.Join(root, filepath.Dir(name)) + string(os.PathSeparator) + path
			}
			real, ok := resolved[path]
			if !ok {
				value, err := filepath.EvalSymlinks(path)
				if err == nil {
					real, err = filepath.Rel(root, value)
					if err != nil {
						return err
					}
					existing[real] = true
				} else if !errors.Is(err, fs.ErrNotExist) {
					return fmt.Errorf("%s:%d: %w", name, target.line, err)
				}
				resolved[path] = real
			}
			p.links[j].resolved = real
		}
		pages = append(pages, p)
	}
	hidden, err = ignored(root, existing)
	if err != nil {
		return err
	}
	var problems []string
	for _, p := range pages {
		if p.title != "" {
			problems = append(problems, p.name+": "+p.title)
		}
		for _, link := range p.links {
			switch {
			case link.resolved == "":
				problems = append(problems, fmt.Sprintf("%s: line %d: local link target does not exist: %s", p.name, link.line, link.local))
			case hidden[link.resolved]:
				problems = append(problems, fmt.Sprintf("%s: line %d: link to an unversioned internal record: %s", p.name, link.line, link.local))
			}
		}
	}
	if msg := checkChangelog(changelog); msg != "" {
		problems = append(problems, "CHANGELOG.md: "+msg)
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "\n"))
	}
	_, err = fmt.Fprintf(out, "Documentation format OK (%d Markdown files).\n", len(pages))
	return err
}

func verifyCheckout(dir string, out io.Writer) error {
	cmd := exec.Command("git", "rev-parse", "--show-toplevel")
	cmd.Dir = dir
	data, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("locate repository root: %w", err)
	}
	return verify(strings.TrimSuffix(string(data), "\n"), out)
}

func main() {
	if err := verifyCheckout(".", os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
