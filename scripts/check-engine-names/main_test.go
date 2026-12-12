package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/scripts/internal/publicfiles"
)

type sample struct {
	Case                    string
	Changes                 []struct{ File, Before, After string }
	UseRepositoryExceptions bool `json:"use_repository_exceptions"`
	Exceptions              [][4]string
	Violations, Stale       []string
}

func probes(t *testing.T) (map[string]string, []sample) {
	t.Helper()
	b, err := os.ReadFile("testdata/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var data struct {
		Files map[string]string
		Cases []sample
	}
	if err = json.Unmarshal(b, &data); err != nil {
		t.Fatal(err)
	}
	var flags strings.Builder
	for i := range 120 {
		fmt.Fprintf(&flags, "\t{\"flag_%d\", \"Group\", \"Flag %d\"},\n", i, i)
	}
	const config = "internal/config/config.go"
	data.Files[config] = strings.ReplaceAll(data.Files[config], "__GENERATED_FLAGS__\n", flags.String())
	return data.Files, data.Cases
}
func scratch(t *testing.T, files map[string]string) *os.Root {
	t.Helper()
	dir := t.TempDir()
	for file, body := range files {
		p := filepath.Join(dir, file)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}
func TestSourcesAndExceptions(t *testing.T) {
	base, cases := probes(t)
	for i, tc := range cases {
		t.Run(fmt.Sprintf("%s/%d", tc.Case, i+1), func(t *testing.T) {
			files := maps.Clone(base)
			for _, edit := range tc.Changes {
				if edit.Before == "" {
					files[edit.File] += edit.After
					continue
				}
				if strings.Count(files[edit.File], edit.Before) != 1 {
					t.Fatalf("%s: expected one occurrence", edit.File)
				}
				files[edit.File] = strings.Replace(files[edit.File], edit.Before, edit.After, 1)
			}
			var allowed []exception
			if tc.UseRepositoryExceptions {
				allowed = policy
			}
			for _, e := range tc.Exceptions {
				allowed = append(allowed, newException(e[0], e[1], e[2], e[3]))
			}
			got, stale, err := audit(scratch(t, files), allowed)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.Violations) {
				t.Fatalf("violations: %q want %q", got, tc.Violations)
			}
			if !tc.UseRepositoryExceptions && !slices.Equal(stale, tc.Stale) {
				t.Fatalf("stale entries: %q want %q", stale, tc.Stale)
			}
		})
	}
}
func TestSemanticNames(t *testing.T) {
	files, _ := probes(t)
	const key = "internal/config/config.go"
	files[key] = strings.Replace(files[key], `"metrics_endpoint"`, `nameFromConst`, 1) + "\nconst nameFromConst = \"redis_probe\"\n"
	files["cmd/tool/schema.go"] = "package main\nvar knobs = map[string]int{\n\x60redis_setting\x60:1,\n}\n"
	files["api/openapi.yaml"] += "\nprobe:\n  parameters:\n    - {in: query, name: \"nats_topic\"}\n  second:\n    - name: kafka_topic\n"
	got, _, err := audit(scratch(t, files), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"redis_probe", "redis_setting", "nats_topic", "kafka_topic"} {
		if !strings.Contains(strings.Join(got, "\n"), part) {
			t.Fatal(part, got)
		}
	}
}
func TestWordsAndRealRepository(t *testing.T) {
	for s, w := range map[string]string{"analyticsStore.bundled": "", "pgx_pool": "", "upgrade_page": "", "RedisURL": "redis", "cache.PostgresPool": "postgres"} {
		if got := engineWord(s); got != w {
			t.Fatalf("%s = %q want %q", s, got, w)
		}
	}
	dir, err := publicfiles.CheckoutRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	got, stale, err := audit(root, policy)
	if err != nil || len(got)+len(stale) != 0 {
		t.Fatal(err, got, stale)
	}
}

func TestExactJSONFieldNames(t *testing.T) {
	files, _ := probes(t)
	files["web/src/parameterCatalog.generated.json"] = `{"parameters":[{"key":"redis_key","KEY":"safe","group":"kafka","GROUP":"safe"}],"PARAMETERS":[]}`
	files["deploy/helm/gateway/values.schema.json"] = `{"properties":{"redis_pool":{},"children":{"items":{"properties":{"pgsql":{}}},"ITEMS":null},"entries":{"additionalProperties":{"properties":{"mssql":{}}},"ADDITIONALPROPERTIES":null}},"PROPERTIES":null}`
	got, _, err := audit(scratch(t, files), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"redis_key", "kafka", "redis_pool", "children.pgsql", "entries.mssql"} {
		if !strings.Contains(strings.Join(got, "\n"), "'"+name+"'") {
			t.Fatal(name, got)
		}
	}
}
