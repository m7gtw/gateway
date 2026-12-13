package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

type twin struct{ keep, drop entry }

func twins(ss []section) []twin {
	var out []twin
	for _, s := range ss {
		type key struct{ category, bare string }
		linked := map[key]entry{}
		for _, e := range s.entries {
			if trailingRE.MatchString(e.text) {
				k := key{e.category, strings.TrimRight(trailingRE.ReplaceAllString(e.text, ""), " .")}
				if _, ok := linked[k]; !ok {
					linked[k] = e
				}
			}
		}
		for _, e := range s.entries {
			if !trailingRE.MatchString(e.text) {
				if found, ok := linked[key{e.category, strings.TrimRight(e.text, " .")}]; ok {
					out = append(out, twin{found, e})
				}
			}
		}
	}
	return out
}

var tagBlock = regexp.MustCompile(`(?s)export const TAGS[^{]*\{(.*?)\n\};`)
var tagName = regexp.MustCompile(`(?m)^\s*"?([a-z0-9-]+)"?\s*:`)

func checkFront(t *tree, posts map[string]post) []string {
	tax, e1 := read(t.Root, taxonomy)
	data, e2 := read(t.Root, authors)
	var people map[string]json.RawMessage
	block := tagBlock.FindStringSubmatch(tax)
	var tags []string
	if block != nil {
		tags = groups(tagName, block[1], true)
	}
	if e1 != nil || e2 != nil || len(tags) == 0 || json.Unmarshal([]byte(data), &people) != nil || len(people) == 0 {
		return []string{fmt.Sprintf("%s, %s: cannot read the blog's closed lists", taxonomy, authors)}
	}
	var problems []string
	for _, slug := range slices.Sorted(maps.Keys(posts)) {
		p := posts[slug]
		seen := map[string]bool{}
		var unknown []string
		for _, tag := range p.tags {
			if !slices.Contains(tags, tag) {
				unknown = append(unknown, tag)
			}
			seen[tag] = true
		}
		if len(unknown) > 0 {
			problems = append(problems, fmt.Sprintf("%s: tag(s) %s not in %s", p.rel, strings.Join(unknown, ", "), taxonomy))
		}
		if len(p.tags) < 1 || len(p.tags) > 4 || len(seen) != len(p.tags) {
			problems = append(problems, p.rel+": tags must be one to 4, none repeated")
		}
		author := strings.Trim(p.front["author"], "'\042")
		if _, ok := people[author]; !ok {
			problems = append(problems, fmt.Sprintf("%s: author '%s' is not in %s", p.rel, author, authors))
		}
		for _, href := range p.hrefs {
			if !strings.HasPrefix(href, "/docs/") || strings.ContainsAny(href, "\"<>") || strings.ContainsFunc(href, unicode.IsSpace) {
				problems = append(problems, fmt.Sprintf("%s: docs link %q is not a /docs/ path", p.rel, href))
				continue
			}
			_, problem := t.docsPage(href[len("/docs/"):])
			if problem != "" {
				problems = append(problems, p.rel+": its docs list "+problem)
			}
		}
	}
	return problems
}
func checkDocs(t *tree, e entry, label string, b baseline, isPending bool) ([]string, error) {
	links := groups(docsRE, e.text, false)
	if len(links) == 0 {
		return []string{e.prefix(label) + ": link the docs page that explains it (https://m7gtw.com/docs/<page>/)"}, nil
	}
	var pages, problems []string
	for _, link := range links {
		page, p := t.docsPage(link)
		if p != "" {
			problems = append(problems, fmt.Sprintf("%s:%d [%s] %s", label, e.line, e.section, p))
		} else {
			pages = append(pages, page)
		}
	}
	if isPending && len(pages) > 0 && len(problems) == 0 {
		changed := false
		for _, page := range pages {
			yes, err := t.changed(b.Commit, page)
			if err != nil {
				return nil, err
			}
			if yes {
				changed = true
				break
			}
		}
		if !changed {
			problems = append(problems, fmt.Sprintf("%s: none of its docs pages changed since release %s (%s); update the page that explains the change", e.prefix(label), b.Version, strings.Join(pages, ", ")))
		}
	}
	return problems, nil
}

var scaffold = []string{"One sentence of 50 to 170 characters", "Uma frase de 50 a 170 caracteres", "Start with the answer: what changed", "Comece pela resposta: o que mudou"}

func missingPost(slug string) string {
	return fmt.Sprintf("links the post %s, which has no file %s/%s.md", slug, blogDir, slug)
}
func checkShipped(ss []section, version string, posts map[string]post) []string {
	var problems []string
	prefix := "release " + version + ": "
	slugs := shipped(ss, version)
	for _, slug := range slugs {
		p, ok := posts[slug]
		switch {
		case !ok:
			problems = append(problems, prefix+missingPost(slug))
		case p.draft():
			problems = append(problems, prefix+p.rel+" is still a draft")
		case !linksRelease(p.body, version):
			problems = append(problems, prefix+p.rel+" does not link its release page "+releaseBase+version)
		}
	}
	for _, slug := range slices.Sorted(maps.Keys(posts)) {
		p := posts[slug]
		if p.front["category"] != "release" || p.front["version"] != version {
			continue
		}
		if p.draft() {
			problems = append(problems, prefix+"the release post "+p.rel+" is still a draft")
		}
		for _, feature := range slugs {
			if other, ok := posts[feature]; ok && !strings.Contains(p.body, blogURL+feature+"/") {
				problems = append(problems, prefix+"the release post "+p.rel+" does not link "+other.rel)
			}
		}
		return problems
	}
	return append(problems, prefix+"no release post (category: release, version: "+version+")")
}

func candidatePosts(ss []section, version string, posts map[string]post) []string {
	problems := checkShipped(ss, version, posts)
	slug := "m7gtw-" + strings.ReplaceAll(version, ".", "-")
	index := posts[slug]
	if index.front["category"] != "release" || index.front["version"] != version || !strings.Contains(index.body, "]("+checksumURL(version)+")") || !strings.Contains(index.body, "]("+releaseBase+version+")") {
		problems = append(problems, "release "+version+": the canonical release post must link the release page and versioned SHA256SUMS")
	}
	for _, other := range slices.Sorted(maps.Keys(posts)) {
		p := posts[other]
		if other != slug && p.front["category"] == "release" && p.front["version"] == version {
			problems = append(problems, "release "+version+": duplicate release post "+p.rel)
		}
	}
	for _, feature := range shipped(ss, version) {
		if !strings.Contains(index.body, "]("+blogURL+feature+"/)") || !strings.Contains(posts[feature].body, "]("+releaseBase+version+")") {
			problems = append(problems, "release "+version+": the release index and feature post need exact links for "+feature)
		}
	}
	return problems
}

type exception struct{ label, head, reason string }

func except(problems []string, exceptions []exception) []string {
	kept := []string{}
	used := map[int]bool{}
	for _, p := range problems {
		found := false
		for i, e := range exceptions {
			if strings.HasPrefix(p, e.label) && strings.Contains(p, e.head) {
				used[i] = true
				found = true
				break
			}
		}
		if !found {
			kept = append(kept, p)
		}
	}
	for i, e := range exceptions {
		if !used[i] {
			kept = append(kept, "EXCEPTIONS: "+e.label+" "+e.head+" no longer matches a problem; remove it")
		}
	}
	return kept
}

var exceptions = []exception{}

func check(t *tree, release bool) ([]string, []string, error) {
	b, err := loadBaseline(t)
	if err != nil {
		return nil, nil, err
	}
	raw, err := read(t.Root, changelog)
	if err != nil {
		return nil, nil, err
	}
	ss := parseLog(raw)
	priv, ok := pending(ss, b.Version)
	if !ok {
		return nil, nil, errors.New("the last recorded release " + b.Version + " has no section in the change log")
	}
	pubPath, err := t.publicLog()
	if err != nil {
		return nil, nil, err
	}
	pubAll, pub, publicText := ss, priv, raw
	multi := pubPath != changelog
	if multi {
		publicText, err = read(t.Root, pubPath)
		if err != nil {
			return nil, nil, err
		}
		pubAll = parseLog(publicText)
		pub, _ = pending(pubAll, b.Version)
	}
	posts, err := readPosts(t)
	if err != nil {
		return nil, nil, err
	}
	var problems, notes []string
	ready := map[string]bool{}
	if release {
		version, err := declared(t)
		if err != nil {
			return nil, nil, err
		}
		if version == b.Version {
			notes = append(notes, "release gate: the declared version "+version+" is the last recorded release; nothing more to check")
		} else {
			if _, ok := findSection(ss, version); !ok {
				problems = append(problems, fmt.Sprintf("%s: no \"## [%s] - <date>\" section for the declared version %s; close [Unreleased] first", changelog, version, version))
			}
			if _, ok := findSection(pubAll, version); multi && finalRE.MatchString(version) && !ok {
				problems = append(problems, fmt.Sprintf("%s: no \"## [%s] - <date>\" section for the declared version %s", pubPath, version, version))
			}
			if _, exists := findSection(ss, version); exists && finalRE.MatchString(version) {
				problems = append(problems, candidatePosts(ss, version, posts)...)
			}
			for _, s := range ss {
				ready[s.name] = s.name == version || strings.HasPrefix(s.name, version+"-rc.")
			}
		}
	}
	type input struct {
		name         string
		sections     []section
		pendingCount int
		private      bool
	}
	inputs := []input{{changelog, priv, len(priv), true}}
	if multi {
		all := slices.Clone(pub)
		for _, s := range pubAll {
			if s.name != "Unreleased" {
				if _, ok := findSection(pub, s.name); !ok {
					all = append(all, s)
				}
				break
			}
		}
		inputs = append(inputs, input{pubPath, all, len(pub), false})
	}
	for _, in := range inputs {
		for i, s := range in.sections {
			for _, e := range s.entries {
				if e.category != "Added" && e.category != "Changed" || in.private && contributorRE.MatchString(e.text) {
					continue
				}
				found, err := checkDocs(t, e, in.name, b, i < in.pendingCount)
				if err != nil {
					return nil, nil, err
				}
				problems = append(problems, found...)
			}
		}
		for _, pair := range twins(in.sections[:in.pendingCount]) {
			problems = append(problems, fmt.Sprintf("%s: the same entry as line %d without its links; go run ./scripts/check-release-content --fix drops the unlinked twin", pair.drop.prefix(in.name), pair.keep.line))
		}
	}
	problems = append(problems, checkFront(t, posts)...)
	if multi {
		var missing []string
		publicNames := breaking(publicText)
		for _, name := range breaking(raw) {
			if !slices.Contains(publicNames, name) && !slices.Contains(missing, name) {
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			problems = append(problems, pubPath+" [Unreleased] has no **Breaking** entry naming `"+strings.Join(missing, "`, `")+"`")
		}
	}
	var withPosts []string
	count := func(ss []section) int {
		n := 0
		for _, s := range ss {
			n += len(s.entries)
		}
		return n
	}
	for _, s := range priv {
		for _, e := range s.entries {
			slugs := groups(blogRE, e.text, true)
			if len(slugs) > 0 {
				withPosts = append(withPosts, e.text)
			}
			if e.category != "Added" || contributorRE.MatchString(e.text) {
				continue
			}
			if len(slugs) == 0 {
				problems = append(problems, e.prefix(changelog)+": a new feature links its post")
			}
			for _, slug := range slugs {
				p, ok := posts[slug]
				if !ok {
					problems = append(problems, e.prefix(changelog)+": "+missingPost(slug))
					continue
				}
				if ready[s.name] && slices.ContainsFunc(scaffold, func(v string) bool { return strings.Contains(p.body, v) || strings.Contains(p.front["description"], v) }) {
					problems = append(problems, e.prefix(changelog)+": "+p.rel+" still holds the new-post scaffold's text")
				}
			}
		}
	}
	ids, err := flags(t)
	if err != nil {
		return nil, nil, err
	}
	fresh := 0
	for _, id := range ids {
		if slices.Contains(b.Flags, id) {
			continue
		}
		fresh++
		if !slices.ContainsFunc(withPosts, func(text string) bool { return strings.Contains(text, "`"+id+"`") }) {
			problems = append(problems, fmt.Sprintf("%s: the new flag `%s` (not in release %s) is named by no unreleased entry that links its post", changelog, id, b.Version))
		}
	}
	notes = append(notes, fmt.Sprintf("%d unreleased private and %d unreleased public entries, %d new flag(s) since %s", count(priv), count(pub), fresh, b.Version))
	if b.Version == grandfathered {
		notes = append(notes, fmt.Sprintf("release %s and earlier (%d private entries) predate these checks and are not checked", grandfathered, count(ss)-count(priv)))
	} else {
		problems = append(problems, checkShipped(ss, b.Version, posts)...)
	}
	return except(problems, exceptions), notes, nil
}
