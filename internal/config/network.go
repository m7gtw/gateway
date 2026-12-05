package config

import (
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Network contains startup transport settings. Secrets remain references to
// mounted files/environment; neither URLs nor file names enter admin JSON.
type Network struct {
	boot                      networkBoot
	pool                      poolBoot
	StreamFirstByteTimeout    string `yaml:"stream_first_byte_timeout" json:"stream_first_byte_timeout"`
	StreamIdleTimeout         string `yaml:"stream_idle_timeout" json:"stream_idle_timeout"`
	StreamMaxDuration         string `yaml:"stream_max_duration" json:"stream_max_duration"`
	ClientWriteStallTimeout   string `yaml:"client_write_stall_timeout" json:"client_write_stall_timeout"`
	RequestTimeout            string `yaml:"request_timeout" json:"request_timeout"`
	ResponseHeaderTimeout     string `yaml:"response_header_timeout" json:"response_header_timeout"`
	ConnectTimeout            string `yaml:"connect_timeout" json:"connect_timeout"`
	TLSHandshakeTimeout       string `yaml:"tls_handshake_timeout" json:"tls_handshake_timeout"`
	IdleConnectionTimeout     string `yaml:"idle_connection_timeout" json:"idle_connection_timeout"`
	MaxIdleConnections        int    `yaml:"max_idle_connections" json:"max_idle_connections"`
	MaxIdleConnectionsPerHost int    `yaml:"max_idle_connections_per_host" json:"max_idle_connections_per_host"`
	MaxConnectionsPerHost     int    `yaml:"max_connections_per_host" json:"max_connections_per_host"`
	ForceIPv4                 bool   `yaml:"force_ipv4" json:"force_ipv4"`
	// Admission of inference requests: concurrent requests per
	// instance, memory for request bodies buffered at once, and how long a
	// request waits for room before 503 overloaded.
	MaxInflightRequests   int    `yaml:"max_inflight_requests" json:"max_inflight_requests"`
	MaxBufferedRequestMiB int    `yaml:"max_buffered_request_mib" json:"max_buffered_request_mib"`
	InflightWait          string `yaml:"inflight_wait" json:"inflight_wait"`
	// MaxRequestBodyMiB is the request body limit of every inference
	// route; zero keeps the route defaults (request_body.go).
	MaxRequestBodyMiB int `yaml:"max_request_body_mib" json:"max_request_body_mib"`
	// ClientKeepaliveInterval sends an SSE comment to a streaming
	// client after this much silence; empty or 0s is off (sse_keepalive.go).
	ClientKeepaliveInterval string `yaml:"client_keepalive_interval" json:"client_keepalive_interval"`
	// Separate relay room is enabled only by the boot stream_admission flag.
	// Zero keeps the documented automatic/default value for each setting.
	MaxRelayStreams        int    `yaml:"max_relay_streams" json:"max_relay_streams"`
	MaxRelayBufferMiB      int    `yaml:"max_relay_buffer_mib" json:"max_relay_buffer_mib"`
	AdmissionMemoryPercent int    `yaml:"admission_memory_percent" json:"admission_memory_percent"`
	StreamReservationKiB   int    `yaml:"stream_reservation_kib" json:"stream_reservation_kib"`
	ProxyURLEnv            string `yaml:"proxy_url_env" json:"-"`
	CAFileEnv              string `yaml:"ca_file_env" json:"-"`
	ClientCertFileEnv      string `yaml:"client_cert_file_env" json:"-"`
	ClientKeyFileEnv       string `yaml:"client_key_file_env" json:"-"`
}

type Logging struct {
	runtimeLevel string
	boot         loggingBoot
	Level        string `yaml:"level" json:"level"`
	// RequestEvents selects where the per-request audit event goes:
	// "off" (the default) or "stdout". It is read at startup only: the
	// writer and its queue are built once, and a pipeline that depends on
	// the stream must not lose it to a runtime edit.
	RequestEvents string `yaml:"request_events" json:"request_events"`
	// WriteMode selects how log records reach stdout: "async" (the
	// default) encodes and writes them on one worker behind a bounded queue
	// that makes callers wait when full, "sync" on the goroutine that logs,
	// as before. Read at startup only: the logger is built once.
	WriteMode string `yaml:"write_mode" json:"write_mode"`
}

// Log write modes (logging.write_mode).
const (
	LogWriteAsync = "async"
	LogWriteSync  = "sync"
)

// LogWriteMode is logging.write_mode with its default applied.
func (l Logging) LogWriteMode() string {
	if l.WriteMode == "" {
		return LogWriteAsync
	}
	return l.WriteMode
}

// LogWriteSource is "yaml" when logging.write_mode is declared and "default"
// otherwise.
func (l Logging) LogWriteSource() string {
	if l.WriteMode == "" {
		return "default"
	}
	return "yaml"
}

// Request event destinations (logging.request_events).
const (
	RequestEventsOff    = "off"
	RequestEventsStdout = "stdout"
)

// RequestEventsMode is logging.request_events with its default applied.
func (l Logging) RequestEventsMode() string {
	if l.RequestEvents == "" {
		return RequestEventsOff
	}
	return l.RequestEvents
}

// RequestEventsSource is "yaml" when logging.request_events is declared and
// "default" otherwise.
func (l Logging) RequestEventsSource() string {
	if l.RequestEvents == "" {
		return "default"
	}
	return "yaml"
}

func DurationOr(value string, fallback time.Duration) time.Duration {
	if value == "" {
		return fallback
	}
	d, _ := time.ParseDuration(value)
	return d
}

func (n Network) TotalTimeout() time.Duration {
	return DurationOr(n.RequestTimeout, durationParameters[networkRequestParameter].fallback)
}
func (n Network) HeaderTimeout() time.Duration {
	return DurationOr(n.ResponseHeaderTimeout, durationParameters[networkHeaderParameter].fallback)
}
func (n Network) DialTimeout() time.Duration {
	return DurationOr(n.ConnectTimeout, durationParameters[networkConnectParameter].fallback)
}
func (n Network) HandshakeTimeout() time.Duration {
	return DurationOr(n.TLSHandshakeTimeout, durationParameters[networkTLSParameter].fallback)
}
func (n Network) IdleTimeout() time.Duration {
	return DurationOr(n.IdleConnectionTimeout, durationParameters[networkIdleParameter].fallback)
}
func (n Network) IdleConnections() int {
	return normalizedInteger(networkIdleTotalParameter, n.MaxIdleConnections)
}
func (n Network) IdlePerHost() int {
	return normalizedInteger(networkIdleHostParameter, n.MaxIdleConnectionsPerHost)
}
func (n Network) InflightLimit() int {
	return admissionFallback(admissionInflightParameter, n.MaxInflightRequests)
}
func (n Network) BufferedRequestBytes() int64 {
	return int64(admissionFallback(admissionBodyParameter, n.MaxBufferedRequestMiB)) << 20
}
func (n Network) AdmissionWait() time.Duration {
	return DurationOr(n.InflightWait, durationParameters[networkWaitParameter].fallback)
}

func (c *Config) RequestTimeout(m *Model) time.Duration {
	if m != nil && m.RequestTimeout != "" {
		return DurationOr(m.RequestTimeout, c.Network.TotalTimeout())
	}
	return c.Network.TotalTimeout()
}

// Bounds of models[].attempt_timeout.
const (
	minAttemptTimeout = 100 * time.Millisecond
	maxAttemptTimeout = 30 * time.Minute
)

// ParameterDefinitionsV27 appends only models[].attempt_timeout.
// Released V1-V26 projections are unchanged. The field is optional: empty
// means no per-attempt bound, so it has no default and inherits nothing.
func ParameterDefinitionsV27() ParameterCatalogV2 {
	out := ParameterDefinitionsV26()
	out.Version = 27
	out.Parameters = append(out.Parameters, ManagedDurationParameterDefinition{Key: "models[].attempt_timeout", Group: "routing", Kind: "managed_duration", Minimum: minAttemptTimeout.String(), Maximum: "30m", Presence: "optional", Sources: []string{"yaml", "console"}, YAMLRequiresRestart: true})
	return out
}

// AttemptTimeout is how long each provider attempt of the alias may take
// to start answering; zero means no per-attempt bound. It is read only
// while the attempt_timeouts flag is on.
func (c *Config) AttemptTimeout(m *Model) time.Duration {
	if c == nil || m == nil || m.AttemptTimeout == "" || !c.Features["attempt_timeouts"] {
		return 0
	}
	return DurationOr(m.AttemptTimeout, 0)
}

// validateAttemptTimeout checks models[].attempt_timeout whatever the flag
// says, so turning the flag on never activates a value that was never
// valid. A value at or above the alias's request timeout could never fire
// before it on a buffered call, so it is refused instead of being silently
// useless. Stream clocks are not compared: they are runtime-editable, and
// the operation's own clock simply ends the stream first.
func validateAttemptTimeout(c *Config, m Model) error {
	if m.AttemptTimeout == "" {
		return nil
	}
	d, err := time.ParseDuration(m.AttemptTimeout)
	if err != nil || d < minAttemptTimeout || d > maxAttemptTimeout {
		return fmt.Errorf("model %q: attempt_timeout must be a duration between 100ms and 30m", m.ID)
	}
	if m.IsAlias() || m.AutoRoute != nil {
		return fmt.Errorf("model %q: attempt_timeout belongs to a model with its own targets", m.ID)
	}
	if total := c.RequestTimeout(&m); d >= total {
		return fmt.Errorf("model %q: attempt_timeout %s must be below the request timeout %s", m.ID, d, total)
	}
	return nil
}

var networkEnvName = lazyregexp.New(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

func (c *Config) ValidateNetwork() error {
	for _, limit := range []struct {
		id  durationParameterID
		raw string
	}{
		{networkRequestParameter, c.Network.RequestTimeout}, {networkHeaderParameter, c.Network.ResponseHeaderTimeout}, {networkConnectParameter, c.Network.ConnectTimeout}, {networkTLSParameter, c.Network.TLSHandshakeTimeout}, {networkIdleParameter, c.Network.IdleConnectionTimeout}, {networkWaitParameter, c.Network.InflightWait},
	} {
		s := durationParameters[limit.id]
		d := DurationOr(limit.raw, s.fallback)
		if !validDurationApplied(limit.id, d) {
			return errors.New("network durations are invalid or outside the documented bounds")
		}
	}
	if c.Network.MaxIdleConnections < 0 || !validIntegerApplied(networkIdleTotalParameter, c.Network.IdleConnections()) || !validIntegerApplied(networkIdleHostParameter, c.Network.IdlePerHost()) || c.Network.IdlePerHost() > c.Network.IdleConnections() || !validIntegerApplied(networkMaxConnectionsParameter, c.Network.MaxConnectionsPerHost) {
		return errors.New("network connection pool limits are invalid")
	}
	// Zero is a valid wait (fail fast), so a typo must not parse as zero.
	if _, err := time.ParseDuration(c.Network.InflightWait); c.Network.InflightWait != "" && err != nil {
		return errors.New("network.inflight_wait must be a duration between 0s and 30s")
	}
	// The buffer must hold at least one request of the largest size the
	// gateway accepts (8 MiB), or such a request could never be admitted.
	if !validAdmissionPolicy(admissionInflightParameter, c.Network.MaxInflightRequests) || !validAdmissionPolicy(admissionBodyParameter, c.Network.MaxBufferedRequestMiB) {
		return errors.New("network.max_inflight_requests must be 1-100000 and network.max_buffered_request_mib 8-65536")
	}
	if err := c.validateRequestBodyLimits(); err != nil {
		return err
	}
	if err := c.Network.validateClientKeepalive(); err != nil {
		return err
	}
	if err := c.Network.validateRelaySettings(); err != nil {
		return err
	}
	for _, ref := range []string{c.Network.ProxyURLEnv, c.Network.CAFileEnv, c.Network.ClientCertFileEnv, c.Network.ClientKeyFileEnv} {
		if ref != "" && (!networkEnvName.MatchString(ref) || Secret(ref) == "") {
			return errors.New("network secret/file reference requires a valid nonempty environment variable")
		}
	}
	if (c.Network.ClientCertFileEnv == "") != (c.Network.ClientKeyFileEnv == "") {
		return errors.New("network client certificate and key must be configured together")
	}
	if c.Network.ProxyURLEnv != "" {
		u, err := url.Parse(Secret(c.Network.ProxyURLEnv))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("network proxy requires an HTTP(S) URL without query, fragment or path")
		}
	}
	for _, m := range c.Models {
		if m.RequestTimeout != "" {
			d := DurationOr(m.RequestTimeout, 0)
			if !validManagedDuration(modelRequestPolicy, d) {
				return errors.New("model request_timeout must be a duration between 100ms and 30m")
			}
		}
		if err := validateAttemptTimeout(c, m); err != nil {
			return err
		}
	}
	if !validLoggingLevel(c.Logging.EffectiveLevel()) {
		return errors.New("logging.level must be info, warn or error")
	}
	if m := c.Logging.RequestEventsMode(); m != RequestEventsOff && m != RequestEventsStdout {
		return errors.New("logging.request_events must be off or stdout")
	}
	if m := c.Logging.LogWriteMode(); m != LogWriteAsync && m != LogWriteSync {
		return errors.New("logging.write_mode must be async or sync")
	}
	_, err := c.Network.TLSConfig()
	return err
}

func (n Network) validateRelaySettings() error {
	if !validAdmissionPolicy(admissionRelayCountParameter, n.MaxRelayStreams) || !validAdmissionPolicy(admissionRelayBufferParameter, n.MaxRelayBufferMiB) {
		return errors.New("network.max_relay_streams must be 1-100000 and network.max_relay_buffer_mib 16-65536, or 0 for automatic sizing")
	}
	if !validAdmissionPolicy(admissionPercentParameter, n.AdmissionMemoryPercent) || !validAdmissionPolicy(admissionReserveParameter, n.StreamReservationKiB) {
		return errors.New("network.admission_memory_percent must be 1-100 and network.stream_reservation_kib 80-65536, or 0 for their defaults")
	}
	return nil
}
