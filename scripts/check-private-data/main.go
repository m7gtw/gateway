// Command check-private-data checks protected data in files and Git commit metadata.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/dlclark/regexp2"
	"github.com/m7gtw/gateway/scripts/internal/privacy"
	"github.com/m7gtw/gateway/scripts/internal/publicfiles"
)

const allowedPath = "scripts/private-data-allowed.txt"

type allowance struct {
	glob privacy.Glob
	line *regexp2.Regexp
}

func allowances(root *os.Root, policyRoot string) ([]allowance, error) {
	data, ok, err := publicfiles.Read(root, allowedPath)
	if err != nil {
		return nil, fmt.Errorf("%s: cannot read the exception policy", allowedPath)
	}
	if !ok && policyRoot != "" && policyRoot != root.Name() {
		source, err := os.OpenRoot(policyRoot)
		if err != nil {
			return nil, fmt.Errorf("%s: cannot read the exception policy", allowedPath)
		}
		defer source.Close()
		data, ok, err = publicfiles.Read(source, allowedPath)
		if err != nil {
			return nil, fmt.Errorf("%s: cannot read the exception policy", allowedPath)
		}
	}
	if !ok {
		return nil, nil
	}
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("%s must be UTF-8", allowedPath)
	}
	var rules []allowance
	for i, raw := range publicfiles.Lines(string(data)) {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		pattern, regex, _ := strings.Cut(line, " ")
		g, err := privacy.PathGlob(pattern)
		if err != nil {
			return nil, fmt.Errorf("%s line %d: %w", allowedPath, i+1, err)
		}
		var re *regexp2.Regexp
		if regex = strings.TrimSpace(regex); regex != "" {
			re, err = privacy.Compile(regex, regexp2.None, privacy.MatchLimit)
			if err != nil {
				return nil, fmt.Errorf("%s line %d: invalid regular expression", allowedPath, i+1)
			}
		}
		rules = append(rules, allowance{g, re})
	}
	return rules, nil
}

type scan struct {
	rules       []rule
	diag        io.Writer
	files, hits int
}

func (s *scan) report(where, label string) { fmt.Fprintf(s.diag, "%s: %s\n", where, label); s.hits++ }
func (s *scan) filesIn(root *os.Root, policyRoot string) error {
	allowed, err := allowances(root, policyRoot)
	if err != nil {
		return err
	}
	files, err := publicfiles.Inventory(root, false, []string{".git"})
	if err != nil {
		return errors.New("cannot list files in the selected tree")
	}
	for i, name := range files {
		var lineRules []*regexp2.Regexp
		skip := false
		for _, e := range allowed {
			if e.glob.Matches(name) {
				if e.line == nil {
					skip = true
					break
				}
				lineRules = append(lineRules, e.line)
			}
		}
		if skip {
			continue
		}
		var pathRules []string
		for _, line := range publicfiles.Lines(name) {
			hits, err := findings(line, s.rules)
			if err != nil {
				return err
			}
			for _, hit := range hits {
				if !slices.Contains(pathRules, hit) {
					pathRules = append(pathRules, hit)
				}
			}
		}
		display := privacy.Display(name, len(pathRules) > 0, i)
		data, regular, err := publicfiles.Read(root, name)
		if err != nil {
			return fmt.Errorf("%s: cannot read Git file", display)
		}
		if !regular {
			continue
		}
		s.files++
		for _, r := range pathRules {
			s.report(display+": file name", r)
		}
		for j, line := range publicfiles.Lines(privacy.Text(data)) {
			hits, err := findings(line, s.rules)
			if err != nil {
				return err
			}
			if len(hits) == 0 {
				continue
			}
			exempt := false
			for _, rx := range lineRules {
				exempt, err = privacy.Match(rx, line)
				if err != nil {
					return err
				}
				if exempt {
					break
				}
			}
			if !exempt {
				for _, r := range hits {
					s.report(fmt.Sprintf("%s:%d", display, j+1), r)
				}
			}
		}
	}
	return nil
}
func run(args []string, env func(string) string, out, diag io.Writer) int {
	f := flag.NewFlagSet("check-private-data", flag.ContinueOnError)
	f.SetOutput(diag)
	dir := f.String("root", "", "Git checkout or exported directory")
	policyRoot := f.String("policy-root", "", "explicit fallback checkout for an exported tree without scanner exceptions")
	required := f.Bool("require-list", false, "require private patterns (always required in CI)")
	commits := f.String("commits", "", "also inspect this Git revision range")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if f.NArg() != 0 {
		return 2
	}
	text, source, err := privacy.ReadList(env, "PRIVATE_DATA_FILE", "PRIVATE_DATA_VALUES")
	if err != nil {
		fmt.Fprintln(diag, "private data:", err)
		return 2
	}
	private, err := privateRules(text)
	if err != nil {
		fmt.Fprintln(diag, "private data:", err)
		return 2
	}
	if len(private) == 0 {
		if *required || env("CI") != "" || env("GITHUB_ACTIONS") != "" {
			fmt.Fprintln(diag, "private data: private list required (PRIVATE_DATA_FILE or PRIVATE_DATA_VALUES)")
			return 2
		}
		fmt.Fprintln(out, "private data: no private list; only the generic shapes were checked")
	}
	if *dir == "" {
		*dir, err = publicfiles.CheckoutRoot(".")
		if err != nil {
			fmt.Fprintln(diag, "cannot locate the checkout")
			return 1
		}
	}
	root, err := os.OpenRoot(*dir)
	if err != nil {
		fmt.Fprintln(diag, "cannot open the requested tree")
		return 1
	}
	defer root.Close()
	s := scan{rules: append(genericRules(), private...), diag: diag}
	if err := s.filesIn(root, *policyRoot); err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	if *commits != "" {
		if err := s.commits(root, *commits); err != nil {
			fmt.Fprintln(diag, err)
			return 1
		}
	}
	if s.hits > 0 {
		fmt.Fprintf(diag, "private data: %d finding(s)\n", s.hits)
		return 1
	}
	fmt.Fprintf(out, "private data OK (%d files, %d generic shapes", s.files, len(s.rules)-len(private))
	if len(private) > 0 {
		fmt.Fprintf(out, ", %d private values from %s", len(private), source)
	}
	fmt.Fprintln(out, ")")
	return 0
}
func main() { os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr)) }
