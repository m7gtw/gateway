// Command check-engine-names checks the names of infrastructure settings at their sources.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/m7gtw/gateway/scripts/internal/featurecatalog"
	"github.com/m7gtw/gateway/scripts/internal/publicfiles"
	"go.yaml.in/yaml/v3"
)

type entry struct{ source, name, file string }
type checker struct {
	root       *os.Root
	allowed    []exception
	used       []bool
	violations map[entry]string
}

func (c *checker) add(source, name, file string) {
	leaf := name
	if source == "helm" || source == "openapi" {
		leaf = name[strings.LastIndexByte(name, '.')+1:]
	}
	word := engineWord(leaf)
	if word == "" {
		return
	}
	permitted := false
	for i, e := range c.allowed {
		if e.source == source && e.nameRE.MatchString(name) && e.fileRE.MatchString(file) {
			c.used[i] = true
			permitted = true
		}
	}
	if !permitted {
		k := entry{source, name, file}
		c.violations[k] = fmt.Sprintf("%s: %s name '%s' carries the engine name '%s'", file, source, name, word)
	}
}
func (c *checker) text(file string) ([]byte, error) {
	b, ok, err := publicfiles.Read(c.root, file)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%s must be a regular file", file)
	}
	if !utf8.Valid(b) {
		return nil, fmt.Errorf("%s must be UTF-8", file)
	}
	return b, nil
}
func (c *checker) walk(top string, visit func(string, fs.DirEntry) error) error {
	_, err := c.root.Stat(top)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return fs.WalkDir(c.root.FS(), top, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return visit(name, d)
	})
}
func (c *checker) registry() error {
	const file = "web/src/parameterCatalog.generated.json"
	b, err := c.text(file)
	if err != nil {
		return err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(b, &doc); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(doc["parameters"], &rows); err != nil || rows == nil {
		return fmt.Errorf("%s: expected parameters list", file)
	}
	for i, row := range rows {
		for _, field := range []string{"key", "group"} {
			var name *string
			if err := json.Unmarshal(row[field], &name); err != nil || name == nil {
				return fmt.Errorf("%s: missing string %s at row %d", file, field, i+1)
			}
			c.add("registry", *name, file)
		}
	}
	return nil
}
func (c *checker) features() error {
	flags, err := featurecatalog.Groups(c.root.FS(), 100)
	if err != nil {
		return err
	}
	for name := range flags {
		c.add("feature", name, "internal/config/config.go")
	}
	return nil
}

func (c *checker) helm() error {
	const file = "deploy/helm/gateway/values.schema.json"
	b, err := c.text(file)
	if err != nil {
		return err
	}
	var walk func(json.RawMessage, string) error
	walk = func(raw json.RawMessage, prefix string) error {
		s := strings.TrimSpace(string(raw))
		if !strings.HasPrefix(s, "{") {
			return nil
		}
		var node map[string]json.RawMessage
		if err := json.Unmarshal(raw, &node); err != nil {
			return err
		}
		var props map[string]json.RawMessage
		if raw, ok := node["properties"]; ok {
			if err := json.Unmarshal(raw, &props); err != nil {
				return err
			}
		}
		for k, child := range props {
			full := prefix + k
			c.add("helm", full, file)
			if err := walk(child, full+"."); err != nil {
				return err
			}
		}
		if err := walk(node["items"], prefix); err != nil {
			return err
		}
		return walk(node["additionalProperties"], prefix)
	}
	if !json.Valid(b) {
		return fmt.Errorf("%s: invalid JSON", file)
	}
	return walk(b, "")
}
func (c *checker) openAPI() error {
	const file = "api/openapi.yaml"
	b, err := c.text(file)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return fmt.Errorf("%s: expected OpenAPI object", file)
	}
	// Mapping keys are parameter names and values are data. A parameter's
	// explicit name property is an exception in path/query/header declarations.
	var walk func(*yaml.Node, string)
	walk = func(node *yaml.Node, prefix string) {
		switch node.Kind {
		case yaml.SequenceNode:
			for _, child := range node.Content {
				parent := prefix
				if child.Kind == yaml.MappingNode && child.Style&yaml.FlowStyle != 0 {
					parent += "[]"
				}
				walk(child, parent)
			}
		case yaml.MappingNode:
			var param, location string
			var blockName bool
			for i := 0; i < len(node.Content); i += 2 {
				k, v := node.Content[i], node.Content[i+1]
				if k.Kind != yaml.ScalarNode {
					continue
				}
				key := k.Value
				full := key
				if prefix != "" {
					full = prefix + "." + key
				}
				if !strings.HasPrefix(key, "/") {
					c.add("openapi", full, file)
				} else if k.Style == 0 {
					// Unquoted route templates are URL values outside the key vocabulary.
					full = prefix
				}
				if key == "name" && v.Kind == yaml.ScalarNode {
					param = v.Value
					blockName = node.Style&yaml.FlowStyle == 0 && prefix != "" && v.Style == 0
				}
				if key == "in" && v.Kind == yaml.ScalarNode {
					location = v.Value
				}
				walk(v, full)
			}
			if param != "" && (blockName || slices.Contains([]string{"query", "path", "header"}, location)) {
				c.add("openapi", prefix+".name="+param, file)
			}
		}
	}
	walk(doc.Content[0], "")
	return nil
}
func audit(root *os.Root, allowed []exception) ([]string, []string, error) {
	c := checker{root, allowed, make([]bool, len(allowed)), map[entry]string{}}
	for _, read := range []func() error{c.goSources, c.deploy, c.registry, c.features, c.helm, c.openAPI} {
		if err := read(); err != nil {
			return nil, nil, err
		}
	}
	var stale []string
	for i, e := range allowed {
		if !c.used[i] {
			stale = append(stale, fmt.Sprintf("%s '%s' in '%s' (%s)", e.source, e.name, e.file, e.reason))
		}
	}
	return slices.Sorted(maps.Values(c.violations)), stale, nil
}
func run(args []string, out, diag io.Writer) int {
	f := flag.NewFlagSet("check-engine-names", flag.ContinueOnError)
	f.SetOutput(diag)
	dir := f.String("root", "", "checkout to inspect")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if f.NArg() != 0 {
		return 2
	}
	var err error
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
	violations, stale, err := audit(root, policy)
	if err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	for _, v := range violations {
		fmt.Fprintln(diag, v)
	}
	for _, s := range stale {
		fmt.Fprintln(diag, "stale allowlist entry, matches nothing:", s)
	}
	if len(violations)+len(stale) > 0 {
		fmt.Fprintln(diag, "engine names: name infrastructure parameters by function (AGENTS.md rule 5); file-specific exceptions require a reason in scripts/check-engine-names/policy.go")
		return 1
	}
	fmt.Fprintln(out, "engine names: no infrastructure parameter is named after an engine")
	return 0
}
func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }
