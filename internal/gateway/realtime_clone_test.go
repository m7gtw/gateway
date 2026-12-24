package gateway

import (
	"context"
	"encoding/json"
	"github.com/jackc/pgx/v5"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestRealtimeBootClonePreservesLimitsAndMapOwnership(t *testing.T) {
	for _, shape := range []string{"populated", "nil", "empty", "defaults"} {
		t.Run(shape, func(t *testing.T) {
			source := config.Config{Realtime: config.RealtimeConfig{MaxSession: "7m", MaxSessionsPerKey: 3, KeySessionLimits: map[string]int{"test": 1}, DefaultMaxOutputTokens: 7777}}
			if shape == "nil" {
				source.Realtime.KeySessionLimits = nil
			}
			if shape == "empty" {
				source.Realtime.KeySessionLimits = map[string]int{}
			}
			if shape == "defaults" {
				source.Realtime = config.RealtimeConfig{}
			}
			clone, err := cloneConfig(&source)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(source.Realtime, clone.Realtime) {
				t.Fatal("Realtime values or nil/empty shape lost")
			}
			if shape == "defaults" {
				if clone.Realtime.SessionCeiling() != 30*time.Minute || clone.Realtime.SessionLimit("test") != 100 || clone.Realtime.MaxOutputTokens() != 4096 {
					t.Fatal("default resolution changed")
				}
				return
			}
			if clone.Realtime.SessionCeiling() != 7*time.Minute || clone.Realtime.SessionLimit("unbound") != 3 || clone.Realtime.MaxOutputTokens() != 7777 {
				t.Fatal("effective boot settings changed")
			}
			if source.Realtime.KeySessionLimits != nil {
				clone.Realtime.KeySessionLimits["clone-only"] = 5
				if _, ok := source.Realtime.KeySessionLimits["clone-only"]; ok {
					t.Error("clone map mutates source")
				}
				source.Realtime.KeySessionLimits["source-only"] = 9
				if _, ok := clone.Realtime.KeySessionLimits["source-only"]; ok {
					t.Error("source map mutates clone")
				}
			}
			raw, err := json.Marshal(clone)
			if err != nil {
				t.Fatal(err)
			}
			var object map[string]json.RawMessage
			if err := json.Unmarshal(raw, &object); err != nil {
				t.Fatal(err)
			}
			if _, ok := object["Realtime"]; ok {
				t.Fatal("private Realtime block serialized")
			}
			if _, ok := object["realtime"]; ok {
				t.Fatal("private Realtime block serialized")
			}
		})
	}
}

// Exercise the real PG lease and response ledger while a live WS crosses
// unrelated control-plane edits. Provider acknowledgements are barriers, not
// elapsed-time assertions: receiving a later provider event proves settlement
// of the preceding response.done completed on that same relay loop.
func TestRealtimeBootLimitsSurviveControlMutationsPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	db, dsn := isolatedPostgresStore(t)
	provider := newRTProvider(t)
	s, cookie := adminFixture(t)
	t.Setenv("REALTIME_CLONE_DB", dsn)
	s.base.Storage.DatabaseURLEnv = "REALTIME_CLONE_DB"
	c := s.base
	c.Features["realtime"], c.Features["feature_management"], c.Features["admin_model_editor"] = true, true, true
	c.Features["budget_limits"], c.Features["durable_usage"] = true, true
	c.Providers[0].BaseURL = provider.url + "/v1"
	c.Providers[0].ID = "openai_rt"
	c.Models[0].Targets[0].Provider = "openai_rt"
	addTestTextPrices(c, "openai_rt", c.Models[0].Targets[0].Model)
	c.Models[0].Capabilities = []string{"chat", "realtime"}
	c.Realtime = config.RealtimeConfig{MaxSession: "7m", MaxSessionsPerKey: 3, KeySessionLimits: map[string]int{"test": 1}, DefaultMaxOutputTokens: 7777}
	c.Telemetry = (config.Telemetry{}).Capture(true, true, func(string) string { return "http://127.0.0.1:54321/private-boot" })
	c.StreamClocksOverride = &config.StreamTimeouts{Idle: "0s", MaxDuration: "17m"}
	c.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{rtBudget("1")}, Rates: []config.QuotaRate{rtRate(c)}}
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	assertBoot := func() {
		t.Helper()
		live := s.config.Load()
		if !reflect.DeepEqual(live.Realtime, c.Realtime) || !reflect.DeepEqual(live.Telemetry, c.Telemetry) || !reflect.DeepEqual(live.StreamClocksOverride, c.StreamClocksOverride) {
			t.Fatal("boot snapshot changed during refresh/mutation")
		}
		if live.Realtime.SessionLimit("test") != 1 || live.Realtime.SessionLimit("other") != 3 {
			t.Fatal("effective per-key/global limits changed")
		}
	}
	assertBoot()
	completed := make(chan string, 16)
	handler := s.Handler()
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r)
		if r.URL.Path == "/v1/realtime" {
			completed <- r.URL.Query().Get("probe")
		}
	}))
	defer gateway.Close()
	addr := strings.TrimPrefix(gateway.URL, "http://")
	done := func(id string) {
		t.Helper()
		select {
		case got := <-completed:
			if got != id {
				t.Fatalf("completion %q want %q", got, id)
			}
		case <-ctx.Done():
			t.Fatal("realtime handler did not finish")
		}
	}
	connect := func(id, token string) (*rtPeer, *rtPeer, string) {
		t.Helper()
		conn, br, status := dialRealtime(t, addr, "/v1/realtime?model=public&probe="+id, token)
		if !strings.Contains(status, "101") {
			conn.Close()
			return nil, nil, status
		}
		_ = conn.SetDeadline(time.Time{})
		return newRTPeer(t, conn, br, true), provider.accept(t), status
	}
	csrf := strings.Split(cookie, ".")[1]
	feature := func(id string, value bool) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"version": s.version.Load(), "enabled": value})
		response := adminProviderRequest(s, "PUT", "/api/v1/admin/features/"+id, cookie, csrf, string(body))
		if response.Code != 200 {
			t.Fatalf("feature update %d %s", response.Code, response.Body.String())
		}
		assertBoot()
	}
	client, upstream, status := connect("held", testToken)
	if client == nil {
		t.Fatal(status)
	}
	defer client.conn.Close()
	if denied, _, status := connect("denied-before", testToken); denied != nil || !strings.Contains(status, "429") {
		t.Fatalf("pre-edit key limit %s", status)
	}
	done("denied-before")
	feature("request_timing", true)
	model := s.config.Load().Models[0]
	model.RequestTimeout = "9s"
	body, _ := json.Marshal(map[string]any{"version": s.version.Load(), "model": model})
	response := adminProviderRequest(s, "PUT", "/api/v1/admin/models/public", cookie, csrf, string(body))
	if response.Code != 200 {
		t.Fatalf("model update %d %s", response.Code, response.Body.String())
	}
	assertBoot()
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	assertBoot()
	if denied, _, status := connect("denied-after", testToken); denied != nil || !strings.Contains(status, "429") {
		t.Fatalf("post-edit key limit %s", status)
	}
	done("denied-after")
	if denied, _, status := connect("unauthorized", "invalid-client-key"); denied != nil || !strings.Contains(status, "401") {
		t.Fatalf("authorization changed %s", status)
	}
	done("unauthorized")
	if len(provider.conns) != 0 {
		t.Fatal("refused session reached provider")
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	upstream.send(map[string]any{"type": "session.created", "session": map[string]any{"max_response_output_tokens": "inf"}})
	client.expect("session.created")
	client.send(map[string]any{"type": "response.create", "event_id": "clone-response"})
	upstream.expect("response.create")
	var reserved int64
	if err := conn.QueryRow(ctx, `SELECT reserved_units FROM gateway_quota_reservations`).Scan(&reserved); err != nil {
		t.Fatal(err)
	}
	if reserved != 628_800_000_000 {
		t.Fatalf("output default not preserved in actual reservation: %d", reserved)
	}
	upstream.send(rtCreated("clone-r1"))
	upstream.send(rtDone("clone-r1", "completed", rtUsageBlock(2, 1, 0, 1, 0)))
	upstream.send(map[string]any{"type": "session.updated", "session": map[string]any{}})
	client.expect("response.created")
	client.expect("response.done")
	client.expect("session.updated")
	var state string
	var actual int64
	if err := conn.QueryRow(ctx, `SELECT state,actual_units FROM gateway_quota_reservations`).Scan(&state, &actual); err != nil {
		t.Fatal(err)
	}
	if state != "settled" || actual != 56_000_000 {
		t.Fatalf("response settlement %s/%d", state, actual)
	}
	var proof bool
	if err := conn.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_durable_usage d JOIN gateway_usage_events e ON e.request_id=d.request_id AND e.trace_id=d.trace_id WHERE d.state='completed' AND e.status=200 AND e.input_tokens=3 AND e.output_tokens=1)`).Scan(&proof); err != nil {
		t.Fatal(err)
	}
	if !proof {
		t.Fatal("durable usage/ledger correlation lost")
	}
	client.conn.Close()
	done("held")
	var leases int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_realtime_sessions`).Scan(&leases); err != nil {
		t.Fatal(err)
	}
	if leases != 0 {
		t.Fatal("session lease leaked after completion")
	}
	feature("realtime", false)
	if denied, _, status := connect("disabled", testToken); denied != nil || !strings.Contains(status, "404") {
		t.Fatalf("flagOFF bypassed %s", status)
	}
	done("disabled")
	if len(provider.conns) != 0 {
		t.Fatal("disabled session reached provider")
	}
	feature("realtime", true)
	next, _, status := connect("next", testToken)
	if next == nil {
		t.Fatal(status)
	}
	next.conn.Close()
	done("next")
	assertBoot()
}
