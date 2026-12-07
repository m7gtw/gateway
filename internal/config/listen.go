package config

import (
	"fmt"
	"net"
	"os"
	"strconv"
)

// ListenPortEnvironment is the port a hosting platform assigns to the
// process (Heroku, Cloud Run, Render and others set it). It replaces only the
// port of the configured listen address; the host part stays.
const ListenPortEnvironment = "PORT"

// InsecureHTTPEnvironment overrides admin.allow_insecure_http for one
// process, so a deployment that starts the image with its built-in
// configuration behind an HTTPS edge can require Secure cookies.
const InsecureHTTPEnvironment = "GATEWAY_ADMIN_ALLOW_INSECURE_HTTP"

type listenBoot struct {
	captured        bool
	address, source string
}

// ListenSummary is the listen address in effect and where it came from.
type ListenSummary struct {
	Address         *string `json:"address"`
	Source          *string `json:"source"`
	Default         string  `json:"default"`
	RestartRequired bool    `json:"restart_required"`
}

// ListenAddress applies the platform's port to a configured listen address.
// The source is "environment" when PORT set the port, "yaml" otherwise. A
// PORT that is not a port number is refused: listening somewhere else than
// the platform routes to would only look like a start.
func ListenAddress(listen string, getenv func(string) string) (address, source string, err error) {
	if listen == "" {
		listen = ":8080"
	}
	raw := ""
	if getenv != nil {
		raw = getenv(ListenPortEnvironment)
	}
	if raw == "" {
		return listen, "yaml", nil
	}
	port, convErr := strconv.Atoi(raw)
	if convErr != nil || port < 1 || port > 65535 || strconv.Itoa(port) != raw {
		return "", "", fmt.Errorf("%s must be a port number between 1 and 65535", ListenPortEnvironment)
	}
	host, _, splitErr := net.SplitHostPort(listen)
	if splitErr != nil {
		return "", "", fmt.Errorf("listen must be host:port to take its port from %s", ListenPortEnvironment)
	}
	return net.JoinHostPort(host, raw), "environment", nil
}

// CaptureListen resolves the listen address once at boot and records its
// provenance for the infrastructure view.
func (s ServerConfig) CaptureListen(listen string, getenv func(string) string) (ServerConfig, string, error) {
	address, source, err := ListenAddress(listen, getenv)
	if err != nil {
		return ServerConfig{}, "", err
	}
	s.listen = listenBoot{captured: true, address: address, source: source}
	return s, address, nil
}

// ListenSummary reports the captured address; null before a boot capture.
func (s ServerConfig) ListenSummary() ListenSummary {
	out := ListenSummary{Default: ":8080", RestartRequired: true}
	if s.listen.captured {
		address, source := s.listen.address, s.listen.source
		out.Address, out.Source = &address, &source
	}
	return out
}

// applyInsecureHTTPEnvironment lets the environment override
// admin.allow_insecure_http. Only the exact words true and false are
// accepted: a typo must not leave plain HTTP allowed unnoticed.
func (c *Config) applyInsecureHTTPEnvironment() error {
	c.Admin.allowInsecureHTTPSource = "yaml"
	// A setting, not a credential: read from the process environment only,
	// never through a secret manager.
	raw := os.Getenv(InsecureHTTPEnvironment)
	if raw == "" {
		return nil
	}
	if raw != "true" && raw != "false" {
		return fmt.Errorf("%s must be true or false", InsecureHTTPEnvironment)
	}
	c.Admin.AllowInsecureHTTP = raw == "true"
	c.Admin.allowInsecureHTTPSource = "environment"
	return nil
}

// AllowInsecureHTTPSource is "environment" when the variable set
// admin.allow_insecure_http, "yaml" otherwise.
func (a Admin) AllowInsecureHTTPSource() string {
	if a.allowInsecureHTTPSource == "" {
		return "yaml"
	}
	return a.allowInsecureHTTPSource
}

// KeysMissingCredential lists the declared keys whose sha256_env names a
// variable that is empty. They are accepted at start and authenticate
// nothing: an operator who creates client keys in the console needs none
// in the configuration.
func (c *Config) KeysMissingCredential() []string {
	var out []string
	for i := range c.Keys {
		if k := &c.Keys[i]; k.SHA256Env != "" && Secret(k.SHA256Env) == "" {
			out = append(out, k.ID)
		}
	}
	return out
}

// ProvidersMissingCredential lists the declared providers whose api_key_env
// names a variable that is empty. They are accepted at start, so a gateway
// can boot and receive its providers in the console; requests routed to one
// are refused until the variable is set.
func (c *Config) ProvidersMissingCredential() []string {
	var out []string
	for i := range c.Providers {
		p := &c.Providers[i]
		if !p.HasCredentialPool() && p.UsesStaticSecret() && p.APIKey == "" && p.APIKeyEnv != "" && Secret(p.APIKeyEnv) == "" {
			out = append(out, p.ID)
		}
	}
	return out
}
