package parameters

import (
	"encoding/json"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"go.yaml.in/yaml/v3"
)

func TestConfigWalker(t *testing.T) {
	root := os.DirFS("../../..")
	source, err := fs.ReadFile(root, "internal/config/configuration_inventory_test.go")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`len\(current\) != ([0-9]+)`).FindSubmatch(source)
	if m == nil {
		t.Fatal("missing authoritative inventory count")
	}
	total, err := strconv.Atoi(string(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	all, err := configKeys(root, false)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, k := range all {
		seen[k.Path] = true
	}
	if len(all) != total || len(seen) != total || !seen["storage.database.auto_migrate"] {
		t.Fatal(len(all), len(seen), total)
	}
	const file = "internal/config/config.go"
	const code = "package config\ntype Inline struct { Branding string `yaml:\"branding\"` }\ntype Config struct { Inline `yaml:\",inline\"`; A,B string `yaml:\"pair\"`; Untagged; Meta map[string][]*Model `yaml:\"meta\"`; private int `yaml:\"private\"`; Skip int `yaml:\"-\"` }\ntype Untagged struct { Value int `yaml:\"value\"` }\ntype Model struct { ID string `yaml:\"id\"` }"
	tree := fstest.MapFS{file: {Data: []byte(code)}, "internal/config/config_test.go": {Data: []byte("not Go code")}}
	keys, err := ConfigKeys(tree)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 3 || keys[0].Path != "branding" || !slices.Equal(keys[0].Owners, []string{"Inline", "Config"}) || keys[1].Path != "pair" || keys[2].Path != "meta{}[].id" || keys[2].Owner != "Model" || keys[2].File != file {
		t.Fatalf("%+v", keys)
	}
	tree[file] = &fstest.MapFile{Data: []byte(strings.Replace(code, "Branding string", "Branding *Inline", 1))}
	if _, err := ConfigKeys(tree); err == nil {
		t.Fatal("recursive configuration accepted")
	}
}

func TestGuideReaderRules(t *testing.T) {
	b, err := os.ReadFile("testdata/guide-reader.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Text, Path string
		Tail       int
		Want       bool
	}
	if err = json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		tree := fstest.MapFS{"docs-site/navigation.mjs": {Data: []byte(`const nav={items:["a"]}`)}, "docs/a.md": {Data: []byte(c.Text)}}
		g, err := LoadGuide(tree)
		if err != nil {
			t.Fatal(err)
		}
		if got := g.Key(c.Path, c.Tail); got != c.Want {
			t.Errorf("got %v for %s\n%s", got, c.Path, c.Text)
		}
	}
	root := os.DirFS("../../..")
	real, err := LoadGuide(root)
	if err != nil || len(real.Pages) <= 150 {
		t.Fatal(err)
	}
	tails := ParentTails([]string{"quotas.policies[].disabled", "content_capture.policies[].mode", "models[].id"})
	if tails["models[].id"] != 1 || tails["quotas.policies[].disabled"] != 2 || tails["content_capture.policies[].mode"] != 2 {
		t.Fatal(tails)
	}
}

func TestNativeOpenAPIReader(t *testing.T) {
	source := "anchor: &item {name: id, in: path}\npaths:\n  /api/v1/admin/x:\n    parameters: [*item]\n    put:\n      summary: 'It''s named'\n      description: >-\n        two\n        lines\n      parameters: [{name: key, in: query, description: 'x: y'}]\n"
	tree := fstest.MapFS{"api/openapi.yaml": {Data: []byte(source)}}
	ops, err := Operations(tree)
	if err != nil || len(ops) != 1 || !ops[0].Described || !ops[0].Queries["key"] {
		t.Fatal(ops, err)
	}
	raw, err := os.ReadFile("../../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc object
	if err = yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	feature := obj(obj(doc["paths"])["/api/v1/admin/features/{id}"])
	if field(obj(feature["put"]), "operationId") != "setFeatureOverride" || field(obj(list(feature["parameters"])[0]), "in") != "path" {
		t.Fatal("feature override route malformed")
	}
	ops, err = Operations(os.DirFS("../../.."))
	if err != nil || len(ops) <= 400 {
		t.Fatal(len(ops), err)
	}
}
