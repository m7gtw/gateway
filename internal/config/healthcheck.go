package config

import (
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

type healthcheckBoot struct {
	captured       bool
	target, source string
}

// HealthcheckTargetSummary reports selection, never probe health or destination.
type HealthcheckTargetSummary struct {
	Selection       *string `json:"selection"`
	Source          *string `json:"source"`
	RestartRequired bool    `json:"restart_required"`
}

func invalidHealthcheckURL() error {
	return errors.New("server.healthcheck_url must be an absolute HTTP(S) URL with valid authority and no credentials, query or fragment")
}

// ValidHealthcheckURL is syntax-only. Operator-selected internal hosts are
// permitted; validation never resolves DNS or infers destination health.
func ValidHealthcheckURL(raw string) error {
	if len(raw) > 2048 || (!strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://")) || strings.ContainsAny(raw, "?# \t\r\n") {
		return invalidHealthcheckURL()
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.HasSuffix(u.Host, ":") {
		return invalidHealthcheckURL()
	}
	host := u.Hostname()
	if strings.ContainsAny(u.Host, "[]") || strings.Contains(host, ":") {
		if !strings.HasPrefix(u.Host, "[") || strings.Count(u.Host, "[") != 1 || strings.Count(u.Host, "]") != 1 {
			return invalidHealthcheckURL()
		}
		if ip, err := netip.ParseAddr(host); err != nil || !ip.Is6() {
			return invalidHealthcheckURL()
		}
	} else {
		// Match transport-compatible local DNS/service names, including '_'.
		if len(host) > 253 {
			return invalidHealthcheckURL()
		}
		for _, label := range strings.Split(strings.TrimSuffix(host, "."), ".") {
			if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
				return invalidHealthcheckURL()
			}
		}
		for _, c := range host {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == '_') {
				return invalidHealthcheckURL()
			}
		}
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return invalidHealthcheckURL()
		}
	}
	return nil
}

// SelectHealthcheckURL does not open configuration files. The caller owns the
// distinction between a standalone ENV selection and validated startup YAML.
func (s ServerConfig) SelectHealthcheckURL(listen, override string) (string, string, error) {
	if override != "" {
		if err := ValidHealthcheckURL(override); err != nil {
			return "", "", err
		}
		return override, "environment", nil
	}
	if s.HealthcheckURL != "" {
		if err := ValidHealthcheckURL(s.HealthcheckURL); err != nil {
			return "", "", err
		}
		return s.HealthcheckURL, "yaml", nil
	}
	target, err := derivedHealthcheckURL(listen)
	return target, "derived", err
}

func derivedHealthcheckURL(listen string) (string, error) {
	if listen == "" {
		listen = ":8080"
	}
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", errors.New("probe target cannot be derived from listen")
	}
	// Like net.Listen, named TCP services use the local services database.
	// This does not resolve the destination host or infer TLS from the name.
	n, err := net.LookupPort("tcp", port)
	if err != nil || n < 1 || n > 65535 {
		return "", errors.New("probe target cannot be derived from listen")
	}
	if host == "" {
		host = "127.0.0.1"
	} else if ip, err := netip.ParseAddr(host); err == nil && ip.IsUnspecified() {
		if ip.Is6() {
			host = "::1"
		} else {
			host = "127.0.0.1"
		}
	}
	u := url.URL{Scheme: "http", Host: net.JoinHostPort(host, strconv.Itoa(n)), Path: "/health/ready"}
	target := u.String()
	if err := ValidHealthcheckURL(target); err != nil {
		return "", errors.New("probe target cannot be derived from listen")
	}
	return target, nil
}

// CaptureHealthcheck validates latent YAML, then captures the selected target
// once. An automatic ephemeral port is deliberately unavailable, not guessed.
func (s ServerConfig) CaptureHealthcheck(listen string, getenv func(string) string) (ServerConfig, error) {
	if s.HealthcheckURL != "" {
		if err := ValidHealthcheckURL(s.HealthcheckURL); err != nil {
			return ServerConfig{}, err
		}
	}
	override := ""
	if getenv != nil {
		override = getenv("GATEWAY_HEALTHCHECK_URL")
	}
	target, source, err := s.SelectHealthcheckURL(listen, override)
	if err != nil {
		if s.HealthcheckURL == "" && override == "" {
			// Listener acceptance remains net/http's responsibility. A CLI
			// target cannot always be inferred (for example an ephemeral port).
			s.probe = healthcheckBoot{captured: true}
			return s, nil
		}
		return ServerConfig{}, err
	}
	s.probe = healthcheckBoot{captured: true, target: target, source: source}
	return s, nil
}

func (s ServerConfig) HealthcheckSummary() HealthcheckTargetSummary {
	out := HealthcheckTargetSummary{RestartRequired: true}
	if s.probe.captured && s.probe.target != "" {
		selection, source := "configured", s.probe.source
		if source == "derived" {
			selection = "derived"
		}
		out.Selection, out.Source = &selection, &source
	}
	return out
}
