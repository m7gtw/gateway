// console-preview serves the production UI renderer on loopback for synthetic browser tests.
// It has no API backend, operator configuration, database or provider credentials.
package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/m7gtw/gateway/api"
	"github.com/m7gtw/gateway/web"
)

func main() {
	policy, err := web.ContentSecurityPolicy()
	if err != nil {
		fmt.Fprintln(os.Stderr, "UI bundle invalid:", err)
		os.Exit(1)
	}
	// The shipped delivery, settled before the first request: the
	// preview measures and tests what a gateway serves once it has booted.
	if err := web.Precompress(); err != nil {
		fmt.Fprintln(os.Stderr, "UI bundle invalid:", err)
		os.Exit(1)
	}
	<-web.BrotliReady()
	mux := http.NewServeMux()
	mux.Handle("/ui", web.Handler())
	mux.Handle("/ui/", web.Handler())
	// The API reference renders the real contract; the preview has no API.
	mux.Handle("GET /docs/swagger/{$}", web.DocsHandler())
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/x-icon")
		_, _ = w.Write(web.Favicon)
	})
	mux.HandleFunc("GET /openapi.yaml", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
		_, _ = w.Write(api.OpenAPI)
	})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/docs/swagger/" {
			mux.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Security-Policy", policy)
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
	// CONSOLE_PREVIEW_PORT lets several worktrees run browser tests at once.
	port := os.Getenv("CONSOLE_PREVIEW_PORT")
	if port == "" {
		port = "4173"
	}
	server := &http.Server{Addr: "127.0.0.1:" + port, Handler: handler, ReadHeaderTimeout: time.Second, IdleTimeout: 5 * time.Second}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	done := make(chan struct{})
	go func() {
		<-ctx.Done()
		shutdown, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		_ = server.Shutdown(shutdown)
		close(done)
	}()
	listener, err := net.Listen("tcp", server.Addr)
	if err == nil {
		// Port zero is allocated while retaining the listener; never probe and
		// release a free port before startup. Browser tests consume this origin.
		fmt.Printf("CONSOLE_PREVIEW_URL=http://%s\n", listener.Addr())
		err = server.Serve(listener)
	}
	cancel()
	<-done
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
