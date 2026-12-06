package gateway

// Adversarial cases (SAML SP-initiated login).

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/beevik/etree"
)

// ---------------- PostgreSQL integration ----------------

func advSessionGet(s *Server, cookie *http.Cookie) int {
	r := httptest.NewRequest("GET", "https://gateway.test/api/v1/admin/session", nil)
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w.Code
}

func TestSAMLAdversarialConcurrentCallbacksOneFlowWithPostgres(t *testing.T) {
	f := newSAMLFixture(t)
	flow, relay, id := f.Start(t)
	response := f.SignedFor(t, id, "persistent-subject")
	var wg sync.WaitGroup
	codes := make([]int, 12)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = f.Callback(t, flow, relay, response).Code
		}(i)
	}
	wg.Wait()
	wins := 0
	for _, c := range codes {
		if c == http.StatusSeeOther {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("concurrent callbacks for one flow: %d sessions issued, codes %v", wins, codes)
	}
	// Cross-browser: flow cookie of flow A with RelayState of flow B.
	flowA, _, idA := f.Start(t)
	_, relayB, _ := f.Start(t)
	if w := f.Callback(t, flowA, relayB, f.SignedFor(t, idA, "persistent-subject")); w.Code != http.StatusUnauthorized {
		t.Fatalf("mixed flow cookie / relay accepted: %d", w.Code)
	}
	// IdP-initiated with a live browser flow: still refused.
	flowC, relayC, _ := f.Start(t)
	if w := f.Callback(t, flowC, relayC, f.SignedFor(t, "", "persistent-subject")); w.Code != http.StatusUnauthorized {
		t.Fatalf("IdP-initiated response accepted: %d", w.Code)
	}
}

// Settings change and then revert to the identical baseline on another
// replica: a session from before must stay dead on both replicas, including
// on one whose snapshot was never refreshed.
func TestSAMLAdversarialRevertAndFlagToggleAcrossReplicasWithPostgres(t *testing.T) {
	f := newSAMLFixture(t)
	replica := New(f.Server.base, slog.New(slog.NewTextHandler(io.Discard, nil)))
	replica.SetStore(f.DB, 0)
	stale := New(f.Server.base, slog.New(slog.NewTextHandler(io.Discard, nil)))
	stale.SetStore(f.DB, 0)
	old := f.Login(t)
	if advSessionGet(replica, old) != 200 || advSessionGet(stale, old) != 200 {
		t.Fatal("fresh session not accepted on replicas")
	}
	csrf := gatewaytest.SessionCSRF(t, replica, old)
	version, current := gatewaytest.SAMLSettingsVersion(t, replica, old)
	next := current
	next.SessionEpoch = "adv-v2"
	body, _ := json.Marshal(map[string]any{"version": version, "saml": next})
	if w := gatewaytest.SAMLSettingsRequest(t, replica, "PUT", old, csrf, string(body)); w.Code != 204 {
		t.Fatalf("put: %d %s", w.Code, w.Body.String())
	}
	mid := f.Login(t)
	// Revert on replica with a fresh admin session (the old one is revoked).
	csrf = gatewaytest.SessionCSRF(t, replica, mid)
	version, _ = gatewaytest.SAMLSettingsVersion(t, replica, mid)
	if w := gatewaytest.SAMLSettingsRequest(t, replica, "DELETE", mid, csrf, fmt.Sprintf(`{"version":%d}`, version)); w.Code != 204 {
		t.Fatalf("revert: %d %s", w.Code, w.Body.String())
	}
	for name, s := range map[string]*Server{"primary": f.Server, "replica": replica, "stale": stale} {
		if c := advSessionGet(s, old); c != http.StatusUnauthorized {
			t.Errorf("%s: pre-change session revived after revert to identical baseline: %d", name, c)
		}
		if c := advSessionGet(s, mid); c != http.StatusUnauthorized {
			t.Errorf("%s: session from reverted settings kept: %d", name, c)
		}
	}
	fresh := f.Login(t)
	if c := advSessionGet(stale, fresh); c != 200 {
		t.Errorf("stale replica rejects a current session: %d", c)
	}
	// Flag off then on: the session issued before must not revive.
	snapshot, _ := f.DB.ControlSnapshot(context.Background())
	off, on := false, true
	v, err := f.DB.SetFeatureOverride(context.Background(), "saml_login", &off, snapshot.Version, "adv-off")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.DB.SetFeatureOverride(context.Background(), "saml_login", &on, v, "adv-on"); err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]*Server{"primary": f.Server, "replica": replica, "stale": stale} {
		if c := advSessionGet(s, fresh); c != http.StatusUnauthorized {
			t.Errorf("%s: session revived after flag off/on: %d", name, c)
		}
	}
	after := f.Login(t)
	for name, s := range map[string]*Server{"primary": f.Server, "replica": replica, "stale": stale} {
		if c := advSessionGet(s, after); c != 200 {
			t.Errorf("%s: rejects session issued after re-enable: %d", name, c)
		}
	}
}

func TestSAMLAdversarialSettingsPrivilegeAndCSRFWithPostgres(t *testing.T) {
	f := newSAMLFixture(t)
	editLiveConfig(f.Server, func(cfg *liveConfig) { cfg.Features["granular_rbac"] = true })
	mint := func(role string) *http.Cookie {
		d := sha256.Sum256([]byte("adv-" + role))
		u, err := f.DB.CreateConsoleUser(context.Background(), "adv "+role, role, nil, d[:], "test", "adv-"+role)
		if err != nil {
			t.Fatal(err)
		}
		payload := fmt.Sprintf("%d.%s.%s", time.Now().Add(time.Hour).Unix(), u.ID, "csrf"+role)
		return &http.Cookie{Name: adminCookie, Value: f.Server.signSession(payload, f.Server.config.Load())}
	}
	for _, role := range []string{"viewer", "operator"} {
		c := mint(role)
		if code := advSessionGet(f.Server, c); code != 200 {
			t.Fatalf("%s session not usable: %d", role, code)
		}
		if w := gatewaytest.SAMLSettingsRequest(t, f.Server, "GET", c, "", ""); w.Code != http.StatusForbidden {
			t.Errorf("%s reads SAML settings: %d", role, w.Code)
		}
		if w := gatewaytest.SAMLSettingsRequest(t, f.Server, "PUT", c, "csrf"+role, `{"version":0,"saml":{}}`); w.Code != http.StatusForbidden {
			t.Errorf("%s writes SAML settings: %d", role, w.Code)
		}
	}
	admin := f.Login(t)
	version, current := gatewaytest.SAMLSettingsVersion(t, f.Server, admin)
	body, _ := json.Marshal(map[string]any{"version": version, "saml": current})
	if w := gatewaytest.SAMLSettingsRequest(t, f.Server, "PUT", admin, "", string(body)); w.Code != http.StatusForbidden {
		t.Errorf("PUT without CSRF: %d", w.Code)
	}
	if w := gatewaytest.SAMLSettingsRequest(t, f.Server, "DELETE", admin, "wrong", fmt.Sprintf(`{"version":%d}`, version)); w.Code != http.StatusForbidden {
		t.Errorf("DELETE with wrong CSRF: %d", w.Code)
	}
	// Binding to a disabled user must be refused.
	d := sha256.Sum256([]byte("adv-disabled"))
	u, _ := f.DB.CreateConsoleUser(context.Background(), "adv disabled", "admin", nil, d[:], "test", "adv-dis")
	_ = f.DB.DisableConsoleUser(context.Background(), u.ID, "test", "adv-dis2")
	bad := current
	bad.SubjectUsers = map[string]string{"persistent-subject": u.ID}
	body, _ = json.Marshal(map[string]any{"version": version, "saml": bad})
	if w := gatewaytest.SAMLSettingsRequest(t, f.Server, "PUT", admin, gatewaytest.SessionCSRF(t, f.Server, admin), string(body)); w.Code != http.StatusBadRequest {
		t.Errorf("binding to disabled user: %d %s", w.Code, w.Body.String())
	}
}

type advLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *advLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func TestSAMLAdversarialFailureLogsAndSessionCapWithPostgres(t *testing.T) {
	f := newSAMLFixture(t)
	logs := &advLogBuffer{}
	f.Server.log = slog.New(slog.NewTextHandler(logs, nil))
	flow, relay, id := f.Start(t)
	secret := "persistent-subject-SECRETMARKER"
	if w := f.Callback(t, flow, relay, f.SignedFor(t, id, secret)); w.Code == http.StatusSeeOther {
		t.Fatal("unmapped subject logged in")
	}
	tampered := gatewaytest.MutateEncoded(t, f.SignedFor(t, id, "persistent-subject"), func(b []byte) []byte {
		return bytes.Replace(b, []byte("persistent-subject"), []byte("persistent-subjecT-SECRETMARKER"), 1)
	})
	f.Callback(t, flow, relay, tampered)
	if strings.Contains(logs.buf.String(), "SECRETMARKER") || strings.Contains(logs.buf.String(), "SAMLResponse") {
		t.Errorf("assertion content leaked into logs: %s", logs.buf.String())
	}
	// SessionNotOnOrAfter caps the session cookie.
	flow, relay, id = f.Start(t)
	until := time.Now().UTC().Add(2 * time.Minute).Truncate(time.Second)
	resp := f.IDP.Response(t, f.Server.config.Load().Admin.SAML.Effective(), gatewaytest.SAMLResponseOptions{RequestID: id, NameID: "persistent-subject", Now: time.Now().UTC(), SignRoot: true, SignAssertion: true, Mutate: func(r *etree.Element) {
		r.FindElement("./Assertion/AuthnStatement").CreateAttr("SessionNotOnOrAfter", until.Format(time.RFC3339))
	}})
	cookie := gatewaytest.SAMLSessionCookie(t, f.Callback(t, flow, relay, resp))
	var exp int64
	fmt.Sscanf(cookie.Value, "%d.", &exp)
	if exp > until.Unix() {
		t.Errorf("session expiry %d exceeds IdP SessionNotOnOrAfter %d", exp, until.Unix())
	}
}

// ---------------- Round 2: sealed browser flow ----------------

// An anonymous start/metadata must not read the full control snapshot when
// this replica is current. Proof: a persisted SAML row that would make
// ControlSnapshot fail does not affect anonymous starts while the control
// version is unchanged.
func TestSAMLAdversarialAnonymousNoRefreshWithPostgres(t *testing.T) {
	f := newSAMLFixture(t)
	session := f.Login(t)
	conn := gatewaytest.SAMLPG(t)
	defer conn.Close()
	ctx := context.Background()
	if _, err := conn.Conn.Exec(ctx, `INSERT INTO gateway_saml_settings VALUES(1,'{"label":"x"}') ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.DB.ControlSnapshot(ctx); err == nil {
		t.Fatal("poison row did not break ControlSnapshot; probe invalid")
	}
	for i := 0; i < 50; i++ {
		if w := f.Do(t, "GET", "/api/v1/admin/saml/start", nil); w.Code != http.StatusFound {
			t.Fatalf("anonymous start %d hit the full refresh: %d %s", i, w.Code, w.Body.String())
		}
		if w := f.Do(t, "GET", "/api/v1/admin/saml/metadata", nil); w.Code != 200 {
			t.Fatalf("anonymous metadata %d hit the full refresh: %d", i, w.Code)
		}
	}
	var rows int
	_ = conn.Conn.QueryRow(ctx, `SELECT count(*) FROM gateway_saml_replays`).Scan(&rows)
	if rows != 3 {
		t.Errorf("anonymous starts wrote replay rows: %d (want 3: request, response, assertion of the single login)", rows)
	}
	// Degraded: the control version moves but this replica cannot refresh.
	// Count real ControlSnapshot loads, not 503s.
	counter := &advCountingRepo{Store: f.DB}
	f.Server.SetControlRepository(counter)
	if _, err := conn.Conn.Exec(ctx, `UPDATE gateway_control_state SET version=version+1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	fails := 0
	for time.Since(start) < 2500*time.Millisecond {
		if w := f.Do(t, "GET", "/api/v1/admin/saml/metadata", nil); w.Code == http.StatusServiceUnavailable {
			fails++
		}
	}
	loads := counter.n.Load()
	t.Logf("degraded replica: %d anonymous 503s in %v caused %d real snapshot loads", fails, time.Since(start), loads)
	if loads > 4 {
		t.Errorf("anonymous requests caused %d snapshot loads in 2.5s despite the 1s backoff", loads)
	}
	// Concurrent laggers share one load.
	counter.n.Store(0)
	time.Sleep(1100 * time.Millisecond)
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); f.Do(t, "GET", "/api/v1/admin/saml/metadata", nil) }()
	}
	wg.Wait()
	t.Logf("30 concurrent anonymous laggers caused %d snapshot loads", counter.n.Load())
	if counter.n.Load() > 2 {
		t.Errorf("concurrent laggers did not share the refresh: %d loads", counter.n.Load())
	}
	if c := advSessionGet(f.Server, session); c != http.StatusUnauthorized {
		t.Errorf("SAML session accepted while the replica cannot reach the committed control version: %d", c)
	}
	if _, err := conn.Conn.Exec(ctx, `DELETE FROM gateway_saml_settings`); err != nil {
		t.Fatal(err)
	}
	if c := advSessionGet(f.Server, session); c != 200 {
		t.Errorf("session not accepted after recovery: %d", c)
	}
}

// A replica that never refreshed, and one booted with a different YAML
// baseline, sharing one database.
func TestSAMLAdversarialNeverRefreshedReplicaWithPostgres(t *testing.T) {
	f := newSAMLFixture(t)
	cold := New(f.Server.base, slog.New(slog.NewTextHandler(io.Discard, nil)))
	cold.SetStore(f.DB, 0)
	flow, relay, id := f.Start(t)
	// Callback lands on the cold replica (no sticky sessions).
	form := strings.NewReader("SAMLResponse=" + urlQueryEscape(f.SignedFor(t, id, "persistent-subject")) + "&RelayState=" + relay)
	r := httptest.NewRequest("POST", "https://gateway.test/api/v1/admin/saml/callback", form)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(flow)
	w := httptest.NewRecorder()
	cold.Handler().ServeHTTP(gatewaytest.LogoutRecorder{ResponseRecorder: w}, r)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("cold replica refused a valid callback started elsewhere: %d %s", w.Code, w.Body.String())
	}
	session := gatewaytest.SAMLSessionCookie(t, w)
	if c := advSessionGet(f.Server, session); c != 200 {
		t.Fatalf("primary refuses session minted by cold replica: %d", c)
	}
	// A replica with a different YAML baseline boots: generation bumps
	// without a control version change.
	other, _ := cloneConfig(f.Server.base)
	other.Admin.SAML.SessionEpoch = "adv-other-baseline"
	hetero := New(other, slog.New(slog.NewTextHandler(io.Discard, nil)))
	hetero.SetStore(f.DB, 0)
	_ = advSessionGet(hetero, session)
	for name, s := range map[string]*Server{"primary": f.Server, "cold": cold, "hetero": hetero} {
		if c := advSessionGet(s, session); c != http.StatusUnauthorized {
			t.Errorf("%s: session survived a baseline generation bump: %d", name, c)
		}
	}
	// The primary (fast path: synced, version unchanged) still logs in.
	fresh := f.Login(t)
	if c := advSessionGet(f.Server, fresh); c != 200 {
		t.Errorf("primary rejects its own new session after another replica's baseline bump: %d", c)
	}
}

func urlQueryEscape(v string) string { return url.QueryEscape(v) }

// Callback admission is taken before the body is read and before the flow
// cookie is checked, so a few anonymous connections that send headers and
// then dribble the body hold every slot for up to the read timeout (30s by
// default) and lock SAML login for everyone.
func TestSAMLAdversarialSlowBodyHoldsCallbackSlotsWithPostgres(t *testing.T) {
	f := newSAMLFixture(t)
	srv := httptest.NewServer(f.Server.Handler())
	defer srv.Close()
	limit := f.Server.config.Load().Admin.SAML.Effective().MaxConcurrentCallbacks
	conns := []io.Closer{}
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()
	for i := 0; i < limit; i++ {
		c, err := netDial(srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
		fmt.Fprintf(c, "POST /api/v1/admin/saml/callback HTTP/1.1\r\nHost: gateway.test\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 100000\r\n\r\nSAMLResponse=")
	}
	time.Sleep(300 * time.Millisecond)
	flow, relay, id := f.Start(t)
	form := url.Values{"SAMLResponse": {f.SignedFor(t, id, "persistent-subject")}, "RelayState": {relay}}
	req, _ := http.NewRequest("POST", srv.URL+"/api/v1/admin/saml/callback", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(flow)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("MAJOR: %d anonymous slow-body connections (no cookie) lock out a valid SAML callback: %d %s", limit, resp.StatusCode, body)
	}
}

func netDial(addr string) (net.Conn, error) { return net.Dial("tcp", addr) }

type advCountingRepo struct {
	*store.Store
	n    atomic.Int64
	gate chan struct{}
}

func (r *advCountingRepo) ControlSnapshot(ctx context.Context) (store.ControlSnapshot, error) {
	r.n.Add(1)
	if r.gate != nil {
		<-r.gate
	}
	return r.Store.ControlSnapshot(ctx)
}

// ---------------- Round 3 ----------------

// After one failed refresh, a legitimate login arriving inside the 1s
// backoff fails even though the control state already recovered.
func TestSAMLAdversarialBackoffBlocksLegitimateLoginWithPostgres(t *testing.T) {
	f := newSAMLFixture(t)
	flow, relay, id := f.Start(t)
	response := f.SignedFor(t, id, "persistent-subject")
	conn := gatewaytest.SAMLDatabase(t)
	defer conn.Close()
	ctx := context.Background()
	_, _ = conn.Conn.Exec(ctx, `INSERT INTO gateway_saml_settings VALUES(1,'{"label":"x"}') ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body`)
	_, _ = conn.Conn.Exec(ctx, `UPDATE gateway_control_state SET version=version+1 WHERE id=1`)
	f.Do(t, "GET", "/api/v1/admin/saml/metadata", nil) // one failed refresh arms the backoff
	_, _ = conn.Conn.Exec(ctx, `DELETE FROM gateway_saml_settings`)
	w := f.Callback(t, flow, relay, response)
	t.Logf("legitimate callback right after recovery: %d %s", w.Code, strings.TrimSpace(w.Body.String()))
	if w.Code != http.StatusSeeOther {
		t.Errorf("legitimate callback right after recovery refused: %d", w.Code)
		time.Sleep(1100 * time.Millisecond)
		retry := f.Callback(t, flow, relay, response)
		t.Logf("same POST resubmitted after the backoff: %d", retry.Code)
		if retry.Code != http.StatusSeeOther {
			t.Errorf("legitimate login lost after backoff: %d", retry.Code)
		}
	}
}

// A session check must not wait on a shared refresh past its own deadline,
// and the shared result must not be older than what the caller observed.
func TestSAMLAdversarialSharedRefreshDeadlineWithPostgres(t *testing.T) {
	f := newSAMLFixture(t)
	session := f.Login(t)
	// The session check's bound is its own 2 s or admin_timeout, the larger;
	// the fixture raises admin_timeout to 30 s for slow machines, so
	// the check waited the whole 4 s refresh and answered 200. The deadline
	// under test is set back to the 2 s this test names.
	f.Server.databaseBounds.admin.Store(int64(2 * time.Second))
	gate := make(chan struct{})
	counter := &advCountingRepo{Store: f.DB, gate: gate}
	f.Server.SetControlRepository(counter)
	conn := gatewaytest.SAMLDatabase(t)
	defer conn.Close()
	_, _ = conn.Conn.Exec(context.Background(), `UPDATE gateway_control_state SET version=version+1 WHERE id=1`)
	go func() { time.Sleep(4 * time.Second); close(gate) }()
	start := time.Now()
	code := advSessionGet(f.Server, session)
	t.Logf("session read while the shared refresh is blocked: %d after %v (own budget 2s)", code, time.Since(start))
	if time.Since(start) > 3*time.Second {
		t.Errorf("a signed session read waited %v on the shared refresh, beyond its 2s budget", time.Since(start))
	}
	// Not accepted, and not a 401 either: a session the database could not
	// check in time answers 503, so the console keeps the person signed in.
	if code != http.StatusServiceUnavailable {
		t.Errorf("session read that timed out on the refresh = %d, want 503", code)
	}
}

// ---------------- Round 4 ----------------

// Callbacks skip the backoff and samlControl runs before the cookie is
// checked: while a replica cannot refresh, cookie-less anonymous POSTs keep a
// refresh in flight continuously.
func TestSAMLAdversarialDegradedCallbackFloodWithPostgres(t *testing.T) {
	f := newSAMLFixture(t)
	f.Start(t)
	conn := gatewaytest.SAMLDatabase(t)
	defer conn.Close()
	ctx := context.Background()
	_, _ = conn.Conn.Exec(ctx, `INSERT INTO gateway_saml_settings VALUES(1,'{"label":"x"}') ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body`)
	_, _ = conn.Conn.Exec(ctx, `UPDATE gateway_control_state SET version=version+1 WHERE id=1`)
	counter := &advCountingRepo{Store: f.DB}
	f.Server.SetControlRepository(counter)
	start := time.Now()
	n := 0
	for time.Since(start) < 2500*time.Millisecond {
		f.Do(t, "POST", "/api/v1/admin/saml/callback", strings.NewReader("a=b"))
		n++
	}
	t.Logf("degraded: %d cookie-less anonymous callbacks caused %d snapshot loads in %v", n, counter.n.Load(), time.Since(start))
	if counter.n.Load() > 4 {
		t.Logf("MINOR: anonymous callbacks bypass the backoff before any cookie check (%d loads)", counter.n.Load())
	}
	_, _ = conn.Conn.Exec(ctx, `DELETE FROM gateway_saml_settings`)
}
