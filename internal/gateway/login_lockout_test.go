package gateway

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

const lockoutAdminToken = "gw_admin_test_token_with_enough_entropy"

func lockoutLogin(s *Server, address, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/v1/admin/login", strings.NewReader(`{"token":"`+token+`"}`))
	r.RemoteAddr = address
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(loginBodyRecorder{ResponseRecorder: w}, r)
	return w
}

func lockoutPolicy(failures int, window, lockout string) *config.LoginLockout {
	return &config.LoginLockout{MaxFailures: &failures, Window: window, Lockout: lockout}
}

// After max_failures wrong tokens from one address, that address gets
// 429 with Retry-After for every sign-in, the right token included; other
// addresses, the Bearer path and the metrics behave as documented, and no log
// line carries the presented token.
func TestConsoleLoginLockoutRefusesEvenTheRightToken(t *testing.T) {
	s, _ := adminFixture(t)
	var logs bytes.Buffer
	s.log = slog.New(slog.NewTextHandler(&logs, nil))
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.LoginLockout = lockoutPolicy(3, "10m", "15m") })
	attacker, neighbor := "198.51.100.7:4000", "198.51.100.8:4000"
	wrong := "wrong-token-candidate-0000"
	for i := 0; i < 3; i++ {
		if w := lockoutLogin(s, attacker, wrong+strconv.Itoa(i)); w.Code != 401 {
			t.Fatalf("failure %d: %d %s", i, w.Code, w.Body.String())
		}
	}
	for _, token := range []string{wrong, lockoutAdminToken} {
		w := lockoutLogin(s, attacker, token)
		if w.Code != 429 || !strings.Contains(w.Body.String(), "login_locked_out") {
			t.Fatalf("locked address, %d %s", w.Code, w.Body.String())
		}
		seconds, err := strconv.Atoi(w.Header().Get("Retry-After"))
		if err != nil || seconds < 899 || seconds > 900 {
			t.Fatalf("Retry-After %q", w.Header().Get("Retry-After"))
		}
		if len(w.Result().Cookies()) != 0 {
			t.Fatal("a locked-out sign-in set a session cookie")
		}
	}
	// Another address is not affected, and the attacker's address (another
	// port) still is.
	if w := lockoutLogin(s, neighbor, lockoutAdminToken); w.Code != 200 {
		t.Fatalf("neighbor: %d", w.Code)
	}
	if w := lockoutLogin(s, "198.51.100.7:5000", lockoutAdminToken); w.Code != 429 {
		t.Fatalf("same address, other port: %d", w.Code)
	}
	metrics := call(s, "GET", "/metrics", "", "").Body.String()
	for _, want := range []string{
		`gateway_console_login_rejections_total{reason="invalid"} 3`,
		`gateway_console_login_rejections_total{reason="locked_out"} 3`,
		"gateway_console_login_lockouts_total 1",
	} {
		if !strings.Contains(metrics, want) {
			t.Fatalf("metrics lack %s", want)
		}
	}
	text := logs.String()
	if strings.Count(text, "console_login_rejected") != 2 || strings.Count(text, "console_login_locked_out") != 1 {
		t.Fatalf("logs:\n%s", text)
	}
	if !strings.Contains(text, "level=WARN") || !strings.Contains(text, "client=198.51.100.7") {
		t.Fatalf("lockout log lacks level or client:\n%s", text)
	}
	if strings.Contains(text, wrong) || strings.Contains(text, lockoutAdminToken) {
		t.Fatal("a log line carries the presented token")
	}
}

// max_failures: 0 turns the lockout off: failures are still counted and
// logged, and the right token keeps working.
func TestConsoleLoginLockoutOff(t *testing.T) {
	s, _ := adminFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.LoginLockout = lockoutPolicy(0, "", "") })
	for i := 0; i < 30; i++ {
		if w := lockoutLogin(s, "198.51.100.9:1", "wrong-token-candidate-"+strconv.Itoa(i)); w.Code != 401 {
			t.Fatalf("failure %d: %d", i, w.Code)
		}
	}
	if w := lockoutLogin(s, "198.51.100.9:1", lockoutAdminToken); w.Code != 200 {
		t.Fatalf("right token: %d", w.Code)
	}
}

// The default policy is on: ten failures lock the address.
func TestConsoleLoginLockoutDefaultIsOn(t *testing.T) {
	s, _ := adminFixture(t)
	for i := 0; i < config.DefaultLoginLockoutMaxFailures; i++ {
		lockoutLogin(s, "203.0.113.1:1", "wrong-token-candidate-"+strconv.Itoa(i))
	}
	if w := lockoutLogin(s, "203.0.113.1:1", lockoutAdminToken); w.Code != 429 {
		t.Fatalf("after the default limit: %d", w.Code)
	}
}

// Malformed requests and right tokens are not failures; the role checks
// that refuse a right token are not either.
func TestConsoleLoginLockoutCountsOnlyWrongTokens(t *testing.T) {
	s, _ := adminFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.LoginLockout = lockoutPolicy(3, "10m", "15m") })
	for i := 0; i < 5; i++ {
		lockoutLogin(s, "203.0.113.2:1", "short")
		if w := lockoutLogin(s, "203.0.113.2:1", lockoutAdminToken); w.Code != 200 {
			t.Fatalf("right token %d: %d", i, w.Code)
		}
	}
}

func TestLoginLockoutKeyGroupsIPv6By64(t *testing.T) {
	key := func(addr string) string {
		r := httptest.NewRequest("POST", "/", nil)
		r.RemoteAddr = addr
		return loginLockoutKey(r)
	}
	if key("[2001:db8:1:2:aaaa::1]:1") != key("[2001:db8:1:2:bbbb::2]:2") {
		t.Fatal("one /64 gave two keys")
	}
	if key("[2001:db8:1:2::1]:1") == key("[2001:db8:1:3::1]:1") {
		t.Fatal("two /64s share a key")
	}
	if key("[::ffff:198.51.100.7]:1") != key("198.51.100.7:2") {
		t.Fatal("an IPv4-mapped address is not its IPv4 address")
	}
	if key("[fe80::1%en0]:1") != key("[fe80::2]:1") {
		t.Fatal("a zone split the key")
	}
}

// Window, lockout end and bounded state, with explicit clocks.
func TestLoginLockoutsWindowAndBounds(t *testing.T) {
	p := config.LoginLockoutPolicy{MaxFailures: 3, Window: time.Minute, Lockout: 2 * time.Minute}
	var l loginLockouts
	t0 := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	l.fail("a", t0, p, false)
	l.fail("a", t0.Add(30*time.Second), p, false)
	// The window restarts: two old failures and one new one do not lock.
	if _, started := l.fail("a", t0.Add(61*time.Second), p, false); started {
		t.Fatal("failures outside the window locked")
	}
	l.fail("a", t0.Add(62*time.Second), p, false)
	until, started := l.fail("a", t0.Add(63*time.Second), p, false)
	if !started || !until.Equal(t0.Add(183*time.Second)) {
		t.Fatalf("lockout %v %v", started, until)
	}
	if _, locked := l.lockedUntil("a", t0.Add(182*time.Second)); !locked {
		t.Fatal("not locked before the end")
	}
	if _, locked := l.lockedUntil("a", t0.Add(183*time.Second)); locked {
		t.Fatal("still locked at the end")
	}
	// After a lockout the count starts again from zero.
	if _, started := l.fail("a", t0.Add(184*time.Second), p, false); started {
		t.Fatal("the first failure after a lockout locked again")
	}
	// A full table of live entries leaves new addresses untracked instead of
	// sharing one entry that would lock everyone.
	var full loginLockouts
	for i := 0; i < loginLockoutAddresses; i++ {
		full.fail(strconv.Itoa(i), t0, p, false)
	}
	for i := 0; i < 3; i++ {
		full.fail("new", t0, p, false)
	}
	if _, locked := full.lockedUntil("new", t0); locked || len(full.entries) != loginLockoutAddresses {
		t.Fatalf("untracked address locked or table grew: %d", len(full.entries))
	}
	// Expired entries make room.
	full.fail("later", t0.Add(2*time.Minute), p, false)
	if len(full.entries) != 1 {
		t.Fatalf("expired entries kept: %d", len(full.entries))
	}
}

// Review follow-up: checking and counting happen under one lock, so
// concurrent sign-ins cannot together make more guesses than max_failures,
// and a right token whose check overlapped the failure that started a
// lockout opens no session.
func TestLoginLockoutsConcurrentAttempts(t *testing.T) {
	p := config.LoginLockoutPolicy{MaxFailures: 3, Window: time.Minute, Lockout: 2 * time.Minute}
	var l loginLockouts
	t0 := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		if _, reserved, ok := l.admit("a", t0, p); !ok || !reserved {
			t.Fatalf("attempt %d refused", i)
		}
	}
	// Three attempts in flight can reach the limit by themselves: a fourth
	// waits instead of being compared.
	if until, _, ok := l.admit("a", t0, p); ok || !until.Equal(t0.Add(time.Second)) {
		t.Fatalf("fourth concurrent attempt admitted (%v)", until)
	}
	// One of the three was right; it releases its slot.
	l.release("a")
	if _, _, ok := l.admit("a", t0, p); !ok {
		t.Fatal("a released slot was not reusable")
	}
	l.fail("a", t0, p, true)
	l.fail("a", t0, p, true)
	if _, started := l.fail("a", t0, p, true); !started {
		t.Fatal("the third failure did not lock")
	}
	if l.entries["a"].pending != 0 {
		t.Fatalf("reservations leaked: %d", l.entries["a"].pending)
	}

	s, _ := adminFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.LoginLockout = lockoutPolicy(3, "10m", "15m") })
	key := loginLockoutKey(httptest.NewRequest("POST", "/", nil))
	policy := s.config.Load().Admin.LoginLockoutPolicy()
	// A right token is being checked while three failures lock the address.
	r := httptest.NewRequest("POST", "/api/v1/admin/login", nil)
	w := httptest.NewRecorder()
	attempt, ok := s.beginLogin(w, r)
	if !ok {
		t.Fatal("first attempt refused")
	}
	for i := 0; i < 3; i++ {
		s.loginLockouts.fail(key, time.Now(), policy, false)
	}
	if !attempt.lockedBeforeSession(w) || w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("overlapping right token got a session: %d", w.Code)
	}
}

// The Bearer path and federated sign-in do not go through the
// lockout: a locked address still reaches the admin API with the Bearer
// token.
func TestConsoleLoginLockoutLeavesBearerPath(t *testing.T) {
	s, _ := adminFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.LoginLockout = lockoutPolicy(3, "10m", "15m") })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.TokenBearer = tokenBearerOn() })
	for i := 0; i < 3; i++ {
		lockoutLogin(s, "192.0.2.1:1234", "wrong-token-candidate-"+strconv.Itoa(i))
	}
	if w := lockoutLogin(s, "192.0.2.1:1234", lockoutAdminToken); w.Code != 429 {
		t.Fatalf("login not locked: %d", w.Code)
	}
	r := httptest.NewRequest("GET", "/api/v1/admin/session", nil)
	r.Header.Set("Authorization", "Bearer "+lockoutAdminToken)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code == http.StatusTooManyRequests || w.Code == http.StatusUnauthorized {
		t.Fatalf("Bearer path refused during a login lockout: %d %s", w.Code, w.Body.String())
	}
}
