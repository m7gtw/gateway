// Command render-feature-flags renders the operator reference and edition comparison.
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/m7gtw/gateway/scripts/internal/flagdocs"
)

var summary = regexp.MustCompile(`(\*\*(Community|Enterprise)\*\* \()\d+( flags\))`)

func editions(current string, d comparison) (string, error) {
	first := marker
	legacy := strings.Replace(marker, "flags from", "flags.py from", 1)
	if strings.Count(current, marker)+strings.Count(current, legacy) != 1 || strings.Count(current, end) != 1 {
		return "", errors.New("docs/editions.md needs one region for the generated tables")
	}
	if !strings.Contains(current, marker) {
		first = legacy
	}
	if strings.Index(current, first) > strings.Index(current, end) {
		return "", errors.New("docs/editions.md needs one region in order")
	}
	seen := map[string]int{}
	current = summary.ReplaceAllStringFunc(current, func(v string) string {
		parts := summary.FindStringSubmatch(v)
		side := parts[2]
		seen[side]++
		n := d.Community
		if side == "Enterprise" {
			n = d.EnterpriseOnly
		}
		return fmt.Sprintf("%s%d%s", parts[1], n, parts[3])
	})
	if seen["Community"] != 1 || seen["Enterprise"] != 1 {
		return "", errors.New("docs/editions.md: the summary table needs one Community and one Enterprise flag count")
	}
	before, rest, _ := strings.Cut(current, first)
	_, after, _ := strings.Cut(rest, end)
	var s strings.Builder
	s.WriteString(before + marker + "\n\n" + d.Intro + "\n\n")
	marks := map[string]string{"community": "✓", "core": "✓ (core)", "enterprise": "—"}
	for _, g := range d.Groups {
		fmt.Fprintf(&s, "### %s\n\n| Capability | Community | Enterprise |\n| --- | :---: | :---: |\n", g.Name)
		for _, r := range g.Rows {
			fmt.Fprintf(&s, "| [%s](%s) | %s | ✓ |\n", cell(r.Label), r.Href, marks[r.Edition])
		}
		s.WriteByte('\n')
	}
	var c closing
	if err := json.Unmarshal(d.Closing, &c); err != nil {
		return "", err
	}
	fmt.Fprintf(&s, "### %s\n\n| | Community | Enterprise |\n| --- | --- | --- |\n", c.Name)
	for _, r := range c.Rows {
		fmt.Fprintf(&s, "| [%s](%s) | %s | %s |\n", cell(r.Name), r.Href, cell(r.Community), cell(r.Enterprise))
	}
	s.WriteString("\n" + note + "\n\n" + end + after)
	return s.String(), nil
}

type output struct {
	path string
	data []byte
	old  []byte
}

func generate(root *os.Root, flagsFile string) ([]output, int, error) {
	s, err := flagdocs.Load(root, flagsFile)
	if err != nil {
		return nil, 0, err
	}
	decode := func(file string, dst any) error {
		raw, err := flagdocs.ReadText(root.FS(), file)
		if err != nil {
			return err
		}
		if err = json.Unmarshal(raw, dst); err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		return nil
	}
	var caps struct{ Capabilities []capability }
	var plan plans
	if err := decode("docs/edition-capabilities.json", &caps); err != nil {
		return nil, 0, err
	}
	if err := decode("docs/edition-plans.json", &plan); err != nil {
		return nil, 0, err
	}
	d, problems := build(root.FS(), s, caps.Capabilities, plan)
	problems = append(blockIssues(s), problems...)
	if len(problems) > 0 {
		return nil, 0, errors.New("feature flags and their docs disagree:\n  " + strings.Join(problems, "\n  "))
	}
	current, err := flagdocs.ReadText(root.FS(), "docs/editions.md")
	if err != nil {
		return nil, 0, err
	}
	rendered, err := editions(string(current), d)
	if err != nil {
		return nil, 0, err
	}
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.SetIndent("", " ")
	if err := e.Encode(d); err != nil {
		return nil, 0, err
	}
	files := []output{{"docs/variables.md", []byte(variables(s)), nil}, {"docs/editions.md", []byte(rendered), current}, {"docs/edition-comparison.json", b.Bytes(), nil}}
	for i := range files {
		if files[i].old != nil {
			continue
		}
		raw, err := flagdocs.ReadText(root.FS(), files[i].path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, 0, err
		}
		files[i].old = raw
	}
	return files, len(s.Flags), nil
}
func write(root *os.Root, f output) (err error) {
	// Compare again before replacing hand-authored prose around the generated region.
	raw, err := flagdocs.ReadText(root.FS(), f.path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if !bytes.Equal(raw, f.old) {
		return fmt.Errorf("%s changed while rendering", f.path)
	}
	mode := fs.FileMode(0644)
	if info, e := root.Lstat(f.path); e == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s must be a regular file", f.path)
		}
		mode = info.Mode().Perm()
	} else if !errors.Is(e, fs.ErrNotExist) {
		return e
	}
	temp := f.path + "." + rand.Text()
	dest, err := root.OpenFile(temp, os.O_EXCL|os.O_CREATE|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, werr := dest.Write(f.data)
	if err = errors.Join(werr, dest.Close()); err == nil {
		err = root.Rename(temp, f.path)
	}
	if err != nil {
		return errors.Join(err, root.Remove(temp))
	}
	return nil
}
func run(root *os.Root, args []string, out, diag io.Writer) int {
	flags := flag.NewFlagSet("render-feature-flags", flag.ContinueOnError)
	flags.SetOutput(diag)
	check := flags.Bool("check", false, "verify generated pages without writing")
	source := flags.String("flags-json", "", "read a catalog produced by cmd/edition -flags")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		return 2
	}
	files, n, err := generate(root, *source)
	if err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	var stale []string
	for _, f := range files {
		if bytes.Equal(f.data, f.old) {
			continue
		}
		stale = append(stale, f.path)
		if !*check {
			if err := write(root, f); err != nil {
				fmt.Fprintln(diag, err)
				return 1
			}
			fmt.Fprintln(out, "wrote", f.path)
		}
	}
	if *check {
		if len(stale) > 0 {
			fmt.Fprintln(diag, strings.Join(stale, " and ")+" out of date; run "+command)
			return 1
		}
		fmt.Fprintf(out, "feature flags OK: %d flags, each with one block that matches the code; docs/editions.md compares them\n", n)
	}
	return 0
}
func openRepo() (*os.Root, error) {
	dir, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	for {
		if i, e := os.Stat(filepath.Join(dir, "scripts", "render-feature-flags", "main.go")); e == nil && i.Mode().IsRegular() {
			return os.OpenRoot(dir)
		}
		up := filepath.Dir(dir)
		if up == dir {
			return nil, errors.New("cannot locate the gateway checkout")
		}
		dir = up
	}
}
func main() {
	root, err := openRepo()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := run(root, os.Args[1:], os.Stdout, os.Stderr)
	if err := root.Close(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(code)
}
