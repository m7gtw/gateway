package gateway

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/gatewaytest"
)

func loginBodyCall(s *Server, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(loginBodyRecorder{ResponseRecorder: w}, r)
	return w
}

func TestLoginReviewBoundedAdmissionBeforeBody(t *testing.T) {
	s, _ := adminFixture(t)
	release := make(chan struct{})
	var wg sync.WaitGroup
	defer func() { close(release); wg.Wait() }()
	start := func() (<-chan struct{}, <-chan int) {
		body := &gatewaytest.ReviewLogoutBody{Started: make(chan struct{}), Release: release, Reader: strings.NewReader(`{"token":"not-a-valid-console-credential"}`)}
		r := httptest.NewRequest("POST", "/api/v1/admin/login", io.NopCloser(body))
		done := make(chan int, 1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(loginBodyRecorder{ResponseRecorder: w}, r)
			done <- w.Code
		}()
		return body.Started, done
	}
	for range cap(s.loginBodyLimit) {
		started, _ := start()
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("admitted login did not read body")
		}
	}
	started, done := start()
	select {
	case status := <-done:
		if status != 503 {
			t.Fatalf("saturated login status=%d", status)
		}
	case <-started:
		t.Fatal("saturated public login read body before admission")
	case <-time.After(time.Second):
		t.Fatal("saturated public login did not reject promptly")
	}
}

func TestLoginReviewDeadlineStrictJSONAndTotalBodyLimit(t *testing.T) {
	s, _ := adminFixture(t)
	const valid = `{"token":"gw_admin_test_token_with_enough_entropy"}`
	unsupported := call(s, "POST", "/api/v1/admin/login", "", valid)
	if unsupported.Code != 503 || len(unsupported.Result().Cookies()) != 0 || len(s.loginBodyLimit) != 0 {
		t.Fatal("unsupported deadline did not fail closed")
	}
	for _, payload := range []string{valid + `{}`, valid + "garbage", valid + strings.Repeat(" ", 1024), `{"token":"gw_admin_test_token_with_enough_entropy","unexpected":true}`} {
		got := loginBodyCall(s, "/api/v1/admin/login", payload)
		if got.Code != 400 || len(got.Result().Cookies()) != 0 {
			t.Fatalf("accepted ambiguous/oversized login: status=%d bytes=%d", got.Code, len(payload))
		}
	}
	for _, path := range []string{"/api/v1/admin/login", "/api/admin/login"} {
		got := loginBodyCall(s, path, valid+" \n\t")
		if got.Code != 200 || len(got.Result().Cookies()) != 1 || got.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("valid login regression: %s=%d", path, got.Code)
		}
		cookie := got.Result().Cookies()[0]
		if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
			t.Fatal("cookie security changed")
		}
	}
}

type loginReviewShortDeadlineWriter struct {
	http.ResponseWriter
	deadlines chan<- time.Duration
}

func (w loginReviewShortDeadlineWriter) SetReadDeadline(at time.Time) error {
	if !at.IsZero() && time.Until(at) > time.Second {
		select {
		case w.deadlines <- time.Until(at):
		default:
		}
		at = time.Now().Add(30 * time.Millisecond)
	}
	return http.NewResponseController(w.ResponseWriter).SetReadDeadline(at)
}
func TestLoginReviewRealSocketDeadlineSaturationAndDisconnect(t *testing.T) {
	s, _ := adminFixture(t)
	deadlines := make(chan time.Duration, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.Handler().ServeHTTP(loginReviewShortDeadlineWriter{w, deadlines}, r)
	}))
	defer server.Close()
	address := strings.TrimPrefix(server.URL, "http://")
	slow := func() (net.Conn, *bufio.Reader) {
		t.Helper()
		conn, err := net.DialTimeout("tcp", address, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = fmt.Fprintf(conn, "POST /api/v1/admin/login HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n{", address); err != nil {
			conn.Close()
			t.Fatal(err)
		}
		conn.SetReadDeadline(time.Now().Add(time.Second))
		return conn, bufio.NewReader(conn)
	}
	for range cap(s.loginBodyLimit) {
		s.loginBodyLimit <- struct{}{}
	}
	conn, reader := slow()
	response, err := http.ReadResponse(reader, nil)
	if err != nil {
		conn.Close()
		t.Fatal("saturated login blocked on unread body", err)
	}
	if response.StatusCode != 503 || !response.Close {
		t.Fatalf("saturated login status=%d close=%v", response.StatusCode, response.Close)
	}
	io.Copy(io.Discard, response.Body)
	response.Body.Close()
	conn.Close()
	for range cap(s.loginBodyLimit) {
		<-s.loginBodyLimit
	}
	conn, reader = slow()
	response, err = http.ReadResponse(reader, nil)
	if err != nil {
		conn.Close()
		t.Fatal("partial login did not time out", err)
	}
	if response.StatusCode != 400 || !response.Close || len(response.Cookies()) != 0 {
		t.Fatalf("slow login status=%d close=%v", response.StatusCode, response.Close)
	}
	io.Copy(io.Discard, response.Body)
	response.Body.Close()
	conn.Close()
	select {
	case budget := <-deadlines:
		if budget < 9*time.Second || budget > 11*time.Second {
			t.Fatalf("production login read budget=%s", budget)
		}
	default:
		t.Fatal("read deadline was not applied")
	}
	conn, _ = slow()
	select {
	case <-deadlines:
	case <-time.After(time.Second):
		t.Fatal("disconnect fixture was not admitted")
	}
	conn.Close()
	until := time.Now().Add(time.Second)
	for len(s.loginBodyLimit) > 0 && time.Now().Before(until) {
		time.Sleep(time.Millisecond)
	}
	if len(s.loginBodyLimit) != 0 {
		t.Fatal("disconnected public login retained admission")
	}
	request, _ := http.NewRequest("POST", server.URL+"/api/v1/admin/login", strings.NewReader(`{"token":"gw_admin_test_token_with_enough_entropy"}`))
	response, err = server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if response.StatusCode != 200 || len(response.Cookies()) != 1 {
		t.Fatalf("valid real login regression=%d", response.StatusCode)
	}
}

// The console session cookie is written (by a sign-in) and cleared (by a
// sign-out) only for a request from the gateway's own origin, and a
// sign-out also needs the session's CSRF token. A page on another origin, a
// sandboxed frame (Origin: null), a sibling or look-alike host, and a
// cross-site request without Origin all get 403 and no Set-Cookie. No
// console route and no inference route upgrades to a WebSocket on the
// console cookie, so a page elsewhere cannot open one with it.
func TestConsoleSessionCookieWritesOnlyFromTheGatewayOrigin(t *testing.T) {
	s, cookie := adminFixture(t)
	csrf := strings.Split(cookie, ".")[1]
	const token = "gw_admin_test_token_with_enough_entropy"
	foreign := map[string]func(*http.Request){
		"another origin":   func(r *http.Request) { r.Header.Set("Origin", "https://attacker.example") },
		"a sandboxed page": func(r *http.Request) { r.Header.Set("Origin", "null") },
		"a sibling host":   func(r *http.Request) { r.Header.Set("Origin", "http://console.example.com") },
		"a look-alike":     func(r *http.Request) { r.Header.Set("Origin", "http://example.com.attacker.example") },
		"a userinfo trick": func(r *http.Request) { r.Header.Set("Origin", "http://example.com@attacker.example") },
		"cross-site, no Origin": func(r *http.Request) {
			r.Header.Set("Sec-Fetch-Site", "cross-site")
		},
	}
	login := func(set func(*http.Request)) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/v1/admin/login", strings.NewReader(`{"token":"`+token+`"}`))
		set(r)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(loginBodyRecorder{ResponseRecorder: w}, r)
		return w
	}
	logout := func(set func(*http.Request), withCSRF bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/v1/admin/logout", nil)
		r.Header.Set("Cookie", cookie)
		if withCSRF {
			r.Header.Set("X-CSRF-Token", csrf)
		}
		set(r)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	invitation := func(set func(*http.Request)) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/v1/admin/invitations/accept", strings.NewReader(`{"token":"x"}`))
		set(r)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(loginBodyRecorder{ResponseRecorder: w}, r)
		return w
	}
	for name, set := range foreign {
		for route, w := range map[string]*httptest.ResponseRecorder{"login": login(set), "logout": logout(set, true), "invitation": invitation(set)} {
			if w.Code != 403 || len(w.Result().Cookies()) != 0 {
				t.Errorf("%s from %s: %d %s, cookies %v", route, name, w.Code, w.Body.String(), w.Result().Cookies())
			}
		}
	}
	same := func(r *http.Request) { r.Header.Set("Origin", "http://example.com") }
	if w := logout(same, false); w.Code != 403 || len(w.Result().Cookies()) != 0 {
		t.Fatalf("sign-out without CSRF: %d %s", w.Code, w.Body.String())
	}
	// The inverse: the gateway's own origin signs in and out.
	signedIn := login(same)
	if signedIn.Code != 200 || len(signedIn.Result().Cookies()) != 1 {
		t.Fatalf("same-origin sign-in: %d %s", signedIn.Code, signedIn.Body.String())
	}
	if w := logout(same, true); w.Code != 204 || len(w.Result().Cookies()) != 1 || w.Result().Cookies()[0].MaxAge >= 0 {
		t.Fatalf("same-origin sign-out: %d %s", w.Code, w.Body.String())
	}

	// A WebSocket handshake from another origin with the console cookie.
	fresh := signedIn.Result().Cookies()[0].String()
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["realtime"] = true })
	for _, path := range []string{"/api/v1/admin/session", "/api/v1/admin/config", "/ui", "/v1/realtime?model=public"} {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Cookie", fresh)
		r.Header.Set("Origin", "https://attacker.example")
		r.Header.Set("Connection", "Upgrade")
		r.Header.Set("Upgrade", "websocket")
		r.Header.Set("Sec-WebSocket-Version", "13")
		r.Header.Set("Sec-WebSocket-Key", strings.Repeat("A", 22)+"==") // 16 zero bytes, base64
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code == http.StatusSwitchingProtocols || w.Header().Get("Sec-WebSocket-Accept") != "" || w.Header().Get("Upgrade") != "" || len(w.Result().Cookies()) != 0 {
			t.Errorf("%s upgraded or wrote a cookie: %d %v", path, w.Code, w.Header())
		}
		if strings.HasPrefix(path, "/v1/") && w.Code != 401 {
			t.Errorf("%s accepted the console cookie: %d %s", path, w.Code, w.Body.String())
		}
	}
}
