package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

type liveResponses map[string]string

func (r liveResponses) RoundTrip(q *http.Request) (*http.Response, error) {
	b, ok := r[q.URL.String()]
	if !ok {
		return nil, fmt.Errorf("unexpected request %s", q.URL)
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(b)), Header: make(http.Header), Request: q}, nil
}

func TestLiveSiteReadsTheTagAndImmutableDeployment(t *testing.T) {
	v := "12.34.105"
	deployment := "https://abc012.m7gtw.pages.dev"
	content := entry{text: "Details (https://m7gtw.com/docs/security/keys/#budget) in https://m7gtw.com/blog/keys/."}
	ss := []section{{name: v, date: "2026-12-12"}, {name: v + "-rc.1", entries: []entry{content}}}
	target := releaseBase + v
	index := "/blog/m7gtw-12-34-105/"
	body := func(link string) string { return `<a href="` + link + `">link</a>` }
	check := fmt.Sprintf("%x", sha256.Sum256([]byte("approved sums")))
	pages := map[string]string{index: body(target) + body(checksumURL(v)) + body("/blog/keys/"), "/blog/keys/": body(target), "/docs/security/keys/": `<h2 id="budget">Budget</h2>`, "/blog/releases/rss.xml": "<rss><channel><item><link>" + siteOrigin + index + "</link></item></channel></rss>"}
	for _, bad := range []string{"", "digest", "immutable", "feature", "feed", "anchor", "actual link", "empty HTML", "plain text", "nested template"} {
		t.Run(bad, func(t *testing.T) {
			r := liveResponses{checksumURL(v): "approved sums"}
			for path, b := range pages {
				if bad == "feature" && path == "/blog/keys/" {
					b = body(target + "0")
				}
				if bad == "feed" && strings.HasSuffix(path, ".xml") {
					b = "<rss><channel/></rss>"
				}
				if bad == "anchor" && strings.HasPrefix(path, "/docs/") {
					b = "<p>budget</p>"
				}
				if bad == "nested template" && path == index {
					b = "<template><script>x</script>" + b + "</template><p>Visible</p>"
				}
				if bad == "actual link" && path == index {
					b = strings.Replace(b, "href=", "data-href=", 1)
				}
				if !strings.HasSuffix(path, ".xml") {
					b = "<html><body>" + b + "</body></html>"
				}
				if strings.HasPrefix(path, "/docs/") {
					if bad == "empty HTML" {
						b = "<html><body><script>only script</script></body></html>"
					}
					if bad == "plain text" {
						b = "the service is unavailable"
					}
				}
				r[deployment+path], r[siteOrigin+path] = b, b
			}
			if bad == "immutable" {
				r[deployment+index] += "unrelated"
			}
			if bad == "digest" {
				r[checksumURL(v)] = "altered"
			}
			err := verifySite(context.Background(), r, v, deployment, check, ss)
			if (err != nil) != (bad != "") {
				t.Fatalf("case %q: %v", bad, err)
			}
		})
	}
}
