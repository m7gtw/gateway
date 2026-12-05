// Package gatewaytest holds the fixtures of tests that drive a whole
// gateway: the gateway's own tests and the tests of the Enterprise modules
// (ee/) that run a module's step in the middle of a real request flow.
//
// It does not import internal/gateway, so that package's own tests can use
// it too: a fixture takes the constructor (gateway.New) and returns the
// server type the caller gave it. The gateway exports nothing for it: a
// fixture reads a server through the host the gateway hands the linked
// modules (Host), as those modules do. Only test files may import this
// package (TestOnlyTestsImportGatewaytest), so nothing here reaches a
// binary.
package gatewaytest

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

// Server is what the fixtures need of a gateway; *gateway.Server is one.
type Server interface {
	Handler() http.Handler
	SetStore(db *store.Store, version int64)
}

// built is what Build keeps of a server it made.
type built struct {
	host eehooks.Host
	log  *swapHandler
}

var servers sync.Map // Server -> built

// Build makes a gateway with build (gateway.New) and remembers, until the
// test ends, the host the gateway hands the linked modules, and its logger,
// for Host and SetLogger. Every fixture builds through it; a test that
// makes another gateway (a replica) and reads it through this package does
// too.
func Build[S Server](t testing.TB, build func(*config.Config, *slog.Logger) S, c *config.Config, log *slog.Logger) S {
	// Forgotten with the test: a gateway kept after it would hold its
	// memory for the whole run, and the tests that measure the heap fail.
	forget := func(s S) { t.Cleanup(func() { servers.Delete(Server(s)) }) }
	if log == nil {
		// The gateway's own default; such a server has no logger to swap.
		s := build(c, nil)
		servers.Store(Server(s), built{host: hostOf(s, c)})
		forget(s)
		return s
	}
	swap := &swapHandler{current: &atomic.Pointer[slog.Handler]{}}
	inner := log.Handler()
	swap.current.Store(&inner)
	s := build(c, slog.New(swap))
	servers.Store(Server(s), built{host: hostOf(s, c), log: swap})
	forget(s)
	return s
}

// Host is the host s hands the Enterprise modules: assert it to the host
// type a module takes (it implements all of them). The server must come
// from Build, in a test binary that links at least one module.
func Host(s Server) eehooks.Host {
	if b, ok := servers.Load(s); ok && b.(built).host != nil {
		return b.(built).host
	}
	panic("gatewaytest: no host for this server: it was not made by gatewaytest.Build in this test, or no Enterprise module is linked")
}

// SetLogger sends what s logs from now on to log, for a test that reads
// what a request logged.
func SetLogger(s Server, log *slog.Logger) {
	b, ok := servers.Load(s)
	if !ok || b.(built).log == nil {
		panic("gatewaytest: this server was not made by gatewaytest.Build with a logger")
	}
	h := log.Handler()
	b.(built).log.current.Store(&h)
}

// swapHandler is a logger's handler that a test can replace after the
// gateway took the logger.
type swapHandler struct {
	current *atomic.Pointer[slog.Handler]
	// derive rebuilds, on the current handler, the attributes and groups a
	// component added to its copy of the logger.
	derive []func(slog.Handler) slog.Handler
}

func (h *swapHandler) handler() slog.Handler {
	out := *h.current.Load()
	for _, d := range h.derive {
		out = d(out)
	}
	return out
}

func (h *swapHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return h.handler().Enabled(ctx, l)
}
func (h *swapHandler) Handle(ctx context.Context, r slog.Record) error {
	return h.handler().Handle(ctx, r)
}
func (h *swapHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return h.with(func(in slog.Handler) slog.Handler { return in.WithAttrs(attrs) })
}
func (h *swapHandler) WithGroup(name string) slog.Handler {
	return h.with(func(in slog.Handler) slog.Handler { return in.WithGroup(name) })
}
func (h *swapHandler) with(d func(slog.Handler) slog.Handler) slog.Handler {
	return &swapHandler{current: h.current, derive: append(append([]func(slog.Handler) slog.Handler(nil), h.derive...), d)}
}

// The gateway hands its host to a module where it links the module's
// routes, each time it builds its handler. hostOf builds the handler of s
// once and takes the host from there: the one whose running configuration
// is c, since other tests build handlers at the same time.
var capture struct {
	wrap sync.Once
	mu   sync.Mutex
	on   bool
	seen []eehooks.Host
}

func hostOf(s Server, c *config.Config) eehooks.Host {
	capture.wrap.Do(wrapRoutes)
	capture.mu.Lock()
	capture.on, capture.seen = true, nil
	capture.mu.Unlock()
	s.Handler()
	capture.mu.Lock()
	defer capture.mu.Unlock()
	capture.on = false
	for _, h := range capture.seen {
		if h.Running() == c {
			return h
		}
	}
	return nil
}

func seen(h eehooks.Host) {
	capture.mu.Lock()
	if capture.on {
		capture.seen = append(capture.seen, h)
	}
	capture.mu.Unlock()
}

// wrapRoutes makes the first route of each linked module that takes a host
// report the host it was given. One module is enough; which ones are
// linked depends on the test binary.
func wrapRoutes() {
	if len(eehooks.AdminRoutes) > 0 {
		wrapRoute(&eehooks.AdminRoutes[0].Handler)
	}
	if len(eehooks.SSORoutes) > 0 {
		wrapRoute(&eehooks.SSORoutes[0].Handler)
	}
	if len(eehooks.SCIMRoutes) > 0 {
		wrapRoute(&eehooks.SCIMRoutes[0].Handler)
	}
	if len(eehooks.CustomRolesRoutes) > 0 {
		wrapRoute(&eehooks.CustomRolesRoutes[0].Handler)
	}
	if len(eehooks.KeyRotationRoutes) > 0 {
		wrapRoute(&eehooks.KeyRotationRoutes[0].Handler)
	}
	if len(eehooks.PromptDelegationRoutes) > 0 {
		wrapRoute(&eehooks.PromptDelegationRoutes[0].Handler)
	}
	if len(eehooks.TopicsRoutes) > 0 {
		wrapRoute(&eehooks.TopicsRoutes[0].Handler)
	}
	if hooks := eehooks.Evals; hooks != nil && hooks.EvalRoutes != nil {
		link := hooks.EvalRoutes
		hooks.EvalRoutes = func(h eehooks.EvalsHost, mux *http.ServeMux) {
			seen(h)
			link(h, mux)
		}
	}
}

func wrapRoute[H eehooks.Host](handler *func(H) http.HandlerFunc) {
	link := *handler
	*handler = func(h H) http.HandlerFunc {
		seen(h)
		return link(h)
	}
}

// control is the part of the host that reads the control state.
type control interface {
	Base() *config.Config
	ControlSnapshot() (*config.Config, int64)
	CloneConfig(c *config.Config) (*config.Config, error)
	SignSession(payload string, c *config.Config) string
}

// Running is the configuration s serves now. A test that has not started
// any reader yet may change it in place.
func Running(s Server) *config.Config { return Host(s).Running() }

// Base is the configuration s was started with, which a control refresh
// rebuilds the running one from.
func Base(s Server) *config.Config { return Host(s).(control).Base() }

// Store is the database of s.
func Store(s Server) *store.Store { return Host(s).Store() }

// Version is the control version s has published.
func Version(s Server) int64 {
	_, version := Host(s).(control).ControlSnapshot()
	return version
}

// CloneConfig is a deep copy of c, as the gateway's own edits make it.
func CloneConfig(s Server, c *config.Config) (*config.Config, error) {
	return Host(s).(control).CloneConfig(c)
}

// SignSession signs a console session payload with the session key of c.
func SignSession(s Server, payload string, c *config.Config) string {
	return Host(s).(control).SignSession(payload, c)
}
