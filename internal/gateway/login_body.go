package gateway

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"time"
)

// boundedLogin protects the public token-login transport. Authentication and
// session semantics remain owned by login; no credential is parsed or logged here.
func (s *Server) boundedLogin(w http.ResponseWriter, r *http.Request) {
	s.boundedPublicBody(w, r, 1024, s.login)
}

// boundedPublicBody admits an unauthenticated console request only within the
// shared login capacity, with a real socket read deadline and a size limit,
// before next sees a fully buffered body. Invitation acceptance reuses it.
func (s *Server) boundedPublicBody(w http.ResponseWriter, r *http.Request, limit int64, next http.HandlerFunc) {
	controller := http.NewResponseController(w)
	closeInput := func() {
		r.Close = true
		w.Header().Set("Connection", "close")
		_ = controller.SetReadDeadline(time.Now())
	}
	if !s.adminEnabled(w, r) {
		closeInput()
		return
	}
	if !s.sameOrigin(r) {
		closeInput()
		problem(w, 403, "forbidden", "Origin check failed")
		return
	}
	select {
	case s.loginBodyLimit <- struct{}{}:
		defer func() { <-s.loginBodyLimit }()
	default:
		closeInput()
		// gateway:problem-policy bounded public login body capacity is exhausted
		problem(w, 503, "login_busy", "Login capacity is exhausted")
		return
	}
	// timeout-policy:local the socket read deadline of an unauthenticated body; the handler's database steps run after it with their own bounds
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	parent := r.Context()
	r = r.WithContext(ctx)
	deadline, _ := ctx.Deadline()
	if err := controller.SetReadDeadline(deadline); err != nil {
		closeInput()
		s.fail(w, r, 503, "login_transport_unavailable", "Login request transport cannot enforce a read deadline", err)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		closeInput()
		problem(w, 400, "invalid_request", "Invalid login request")
		return
	}
	// Only a fully consumed body permits clearing the socket deadline. Rejected
	// partial input keeps its immediate deadline through net/http cleanup.
	defer func() { _ = controller.SetReadDeadline(time.Time{}) }()
	r.Body = io.NopCloser(bytes.NewReader(body))
	// The read deadline covered the body; the handler's database steps
	// take their configured bounds from the request's own context.
	next(w, r.WithContext(parent))
}
