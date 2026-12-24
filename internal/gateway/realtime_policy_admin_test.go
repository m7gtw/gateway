package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRealtimePolicyManagementPostgresGuardsCASAndLiveSessionSnapshot(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	db, dsn := isolatedPostgresStore(t)
	provider := newRTProvider(t)
	one, cookie := adminFixture(t)
	c := one.base
	t.Setenv("TEST_REALTIME_POLICY_DATABASE", dsn)
	c.Storage.DatabaseURLEnv = "TEST_REALTIME_POLICY_DATABASE"
	c.Features["realtime"], c.Features["realtime_management"], c.Features["feature_management"] = true, true, true
	c.Features["budget_limits"], c.Features["durable_usage"] = true, true
	c.Providers[0].BaseURL = provider.url + "/v1"
	c.Providers[0].ID = "openai_rt"
	c.Models[0].Targets[0].Provider = "openai_rt"
	addTestTextPrices(c, "openai_rt", c.Models[0].Targets[0].Model)
	c.Models[0].Capabilities = []string{"chat", "realtime"}
	c.Realtime = config.RealtimeConfig{MaxSession: "7m", MaxSessionsPerKey: 3, KeySessionLimits: map[string]int{"test": 3}, DefaultMaxOutputTokens: 7777}
	c.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{rtBudget("10")}, Rates: []config.QuotaRate{rtRate(c)}}
	one.SetStore(db, 0)
	two := New(c, nil)
	two.SetStore(db, 0)
	for _, s := range []*Server{one, two} {
		if err := s.RefreshControl(ctx); err != nil {
			t.Fatal(err)
		}
	}
	boot := c.Realtime.PolicySettings(true)
	csrf := strings.Split(cookie, ".")[1]
	write := func(s *Server, method, body, token, rid string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/v1/admin/realtime-policy", strings.NewReader(body))
		r.Header.Set("Cookie", cookie)
		r.Header.Set("X-CSRF-Token", token)
		r.Header.Set("X-Request-Id", rid)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	policy := config.RealtimePolicy{MaxSession: "2m", MaxSessionsPerKey: 1, KeySessionLimits: map[string]int{"test": 1}, DefaultMaxOutputTokens: 777}
	valid := func(v int64) string {
		b, _ := json.Marshal(map[string]any{"version": v, "realtime": policy})
		return string(b)
	}
	v := one.version.Load()
	for _, body := range []string{`{"Version":0,"realtime":{}}`, `{"version":0,"Realtime":{}}`, `{"version":0,"realtime":null}`, `{"version":0,"realtime":{"max_session":"1m"}}`, strings.Replace(valid(v), `"max_session":"2m"`, `"Max_session":"2m"`, 1), strings.Replace(valid(v), `"key_session_limits":{"test":1}`, `"key_session_limits":{"test":1,"test":2}`, 1), valid(v) + `{}`, strings.Replace(valid(v), `"max_sessions_per_key":1`, `"max_sessions_per_key":-1`, 1)} {
		if got := write(one, "PUT", body, csrf, "invalid-policy"); got.Code != 400 {
			t.Fatalf("invalid policy status%d", got.Code)
		}
	}
	if write(one, "PUT", valid(v), "invalid", "invalid-csrf").Code != 403 || one.version.Load() != v {
		t.Fatal("invalid input/CSRF mutation")
	}
	done := make(chan string, 8)
	server := func(s *Server) *httptest.Server {
		handler := s.Handler()
		h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handler.ServeHTTP(w, r)
			if r.URL.Path == "/v1/realtime" {
				done <- r.URL.Query().Get("probe")
			}
		}))
		t.Cleanup(h.Close)
		return h
	}
	h1, h2 := server(one), server(two)
	connect := func(h *httptest.Server, id string) (*rtPeer, *rtPeer, string) {
		conn, br, status := dialRealtime(t, strings.TrimPrefix(h.URL, "http://"), "/v1/realtime?model=public&probe="+id, testToken)
		if !strings.Contains(status, "101") {
			conn.Close()
			return nil, nil, status
		}
		_ = conn.SetDeadline(time.Time{})
		return newRTPeer(t, conn, br, true), provider.accept(t), status
	}
	await := func(id string) {
		t.Helper()
		select {
		case got := <-done:
			if got != id {
				t.Fatalf("completion%s want%s", got, id)
			}
		case <-ctx.Done():
			t.Fatal("session did not finish")
		}
	}
	old, upOld, status := connect(h1, "held")
	if old == nil {
		t.Fatal(status)
	}
	defer old.conn.Close()
	// Both replicas race on the same version: one write and one audit only.
	var wg sync.WaitGroup
	codes := make(chan int, 2)
	for _, s := range []*Server{one, two} {
		wg.Add(1)
		go func(s *Server) { defer wg.Done(); codes <- write(s, "PUT", valid(v), csrf, "realtime-policy-cas").Code }(s)
	}
	wg.Wait()
	close(codes)
	counts := map[int]int{}
	for code := range codes {
		counts[code]++
	}
	if counts[204] != 1 || counts[409] != 1 {
		t.Fatalf("CAS%v", counts)
	}
	for _, s := range []*Server{one, two} {
		if err := s.RefreshControl(ctx); err != nil {
			t.Fatal(err)
		}
		if s.config.Load().Realtime.SessionLimit("test") != 1 || s.config.Load().Realtime.MaxOutputTokens() != 777 {
			t.Fatal("replica mismatch")
		}
	}
	if !reflect.DeepEqual(boot, one.config.Load().Realtime.PolicySettings(true)) || c.Realtime.RuntimeOverride() != nil {
		t.Fatal("boot/YAML changed")
	}
	if next, _, status := connect(h2, "denied"); next != nil || !strings.Contains(status, "429") {
		t.Fatalf("new session bypassed lowered limit%s", status)
	}
	await("denied")
	if len(provider.conns) != 0 {
		t.Fatal("denied session reached upstream")
	}
	// The admitted session remains usable with its pre-edit quota estimate.
	upOld.send(map[string]any{"type": "session.created", "session": map[string]any{"max_response_output_tokens": "inf"}})
	old.expect("session.created")
	old.send(map[string]any{"type": "response.create"})
	upOld.expect("response.create")
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var reserved int64
	if err = conn.QueryRow(ctx, `SELECT reserved_units FROM gateway_quota_reservations`).Scan(&reserved); err != nil || reserved != 628800000000 {
		t.Fatalf("old reservation%d err%v", reserved, err)
	}
	upOld.send(rtCreated("policy-old"))
	upOld.send(rtDone("policy-old", "completed", rtUsageBlock(2, 1, 0, 1, 0)))
	upOld.send(map[string]any{"type": "session.updated", "session": map[string]any{}})
	old.expect("response.created")
	old.expect("response.done")
	old.expect("session.updated")
	old.conn.Close()
	await("held")
	next, upNext, status := connect(h2, "next")
	if next == nil {
		t.Fatal(status)
	}
	defer next.conn.Close()
	upNext.send(map[string]any{"type": "session.created", "session": map[string]any{"max_response_output_tokens": "inf"}})
	next.expect("session.created")
	next.send(map[string]any{"type": "response.create"})
	upNext.expect("response.create")
	if err = conn.QueryRow(ctx, `SELECT reserved_units FROM gateway_quota_reservations WHERE state='reserved'`).Scan(&reserved); err != nil || reserved != 180800000000 {
		t.Fatalf("new reservation%d err%v", reserved, err)
	}
	upNext.send(rtCreated("policy-next"))
	upNext.send(rtDone("policy-next", "completed", rtUsageBlock(2, 1, 0, 1, 0)))
	upNext.send(map[string]any{"type": "session.updated", "session": map[string]any{}})
	next.expect("response.created")
	next.expect("response.done")
	next.expect("session.updated")
	next.conn.Close()
	await("next")
	get := adminGet(one, "/api/v1/admin/realtime-policy", cookie)
	if get.Code != 200 || get.Header().Get("Cache-Control") != "private, no-store" || !strings.Contains(get.Body.String(), `"applies_to":"new_sessions"`) {
		t.Fatal("safe snapshot")
	}
	before, version := one.config.Load(), one.version.Load()
	if _, err = conn.Exec(ctx, `UPDATE gateway_realtime_policy_override SET body='{"stored-private-canary":true}'::jsonb`); err != nil {
		t.Fatal(err)
	}
	if err = one.RefreshControl(ctx); err == nil || strings.Contains(err.Error(), "stored-private-canary") || one.config.Load() != before || one.version.Load() != version {
		t.Fatal("corrupt snapshot changed current state or leaked")
	}
	raw, _ := json.Marshal(policy)
	if _, err = conn.Exec(ctx, `UPDATE gateway_realtime_policy_override SET body=$1`, raw); err != nil {
		t.Fatal(err)
	}
	off := false
	v, err = db.SetFeatureOverride(ctx, "realtime_management", &off, version, "realtime-policy-off")
	if err != nil {
		t.Fatal(err)
	}
	if err = one.RefreshControl(ctx); err != nil || one.config.Load().Realtime.MaxOutputTokens() != 7777 || adminGet(one, "/api/v1/admin/realtime-policy", cookie).Code != 404 {
		t.Fatal("flagoff baseline/dormant")
	}
	on := true
	if _, err = db.SetFeatureOverride(ctx, "realtime_management", &on, v, "realtime-policy-on"); err != nil {
		t.Fatal(err)
	}
	if err = one.RefreshControl(ctx); err != nil || one.config.Load().Realtime.MaxOutputTokens() != 777 {
		t.Fatal("flag reenable")
	}
	v = one.version.Load()
	if write(one, "DELETE", fmt.Sprintf(`{"version":%d,"realtime":null}`, v), csrf, "invalid-delete").Code != 400 {
		t.Fatal("DELETE accepts extra")
	}
	if got := write(one, "DELETE", fmt.Sprintf(`{"version":%d}`, v), csrf, "policy-revert"); got.Code != 204 {
		t.Fatalf("revert%d %s", got.Code, got.Body)
	}
	if one.config.Load().Realtime.MaxOutputTokens() != 7777 {
		t.Fatal("revert baseline")
	}
	var n int
	if err = conn.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE action='realtime_policy.set'`).Scan(&n); err != nil || n != 1 {
		t.Fatal("CAS audit count")
	}
	if err = conn.QueryRow(ctx, `SELECT count(*) FROM gateway_realtime_sessions`).Scan(&n); err != nil || n != 0 {
		t.Fatal("lease leak")
	}
	for _, role := range []string{"viewer", "operator", "user", "team_admin", "team_viewer", "unknown"} {
		if consolePermissions(role)["realtime:manage"] {
			t.Fatal("nonadminwrite grant")
		}
		if consolePermissions(role)["realtime:read"] != (role == "viewer") {
			t.Fatal("readgrant")
		}
	}
}
