package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func exists(string) bool { return true }

func TestSelections(t *testing.T) {
	for _, tc := range []struct {
		name    string
		flags   area
		race    string
		unknown bool
	}{
		{"docs/quickstart.md", areaGo | areaSite, "", false}, {"CHANGELOG.md", areaGo | areaSite, "", false},
		{"AGENTS.md", 0, "", false}, {"internal/gateway/AGENTS.md", 0, "", false}, {"skills/release/SKILL.md", 0, "", false},
		{"internal/gateway/chat.go", areaGo | areaBuild, "whole", false}, {"internal/config/config.go", areaGo | areaBuild, "changed", false},
		{"internal/config/testdata/x/sample.yaml", areaGo | areaBuild, "changed", false}, {"web/ui.go", areaGo | areaBuild, "whole", false},
		{"extensions/sample/main.go", areaGo | areaBuild, "whole", false}, {"web/src/pages/Keys.tsx", areaConsole | areaBuild, "", false},
		{"web/src/x.go", areaConsole | areaBuild, "", false}, {"scripts/check-private-data/main_test.go", 0, "", false},
		{"scripts/ci/go.sh", all, "whole", false}, {"release/next-version", all, "whole", false}, {"go.mod", all, "whole", false},
		{"web/package-lock.json", all, "whole", false}, {".github/workflows/ci.yml", all, "whole", false}, {"a-new-top-level-file", all, "whole", true},
		{"config/gateway.yaml", areaGo | areaBuild, "whole", false}, {"internal/config/feature_integrity_audit.json", areaGo | areaBuild, "whole", false}, {"api/openapi.yaml", areaGo | areaBuild | areaSite, "whole", false},
		{"internal/name\ninvalid/x.go", all, "whole", true}, {"skills/a\nb.txt", all, "whole", true}, {"skills/\xff", all, "whole", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, unknown := selectPaths([]string{tc.name}, exists)
			var want []string
			switch tc.race {
			case "whole":
				want = round()
			case "changed":
				want = []string{"changed"}
			}
			if result.areas != tc.flags || !slices.Equal(result.race, want) || (len(unknown) > 0) != tc.unknown || result.fuzz != (tc.race == "whole") {
				t.Errorf("%+v unknown %q", result, unknown)
			}
		})
	}
	names := []string{"internal/config/config.go", "internal/config/testdata/x/sample.yaml"}
	s, _ := selectPaths(names, exists)
	if !slices.Equal(s.packages, []string{module + "internal/config"}) {
		t.Fatal(s)
	}
	s, _ = selectPaths(names, func(string) bool { return false })
	if !slices.Equal(s.race, round()) {
		t.Fatal(s)
	}
	var many []string
	for i := 0; i < 6; i++ {
		many = append(many, fmt.Sprintf("internal/p%d/x.go", i))
	}
	s, _ = selectPaths(many, exists)
	if !slices.Equal(s.race, round()) {
		t.Fatal(s)
	}
}

func TestDelivery(t *testing.T) {
	for _, tc := range []struct {
		names, static, unit string
		prose, contracts    bool
	}{
		{"docs-site/src/content/docs/start/gateway.md", "", "", true, false},
		{"docs/hosted-platforms.md", "checks", "", true, false},
		{"web/src/pages/Keys.tsx", "checks", "console", false, false},
		{"internal/gateway/chat.go", "checks go deprecated", "scripts", false, true},
		{"docs/AGENTS.md", "checks", "scripts", false, true},
		{"internal/gateway/chat.go web/src/pages/Keys.tsx", "checks go deprecated", "scripts console", false, true},
		{"docs/quickstart.md go.mod", "checks go deprecated", "scripts web", false, true},
		{"design-tokens/tokens.json", "checks", "web", false, true},
		{"scripts/ci-changes/main.go", "checks go deprecated", "scripts web", false, true},
		{"api/openapi.yaml", "checks go deprecated", "scripts web", false, true},
		{"site/landing/src/content/blog/en/news.md", "", "", true, false},
		{"site/landing/src/copy.ts", "checks", "web", false, false},
		{"site/landing/src/components/Home.astro site/landing/src/components/RequestPath.astro", "checks", "web", false, false},
		{"site/landing/src/copy.ts site/landing/package-lock.json", "checks go deprecated", "scripts web", false, true},
		{"site/landing/src/copy.ts design-tokens/tokens.json", "checks", "web", false, true},
		{"site/landing/src/copy.ts api/openapi.yaml", "checks go deprecated", "scripts web", false, true},
	} {
		paths := strings.Fields(tc.names)
		s, _ := selectPaths(paths, exists)
		p := s.plan(paths, false, exists)
		if strings.Join(p.StaticParts, " ") != tc.static || strings.Join(p.UnitParts, " ") != tc.unit || p.Prose != tc.prose || p.Contracts != tc.contracts || s.fuzz {
			t.Errorf("%s: %+v", tc.names, p)
		}
	}
	for _, extended := range []bool{false, true} {
		s := selection{areas: all, race: round(), fuzz: true}
		p := s.plan(nil, extended, exists)
		if s.fuzz != extended || extended && (p.BrowserCount != 12 || !slices.Equal(s.race, round())) || !extended && (p.BrowserCount != 3 || !slices.Equal(s.race, []string{"critical"})) {
			t.Fatal(s, p)
		}
	}
	paths := []string{"web/tests/browser/b.spec.mjs", "web/tests/browser/a.spec.mjs", "web/tests/browser/a.spec.mjs", "web/tests/docs-site/one.spec.mjs", "web/tests/docs-site/deleted.spec.mjs"}
	s, _ := selectPaths(paths, exists)
	p := s.plan(paths, false, func(p string) bool { return !strings.Contains(p, "deleted") })
	if !slices.Equal(p.ChangedSpecs, []string{paths[1], paths[0]}) || !slices.Equal(p.SiteSpecs, []string{paths[3]}) {
		t.Fatal(p)
	}
}

func TestLandingViewInExtendedQualification(t *testing.T) {
	paths := []string{"site/landing/src/copy.ts"}
	s, _ := selectPaths(paths, exists)
	p := s.plan(paths, true, exists)
	if !p.Contracts || !slices.Equal(p.UnitParts, []string{"scripts", "web"}) {
		t.Fatalf("extended landing plan: %+v", p)
	}
}

func TestUnusualDocPathSelectsFullDelivery(t *testing.T) {
	for _, path := range []string{"docs/group\na/page.md", "docs-site/src/content/docs/\xff/page.md", "docs/group\r/page.md"} {
		s, unknown := selectPaths([]string{path}, exists)
		p := s.plan([]string{path}, false, exists)
		if len(unknown) != 1 || p.Prose || !p.Contracts || !slices.Equal(p.StaticParts, []string{"checks", "go", "deprecated"}) || !slices.Equal(p.UnitParts, []string{"scripts", "web"}) {
			t.Fatalf("%q: %#v", path, p)
		}
	}
}

func TestDeployInputs(t *testing.T) {
	body, err := os.ReadFile("../../.github/workflows/deploy-site.yml")
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile("(?m)^on:\n  push:\n    branches: \\[main\\]\n    paths:\n((?:      - .*\n)+)").FindSubmatch(body)
	if len(block) != 2 {
		t.Fatal("missing deployment paths")
	}
	lines := strings.FieldsFunc(string(block[1]), func(r rune) bool { return r == '\n' })
	if len(lines) < 6 {
		t.Fatal("missing deployment paths")
	}
	for _, line := range lines {
		glob := strings.Trim(strings.TrimPrefix(strings.TrimSpace(line), "- "), "'\x22")
		name := strings.ReplaceAll(glob, "**", "x/y.md")
		a, known := areas(name)
		if !known || a&areaSite == 0 {
			t.Errorf("%q deploys without a site build", glob)
		}
	}
}

func TestCommand(t *testing.T) {
	root := t.TempDir()
	var out, diag bytes.Buffer
	invoke := func(args ...string) int { out.Reset(); diag.Reset(); return run(root, args, &out, &diag) }
	for _, args := range [][]string{nil, {"--all", "--base", "HEAD"}, {"--race-graph", "x"}, {"--profile", "oops", "--all"}} {
		if invoke(args...) != 2 {
			t.Fatal(args)
		}
	}
	if invoke("--all") != 0 || !strings.Contains(out.String(), "candidate=false\n") || !strings.Contains(out.String(), "fuzz=true\n") {
		t.Fatal(out.String(), diag.String())
	}
	graph := filepath.Join(t.TempDir(), "graph")
	if err := os.WriteFile(graph, []byte("a\nb a\nc b\nd x\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if invoke("--race-graph", graph, "--packages", "a") != 0 || out.String() != "{\x22go_unit\x22:[\x22a\x22,\x22b\x22,\x22c\x22]}\n" {
		t.Fatal(out.String(), diag.String())
	}
	if invoke("--race-graph", graph, "--packages", "removed") == 0 {
		t.Fatal("accepted missing package")
	}
	g := func(args ...string) string {
		s, e := git(root, args...)
		if e != nil {
			t.Fatal(e)
		}
		return strings.TrimSpace(s)
	}
	g("init", "-q")
	g("config", "user.name", "Test")
	g("config", "user.email", "test@example.invalid")
	g("commit", "--allow-empty", "-qm", "base")
	base := g("rev-parse", "HEAD")
	if invoke("--base", base, "--head", base) != 0 || !strings.Contains(out.String(), "race=[]\n") {
		t.Fatal(out.String(), diag.String())
	}
	file := func(p string) {
		name := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	file("site/landing/src/content/blog/en/post.md")
	g("add", ".")
	g("commit", "-qm", "post")
	post := g("rev-parse", "HEAD")
	if invoke("--base", base, "--profile", "delivery") != 0 || !strings.Contains(out.String(), "editorial=true\n") {
		t.Fatal(out.String(), diag.String())
	}
	file("release/next-version")
	g("add", ".")
	g("commit", "-qm", "version")
	if invoke("--base", base) != 0 || !strings.Contains(out.String(), "editorial=false\ncandidate=true\n") {
		t.Fatal(out.String(), diag.String())
	}
	file("internal/config/input.go")
	g("add", ".")
	g("commit", "-qm", "input")
	if invoke("--base", "HEAD^") != 0 || out.String() != "go=true\nconsole=false\nsite=false\nbuild=true\nrace=[\x22changed\x22]\nrace_packages=github.com/m7gtw/gateway/internal/config\nfuzz=false\neditorial=false\ncandidate=false\n" {
		t.Fatal(out.String(), diag.String())
	}
	file("web/tests/browser/check.spec.mjs")
	g("add", ".")
	g("commit", "-qm", "browser")
	out.Reset()
	if code := run(filepath.Join(root, "web"), []string{"--base", "HEAD^", "--profile", "delivery"}, &out, &diag); code != 0 || !strings.Contains(out.String(), `"changed_specs":["web/tests/browser/check.spec.mjs"]`) {
		t.Fatal(out.String(), diag.String())
	}
	if invoke("--base", "invalid-ref") == 0 {
		t.Fatal("accepted invalid base")
	}
	if invoke("--base", post, "--head", post) != 0 {
		t.Fatal(diag.String())
	}
}

func TestPublishedMeasurementsAndTwins(t *testing.T) {
	realPaths := []string{"docs/performance/trajectory-routing.md", "docs-site/public/performance/trajectory-routing.md", "docs-site/src/content/docs/performance/trajectory-routing.md"}
	s, unknown := selectPaths(realPaths, exists)
	p := s.plan(realPaths, false, exists)
	if len(unknown) != 0 || s.areas != areaSite || !p.Prose || !p.PerformanceTables || len(p.StaticParts) != 0 || len(p.UnitParts) != 0 {
		t.Fatal(s, p, unknown)
	}
	for _, other := range []string{"go.mod", "docs/AGENTS.md", "docs/performance/trajectory-routing.json", "docs-site/public/performance/worker.mjs", "docs-site/public/extra/note.md", "docs-site/public/performance/X\nY/page.md"} {
		paths := append(slices.Clone(realPaths), other)
		s, _ := selectPaths(paths, exists)
		if s.plan(paths, false, exists).Prose {
			t.Fatal("mixed or invalid change selected prose:", other)
		}
	}
}

func TestOmittedMeasurementTwinStillRequiresVerification(t *testing.T) {
	for _, name := range []string{"docs/performance/trajectory-routing.md", "docs-site/public/performance/judge-guardrails.md", "docs-site/src/content/docs/performance/guardrail-latency.md"} {
		paths := []string{name}
		s, _ := selectPaths(paths, exists)
		p := s.plan(paths, false, exists)
		if !p.Prose || !p.PerformanceTables {
			t.Fatal("missing twin verification", name, p)
		}
	}
}

func TestExplorerAndSpanMeasurementsStayOnTheirPublishedPaths(t *testing.T) {
	for _, page := range []string{"performance/trace-explorer", "performance/query-language", "performance/topics", "performance/prompt-traffic", "performance/sessions-and-users", "performance/otlp-ingest", "benchmarks/span-store-engines"} {
		paths := []string{"docs/" + page + ".md", "docs-site/public/" + page + ".md", "docs-site/src/content/docs/" + page + ".md"}
		for _, changed := range [][]string{paths, paths[:1], paths[1:2], paths[2:]} {
			s, unknown := selectPaths(changed, exists)
			p := s.plan(changed, false, exists)
			g, j := codeQL(changed)
			if len(unknown) > 0 || s.areas != areaSite || !p.Prose || !p.PerformanceTables || g || j {
				t.Fatal(changed, s, p, g, j)
			}
		}
		for _, extra := range []string{"docs/" + page + ".json", "scripts/render-performance-table/explorer.go", "docs-site/public/benchmarks/other.md"} {
			changed := append(slices.Clone(paths), extra)
			s, _ := selectPaths(changed, exists)
			if s.plan(changed, false, exists).Prose {
				t.Fatal("mixed change selected prose", changed)
			}
		}
	}
}
