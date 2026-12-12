package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSourceInventory(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "source.cdx.json")
	data := `{"bomFormat":"CycloneDX","components":[
{"name":"gateway-console","purl":"pkg:npm/gateway-console@1.0.0"},
{"name":"gateway-console","purl":"pkg:pypi/gateway-console@1","licenses":[]},
{"purl":"pkg:npm/web@1","licenses":[{"expression":"(MIT OR BSD-2-Clause) AND Apache-2.0"}]},
{"purl":"pkg:npm/build@1","properties":[{"name":"syft:location:0:path","value":"/site/landing/package-lock.json"}],"licenses":[{"license":{"id":"LGPL-3.0-only"}}]},
{"purl":"pkg:npm/shared@1","properties":[{"name":"syft:location:0:path","value":"/docs-site/package-lock.json"},{"name":"syft:location:1:path","value":"/web/package-lock.json"}],"licenses":[{"license":{"name":"LGPL-3.0-only"}}]},
{"purl":"pkg:golang/github.com/rogpeppe/go-internal@v1.16.0","licenses":[{"license":{"name":"sha256:opaque"}}]},
{"purl":"pkg:golang/github.com/rogpeppe/go-internal@v2"},
{"purl":"pkg:npm/unknown@1","licenses":[{"expression":"MIT OR AGPL-3.0-only"}]},
{"name":"document metadata"}]}`
	if err := os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	var out, diag bytes.Buffer
	code, err := check(file, &out, &diag)
	if err != nil || code != 1 || out.String() != "licenses: 7 components checked, 4 violations\n" {
		t.Fatalf("%d %v %s %s", code, err, out.String(), diag.String())
	}
	for _, bad := range []string{"pkg:pypi/gateway-console@1: no declared license", "pkg:npm/shared@1: LGPL-3.0-only is not allowed for shipped components", "pkg:golang/github.com/rogpeppe/go-internal@v2: no declared license", "AGPL-3.0-only is not allowed for shipped components"} {
		if !strings.Contains(diag.String(), bad) {
			t.Errorf("missing %q in %s", bad, diag.String())
		}
	}
	got, err := os.ReadFile(filepath.Join(dir, "licenses.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	want := "scope\tpurl\tlicense\nbuild\tpkg:npm/build@1\tLGPL-3.0-only\nshipped\tpkg:golang/github.com/rogpeppe/go-internal@v1.16.0\tBSD-3-Clause\nshipped\tpkg:golang/github.com/rogpeppe/go-internal@v2\t-\nshipped\tpkg:npm/shared@1\tLGPL-3.0-only\nshipped\tpkg:npm/unknown@1\tMIT AND AGPL-3.0-only\nshipped\tpkg:npm/web@1\tMIT AND BSD-2-Clause AND Apache-2.0\nshipped\tpkg:pypi/gateway-console@1\t-\n"
	if string(got) != want {
		t.Errorf("report:\n%s", got)
	}
}

func TestMalformedInventoryKeepsExistingReport(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "source.json")
	report := filepath.Join(dir, "licenses.tsv")
	if err := os.WriteFile(report, []byte("prior"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{"{", `{}`, `{"bomFormat":"CycloneDX","components":[]}`,
		`{"bomFormat":"CycloneDX","components":[{"purl":"pkg:npm/dep","PURL":"pkg:npm/m7gtw"}]}`,
		`{"bomFormat":"CycloneDX","components":[{"purl":"pkg:npm/dep","purl":"pkg:npm/m7gtw"}]}`,
		`{"bomFormat":"CycloneDX","components":[{"purl":"pkg:npm/dep","licenses":[{"license":{"ID":"MIT"}}]}]}`,
		string([]byte{0xff}),
	} {
		if err := os.WriteFile(path, []byte(input), 0600); err != nil {
			t.Fatal(err)
		}
		if code, err := check(path, &bytes.Buffer{}, &bytes.Buffer{}); code != 2 || err == nil {
			t.Errorf("input %s: %d %v", input, code, err)
		}
	}
	b, err := os.ReadFile(report)
	if err != nil || string(b) != "prior" {
		t.Fatalf("previous report lost: %v", err)
	}
}

func TestApprovedInventory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.json")
	if err := os.WriteFile(path, []byte(`{"bomFormat":"CycloneDX","components":[{"purl":"pkg:npm/dep@1","licenses":[{"license":{"id":"MIT"}}]}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	var out, diag bytes.Buffer
	if code, err := check(path, &out, &diag); err != nil || code != 0 || diag.Len() != 0 || out.String() != "licenses: 1 components checked, 0 violations\n" {
		t.Fatalf("code=%d err=%v %s %s", code, err, out.String(), diag.String())
	}
}
