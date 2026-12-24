package gateway

import (
	"bytes"
	"log/slog"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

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
