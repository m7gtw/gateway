package main

import (
	"bytes"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func parityFixture(t *testing.T) fstest.MapFS {
	t.Helper()
	tree := fixture(t)
	var web map[string]string
	readFixture(t, "parity-console.json", &web)
	for p, s := range web {
		tree[p] = &fstest.MapFile{Data: []byte(s)}
	}
	return tree
}

func TestParityCoverage(t *testing.T) {
	base := parityFixture(t)
	var cases []struct {
		Name  string
		Edits []edit
		Gaps  []struct{ Surface, Name string }
	}
	readFixture(t, "parity-scenarios.json", &cases)
	if len(cases) < 20 {
		t.Fatal("incomplete parity examples", len(cases))
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			tree := maps.Clone(base)
			for _, e := range c.Edits {
				apply(t, tree, e)
			}
			r, err := collectParity(tree)
			if err != nil {
				t.Fatal(err)
			}
			want := baseline{}
			for _, k := range c.Gaps {
				want[key{k.Surface, k.Name}] = true
			}
			got := baseline{}
			for k := range r.gaps {
				got[k] = true
			}
			if !maps.Equal(got, want) {
				t.Fatalf("gaps=%v; want=%v", got, want)
			}
		})
	}
}

func TestParityReportsAndInputs(t *testing.T) {
	dir := t.TempDir()
	g := configGate(dir, func(string) string { return "" })
	tree := parityFixture(t)
	const cfg = "internal/config/config.go"
	const field = "URLEnv string `yaml:\"url_env\"`"
	apply(t, tree, edit{cfg, field, field + "\n\tPoolSize int `yaml:\"pool_size\"`"})
	var out, diag bytes.Buffer
	if code := g.run(tree, []string{"--report"}, nil, nil, &out, &diag); code != 0 || !strings.Contains(out.String(), "cache_backend.pool_size  -- CacheConfig, internal/config/config.go") {
		t.Fatalf("%d %s %s", code, &out, &diag)
	}
	if code := g.run(tree, nil, nil, nil, &out, &diag); code != 1 || !strings.Contains(diag.String(), "[console] 1 gap(s) of 7 checked") {
		t.Fatalf("%d %s", code, &diag)
	}
	if _, err := g.check(tree, map[string]int{"api": 900}, nil); err == nil {
		t.Fatal("source floor ignored")
	}
	tree[baselinePath] = &fstest.MapFile{Data: []byte(`{"api":["cache_backend.pool_size"],"console":["cache_backend.pool_size"]}`)}
	r, err := g.check(tree, nil, nil)
	if err != nil || len(r.gaps)+len(r.stale) > 0 {
		t.Fatal(r, err)
	}
	r, err = g.check(tree, nil, []exception{{"api", []string{"cache_backend.pool_size"}, "test exception"}})
	if err != nil || len(r.stale) != 1 || !strings.Contains(r.stale[0], "only shrinks") {
		t.Fatal(r, err)
	}
	for _, raw := range []string{`{"a":[]}`, `{"api":null}`, `{"api":"x"}`, `{"api":["b","a"]}`, `{"api":["a","a"]}`, `{"api":[],"api":[]}`, `{} {}`, `null`, string([]byte{0xff})} {
		if _, err := parseBaseline([]byte(raw)); err == nil {
			t.Errorf("accepted malformed baseline %q", raw)
		}
	}
	bad := maps.Clone(tree)
	bad[catalogPath] = &fstest.MapFile{Data: []byte(`{"PARAMETERS":[{"key":"a"}]}`)}
	if _, err = registry(bad); err == nil {
		t.Fatal("unexpected case alias accepted")
	}
	if _, err = parityExceptions(); err != nil {
		t.Fatal(err)
	}
}

func TestCatalogReaderIndependentFromWorkingDirectory(t *testing.T) {
	module := t.TempDir()
	dir := filepath.Join(module, "internal", "config")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.go"), []byte("package config\nconst ID=\"named\"\nvar FeatureCatalog=[]FeatureDefinition{{ID,\"Group\",\"text\"},{\"a\",\"Group\",\"text\"}}\nfunc RuntimeMutableFeature(name string)bool{return KnownFeature(name)}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	var out, diag bytes.Buffer
	if c := catalogIDs([]string{module}, &out, &diag); c != 0 || out.String() != "[\"a\",\"named\"]\n" {
		t.Fatal(c, &out, &diag)
	}
	if c := catalogIDs([]string{t.TempDir()}, &out, &diag); c != 1 {
		t.Fatal(c)
	}
	if c := catalogIDs(nil, &out, &diag); c != 2 {
		t.Fatal(c)
	}
}

func TestOpenAPIPropertiesThroughReferences(t *testing.T) {
	tree := parityFixture(t)
	schema := "api/openapi.yaml"
	b, _ := fs.ReadFile(tree, schema)
	tree[schema] = &fstest.MapFile{Data: append(slices.Clone(b), []byte("    Broken:\n      allOf:\n        - $ref: '#/components/schemas/NoSuchModel'\n")...)}
	if _, err := collectParity(tree); err == nil {
		t.Fatal("unresolved reference accepted")
	}
}
