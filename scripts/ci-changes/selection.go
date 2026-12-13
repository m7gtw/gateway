package main

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

type area uint8

const (
	areaGo area = 1 << iota
	areaConsole
	areaSite
	areaBuild
	all = areaGo | areaConsole | areaSite | areaBuild
)
const module = "github.com/m7gtw/gateway/"
const raceParts = 12

type rule struct {
	pattern string
	areas   area
}

var matchers = func() []*regexp.Regexp {
	matchers := make([]*regexp.Regexp, len(rules))
	for i, rule := range rules {
		parts := strings.Split(rule.pattern, "**")
		for j, part := range parts {
			parts[j] = strings.ReplaceAll(regexp.QuoteMeta(part), `\*`, "[^/]*")
		}
		matchers[i] = regexp.MustCompile("^(?s:" + strings.Join(parts, ".*") + ")$")
	}
	return matchers
}()

func areas(name string) (area, bool) {
	if !utf8.ValidString(name) || strings.ContainsAny(name, "\r\n") {
		return all, false
	}
	if measuredPage(name) {
		return areaSite, true
	}
	for i, re := range matchers {
		if re.MatchString(name) {
			return rules[i].areas, true
		}
	}
	return all, false
}

type selection struct {
	areas          area
	race, packages []string
	fuzz           bool
}

func round() []string {
	parts := make([]string, raceParts)
	for i := range parts {
		parts[i] = fmt.Sprintf("%d/%d", i+1, raceParts)
	}
	return parts
}

func anyPrefix(name string, prefixes ...string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

var packageName = regexp.MustCompile(`^[A-Za-z0-9_./-]+$`)

func selectPaths(paths []string, isDir func(string) bool) (selection, []string) {
	var unknown []string
	result := selection{race: []string{}}
	var packages []string
	whole := false
	for _, name := range paths {
		area, known := areas(name)
		result.areas |= area
		if !known {
			unknown = append(unknown, name)
		}
		if area == all {
			whole = true
			continue
		}
		if area&areaGo == 0 {
			continue
		}
		inRoot := anyPrefix(name, "internal/", "cmd/", "ee/", "api/", "config/")
		if !strings.HasSuffix(name, ".go") && !strings.Contains(name, "/testdata/") {
			whole = whole || inRoot
			continue
		}
		dir, _, _ := strings.Cut(path.Dir(name)+"/", "/testdata/")
		dir = strings.TrimSuffix(dir, "/")
		if !inRoot || dir == "internal/gateway" || strings.HasPrefix(dir, "internal/gateway/") || !packageName.MatchString(dir) || !isDir(dir) {
			whole = true
			continue
		}
		packages = append(packages, module+dir)
	}
	slices.Sort(packages)
	packages = slices.Compact(packages)
	switch {
	case whole || len(packages) > 5:
		result.race = round()
		result.fuzz = result.areas&areaGo != 0
	case len(packages) > 0:
		result.race = []string{"changed"}
		result.packages = packages
	}
	return result, unknown
}

// These landing views are consumed by Unit web and the browser tests.
// Keep package/config changes and any other site inputs on the existing policy.
var landingViews = []string{
	"site/landing/src/copy.ts",
	"site/landing/src/components/Home.astro",
	"site/landing/src/components/RequestPath.astro",
}

var article = regexp.MustCompile(`^site/landing/src/content/blog/en/[a-z0-9-]+\.md$`)
var doc = regexp.MustCompile(`^(site/landing/src/content/blog/en/|(docs-site/src/content/docs/|docs/)([A-Za-z0-9_.-]+/)*)[A-Za-z0-9_.-]+\.md$`)

// Only these generated Markdown pages and their two published copies are
// eligible for the measurement-table prose path. Their JSON stays on full CI.
func measuredPage(name string) bool {
	for _, prefix := range []string{"docs/", "docs-site/public/", "docs-site/src/content/docs/"} {
		if page, ok := strings.CutPrefix(name, prefix); ok {
			switch page {
			case "performance/guardrail-latency.md", "performance/judge-guardrails.md", "performance/trajectory-routing.md",
				"performance/trace-explorer.md", "performance/query-language.md", "performance/topics.md", "performance/prompt-traffic.md",
				"performance/sessions-and-users.md", "performance/otlp-ingest.md", "benchmarks/span-store-engines.md":
				return true
			}
		}
	}
	return false
}

type policy struct {
	PerformanceTables bool     `json:"performance_tables"`
	Prose             bool     `json:"prose"`
	HasBlog           bool     `json:"has_blog"`
	Extended          bool     `json:"extended"`
	StaticParts       []string `json:"static_parts"`
	UnitParts         []string `json:"unit_parts"`
	Contracts         bool     `json:"contracts"`
	BrowserCount      int      `json:"browser_count"`
	ChangedSpecs      []string `json:"changed_specs"`
	SiteSpecs         []string `json:"site_specs"`
}

func (s *selection) plan(paths []string, extended bool, isFile func(string) bool) policy {
	p := policy{Prose: len(paths) > 0 && s.areas&areaSite != 0, Extended: extended, StaticParts: []string{}, UnitParts: []string{}, BrowserCount: 3, ChangedSpecs: []string{}, SiteSpecs: []string{}}
	full := extended || len(paths) == 0
	landingOnly := len(paths) > 0
	var docs, scripts bool
	for _, name := range paths {
		a, known := areas(name)
		full = full || a == all
		landingOnly = landingOnly && slices.Contains(landingViews, name)
		p.Prose = p.Prose && known && a&areaSite != 0 && (doc.MatchString(name) || measuredPage(name))
		p.PerformanceTables = p.PerformanceTables || measuredPage(name)
		p.HasBlog = p.HasBlog || article.MatchString(name)
		docs = docs || (strings.HasPrefix(name, "docs/") && !measuredPage(name))
		scripts = scripts || anyPrefix(name, "clients/", "scripts/")
		p.Contracts = p.Contracts || strings.HasPrefix(name, "design-tokens/")
		if strings.HasSuffix(name, ".spec.mjs") && isFile(name) {
			switch {
			case strings.HasPrefix(name, "web/tests/browser/"):
				p.ChangedSpecs = append(p.ChangedSpecs, name)
			case strings.HasPrefix(name, "web/tests/docs-site/"):
				p.SiteSpecs = append(p.SiteSpecs, name)
			}
		}
	}
	slices.Sort(p.ChangedSpecs)
	slices.Sort(p.SiteSpecs)
	p.ChangedSpecs = slices.Compact(p.ChangedSpecs)
	p.SiteSpecs = slices.Compact(p.SiteSpecs)
	if extended {
		p.BrowserCount = 12
	} else {
		s.fuzz = false
		if len(s.race) > 0 {
			s.race = []string{"critical"}
			s.packages = nil
		}
	}
	if !p.Prose || docs {
		p.StaticParts = append(p.StaticParts, "checks")
	}
	if !p.Prose {
		if full || s.areas&areaGo != 0 {
			p.StaticParts = append(p.StaticParts, "go", "deprecated")
		}
		if full || s.areas&areaGo != 0 || (s.areas&areaConsole == 0 && !landingOnly) || scripts {
			p.UnitParts = append(p.UnitParts, "scripts")
			p.Contracts = true
		}
		switch {
		case full || s.areas&areaSite != 0:
			p.UnitParts = append(p.UnitParts, "web")
		case s.areas&areaConsole != 0:
			p.UnitParts = append(p.UnitParts, "console")
		}
	}
	return p
}
