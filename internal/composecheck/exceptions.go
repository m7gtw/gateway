package composecheck

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// ExceptionsFile is where accepted findings live, relative to the root.
const ExceptionsFile = ".compose-exceptions.yaml"

// ToolingRoots are the only places an excluded Compose file may live: the
// disposable validation and benchmark tooling, never what ships.
var ToolingRoots = []string{"deploy/validation/", "docs/benchmarks/"}

// Exclusion is a Compose file that is not checked at all, with its reason.
type Exclusion struct {
	Path      string `yaml:"path" json:"path"`
	Statement string `yaml:"statement" json:"statement"`
}

// Exception accepts the findings of one rule at exact places: path#service
// with the number of findings read and accepted there.
type Exception struct {
	ID        string           `yaml:"id"`
	Places    []map[string]int `yaml:"paths"`
	Statement string           `yaml:"statement"`
	counts    map[string]int
}

// Exceptions is the parsed exceptions file.
type Exceptions struct {
	Excluded []Exclusion `yaml:"excluded"`
	Rules    []Exception `yaml:"rules"`
}

// ParseExceptions reads the exceptions file strictly: unknown keys, an
// unknown rule, a place without a service, a count below one, a repeated
// entry or a blank statement are all errors.
func ParseExceptions(data []byte) (Exceptions, error) {
	var e Exceptions
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&e); err != nil {
		return Exceptions{}, fmt.Errorf("%s: %w", ExceptionsFile, err)
	}
	seenPath := map[string]bool{}
	for _, x := range e.Excluded {
		if strings.TrimSpace(x.Statement) == "" {
			return Exceptions{}, fmt.Errorf("%s: exclusion %s has no statement", ExceptionsFile, x.Path)
		}
		if !tooling(x.Path) || seenPath[x.Path] {
			return Exceptions{}, fmt.Errorf("%s: exclusion %q is not one Compose file under %s", ExceptionsFile, x.Path, strings.Join(ToolingRoots, " or "))
		}
		seenPath[x.Path] = true
	}
	seenRule := map[string]bool{}
	for i := range e.Rules {
		r := &e.Rules[i]
		if _, ok := Rules[r.ID]; !ok || seenRule[r.ID] {
			return Exceptions{}, fmt.Errorf("%s: rule %q is unknown or listed twice", ExceptionsFile, r.ID)
		}
		seenRule[r.ID] = true
		if strings.TrimSpace(r.Statement) == "" {
			return Exceptions{}, fmt.Errorf("%s: rule %s has no statement", ExceptionsFile, r.ID)
		}
		if len(r.Places) == 0 {
			return Exceptions{}, fmt.Errorf("%s: rule %s accepts no place", ExceptionsFile, r.ID)
		}
		r.counts = map[string]int{}
		for _, place := range r.Places {
			if len(place) != 1 {
				return Exceptions{}, fmt.Errorf("%s: rule %s: each entry is one path#service: count", ExceptionsFile, r.ID)
			}
			for key, count := range place {
				file, service, ok := strings.Cut(key, "#")
				if !ok || file == "" || service == "" || count < 1 || r.counts[key] != 0 {
					return Exceptions{}, fmt.Errorf("%s: rule %s: %q needs path#service and a count of at least 1, once", ExceptionsFile, r.ID, key)
				}
				r.counts[key] = count
			}
		}
	}
	return e, nil
}

func tooling(p string) bool {
	if p == "" || path.Clean(p) != p || strings.HasPrefix(p, "/") || strings.Contains(p, "..") || !IsComposeFile(p) {
		return false
	}
	for _, root := range ToolingRoots {
		if strings.HasPrefix(p, root) {
			return true
		}
	}
	return false
}

// Stale is an accepted place whose findings are now fewer than it accepts.
type Stale struct {
	Rule     string `json:"rule"`
	Place    string `json:"place"`
	Accepted int    `json:"accepted"`
	Found    int    `json:"found"`
}

// Result is the verdict over every checked file.
type Result struct {
	Files        []string    `json:"files"`
	Excluded     []Exclusion `json:"excluded"`
	Unjustified  []Finding   `json:"unjustified"`
	Accepted     []Finding   `json:"accepted"`
	Stale        []Stale     `json:"stale"`
	StaleExclude []string    `json:"stale_exclusions"`
}

// Passed is true when nothing is unjustified or stale.
func (r Result) Passed() bool {
	return len(r.Unjustified) == 0 && len(r.Stale) == 0 && len(r.StaleExclude) == 0
}

// Evaluate splits the findings into accepted and unjustified. A place with
// more findings than it accepts is wholly unjustified (nothing tells the new
// one apart); one with fewer is stale, as is an exclusion of a file that is
// not there.
func Evaluate(files []string, findings []Finding, e Exceptions) Result {
	res := Result{Files: files, Excluded: e.Excluded, Unjustified: []Finding{}, Accepted: []Finding{}, Stale: []Stale{}, StaleExclude: []string{}}
	found := map[[2]string][]Finding{}
	for _, f := range findings {
		k := [2]string{f.Rule, f.Key()}
		found[k] = append(found[k], f)
	}
	allowed := map[[2]string]int{}
	for _, r := range e.Rules {
		for place, count := range r.counts {
			allowed[[2]string{r.ID, place}] = count
		}
	}
	keys := make([][2]string, 0, len(found))
	for k := range found {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i][1]+keys[i][0] < keys[j][1]+keys[j][0] })
	for _, k := range keys {
		if n, ok := allowed[k]; ok && n == len(found[k]) {
			res.Accepted = append(res.Accepted, found[k]...)
		} else if !ok || n < len(found[k]) {
			res.Unjustified = append(res.Unjustified, found[k]...)
		}
	}
	for k, n := range allowed {
		if have := len(found[k]); have < n {
			res.Stale = append(res.Stale, Stale{Rule: k[0], Place: k[1], Accepted: n, Found: have})
		}
	}
	sort.Slice(res.Stale, func(i, j int) bool {
		return res.Stale[i].Place+res.Stale[i].Rule < res.Stale[j].Place+res.Stale[j].Rule
	})
	return res
}

// Run checks every Compose file of the project inventory (see Select) under
// root, plus generated documents given as name -> content (a Compose file a
// script writes at packaging time, checked under the name it ships as).
func Run(root string, inventory []byte, generated map[string][]byte) (Result, error) {
	data, err := os.ReadFile(filepath.Join(root, ExceptionsFile)) // #nosec G304 -- the project's own exceptions file under the root the gate passes
	if err != nil {
		return Result{}, fmt.Errorf("read %s: %w", ExceptionsFile, err)
	}
	e, err := ParseExceptions(data)
	if err != nil {
		return Result{}, err
	}
	discovered := Select(root, inventory)
	excluded := map[string]bool{}
	for _, x := range e.Excluded {
		excluded[x.Path] = true
	}
	var files []string
	var findings []Finding
	present := map[string]bool{}
	for _, name := range discovered {
		present[name] = true
		if excluded[name] {
			continue
		}
		body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name))) // #nosec G304 -- a tracked project file under the root the gate passes
		if err != nil {
			return Result{}, fmt.Errorf("read %s: %w", name, err)
		}
		f, err := CheckFile(name, body)
		if err != nil {
			return Result{}, err
		}
		files = append(files, name)
		findings = append(findings, f...)
	}
	// The project's own files, never a generated document alone: an
	// inventory that sees no Compose file of the tree is not seeing it.
	if len(files) == 0 {
		return Result{}, errors.New("no Compose file of the project found: the inventory is not seeing the project")
	}
	names := make([]string, 0, len(generated))
	for name := range generated {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if present[name] || excluded[name] {
			return Result{}, errors.New("generated Compose name " + name + " is also a project file or an exclusion")
		}
		f, err := CheckFile(name, generated[name])
		if err != nil {
			return Result{}, err
		}
		files = append(files, name)
		findings = append(findings, f...)
	}
	res := Evaluate(files, findings, e)
	for _, x := range e.Excluded {
		if !present[x.Path] {
			res.StaleExclude = append(res.StaleExclude, x.Path)
		}
	}
	return res, nil
}
