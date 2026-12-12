package main

import (
	"bytes"
	"io"
	"maps"
	"strings"
	"testing"
	"testing/fstest"
)

const flagConfig = "internal/config/config.go"
const uiRow = "\t{\"ui\", \"Console\", \"Boot: the console\"},\n"
const newBatch = uiRow + "\t{\"batch_api\", \"APIs\", \"Batches\"},\n"
const featureUI = "const features = (config?.feature_catalog || []).filter((f) => matches(f));\nasync function changeFeature(id: string, enabled?: boolean) { await api(`/features/${encodeURIComponent(id)}`,{method: enabled === undefined ? 'DELETE' : 'PUT'}); }\nconst rows = features.map((feature) => <div>{feature.runtime_mutable && <button onClick={() => changeFeature(feature.id, !feature.enabled)}>Toggle</button>}</div>);"

func featureFixture(t *testing.T) fstest.MapFS {
	t.Helper()
	f := fixture(t)
	f[consoleList] = &fstest.MapFile{Data: []byte(featureUI)}
	return f
}
func TestFlagGate(t *testing.T) {
	base := featureFixture(t)
	const guide = "docs/configuration.md"
	for _, tc := range []struct {
		name  string
		edits []edit
		want  key
	}{
		{"documented", nil, key{}},
		{"new flag", []edit{{flagConfig, uiRow, newBatch}}, key{"docs", "batch_api"}},
		{"only in YAML", []edit{{flagConfig, uiRow, newBatch}, {guide, "Each model routes its calls:", "Each model routes its calls:\n```yaml\nfeatures:\n  batch_api: true\n```"}}, key{"docs", "batch_api"}},
		{"not published", []edit{{flagConfig, uiRow, newBatch}, {"docs/records.md", "# Records", "# Records\n\n`batch_api` turns on the batch API for every team."}}, key{"docs", "batch_api"}},
		{"published", []edit{{flagConfig, uiRow, newBatch}, {guide, "Each model routes its calls:", "`features.batch_api` turns on the batch API for every team.\nEach model routes its calls:"}}, key{}},
		{"boot only", []edit{{flagConfig, "return KnownFeature(name)", "return KnownFeature(name) && name != \"ui\""}}, key{"console", "ui"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := maps.Clone(base)
			for _, e := range tc.edits {
				apply(t, tree, e)
			}
			r, err := featureGate.check(tree, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == (key{}) {
				if len(r.gaps) != 0 {
					t.Fatal(r.gaps)
				}
			} else if len(r.gaps) != 1 || r.gaps[tc.want].group == "" {
				t.Fatal(r.gaps)
			}
		})
	}
}

func TestSpecificControlAndSourceFailures(t *testing.T) {
	for _, e := range []edit{
		{projection, ", \"runtime_mutable\": config.RuntimeMutableFeature(f.ID)", ""},
		{projection, "", ""},
		{consoleList, "feature.runtime_mutable &&", "true &&"},
		{consoleList, "config?.feature_catalog || []", "config?.features_list || []"},
		{consoleList, "`/features/${encodeURIComponent(id)}`", "`/flags/${id}`"},
	} {
		tree := featureFixture(t)
		if e.Before == "" {
			delete(tree, e.Path)
		} else {
			apply(t, tree, e)
		}
		r, err := featureGate.check(tree, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(r.gaps) != 102 {
			t.Fatal(len(r.gaps))
		}
		for k := range r.gaps {
			if k.surface != "console" {
				t.Fatal(k)
			}
		}
	}
	tree := featureFixture(t)
	apply(t, tree, edit{flagConfig, uiRow, "\t{\"ui\", \"Console\", \"Boot: the console\", true},\n"})
	if _, err := featureGate.check(tree, nil, nil); err == nil {
		t.Fatal("malformed catalog passed")
	}
	tree = featureFixture(t)
	if _, err := featureGate.check(tree, featureFloors, nil); err == nil {
		t.Fatal("production source floors were ignored")
	}
	const accepted = "read once at startup"
	e := []exception{{"console", []string{"ui"}, accepted}}
	r, err := featureGate.check(tree, nil, e)
	if err != nil || len(r.stale) != 1 {
		t.Fatal(r, err)
	}
	apply(t, tree, edit{flagConfig, "return KnownFeature(name)", "return KnownFeature(name) && name != \"ui\""})
	r, err = featureGate.check(tree, nil, e)
	if err != nil || len(r.gaps)+len(r.stale) != 0 {
		t.Fatal(r, err)
	}
	e[0].surface = "docs"
	r, err = featureGate.check(tree, nil, e)
	if err != nil || len(r.stale) != 1 || len(r.gaps) != 1 {
		t.Fatal(r, err)
	}
	tree = featureFixture(t)
	apply(t, tree, edit{flagConfig, uiRow, newBatch})
	var buf bytes.Buffer
	if got := featureGate.run(tree, []string{"--report"}, nil, nil, &buf, io.Discard); got != 0 || !strings.Contains(buf.String(), "batch_api") {
		t.Fatal(got, buf.String())
	}
	buf.Reset()
	if got := featureGate.run(tree, nil, nil, nil, io.Discard, &buf); got != 1 || !strings.Contains(buf.String(), "[docs] 1 gap(s) of 103 checked") {
		t.Fatal(got, buf.String())
	}
}

func TestCatalogIncludesNamedFlagFromSiblingSource(t *testing.T) {
	tree := featureFixture(t)
	apply(t, tree, edit{flagConfig, uiRow, uiRow + "\t{BatchFlag, \"APIs\", \"Batches\"},\n"})
	tree["internal/config/batch.go"] = &fstest.MapFile{Data: []byte("package config\nconst BatchFlag = \"batch_api\"\n")}
	r, err := featureGate.check(tree, nil, nil)
	if err != nil || r.counts["docs"] != 103 || r.gaps[key{"docs", "batch_api"}].group != "APIs" {
		t.Fatal(r, err)
	}
	delete(tree, "internal/config/batch.go")
	if _, err := featureGate.check(tree, nil, nil); err == nil {
		t.Fatal("accepted unknown constant")
	}
}

func TestGateFailsOnAmbiguousDefinitions(t *testing.T) {
	for _, rule := range []string{"name != \"ui\"", "KnownFeature(name) && KnownFeature(name)"} {
		tree := featureFixture(t)
		apply(t, tree, edit{flagConfig, "return KnownFeature(name)", "return " + rule})
		if _, err := featureGate.check(tree, nil, nil); err == nil {
			t.Fatalf("accepted mutability rule %s", rule)
		}
	}
	tree := featureFixture(t)
	apply(t, tree, edit{flagConfig, uiRow, "\t{Choice, \"Console\", \"Boot: the console\"},\n"})
	tree["internal/config/choice_linux.go"] = &fstest.MapFile{Data: []byte("package config\nconst Choice=\"ui\"\n")}
	tree["internal/config/choice_darwin.go"] = &fstest.MapFile{Data: []byte("package config\nconst Choice=\"other_ui\"\n")}
	if _, err := featureGate.check(tree, nil, nil); err == nil {
		t.Fatal("accepted conflicting build-specific IDs")
	}
	tree["internal/config/choice_darwin.go"] = &fstest.MapFile{Data: []byte("package config\nconst Choice = \"other\" + \"_ui\"\n")}
	if _, err := featureGate.check(tree, nil, nil); err == nil {
		t.Fatal("ignored a second unsupported declaration of a used ID")
	}
}

func TestProjectionWithoutImplementation(t *testing.T) {
	tree := featureFixture(t)
	tree[projection] = &fstest.MapFile{Data: []byte("package gateway\nfunc (s *Server) featureCatalogView()\n")}
	r, err := featureGate.check(tree, nil, nil)
	if err != nil || len(r.gaps) != 102 {
		t.Fatal(r, err)
	}
}
