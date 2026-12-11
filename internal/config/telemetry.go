package config

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Telemetry keeps declarative destinations separate from the immutable boot
// selection. Endpoints and environment names never enter the administrative DTO.
type Telemetry struct {
	OTLP OTLPEndpoints `yaml:"otlp"`
	boot telemetryBoot
}
type OTLPEndpoints struct {
	LogsEndpoint   string `yaml:"logs_endpoint"`
	TracesEndpoint string `yaml:"traces_endpoint"`
	// Protocol is the OTLP/HTTP encoding: "http/protobuf" (default, the one
	// every OTLP receiver must accept) or "http/json".
	Protocol string `yaml:"protocol"`
	// MetricsEndpoint, MetricsInterval and MetricsTimeout drive the OTLP
	// metrics exporter (feature otlp_metrics): where the series go,
	// how often a snapshot is sent and how long one send may take.
	MetricsEndpoint string `yaml:"metrics_endpoint"`
	MetricsInterval string `yaml:"metrics_interval"`
	MetricsTimeout  string `yaml:"metrics_timeout"`
	// ServiceVersion and DeploymentEnvironment are resource attributes of
	// every exported log, span and metric:
	// service.version (default: the binary's version) and
	// deployment.environment.name (omitted when empty). The standard
	// OTEL_RESOURCE_ATTRIBUTES overrides either key at startup.
	ServiceVersion        string `yaml:"service_version"`
	DeploymentEnvironment string `yaml:"deployment_environment"`
	// ConsoleURL is the console's address: each
	// exported span then carries gateway.console.url, a link to it in the
	// trace view. Empty (the default) exports no link.
	ConsoleURL string `yaml:"console_url"`
}

const (
	otlpEndpointMaximumBytes   = 2048
	DefaultOTLPLogsEndpoint    = "http://127.0.0.1:4318/v1/logs"
	DefaultOTLPTracesEndpoint  = "http://127.0.0.1:4318/v1/traces"
	OTLPProtocolProtobuf       = "http/protobuf"
	OTLPProtocolJSON           = "http/json"
	DefaultOTLPProtocol        = OTLPProtocolProtobuf
	DefaultOTLPMetricsEndpoint = "http://127.0.0.1:4318/v1/metrics"
	// The OpenTelemetry SDK defaults for OTEL_METRIC_EXPORT_INTERVAL (60s)
	// and a send timeout below it; bounds keep a typo from flooding a
	// Collector or holding shutdown.
	DefaultOTLPMetricsInterval = 60 * time.Second
	DefaultOTLPMetricsTimeout  = 10 * time.Second
	MinOTLPMetricsInterval     = time.Second
	MaxOTLPMetricsInterval     = time.Hour
	MinOTLPMetricsTimeout      = 100 * time.Millisecond
	MaxOTLPMetricsTimeout      = time.Minute
)

type telemetryBoot struct {
	captured     bool
	logs, traces otlpSelection
	protocol     string
	metrics      otlpSelection
	// metricsInterval and metricsTimeout are captured with the metrics
	// endpoint; metricsTimingErr is the value-free reason they are invalid.
	metricsInterval, metricsTimeout time.Duration
	metricsTimingErr                error
	// resource is the captured identity every signal carries.
	resource OTLPResource
	// buildVersion is the binary's own version, whatever service.version
	// an operator exports instead.
	buildVersion string
	// processInstanceID is this process's random identity, drawn once by
	// CaptureResource: the server's process_instance_id, and
	// service.instance.id when neither an override nor a pod name names
	// the instance.
	processInstanceID string
}

// OTLPResource is the resource identity of the exported signals, read once
// at startup: the service name is fixed, the version and the environment
// come from the environment override, then YAML, then the default.
type OTLPResource struct {
	ServiceName                 string `json:"service_name"`
	ServiceVersion              string `json:"service_version"`
	ServiceVersionSource        string `json:"service_version_source"`
	DeploymentEnvironment       string `json:"deployment_environment"`
	DeploymentEnvironmentSource string `json:"deployment_environment_source"`
	// ServiceInstanceID is service.instance.id, unique per replica so that
	// the cumulative series of two replicas never merge into one:
	// OTEL_RESOURCE_ATTRIBUTES, then the pod name, then the process
	// instance ID. Its source is environment, pod or process.
	ServiceInstanceID       string `json:"service_instance_id"`
	ServiceInstanceIDSource string `json:"service_instance_id_source"`
	// K8sPodName and K8sNamespaceName are k8s.pod.name and
	// k8s.namespace.name, from OTEL_RESOURCE_ATTRIBUTES or the downward
	// API variables GATEWAY_POD_NAME and GATEWAY_POD_NAMESPACE; empty (not
	// exported) outside Kubernetes.
	K8sPodName       string `json:"k8s_pod_name,omitempty"`
	K8sNamespaceName string `json:"k8s_namespace_name,omitempty"`
	// ConsoleURL is telemetry.otlp.console_url as read at startup: the
	// base of every exported span's gateway.console.url.
	ConsoleURL string `json:"console_url"`
}

// OTLPServiceName is the service.name of every signal.
const OTLPServiceName = "m7gtw"

// maxOTLPResourceValue bounds service.version and deployment.environment.
const maxOTLPResourceValue = 128

type otlpSelection struct {
	enabled, valid   bool
	endpoint, source string
}

type OTLPSignalSummary struct {
	Enabled         bool    `json:"enabled"`
	Configured      bool    `json:"configured"`
	Source          *string `json:"source"`
	RestartRequired bool    `json:"restart_required"`
}
type TelemetryBootSummary struct {
	Logs    OTLPSignalSummary `json:"logs"`
	Traces  OTLPSignalSummary `json:"traces"`
	Metrics OTLPSignalSummary `json:"metrics"`
	// OTLP is the resource identity the exported signals carry, under the
	// YAML names of telemetry.otlp; nil before CaptureResource ran.
	OTLP *OTLPResource `json:"otlp,omitempty"`
}

// Capture reads each enabled signal's existing override exactly once. Invalid
// active selections are retained privately for validation at the exporter's
// existing startup stage, preserving startup-failure logging and cleanup.
func (t Telemetry) Capture(logsEnabled, tracesEnabled bool, getenv func(string) string) Telemetry {
	selectEndpoint := func(enabled bool, variable, raw, fallback string) otlpSelection {
		if !enabled {
			return otlpSelection{}
		}
		endpoint, source := raw, "yaml"
		if endpoint == "" {
			endpoint, source = fallback, "default"
		}
		if value := getenv(variable); value != "" {
			endpoint, source = value, "environment"
		}
		return otlpSelection{enabled: true, valid: ValidOTLPEndpoint(endpoint) == nil, endpoint: endpoint, source: source}
	}
	t.boot = telemetryBoot{captured: true, logs: selectEndpoint(logsEnabled, "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", t.OTLP.LogsEndpoint, DefaultOTLPLogsEndpoint), traces: selectEndpoint(tracesEnabled, "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", t.OTLP.TracesEndpoint, DefaultOTLPTracesEndpoint)}
	// The standard OpenTelemetry variable overrides the YAML, as the endpoints do.
	t.boot.protocol = t.OTLP.Protocol
	if logsEnabled || tracesEnabled {
		if value := getenv("OTEL_EXPORTER_OTLP_PROTOCOL"); value != "" {
			t.boot.protocol = value
		}
	}
	if t.boot.protocol == "" {
		t.boot.protocol = DefaultOTLPProtocol
	}
	return t
}

// CaptureMetrics reads the OTLP metrics settings once, after Capture: the
// endpoint (OTEL_EXPORTER_OTLP_METRICS_ENDPOINT overrides YAML), the export
// interval and timeout (OTEL_METRIC_EXPORT_INTERVAL and
// OTEL_METRIC_EXPORT_TIMEOUT, in milliseconds, override YAML), and the
// shared protocol override when no other signal already read it.
func (t Telemetry) CaptureMetrics(enabled bool, getenv func(string) string) Telemetry {
	t.boot.metrics = otlpSelection{}
	t.boot.metricsInterval, t.boot.metricsTimeout, t.boot.metricsTimingErr = 0, 0, nil
	if !enabled {
		return t
	}
	endpoint, source := t.OTLP.MetricsEndpoint, "yaml"
	if endpoint == "" {
		endpoint, source = DefaultOTLPMetricsEndpoint, "default"
	}
	if value := getenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT"); value != "" {
		endpoint, source = value, "environment"
	}
	t.boot.metrics = otlpSelection{enabled: true, valid: ValidOTLPEndpoint(endpoint) == nil, endpoint: endpoint, source: source}
	if !t.boot.logs.enabled && !t.boot.traces.enabled {
		if value := getenv("OTEL_EXPORTER_OTLP_PROTOCOL"); value != "" {
			t.boot.protocol = value
		}
	}
	interval, err := otlpMetricsDuration(t.OTLP.MetricsInterval, getenv("OTEL_METRIC_EXPORT_INTERVAL"), DefaultOTLPMetricsInterval, MinOTLPMetricsInterval, MaxOTLPMetricsInterval, "telemetry.otlp.metrics_interval")
	if err != nil {
		t.boot.metricsTimingErr = err
		return t
	}
	timeoutEnv := getenv("OTEL_METRIC_EXPORT_TIMEOUT")
	timeout, err := otlpMetricsDuration(t.OTLP.MetricsTimeout, timeoutEnv, DefaultOTLPMetricsTimeout, MinOTLPMetricsTimeout, MaxOTLPMetricsTimeout, "telemetry.otlp.metrics_timeout")
	if err != nil {
		t.boot.metricsTimingErr = err
		return t
	}
	// The default timeout follows a shorter interval; only an explicit
	// timeout longer than the interval is refused.
	if t.OTLP.MetricsTimeout == "" && timeoutEnv == "" && timeout > interval {
		timeout = interval
	}
	if timeout > interval {
		t.boot.metricsTimingErr = fmt.Errorf("telemetry.otlp.metrics_timeout must not exceed telemetry.otlp.metrics_interval")
		return t
	}
	t.boot.metricsInterval, t.boot.metricsTimeout = interval, timeout
	return t
}

// CaptureResource reads the resource identity once: service.version from
// OTEL_RESOURCE_ATTRIBUTES, then telemetry.otlp.service_version, then the
// binary's version; deployment.environment.name (or the older
// deployment.environment) from OTEL_RESOURCE_ATTRIBUTES, then
// telemetry.otlp.deployment_environment, else none; service.instance.id as
// instanceIdentity says. An override value that is not a valid attribute
// is ignored, never exported.
func (t Telemetry) CaptureResource(buildVersion string, getenv func(string) string) Telemetry {
	return t.captureResource(buildVersion, getenv, newProcessInstanceID)
}

func (t Telemetry) captureResource(buildVersion string, getenv func(string) string, processID func() string) Telemetry {
	r := OTLPResource{ServiceName: OTLPServiceName, ServiceVersion: buildVersion, ServiceVersionSource: "build"}
	if t.OTLP.ServiceVersion != "" {
		r.ServiceVersion, r.ServiceVersionSource = t.OTLP.ServiceVersion, "yaml"
	}
	if t.OTLP.DeploymentEnvironment != "" {
		r.DeploymentEnvironment, r.DeploymentEnvironmentSource = t.OTLP.DeploymentEnvironment, "yaml"
	}
	env := parseResourceAttributes(getenv("OTEL_RESOURCE_ATTRIBUTES"))
	if v, ok := env["service.version"]; ok && validOTLPResourceValue(v) == nil {
		r.ServiceVersion, r.ServiceVersionSource = v, "environment"
	}
	for _, key := range []string{"deployment.environment", "deployment.environment.name"} {
		if v, ok := env[key]; ok && validOTLPResourceValue(v) == nil {
			r.DeploymentEnvironment, r.DeploymentEnvironmentSource = v, "environment"
		}
	}
	if validOTLPResourceValue(r.ServiceVersion) != nil {
		r.ServiceVersion, r.ServiceVersionSource = "", ""
	}
	id := processID()
	r.K8sPodName, r.K8sNamespaceName = resourceValue(env, "k8s.pod.name", getenv("GATEWAY_POD_NAME")), resourceValue(env, "k8s.namespace.name", getenv("GATEWAY_POD_NAMESPACE"))
	r.ServiceInstanceID, r.ServiceInstanceIDSource = instanceIdentity(env, r.K8sPodName, id)
	if validConsoleURL(t.OTLP.ConsoleURL) == nil {
		r.ConsoleURL = strings.TrimRight(t.OTLP.ConsoleURL, "/")
	}
	t.boot.resource = r
	t.boot.buildVersion = buildVersion
	t.boot.processInstanceID = id
	return t
}

// instanceIdentity is service.instance.id and its source, unique per
// replica (the OpenTelemetry resource conventions ask it of every
// instance sending cumulative series): service.instance.id in
// OTEL_RESOURCE_ATTRIBUTES; else the pod name, unique among the replicas
// of a Deployment; else the process instance ID, random per start. The
// host name is never used: it can carry a private address, and the
// identity is shown in the admin API.
func instanceIdentity(env map[string]string, pod, id string) (string, string) {
	if v, ok := env["service.instance.id"]; ok && validOTLPResourceValue(v) == nil {
		return v, "environment"
	}
	if pod != "" {
		return pod, "pod"
	}
	return id, "process"
}

// resourceValue is key from OTEL_RESOURCE_ATTRIBUTES, else fallback, when
// it is a valid attribute value; empty otherwise.
func resourceValue(env map[string]string, key, fallback string) string {
	if v, ok := env[key]; ok && validOTLPResourceValue(v) == nil {
		return v
	}
	if validOTLPResourceValue(fallback) == nil {
		return fallback
	}
	return ""
}

// newProcessInstanceID draws a process identity: 16 random bytes in hex.
func newProcessInstanceID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// ProcessInstanceID is the process identity CaptureResource drew; empty
// before it ran.
func (t Telemetry) ProcessInstanceID() string { return t.boot.processInstanceID }

// BuildVersion is the binary's own version as CaptureResource received it;
// empty before. Unlike Resource().ServiceVersion, no configuration changes it.
func (t Telemetry) BuildVersion() string { return t.boot.buildVersion }

// Resource is the captured resource identity; the service name alone
// before CaptureResource.
func (t Telemetry) Resource() OTLPResource {
	if t.boot.resource.ServiceName == "" {
		return OTLPResource{ServiceName: OTLPServiceName}
	}
	return t.boot.resource
}

// parseResourceAttributes reads OTEL_RESOURCE_ATTRIBUTES: comma-separated
// key=value pairs, values percent-encoded (the OpenTelemetry SDK format).
// A malformed pair is skipped.
func parseResourceAttributes(raw string) map[string]string {
	out := map[string]string{}
	if len(raw) > 4096 {
		return out
	}
	for _, pair := range strings.Split(raw, ",") {
		key, value, ok := strings.Cut(pair, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			continue
		}
		decoded, err := url.PathUnescape(strings.TrimSpace(value))
		if err != nil {
			continue
		}
		out[key] = decoded
	}
	return out
}

// validOTLPResourceValue accepts 1 to 128 printable characters.
func validOTLPResourceValue(v string) error {
	if v == "" || len(v) > maxOTLPResourceValue || strings.IndexFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 || !utf8.ValidString(v) {
		return fmt.Errorf("must be 1 to %d printable characters", maxOTLPResourceValue)
	}
	return nil
}

// otlpMetricsDuration resolves one timing: environment milliseconds, then
// the YAML duration, then the default, within [low, high].
func otlpMetricsDuration(raw, env string, fallback, low, high time.Duration, field string) (time.Duration, error) {
	value := fallback
	if raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil {
			return 0, fmt.Errorf("%s must be a Go duration between %s and %s", field, low, high)
		}
		value = d
	}
	if env != "" {
		ms, err := strconv.ParseInt(env, 10, 64)
		if err != nil || ms < 0 || ms > int64(high/time.Millisecond) {
			return 0, fmt.Errorf("%s environment override must be whole milliseconds between %d and %d", field, low.Milliseconds(), high.Milliseconds())
		}
		value = time.Duration(ms) * time.Millisecond
	}
	if value < low || value > high {
		return 0, fmt.Errorf("%s must be between %s and %s", field, low, high)
	}
	return value, nil
}

// MetricsEndpoint is the captured OTLP metrics destination, empty when the
// signal is disabled.
func (t Telemetry) MetricsEndpoint() (string, error) {
	return t.selected(t.boot.metrics, "telemetry.otlp.metrics_endpoint")
}

// MetricsTiming is the captured export interval and send timeout.
func (t Telemetry) MetricsTiming() (interval, timeout time.Duration, err error) {
	if !t.boot.captured || !t.boot.metrics.enabled {
		return 0, 0, fmt.Errorf("telemetry.otlp.metrics_interval was not captured at startup")
	}
	if t.boot.metricsTimingErr != nil {
		return 0, 0, t.boot.metricsTimingErr
	}
	return t.boot.metricsInterval, t.boot.metricsTimeout, nil
}

// Protocol is the captured OTLP/HTTP encoding for every signal.
func (t Telemetry) Protocol() (string, error) {
	if !t.boot.captured {
		return "", fmt.Errorf("telemetry.otlp.protocol was not captured at startup")
	}
	if err := validOTLPProtocol(t.boot.protocol); err != nil {
		return "", err
	}
	return t.boot.protocol, nil
}

func validOTLPProtocol(value string) error {
	if value != OTLPProtocolProtobuf && value != OTLPProtocolJSON {
		return fmt.Errorf("telemetry.otlp.protocol must be %s or %s (gRPC is not supported)", OTLPProtocolProtobuf, OTLPProtocolJSON)
	}
	return nil
}
func (t Telemetry) LogsEndpoint() (string, error) {
	return t.selected(t.boot.logs, "telemetry.otlp.logs_endpoint")
}
func (t Telemetry) TracesEndpoint() (string, error) {
	return t.selected(t.boot.traces, "telemetry.otlp.traces_endpoint")
}
func (t Telemetry) selected(s otlpSelection, field string) (string, error) {
	if !t.boot.captured {
		return "", fmt.Errorf("%s was not captured at startup", field)
	}
	if !s.enabled {
		return "", nil
	}
	if !s.valid {
		return "", fmt.Errorf("%s must be an absolute HTTP(S) URL with a valid host and port, without credentials, query or fragment", field)
	}
	return s.endpoint, nil
}

// Summary reports captured configuration, not Collector health. A factory
// without Capture has no applied provenance; it must not infer it from ENV.
func (t Telemetry) Summary(logsEnabled, tracesEnabled, metricsEnabled bool) TelemetryBootSummary {
	summary := func(s otlpSelection, enabled bool) OTLPSignalSummary {
		out := OTLPSignalSummary{Enabled: enabled, RestartRequired: true}
		if t.boot.captured {
			out.Enabled = s.enabled
			out.Configured = s.enabled && s.valid
			if out.Configured {
				source := s.source
				out.Source = &source
			}
		}
		return out
	}
	out := TelemetryBootSummary{Logs: summary(t.boot.logs, logsEnabled), Traces: summary(t.boot.traces, tracesEnabled), Metrics: summary(t.boot.metrics, metricsEnabled)}
	if t.boot.resource.ServiceName != "" {
		r := t.boot.resource
		out.OTLP = &r
	}
	return out
}

// ValidOTLPEndpoint does not resolve or connect. All failures are deliberately
// value-free because an invalid URL may contain credentials or private hosts.
func ValidOTLPEndpoint(raw string) error {
	invalid := func() error {
		return fmt.Errorf("must be an absolute HTTP(S) URL with a valid host and port, without credentials, query or fragment")
	}
	if len(raw) > otlpEndpointMaximumBytes || (!strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://")) || strings.ContainsAny(raw, "?# \t\r\n") {
		return invalid()
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.HasSuffix(u.Host, ":") {
		return invalid()
	}
	if strings.ContainsAny(u.Host, "[]") || strings.Contains(u.Hostname(), ":") {
		if !strings.HasPrefix(u.Host, "[") || strings.Count(u.Host, "[") != 1 || strings.Count(u.Host, "]") != 1 {
			return invalid()
		}
		if _, err := netip.ParseAddr(u.Hostname()); err != nil {
			return invalid()
		}
	}

	if port := u.Port(); port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return invalid()
		}
	}
	return nil
}

// validConsoleURL accepts the console's absolute http(s) address, with no
// user info, query or fragment (the link adds the console's own fragment).
func validConsoleURL(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || len(raw) > otlpEndpointMaximumBytes || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Contains(raw, "#") {
		return fmt.Errorf("telemetry.otlp.console_url must be the console's absolute http(s) address, without user info, query or fragment")
	}
	return nil
}

func (t Telemetry) Validate() error {
	if err := validConsoleURL(t.OTLP.ConsoleURL); err != nil {
		return err
	}
	for _, field := range []struct{ name, value string }{{"telemetry.otlp.service_version", t.OTLP.ServiceVersion}, {"telemetry.otlp.deployment_environment", t.OTLP.DeploymentEnvironment}} {
		if field.value != "" {
			if err := validOTLPResourceValue(field.value); err != nil {
				return fmt.Errorf("%s %v", field.name, err)
			}
		}
	}
	if t.OTLP.Protocol != "" {
		if err := validOTLPProtocol(t.OTLP.Protocol); err != nil {
			return err
		}
	}
	for _, field := range []struct {
		name, value string
		fallback    time.Duration
		low, high   time.Duration
	}{{"telemetry.otlp.metrics_interval", t.OTLP.MetricsInterval, DefaultOTLPMetricsInterval, MinOTLPMetricsInterval, MaxOTLPMetricsInterval}, {"telemetry.otlp.metrics_timeout", t.OTLP.MetricsTimeout, DefaultOTLPMetricsTimeout, MinOTLPMetricsTimeout, MaxOTLPMetricsTimeout}} {
		if _, err := otlpMetricsDuration(field.value, "", field.fallback, field.low, field.high, field.name); err != nil {
			return err
		}
	}
	interval, _ := otlpMetricsDuration(t.OTLP.MetricsInterval, "", DefaultOTLPMetricsInterval, MinOTLPMetricsInterval, MaxOTLPMetricsInterval, "")
	timeout, _ := otlpMetricsDuration(t.OTLP.MetricsTimeout, "", DefaultOTLPMetricsTimeout, MinOTLPMetricsTimeout, MaxOTLPMetricsTimeout, "")
	if t.OTLP.MetricsTimeout != "" && timeout > interval {
		return fmt.Errorf("telemetry.otlp.metrics_timeout must not exceed telemetry.otlp.metrics_interval")
	}
	for _, field := range []struct{ name, value string }{{"telemetry.otlp.logs_endpoint", t.OTLP.LogsEndpoint}, {"telemetry.otlp.traces_endpoint", t.OTLP.TracesEndpoint}, {"telemetry.otlp.metrics_endpoint", t.OTLP.MetricsEndpoint}} {
		if field.value != "" {
			if err := ValidOTLPEndpoint(field.value); err != nil {
				return fmt.Errorf("%s %v", field.name, err)
			}
		}
	}
	return nil
}
