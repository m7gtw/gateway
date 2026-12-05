package gateway

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Shared admin/viewer token authentication outside the console login.

const (
	// minBearerToken refuses a Bearer credential shorter than this. The
	// gateway stores only the SHA-256 of the shared tokens, so the length is
	// checked on the presented value: a configured token shorter than 32
	// characters can still open the console but never the Bearer path.
	// `gateway keygen` generates 64 hex characters.
	minBearerToken = 32
	// bearerFailureLimit failed Bearer attempts per client address within
	// bearerFailureWindow block that address until the window ends.
	bearerFailureLimit  = 10
	bearerFailureWindow = time.Minute
	// bearerFailureAddresses bounds the tracked addresses; past it, new
	// addresses share one overflow window, so many sources cannot grow the
	// map or escape the limit.
	bearerFailureAddresses = 1024
	bearerOverflowAddress  = "*"
)

type bearerWindow struct {
	start    time.Time
	failures int
}

// bearerFailures limits failed admin Bearer attempts per client address.
// The zero value is ready to use.
type bearerFailures struct {
	mu      sync.Mutex
	windows map[string]*bearerWindow
}

func (b *bearerFailures) key(address string, now time.Time) string {
	if _, ok := b.windows[address]; ok || len(b.windows) < bearerFailureAddresses {
		return address
	}
	for k, w := range b.windows {
		if now.Sub(w.start) >= bearerFailureWindow {
			delete(b.windows, k)
		}
	}
	if len(b.windows) < bearerFailureAddresses {
		return address
	}
	return bearerOverflowAddress
}

// blocked reports whether the address is over its limit, and until when.
func (b *bearerFailures) blocked(address string, now time.Time) (time.Time, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.windows == nil {
		return time.Time{}, false
	}
	w := b.windows[b.key(address, now)]
	if w == nil || now.Sub(w.start) >= bearerFailureWindow || w.failures < bearerFailureLimit {
		return time.Time{}, false
	}
	return w.start.Add(bearerFailureWindow), true
}

func (b *bearerFailures) fail(address string, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.windows == nil {
		b.windows = map[string]*bearerWindow{}
	}
	k := b.key(address, now)
	w := b.windows[k]
	if w == nil || now.Sub(w.start) >= bearerFailureWindow {
		w = &bearerWindow{start: now}
		b.windows[k] = w
	}
	w.failures++
}

// peerClient preserves the transport peer for legacy behavior and diagnostics.
func peerClient(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// bearerClient is the validated source for limiter keys, never a raw header.
func bearerClient(r *http.Request) string {
	if p, ok := sourceOf(r); ok && !p.invalid && p.addr.IsValid() {
		return p.addr.String()
	}
	return peerClient(r)
}

// bearerToken returns the credential of an "Authorization: Bearer" header.
func bearerToken(r *http.Request) (string, bool) {
	scheme, token, found := strings.Cut(r.Header.Get("Authorization"), " ")
	return token, found && strings.EqualFold(scheme, "Bearer") && token != ""
}

// sharedTokenRole matches a presented credential against the shared admin
// and viewer token hashes in constant time: "admin", "viewer" or "".
func sharedTokenRole(c *config.Config, token string) string {
	actual := sha256.Sum256([]byte(token))
	role := ""
	expected, _ := hex.DecodeString(config.Secret(c.Admin.TokenSHA256Env))
	if subtle.ConstantTimeCompare(actual[:], expected) == 1 {
		role = "admin"
	}
	if c.Features["admin_viewer"] {
		viewerHash, _ := hex.DecodeString(config.Secret(c.Admin.ViewerSHA256Env))
		if subtle.ConstantTimeCompare(actual[:], viewerHash) == 1 {
			role = "viewer"
		}
	}
	return role
}

// bearerSession authenticates an admin API call that carries the shared
// admin or viewer token as "Authorization: Bearer" and no console cookie.
// It exists only with admin.token_bearer: true; otherwise the header is
// ignored, as before this change. The token never becomes a browser session, so it
// has no CSRF token; a browser cannot attach the header to a cross-site
// request without a CORS preflight the gateway never grants. Named-user
// tokens are not accepted here. Failures are counted per client address
// and logged without the credential.
func (s *Server) bearerSession(r *http.Request) (adminSession, bool) {
	c := s.current(r)
	token, ok := bearerToken(r)
	if ok && strings.HasPrefix(token, store.CustomerCredentialTokenPrefix) {
		// A scoped customer credential has its own flag and never
		// falls through to the shared-token comparison.
		return s.customerCredentialSession(r, token)
	}
	if !ok || !c.Admin.TokenBearerEnabled() {
		return adminSession{}, false
	}
	client, now := bearerClient(r), time.Now()
	role := ""
	if len(token) >= minBearerToken && len(token) <= 512 {
		role = sharedTokenRole(c, token)
	}
	// The right token is always admitted: the limit only slows wrong
	// guesses. Blocking it too would let anyone sharing the client address
	// (every caller behind an ingress) or holding many addresses lock the
	// automation out; the defense against guessing is the 32-character floor.
	if role == "" {
		if _, limited := s.bearerFailures.blocked(client, now); limited {
			// Counted, not logged: the first failures of the window were.
			s.metrics.AdminBearerFailure("rate_limited")
			return adminSession{}, false
		}
		s.bearerFailures.fail(client, now)
		reason := "invalid"
		if len(token) < minBearerToken {
			reason = "too_short"
		}
		s.bearerRejected(r, client, reason)
		return adminSession{}, false
	}
	// A shared principal protected by native MFA has no
	// single-factor Bearer path; the right token is not a counted failure.
	if !s.nativeBearerAllowed(r, c, role) {
		s.bearerRejected(r, client, "mfa_protected")
		return adminSession{}, false
	}
	return adminSession{Role: role, Bearer: true, TeamIDs: []string{}, AdminTeamIDs: []string{}}, true
}

func (s *Server) bearerRejected(r *http.Request, client, reason string) {
	if !s.current(r).Features["client_ip_logging"] {
		client = peerClient(r)
	}
	s.metrics.AdminBearerFailure(reason)
	if s.log != nil {
		s.log.WarnContext(r.Context(), "admin_bearer_rejected", "request_id", requestIDOf(r), "client", client, "reason", reason)
	}
}

// bearerRateLimited writes 429 when a rejected (wrong) Bearer call came from
// an address over its failure limit, so a client can tell it from a single
// wrong token. A right token never reaches it. It reports whether it answered.
func (s *Server) bearerRateLimited(w http.ResponseWriter, r *http.Request) bool {
	if _, ok := bearerToken(r); !ok || !s.current(r).Admin.TokenBearerEnabled() {
		return false
	}
	if _, err := r.Cookie(adminCookie); err == nil {
		return false
	}
	until, limited := s.bearerFailures.blocked(bearerClient(r), time.Now())
	if !limited {
		return false
	}
	seconds := int(time.Until(until).Seconds()) + 1
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	problem(w, 429, "too_many_attempts", "Too many failed admin token attempts from this address; retry later")
	return true
}

// csrfValid compares the session CSRF token with the request header. An
// empty session token (a Bearer call) never matches, so a manual check can
// not be satisfied by an absent header.
func csrfValid(session adminSession, r *http.Request) bool {
	return session.CSRF != "" && subtle.ConstantTimeCompare([]byte(session.CSRF), []byte(r.Header.Get("X-CSRF-Token"))) == 1
}

// sharedSessionRole reports whether a cookie payload belongs to a shared
// token session and for which role: the three-part bootstrap form or the
// four-part "admin"/"viewer" form.
func sharedSessionRole(parts []string) (string, bool) {
	if len(parts) == 3 {
		return "admin", true
	}
	if len(parts) == 4 && (parts[1] == "admin" || parts[1] == "viewer") {
		return parts[1], true
	}
	// A native MFA session of a shared principal keeps its token binding.
	if len(parts) == 4 {
		if m, ok := parseNativeMarker(parts[1]); ok && (m.inner == "admin" || m.inner == "viewer") {
			return m.inner, true
		}
	}
	return "", false
}

// signSharedSession signs a shared-token cookie bound to the hash of the
// token that opened it, so rotating that token revokes its cookies. The
// cookie format is unchanged; only the MAC input carries the binding.
func (s *Server) signSharedSession(payload string, c *config.Config, role string) string {
	return sessionMAC(c.SessionSigningKey(), payload, sharedSessionBinding(c, role))
}

func sharedSessionBinding(c *config.Config, role string) string {
	env := c.Admin.TokenSHA256Env
	if role == "viewer" {
		env = c.Admin.ViewerSHA256Env
	}
	binding := sha256.Sum256([]byte("gateway-shared-session\x00" + role + "\x00" + strings.ToLower(config.Secret(env))))
	return "\x00" + hex.EncodeToString(binding[:])
}
