// Command check-no-local-gate checks tracked text for instructions that run
// the CI gate on a workstation.
package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
)

// Python-style Unicode whitespace and word boundaries are part of the
// documentation check, including non-breaking spaces copied from a web page.
const (
	space    = `[\s\p{Z}\x{0085}\x0b\x1c-\x1f]`
	nonSpace = `[^\s\p{Z}\x{0085}\x0b\x1c-\x1f]`
	endWord  = `(?:[^\pL\pN_]|$)`
)

var rules = []struct {
	name    string
	pattern *regexp.Regexp
}{
	{"launcher-gate", regexp.MustCompile("sandbox\\.py[\"'`]?" + `(?:` + space + `+--?[\pL\pN_-]+(?:[ =]` + nonSpace + `+)?)*` + space + `+gate` + endWord)},
	{"gate-mode", regexp.MustCompile(`--mode[ =](?:local|pre|changed|fast|fix)` + endWord)},
	{"local-gate", regexp.MustCompile("quality-gate\\.sh[\"'`]?" + space + `+(?:local|pre|changed|fix|fast)` + endWord)},
	{"git-hook", regexp.MustCompile(`core\.hooksPath[ =]\.?githooks`)},
}

// Split the same physical lines for CRLF, older text files and Unicode prose.
var lines = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\v", "\n", "\f", "\n",
	"\x1c", "\n", "\x1d", "\n", "\x1e", "\n", "\u0085", "\n", "\u2028", "\n", "\u2029", "\n")

func scanFile(root *os.Root, name string, out io.Writer) (int, error) {
	if strings.HasPrefix(name, ".githooks/") {
		fmt.Fprintf(out, "%s: git-hook (a Git hook directory)\n", name)
		return 1, nil
	}
	if strings.HasPrefix(name, ".github/workflows/") || name == "scripts/check-no-local-gate/main.go" || name == "scripts/check-no-local-gate/main_test.go" {
		return 0, nil
	}
	info, err := root.Stat(name)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, nil
	}
	f, err := root.Open(name)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 8192)
	header, err := r.Peek(8192)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, err
	}
	if bytes.IndexByte(header, 0) >= 0 {
		return 0, nil
	}
	count := 0
	lineNum := 0
	for {
		chunk, err := r.ReadString('\n')
		for line := range strings.SplitSeq(strings.TrimSuffix(lines.Replace(chunk), "\n"), "\n") {
			lineNum++
			for _, rule := range rules {
				if rule.pattern.MatchString(line) {
					fmt.Fprintf(out, "%s:%d: %s\n", name, lineNum, rule.name)
					count++
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return count, nil
		}
		if err != nil {
			return count, err
		}
	}
}

func check(dir string, out io.Writer) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	cmd := exec.Command("git", "ls-files", "-z")
	cmd.Dir = dir
	files, err := cmd.Output()
	if err != nil {
		return err
	}
	count := 0
	for _, name := range bytes.Split(files, []byte{0}) {
		if len(name) == 0 {
			continue
		}
		n, err := scanFile(root, string(name), out)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		count += n
	}
	if count > 0 {
		return fmt.Errorf("no local gate: %d finding(s); see AGENTS.md rules 15 and 16", count)
	}
	return nil
}

func main() {
	top, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err == nil {
		err = check(strings.TrimSuffix(string(top), "\n"), os.Stderr)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("no local gate: nothing offers or instructs one")
}
