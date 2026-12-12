// Command go-test-shards inventories packages and executes a bounded, deterministic
// portion of their tests, including every example and fuzz seed in the gateway.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/token"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const gateway = "github.com/m7gtw/gateway/internal/gateway"
const groupSize = 64
const runnable = "^(Test|Example|Fuzz)"

var importPath = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._~/-]*$`)
var footer = regexp.MustCompile(`^ok\s+` + regexp.QuoteMeta(gateway) + `\s+(?:[0-9]+(?:\.[0-9]+)?s|\(cached\))$`)

type inventory struct {
	Gateway  string     `json:"gateway_package"`
	Packages []string   `json:"other_packages"`
	Groups   [][]string `json:"groups"`
	// A selected shard retains its group numbers in the original inventory.
	Numbers *[]int `json:"group_numbers,omitempty"`
	Total   *int   `json:"group_total,omitempty"`
}
type commandOutput func(...string) ([]byte, error)

func validPackage(p string) bool {
	if !importPath.MatchString(p) {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}
func records(b []byte) []string {
	text := strings.TrimSuffix(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}
func discover(output commandOutput, flags []string, only map[string]bool) (inventory, error) {
	inv := inventory{Gateway: gateway, Packages: []string{}, Groups: [][]string{}}
	list := []string{"list"}
	if slices.Contains(flags, "-race") {
		list = append(list, "-race")
	}
	data, err := output(append(list, "./...")...)
	if err != nil {
		return inv, fmt.Errorf("Go package inventory: %w", err)
	}
	known := map[string]bool{}
	for _, p := range records(data) {
		if known[p] || !validPackage(p) {
			return inv, errors.New("invalid or duplicate Go package")
		}
		known[p] = true
		if p != gateway && (only == nil || only[p]) {
			inv.Packages = append(inv.Packages, p)
		}
	}
	if !known[gateway] {
		return inv, errors.New("gateway missing from Go package inventory")
	}
	slices.Sort(inv.Packages)
	if only != nil {
		if len(only) == 0 {
			return inv, errors.New("no packages selected")
		}
		for p := range only {
			if !known[p] {
				return inv, fmt.Errorf("unknown selected package %q", p)
			}
		}
		if !only[gateway] {
			return inv, nil
		}
	}
	list = append([]string{"test"}, flags...)
	list = append(list, "-list", runnable, gateway)
	data, err = output(list...)
	if err != nil {
		return inv, fmt.Errorf("Go test inventory: %w", err)
	}
	names := records(data)
	if len(names) < 2 || !footer.MatchString(names[len(names)-1]) {
		return inv, errors.New("missing runnable tests or successful package summary")
	}
	names = names[:len(names)-1]
	slices.Sort(names)
	for i, name := range names {
		if !token.IsIdentifier(name) || i > 0 && name == names[i-1] || !(strings.HasPrefix(name, "Test") || strings.HasPrefix(name, "Example") || strings.HasPrefix(name, "Fuzz")) {
			return inv, fmt.Errorf("invalid or duplicate runnable function %q", name)
		}
	}
	for part := range slices.Chunk(names, groupSize) {
		inv.Groups = append(inv.Groups, part)
	}
	return inv, nil
}
func selection(raw []byte) (map[string]bool, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	only, ok := doc["go_unit"]
	if !ok {
		return nil, errors.New("missing go_unit selection")
	}
	var all string
	if json.Unmarshal(only, &all) == nil && all == "all" {
		return nil, nil
	}
	var names []string
	if err := json.Unmarshal(only, &names); err != nil || names == nil {
		return nil, errors.New("invalid go_unit selection")
	}
	selected := map[string]bool{}
	for _, p := range names {
		if !validPackage(p) {
			return nil, fmt.Errorf("invalid package %q", p)
		}
		selected[p] = true
	}
	return selected, nil
}

type shard struct{ index, count int }

var spec = regexp.MustCompile(`^([1-9][0-9]?)/([1-9][0-9]?)$`)

func parseShard(s string) (shard, error) {
	m := spec.FindStringSubmatch(s)
	if m != nil {
		k, _ := strconv.Atoi(m[1])
		n, _ := strconv.Atoi(m[2])
		if k <= n && n <= 64 {
			return shard{k, n}, nil
		}
	}
	return shard{}, errors.New("expected K/N with 1 <= K <= N <= 64")
}

type weights struct {
	Packages map[string]float64
	Groups   map[string]float64
}

func readInput(file string) ([]byte, error) {
	resolved, err := filepath.EvalSymlinks(file)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Dir(resolved))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	name := filepath.Base(resolved)
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("expected a regular file: %s", file)
	}
	return root.ReadFile(name)
}
func readWeights(file string) (weights, error) {
	var w weights
	data, err := readInput(file)
	if errors.Is(err, fs.ErrNotExist) {
		return w, nil
	}
	if err != nil {
		return w, err
	}
	// Metadata such as the source description is outside the numeric tables.
	var tables map[string]json.RawMessage
	if err = json.Unmarshal(data, &tables); err != nil {
		return w, err
	}
	for _, name := range []string{"packages", "gateway_groups"} {
		var table map[string]*float64
		if err := json.Unmarshal(tables[name], &table); err != nil || table == nil {
			return w, fmt.Errorf("invalid %s time table", name)
		}

		values := map[string]float64{}
		for k, n := range table {
			if n == nil || *n < 0 || math.IsInf(*n, 0) || math.IsNaN(*n) {
				return w, fmt.Errorf("invalid %s time for %q", name, k)
			}
			values[k] = *n
		}
		if name == "packages" {
			w.Packages = values
		} else {
			w.Groups = values
		}
	}
	return w, nil
}
func assign(inv inventory, s shard, w weights) (inventory, error) {
	type unit struct {
		weight float64
		group  bool
		index  int
	}
	units := make([]unit, 0, len(inv.Packages)+len(inv.Groups))
	fallback := func(table map[string]float64) float64 {
		values := make([]float64, 0, len(table))
		for _, v := range table {
			values = append(values, v)
		}
		if len(values) == 0 {
			return 1
		}
		slices.Sort(values)
		return values[len(values)/2]
	}
	medianPkg, medianGroup := fallback(w.Packages), fallback(w.Groups)
	for i, p := range inv.Packages {
		v, ok := w.Packages[p]
		if !ok {
			v = medianPkg
		}
		units = append(units, unit{v, false, i})
	}
	for i := range inv.Groups {
		v, ok := w.Groups[strconv.Itoa(i+1)]
		if !ok {
			v = medianGroup
		}
		units = append(units, unit{v, true, i})
	}
	// Stable sorting preserves package-before-group and inventory order for ties.
	slices.SortStableFunc(units, func(a, b unit) int {
		if a.weight > b.weight {
			return -1
		}
		if a.weight < b.weight {
			return 1
		}
		return 0
	})
	loads := make([]float64, s.count)
	packages := make([]bool, len(inv.Packages))
	groups := make([]bool, len(inv.Groups))
	for _, u := range units {
		k := 0
		for i := 1; i < len(loads); i++ {
			if loads[i] < loads[k] {
				k = i
			}
		}
		loads[k] += u.weight
		if k == s.index-1 {
			if u.group {
				groups[u.index] = true
			} else {
				packages[u.index] = true
			}
		}
	}
	numbers := []int{}
	total := len(inv.Groups)
	out := inventory{Gateway: gateway, Packages: []string{}, Groups: [][]string{}, Numbers: &numbers, Total: &total}
	for i, p := range inv.Packages {
		if packages[i] {
			out.Packages = append(out.Packages, p)
		}
	}
	for i, g := range inv.Groups {
		if groups[i] {
			out.Groups = append(out.Groups, g)
			numbers = append(numbers, i+1)
		}
	}
	if len(out.Packages)+len(out.Groups) == 0 {
		return out, errors.New("shard has nothing to run")
	}
	return out, nil
}
