package config

import (
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// DocsSite says where the documentation site lives. The site is
// built and published apart from the gateway, which no longer embeds it:
//   - url is the public address of the published site (for example
//     https://docs.example.com/); the console and the public registry link there.
//   - dir is an optional operator-provided build the gateway serves at /docs/,
//     for installations that keep the documentation next to the gateway
//     (offline, air-gapped). A missing build answers 503, never a fallback.
//
// With neither, the gateway serves no /docs/ pages and the console hides the
// documentation links; Swagger at /docs/swagger/ stays, it ships with the console.
type DocsSite struct {
	URL string `yaml:"url"`
	Dir string `yaml:"dir"`
}

func (d DocsSite) Validate() error {
	if len(d.Dir) > 4096 || strings.ContainsAny(d.Dir, "\x00\r\n") {
		return errors.New("docs_site.dir must be a directory path")
	}
	if d.URL == "" {
		return nil
	}
	// The raw text is checked too: "https://h/?" parses with an empty query,
	// and the console, which takes the address as is, would reject it.
	u, err := url.Parse(d.URL)
	if err != nil || len(d.URL) > 2048 || strings.ContainsAny(d.URL, "?#\\ \t") || !strings.HasSuffix(d.URL, "/") || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || !strings.HasSuffix(u.Path, "/") {
		return errors.New("docs_site.url must be an absolute http(s) URL ending in /, without credentials, query or fragment")
	}
	// url.Parse is more lenient than browsers about hosts and ports; accept
	// only what the console will take, so no address breaks its pages.
	if host := u.Hostname(); strings.HasPrefix(u.Host, "[") {
		if ip := net.ParseIP(host); ip == nil || ip.To4() != nil {
			return errors.New("docs_site.url has an invalid IPv6 host")
		}
	} else if host == "" || len(host) > 253 || strings.Trim(host, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789.-") != "" {
		return errors.New("docs_site.url host must use letters, digits, dots and hyphens")
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return errors.New("docs_site.url port must be 1-65535")
		}
	}
	return nil
}

// Base is the root the console and the public registry link documentation
// pages under: the published site, else the operator build at /docs/, else
// none ("").
func (d DocsSite) Base() string {
	switch {
	case d.URL != "":
		return d.URL
	case d.Dir != "":
		return "/docs/"
	}
	return ""
}
