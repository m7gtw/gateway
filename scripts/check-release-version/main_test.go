package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const post = "site/landing/src/content/blog/en/m7gtw-1-2-3.md"

var fixture = map[string]string{
	next:                                  "1.2.3\n",
	"deploy/npx/package.json":             `{"name":"m7gtw","version":"1.2.3"}`,
	"cmd/gateway/command.go":              "package main\nvar (\n\tversion  = \"1.2.3\"\n)\n",
	"api/openapi.yaml":                    "info:\n  version: 1.2.3\n",
	"deploy/helm/gateway/Chart.yaml":      "apiVersion: v2\nversion: 1.2.3\nappVersion: 1.2.3\n",
	"README.md":                           "git checkout v1.2.3\nexport GATEWAY_IMAGE=ghcr.io/m7gtw/gateway:1.2.3\n",
	"docs/quickstart.md":                  "| `image_tag` | `1.2.3` | Image tag |\nthe chart `oci://ghcr.io/m7gtw/charts/gateway` 1.2.3\n{\"product\":\"m7gtw\",\"version\":\"1.2.3\"}\n",
	"docs/install-binary.md":              "VERSION=1.2.3",
	"deploy/platforms/render/render.yaml": "image:\n  url: ghcr.io/m7gtw/gateway:1.2.3\n",
	"deploy/platforms/aws/variables.tf":   "variable \"gateway_version\" {\n  type = string\n  default = \"1.2.3\"\n}\nvariable \"port\" {\n default = \"8.0.0\"\n}\n",
	".do/deploy.template.yaml":            "image:\n  tag: 1.2.3\n",
	"CHANGELOG.md":                        "ghcr.io/m7gtw/gateway:1.0.0\n",
	"RELEASED.md":                         "# Releases\n\n## 1.2.3 (2026-12-11)\n",
	"release/notes/v1.0.0.md":             "docker pull ghcr.io/m7gtw/gateway:1.0.0\n",
	post:                                  "---\ndraft: false\n---\n",
}

func put(t *testing.T, dir, path, body string) {
	t.Helper()
	file := filepath.Join(dir, path)
	if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
}
func command(t *testing.T, dir string, args ...string) {
	t.Helper()
	if _, err := git(dir, args...); err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
}
func tree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range fixture {
		put(t, dir, name, body)
	}
	command(t, dir, "init", "-q")
	command(t, dir, "add", "-A")
	command(t, dir, "-c", "user.name=test", "-c", "user.email=test@example.invalid", "commit", "-qm", "tree")
	return dir
}
func expect(t *testing.T, dir string, code int, message string, args ...string) string {
	t.Helper()
	var out, diag bytes.Buffer
	got := run(dir, args, &out, &diag)
	text := out.String() + diag.String()
	if got != code || !strings.Contains(text, message) {
		t.Fatalf("exit %d, want %d containing %q: %s", got, code, message, text)
	}
	return text
}

func TestVersions(t *testing.T) {
	dir := tree(t)
	expect(t, dir, 0, "declared and pinned everywhere")
	// Each separate declaration and each pin format must be found independently.
	for _, tc := range []struct{ path, field string }{
		{"deploy/npx/package.json", `"version":"1.2.3"`},
		{"cmd/gateway/command.go", `version  = "1.2.3"`},
		{"api/openapi.yaml", "  version: 1.2.3"},
		{"deploy/helm/gateway/Chart.yaml", "\nversion: 1.2.3"},
		{"deploy/helm/gateway/Chart.yaml", "appVersion: 1.2.3"},
		{"README.md", "git checkout v1.2.3"},
		{"README.md", "gateway:1.2.3"},
		{"docs/quickstart.md", "`1.2.3` | Image"},
		{"docs/quickstart.md", "gateway` 1.2.3"},
		{"docs/quickstart.md", `"version":"1.2.3"`},
		{"docs/install-binary.md", "VERSION=1.2.3"},
		{"deploy/platforms/render/render.yaml", "gateway:1.2.3"},
		{"deploy/platforms/aws/variables.tf", `default = "1.2.3"`},
		{".do/deploy.template.yaml", "tag: 1.2.3"},
	} {
		t.Run(tc.path+"/"+tc.field, func(t *testing.T) {
			old := fixture[tc.path]
			t.Cleanup(func() { put(t, dir, tc.path, old) })
			put(t, dir, tc.path, strings.Replace(old, tc.field, strings.ReplaceAll(tc.field, "1.2.3", "1.2.0"), 1))
			msg := expect(t, dir, 1, tc.path)
			if !strings.Contains(msg, "1 problem(s)") || !strings.Contains(msg, "1.2.0") {
				t.Fatal(msg)
			}
		})
	}
	put(t, dir, next, "1.2.4")
	msg := expect(t, dir, 1, "release/next-version declares 1.2.4")
	for _, name := range []string{"deploy/npx/package.json", "cmd/gateway/command.go", "README.md", "docs/quickstart.md", "docs/install-binary.md", "deploy/platforms/render/render.yaml", "deploy/platforms/aws/variables.tf", ".do/deploy.template.yaml"} {
		if !strings.Contains(msg, name) {
			t.Errorf("bump missed %s", name)
		}
	}
}

func TestMissingAndMalformed(t *testing.T) {
	dir := tree(t)
	put(t, dir, next, "v1.2")
	expect(t, dir, 1, "not a version")
	if err := os.Remove(filepath.Join(dir, next)); err != nil {
		t.Fatal(err)
	}
	expect(t, dir, 1, "is missing")
	expect(t, dir, 2, "usage:", "--other")
}
func TestRecord(t *testing.T) {
	dir := tree(t)
	expect(t, dir, 0, "not tagged yet", "--recorded")
	command(t, dir, "tag", "v1.2.3")
	expect(t, dir, 0, "1.2.3 recorded", "--recorded")
	put(t, dir, "RELEASED.md", "## 1.2.2 (\n")
	expect(t, dir, 1, "RELEASED.md", "--recorded")
	put(t, dir, "RELEASED.md", fixture["RELEASED.md"])
	put(t, dir, post, "---\ndraft: true\n---\n")
	expect(t, dir, 1, "still a draft", "--recorded")
	if err := os.Remove(filepath.Join(dir, post)); err != nil {
		t.Fatal(err)
	}
	expect(t, dir, 1, post+" is missing", "--recorded")
}
func TestRepository(t *testing.T) {
	expect(t, ".", 0, "declared and pinned everywhere")
}
func TestCandidateCRLF(t *testing.T) {
	dir := tree(t)
	for path, body := range fixture {
		put(t, dir, path, strings.ReplaceAll(strings.ReplaceAll(body, "1.2.3", "1.2.4-rc.1"), "\n", "\r\n"))
	}
	expect(t, dir, 0, "1.2.4-rc.1 declared")
}

func TestPackageVersionKeyIsCaseSensitive(t *testing.T) {
	dir := tree(t)
	for _, body := range []string{`{"Version":"1.2.3"}`, `{"version":"1.2.0","Version":"1.2.3"}`} {
		put(t, dir, "deploy/npx/package.json", body)
		expect(t, dir, 1, "declared: deploy/npx/package.json")
	}
}
