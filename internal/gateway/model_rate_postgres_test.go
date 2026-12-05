package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
)

func TestModelRateGatewayReplicasLegacyConsumptionAndDatabaseStatusPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	t.Setenv("RATE_POLICY_DATABASE_URL", url)
	var providerCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		providerCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer upstream.Close()
	legacy := config.RatePolicy{ID: "legacy", Subject: "key", SubjectID: "test", RPM: 100}
	global := config.RatePolicy{ID: "global", Subject: "model", SubjectID: "public", RequestsPerWindow: 100, Window: "1h"}
	perKey := config.RatePolicy{ID: "per_key", Subject: "key_model", SubjectID: "test", ModelID: "public", RequestsPerWindow: 1, Window: "1d"}
	servers := []*Server{}
	for i := 0; i < 2; i++ {
		s := fixture(t, upstream.URL)
		c := s.base
		c.Storage.DatabaseURLEnv = "RATE_POLICY_DATABASE_URL"
		c.Features["rate_limits"], c.Features["model_rate_limits"], c.Features["key_model_rate_limits"], c.Features["long_window_rate_limits"] = true, true, true, true
		c.RatePolicies = []config.RatePolicy{legacy, global, perKey}
		s.SetStore(db, 0)
		if err := s.RefreshControl(ctx); err != nil {
			t.Fatal(err)
		}
		servers = append(servers, s)
	}
	accepted, denied := 0, 0
	for i := 0; i < 4; i++ {
		got := retryCall(servers[i%2], "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hello"}]}`)
		if got.Code == 200 {
			accepted++
		} else if got.Code == 429 {
			denied++
		} else {
			t.Fatalf("gateway: %d %s", got.Code, got.Body.String())
		}
	}
	// The run is not sensitive to a UTC-day boundary: at most two day windows
	// can occur in this bounded test, and all observed committed histories
	// must equal the actual admitted calls, while early legacy counts all4.
	if accepted < 1 || denied < 1 || int(providerCalls.Load()) != accepted {
		t.Fatal("missing admitted/denied real HTTP witnesses")
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	for _, p := range []config.RatePolicy{legacy, global, perKey} {
		var total int
		if err = conn.QueryRow(ctx, `SELECT coalesce(sum(used),0) FROM gateway_rpm_counters WHERE policy_id=$1`, quotarepo.RateCounterID(p)).Scan(&total); err != nil {
			t.Fatal(err)
		}
		want := accepted
		if p.ID == legacy.ID {
			want = 4
		}
		if total != want {
			t.Fatalf("late denial changed early consumption or partial atomic group: %s total%d want%d", p.ID, total, want)
		}
	}
	status, err := db.CurrentRatePoliciesV2(ctx, []config.RatePolicy{legacy, global, perKey})
	if err != nil || len(status.Items) != 3 {
		t.Fatal("V2 database status", err)
	}
	v1, err := db.CurrentRPM(ctx, []config.RatePolicy{legacy, global, perKey})
	if err != nil || len(v1.Items) != 1 || v1.Items[0].ID != "legacy" {
		t.Fatal("legacy V1 status changed", err)
	}
}

func TestModelRateRealtimeTwoResponsesOneHandshakePostgres(t *testing.T) {
	provider := newRTProvider(t)
	db, url := isolatedPostgresStore(t)
	t.Setenv("RATE_POLICY_RT_DATABASE_URL", url)
	policy := config.RatePolicy{ID: "realtime_model", Subject: "model", SubjectID: "public", RequestsPerWindow: 100, Window: "1d"}
	s, addr := rtTestServer(t, provider, func(s *Server) {
		c := s.config.Load()
		c.Storage.DatabaseURLEnv = "RATE_POLICY_RT_DATABASE_URL"
		c.Features["rate_limits"], c.Features["model_rate_limits"], c.Features["long_window_rate_limits"] = true, true, true
		c.RatePolicies = []config.RatePolicy{policy}
		s.SetStore(db, 0)
	})
	client, upstream, status := rtConnect(t, addr, provider)
	if client == nil {
		t.Fatal("realtime handshake", status)
	}
	upstream.send(map[string]any{"type": "session.created", "session": map[string]any{"max_response_output_tokens": "inf", "input_audio_format": "pcm16"}})
	client.expect("session.created")
	for _, id := range []string{"first", "second"} {
		client.send(map[string]any{"type": "response.create", "event_id": id})
		upstream.expect("response.create")
		upstream.send(rtCreated(id))
		upstream.send(rtDone(id, "completed", rtUsageBlock(1, 0, 0, 1, 0)))
		client.expect("response.created")
		client.expect("response.done")
	}
	client.conn.Close()
	rtSessionsDone(t, s)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var total int
	if err = conn.QueryRow(ctx, `SELECT coalesce(sum(used),0) FROM gateway_rpm_counters WHERE policy_id=$1`, quotarepo.RateCounterID(policy)).Scan(&total); err != nil || total != 2 {
		t.Fatalf("response2 bypassed or handshake doublecharged: %d %v", total, err)
	}
}
