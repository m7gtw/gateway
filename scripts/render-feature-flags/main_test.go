package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixture(t *testing.T) (*os.Root, string) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	var files map[string]string
	raw, err := os.ReadFile("testdata/guide.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &files); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := root.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := root.WriteFile(name, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return root, filepath.Join(dir, "flags.json")
}
func invoke(t *testing.T, root *os.Root, catalog string, check bool) (int, string) {
	t.Helper()
	args := []string{"--flags-json", catalog}
	if check {
		args = append(args, "--check")
	}
	var diag bytes.Buffer
	code := run(root, args, io.Discard, &diag)
	return code, diag.String()
}
func read(t *testing.T, root *os.Root, name string) string {
	t.Helper()
	raw, err := root.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
func replace(t *testing.T, root *os.Root, name, before, after string) {
	t.Helper()
	body := read(t, root, name)
	if !strings.Contains(body, before) {
		t.Fatalf("missing %q in %s", before, name)
	}
	if err := root.WriteFile(name, []byte(strings.Replace(body, before, after, 1)), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestOutputAndRepair(t *testing.T) {
	root, catalog := fixture(t)
	if code, diag := invoke(t, root, catalog, false); code != 0 {
		t.Fatal(diag)
	}
	guide := read(t, root, "docs/variables.md")
	if !strings.Contains(guide, "[the guide](alpha.md#guide)") {
		t.Fatal(guide)
	}
	page := read(t, root, "docs/editions.md")
	for _, text := range []string{"**Community** (3 flags)", "**Enterprise** (1 flags)", "Grouped into 3 capabilities: 2 in both, 1 with Enterprise options, 0 Enterprise only.", "| [Alpha and beta](alpha.md) | ✓ (core) | ✓ |", "| [Gamma \\| config](alpha.md#gamma-flag) | ✓ | ✓ |", "| [Licence](#x) | Apache | EE \\| key |", "\n\n## After\n"} {
		if !strings.Contains(page, text) {
			t.Errorf("missing %q", text)
		}
	}
	var d comparison
	if err := json.Unmarshal([]byte(read(t, root, "docs/edition-comparison.json")), &d); err != nil {
		t.Fatal(err)
	}
	if d.Features != 4 || d.Community != 3 || d.EnterpriseOnly != 1 || d.Capabilities != 3 || d.Groups[0].Name != "Observability" || d.Groups[1].Name != "Platform" || d.Groups[0].Rows[0].EnterpriseFlags[0] != "beta" || !bytes.Contains(d.Plans["enterprise"], []byte("beta.md#beta-flag")) {
		t.Fatal(d)
	}
	for _, tc := range []struct{ file, old, new string }{{"docs/variables.md", "# All variables", "# Stale"}, {"docs/editions.md", "| [Delta](delta.md) | ✓ | ✓ |", "| [Delta](delta.md) | — | ✓ |"}, {"docs/editions.md", "**Community** (3 flags)", "**Community** (4 flags)"}, {"docs/editions.md", "| [Delta](delta.md) | ✓ | ✓ |\n", ""}, {"docs/edition-comparison.json", "Enterprise", "Changed"}} {
		before := read(t, root, tc.file)
		replace(t, root, tc.file, tc.old, tc.new)
		if code, diag := invoke(t, root, catalog, true); code != 1 || !strings.Contains(diag, tc.file) || !strings.Contains(diag, command) {
			t.Fatal(code, diag)
		}
		if code, diag := invoke(t, root, catalog, false); code != 0 || read(t, root, tc.file) != before {
			t.Fatal(code, diag)
		}
	}
	if code, diag := invoke(t, root, catalog, true); code != 0 {
		t.Fatal(diag)
	}
}

func TestGenerationFailsClosed(t *testing.T) {
	for _, tc := range []struct{ name, file, old, new, want string }{
		{"lost marker", "docs/editions.md", end, "", "needs one region"},
		{"reversed marker", "docs/editions.md", marker + "\n" + end, end + "\n" + marker, "needs one region"},
		{"counts", "docs/editions.md", "**Enterprise** (9 flags)", "**Enterprise**", "summary table"},
		{"duplicate summary", "docs/editions.md", "**Enterprise** (9 flags)", "**Community** (9 flags)", "summary table"},
		{"unknown capability", "docs/edition-capabilities.json", `"alpha", "beta"`, `"ghost", "beta"`, "which the flag catalog does not know"},
		{"duplicate capability", "docs/edition-capabilities.json", `"alpha", "beta"`, `"alpha", "beta", "delta"`, "is in 2 rows"},
		{"missing capability", "docs/edition-capabilities.json", `"alpha", "beta"`, `"alpha"`, "is in no capability row"},
		{"missing path", "docs/edition-capabilities.json", `"doc": "alpha.md"`, `"doc": "missing.md"`, "not a page in docs/"},
		{"unknown highlight", "docs/edition-plans.json", `"flag": "beta"`, `"flag": "absent"`, "not a flag of the catalog"},
		{"wrong edition", "docs/edition-plans.json", `"flag": "beta"`, `"flag": "alpha"`, "code puts it in Community"},
		{"no label", "docs/edition-plans.json", `"label": "Beta"`, `"label": " "`, "has no label"},
		{"duplicate highlight", "docs/edition-plans.json", `"flag": "beta", "label": "Beta"`, `"flag":"beta","label":"Beta"}, {"flag":"beta","label":"Duplicate"`, "highlight twice"},
		{"missing shipped", "config/gateway.yaml", "  beta: false", "  lost: false", "absent"},
		{"duplicate shipped", "config/gateway.yaml", "  beta: false", "  beta: true\n  beta: false", "already defined"},
		{"default drift", "config/gateway.yaml", "  beta: false", "  beta: true", "Default says"},
		{"requires drift", "docs/beta.md", "| Requires | `alpha` |", "| Requires | — |", "Requires row leaves out"},
		{"wrong edition in guide", "docs/beta.md", "[Enterprise](editions.md)", "[Community](editions.md)", "Edition row says"},
	} {
		if tc.want == "" {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			root, catalog := fixture(t)
			replace(t, root, tc.file, tc.old, tc.new)
			if code, diag := invoke(t, root, catalog, false); code != 1 || !strings.Contains(diag, tc.want) {
				t.Fatal(code, diag)
			}
		})
	}
}
