package timeoutcheck

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/m7gtw/gateway/internal/config"
)

// A documented timeout key nothing reads is a dead key: an operator raises
// it and nothing changes (one reference gateway documents a cache timeout
// whose consumer reads another, missing key, so setting it has no effect).
// Every key naming a timeout in the shipped configuration (and, in
// config_keys_docs_test.go, in the reference documentation) must be
// (1) decoded by the loader: a field of config.Config under that YAML path,
// which the strict decoder (KnownFields) fills; and (2) consumed: the
// field is read outside internal/config, or by a function of internal/config
// that code outside it calls (a getter such as AdmissionBound), not only by
// the loader's own validation and defaulting.

// loaderEntries are the loader itself: reaching a field only through them
// (validation, defaults) is decoding, not consumption.
var loaderEntries = map[string]bool{"Load": true, "LoadRaw": true}

type configField struct {
	path      string // the YAML path, sequences as name[]
	goName    string // the Go field
	owner     string // the declaring struct, package-qualified
	custom    bool   // a type with its own YAML decoding: nothing deeper to check
	unresolve string // why the path is not a field, or ""
}

var yamlUnmarshaler = reflect.TypeFor[yaml.Unmarshaler]()

// resolveKey follows a YAML path through config.Config's yaml tags.
func resolveKey(path string) configField {
	out := configField{path: path}
	t := reflect.TypeFor[config.Config]()
	segments := strings.Split(path, ".")
	for i, seg := range segments {
		name, list := strings.CutSuffix(seg, "[]")
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if reflect.PointerTo(t).Implements(yamlUnmarshaler) && t.Kind() != reflect.Struct {
			out.custom = true
			return out
		}
		switch t.Kind() {
		case reflect.Map:
			// A dynamic key (a feature flag, a named entry): any name is
			// decoded, and the map's own field is what code reads.
			t = t.Elem()
			out.goName, out.owner = "", ""
		case reflect.Struct:
			field, ok := yamlField(t, name)
			if !ok {
				out.unresolve = "no field of " + t.String() + " is YAML key " + strings.Join(segments[:i+1], ".")
				return out
			}
			out.goName, out.owner = field.Name, t.PkgPath()+"."+t.Name()
			t = field.Type
		default:
			out.unresolve = strings.Join(segments[:i], ".") + " is a " + t.String() + ", not a block"
			return out
		}
		if list {
			for t.Kind() == reflect.Pointer {
				t = t.Elem()
			}
			if t.Kind() != reflect.Slice && t.Kind() != reflect.Array {
				out.unresolve = strings.Join(segments[:i+1], ".") + " is not a list"
				return out
			}
			t = t.Elem()
		}
	}
	return out
}

// yamlField finds the field decoded from key, through inline structs.
func yamlField(t reflect.Type, key string) (reflect.StructField, bool) {
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		tag := field.Tag.Get("yaml")
		name, options, _ := strings.Cut(tag, ",")
		if name == "-" {
			continue
		}
		if strings.Contains(","+options+",", ",inline,") {
			inner := field.Type
			for inner.Kind() == reflect.Pointer {
				inner = inner.Elem()
			}
			if inner.Kind() == reflect.Struct {
				if found, ok := yamlField(inner, key); ok {
					return found, true
				}
			}
			continue
		}
		if name == "" {
			if !field.IsExported() {
				continue
			}
			name = strings.ToLower(field.Name)
		}
		if name == key {
			return field, true
		}
	}
	return reflect.StructField{}, false
}

type yamlKey struct {
	path         string
	line, column int
	sequence     bool // its value is a list
}

// shippedTimeoutKeys lists the keys of a YAML document naming a timeout,
// active or commented out (# key: value, an optional setting shown with
// its default), with their full paths.
func shippedTimeoutKeys(t *testing.T, raw []byte) []string {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var keys []yamlKey
	var walk func(n *yaml.Node, prefix string)
	walk = func(n *yaml.Node, prefix string) {
		switch n.Kind {
		case yaml.DocumentNode:
			for _, c := range n.Content {
				walk(c, prefix)
			}
		case yaml.SequenceNode:
			for _, c := range n.Content {
				walk(c, prefix+"[]")
			}
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				k, v := n.Content[i], n.Content[i+1]
				path := k.Value
				if prefix != "" {
					path = prefix + "." + k.Value
				}
				keys = append(keys, yamlKey{path: path, line: k.Line, column: k.Column, sequence: v.Kind == yaml.SequenceNode})
				walk(v, path)
			}
		}
	}
	walk(&doc, "")
	sort.Slice(keys, func(i, j int) bool { return keys[i].line < keys[j].line })
	var out []string
	for _, k := range keys {
		if strings.Contains(lastSegment(k.path), "timeout") {
			out = append(out, k.path)
		}
	}
	commented := regexp.MustCompile(`^(\s*)#\s?([a-z0-9_]+):(\s|$)`)
	for number, line := range strings.Split(string(raw), "\n") {
		m := commented.FindStringSubmatch(line)
		if m == nil || !strings.Contains(m[2], "timeout") {
			continue
		}
		column, parent := len(m[1])+1, ""
		for i := len(keys) - 1; i >= 0; i-- {
			k := keys[i]
			if k.line > number+1 || k.column > column {
				continue
			}
			if k.column == column {
				parent = parentPath(k.path)
			} else {
				parent = k.path
				if k.sequence {
					parent += "[]"
				}
			}
			break
		}
		path := m[2]
		if parent != "" {
			path = parent + "." + m[2]
		}
		out = append(out, path)
	}
	sort.Strings(out)
	return slicesCompact(out)
}

func lastSegment(path string) string {
	return path[strings.LastIndex(path, ".")+1:]
}

func parentPath(path string) string {
	i := strings.LastIndex(path, ".")
	if i < 0 {
		return ""
	}
	return path[:i]
}

func slicesCompact(sorted []string) []string {
	out := sorted[:0]
	for i, s := range sorted {
		if i == 0 || s != sorted[i-1] {
			out = append(out, s)
		}
	}
	return out
}

// consumption reads the module's production Go code and tells which
// fields some code beyond the loader reads.
type consumption struct {
	readers map[string]map[string]bool // Go field -> "dir\x00function" reading it
	calls   map[string]map[string]bool // internal/config function -> names it mentions
	outside map[string]bool            // names code outside internal/config selects
}

const configDir = "internal/config"

func readConsumption(t *testing.T, root string, fields map[string]bool) *consumption {
	t.Helper()
	c := &consumption{readers: map[string]map[string]bool{}, calls: map[string]map[string]bool{}, outside: map[string]bool{}}
	fset := token.NewFileSet()
	for _, top := range []string{"cmd", "internal", "ee", "extensions"} {
		start := filepath.Join(root, top)
		if _, err := os.Stat(start); err != nil {
			continue
		}
		err := filepath.WalkDir(start, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if entry.Name() == "testdata" || entry.Name() == "node_modules" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			dir := filepath.ToSlash(filepath.Dir(rel))
			inConfig := dir == configDir
			f, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			c.add(f, dir, inConfig, fields)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func (c *consumption) add(f *ast.File, dir string, inConfig bool, fields map[string]bool) {
	for _, d := range f.Decls {
		name := "var"
		if fn, ok := d.(*ast.FuncDecl); ok {
			name = fn.Name.Name
		}
		if inConfig && c.calls[name] == nil {
			c.calls[name] = map[string]bool{}
		}
		skip := map[ast.Node]bool{}
		ast.Inspect(d, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.AssignStmt:
				for _, lhs := range v.Lhs {
					skip[lhs] = true
				}
			case *ast.UnaryExpr:
				if v.Op == token.AND {
					skip[v.X] = true
				}
			case *ast.SelectorExpr:
				if fields[v.Sel.Name] && !skip[v] {
					if c.readers[v.Sel.Name] == nil {
						c.readers[v.Sel.Name] = map[string]bool{}
					}
					c.readers[v.Sel.Name][dir+"\x00"+name] = true
				}
				if !inConfig {
					c.outside[v.Sel.Name] = true
				}
			case *ast.Ident:
				// Every name a config function mentions: a call, or a
				// function passed as a value.
				if inConfig {
					c.calls[name][v.Name] = true
				}
			}
			return true
		})
	}
}

// consumedBy says which reader makes field consumed, or "" when none does.
func (c *consumption) consumedBy(field string) string {
	consuming := map[string]bool{}
	for name := range c.calls {
		if c.outside[name] && token.IsExported(name) && !loaderEntries[name] {
			consuming[name] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for name := range consuming {
			for callee := range c.calls[name] {
				if !consuming[callee] && !loaderEntries[callee] {
					if _, declared := c.calls[callee]; declared {
						consuming[callee], changed = true, true
					}
				}
			}
		}
	}
	readers := make([]string, 0, len(c.readers[field]))
	for reader := range c.readers[field] {
		readers = append(readers, reader)
	}
	sort.Strings(readers)
	for _, reader := range readers {
		dir, function, _ := strings.Cut(reader, "\x00")
		if dir != configDir || consuming[function] {
			return strings.ReplaceAll(reader, "\x00", ".")
		}
	}
	return ""
}

// checkKeysRead fails the test for every key the loader does not decode or
// nothing beyond the loader reads.
func checkKeysRead(t *testing.T, source string, keys []string) {
	t.Helper()
	if len(keys) == 0 {
		t.Fatalf("%s: no timeout key found; the scan is broken", source)
	}
	t.Logf("%s: %d timeout keys: %s", source, len(keys), strings.Join(keys, " "))
	fields := map[string]bool{}
	resolved := map[string]configField{}
	for _, key := range keys {
		f := resolveKey(key)
		resolved[key] = f
		if f.unresolve != "" {
			t.Errorf("%s documents %s, which the loader does not read: %s", source, key, f.unresolve)
			continue
		}
		if !f.custom && f.goName != "" {
			fields[f.goName] = true
		}
	}
	c := readConsumption(t, "../..", fields)
	for _, key := range keys {
		f := resolved[key]
		if f.unresolve != "" || f.custom || f.goName == "" {
			continue
		}
		if by := c.consumedBy(f.goName); by == "" {
			t.Errorf("%s documents %s (%s.%s): the loader decodes it but nothing beyond validation and defaults reads it, a dead key", source, key, f.owner, f.goName)
		}
	}
}

func TestShippedTimeoutKeysAreRead(t *testing.T) {
	raw, err := os.ReadFile("../../config/gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	keys := shippedTimeoutKeys(t, raw)
	for _, want := range []string{"storage.database.admission_timeout", "network.request_timeout", "server.read_timeout"} {
		if !containsString(keys, want) {
			t.Fatalf("config/gateway.yaml: the scan missed %s; it found %v", want, keys)
		}
	}
	checkKeysRead(t, "config/gateway.yaml", keys)
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// TestDeadKeysAreCaught plants each kind of dead key: a path the loader
// does not decode, and a field only the loader's validation reads.
func TestDeadKeysAreCaught(t *testing.T) {
	for _, path := range []string{"storage.database.no_such_timeout", "network.request_timeout.extra", "server[].read_timeout"} {
		if f := resolveKey(path); f.unresolve == "" {
			t.Errorf("%s resolved to %s.%s; the loader cannot read it", path, f.owner, f.goName)
		}
	}
	for path, want := range map[string]string{"server.read_timeout": "ReadTimeout", "models[].attempt_timeout": "AttemptTimeout", "storage.database.admission_timeout": "AdmissionTimeout"} {
		if f := resolveKey(path); f.unresolve != "" || f.goName != want {
			t.Errorf("%s: %+v, want field %s", path, f, want)
		}
	}
	root := writeTree(t, map[string]string{
		"internal/config/c.go": `package config

type Settings struct {
	Used, Dead, ViaGetter, Addressed string
}

func validate(s Settings) error {
	_, _, _ = s.Dead, s.Used, s.ViaGetter
	return nil
}

func Load() error { return validate(Settings{}) }

func (s Settings) Bound() string { return s.inner() }

func (s Settings) inner() string { return s.ViaGetter }

func defaults(s *Settings) { s.Addressed = "1s" }
`,
		"internal/gateway/g.go": `package gateway

func f(s config.Settings) {
	_ = s.Used
	_ = s.Bound()
	_ = config.Load()
	set(&s.Addressed)
	s.Dead = "assigned is not read"
}
`,
	})
	c := readConsumption(t, root, map[string]bool{"Used": true, "Dead": true, "ViaGetter": true, "Addressed": true})
	for field, live := range map[string]bool{"Used": true, "ViaGetter": true, "Dead": false, "Addressed": false} {
		if by := c.consumedBy(field); (by != "") != live {
			t.Errorf("%s: consumed by %q, want consumed %v", field, by, live)
		}
	}
	keys := shippedTimeoutKeys(t, []byte("server:\n  read_timeout: 30s # 5s-5m\n  # idle_timeout: 60s\nmodels:\n  - name: a\n    # attempt_timeout: 20s\nnetwork:\n  request_timeout: 2m\n"))
	if got := strings.Join(keys, " "); got != "models[].attempt_timeout network.request_timeout server.idle_timeout server.read_timeout" {
		t.Fatalf("shipped keys %q", got)
	}
}
