// Command check-benchmark-site checks rendered numbers against the independent
// reproduction data and, when provided, the original harness snapshots.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

func checkout(cwd string) string {
	for dir := cwd; ; dir = filepath.Dir(dir) {
		if s, err := os.Stat(filepath.Join(dir, "scripts", "check-benchmark-site")); err == nil && s.IsDir() {
			return dir
		}
		if filepath.Dir(dir) == dir {
			return cwd
		}
	}
}
func readFile(name string) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(name))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	b, err := sourceBytes(root, filepath.Base(name), false)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(b) {
		return nil, fmt.Errorf("%s is not valid UTF-8", name)
	}
	return b, nil
}
func execute(htmlFile, dataFile string, dirs []string, out, diag io.Writer) error {
	raw, err := readFile(dataFile)
	if err != nil {
		return err
	}
	var d data
	if err = json.Unmarshal(raw, &d); err != nil {
		return err
	}
	raw, err = readFile(htmlFile)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s not found: build the documentation site first", htmlFile)
	}
	if err != nil {
		return err
	}
	items, err := parsePage(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	var roots []*os.Root
	defer func() {
		for _, r := range roots {
			_ = r.Close()
		}
	}()
	for _, name := range dirs {
		r, err := os.OpenRoot(name)
		if err != nil {
			return err
		}
		roots = append(roots, r)
	}
	r, err := check(items, d, roots)
	if err != nil {
		return err
	}
	if len(r.problems) > 0 {
		fmt.Fprintln(diag, strings.Join(r.problems, "\n"))
		return fmt.Errorf("reproduction page: %d mismatch(es)", len(r.problems))
	}
	against := "reproduction.json"
	if len(dirs) > 0 {
		against = "the raw snapshots in " + strings.Join(dirs, ", ")
	}
	note := ""
	if r.fallback > 0 {
		note = fmt.Sprintf(" (%d entrant(s) or rerun build(s) whose snapshots are in none of those directories compared with reproduction.json)", r.fallback)
	}
	_, err = fmt.Fprintf(out, "reproduction page: %d values match %s%s\n", r.checked, against, note)
	return err
}
func run(args []string, out, diag io.Writer) int {
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	dir := checkout(cwd)
	f := flag.NewFlagSet("check-benchmark-site", flag.ContinueOnError)
	f.SetOutput(diag)
	htmlFile := f.String("html", filepath.Join(dir, "docs-site/dist/benchmarks/reproduction/index.html"), "built reproduction page")
	dataFile := f.String("data", filepath.Join(dir, "docs/benchmarks/reproduction.json"), "reproduction data")
	var dirs []string
	f.Func("snapshots", "directory of raw snapshots (repeatable)", func(s string) error { dirs = append(dirs, s); return nil })
	if err = f.Parse(args); errors.Is(err, flag.ErrHelp) {
		return 0
	} else if err != nil || f.NArg() != 0 {
		return 2
	}
	if err = execute(*htmlFile, *dataFile, dirs, out, diag); err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	return 0
}
func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }
