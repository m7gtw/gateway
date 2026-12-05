package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/corekit"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Review follow-ups: admin.token_bearer, Bearer failure limits, the
// viewer audit actor, empty CSRF tokens and token-bound shared cookies.

func bearerFrom(s *Server, method, path, token, remote string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(`{}`))
	r.RemoteAddr = remote
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func TestTokenBearerIsOffByDefault(t *testing.T) {
	for _, tokenLogin := range []bool{true, false} {
		s, _, _ := tokenLoginFixture(t)
		if !tokenLogin {
			editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.TokenLogin = tokenLoginOff() })
		}
		for _, token := range []string{tokenLoginAdminToken, tokenLoginViewerToken} {
			if got := bearerCall(s, "GET", "/api/v1/admin/config", token, ""); got.Code != 401 {
				t.Fatalf("token_login %v: Bearer without token_bearer = %d %s", tokenLogin, got.Code, got.Body.String())
			}
		}
		got := bearerCall(s, "GET", "/api/v1/admin/config", "", "")
		if got.Code != 401 {
			t.Fatalf("no credential = %d", got.Code)
		}
		// Off means ignored: no failure is counted or reported.
		if strings.Contains(metricsText(s), "gateway_admin_bearer_failures_total{") {
			t.Fatal("ignored Bearer header counted as a failure")
		}
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.TokenBearer = tokenBearerOn() })
		got = bearerCall(s, "GET", "/api/v1/admin/config", tokenLoginAdminToken, "")
		var config struct {
			Infrastructure struct {
				ConsoleLogin struct {
					TokenBearer        bool   `json:"token_bearer"`
					TokenBearerSource  string `json:"token_bearer_source"`
					TokenBearerDefault *bool  `json:"token_bearer_default"`
				} `json:"admin"`
			} `json:"infrastructure"`
		}
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &config) != nil {
			t.Fatalf("token_bearer true = %d %s", got.Code, got.Body.String())
		}
		cl := config.Infrastructure.ConsoleLogin
		if !cl.TokenBearer || cl.TokenBearerSource != "yaml" || cl.TokenBearerDefault == nil || *cl.TokenBearerDefault {
			t.Fatalf("console_login token_bearer = %+v", cl)
		}
	}
}

func TestTokenBearerRefusesShortSharedTokens(t *testing.T) {
	s, _ := adminFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.TokenBearer = tokenBearerOn() })
	short := "gw_short_admin_token_20"
	hash := sha256.Sum256([]byte(short))
	t.Setenv("TEST_ADMIN_HASH", hex.EncodeToString(hash[:]))
	// The console still accepts it; the Bearer path never does.
	if got := loginBodyCall(s, "/api/v1/admin/login", `{"token":"`+short+`"}`); got.Code != 200 {
		t.Fatalf("short token console login = %d", got.Code)
	}
	if got := bearerCall(s, "GET", "/api/v1/admin/config", short, ""); got.Code != 401 {
		t.Fatalf("short token Bearer = %d", got.Code)
	}
	if !strings.Contains(metricsText(s), `gateway_admin_bearer_failures_total{reason="too_short"} 1`) {
		t.Fatal("short Bearer token was not counted")
	}
}

func TestTokenBearerFailuresAreLimitedLoggedAndCounted(t *testing.T) {
	s, _, _ := tokenLoginFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.TokenBearer = tokenBearerOn() })
	var logs bytes.Buffer
	s.log = slog.New(slog.NewJSONHandler(&logs, nil))
	wrong := "gw_wrong_admin_token_value_" + strings.Repeat("x", 16)
	// The failure that reaches the limit already answers 429.
	for i := 1; i <= bearerFailureLimit; i++ {
		want := 401
		if i == bearerFailureLimit {
			want = 429
		}
		if got := bearerFrom(s, "GET", "/api/v1/admin/config", wrong, "198.51.100.7:4000"); got.Code != want {
			t.Fatalf("failure %d = %d", i, got.Code)
		}
	}
	// Over the limit a wrong token gets 429 with Retry-After, but the right
	// token is still admitted from that same address: anyone sharing it (an
	// ingress) must not be able to lock the automation out.
	got := bearerFrom(s, "GET", "/api/v1/admin/config", wrong, "198.51.100.7:4001")
	if got.Code != 429 || got.Header().Get("Retry-After") == "" || !strings.Contains(got.Body.String(), "too_many_attempts") {
		t.Fatalf("limited address = %d %s", got.Code, got.Body.String())
	}
	if got := bearerFrom(s, "GET", "/api/v1/admin/config", tokenLoginAdminToken, "198.51.100.7:4002"); got.Code != 200 {
		t.Fatalf("right token from a limited address = %d", got.Code)
	}
	if got := bearerFrom(s, "GET", "/api/v1/admin/config", tokenLoginAdminToken, "203.0.113.9:4000"); got.Code != 200 {
		t.Fatalf("other address = %d", got.Code)
	}
	metrics := metricsText(s)
	for _, want := range []string{`gateway_admin_bearer_failures_total{reason="invalid"} 10`, `gateway_admin_bearer_failures_total{reason="rate_limited"} 1`} {
		if !strings.Contains(metrics, want) {
			t.Fatalf("metrics lack %s", want)
		}
	}
	text := logs.String()
	if strings.Count(text, `"msg":"admin_bearer_rejected"`) != bearerFailureLimit || !strings.Contains(text, `"client":"198.51.100.7"`) || !strings.Contains(text, `"level":"WARN"`) {
		t.Fatalf("rejection log = %s", text)
	}
	for _, secret := range []string{wrong, tokenLoginAdminToken} {
		if strings.Contains(text, secret) {
			t.Fatal("rejection log contains a token")
		}
	}
	// The request line names how an admin call authenticated.
	if !strings.Contains(text, `"admin_auth":"bearer"`) {
		t.Fatalf("request log lacks admin_auth bearer: %s", text)
	}
	logs.Reset()
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.TokenLogin = nil })
	login := loginBodyCall(s, "/api/v1/admin/login", `{"token":"`+tokenLoginAdminToken+`"}`)
	if got := adminGet(s, "/api/v1/admin/session", login.Result().Cookies()[0].String()); got.Code != 200 || !strings.Contains(logs.String(), `"admin_auth":"cookie"`) {
		t.Fatalf("cookie session = %d, log %s", got.Code, logs.String())
	}
}

func TestBearerFailureWindowsStayBounded(t *testing.T) {
	var b bearerFailures
	now := time.Unix(1_800_000_000, 0)
	for i := 0; i < bearerFailureAddresses+50; i++ {
		b.fail("addr-"+hex.EncodeToString([]byte{byte(i >> 8), byte(i)}), now)
	}
	if len(b.windows) > bearerFailureAddresses+1 {
		t.Fatalf("tracked addresses = %d", len(b.windows))
	}
	for i := 0; i < bearerFailureLimit; i++ {
		b.fail("late-address", now)
	}
	// A new address past the bound shares the overflow window.
	if _, limited := b.blocked("another-late-address", now); !limited {
		t.Fatal("overflow addresses escaped the limit")
	}
	if _, limited := b.blocked("late-address", now.Add(bearerFailureWindow)); limited {
		t.Fatal("window did not expire")
	}
}

func TestEmptySessionCSRFNeverMatches(t *testing.T) {
	s, _, _ := tokenLoginFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.TokenBearer = tokenBearerOn() })
	// A Bearer session has no CSRF token; logout compares it by hand and
	// must not accept an absent header as a match.
	r := httptest.NewRequest("POST", "/api/v1/admin/logout", nil)
	r.Header.Set("Authorization", "Bearer "+tokenLoginAdminToken)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatalf("Bearer logout without CSRF = %d", w.Code)
	}
	if csrfValid(adminSession{}, httptest.NewRequest("GET", "/", nil)) {
		t.Fatal("empty CSRF matched an empty header")
	}
}

func TestSharedTokenCookiesAreBoundToTheToken(t *testing.T) {
	s, adminSessionCookie, viewerSessionCookie := tokenLoginFixture(t)
	for name, cookie := range map[string]string{"admin": adminSessionCookie, "viewer": viewerSessionCookie} {
		if got := adminGet(s, "/api/v1/admin/session", cookie); got.Code != 200 {
			t.Fatalf("%s cookie before rotation = %d", name, got.Code)
		}
	}
	// A cookie signed without the binding (the pre-review format) is not a
	// shared session any more.
	parts := strings.Split(strings.SplitN(adminSessionCookie, "=", 2)[1], ";")[0]
	payload := parts[:strings.LastIndex(parts, ".")]
	if got := adminGet(s, "/api/v1/admin/session", adminCookie+"="+s.signSession(payload, s.config.Load())); got.Code != 401 {
		t.Fatalf("unbound shared cookie = %d", got.Code)
	}
	rotated := sha256.Sum256([]byte("gw_admin_rotated_token_with_enough_entropy"))
	t.Setenv("TEST_ADMIN_HASH", hex.EncodeToString(rotated[:]))
	if got := adminGet(s, "/api/v1/admin/session", adminSessionCookie); got.Code != 401 {
		t.Fatalf("admin cookie after token rotation = %d", got.Code)
	}
	if got := adminGet(s, "/api/v1/admin/session", viewerSessionCookie); got.Code != 200 {
		t.Fatalf("viewer cookie after admin rotation = %d", got.Code)
	}
	rotatedViewer := sha256.Sum256([]byte("gw_viewer_rotated_token_with_enough_entropy"))
	t.Setenv("TEST_VIEWER_HASH", hex.EncodeToString(rotatedViewer[:]))
	if got := adminGet(s, "/api/v1/admin/session", viewerSessionCookie); got.Code != 401 {
		t.Fatalf("viewer cookie after viewer rotation = %d", got.Code)
	}
}

func TestSharedViewerAuditActor(t *testing.T) {
	for _, c := range []struct {
		session adminSession
		want    string
	}{{adminSession{Role: "admin"}, "bootstrap_admin"}, {adminSession{Role: "viewer"}, "bootstrap_viewer"}, {adminSession{Role: "viewer", Bearer: true}, "bootstrap_viewer"}, {adminSession{Role: "admin", UserID: "usr_x"}, "usr_x"}} {
		if got := corekit.ConsoleActor(c.session); got != c.want {
			t.Fatalf("consoleActor(%+v) = %s", c.session, got)
		}
	}
}

func TestSharedViewerStillReadsSkillsWithPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s, _, viewerSessionCookie := tokenLoginFixture(t)
	s.SetStore(db, 0)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["skill_registry"] = true })
	if got := adminGet(s, "/api/v1/admin/skills", viewerSessionCookie); got.Code != 200 {
		t.Fatalf("viewer skill inventory as bootstrap_viewer = %d %s", got.Code, got.Body.String())
	}
}
