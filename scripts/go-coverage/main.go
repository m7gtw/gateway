// Command go-coverage merges the statement blocks emitted by sharded Go tests.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var blockLine = regexp.MustCompile(`^(.+):([0-9]+\.[0-9]+,[0-9]+\.[0-9]+) ([0-9]+) ([0-9]+)$`)

type location struct{ file, span string }
type block struct{ statements, count uint64 }
type totals struct {
	Statements uint64  `json:"statements"`
	Covered    uint64  `json:"covered"`
	Percent    float64 `json:"percent"`
}
type profile struct {
	mode   string
	blocks map[location]block
}

func (p *profile) read(r io.Reader) error {
	scanner := bufio.NewScanner(r)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return err
		}
		return errors.New("missing mode header")
	}
	mode, ok := strings.CutPrefix(scanner.Text(), "mode: ")
	mode = strings.TrimSpace(mode)
	if !ok || (mode != "atomic" && mode != "count" && mode != "set") || (p.mode != "" && p.mode != mode) {
		return errors.New("invalid or inconsistent coverage mode")
	}
	p.mode = mode
	for n := 2; scanner.Scan(); n++ {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		m := blockLine.FindStringSubmatch(line)
		if m == nil {
			return fmt.Errorf("line %d: malformed block", n)
		}
		statements, e1 := strconv.ParseUint(m[3], 10, 64)
		count, e2 := strconv.ParseUint(m[4], 10, 64)
		if e1 != nil || e2 != nil {
			return fmt.Errorf("line %d: invalid coverage value", n)
		}
		key := location{m[1], m[2]}
		if old, exists := p.blocks[key]; exists {
			if old.statements != statements {
				return fmt.Errorf("line %d: inconsistent statement count", n)
			}
			if mode == "set" {
				count = max(old.count, count)
			} else {
				if math.MaxUint64-old.count < count {
					return fmt.Errorf("line %d: coverage count overflow", n)
				}
				count += old.count
			}
		}
		p.blocks[key] = block{statements, count}
	}
	return scanner.Err()
}

func percent(covered, statements uint64) float64 {
	if statements == 0 {
		return 0
	}
	return float64(covered) * 100 / float64(statements)
}
func grouped(n uint64) string {
	s := strconv.FormatUint(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
func write(path string, data []byte) error {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close()
	return root.WriteFile(filepath.Base(path), data, 0600)
}
func run(args []string, out io.Writer) error {
	if len(args) < 1 {
		return errors.New("usage: go-coverage PROFILE_DIR --merged FILE --markdown FILE [--json FILE]")
	}
	flags := flag.NewFlagSet("go-coverage", flag.ContinueOnError)
	merged := flags.String("merged", "", "merged Go profile")
	markdown := flags.String("markdown", "", "Markdown summary")
	js := flags.String("json", "", "JSON package totals")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || *merged == "" || *markdown == "" {
		return errors.New("expected --merged and --markdown")
	}
	root, err := os.OpenRoot(args[0])
	if err != nil {
		return err
	}
	defer root.Close()
	names, err := os.ReadDir(args[0])
	if err != nil {
		return err
	}
	p := profile{blocks: make(map[location]block)}
	profiles := 0
	for _, entry := range names {
		if !strings.HasSuffix(entry.Name(), ".out") {
			continue
		}
		f, err := root.Open(entry.Name())
		if err != nil {
			return err
		}
		err = p.read(f)
		closeErr := f.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", entry.Name(), err)
		}
		if closeErr != nil {
			return closeErr
		}
		profiles++
	}
	if profiles == 0 {
		return errors.New("no coverage profile found")
	}
	keys := make([]location, 0, len(p.blocks))
	for k := range p.blocks {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b location) int {
		if c := strings.Compare(a.file, b.file); c != 0 {
			return c
		}
		return strings.Compare(a.span, b.span)
	})
	var mergedText, report bytes.Buffer
	fmt.Fprintf(&mergedText, "mode: %s\n", p.mode)
	packages := map[string]totals{}
	var total totals
	for _, k := range keys {
		b := p.blocks[k]
		fmt.Fprintf(&mergedText, "%s:%s %d %d\n", k.file, k.span, b.statements, b.count)
		pkg := k.file
		if i := strings.LastIndexByte(pkg, '/'); i > 0 {
			pkg = pkg[:i]
		}
		t := packages[pkg]
		if math.MaxUint64-total.Statements < b.statements {
			return errors.New("statement count overflow")
		}
		t.Statements += b.statements
		total.Statements += b.statements
		if b.count > 0 {
			t.Covered += b.statements
			total.Covered += b.statements
		}
		packages[pkg] = t
	}
	total.Percent = percent(total.Covered, total.Statements)
	fmt.Fprintf(&report, "## Go coverage per package\n\nInformational, no floor. %d packages from %d profiles; total **%.1f%%** of %s statements. The fast gate runs without PostgreSQL, so database paths count as uncovered.\n\n| Package | Statements | Covered | Coverage |\n| --- | ---: | ---: | ---: |\n", len(packages), profiles, total.Percent, grouped(total.Statements))
	ordered := make([]string, 0, len(packages))
	for name := range packages {
		ordered = append(ordered, name)
	}
	slices.Sort(ordered)
	for _, name := range ordered {
		t := packages[name]
		pct := percent(t.Covered, t.Statements)
		fmt.Fprintf(&report, "| `%s` | %s | %s | %.1f%% |\n", name, grouped(t.Statements), grouped(t.Covered), pct)
		t.Percent = math.RoundToEven(pct*100) / 100
		packages[name] = t
	}
	if err := write(*merged, mergedText.Bytes()); err != nil {
		return err
	}
	if err := write(*markdown, report.Bytes()); err != nil {
		return err
	}
	if *js != "" {
		data, err := json.MarshalIndent(packages, "", "  ")
		if err != nil {
			return err
		}
		if err := write(*js, append(data, '\n')); err != nil {
			return err
		}
	}
	fmt.Fprintf(out, "go coverage: %d packages, %.1f%% of %d statements\n", len(packages), total.Percent, total.Statements)
	return nil
}
func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "go coverage:", err)
		os.Exit(1)
	}
}
