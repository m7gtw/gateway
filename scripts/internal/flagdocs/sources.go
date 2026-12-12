// Package flagdocs reads the compiled edition catalog and each flag's operator documentation.
package flagdocs

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

type Flag struct {
	ID          string     `json:"id"`
	Group       string     `json:"group"`
	Description string     `json:"description"`
	Fallback    bool       `json:"fallback"`
	Runtime     bool       `json:"runtime"`
	Requires    []string   `json:"requires"`
	RequiresAny [][]string `json:"requires_any"`
	Edition     string     `json:"edition"`
	Integrity   struct {
		Class         string `json:"class"`
		Risk          string `json:"risk"`
		Evidence      string `json:"evidence"`
		NeedsDatabase bool   `json:"needs_database"`
	} `json:"integrity"`
}
type Block struct {
	Page string
	Rows map[string]string
}
type Sources struct {
	Flags   []Flag
	Shipped map[string]bool
	Blocks  map[string][]Block
}

var Rows = []string{"What it does", "Edition", "Default", "When on", "When off", "Requires", "Change it"}
var heading = regexp.MustCompile("^#{2,5} `([a-z0-9_]+)` flag[ \\t]*$")
var anyHeading = regexp.MustCompile(`^#{1,5} `)
var row = regexp.MustCompile(`^\| (What it does|Edition|Default|When on|When off|Requires|Change it) \|(.*)\|[ \t]*$`)
var idPattern = regexp.MustCompile(`^[a-z0-9_]+$`)

// ReadInput reads a caller-selected local input file, including a symlink
// explicitly passed on the CLI. Reject streams before trying to read them.
func ReadInput(file string) ([]byte, error) {
	real, err := filepath.EvalSymlinks(file)
	if err != nil {
		return nil, err
	}
	dir, err := os.OpenRoot(filepath.Dir(real))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	name := filepath.Base(real)
	return ReadText(dir.FS(), name)
}

// ReadText requires a regular, UTF-8 encoded source before parsing it.
func ReadText(tree fs.FS, name string) ([]byte, error) {
	info, err := fs.Stat(tree, name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular file", name)
	}
	raw, err := fs.ReadFile(tree, name)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(raw) {
		return nil, fmt.Errorf("invalid UTF-8 in %s", name)
	}
	return raw, nil
}

func Load(root *os.Root, file string) (Sources, error) {
	var raw []byte
	var err error
	if file != "" {
		raw, err = ReadInput(file)
	} else {
		cmd := exec.Command("go", "run", "./cmd/edition", "-flags")
		cmd.Dir = root.Name()
		var diag bytes.Buffer
		cmd.Stderr = &diag
		raw, err = cmd.Output()
		if err != nil {
			return Sources{}, fmt.Errorf("go run ./cmd/edition -flags: %w: %s", err, diag.String())
		}
	}
	if err != nil {
		return Sources{}, err
	}
	return Read(root.FS(), raw)
}
func Read(tree fs.FS, raw []byte) (Sources, error) {
	var s Sources
	if !utf8.Valid(raw) {
		return s, fmt.Errorf("invalid UTF-8 in feature catalog")
	}
	var records []json.RawMessage
	if err := json.Unmarshal(raw, &records); err != nil {
		return s, err
	}
	if len(records) == 0 {
		return s, fmt.Errorf("empty feature catalog")
	}
	seen := map[string]bool{}
	for _, entry := range records {
		var f Flag
		fields, err := objectFields(entry)
		if err != nil {
			return s, err
		}
		if inner := fields["integrity"]; len(inner) > 0 && string(inner) != "null" {
			if _, err = objectFields(inner); err != nil {
				return s, fmt.Errorf("integrity: %w", err)
			}
		}
		for _, k := range []string{"id", "group", "description", "fallback", "runtime", "requires", "edition"} {
			if len(fields[k]) == 0 || string(fields[k]) == "null" {
				return s, fmt.Errorf("catalog record lacks %s", k)
			}
		}
		if err := json.Unmarshal(entry, &f); err != nil {
			return s, err
		}
		if !idPattern.MatchString(f.ID) || seen[f.ID] || f.Group == "" || (f.Edition != "community" && f.Edition != "enterprise") {
			return s, fmt.Errorf("invalid or duplicate feature %q", f.ID)
		}
		seen[f.ID] = true
		s.Flags = append(s.Flags, f)
	}
	data, err := ReadText(tree, "config/gateway.yaml")
	if err != nil {
		return s, err
	}
	var shipped struct {
		Features map[string]bool `yaml:"features"`
	}
	if err := yaml.Unmarshal(data, &shipped); err != nil {
		return s, err
	}
	if len(shipped.Features) == 0 {
		return s, fmt.Errorf("config/gateway.yaml has no features")
	}
	s.Shipped = shipped.Features
	files, err := fs.Glob(tree, "docs/*.md")
	if err != nil {
		return s, err
	}
	s.Blocks = map[string][]Block{}
	for _, path := range files {
		page := filepath.Base(path)
		if page == "variables.md" || strings.HasPrefix(page, "task-") {
			continue
		}
		raw, err := ReadText(tree, path)
		if err != nil {
			return s, err
		}
		var id string
		var table bool
		var fields map[string]string
		finish := func() {
			if id != "" && table {
				s.Blocks[id] = append(s.Blocks[id], Block{page, fields})
			}
		}
		for line := range strings.SplitSeq(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
			if anyHeading.MatchString(line) {
				finish()
				id = ""
				table = false
				if match := heading.FindStringSubmatch(line); match != nil {
					id = match[1]
					fields = map[string]string{}
				}
				continue
			}
			if id == "" {
				continue
			}
			if strings.Contains(line, "| Field | Value |") {
				table = true
			}
			if m := row.FindStringSubmatch(line); m != nil {
				if _, ok := fields[m[1]]; ok {
					return s, fmt.Errorf("%s: repeated %s row for %s", page, m[1], id)
				}
				fields[m[1]] = strings.TrimSpace(m[2])
			}
		}
		finish()
	}
	return s, nil
}

// encoding/json's struct matching is case-insensitive. Reject duplicate keys and
// aliases before a later property can supersede an earlier canonical value.
func objectFields(raw []byte) (map[string]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	tok, err := d.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, fmt.Errorf("expected a catalog object")
	}
	fields := map[string]json.RawMessage{}
	for d.More() {
		tok, err := d.Token()
		if err != nil {
			return nil, err
		}
		name := tok.(string)
		if strings.ToLower(name) != name || fields[name] != nil {
			return nil, fmt.Errorf("duplicate or noncanonical catalog key %q", name)
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return nil, err
		}
		fields[name] = value
	}
	return fields, nil
}
