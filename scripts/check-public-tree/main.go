// Command check-public-tree checks public files, references and contributor guides.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/m7gtw/gateway/scripts/internal/publicfiles"
)

const allowedFile = "scripts/public-tree-allowed.txt"

type check struct {
	root              *os.Root
	allowed           map[string][]string
	exists, generated map[string]bool
	inGit             bool
	issues            []string
}

func (c *check) permits(rel, rule string) bool {
	for _, pattern := range c.allowed[rule] {
		// In this allow list a wildcard spans directory separators.
		ok, _ := path.Match(strings.ReplaceAll(pattern, "/", "\x00"), strings.ReplaceAll(rel, "/", "\x00"))
		if ok {
			return true
		}
	}
	return false
}

func (c *check) present(name string) bool {
	name = path.Clean(name)
	if exists, ok := c.exists[name]; ok {
		return exists
	}
	_, err := c.root.Stat(name)
	c.exists[name] = err == nil
	return err == nil
}

func (c *check) ignored(name string) bool {
	if !c.inGit {
		return false
	}
	if yes, known := c.generated[name]; known {
		return yes
	}
	yes := publicfiles.Git(c.root.Name(), "check-ignore", "-q", "--no-index", "--", name).Run() == nil
	c.generated[name] = yes
	return yes
}

func (c *check) load() error {
	data, ok, err := publicfiles.Read(c.root, allowedFile)
	if err != nil || !ok {
		return err
	}
	for _, line := range publicfiles.Lines(string(data)) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		glob, rule, _ := strings.Cut(line, " ")
		rule = strings.TrimSpace(rule)
		glob = strings.ReplaceAll(glob, "[!", "[^")
		c.allowed[rule] = append(c.allowed[rule], glob)
	}
	return nil
}

func (c *check) filename(rel string) {
	if len(publicfiles.TaskIDs(rel)) > 0 && !c.permits(rel, "task-id") {
		c.issues = append(c.issues, rel+": task-id (file name)")
	}
	if processName.MatchString(rel) && !c.permits(rel, "process-name") {
		c.issues = append(c.issues, rel+": process-name (file name)")
	}
	if privatePath.MatchString(rel) {
		c.issues = append(c.issues, rel+": private-path (file name)")
	}
}

func neighbors(text string, m []int) (rune, rune) {
	left, _ := utf8.DecodeLastRuneInString(text[:m[0]])
	right, _ := utf8.DecodeRuneInString(text[m[1]:])
	return left, right
}

func ptHits(text string, word *regexp.Regexp) int {
	total := 0
	for _, m := range word.FindAllStringIndex(text, -1) {
		left, right := neighbors(text, m)
		if left != '-' && right != '-' && !publicfiles.Word(left) && !publicfiles.Word(right) {
			total++
		}
	}
	return total
}

func ptQuote(line string) bool {
	for _, m := range quoted.FindAllStringSubmatch(line, -1) {
		text := m[1]
		if text == "" {
			text = m[2]
		}
		words := len(wordsInQuote.FindAllStringIndex(text, -1))
		if words < 2 {
			continue
		}
		hits := ptHits(text, portugueseWord) + len(portugueseLetter.FindAllStringIndex(text, -1))
		if hits >= 2 && hits*3 >= words {
			return true
		}
	}
	return false
}

func references(line string) []string {
	var out []string
	for _, m := range link.FindAllStringSubmatch(line, -1) {
		s := m[1]
		if !strings.HasPrefix(s, "http:") && !strings.HasPrefix(s, "https:") && !strings.HasPrefix(s, "mailto:") && !strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "<") {
			out = append(out, s)
		}
	}
	return out
}

func designHit(s string) bool {
	if design.MatchString(s) {
		return true
	}
	for _, m := range designParen.FindAllString(s, -1) {
		if m != "("+"S3)" && m != "("+"S3," {
			return true
		}
	}
	for _, m := range designSection.FindAllStringIndex(s, -1) {
		left, _ := neighbors(s, m)
		if !publicfiles.Word(left) && left != '.' {
			return true
		}
	}
	for _, m := range designSlashes.FindAllStringIndex(s, -1) {
		left, right := neighbors(s, m)
		if !publicfiles.Word(left) && !strings.ContainsRune("/.-", left) && !publicfiles.Word(right) && right != '/' {
			return true
		}
	}
	return false
}

func processHit(s string) bool {
	if process.MatchString(s) {
		return true
	}
	for _, m := range round.FindAllStringIndex(s, -1) {
		if !advisoryPrefix.MatchString(s[:m[0]]) {
			return true
		}
	}
	return false
}

func (c *check) issue(rel string, line int, message string) {
	c.issues = append(c.issues, fmt.Sprintf("%s:%d: %s", rel, line, message))
}

func (c *check) text(rel, text string) {
	md := strings.HasSuffix(rel, ".md")
	isTest := testFile.MatchString(rel)
	history := rel == "CHANGELOG.md" || rel == "RELEASED.md"
	rules := []string{"internal-records", "private-marker", "portuguese-quote", "task-id", "adr-ref", "process-word", "missing-path", "machine-name", "local-time", "empty-section"}
	exempt := map[string]bool{}
	for _, r := range rules {
		exempt[r] = c.permits(rel, r)
	}
	lines := publicfiles.Lines(text)
	for i, line := range lines {
		n := i + 1
		if !exempt["internal-records"] && (strings.Contains(line, "docs/") || strings.Contains(line, ".md")) && records.MatchString(line) {
			c.issue(rel, n, "internal-records")
		}
		if !exempt["private-marker"] && strings.Contains(line, "private-only") && marker.MatchString(line) {
			c.issue(rel, n, "private-marker")
		}
		if !exempt["portuguese-quote"] && strings.ContainsAny(line, "\"“") && (md || commentLine.MatchString(line)) && ptQuote(line) {
			c.issue(rel, n, "portuguese-quote")
		}
		if md && strings.Contains(line, "](") {
			for _, s := range references(line) {
				if !c.present(path.Join(path.Dir(rel), s)) {
					c.issue(rel, n, "dangling-link "+s)
				}
			}
		}
	}
	for i, line := range lines {
		n := i + 1
		if !exempt["task-id"] && len(publicfiles.TaskIDs(line)) > 0 {
			c.issue(rel, n, "task-id")
		}
		lower := strings.ToLower(line)
		capital, hasRound, hasModel := numericLabels(line)

		if !exempt["adr-ref"] && mayDesign(line, lower, capital) && designHit(line) {
			c.issue(rel, n, "adr-ref")
		}
		if !exempt["process-word"] && (hasRound || mentionsProcess(lower)) && processHit(line) {
			c.issue(rel, n, "process-word")
		}
		if !isTest && !exempt["missing-path"] && strings.Contains(line, "/") {
			for _, m := range repoPath.FindAllStringIndex(line, -1) {
				left, _ := neighbors(line, m)
				if publicfiles.Word(left) || strings.ContainsRune("./-", left) {
					continue
				}
				p := line[m[0]:m[1]]
				if !c.present(p) && !c.present(path.Join(path.Dir(rel), p)) && !c.ignored(p) {
					c.issue(rel, n, "missing-path "+p)
				}
			}
		}
		if history && privateHistory.MatchString(line) {
			c.issue(rel, n, "public-history")
		}
		if !exempt["machine-name"] && (hasModel || strings.Contains(lower, "mac") || strings.Contains(lower, "reference "+"host")) && machine.MatchString(line) {
			c.issue(rel, n, "machine-name")
		}
		if !exempt["local-time"] && (strings.Contains(line, ":") || strings.Contains(line, "FixedZone(")) && localStamp.MatchString(line) {
			c.issue(rel, n, "local-time")
		}
		if !exempt["adr-ref"] && strings.Contains(line, "S3") && objectLabel.MatchString(line) && !storage.MatchString(line) {
			c.issue(rel, n, "adr-ref")
		}
	}
	if md && !exempt["empty-section"] {
		c.sections(rel, lines)
	}
}

func (c *check) sections(rel string, lines []string) {
	open, level := 0, 0
	fence := false
	for i, line := range lines {
		if strings.HasPrefix(line, "```") {
			fence = !fence
			open = 0
			continue
		}
		if fence {
			continue
		}
		if h := heading.FindStringSubmatch(line); h != nil {
			if open > 0 && len(h[1]) <= level {
				c.issue(rel, open, "empty-section")
			}
			open, level = i+1, len(h[1])
		} else if strings.TrimSpace(line) != "" {
			open = 0
		}
	}
	if open > 0 {
		c.issue(rel, open, "empty-section")
	}
}

func (c *check) guide(rel, text string) {
	for i, line := range publicfiles.Lines(text) {
		m := guideProcess.FindStringIndex(line)
		if pos, end := publicfiles.FirstPlainTask(line); pos >= 0 && (m == nil || pos < m[0]) {
			m = []int{pos, end}
		}
		if m != nil {
			c.issue(rel, i+1, "agents-process '"+line[m[0]:m[1]]+"'")
		}
		if portugueseLetter.MatchString(line) || ptHits(line, guideWord) > 0 {
			c.issue(rel, i+1, "agents-portuguese")
		}
	}
}

func decode(data []byte) (string, bool) {
	if bytes.IndexByte(data[:min(len(data), 8192)], 0) >= 0 {
		return "", false
	}
	if utf8.Valid(data) {
		return string(data), true
	}
	var out strings.Builder
	out.Grow(len(data))
	for _, b := range data {
		out.WriteRune(rune(b))
	}
	return out.String(), true
}

func audit(root *os.Root, out, diag io.Writer) (int, error) {
	c := check{root: root, allowed: map[string][]string{}, exists: map[string]bool{}, generated: map[string]bool{}}
	c.inGit = c.present(".git")
	if err := c.load(); err != nil {
		return 1, err
	}
	names, err := publicfiles.Inventory(root, false, []string{".git", "node_modules"})
	if err != nil {
		return 1, err
	}
	var files []string
	for _, rel := range names {
		parts := strings.Split(rel, "/")
		if slices.Contains(parts, ".git") || slices.Contains(parts, "node_modules") {
			continue
		}
		info, err := root.Stat(rel)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return 1, err
		}
		if info.Mode().IsRegular() {
			files = append(files, rel)
			c.filename(rel)
		}
	}
	// Scan files independently, then report in Git's sorted order. Each
	// worker caches lookups within the same checkout and caps its own memory
	// at the contents and findings of the file it is currently inspecting.
	type fileResult struct {
		issues  []string
		guide   string
		scanned bool
		err     error
	}
	results := make([]fileResult, len(files))
	workers := min(runtime.GOMAXPROCS(0), 4, len(files))
	var group sync.WaitGroup
	for w := range workers {
		group.Go(func() {
			local := check{root: root, allowed: c.allowed, inGit: c.inGit, exists: map[string]bool{}, generated: map[string]bool{}}
			for i := w; i < len(files); i += workers {
				rel := files[i]
				data, ok, err := publicfiles.Read(root, rel)
				if err != nil {
					results[i].err = err
					continue
				}
				if !ok {
					continue
				}
				isGuide := rel == "AGENTS.md" || strings.HasSuffix(rel, "/AGENTS.md")
				if isGuide && (!utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0) {
					results[i].err = fmt.Errorf("%s: contributor guide must be UTF-8 text", rel)
					continue
				}
				text, ok := decode(data)
				if !ok {
					continue
				}
				local.issues = nil
				local.text(rel, text)
				results[i].issues = local.issues
				results[i].scanned = true
				if isGuide {
					results[i].guide = text
				}
			}
		})
	}
	group.Wait()
	guides := map[string]string{}
	var area []string
	scanned := 0
	for i, r := range results {
		if r.err != nil {
			return 1, r.err
		}
		if !r.scanned {
			continue
		}
		scanned++
		c.issues = append(c.issues, r.issues...)
		rel := files[i]
		if rel == "AGENTS.md" || strings.HasSuffix(rel, "/AGENTS.md") {
			guides[rel] = r.guide
			if rel != "AGENTS.md" {
				area = append(area, rel)
			}
		}
	}

	if text, ok := guides["AGENTS.md"]; !ok {
		c.issues = append(c.issues, "AGENTS.md: missing (the public contributor guide)")
	} else {
		c.guide("AGENTS.md", text)
		linked := map[string]bool{}
		for _, target := range references(text) {
			linked[path.Clean(target)] = true
		}
		for _, name := range area {
			if !linked[name] {
				c.issues = append(c.issues, name+": unlinked-guide (not linked from AGENTS.md)")
			}
		}
		for _, name := range area {
			c.guide(name, guides[name])
		}
	}
	skills, err := fs.Glob(root.FS(), "skills/*/SKILL.md")
	if err != nil {
		return 1, err
	}
	for _, name := range skills {
		data, regular, err := publicfiles.Read(root, name)
		if err != nil {
			return 1, err
		}
		if !regular || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			return 1, fmt.Errorf("%s: skill guide must be UTF-8 text", name)
		}
		c.guide(name, string(data))
	}
	if len(c.issues) > 0 {
		fmt.Fprintln(diag, strings.Join(c.issues, "\n"))
		fmt.Fprintf(diag, "public tree: %d finding(s)\n", len(c.issues))
		return 1, nil
	}
	fmt.Fprintf(out, "public tree OK (%d files)\n", scanned)
	return 0, nil
}

func run(args []string, out, diag io.Writer) int {
	flags := flag.NewFlagSet("check-public-tree", flag.ContinueOnError)
	flags.SetOutput(diag)
	dir := flags.String("root", "", "public tree to inspect")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		return 2
	}
	if *dir == "" {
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
	code, err := audit(root, out, diag)
	if err != nil {
		fmt.Fprintln(diag, err)
	}
	return code
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }
