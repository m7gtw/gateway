package main

import (
	"github.com/m7gtw/gateway/internal/config"
	"log/slog"
	"net/http"
	"strconv"
	"time"
)

// ListenBacklog is the captured accept-queue length handed to netlisten; it
// is not a net/http.Server field, because the listener is opened separately.
type httpOptions struct {
	ReadTimeout, ReadHeaderTimeout, IdleTimeout time.Duration
	ListenBacklog                               int
	server                                      config.ServerConfig
}

func loadHTTPOptions(getenv func(string) string, raw config.ServerConfig) (httpOptions, error) {
	captured, err := raw.Capture(getenv)
	if err != nil {
		return httpOptions{}, err
	}
	limits, _ := captured.AppliedHTTP()
	return httpOptions{ReadTimeout: limits.ReadTimeout, ReadHeaderTimeout: limits.ReadHeaderTimeout, IdleTimeout: limits.IdleTimeout, ListenBacklog: limits.ListenBacklog, server: captured}, nil
}

// The read budget protects headers/body, independently of response generation.
// WriteTimeout remains unset: native SSE is bounded by its operation context.
// The server's own messages (TLS handshake errors, a handler panic net/http
// recovered, accept errors) go to the structured log at Warn instead of the
// standard logger, so they reach the same JSON stream and OTLP export.
func newHTTPServer(address string, handler http.Handler, options httpOptions, log *slog.Logger) *http.Server {
	if log == nil {
		log = slog.Default()
	}
	defaults := config.DefaultHTTPServerLimits()
	if options.ReadTimeout == 0 {
		options.ReadTimeout = defaults.ReadTimeout
	}
	if options.ReadHeaderTimeout == 0 {
		options.ReadHeaderTimeout = defaults.ReadHeaderTimeout
	}
	if options.IdleTimeout == 0 {
		options.IdleTimeout = defaults.IdleTimeout
	}
	return &http.Server{Addr: address, Handler: &drainCloser{next: handler}, ReadHeaderTimeout: options.ReadHeaderTimeout, ReadTimeout: options.ReadTimeout, IdleTimeout: options.IdleTimeout, ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelWarn)}
}

// structHTTPOptions transfers an already captured startup selection without a
// second environment read. No running server fields are mutated.
func structHTTPOptions(limits config.HTTPServerLimits, server config.ServerConfig) httpOptions {
	return httpOptions{ReadTimeout: limits.ReadTimeout, ReadHeaderTimeout: limits.ReadHeaderTimeout, IdleTimeout: limits.IdleTimeout, ListenBacklog: limits.ListenBacklog, server: server}
}

// logSettings is the startup logger's dedicated truthful projection. Legacy
// administrative catalogs retain their narrower source enum and paired nulls;
// the owned listener can still report its actual console-selected settings.
func (options httpOptions) logSettings() []config.BootSetting {
	rows := options.server.Settings()
	values, sources := options.server.HTTPBootState()
	if values == nil || sources == nil {
		return rows
	}
	durations := []string{values.ReadTimeout, values.ReadHeaderTimeout, values.IdleTimeout, strconv.Itoa(values.ListenBacklog)}
	ownership := []string{sources.ReadTimeout, sources.ReadHeaderTimeout, sources.IdleTimeout, sources.ListenBacklog}
	for i := range rows {
		rows[i].Value = &durations[i]
		rows[i].Source = &ownership[i]
	}
	return rows
}
