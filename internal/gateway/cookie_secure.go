package gateway

import (
	"net/http"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
)

// cookieSecure reports whether a console cookie carries the Secure attribute.
// It always does unless admin.allow_insecure_http permits plain HTTP, and even
// then it does when this request arrived over TLS: on this listener, or at a
// proxy listed in server.trusted_proxies that says so in X-Forwarded-Proto.
// The header is never believed from any other peer, and it can only add the
// attribute, never remove it.
func (s *Server) cookieSecure(r *http.Request, c *config.Config) bool {
	if !c.Admin.AllowInsecureHTTP || r.TLS != nil {
		return true
	}
	return s.forwardedHTTPS(r)
}

func (s *Server) forwardedHTTPS(r *http.Request) bool {
	p := s.sourceIP
	if p == nil || !p.valid || len(p.trusted) == 0 {
		return false
	}
	peer, ok := sourcePeer(r.RemoteAddr)
	if !ok || !sourceContains(p.trusted, peer) {
		return false
	}
	values := r.Header.Values("X-Forwarded-Proto")
	if len(values) != 1 {
		return false
	}
	// A chain of proxies may list one scheme per hop; the first is the one
	// the browser used.
	first, _, _ := strings.Cut(values[0], ",")
	return strings.EqualFold(strings.TrimSpace(first), "https")
}
