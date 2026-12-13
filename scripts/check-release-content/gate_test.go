package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/m7gtw/gateway/scripts/internal/publicfiles"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const catalog = `package config

var FeatureCatalog = []FeatureDefinition{
	{"ui", "Console", "Boot: the console"},
	{"cost", "Costs", "Costs"},
}

func RuntimeMutableFeature(name string) bool {
	return KnownFeature(name)
}
`
const privateText = `# Changelog

## [Unreleased]

### Added

- **budget alerts.** With ` + "`" + `budget_alerts` + "`" + `, a budget warns at a threshold. See [budgets](https://m7gtw.com/docs/features/budgets/#thresholds) and [the post](https://m7gtw.com/blog/budget-alerts/).
- **a property test for budgets** (contributors). Seeded sequences on PostgreSQL.

### Fixed

- a fix with no page.

## [0.0.1] - 2026-12-05

### Added

- an entry written before the checks, with no link.
`
const publicText = `# Changelog

## [Unreleased]

### Added

- Budget alerts: a budget warns at a threshold ([budgets](https://m7gtw.com/docs/features/budgets/)).

## [0.0.1] - 2026-12-05

### Added

- The first release ([features](https://m7gtw.com/docs/features/costs/)).
`
const budgets = `---
title: Budgets
---

## Limits

Text.
`
const costs = `---
title: Costs
---

## Costs ` + "`" + `per` + "`" + ` request

Text.
`
const featurePath = blogDir + "/budget-alerts.md"
const fpage = docsDir + "features/budgets.md"
const topic = "https://m7gtw.com/docs/features/budgets/#thresholds"
const feature = blogURL + "budget-alerts/"
const budgetPost = "---\ntitle: \"Budget alerts before the money runs out\"\ndescription: \"A budget can warn the team at a threshold before it runs out of money.\"\ndate: 2026-12-01\nauthor: team\ncategory: article\ntags: [budgets]\ndraft: true\n---\n\nBudget alerts.\n"

func put(t *testing.T, r *tree, n, s string) {
	t.Helper()
	if err := r.MkdirAll(filepath.ToSlash(filepath.Dir(n)), 0755); err != nil {
		t.Fatal(err)
	}
	if err := r.WriteFile(n, []byte(s), 0644); err != nil {
		t.Fatal(err)
	}
}
func git(t *testing.T, r *tree, args ...string) string {
	t.Helper()
	c := publicfiles.Git(r.Name(), append([]string{"-c", "user.name=Fixture", "-c", "user.email=fixture@localhost", "-c", "commit.gpgsign=false"}, args...)...)
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatal(args, string(out), err)
	}
	return strings.TrimSpace(string(out))
}
func scratch(t *testing.T) *tree {
	t.Helper()
	dir := t.TempDir()
	r, err := openTree(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	git(t, r, "init", "-q")
	git(t, r, "config", "core.autocrlf", "false")
	newFlag := strings.Replace(catalog, "\n}", "\n {\"budget_alerts\", \"Costs\", \"Alerts\"},\n}", 1)
	files := map[string]string{changelog: privateText, publicLog: publicText, "internal/config/config.go": catalog, packageFile: `{"version":"0.0.1"}`, fpage: budgets, docsDir + "features/costs.md": costs, docsDir + "start/quickstart.md": "guide\n", docsDir + "operate/operations.md": "guide\n", taxonomy: "export const TAGS: Record<string,string> = {\n  budgets: 'Budgets',\n  deploy: 'Deploy',\n  \"feature-flags\": 'Flags',\n};\n", authors: `{"team":{"name":"The team"}}`}
	for n, s := range files {
		put(t, r, n, s)
	}
	git(t, r, "add", ".")
	git(t, r, "commit", "-qm", "baseline")
	sha := git(t, r, "rev-parse", "HEAD")
	baselineJSON, err := json.Marshal(baseline{"0.0.1", sha, []string{"cost", "ui"}})
	if err != nil {
		t.Fatal(err)
	}
	put(t, r, baselineFile, string(baselineJSON))
	put(t, r, fpage, budgets+"\n## Thresholds\nA budget warns at a threshold.\n")
	put(t, r, "internal/config/config.go", newFlag)
	put(t, r, featurePath, budgetPost)
	return r
}
func verdict(t *testing.T, r *tree, release bool, want ...string) {
	t.Helper()
	r.changedPages = map[string]bool{}
	r.anchors = map[string]map[string]bool{}
	problems, _, err := check(r, release)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != len(want) {
		t.Fatalf("got %v, wanted %v", problems, want)
	}
	for _, needle := range want {
		if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, needle) }) {
			t.Fatalf("missing %q in %v", needle, problems)
		}
	}
}
func cli(t *testing.T, r *tree, args ...string) (string, error) {
	t.Helper()
	r.changedPages = map[string]bool{}
	r.anchors = map[string]map[string]bool{}
	var b bytes.Buffer
	err := run(r, args, &b, &b)
	return b.String(), err
}
func requireText(t *testing.T, r *tree, n string) string {
	t.Helper()
	s, err := read(r.Root, n)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func TestCompleteGate(t *testing.T) {
	r := scratch(t)
	out, err := cli(t, r)
	if err != nil || !strings.Contains(out, "1 new flag(s) since 0.0.1") || !strings.Contains(out, "predate these checks") {
		t.Fatal(out, err)
	}
	verdict(t, r, true)
	// A committed change counts as well as a modified or an untracked guide.
	git(t, r, "add", fpage)
	git(t, r, "commit", "-qm", "document threshold")
	verdict(t, r, false)
	if err := r.Remove(publicLog); err != nil {
		t.Fatal(err)
	}
	verdict(t, r, false)
}
func TestEntries(t *testing.T) {
	for _, tc := range []struct {
		name, rel, before, after string
		want                     []string
	}{
		{"no docs", changelog, topic, "no URL", []string{"link the docs page"}},
		{"missing page", changelog, "features/budgets/#thresholds", "features/budget/#thresholds", []string{"page that does not exist"}},
		{"heading", changelog, "#thresholds", "#lost", []string{"heading the page does not have"}},
		{"home", changelog, topic, "https://m7gtw.com/docs/", []string{"docs home"}},
		{"generated", changelog, topic, "https://m7gtw.com/docs/api/ref/", []string{"generated"}},
		{"unchanged", changelog, "features/budgets/#thresholds", "features/costs/", []string{"none of its docs pages changed"}},
		{"no post", changelog, feature, "no post", []string{"a new feature links its post", "new flag"}},
		{"missing post", changelog, feature, blogURL + "absent/", []string{"no file"}},
		{"new flag", changelog, "`budget_alerts`", "budget alerts", []string{"new flag `budget_alerts`"}},
		{"public docs", publicLog, "https://m7gtw.com/docs/features/budgets/", "no URL", []string{"link the docs page"}},
		{"newest public", publicLog, "https://m7gtw.com/docs/features/costs/", "no URL", []string{"link the docs page"}},
		{"nested", changelog, "- **a property test", "  - nested\n* starred\n- **a property test", []string{"nested", "nested", "starred", "starred"}},
		{"late marker", changelog, "- **a property test for budgets** (contributors)", "- A test across **providers** (contributors)", []string{"link the docs page", "a new feature links its post"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := scratch(t)
			s := requireText(t, r, tc.rel)
			put(t, r, tc.rel, strings.Replace(s, tc.before, tc.after, 1))
			verdict(t, r, false, tc.want...)
		})
	}
	r := scratch(t)
	put(t, r, changelog, strings.Replace(privateText, "### Added", "### Fixed\n- **Breaking** `old` and `new`.\n\n### Added", 1))
	verdict(t, r, false, "`old`, `new`")
	put(t, r, publicLog, strings.Replace(publicText, "### Added", "### Fixed\n- **Breaking** `new` and `old`.\n\n### Added", 1))
	verdict(t, r, false)
}
func TestFrontAndAnchors(t *testing.T) {
	for _, tc := range []struct{ name, from, to, problem string }{
		{"tag", "[budgets]", "[budgets, alerts]", "tag(s) alerts not in"}, {"block", "tags: [budgets]", "tags:\n  - budgets\n  - flags", "tag(s) flags not in"},
		{"empty", "[budgets]", "[]", "one to 4"}, {"repeated", "[budgets]", "[budgets, budgets]", "none repeated"}, {"many", "[budgets]", "[budgets, deploy, budgets, deploy, budgets]", "one to 4"}, {"author", "author: team", "author: other", "author 'other'"},
		{"page", "draft:", "docs:\n  - href: /docs/features/no/\ndraft:", "page that does not exist"}, {"anchor", "draft:", "docs:\n  - href: /docs/features/budgets/#gone\ndraft:", "heading the page does not have"}, {"external", "draft:", "docs:\n  - href: https://example.com/\ndraft:", "not a /docs/ path"},
		{"valid", "draft:", "docs:\n  - title: Budgets\n    href: /docs/features/budgets/#thresholds\ndraft:", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := scratch(t)
			put(t, r, featurePath, strings.Replace(budgetPost, tc.from, tc.to, 1))
			if tc.problem == "" {
				verdict(t, r, false)
			} else {
				verdict(t, r, false, tc.problem)
			}
		})
	}
	r := scratch(t)
	if err := r.Remove(taxonomy); err != nil {
		t.Fatal(err)
	}
	verdict(t, r, false, "cannot read the blog's closed lists")
	a := anchors("## À [link](https://example.com) `A`**!**\n~~~\n## Hidden\n~~~\n## À link A\n")
	if !a["à-link-a"] || !a["à-link-a-1"] || a["hidden"] {
		t.Fatal(a)
	}
	for _, v := range []string{"True", "yes", "true # pending", "false", "'false' # done"} {
		p, err := parsePost("x", "x.md", "---\ndraft: "+v+"\n---\nBody")
		if err != nil || p.draft() == strings.Contains(v, "false") {
			t.Fatal(v, p, err)
		}
	}
	if !contributorRE.MatchString("T" + "901, " + "T" + "902.003: **test** (contributors)") {
		t.Fatal("tracker contributor marker")
	}
	for text, want := range map[string]bool{releaseBase + "0.0.1.": true, releaseBase + "0.0.10": false, releaseBase + "0.0.1-rc.1": false} {
		if linksRelease(text, "0.0.1") != want {
			t.Fatal(text)
		}
	}
}
func TestReleaseGateAndFlips(t *testing.T) {
	r := scratch(t)
	v := "0.0.2"
	put(t, r, packageFile, `{"version":"0.0.2"}`)
	verdict(t, r, true, "no \"## [0.0.2]", "public-export")
	closeSection := func(text string) string {
		return strings.Replace(text, "## [Unreleased]\n", "## [Unreleased]\n\n## [0.0.2] - 2026-12-20\n", 1)
	}
	put(t, r, changelog, closeSection(privateText))
	put(t, r, publicLog, closeSection(publicText))
	put(t, r, featurePath, budgetPost+"\nStart with the answer: what changed\n")
	verdict(t, r, true, "scaffold", "still a draft", "no release post", "canonical release post", "need exact links")
	put(t, r, featurePath, budgetPost)
	_, err := cli(t, r, "--record-baseline")
	if err != nil {
		t.Fatal(err)
	}
	verdict(t, r, false, "still a draft", "no release post")
	out, err := cli(t, r, "publish-posts", "v"+v)
	if err != nil || !strings.Contains(out, "2 file(s) changed") {
		t.Fatal(out, err)
	}
	verdict(t, r, false)
	text := requireText(t, r, featurePath)
	for _, s := range []string{"draft: false", "date: 2026-12-20", "Release [m7gtw 0.0.2](" + releaseBase + v + ")."} {
		if !strings.Contains(text, s) {
			t.Fatal(s)
		}
	}
	out, err = cli(t, r, "publish-posts", v)
	if err != nil || !strings.Contains(out, "0 file(s) changed, nothing to do") {
		t.Fatal(out, err)
	}
	name := blogDir + "/m7gtw-0-0-2.md"
	old := requireText(t, r, name)
	if !strings.Contains(old, "ships: one new feature, with its post") {
		t.Fatal(old)
	}
	put(t, r, name, strings.Replace(old, heading, "Author's note.\n\n"+heading, 1))
	put(t, r, blogDir+"/second.md", strings.Replace(budgetPost, "Budget alerts before the money runs out", "New operator control", 1))
	put(t, r, changelog, strings.Replace(requireText(t, r, changelog), "## [0.0.1]", "## [0.0.2-rc.1]\n### Added\n- New. ("+topic+" "+blogURL+"second/).\n\n## [0.0.1]", 1))
	verdict(t, r, false, "second.md is still a draft", "does not link")
	if _, err := cli(t, r, "publish-posts", v); err != nil {
		t.Fatal(err)
	}
	verdict(t, r, false)
	if !strings.Contains(requireText(t, r, name), "Author's note.") {
		t.Fatal("lost author text")
	}
}
func TestCandidatePostsRequireExactCanonicalIndexAndDownload(t *testing.T) {
	r := scratch(t)
	v := "0.0.2"
	put(t, r, packageFile, `{"version":"0.0.2"}`)
	for _, name := range []string{changelog, publicLog} {
		text := requireText(t, r, name)
		put(t, r, name, strings.Replace(text, "## [Unreleased]", "## [Unreleased]\n\n## [0.0.2] - 2026-12-20", 1))
	}
	if _, err := cli(t, r, "publish-posts", v); err != nil {
		t.Fatal(err)
	}
	verdict(t, r, true)
	name := blogDir + "/m7gtw-0-0-2.md"
	original := requireText(t, r, name)
	put(t, r, name, strings.Replace(original, checksumURL(v), checksumURL("0.0.20"), 1))
	verdict(t, r, true, "canonical release post")
	put(t, r, name, original)
	put(t, r, blogDir+"/alternate.md", original)
	verdict(t, r, true, "duplicate release post")
}

func TestBaselineAndExceptions(t *testing.T) {
	r := scratch(t)
	put(t, r, baselineFile, fmt.Sprintf(`{"version":"0.0.1","commit":"%s","flags":["cost","ui"]}`, strings.Repeat("0", 40)))
	if _, err := cli(t, r); err == nil || !strings.Contains(err.Error(), "fetch the whole history") {
		t.Fatal(err)
	}
	git(t, r, "tag", "v0.0.1", "HEAD")
	verdict(t, r, false)
	_, err := cli(t, r, "--record-baseline")
	if err != nil {
		t.Fatal(err)
	}
	b, err := loadBaseline(r)
	if err != nil || b.Commit != git(t, r, "rev-parse", "HEAD") || !slices.Equal(b.Flags, []string{"budget_alerts", "cost", "ui"}) {
		t.Fatal(b, err)
	}
	put(t, r, packageFile, `{"version":"1.0.0-rc.1"}`)
	if _, err := cli(t, r, "--record-baseline"); err == nil {
		t.Fatal("accepted rc")
	}
	cases := []exception{{"CHANGELOG", "broken", "known note"}}
	if q := except([]string{"CHANGELOG: broken", "other"}, cases); !slices.Equal(q, []string{"other"}) {
		t.Fatal(q)
	}
	if q := except(nil, cases); len(q) != 1 || !strings.Contains(q[0], "no longer matches") {
		t.Fatal(q)
	}
}
func TestTwinsAndSafeWrites(t *testing.T) {
	r := scratch(t)
	linked := "- Twice. ([docs](" + topic + "), [post](" + feature + "))\n"
	unlinked := "- Twice.\n"
	s := strings.Replace(privateText, "### Added\n", "### Added\n"+linked+unlinked, 1)
	put(t, r, changelog, s)
	out, err := cli(t, r, "--fix")
	if err != nil || !strings.Contains(out, "1 unlinked twin(s) dropped") || requireText(t, r, changelog) != strings.Replace(s, unlinked, "", 1) {
		t.Fatal(out, err)
	}
	for _, extra := range []string{linked, "- Twice, sooner.\n"} {
		put(t, r, changelog, strings.Replace(s, unlinked, extra, 1))
		out, err := cli(t, r, "--fix")
		if err != nil || !strings.Contains(out, "0 unlinked twin(s) dropped") {
			t.Fatal(out, err)
		}
	}
	put(t, r, changelog, s+"\n### Changed\n"+linked+unlinked)
	_, err = cli(t, r, "--fix")
	if err != nil || !strings.HasSuffix(requireText(t, r, changelog), linked+unlinked) {
		t.Fatal(err)
	}
	// A later invalid output must leave the feature post and writer's text intact.
	put(t, r, changelog, strings.Replace(privateText, "## [Unreleased]", "## [0.0.2] - 2026-12-20", 1))
	put(t, r, blogDir+"/m7gtw-0-0-2.md", budgetPost)
	before := requireText(t, r, featurePath)
	for _, v := range []string{"v0.0.2-rc.1", "0.0.2"} {
		if _, err := cli(t, r, "publish-posts", v); err == nil || requireText(t, r, featurePath) != before {
			t.Fatal("partial publication", v, err)
		}
	}
	put(t, r, changelog, strings.Replace(requireText(t, r, changelog), feature, blogURL+"unknown/", 1))
	if _, err := cli(t, r, "publish-posts", "0.0.2"); err == nil {
		t.Fatal("published missing feature")
	}
}
func TestConfinedWriter(t *testing.T) {
	r := scratch(t)
	external := filepath.Join(t.TempDir(), "notes.md")
	if err := os.WriteFile(external, []byte("writer"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := r.Remove(featurePath); err != nil {
		t.Fatal(err)
	}
	if err := r.Symlink(external, featurePath); err != nil {
		t.Fatal(err)
	}
	if _, err := readPosts(r); err == nil {
		t.Fatal("followed external link")
	}
	if err := apply(r, []edit{{featurePath, "writer", "changed", true}}); err == nil {
		t.Fatal("replaced outside text")
	}
	b, err := os.ReadFile(external)
	if err != nil || string(b) != "writer" {
		t.Fatal(err)
	}
}

func TestFixPreservesCRLFAndContinuation(t *testing.T) {
	r := scratch(t)
	from := "- A multi-line entry. ([docs](" + topic + "))\n- A multi-line\n  entry.\n"
	raw := strings.ReplaceAll(strings.Replace(privateText, "### Added\n", "### Added\n"+from, 1), "\n", "\r\n")
	put(t, r, changelog, raw)
	if _, err := cli(t, r, "--fix"); err != nil {
		t.Fatal(err)
	}
	got, err := r.ReadFile(changelog)
	if err != nil || string(got) != strings.Replace(raw, "- A multi-line\r\n  entry.\r\n", "", 1) {
		t.Fatal(string(got), err)
	}
}
func TestWriterHandlesConcurrentChangesAndRollback(t *testing.T) {
	r := scratch(t)
	old := requireText(t, r, changelog)
	first, err := prepare(r, edit{changelog, old, "proposed", true})
	if err != nil {
		t.Fatal(err)
	}
	other := "release/new-post.md"
	if err := r.MkdirAll("release", 0755); err != nil {
		t.Fatal(err)
	}
	second, err := prepare(r, edit{other, "", "new", false})
	if err != nil {
		t.Fatal(err)
	}
	files := []stagedEdit{first, second}
	defer cleanup(r, files)
	put(t, r, other, "writer")
	if err := commit(r, files); err == nil || requireText(t, r, other) != "writer" || requireText(t, r, changelog) != old {
		t.Fatal("concurrent create lost or rollback failed", err)
	}
	first, err = prepare(r, edit{changelog, old, "proposed", true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { cleanup(r, []stagedEdit{first}) }()
	put(t, r, changelog, "edited after preparation")
	if err := first.install(r); err == nil || requireText(t, r, changelog) != "edited after preparation" {
		t.Fatal("overwrote concurrent edit", err)
	}
	put(t, r, changelog, old)
	if err := first.install(r); err != nil {
		t.Fatal(err)
	}
	put(t, r, changelog, "edited after first install")
	original := first.backup
	if err := first.restore(r); err == nil || requireText(t, r, changelog) != "edited after first install" || requireText(t, r, original) != old {
		t.Fatal("rollback overwrote a third-party edit", err)
	}
}
func TestMissingReleasePostAndNamespaces(t *testing.T) {
	r := scratch(t)
	s := strings.Replace(privateText, "## [Unreleased]", "## [0.0.2] - 2026-12-20", 1)
	put(t, r, changelog, s)
	_, err := cli(t, r, "publish-posts", "0.0.2")
	if err != nil {
		t.Fatal(err)
	}
	place := blogDir + "/m7gtw-0-0-2.md"
	body := requireText(t, r, place)
	if !strings.Contains(body, releaseBase+"0.0.2") || strings.Contains(body, "gateway-release-lab") {
		t.Fatal("unexpected release link")
	}
	if !strings.Contains(requireText(t, r, featurePath), releaseBase+"0.0.2") {
		t.Fatal("missing article link")
	}
}
