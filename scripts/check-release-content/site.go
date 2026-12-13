package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"golang.org/x/net/html"
)

const siteOrigin = "https://m7gtw.com"

type pageChecks struct {
	links []string
	ids   []string
	feed  bool
}

func releasePages(version string, sections []section) (map[string]pageChecks, error) {
	if !finalRE.MatchString(version) {
		return nil, errors.New("expected a final release version")
	}
	if s, ok := findSection(sections, version); !ok || s.date == "" {
		return nil, errors.New("missing dated release section")
	}
	index := "/blog/m7gtw-" + strings.ReplaceAll(version, ".", "-") + "/"
	pages := map[string]pageChecks{"/blog/releases/rss.xml": {feed: true, links: []string{siteOrigin + index}}}
	root := pageChecks{links: []string{releaseBase + version, checksumURL(version)}}
	for _, slug := range shipped(sections, version) {
		name := "/blog/" + slug + "/"
		pages[name] = pageChecks{links: []string{releaseBase + version}}
		root.links = append(root.links, siteOrigin+name)
	}
	pages[index] = root
	for _, sec := range sections {
		if sec.name != version && !strings.HasPrefix(sec.name, version+"-rc.") {
			continue
		}
		for _, entry := range sec.entries {
			for _, href := range groups(docsRE, entry.text, true) {
				u, err := url.Parse("/docs/" + href)
				if err != nil || !strings.HasPrefix(path.Clean(u.Path), "/docs/") || strings.ContainsAny(u.Path, "\\\x00") {
					return nil, errors.New("invalid release documentation route")
				}
				name := strings.TrimRight(u.EscapedPath(), "/") + "/"
				checks := pages[name]
				if u.Fragment != "" {
					checks.ids = append(checks.ids, u.Fragment)
				}
				pages[name] = checks
			}
		}
	}
	return pages, nil
}

func pageBody(ctx context.Context, c *http.Client, address string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s returned %d", address, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(b)) > limit {
		return nil, fmt.Errorf("invalid response at %s", address)
	}
	return b, nil
}

func checkPage(body []byte, checks pageChecks) error {
	if checks.feed {
		var rss struct {
			Items []struct {
				Link string `xml:"link"`
			} `xml:"channel>item"`
		}
		if err := xml.Unmarshal(body, &rss); err != nil {
			return err
		}
		n := 0
		for _, item := range rss.Items {
			if item.Link == checks.links[0] {
				n++
			}
		}
		if n != 1 {
			return errors.New("expected one release item in RSS")
		}
		return nil
	}
	links, ids := map[string]bool{}, map[string]bool{}
	htmlTag, bodyTag, content := false, false, false
	inBody := false
	var hidden []string
	doc := html.NewTokenizer(bytes.NewReader(body))
	for {
		tok := doc.Next()
		if tok == html.ErrorToken {
			if !errors.Is(doc.Err(), io.EOF) {
				return doc.Err()
			}
			break
		}
		if tok == html.TextToken && inBody && len(hidden) == 0 && len(bytes.TrimSpace(doc.Text())) > 0 {
			content = true
		}
		if tok == html.EndTagToken {
			tag := doc.Token()
			if len(hidden) == 0 && tag.Data == "body" {
				inBody = false
			}
			if n := len(hidden); n > 0 && tag.Data == hidden[n-1] {
				hidden = hidden[:n-1]
			}
		}
		if tok != html.StartTagToken && tok != html.SelfClosingTagToken {
			continue
		}
		tag := doc.Token()
		if tag.Data == "script" || tag.Data == "style" || tag.Data == "template" {
			hidden = append(hidden, tag.Data)
		}
		if len(hidden) > 0 {
			continue
		}
		switch tag.Data {
		case "html":
			htmlTag = true
		case "body":
			bodyTag, inBody = true, true
		}
		if !inBody {
			continue
		}
		for _, attr := range tag.Attr {
			if tag.Data == "a" && attr.Key == "href" {
				links[attr.Val] = true
			}
			if attr.Key == "id" {
				ids[attr.Val] = true
			}
		}
	}
	if !htmlTag || !bodyTag || !content {
		return errors.New("expected an HTML document with visible body text")
	}
	for _, l := range checks.links {
		if !links[l] && !(strings.HasPrefix(l, siteOrigin+"/") && links[strings.TrimPrefix(l, siteOrigin)]) {
			return fmt.Errorf("missing link %s", l)
		}
	}
	for _, id := range checks.ids {
		if !ids[id] {
			return fmt.Errorf("missing anchor %s", id)
		}
	}
	return nil
}

func verifySite(ctx context.Context, transport http.RoundTripper, version, deployment, want string, sections []section) error {
	if !regexp.MustCompile(`^https://[a-f0-9]+[.]m7gtw[.]pages[.]dev$`).MatchString(deployment) || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(want) {
		return errors.New("invalid deployment URL or release checksum")
	}
	pages, err := releasePages(version, sections)
	if err != nil {
		return err
	}
	if transport == nil {
		direct := http.DefaultTransport.(*http.Transport).Clone()
		direct.Proxy = nil
		transport = direct
	}
	client := &http.Client{Transport: transport, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for name, checks := range pages {
		live, err := pageBody(ctx, client, siteOrigin+name, 16<<20)
		if err != nil {
			return err
		}
		original, err := pageBody(ctx, client, deployment+name, 16<<20)
		if err != nil {
			return err
		}
		if !bytes.Equal(live, original) {
			return fmt.Errorf("%s differs from the qualified deployment", name)
		}
		if err := checkPage(live, checks); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > 2 || req.URL.Scheme != "https" || req.URL.User != nil || req.URL.Host != "release-assets.githubusercontent.com" {
			return http.ErrUseLastResponse
		}
		return nil
	}
	sums, err := pageBody(ctx, client, checksumURL(version), 1<<20)
	if err != nil {
		return err
	}
	hash := sha256.Sum256(sums)
	if hex.EncodeToString(hash[:]) != want {
		return errors.New("published SHA256SUMS differs from the promotion")
	}
	return nil
}
