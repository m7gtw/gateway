package gateway

import (
	"fmt"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// Console token sign-in lockout (admin.login_lockout).
//
// The console login takes a token alone, with no user name: a wrong token
// matches nobody, so a failure can only be attributed to the client address
// that sent it. After max_failures failures from one address within window,
// that address cannot sign in with a token until lockout ends, and the right
// token is refused too: a person, unlike the automation that uses the
// Bearer path, can wait, and admitting the right token would let a guesser
// learn it was right. The cost is availability: everyone behind one address
// (a NAT, or a proxy without trusted-source configuration) shares the
// lockout. Federated sign-in (OIDC, SAML) and the Bearer path do not go
// through it. State is per process and in memory, bounded below.

// loginLockoutAddresses bounds the tracked addresses. When the table is full
// of live entries, a new address is not tracked: an attacker who controls
// thousands of addresses is not slowed by a per-address limit anyway, and
// sharing one overflow entry would let that attacker lock every new client
// out at once.
const loginLockoutAddresses = 4096

type loginEntry struct {
	start    time.Time // first failure of the current window
	failures int
	pending  int       // admitted sign-ins whose token is still being checked
	until    time.Time // end of the lockout; zero when not locked
}

// loginLockouts holds the failure windows and lockouts. The zero value is
// ready to use.
type loginLockouts struct {
	mu      sync.Mutex
	entries map[string]*loginEntry
}

// lockedUntil reports whether the address is locked out, and until when.
func (l *loginLockouts) lockedUntil(key string, now time.Time) (time.Time, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entries[key]
	if e == nil || !now.Before(e.until) {
		return time.Time{}, false
	}
	return e.until, true
}

// entry returns the address's entry, creating it when the table has room;
// nil means the address is not tracked. Callers hold l.mu.
func (l *loginLockouts) entry(key string, now time.Time, p config.LoginLockoutPolicy) *loginEntry {
	if l.entries == nil {
		l.entries = map[string]*loginEntry{}
	}
	e := l.entries[key]
	if e != nil {
		return e
	}
	if len(l.entries) >= loginLockoutAddresses {
		l.prune(now, p)
	}
	if len(l.entries) >= loginLockoutAddresses {
		return nil
	}
	e = &loginEntry{}
	l.entries[key] = e
	return e
}

// expire starts a new count when the lockout or the window is over.
func (e *loginEntry) expire(now time.Time, p config.LoginLockoutPolicy) {
	if !e.until.IsZero() || (e.failures > 0 && now.Sub(e.start) >= p.Window) {
		e.failures, e.until, e.start = 0, time.Time{}, time.Time{}
	}
}

// admit reserves one sign-in attempt for the address before its token is
// compared. It refuses when the address is locked out, and also while the
// attempts already in flight could by themselves reach max_failures:
// checking and counting under one lock means concurrent requests cannot
// together make more guesses than the limit. reserved says whether release
// or fail must return the reservation (false for an untracked address).
func (l *loginLockouts) admit(key string, now time.Time, p config.LoginLockoutPolicy) (until time.Time, reserved, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entry(key, now, p)
	if e == nil {
		return time.Time{}, false, true
	}
	if now.Before(e.until) {
		return e.until, false, false
	}
	e.expire(now, p)
	if e.failures+e.pending >= p.MaxFailures {
		// Every attempt left in this window is already in flight.
		return now.Add(time.Second), false, false
	}
	e.pending++
	return time.Time{}, true, true
}

// release returns a reservation whose attempt did not fail.
func (l *loginLockouts) release(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e := l.entries[key]; e != nil && e.pending > 0 {
		e.pending--
	}
}

// fail records a failed sign-in, returning its reservation. It returns the
// end of the lockout and true when this failure starts one.
func (l *loginLockouts) fail(key string, now time.Time, p config.LoginLockoutPolicy, reserved bool) (time.Time, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entry(key, now, p)
	if e == nil {
		return time.Time{}, false
	}
	if reserved && e.pending > 0 {
		e.pending--
	}
	if now.Before(e.until) {
		// A concurrent request already started the lockout.
		return e.until, false
	}
	e.expire(now, p)
	if e.failures == 0 {
		e.start = now
	}
	e.failures++
	if e.failures < p.MaxFailures {
		return time.Time{}, false
	}
	e.until, e.failures = now.Add(p.Lockout), 0
	return e.until, true
}

// prune drops entries with nothing in flight whose window and lockout are
// both over.
func (l *loginLockouts) prune(now time.Time, p config.LoginLockoutPolicy) {
	for k, e := range l.entries {
		if e.pending == 0 && !now.Before(e.until) && (e.failures == 0 || now.Sub(e.start) >= p.Window) {
			delete(l.entries, k)
		}
	}
}

// loginLockoutKey uses the validated source when source controls are active,
// otherwise the legacy transport peer. IPv6 retains its /64 grouping because
// one host commonly holds a whole /64.
func loginLockoutKey(r *http.Request) string {
	return loginAddressKey(bearerClient(r))
}
func loginAddressKey(host string) string {
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	addr = addr.WithZone("").Unmap()
	if addr.Is6() {
		if prefix, err := addr.Prefix(64); err == nil {
			return prefix.String()
		}
	}
	return addr.String()
}

// loginAttempt is one console sign-in under admin.login_lockout.
type loginAttempt struct {
	s        *Server
	key      string
	policy   config.LoginLockoutPolicy
	reserved bool
	done     bool
}

// beginLogin admits a sign-in before any token comparison, or answers 429
// with Retry-After when the client address is locked out (or its remaining
// attempts are all in flight). It reports whether the sign-in may go on.
func (s *Server) beginLogin(w http.ResponseWriter, r *http.Request) (*loginAttempt, bool) {
	return s.beginLoginUnder(w, r, s.current(r).Admin.LoginLockoutPolicy())
}

// beginLoginUnder is beginLogin with the policy chosen by the caller. The
// failures of every caller share one count per client address.
func (s *Server) beginLoginUnder(w http.ResponseWriter, r *http.Request, policy config.LoginLockoutPolicy) (*loginAttempt, bool) {
	a := &loginAttempt{s: s, key: loginLockoutKey(r), policy: policy}
	if !a.policy.Enabled() {
		return a, true
	}
	now := time.Now()
	until, reserved, ok := s.loginLockouts.admit(a.key, now, a.policy)
	if !ok {
		a.done = true
		s.refuseLockedLogin(w, until, now)
		return nil, false
	}
	a.reserved = reserved
	return a, true
}

// finish ends an attempt that did not fail; it is safe to call twice.
func (a *loginAttempt) finish() {
	if a.done {
		return
	}
	a.done = true
	if a.reserved {
		a.s.loginLockouts.release(a.key)
	}
}

// lockedBeforeSession finishes a successful attempt and, if a concurrent
// failure locked the address while this token was being checked, refuses
// it like any other sign-in during the lockout. It reports whether it
// answered.
func (a *loginAttempt) lockedBeforeSession(w http.ResponseWriter) bool {
	a.finish()
	if !a.policy.Enabled() {
		return false
	}
	now := time.Now()
	until, locked := a.s.loginLockouts.lockedUntil(a.key, now)
	if locked {
		a.s.refuseLockedLogin(w, until, now)
	}
	return locked
}

func (s *Server) refuseLockedLogin(w http.ResponseWriter, until, now time.Time) {
	// Counted, not logged: the failure that started the lockout was.
	s.metrics.ConsoleLoginRejected("locked_out")
	seconds := retryAfterSeconds(until, now)
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	problem(w, http.StatusTooManyRequests, "login_locked_out", fmt.Sprintf("Too many failed sign-ins from this address. Try again in %d minutes, or use single sign-on", (seconds+59)/60))
}

// fail records a wrong token: a metric, a warning without the credential,
// and the failure count that may start a lockout.
func (a *loginAttempt) fail(r *http.Request) {
	if a.done {
		return
	}
	a.done = true
	s := a.s
	s.metrics.ConsoleLoginRejected("invalid")
	until, started := time.Time{}, false
	now := time.Now()
	if a.policy.Enabled() {
		until, started = s.loginLockouts.fail(a.key, now, a.policy, a.reserved)
	}
	if started {
		s.metrics.ConsoleLoginLockout()
	}
	if s.log == nil {
		return
	}
	clientDiagnostic := a.key
	if !s.current(r).Features["client_ip_logging"] {
		clientDiagnostic = loginAddressKey(peerClient(r))
	}
	if !started {
		s.log.WarnContext(r.Context(), "console_login_rejected", "request_id", requestIDOf(r), "client", clientDiagnostic, "reason", "invalid")
		return
	}
	s.log.WarnContext(r.Context(), "console_login_locked_out", "request_id", requestIDOf(r), "client", clientDiagnostic, "failures", a.policy.MaxFailures, "window", a.policy.Window.String(), "lockout_seconds", retryAfterSeconds(until, now))
}

func retryAfterSeconds(until, now time.Time) int {
	seconds := int(until.Sub(now) / time.Second)
	if until.Sub(now)%time.Second != 0 {
		seconds++
	}
	return max(seconds, 1)
}
