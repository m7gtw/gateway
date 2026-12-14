package config

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// ServerConfig is boot-only inbound HTTP configuration. Applied values are
// captured before constructing the listener and never reconstructed from ENV.
type ServerConfig struct {
	TrustedProxies       []string `yaml:"trusted_proxies,omitempty"`
	ForwardedForMaxHops  int      `yaml:"forwarded_for_max_hops,omitempty"`
	ForwardedForMaxBytes int      `yaml:"forwarded_for_max_bytes,omitempty"`
	ReadTimeout          string   `yaml:"read_timeout"`
	ReadHeaderTimeout    string   `yaml:"read_header_timeout"`
	IdleTimeout          string   `yaml:"idle_timeout"`
	// ListenBacklog is the accept-queue length requested from the
	// operating system. Only Windows honors it (SOMAXCONN_HINT); Linux and
	// macOS keep their kernel limit, so elsewhere it is reported, not used.
	ListenBacklog  int    `yaml:"listen_backlog"`
	HealthcheckURL string `yaml:"healthcheck_url"`
	// ResponseHeaders is what inference responses may carry.
	ResponseHeaders ResponseHeaders `yaml:"response_headers"`
	// CORS opens the inference API to listed browser origins.
	CORS  CORS `yaml:"cors"`
	boot  httpBoot
	probe healthcheckBoot
	// listen is the address in effect after the platform's PORT (CaptureListen).
	listen listenBoot
	// backlogExplicit keeps a raw YAML zero as a YAML-owned default, the
	// same provenance the network integers report.
	backlogExplicit bool
}

// sources follows the HTTP duration order, then the listen backlog.
type httpBoot struct {
	captured bool
	limits   HTTPServerLimits
	sources  [4]string
}

type HTTPServerLimits struct {
	ReadTimeout, ReadHeaderTimeout, IdleTimeout time.Duration
	ListenBacklog                               int
}

type BootSetting struct {
	Key             string  `json:"key"`
	Group           string  `json:"group"`
	Value           *string `json:"value"`
	Default         string  `json:"default"`
	Source          *string `json:"source"`
	RestartRequired bool    `json:"restart_required"`
}

// DefaultHTTPServerLimits returns the built-in inbound budgets without claiming boot capture.
func DefaultHTTPServerLimits() HTTPServerLimits {
	return HTTPServerLimits{durationParameters[serverReadParameter].fallback, durationParameters[serverHeaderParameter].fallback, durationParameters[serverIdleParameter].fallback, integerParameters[serverListenBacklogParameter].fallback}
}

func parseHTTPDuration(i int, raw string) (time.Duration, error) {
	return parseParameterDuration(httpParameterIDs[i], raw)
}

// listenBacklog normalizes the raw zero sentinel. Negative and out-of-range
// values are refused rather than clamped, so the reported value is the one
// requested from the operating system.
func listenBacklog(raw int) (int, error) {
	value := normalizedInteger(serverListenBacklogParameter, raw)
	if !validIntegerApplied(serverListenBacklogParameter, value) {
		s := integerParameters[serverListenBacklogParameter]
		return 0, errors.New(s.key + " must be 0 (default) or an integer between " + strconv.Itoa(s.minimum) + " and " + strconv.Itoa(s.maximum))
	}
	return value, nil
}

// markServerOrigins records listen_backlog presence after the strict decode,
// including an explicit zero, through merges and aliases.
func markServerOrigins(doc *yaml.Node, c *Config) error {
	var fields struct {
		Server struct {
			ListenBacklog *int `yaml:"listen_backlog"`
		} `yaml:"server"`
	}
	if err := doc.Decode(&fields); err != nil {
		return errors.New("server configuration provenance is unavailable")
	}
	c.Server.backlogExplicit = fields.Server.ListenBacklog != nil
	return nil
}

func (s ServerConfig) Validate() error {
	for i, raw := range []string{s.ReadTimeout, s.ReadHeaderTimeout, s.IdleTimeout} {
		if _, err := parseHTTPDuration(i, raw); err != nil {
			return err
		}
	}
	if _, err := listenBacklog(s.ListenBacklog); err != nil {
		return err
	}
	if err := s.CORS.Validate(); err != nil {
		return err
	}
	if s.HealthcheckURL != "" {
		return ValidHealthcheckURL(s.HealthcheckURL)
	}
	return nil
}

// IdleTimeoutEnvironment overrides server.idle_timeout for one process. An
// image started with its built-in configuration behind a load balancer (the
// AWS template) has no other way to keep idle connections open longer than
// the balancer does, which it must: otherwise the gateway closes a pooled
// connection the balancer then reuses, and the client gets a 502. The
// released parameter catalogs are frozen, so the definition's sources stay
// default and yaml; the settings row reports "environment" when this
// variable set the value, as GATEWAY_DATABASE_MIGRATION_TIMEOUT's does.
const IdleTimeoutEnvironment = "GATEWAY_HTTP_IDLE_TIMEOUT"

// Capture validates raw YAML even when ENV overrides it, then selects the
// nonempty ENV overrides (read and idle timeouts). Errors contain no input
// values or ENV names.
func (s ServerConfig) Capture(getenv func(string) string) (ServerConfig, error) {
	if err := s.Validate(); err != nil {
		return ServerConfig{}, err
	}
	raw := [3]string{s.ReadTimeout, s.ReadHeaderTimeout, s.IdleTimeout}
	var values [3]time.Duration
	var sources [4]string
	for i, value := range raw {
		values[i], _ = parseHTTPDuration(i, value)
		sources[i] = "default"
		if value != "" {
			sources[i] = "yaml"
		}
	}
	backlog, _ := listenBacklog(s.ListenBacklog)
	sources[3] = s.backlogSource()
	if getenv != nil {
		if value := getenv(durationParameters[serverReadParameter].environment); value != "" {
			d, err := parseHTTPDuration(0, value)
			if err != nil {
				return ServerConfig{}, err
			}
			values[0], sources[0] = d, "environment"
		}
		if value := getenv(IdleTimeoutEnvironment); value != "" {
			d, err := parseHTTPDuration(2, value)
			if err != nil {
				return ServerConfig{}, err
			}
			values[2], sources[2] = d, "environment"
		}
	}
	s.boot = httpBoot{captured: true, limits: HTTPServerLimits{values[0], values[1], values[2], backlog}, sources: sources}
	return s, nil
}
func (s ServerConfig) backlogSource() string {
	if s.ListenBacklog != 0 || s.backlogExplicit {
		return "yaml"
	}
	return "default"
}
func (s ServerConfig) AppliedHTTP() (HTTPServerLimits, bool) { return s.boot.limits, s.boot.captured }
func httpDurationString(d time.Duration) string {
	value := d.String()
	if strings.HasSuffix(value, "m0s") {
		value = strings.TrimSuffix(value, "0s")
	}
	return value
}

// Settings is an explicit four-row safe projection. An uncaptured factory has
// no applied listener; null is deliberate, not a guessed default or ENV read.
// Console sources are also paired null for legacy catalog compatibility; the
// dedicated boot-settings contract exposes their truthful applied values.
func (s ServerConfig) Settings() []BootSetting {
	values := [3]time.Duration{s.boot.limits.ReadTimeout, s.boot.limits.ReadHeaderTimeout, s.boot.limits.IdleTimeout}
	out := make([]BootSetting, 4)
	for i, id := range httpParameterIDs {
		bound := durationParameters[id]
		out[i] = BootSetting{Key: bound.key, Group: bound.group, Default: httpDurationString(bound.fallback), RestartRequired: true}
		if s.boot.captured && s.boot.sources[i] != "console" {
			value, source := httpDurationString(values[i]), s.boot.sources[i]
			out[i].Value, out[i].Source = &value, &source
		}
	}
	backlog := integerParameters[serverListenBacklogParameter]
	out[3] = BootSetting{Key: backlog.key, Group: backlog.group, Default: strconv.Itoa(backlog.fallback), RestartRequired: true}
	if s.boot.captured && s.boot.sources[3] != "console" {
		value, source := strconv.Itoa(s.boot.limits.ListenBacklog), s.boot.sources[3]
		out[3].Value, out[3].Source = &value, &source
	}
	return out
}

// ListenBacklogCatalogVersion is the first metadata version that knows the
// listen backlog. Responses negotiated below it keep their earlier shapes, so
// a console or client built for them keeps reading them.
const ListenBacklogCatalogVersion = 25

// SettingsForCatalog is Settings for a negotiated metadata version: before
// V25 the HTTP view had exactly the three duration rows.
func (s ServerConfig) SettingsForCatalog(version int) []BootSetting {
	rows := s.Settings()
	if version < ListenBacklogCatalogVersion {
		return rows[:3:3]
	}
	return rows
}

// ParameterDefinitionsV25 appends only the consumed listen backlog.
// Released V1-V24 projections are unchanged.
func ParameterDefinitionsV25() ParameterCatalogV2 {
	out := ParameterDefinitionsV24()
	out.Version = 25
	out.Parameters = append(out.Parameters, integerDefinition(serverListenBacklogParameter))
	return out
}
