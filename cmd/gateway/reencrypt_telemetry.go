package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// The command owns one root span and one bounded exporter lifetime. Export
// diagnostics bypass the export handler so a collector failure cannot recurse.
func newReencryptTelemetry(ctx context.Context, c *config.Config, out io.Writer, getenv func(string) string, started time.Time) (*slog.Logger, func(int), error) {
	return newMaintenanceTelemetry(ctx, c, out, getenv, started, "gateway.reencrypt")
}

// newMaintenanceTelemetry is shared by the key maintenance commands; spanName
// names the command's root span.
func newMaintenanceTelemetry(ctx context.Context, c *config.Config, out io.Writer, getenv func(string) string, started time.Time, spanName string) (*slog.Logger, func(int), error) {
	span := telemetry.FromContext(ctx)
	base := slog.NewJSONHandler(out, nil)
	diagnostic := slog.New(telemetry.NewContextHandler(base)).With("request_id", span.RequestID, "correlation_id", span.RequestID, "trace_id", span.TraceID, "span_id", span.SpanID)
	var handler slog.Handler = base
	var exporter *telemetry.Exporter
	var tracer *telemetry.Tracer
	finish := func(code int) {
		if tracer != nil {
			status := 200
			if code == 1 {
				status = 500
			}
			tracer.Record(telemetry.Span{Context: span, Name: spanName, Kind: 1, Started: started, Ended: time.Now(), StatusCode: status, RequestID: span.RequestID})
		}
		// Both exporters share the remaining command deadline AND one cleanup
		// window; their waits run together rather than doubling shutdown latency.
		flush, cancel := context.WithTimeout(ctx, min(logsFlushWindow, tracesFlushWindow))
		defer cancel()
		var wg sync.WaitGroup
		stop := func(signal string, shutdown func(context.Context) error) {
			defer wg.Done()
			if shutdown(flush) != nil {
				diagnostic.ErrorContext(ctx, "telemetry_shutdown_failed", "signal", signal, "reason", "shutdown_incomplete")
			}
		}
		if exporter != nil {
			wg.Add(1)
			go stop("logs", exporter.Shutdown)
		}
		if tracer != nil {
			wg.Add(1)
			go stop("traces", tracer.Shutdown)
		}
		wg.Wait()
	}
	c.Telemetry = c.Telemetry.Capture(c.Features["otlp_logs"], c.Features["otlp_traces"], getenv).CaptureResource(version, getenv)
	resource := c.Telemetry.Resource()
	telemetry.SetResource(telemetry.Resource{Version: resource.ServiceVersion, Environment: resource.DeploymentEnvironment, InstanceID: resource.ServiceInstanceID, PodName: resource.K8sPodName, Namespace: resource.K8sNamespaceName})
	telemetry.SetConsoleURL(resource.ConsoleURL)
	protocol, e := c.Telemetry.Protocol()
	if e != nil {
		return nil, nil, errors.New("invalid command telemetry configuration")
	}
	if c.Features["otlp_logs"] {
		endpoint, e := c.Telemetry.LogsEndpoint()
		if e != nil {
			return nil, nil, errors.New("invalid command log export configuration")
		}
		h, exp, e := telemetry.NewHandler(handler, endpoint, protocol, diagnostic)
		if e != nil {
			return nil, nil, errors.New("command log exporter unavailable")
		}
		handler, exporter = h, exp
	}
	if c.Features["otlp_traces"] {
		endpoint, e := c.Telemetry.TracesEndpoint()
		if e != nil {
			finish(1)
			return nil, nil, errors.New("invalid command trace export configuration")
		}
		tracer, e = telemetry.NewTracer(endpoint, protocol, diagnostic)
		if e != nil {
			finish(1)
			return nil, nil, errors.New("command trace exporter unavailable")
		}
	}
	return slog.New(telemetry.NewContextHandler(handler)).With("correlation_id", span.RequestID), finish, nil
}
