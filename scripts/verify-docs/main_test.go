package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, root, name, body string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func repo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	cmd := exec.Command("git", "init", "-q")
	cmd.Dir = root
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(output))
	}
	write(t, root, "CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n### Added\n\n## [1.2.3-rc.1] - 2026-12-01\n")
	return root
}

func TestDocumentationLinks(t *testing.T) {
	root := repo(t)
	write(t, root, "valid doc.md", "# Existing\n")
	write(t, root, "file%ok.txt", "x")
	write(t, root, "index.md", "# Index\n[valid](<valid doc.md#section>)\n[valid encoded](valid%20doc.md \"a title\")\n[other](file%ok.txt?key=value)\n[web](https://example.org/missing.md) [anchor](#same-page)\n````md\n[example](not-a-real-example.md)\n```\n[inner example](example.md)\n````\n[broken](missing.md)\n")
	if err := verify(root, io.Discard); err == nil || err.Error() != "index.md: line 11: local link target does not exist: missing.md" {
		t.Fatal(err)
	}
	write(t, root, "missing.md", "# Present\n")
	var output bytes.Buffer
	if err := verify(root, &output); err != nil || output.String() != "Documentation format OK (4 Markdown files).\n" {
		t.Fatal(err, output.String())
	}
}

func TestIgnoredTargetsAndTitleExemptions(t *testing.T) {
	root := repo(t)
	write(t, root, ".gitignore", "private/\n*.secret\n")
	write(t, root, "private/note.md", "private material")
	write(t, root, "one\ntwo.secret", "private")
	write(t, root, "release/notes/v1.md", "[record](../../private/note.md)\n[gone](missing.md)\n[encoded](../../one%0Atwo.secret)\n")
	write(t, root, "site/landing/test/fixtures/post.md", "no heading here")
	write(t, root, "site/landing/src/content/blog/en/post.md", "no heading here")
	for _, dir := range []string{"docs-site/src/content", "docs-site/public", "internal/gateway/third_party", "example/node_modules", "nested/dist", "nested/build"} {
		write(t, root, dir+"/example.md", "excluded")
	}
	err := verify(root, io.Discard)
	want := "release/notes/v1.md: line 1: link to an unversioned internal record: ../../private/note.md\nrelease/notes/v1.md: line 2: local link target does not exist: missing.md\nrelease/notes/v1.md: line 3: link to an unversioned internal record: ../../one\ntwo.secret"
	if err == nil || err.Error() != want {
		t.Fatal(err)
	}
}

func TestFrontMatterAndChangelog(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{"# Title", ""},
		{"---\r\ntitle: x\r\n---\r\n\r\n# Title\r\n", ""},
		{"Body first.\n# Title", "missing H1 title at the top"},
		{"---\ntitle: x\n# Title", "YAML frontmatter is not closed"},
	} {
		if got := checkTitle(breaks.Split(tc.text, -1)); got != tc.want {
			t.Errorf("%q: %s", tc.text, got)
		}
	}
	for _, tc := range []struct{ text, want string }{
		{"## [1.2.3] - 2026-01-01", "first section must be ## [Unreleased]"},
		{"## [Unreleased]\n### Invalid", "category outside Keep a Changelog: Invalid"},
		{"## [Unreleased]\n## 1.2.3", "invalid version section: ## 1.2.3"},
	} {
		if got := checkChangelog(breaks.Split(tc.text, -1)); got != tc.want {
			t.Errorf("%q: %s", tc.text, got)
		}
	}
}

func TestFailsClosedOnGitErrorAndInvalidUTF8(t *testing.T) {
	root := t.TempDir()
	write(t, root, "CHANGELOG.md", "# Changelog\n## [Unreleased]")
	if err := verify(root, io.Discard); err == nil || !strings.Contains(err.Error(), "git check-ignore failed") {
		t.Fatal(err)
	}
	root = repo(t)
	write(t, root, "bad.md", string([]byte{0xff}))
	if err := verify(root, io.Discard); err == nil || !strings.Contains(err.Error(), "invalid UTF-8") {
		t.Fatal(err)
	}
}

func TestCanonicalIgnoredTarget(t *testing.T) {
	root := repo(t)
	write(t, root, ".gitignore", "record/\n")
	write(t, root, "record/keep.txt", "private")
	if err := os.Mkdir(filepath.Join(root, "record", "subdir"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("record/subdir", filepath.Join(root, "alias")); err != nil {
		t.Skip(err)
	}
	write(t, root, "index.md", "# Index\n[link](alias/../keep.txt)\n")
	err := verify(root, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "unversioned internal record: alias/../keep.txt") {
		t.Fatal(err)
	}
}

func TestVerifyCheckoutFromSubdirectoryAndIndentedFence(t *testing.T) {
	root := repo(t)
	write(t, root, "docs/topic.md", "# Topic\n\n    ```example\n\n[broken](missing.txt)\n")
	err := verifyCheckout(filepath.Join(root, "docs"), io.Discard)
	if err == nil || err.Error() != "docs/topic.md: line 5: local link target does not exist: missing.txt" {
		t.Fatal(err)
	}
}

func TestIgnoredSourceAliasAndTarget(t *testing.T) {
	root := repo(t)
	write(t, root, ".gitignore", "ignored/\n")
	write(t, root, "docs/page.md", "# Page\n[own asset](relative.txt)\n")
	write(t, root, "docs/relative.txt", "asset")
	write(t, root, "ignored/record.md", "private")
	for alias, target := range map[string]string{"ignored/alias.md": "../docs/page.md", "ignored/missing.md": "unavailable", "public-alias.md": "ignored/record.md"} {
		if err := os.Symlink(target, filepath.Join(root, alias)); err != nil {
			t.Skip(err)
		}
	}
	var out bytes.Buffer
	if err := verify(root, &out); err != nil || out.String() != "Documentation format OK (2 Markdown files).\n" {
		t.Fatal(err, out.String())
	}
}
