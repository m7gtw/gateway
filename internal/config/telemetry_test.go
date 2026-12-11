package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestOTLPEndpointValidationIsStructuralAndPrivate(t *testing.T) {
	for _, value := range []string{DefaultOTLPLogsEndpoint, DefaultOTLPTracesEndpoint, "https://collector.example/custom/logs", "http://collector:65535/", "http://[::1]:4318/v1/logs", "http://[fe80::1%25en0]:4318/v1/traces"} {
		if ValidOTLPEndpoint(value) != nil {
			t.Fatal("valid HTTP(S) destination rejected")
		}
	}
	for _, value := range []string{"ftp://collector/v1/logs", "HTTPS://collector/v1/logs", "collector:4318", "http:///v1/logs", "http://:4318/v1/logs", "http://collector:", "http://collector:0/v1/logs", "http://collector:65536/v1/logs", "http://collector:bad/v1/logs", "http://[not-ip]/logs", "http://host]:4318/v1/logs", "http://::1/logs", "http://collector/v1/logs?", "http://collector/v1/logs#", "http://user:synthetic-private-marker@private-host.invalid/logs", "http://private-host.invalid/logs?token=synthetic-private-marker", "http://private-host.invalid/logs#synthetic-private-marker", "http://collector/line\nbreak", "http://collector/space here", "http://collector/" + strings.Repeat("x", 2048)} {
		err := ValidOTLPEndpoint(value)
		if err == nil {
			t.Fatal("invalid/private destination accepted")
		}
		for _, private := range []string{"synthetic-private-marker", "private-host.invalid", value} {
			if private != "" && strings.Contains(err.Error(), private) {
				t.Fatal("endpoint validation disclosed an input value")
			}
		}
	}
}

func TestTelemetryCapturePrecedenceAndImmutableSnapshot(t *testing.T) {
	for _, tc := range []struct{ name, raw, env, endpoint, source string }{
		{"default", "", "", DefaultOTLPLogsEndpoint, "default"},
		{"explicit YAML default", DefaultOTLPLogsEndpoint, "", DefaultOTLPLogsEndpoint, "yaml"},
		{"yaml", "https://yaml.private.invalid/custom", "", "https://yaml.private.invalid/custom", "yaml"},
		{"environment", "https://yaml.private.invalid/custom", "https://env.private.invalid/custom", "https://env.private.invalid/custom", "environment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := map[string]int{}
			values := map[string]string{"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT": tc.env}
			raw := Telemetry{OTLP: OTLPEndpoints{LogsEndpoint: tc.raw}}
			captured := raw.Capture(true, true, func(name string) string { calls[name]++; return values[name] })
			values["OTEL_EXPORTER_OTLP_LOGS_ENDPOINT"] = "https://changed.private.invalid/replacement"
			got, err := captured.LogsEndpoint()
			if err != nil || got != tc.endpoint {
				t.Fatal("applied endpoint changed after capture")
			}
			traces, err := captured.TracesEndpoint()
			if err != nil || traces != DefaultOTLPTracesEndpoint {
				t.Fatal("independent trace default lost")
			}
			summary := captured.Summary(false, false, false)
			if !summary.Logs.Enabled || !summary.Logs.Configured || summary.Logs.Source == nil || *summary.Logs.Source != tc.source || !summary.Logs.RestartRequired {
				t.Fatal("captured provenance lost")
			}
			if calls["OTEL_EXPORTER_OTLP_LOGS_ENDPOINT"] != 1 || calls["OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"] != 1 {
				t.Fatal("environment was reread after boot")
			}
			if raw.OTLP.LogsEndpoint != tc.raw || captured.OTLP.LogsEndpoint != tc.raw {
				t.Fatal("capture mutated declarative YAML")
			}
			public, _ := json.Marshal(&Config{Telemetry: captured})
			if strings.Contains(string(public), "private.invalid") || strings.Contains(string(public), "telemetry") {
				t.Fatal("private destination escaped configuration JSON")
			}
			serialized, err := yaml.Marshal(captured)
			if err != nil || strings.Contains(string(serialized), "changed.private.invalid") || strings.Contains(string(serialized), "env.private.invalid") {
				t.Fatal("captured override escaped declarative YAML")
			}
		})
	}
}

func TestTelemetryDisabledUncapturedAndInvalidActiveSelection(t *testing.T) {
	latent := Telemetry{OTLP: OTLPEndpoints{LogsEndpoint: "https://yaml.private.invalid/logs"}}
	called := false
	off := latent.Capture(false, false, func(string) string { called = true; return "synthetic-invalid" })
	if called || off.Validate() != nil {
		t.Fatal("disabled environment was consumed")
	}
	for _, signal := range []OTLPSignalSummary{off.Summary(true, true, true).Logs, off.Summary(true, true, true).Traces} {
		if signal.Enabled || signal.Configured || signal.Source != nil || !signal.RestartRequired {
			t.Fatal("disabled exporter claims applied configuration")
		}
	}
	if endpoint, err := off.LogsEndpoint(); err != nil || endpoint != "" {
		t.Fatal("disabled exporter has an applied destination")
	}
	unknown := latent.Summary(true, false, false)
	if !unknown.Logs.Enabled || unknown.Logs.Configured || unknown.Logs.Source != nil {
		t.Fatal("uncaptured factory invented provenance")
	}
	bad := latent.Capture(true, false, func(string) string {
		return "http://user:synthetic-private-marker@private-host.invalid/logs?token=synthetic-private-marker"
	})
	if _, err := bad.LogsEndpoint(); err == nil || strings.Contains(err.Error(), "synthetic-private-marker") || strings.Contains(err.Error(), "private-host.invalid") || strings.Contains(err.Error(), "OTEL_") {
		t.Fatal("invalid override accepted or disclosed")
	}
	if signal := bad.Summary(true, false, false).Logs; !signal.Enabled || signal.Configured || signal.Source != nil {
		t.Fatal("invalid selection advertised as applied")
	}
	if RuntimeMutableFeature("otlp_logs") || RuntimeMutableFeature("otlp_traces") {
		t.Fatal("boot exporter flags became runtime mutable")
	}
}

func TestTelemetryYAMLAndShippedDefaults(t *testing.T) {
	t.Setenv("TEST_TELEMETRY_PROVIDER", "synthetic")
	base := `version: 1
features: {otlp_logs: false, otlp_traces: false}
keys: [{id: local, kind: virtual, principal: app, sha256: "` + strings.Repeat("c", 64) + `", allowed_models: [public]}]
providers: [{id: provider, protocol: openai, base_url: "http://127.0.0.1:1/v1", api_key_env: TEST_TELEMETRY_PROVIDER}]
models: [{id: public, targets: [{provider: provider, model: exact-model}]}]
`
	file := filepath.Join(t.TempDir(), "gateway.yaml")
	for _, tc := range []struct {
		extra string
		valid bool
	}{{"", true}, {"telemetry: {otlp: {logs_endpoint: 'https://collector.example/a', traces_endpoint: 'http://collector:4318/b'}}\n", true}, {"telemetry: {otlp: {logs_endpoint: 'http://private.invalid/logs?hidden=synthetic-private-marker'}}\n", false}, {"telemetry: {otlp: {unknown: 'synthetic-private-marker'}}\n", false}} {
		if err := os.WriteFile(file, []byte(base+tc.extra), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(file)
		if (err == nil) != tc.valid {
			t.Fatalf("YAML validity mismatch: %v", err)
		}
		if err != nil && (strings.Contains(err.Error(), "private.invalid") || strings.Contains(err.Error(), "synthetic-private-marker")) {
			t.Fatal("YAML validation disclosed a private value")
		}
	}
	raw, err := os.ReadFile("../../config/gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var shipped struct {
		Telemetry Telemetry       `yaml:"telemetry"`
		Features  map[string]bool `yaml:"features"`
	}
	// Export is off by default: the gateway never needs a
	// collector; the endpoints keep their defaults for when a flag is turned on.
	if yaml.Unmarshal(raw, &shipped) != nil || shipped.Features["otlp_logs"] || shipped.Features["otlp_traces"] || shipped.Features["otlp_metrics"] || shipped.Telemetry.OTLP.LogsEndpoint != DefaultOTLPLogsEndpoint || shipped.Telemetry.OTLP.TracesEndpoint != DefaultOTLPTracesEndpoint {
		t.Fatal("base image telemetry defaults drifted")
	}
}

func TestApplicationOTLPEndpointExactByteBoundary(t *testing.T) {
	prefix := "http://collector/"
	for _, n := range []int{2048, 2049} {
		v := prefix + strings.Repeat("a", n-len(prefix))
		if (ValidOTLPEndpoint(v) == nil) != (n == 2048) {
			t.Fatal("endpoint byte boundary")
		}
	}
}

// OTLP/HTTP binary protobuf by default; JSON on request; the standard
// variable overrides the YAML only for an enabled exporter; anything else fails.
func TestTelemetryProtocolSelection(t *testing.T) {
	none := func(string) string { return "" }
	if p, err := (Telemetry{}).Capture(true, false, none).Protocol(); err != nil || p != OTLPProtocolProtobuf {
		t.Fatal(p, err)
	}
	yamlJSON := Telemetry{OTLP: OTLPEndpoints{Protocol: OTLPProtocolJSON}}
	if p, _ := yamlJSON.Capture(false, true, none).Protocol(); p != OTLPProtocolJSON {
		t.Fatal(p)
	}
	env := func(name string) string {
		if name == "OTEL_EXPORTER_OTLP_PROTOCOL" {
			return OTLPProtocolProtobuf
		}
		return ""
	}
	if p, _ := yamlJSON.Capture(true, true, env).Protocol(); p != OTLPProtocolProtobuf {
		t.Fatal("environment did not win", p)
	}
	if p, _ := yamlJSON.Capture(false, false, env).Protocol(); p != OTLPProtocolJSON {
		t.Fatal("disabled exporters read the environment", p)
	}
	if (Telemetry{OTLP: OTLPEndpoints{Protocol: "grpc"}}).Validate() == nil {
		t.Fatal("grpc accepted in YAML")
	}
	bad := func(name string) string {
		if name == "OTEL_EXPORTER_OTLP_PROTOCOL" {
			return "http/xml"
		}
		return ""
	}
	if _, err := (Telemetry{}).Capture(true, false, bad).Protocol(); err == nil {
		t.Fatal("invalid environment protocol accepted")
	}
	if _, err := (Telemetry{}).Protocol(); err == nil {
		t.Fatal("uncaptured protocol reported")
	}
}

func TestTelemetryMetricsCaptureDefaultsOverridesAndBounds(t *testing.T) {
	none := func(string) string { return "" }
	off := (Telemetry{}).Capture(false, false, none).CaptureMetrics(false, none)
	if endpoint, err := off.MetricsEndpoint(); err != nil || endpoint != "" || off.Summary(false, false, false).Metrics.Enabled {
		t.Fatal("disabled metrics export must select nothing")
	}
	on := (Telemetry{}).Capture(false, false, none).CaptureMetrics(true, none)
	endpoint, err := on.MetricsEndpoint()
	interval, timeout, timingErr := on.MetricsTiming()
	if err != nil || endpoint != DefaultOTLPMetricsEndpoint || timingErr != nil || interval != DefaultOTLPMetricsInterval || timeout != DefaultOTLPMetricsTimeout {
		t.Fatal("metrics defaults", endpoint, interval, timeout, err, timingErr)
	}
	if s := on.Summary(false, false, true).Metrics; !s.Enabled || !s.Configured || s.Source == nil || *s.Source != "default" {
		t.Fatal("metrics provenance")
	}
	env := map[string]string{"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT": "https://env.private.invalid/v1/metrics", "OTEL_METRIC_EXPORT_INTERVAL": "15000", "OTEL_METRIC_EXPORT_TIMEOUT": "2000", "OTEL_EXPORTER_OTLP_PROTOCOL": OTLPProtocolJSON}
	yamlSet := Telemetry{OTLP: OTLPEndpoints{MetricsEndpoint: "https://yaml.private.invalid/m", MetricsInterval: "30s", MetricsTimeout: "5s"}}
	captured := yamlSet.Capture(false, false, func(k string) string { return env[k] }).CaptureMetrics(true, func(k string) string { return env[k] })
	endpoint, _ = captured.MetricsEndpoint()
	interval, timeout, _ = captured.MetricsTiming()
	protocol, _ := captured.Protocol()
	if endpoint != env["OTEL_EXPORTER_OTLP_METRICS_ENDPOINT"] || interval.Seconds() != 15 || timeout.Seconds() != 2 || protocol != OTLPProtocolJSON {
		t.Fatal("environment overrides", endpoint, interval, timeout, protocol)
	}
	yamlOnly := yamlSet.Capture(false, false, none).CaptureMetrics(true, none)
	interval, timeout, _ = yamlOnly.MetricsTiming()
	if interval.Seconds() != 30 || timeout.Seconds() != 5 {
		t.Fatal("YAML timing")
	}
	for _, bad := range []OTLPEndpoints{{MetricsInterval: "500ms"}, {MetricsInterval: "2h"}, {MetricsTimeout: "50ms"}, {MetricsTimeout: "2m"}, {MetricsInterval: "5s", MetricsTimeout: "10s"}, {MetricsInterval: "soon"}, {MetricsEndpoint: "http://private.invalid/m?token=synthetic-private-marker"}} {
		if err := (Telemetry{OTLP: bad}).Validate(); err == nil || strings.Contains(err.Error(), "synthetic-private-marker") {
			t.Fatal("invalid metrics setting accepted or disclosed", bad)
		}
	}
	for _, value := range []string{"-1", "abc", "4000000"} {
		bad := (Telemetry{}).Capture(false, false, none).CaptureMetrics(true, func(k string) string {
			if k == "OTEL_METRIC_EXPORT_INTERVAL" {
				return value
			}
			return ""
		})
		if _, _, err := bad.MetricsTiming(); err == nil || strings.Contains(err.Error(), value) {
			t.Fatal("invalid environment interval accepted or disclosed", value)
		}
	}
	if err := (Telemetry{OTLP: OTLPEndpoints{MetricsEndpoint: DefaultOTLPMetricsEndpoint, MetricsInterval: "60s", MetricsTimeout: "10s"}}).Validate(); err != nil {
		t.Fatal(err)
	}
	// A timeout nobody set follows a shorter interval instead of stopping
	// the boot; only an explicit longer timeout is refused.
	short := Telemetry{OTLP: OTLPEndpoints{MetricsInterval: "5s"}}
	if err := short.Validate(); err != nil {
		t.Fatal(err)
	}
	interval, timeout, err = short.Capture(false, false, none).CaptureMetrics(true, none).MetricsTiming()
	if err != nil || interval.Seconds() != 5 || timeout.Seconds() != 5 {
		t.Fatal("default timeout not clamped", interval, timeout, err)
	}
	envShort := func(k string) string {
		if k == "OTEL_METRIC_EXPORT_INTERVAL" {
			return "2000"
		}
		return ""
	}
	if _, timeout, err = (Telemetry{}).Capture(false, false, none).CaptureMetrics(true, envShort).MetricsTiming(); err != nil || timeout.Seconds() != 2 {
		t.Fatal("environment interval with default timeout", timeout, err)
	}
	if _, _, err = (Telemetry{OTLP: OTLPEndpoints{MetricsTimeout: "10s"}}).Capture(false, false, none).CaptureMetrics(true, envShort).MetricsTiming(); err == nil {
		t.Fatal("explicit timeout above the interval accepted")
	}
}

// service.instance.id is unique per replica: service.instance.id in
// OTEL_RESOURCE_ATTRIBUTES, then the pod name (OTEL_RESOURCE_ATTRIBUTES'
// k8s.pod.name, then the downward API's GATEWAY_POD_NAME), then the
// process instance ID. Two processes with the same configuration and no
// override export distinct identities, and none carries the host name.
func TestTelemetryResourceInstanceIdentity(t *testing.T) {
	ids := []string{strings.Repeat("a", 32), strings.Repeat("b", 32)}
	next := func() string { id := ids[0]; ids = ids[1:]; return id }
	envOf := func(vars map[string]string) func(string) string { return func(k string) string { return vars[k] } }
	none := envOf(nil)
	first := (Telemetry{}).captureResource("1", none, next)
	second := (Telemetry{}).captureResource("1", none, next)
	a, b := first.Resource(), second.Resource()
	if a.ServiceInstanceID != strings.Repeat("a", 32) || a.ServiceInstanceIDSource != "process" || b.ServiceInstanceID != strings.Repeat("b", 32) {
		t.Fatalf("process identities = %+v, %+v", a, b)
	}
	if first.ProcessInstanceID() != a.ServiceInstanceID || a.K8sPodName != "" || a.K8sNamespaceName != "" {
		t.Fatalf("process = %q, resource = %+v", first.ProcessInstanceID(), a)
	}
	if real := (Telemetry{}).CaptureResource("1", none).Resource(); len(real.ServiceInstanceID) != 32 || strings.Trim(real.ServiceInstanceID, "0123456789abcdef") != "" {
		t.Fatalf("drawn identity = %q", real.ServiceInstanceID)
	}
	// The downward API's pod name and namespace.
	pod := envOf(map[string]string{"GATEWAY_POD_NAME": "gateway-7d9f-x2k4p", "GATEWAY_POD_NAMESPACE": "ai"})
	r := (Telemetry{}).captureResource("1", pod, newProcessInstanceID).Resource()
	if r.ServiceInstanceID != "gateway-7d9f-x2k4p" || r.ServiceInstanceIDSource != "pod" || r.K8sPodName != "gateway-7d9f-x2k4p" || r.K8sNamespaceName != "ai" {
		t.Fatalf("pod = %+v", r)
	}
	// OTEL_RESOURCE_ATTRIBUTES wins over the downward API, key by key.
	both := envOf(map[string]string{"GATEWAY_POD_NAME": "gateway-7d9f-x2k4p", "GATEWAY_POD_NAMESPACE": "ai", "OTEL_RESOURCE_ATTRIBUTES": "k8s.pod.name=p-2,k8s.namespace.name=prod"})
	r = (Telemetry{}).captureResource("1", both, newProcessInstanceID).Resource()
	if r.ServiceInstanceID != "p-2" || r.K8sPodName != "p-2" || r.K8sNamespaceName != "prod" {
		t.Fatalf("attributes over pod = %+v", r)
	}
	explicit := envOf(map[string]string{"GATEWAY_POD_NAME": "gateway-7d9f-x2k4p", "OTEL_RESOURCE_ATTRIBUTES": "service.instance.id=eu-1%2Fa"})
	r = (Telemetry{}).captureResource("1", explicit, newProcessInstanceID).Resource()
	if r.ServiceInstanceID != "eu-1/a" || r.ServiceInstanceIDSource != "environment" || r.K8sPodName != "gateway-7d9f-x2k4p" {
		t.Fatalf("explicit = %+v", r)
	}
	// An invalid override or pod name is ignored.
	invalid := envOf(map[string]string{"GATEWAY_POD_NAME": "a\tb", "OTEL_RESOURCE_ATTRIBUTES": "service.instance.id=" + strings.Repeat("x", 129)})
	r = (Telemetry{}).captureResource("1", invalid, func() string { return strings.Repeat("c", 32) }).Resource()
	if r.ServiceInstanceID != strings.Repeat("c", 32) || r.ServiceInstanceIDSource != "process" || r.K8sPodName != "" {
		t.Fatalf("invalid inputs = %+v", r)
	}
}

// The resource identity: OTEL_RESOURCE_ATTRIBUTES,
// then YAML, then the build version; the environment is omitted unless set.
func TestTelemetryResourcePrecedenceAndBounds(t *testing.T) {
	none := func(string) string { return "" }
	r := (Telemetry{}).CaptureResource("0.9.0", none).Resource()
	if r.ServiceName != "m7gtw" || r.ServiceVersion != "0.9.0" || r.ServiceVersionSource != "build" || r.DeploymentEnvironment != "" || r.DeploymentEnvironmentSource != "" {
		t.Fatalf("defaults = %+v", r)
	}
	yaml := Telemetry{OTLP: OTLPEndpoints{ServiceVersion: "2026.11", DeploymentEnvironment: "staging"}}
	r = yaml.CaptureResource("0.9.0", none).Resource()
	if r.ServiceVersion != "2026.11" || r.ServiceVersionSource != "yaml" || r.DeploymentEnvironment != "staging" || r.DeploymentEnvironmentSource != "yaml" {
		t.Fatalf("yaml = %+v", r)
	}
	env := func(name string) string {
		if name == "OTEL_RESOURCE_ATTRIBUTES" {
			return "team=a, service.version=3.1.0 ,deployment.environment.name=prod%2Deu,bad"
		}
		return ""
	}
	r = yaml.CaptureResource("0.9.0", env).Resource()
	if r.ServiceVersion != "3.1.0" || r.ServiceVersionSource != "environment" || r.DeploymentEnvironment != "prod-eu" || r.DeploymentEnvironmentSource != "environment" {
		t.Fatalf("environment = %+v", r)
	}
	// An invalid override is ignored, never exported.
	bad := func(name string) string {
		if name == "OTEL_RESOURCE_ATTRIBUTES" {
			return "service.version=" + strings.Repeat("x", 200) + ",deployment.environment=%0A"
		}
		return ""
	}
	r = yaml.CaptureResource("0.9.0", bad).Resource()
	if r.ServiceVersion != "2026.11" || r.DeploymentEnvironment != "staging" {
		t.Fatalf("invalid override = %+v", r)
	}
	summary := yaml.CaptureResource("0.9.0", none).Summary(false, false, false)
	if summary.OTLP == nil || summary.OTLP.DeploymentEnvironment != "staging" {
		t.Fatalf("summary = %+v", summary)
	}
	if (Telemetry{}).Summary(false, false, false).OTLP != nil {
		t.Fatal("an uncaptured summary has no resource")
	}
	for _, c := range []Telemetry{{OTLP: OTLPEndpoints{ServiceVersion: strings.Repeat("v", 129)}}, {OTLP: OTLPEndpoints{DeploymentEnvironment: "a\tb"}}} {
		if c.Validate() == nil {
			t.Fatalf("accepted %+v", c.OTLP)
		}
	}
	if err := yaml.Validate(); err != nil {
		t.Fatal(err)
	}
}
