package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/m7gtw/gateway/scripts/internal/consolefields"
	"github.com/m7gtw/gateway/scripts/internal/parameters"
)

const catalogPath = "web/src/parameterCatalog.generated.json"
const baselinePath = "scripts/config-parity-baseline.json"

//go:embed parity-exceptions.json
var parityPolicy []byte

func parityExceptions() ([]exception, error) {
	var entries []struct {
		Surface, Reason string
		Names           []string
	}
	decoder := json.NewDecoder(bytes.NewReader(parityPolicy))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&entries); err != nil {
		return nil, err
	}
	result := make([]exception, 0, len(entries))
	for _, e := range entries {
		if e.Surface != "api" && e.Surface != "console" {
			return nil, fmt.Errorf("unknown parity exception surface: %s", e.Surface)
		}
		result = append(result, exception{e.Surface, e.Names, e.Reason})
	}
	return result, nil
}

func sourceText(tree fs.FS, name string) ([]byte, error) {
	info, err := fs.Stat(tree, name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	b, err := fs.ReadFile(tree, name)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(b) {
		return nil, fmt.Errorf("%s is not valid UTF-8", name)
	}
	return b, nil
}

func registry(tree fs.FS) (map[string]bool, error) {
	b, err := sourceText(tree, catalogPath)
	if err != nil {
		return nil, err
	}
	var document map[string]json.RawMessage
	if err = json.Unmarshal(b, &document); err != nil {
		return nil, err
	}
	var rows []map[string]json.RawMessage
	if err = json.Unmarshal(document["parameters"], &rows); err != nil || rows == nil {
		return nil, errors.New(catalogPath + ": expected parameters list")
	}
	names := map[string]bool{}
	for i, row := range rows {
		var name string
		if err = json.Unmarshal(row["key"], &name); err != nil || name == "" {
			return nil, fmt.Errorf("%s: missing parameter key at row %d", catalogPath, i+1)
		}
		names[name] = true
	}
	return names, nil
}

func registered(names map[string]bool, key string) bool {
	if names[key] {
		return true
	}
	for i, c := range key {
		if (c == '.' || strings.HasPrefix(key[i:], "[]") || strings.HasPrefix(key[i:], "{}")) && names[key[:i]] {
			return true
		}
	}
	return false
}

var declarations = regexp.MustCompile(`(^|/)(api|endpointCatalog)\.ts$|Types?\.ts$|(^|/)types\.ts$`)

func consoleUses(tree fs.FS) ([]consolefields.Uses, error) {
	var modules []consolefields.Uses
	err := fs.WalkDir(tree, "web/src", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || strings.Contains(entry.Name(), ".test.") || declarations.MatchString(name) || path.Ext(name) != ".ts" && path.Ext(name) != ".tsx" {
			return nil
		}
		b, err := sourceText(tree, name)
		if err != nil {
			return err
		}
		modules = append(modules, consolefields.Analyze(string(b)))
		return nil
	})
	return modules, err
}

func collectParity(tree fs.FS) (*report, error) {
	keys, err := parameters.ConfigKeys(tree)
	if err != nil {
		return nil, err
	}
	reg, err := registry(tree)
	if err != nil {
		return nil, err
	}
	api, err := parameters.OpenAPISchemaFields(tree)
	if err != nil {
		return nil, err
	}
	modules, err := consoleUses(tree)
	if err != nil {
		return nil, err
	}
	r := &report{gaps: map[key]detail{}, counts: map[string]int{"api": len(keys), "console": len(keys)}}
	for _, k := range keys {
		if registered(reg, k.Path) {
			continue
		}
		parts := strings.Split(strings.NewReplacer("[]", "", "{}", "").Replace(k.Path), ".")
		leaf := parts[len(parts)-1]
		parent := ""
		if len(parts) > 1 {
			parent = parts[len(parts)-2]
		}
		why := detail{parts[0], fmt.Sprintf("%s, %s:%d", k.Owner, k.File, k.Line)}
		if !api.Has(k.Owners, parent, leaf) {
			r.gaps[key{"api", k.Path}] = why
		}
		var control bool
		for _, u := range modules {
			if u.Fields[leaf] && (parent == "" || u.Identifiers[parent]) {
				control = true
				break
			}
		}
		if !control {
			r.gaps[key{"console", k.Path}] = why
		}
	}
	return r, nil
}

func configGate(dir string, env func(string) string) gate {
	return gate{name: "config parity", surfaces: paritySurfaces, collect: collectParity,
		advice: "give the parameter its admin API field (api/openapi.yaml) and its console control under the same name, or document an exact exception in scripts/check-docs-coverage/parity-exceptions.json",
		after: func(tree fs.FS, r *report) error {
			b, err := readBaseline(tree)
			if err != nil {
				return err
			}
			r.baseline(b)
			ratchet := ratchet{dir: dir}
			ratchet.selectBase(env)
			if err := ratchet.compare(b); err != nil {
				return err
			}
			r.stale = append(r.stale, ratchet.failures...)
			r.note = fmt.Sprintf("; %d known gaps held by %s of known work; %s", len(b), baselinePath, strings.Join(ratchet.notes, "; "))
			return nil
		},
	}
}
