// Command check-licenses applies the project's license policy to a source SBOM.
package main

import (
	"bytes"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"
)

//go:embed policy.json
var policyJSON []byte

type policy struct {
	Shipped    []string `json:"shipped"`
	Extra      []string `json:"build_only_extra"`
	BuildRoots []string `json:"build_only_roots"`
	OwnPURLs   []string `json:"own_purls"`
	Verified   map[string]struct {
		Licenses []string `json:"licenses"`
		Source   string   `json:"source"`
	} `json:"verified"`
}

type licenseChoice struct {
	Expression *string                   `json:"expression"`
	License    struct{ ID, Name string } `json:"license"`
}

type component struct {
	Name       string                         `json:"name"`
	PURL       string                         `json:"purl"`
	Licenses   []licenseChoice                `json:"licenses"`
	Properties []struct{ Name, Value string } `json:"properties"`
}

func (c component) licenses() []string {
	var ids []string
	for _, choice := range c.Licenses {
		if choice.Expression != nil {
			// Previously verified expressions require every alternative to be allowed.
			for _, term := range strings.Split(strings.ReplaceAll(*choice.Expression, " OR ", " AND "), " AND ") {
				ids = append(ids, strings.Trim(term, "() "))
			}
			continue
		}
		id := choice.License.ID
		if id == "" {
			id = choice.License.Name
		}
		if id != "" && !strings.HasPrefix(id, "sha256:") {
			ids = append(ids, id)
		}
	}
	return ids
}

func (c component) buildOnly(roots []string) bool {
	found := false
	for _, prop := range c.Properties {
		if !strings.HasPrefix(prop.Name, "syft:location:") || !strings.HasSuffix(prop.Name, ":path") {
			continue
		}
		// A dependency that also occurs in a shipped tree gets the shipped policy.
		if !slices.ContainsFunc(roots, func(root string) bool { return strings.HasPrefix(prop.Value, root) }) {
			return false
		}
		found = true
	}
	return found
}

func (p policy) evaluate(components []component) (rows, violations []string) {
	for _, c := range components {
		identity, _, _ := strings.Cut(c.PURL, "?")
		identity, _, _ = strings.Cut(identity, "#")
		if at := strings.LastIndexByte(identity, '@'); at > strings.LastIndexByte(identity, '/') {
			identity = identity[:at]
		}
		if c.PURL == "" || slices.Contains(p.OwnPURLs, identity) {
			continue
		}
		build := c.buildOnly(p.BuildRoots)
		scope := "shipped"
		if build {
			scope = "build"
		}
		ids := c.licenses()
		if len(ids) == 0 {
			ids = p.Verified[c.PURL].Licenses
		}
		label := strings.Join(ids, " AND ")
		if len(ids) == 0 {
			label = "-"
			violations = append(violations, c.PURL+": no declared license")
		}
		rows = append(rows, scope+"\t"+c.PURL+"\t"+label)
		for _, id := range ids {
			if !slices.Contains(p.Shipped, id) && !(build && slices.Contains(p.Extra, id)) {
				violations = append(violations, fmt.Sprintf("%s: %s is not allowed for %s components", c.PURL, id, scope))
			}
		}
	}
	slices.Sort(rows)
	return rows, violations
}

// Check decision fields at the levels of the CycloneDX document the gate reads.
// The standard decoder otherwise accepts "PURL" in place of "purl" and uses the
// last duplicate key. Unrelated CycloneDX metadata stays forward-compatible.
func validateObject(data []byte, level string) error {
	fields := map[string][]string{
		"bom":       {"bomFormat", "components"},
		"component": {"name", "purl", "licenses", "properties"},
		"choice":    {"expression", "license"},
		"license":   {"id", "name"},
		"property":  {"name", "value"},
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return fmt.Errorf("invalid %s object", level)
	}
	seen := make(map[string]bool)
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := tok.(string)
		if !ok || seen[key] {
			return fmt.Errorf("duplicate or invalid %s key", level)
		}
		seen[key] = true
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return err
		}
		for _, known := range fields[level] {
			if key != known && strings.EqualFold(key, known) {
				return fmt.Errorf("unexpected casing in %s.%s", level, known)
			}
		}
		child := ""
		switch {
		case level == "bom" && key == "components":
			child = "component"
		case level == "component" && key == "licenses":
			child = "choice"
		case level == "component" && key == "properties":
			child = "property"
		case level == "choice" && key == "license":
			if err := validateObject(raw, "license"); err != nil {
				return err
			}
		}
		if child != "" {
			var items []json.RawMessage
			if err := json.Unmarshal(raw, &items); err != nil {
				return err
			}
			for _, item := range items {
				if err := validateObject(item, child); err != nil {
					return err
				}
			}
		}
	}
	_, err := dec.Token()
	return err
}

// Current release source SBOMs are under 8 MiB. Read a regular file with
// headroom for growth and do not block if its name is swapped for a FIFO.
func readSBOM(root *os.Root, name string) ([]byte, error) {
	const limit = 128 << 20
	before, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Size() > limit {
		return nil, fmt.Errorf("invalid SBOM file type or size")
	}
	flags := os.O_RDONLY
	if runtime.GOOS != "windows" {
		flags |= syscall.O_NONBLOCK
	}
	f, err := root.OpenFile(name, flags, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	after, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(before, after) || !after.Mode().IsRegular() || after.Size() > limit {
		return nil, fmt.Errorf("SBOM changed while opening")
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > limit || !utf8.Valid(raw) {
		return nil, fmt.Errorf("invalid SBOM size or UTF-8")
	}
	return raw, nil
}

func check(path string, out, diag io.Writer) (int, error) {
	var p policy
	if err := json.Unmarshal(policyJSON, &p); err != nil {
		return 2, err
	}
	dir, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return 2, err
	}
	defer dir.Close()
	name := filepath.Base(path)
	if name == "licenses.tsv" {
		return 2, fmt.Errorf("the SBOM and its output must be different files")
	}
	data, err := readSBOM(dir, name)
	if err != nil {
		return 2, err
	}
	var bom struct {
		Format     string      `json:"bomFormat"`
		Components []component `json:"components"`
	}
	if err = validateObject(data, "bom"); err != nil {
		return 2, err
	}
	if err = json.Unmarshal(data, &bom); err != nil {
		return 2, err
	}
	if bom.Format != "CycloneDX" || len(bom.Components) == 0 {
		return 2, fmt.Errorf("expected a nonempty CycloneDX component inventory")
	}
	rows, violations := p.evaluate(bom.Components)
	report := []byte("scope\tpurl\tlicense\n" + strings.Join(rows, "\n") + "\n")
	// Replace the report only after every byte has been written, even during retries.
	tempName := ".licenses-" + rand.Text() + ".tsv"
	tmp, err := dir.OpenFile(tempName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return 2, err
	}
	defer dir.Remove(tempName)
	_, err = tmp.Write(report)
	closeErr := tmp.Close()
	if err != nil {
		return 2, err
	}
	if closeErr != nil {
		return 2, closeErr
	}
	if err = dir.Rename(tempName, "licenses.tsv"); err != nil {
		return 2, err
	}
	for _, violation := range violations {
		fmt.Fprintln(diag, violation)
	}
	fmt.Fprintf(out, "licenses: %d components checked, %d violations\n", len(rows), len(violations))
	if len(violations) > 0 {
		return 1, nil
	}
	return 0, nil
}

func main() {
	path := "test-results/security/sbom-source.cdx.json"
	switch len(os.Args) {
	case 1:
	case 2:
		path = os.Args[1]
	default:
		fmt.Fprintln(os.Stderr, "usage: check-licenses [source-sbom.json]")
		os.Exit(2)
	}
	status, err := check(path, os.Stdout, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(status)
}
