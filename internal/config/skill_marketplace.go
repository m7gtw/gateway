package config

import (
	"errors"
	"net"
	"net/url"
	"strings"
)

// SkillMarketplaceConfig names the gateway's own public origin, which
// the coding-agent client needs as an absolute HTTPS archive URL. The feed
// never derives it from the request Host header.
type SkillMarketplaceConfig struct {
	PublicBaseURL string `yaml:"public_base_url" json:"public_base_url"`
}

// Base returns the validated base URL without a trailing slash.
func (c SkillMarketplaceConfig) Base() string { return strings.TrimRight(c.PublicBaseURL, "/") }

func (c SkillMarketplaceConfig) Validate() error {
	if c.PublicBaseURL == "" {
		return nil
	}
	u, err := url.Parse(c.PublicBaseURL)
	if err != nil || len(c.PublicBaseURL) > 512 || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(c.PublicBaseURL, "#") || !skillText(c.PublicBaseURL, false) {
		return errors.New("skill_marketplace.public_base_url must be an absolute URL without credentials, query or fragment")
	}
	host := u.Hostname()
	loopback := host == "localhost"
	if ip := net.ParseIP(host); ip != nil {
		loopback = ip.IsLoopback()
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback) {
		return errors.New("skill_marketplace.public_base_url must use https (http only for a loopback host)")
	}
	return nil
}
