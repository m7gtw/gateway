// Command check-neutral-names enforces the private product-name rules on Git files.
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
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dlclark/regexp2"
	"github.com/m7gtw/gateway/scripts/internal/publicfiles"
)

const pathsFile = "scripts/neutral-names-allowed-paths.txt"

var printable = regexp.MustCompile("[ -~]{8,}")

type policy struct {
	names   *regexp2.Regexp
	allowed map[string][]*regexp2.Regexp
	count   int
}

func compileRules(text string, limit time.Duration) (policy, error) {
	p := policy{allowed: make(map[string][]*regexp2.Regexp)}
	var names []string
	compile := func(source string) (*regexp2.Regexp, error) {
		re, err := regexp2.Compile(source, regexp2.IgnoreCase)
		if err != nil {
			return nil, errors.New("invalid private regular expression")
		}
		re.MatchTimeout = limit
		return re, nil
	}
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
			rr, err := pythonPattern(rest)
			if err != nil {
				return p, fmt.Errorf("private name entry on line %d: %w", n+1, err)
			}
			names = append(names, "(?:"+rr+")")
		case "allow":
			file, source, _ := strings.Cut(rest, " ")
			if file == "" || strings.TrimSpace(source) == "" {
				return p, fmt.Errorf("incomplete private allow entry on line %d", n+1)
			}
			rr, err := pythonPattern(strings.TrimSpace(source))
			if err != nil {
				return p, fmt.Errorf("private allow entry on line %d: %w", n+1, err)
			}
			re, err := compile(rr)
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
	p.names, err = compile(strings.Join(names, "|"))
	p.count = len(names)
	return p, err
}

// Translate Python's named group syntax and strict end assertion for the Go
// matcher, retaining lookarounds and backreferences in the protected list.
func pythonPattern(pattern string) (string, error) {
	var b strings.Builder
	inside := false
	for i := 0; i < len(pattern); {
		switch {
		case pattern[i] == '\\' && i+1 < len(pattern):
			if !inside && pattern[i+1] == 'Z' {
				b.WriteString(`\z`)
			} else {
				b.WriteString(pattern[i : i+2])
			}
			i += 2
		case !inside && strings.HasPrefix(pattern[i:], "(?P<"):
			b.WriteString("(?<")
			i += 4
		case !inside && strings.HasPrefix(pattern[i:], "(?P="):
			name, _, ok := strings.Cut(pattern[i+4:], ")")
			if !ok || name == "" {
				return "", errors.New("invalid private group reference")
			}
			b.WriteString(`\k<`)
			b.WriteString(name)
			b.WriteByte('>')
			i += len(name) + 5
		default:
			if pattern[i] == '[' {
				inside = true
			}
			if pattern[i] == ']' {
				inside = false
			}
			b.WriteByte(pattern[i])
			i++
		}
	}
	return b.String(), nil
}

func match(re *regexp2.Regexp, s string) (bool, error) {
	yes, err := re.MatchString(s)
	if err != nil {
		return false, errors.New("private regular expression exceeded its evaluation budget")
	}
	return yes, nil
}
func readList(env func(string) string) (string, string, error) {
	if name := env("NEUTRAL_NAMES_FILE"); name != "" {
		resolved, err := filepath.EvalSymlinks(name)
		if errors.Is(err, fs.ErrNotExist) {
			return "", "", nil
		}
		if err != nil {
			return "", "", errors.New("cannot resolve the configured private list")
		}
		root, err := os.OpenRoot(filepath.Dir(resolved))
		if err != nil {
			return "", "", errors.New("cannot open the configured private list")
		}
		defer root.Close()
		b, regular, err := publicfiles.Read(root, filepath.Base(resolved))
		if err != nil {
			return "", "", errors.New("cannot read the configured private list")
		}
		if !regular {
			return "", "", nil
		}
		if !utf8.Valid(b) {
			return "", "", errors.New("the configured private list must be UTF-8")
		}
		return string(b), "NEUTRAL_NAMES_FILE", nil
	}
	if list := env("NEUTRAL_NAMES_LIST"); list != "" {
		return list, "NEUTRAL_NAMES_LIST", nil
	}
	return "", "", nil
}
func allowedPaths(root *os.Root) ([]string, error) {
	b, ok, err := publicfiles.Read(root, pathsFile)
	if err != nil || !ok {
		return nil, err
	}
	if !utf8.Valid(b) {
		return nil, fmt.Errorf("%s must be UTF-8", pathsFile)
	}
	var globs []string
	for _, s := range publicfiles.Lines(string(b)) {
		g, _, _ := strings.Cut(s, "#")
		g = strings.TrimSpace(g)
		if g == "" {
			continue
		}
		// The policy's fnmatch wildcards span slashes, on every supported OS.
		g = strings.NewReplacer("\\", "\\\\", "/", "\x00", "[!", "[^").Replace(g)
		if _, err := path.Match(g, ""); err != nil {
			return nil, fmt.Errorf("%s: malformed glob", pathsFile)
		}
		globs = append(globs, g)
	}
	return globs, nil
}
func textOf(b []byte) string {
	if bytes.IndexByte(b[:min(8192, len(b))], 0) >= 0 {
		return string(bytes.Join(printable.FindAll(b, -1), []byte{'\n'}))
	}
	if utf8.Valid(b) {
		return string(b)
	}
	var text strings.Builder
	for _, c := range b {
		text.WriteRune(rune(c))
	}
	return text.String()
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
		loc := strings.ReplaceAll(name, "/", "\x00")
		if slices.ContainsFunc(globs, func(g string) bool { ok, _ := path.Match(g, loc); return ok }) {
			continue
		}
		files++
		pathMatch, err := match(p.names, name)
		if err != nil {
			return files, hits, err
		}
		display := name
		if quiet && pathMatch {
			display = fmt.Sprintf("[redacted file %d]", i+1)
		}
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
		for j, line := range publicfiles.Lines(textOf(data)) {
			m, err := match(p.names, line)
			if err != nil {
				return files, hits, err
			}
			if !m {
				continue
			}
			allowed := false
			for _, a := range p.allowed[name] {
				allowed, err = match(a, line)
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
	list, source, err := readList(env)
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
	p, err := compileRules(list, 250*time.Millisecond)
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
