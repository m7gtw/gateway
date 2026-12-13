package main

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const heading = "## What it ships"

var descriptions = []string{
	"What m7gtw %s ships: fixes and improvements, with the signed image and Helm chart of the release.",
	"What m7gtw %s ships: one new feature, with its post, and the signed image and Helm chart of the release.",
	"What m7gtw %s ships: %d new features, each with its post, and the signed image and Helm chart of the release.",
}

func setFront(text, key, value string) (string, error) {
	m := fmRE.FindStringSubmatch(text)
	if m == nil {
		return "", errors.New("a post requires a front matter block")
	}
	block := strings.Split(m[1], "\n")
	found := false
	for i, l := range block {
		if strings.HasPrefix(l, key+":") {
			block[i] = key + ": " + value
			found = true
			break
		}
	}
	if !found {
		block = append(block, key+": "+value)
	}
	return "---\n" + strings.Join(block, "\n") + "\n---\n" + text[len(m[0]):], nil
}
func checksumURL(version string) string {
	return "https://github.com/m7gtw/gateway/releases/download/v" + version + "/SHA256SUMS"
}

func block(version string, posts []post) string {
	lines := []string{heading, "", "Verify the files from the [release page](" + releaseBase + version + ") with the [SHA256SUMS file](" + checksumURL(version) + ").", ""}
	if len(posts) == 0 {
		lines = append(lines, "No new feature: fixes and improvements, listed on the release page.")
	}
	for _, p := range posts {
		title, ok := p.front["title"]
		if !ok {
			title = p.slug
		}
		lines = append(lines, fmt.Sprintf("- [%s](%s%s/): %s", title, blogURL, p.slug, strings.TrimSpace(p.front["description"])))
	}
	return strings.Join(lines, "\n")
}
func releaseText(v, date string, posts []post) string {
	n := len(posts)
	var description string
	if n > 1 {
		description = fmt.Sprintf(descriptions[2], v, n)
	} else {
		description = fmt.Sprintf(descriptions[n], v)
	}
	return fmt.Sprintf("---\ntitle: \"m7gtw %s\"\ndescription: \"%s\"\ndate: %s\nauthor: team\ncategory: release\nversion: \"%s\"\ntags: [deploy]\ndocs:\n  - title: Quickstart\n    href: /docs/start/quickstart/\n  - title: Operations\n    href: /docs/operate/operations/\ndraft: false\n---\n\nThe [m7gtw %s release page](%s%s) lists the signed image, Helm chart and verification instructions once published.\n\n%s\n\n## Upgrade\n\nThe [Quickstart](https://m7gtw.com/docs/start/quickstart/) installs this version; the release page lists every change.\n", v, description, date, v, v, releaseBase, v, block(v, posts))
}

var draftTrue = regexp.MustCompile(`(?m)^draft: true$`)

func publish(t *tree, version string) ([]edit, []string, int, error) {
	if !finalRE.MatchString(version) {
		return nil, nil, 0, fmt.Errorf("%s is not a final version (x.y.z); a release candidate has no posts", version)
	}
	log, err := read(t.Root, changelog)
	if err != nil {
		return nil, nil, 0, err
	}
	ss := parseLog(log)
	sec, ok := findSection(ss, version)
	if !ok || sec.date == "" {
		return nil, nil, 0, fmt.Errorf("%s has no dated section for %s", changelog, version)
	}
	posts, err := readPosts(t)
	if err != nil {
		return nil, nil, 0, err
	}
	slugs := shipped(ss, version)
	var found []post
	var edits []edit
	var report []string
	relSlug := "m7gtw-" + strings.ReplaceAll(version, ".", "-")
	for _, slug := range slugs {
		p, ok := posts[slug]
		if !ok {
			return nil, nil, 0, errors.New(missingPost(slug))
		}
		if slug == relSlug {
			return nil, nil, 0, errors.New("release post cannot be its own feature")
		}
		found = append(found, p)
		text := p.text
		var done []string
		if p.draft() {
			text, err = setFront(text, "draft", "false")
			if err == nil {
				text, err = setFront(text, "date", sec.date)
			}
			if err != nil {
				return nil, nil, 0, err
			}
			done = append(done, "published")
		}
		if !strings.Contains(p.body, "]("+releaseBase+version+")") {
			text = strings.TrimRight(text, "\n") + fmt.Sprintf("\n\nRelease [m7gtw %s](%s%s).\n", version, releaseBase, version)
			done = append(done, "release link")
		}
		if len(done) > 0 {
			edits = append(edits, edit{p.rel, p.raw, text, true})
			report = append(report, p.rel+": "+strings.Join(done, ", "))
		}
	}
	name := blogDir + "/" + relSlug + ".md"
	if p, ok := posts[relSlug]; ok {
		start := strings.Index(p.text, "\n"+heading+"\n")
		if start < 0 {
			return nil, nil, 0, fmt.Errorf("%s has no %q heading; put it back above the list", name, heading)
		}
		tail := p.text[start+1:]
		end := strings.Index(tail, "\n## ")
		after := ""
		if end >= 0 {
			after = tail[end:]
		}
		text := p.text[:start+1] + block(version, found) + "\n" + after
		if draftTrue.MatchString(text) {
			text, err = setFront(text, "draft", "false")
			if err != nil {
				return nil, nil, 0, err
			}
		}
		if text != p.text {
			edits = append(edits, edit{name, p.raw, text, true})
			report = append(report, name+": updated")
		}
	} else {
		edits = append(edits, edit{name, "", releaseText(version, sec.date, found), false})
		report = append(report, name+": created")
	}
	return edits, report, len(found), nil
}
