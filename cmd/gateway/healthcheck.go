package main

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/neterr"
	"io"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/telemetry"
)

func healthcheckURL(getenv func(string) string) (string, error) {
	if override := getenv("GATEWAY_HEALTHCHECK_URL"); override != "" {
		target, _, err := (config.ServerConfig{}).SelectHealthcheckURL("", override)
		return target, err
	}
	var server config.ServerConfig
	var listen string
	var err error
	if path := getenv("GATEWAY_CONFIG"); path != "" {
		server, listen, err = config.ReadProbeConfig(path, false)
	} else {
		var raw []byte
		raw, err = bundledProfileYAML()
		if err == nil {
			server, listen, err = config.ReadProbeYAML(raw)
		}
	}
	if err != nil {
		return "", err
	}
	// The same PORT the serving process applied to its listen address.
	if listen, _, err = config.ListenAddress(listen, getenv); err != nil {
		return "", err
	}
	target, _, err := server.SelectHealthcheckURL(listen, "")
	return target, err
}

// healthcheck is a bounded, secret-independent standalone probe. Its one
// failure event is correlated but never contains the selected private URL.
func healthcheck(getenv func(string) string, stderr io.Writer) int {
	span := telemetry.NewRoot("")
	span.RequestID = "healthcheck-" + span.TraceID
	ctx := telemetry.ContextWithSpan(context.Background(), span)
	logger := slog.New(telemetry.NewContextHandler(slog.NewJSONHandler(stderr, nil)))
	fail := func(code string, status int) int {
		attrs := []slog.Attr{slog.String("code", code)}
		if status != 0 {
			attrs = append(attrs, slog.Int("status", status), slog.String("status_text", http.StatusText(status)))
		}
		logger.LogAttrs(ctx, slog.LevelError, "healthcheck_failed", attrs...)
		return 1
	}
	target, err := healthcheckURL(getenv)
	if err != nil {
		return fail("configuration", 0)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return fail("configuration", 0)
	}
	request.Header.Set("X-Request-Id", span.RequestID)
	request.Header.Set("traceparent", span.Traceparent())
	transport := http.DefaultTransport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request) // #nosec G704 -- validated operator-selected probe target, never request input
	if err != nil {
		code := "unavailable"
		var netErr net.Error
		if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout() {
			code = "timeout"
		} else if neterr.Refused(err) {
			code = "refused"
		}
		return fail(code, 0)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fail("status", response.StatusCode)
	}
	return 0
}
