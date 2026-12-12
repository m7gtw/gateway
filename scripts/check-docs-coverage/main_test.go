package main

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func fixture(t *testing.T) fstest.MapFS {
	t.Helper()
	var files map[string]string
	readFixture(t, "guide.json", &files)
	tree := fstest.MapFS{}
	for k, v := range files {
		tree[k] = &fstest.MapFile{Data: []byte(v)}
	}
	return tree
}

func readFixture(t *testing.T, name string, dst any) {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		t.Fatal(err)
	}
}

type edit struct{ Path, Before, After string }

func apply(t *testing.T, tree fstest.MapFS, e edit) {
	t.Helper()
	old, err := fs.ReadFile(tree, e.Path)
	if err != nil && e.Before != "" {
		t.Fatal(err)
	}
	text := string(old)
	if e.Before != "" {
		if strings.Count(text, e.Before) != 1 {
			t.Fatalf("expected one match for fixture edit in %s: %q", e.Path, e.Before)
		}
		text = strings.Replace(text, e.Before, e.After, 1)
	} else {
		if len(text) > 0 {
			t.Fatalf("fixture edit of %s requires a context", e.Path)
		}
		text = e.After
	}
	tree[e.Path] = &fstest.MapFile{Data: []byte(text)}
}

func TestGuideCoverage(t *testing.T) {
	var cases []struct {
		Name  string
		Edits []edit
		Gaps  []struct{ Surface, Name string }
	}
	readFixture(t, "scenarios.json", &cases)
	if len(cases) == 0 {
		t.Fatal("empty guide scenarios")
	}
	base := fixture(t)
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			tree := maps.Clone(base)
			for _, change := range c.Edits {
				apply(t, tree, change)
			}
			r, err := docsGate.check(tree, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			want := map[key]bool{}
			for _, k := range c.Gaps {
				want[key{k.Surface, k.Name}] = true
			}
			if len(want) != len(r.gaps) {
				t.Fatalf("got %v, want %v", r.gaps, want)
			}
			for k := range r.gaps {
				if !want[k] {
					t.Fatalf("unexpected gap %v", k)
				}
			}
			if strings.Contains(c.Name, "without a reference description") {
				if !strings.Contains(r.gaps[key{"api", "/api/v1/admin/features/{id}"}].note, "no description in the reference for PUT") {
					t.Fatal(r.gaps)
				}
			}
		})
	}
}

func TestReportsAndExceptions(t *testing.T) {
	tree := fixture(t)
	const config = "internal/config/config.go"
	find := "ReadTimeout string `yaml:\"read_timeout\"`"
	apply(t, tree, edit{config, find, find + "\n\t\tIdleTimeout string `yaml:\"idle_timeout\"`"})
	for _, tc := range []struct {
		args []string
		code int
		text string
	}{
		{nil, 1, "server.idle_timeout"},
		{[]string{"--report"}, 0, "[yaml] 1 gap(s) of 7 checked"},
		{[]string{"--bogus"}, 2, "usage: docs coverage"},
		{[]string{"--summary"}, 2, "usage: docs coverage"},
		{[]string{"--report", "--summary"}, 0, "docs coverage (report only): 1 gap(s): yaml 1/7, env 0/2, helm 0/2, api 0/2, api-query 0/2; 0 other problem(s)"},
	} {
		var out, diag bytes.Buffer
		code := docsGate.run(tree, tc.args, nil, nil, &out, &diag)
		target, other := &diag, &out
		if code == 0 {
			target, other = &out, &diag
		}
		if code != tc.code || !strings.Contains(target.String(), tc.text) || other.Len() != 0 {
			t.Fatal(code, out.String(), diag.String())
		}
	}
	for _, tc := range []struct {
		tree            fs.FS
		surface, reason string
		gaps, stale     int
	}{
		{tree, "yaml", "a test reason", 0, 0},
		{fixture(t), "yaml", "a test reason", 0, 1},
		{tree, "yaml", " ", 0, 1},
		{tree, "helm", "wrong surface", 1, 1},
	} {
		r, err := docsGate.check(tc.tree, nil, []exception{{tc.surface, []string{"server.idle_timeout"}, tc.reason}})
		if err != nil || len(r.stale) != tc.stale || len(r.gaps) != tc.gaps {
			t.Fatal(r, err)
		}
		if tc.reason == " " && !strings.Contains(r.stale[0], "without a statement") {
			t.Fatal(r.stale)
		}
	}
	var diag bytes.Buffer
	if got := docsGate.run(tree, []string{"--report"}, floors, nil, io.Discard, &diag); got != 1 {
		t.Fatal(got)
	}
	for _, s := range surfaces {
		if !strings.Contains(diag.String(), s+" read ") {
			t.Fatal(diag.String())
		}
	}
}

func TestReferenceAndGuideInputFailures(t *testing.T) {
	for _, change := range []edit{
		{"api/openapi.yaml", "#/components/parameters/CSRFToken", "#/components/parameters/Unknown"},
		{"api/openapi.yaml", "  parameters:\n    CSRFToken: {name: X-CSRF-Token, in: header, required: true, schema: {type: string}}", "  parameters:\n    CSRFToken: {$ref: '#/components/parameters/CSRFToken'}"},
		{"internal/config/config.go", "type Config struct {", "type Config struct {\n Again *Config `yaml:\"again\"`"},
		{"docs-site/navigation.mjs", "", ""},
	} {
		tree := fixture(t)
		if change.Before == "" {
			delete(tree, change.Path)
		} else {
			apply(t, tree, change)
		}
		var diag bytes.Buffer
		if docsGate.run(tree, []string{"--report"}, nil, nil, io.Discard, &diag) != 1 || diag.Len() == 0 {
			t.Fatal(change)
		}
	}
}

func TestShippedFilesAreIndependent(t *testing.T) {
	tree := fixture(t)
	path := "deploy/offline/gateway.yaml"
	tree[path] = &fstest.MapFile{Data: []byte("providers:\n  auth_env: GATEWAY_OFFLINE_ONLY\n")}
	r, err := docsGate.check(tree, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Collect(maps.Keys(r.gaps)); len(got) != 1 || got[0] != (key{"env", "GATEWAY_OFFLINE_ONLY"}) {
		t.Fatal(got)
	}
}

func TestCheckerLocatesItsCheckout(t *testing.T) {
	root, err := openCheckout("testdata")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err := root.Stat("api/openapi.yaml"); err != nil {
		t.Fatal(err)
	}
	if root, err := openCheckout(t.TempDir()); err == nil {
		_ = root.Close()
		t.Fatal("unexpected repository")
	}
}

func TestUnicodeGuardsAndIndentedCode(t *testing.T) {
	const guide = "docs/configuration.md"
	const api = "api/openapi.yaml"
	tree := fixture(t)
	apply(t, tree, edit{api, "  /api/v1/admin/models:\n    get:\n", "  /api/v1/admin/models:\n    post:\n      summary: Updates the model data.\n    get:\n"})
	apply(t, tree, edit{guide, "GET /api/v1/admin/models", "GET\u00a0/api/v1/admin/models"})
	r, err := docsGate.check(tree, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	gap := r.gaps[key{"api", "/api/v1/admin/models"}]
	if !strings.Contains(gap.note, "no guide page names POST (GET, POST)") || len(r.gaps) != 1 {
		t.Fatal(r.gaps)
	}
	tree = fixture(t)
	const keyLine = "`GATEWAY_CONFIG` is the path of the YAML file the gateway reads at startup."
	apply(t, tree, edit{guide, keyLine, "    ```example\u2028\u2028" + keyLine})
	r, err = docsGate.check(tree, nil, nil)
	if err != nil || len(r.gaps) != 0 {
		t.Fatal(r, err)
	}
	apply(t, tree, edit{guide, keyLine, "    " + keyLine})
	r, err = docsGate.check(tree, nil, nil)
	if err != nil || len(r.gaps) != 1 || r.gaps[key{"env", "GATEWAY_CONFIG"}].group == "" {
		t.Fatal(r, err)
	}
	tree = fixture(t)
	tree["docs-site/navigation.mjs"].Data = append(tree["docs-site/navigation.mjs"].Data, 0xff)
	if _, err := docsGate.check(tree, nil, nil); err == nil || !strings.Contains(err.Error(), "invalid UTF-8 in docs-site/navigation.mjs") {
		t.Fatal(err)
	}
}
