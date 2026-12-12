// Command check-neutral-names enforces the private product-name rules on Git files.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dlclark/regexp2"
	"github.com/m7gtw/gateway/scripts/internal/privacy"
	"github.com/m7gtw/gateway/scripts/internal/publicfiles"
)

const pathsFile = "scripts/neutral-names-allowed-paths.txt"

type policy struct {
	names   *regexp2.Regexp
	allowed map[string][]*regexp2.Regexp
	count   int
}

func compileRules(text string, limit time.Duration) (policy, error) {
	p := policy{allowed: make(map[string][]*regexp2.Regexp)}
	var names []string
	for n, raw := range publicfiles.Lines(text) {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		kind, rest, _ := strings.Cut(line, " ")
		rest = strings.TrimSpace(rest)
		switch kind {
		case "name":
			if rest == "" {
				return p, fmt.Errorf("empty private name entry on line %d", n+1)
			}
			names = append(names, "(?:"+rest+")")
		case "allow":
			file, source, _ := strings.Cut(rest, " ")
			if file == "" || strings.TrimSpace(source) == "" {
				return p, fmt.Errorf("incomplete private allow entry on line %d", n+1)
			}
			re, err := privacy.Compile(strings.TrimSpace(source), regexp2.IgnoreCase, limit)
			if err != nil {
				return p, fmt.Errorf("private allow entry on line %d: %w", n+1, err)
			}
			p.allowed[file] = append(p.allowed[file], re)
		}
	}
	if len(names) == 0 {
		return p, errors.New("the list is empty")
	}
	var err error
	p.names, err = privacy.Compile(strings.Join(names, "|"), regexp2.IgnoreCase, limit)
	p.count = len(names)
	return p, err
}

func allowedPaths(root *os.Root) ([]privacy.Glob, error) {
	b, ok, err := publicfiles.Read(root, pathsFile)
	if err != nil || !ok {
		return nil, err
	}
	if !utf8.Valid(b) {
		return nil, fmt.Errorf("%s must be UTF-8", pathsFile)
	}
	var globs []privacy.Glob
	for _, s := range publicfiles.Lines(string(b)) {
		g, _, _ := strings.Cut(s, "#")
		g = strings.TrimSpace(g)
		if g == "" {
			continue
		}
		glob, err := privacy.PathGlob(g)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", pathsFile, err)
		}
		globs = append(globs, glob)
	}
	return globs, nil
}
func check(root *os.Root, p policy, quiet bool, diag io.Writer) (files, hits int, err error) {
	if _, err := root.Stat(".git"); err != nil {
		return 0, 0, errors.New("expected a Git checkout")
	}
	filesList, err := publicfiles.Inventory(root, false, nil)
	if err != nil {
		return 0, 0, err
	}
	globs, err := allowedPaths(root)
	if err != nil {
		return 0, 0, err
	}
	for i, name := range filesList {
		if slices.ContainsFunc(globs, func(g privacy.Glob) bool { return g.Matches(name) }) {
			continue
		}
		files++
		pathMatch, err := privacy.Match(p.names, name)
		if err != nil {
			return files, hits, err
		}
		display := privacy.Display(name, quiet && pathMatch, i)
		data, regular, err := publicfiles.Read(root, name)
		if err != nil {
			return files, hits, fmt.Errorf("%s: cannot read Git file", display)
		}
		if !regular {
			continue
		}
		if pathMatch {
			fmt.Fprintln(diag, display+": the file name")
			hits++
		}
		for j, line := range publicfiles.Lines(privacy.Text(data)) {
			m, err := privacy.Match(p.names, line)
			if err != nil {
				return files, hits, err
			}
			if !m {
				continue
			}
			allowed := false
			for _, a := range p.allowed[name] {
				allowed, err = privacy.Match(a, line)
				if err != nil {
					return files, hits, err
				}
				if allowed {
					break
				}
			}
			if allowed {
				continue
			}
			hits++
			fmt.Fprintf(diag, "%s:%d", display, j+1)
			if !quiet {
				runes := []rune(strings.TrimSpace(line))
				fmt.Fprintf(diag, ": %s", string(runes[:min(120, len(runes))]))
			}
			fmt.Fprintln(diag)
		}
	}
	return files, hits, nil
}
func run(args []string, env func(string) string, out, diag io.Writer) int {
	flags := flag.NewFlagSet("check-neutral-names", flag.ContinueOnError)
	flags.SetOutput(diag)
	required := flags.Bool("require-list", false, "require the private list (always required in CI)")
	dir := flags.String("root", "", "checkout to inspect")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		return 2
	}
	ci := env("CI") != "" || env("GITHUB_ACTIONS") != ""
	list, source, err := privacy.ReadList(env, "NEUTRAL_NAMES_FILE", "NEUTRAL_NAMES_LIST")
	if err != nil {
		fmt.Fprintln(diag, "neutral names:", err)
		return 2
	}
	if source == "" {
		if ci || *required {
			fmt.Fprintln(diag, "neutral names: the private list is required (NEUTRAL_NAMES_LIST or NEUTRAL_NAMES_FILE)")
			return 2
		}
		fmt.Fprintln(out, "SKIP neutral names: no private list configured")
		return 0
	}
	p, err := compileRules(list, privacy.MatchLimit)
	if err != nil {
		fmt.Fprintln(diag, "neutral names:", err)
		return 1
	}
	if *dir == "" {
		*dir, err = publicfiles.CheckoutRoot(".")
		if err != nil {
			fmt.Fprintln(diag, err)
			return 1
		}
	}
	root, err := os.OpenRoot(*dir)
	if err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	defer root.Close()
	files, hits, err := check(root, p, ci, diag)
	if err != nil {
		fmt.Fprintln(diag, "neutral names:", err)
		return 1
	}
	if hits > 0 {
		fmt.Fprintf(diag, "neutral names: %d occurrence(s) in versioned files\n", hits)
		return 1
	}
	fmt.Fprintf(out, "neutral names OK (%d versioned files, %d names from %s)\n", files, p.count, source)
	return 0
}
func main() { os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr)) }
