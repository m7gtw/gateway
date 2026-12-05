package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

func TestAlertDigestHTTPRetryRestartAndDisabledPostgres(t *testing.T) {
	receiver := &alertReceiver{}
	digestAttempts := 0
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		receiver.mu.Lock()
		receiver.requests = append(receiver.requests, r.Clone(context.Background()))
		receiver.bodies = append(receiver.bodies, body)
		status := 200
		if r.Header.Get("X-Gateway-Event") == store.AlertDigestEvent {
			digestAttempts++
			if digestAttempts == 1 {
				status = 503
			}
		}
		receiver.mu.Unlock()
		w.WriteHeader(status)
	}))
	defer hook.Close()
	s, db, admin := ownershipFixture(t, "http://localhost:12345/v1")
	csrf := strings.Split(admin, ".")[1]
	t.Setenv("TEST_DIGEST_ENCRYPTION", strings.Repeat("ab", 32))
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Storage.ProviderEncryptionKeyEnv = "TEST_DIGEST_ENCRYPTION"
		c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
		c.Alerting.AllowLoopbackHTTP = true
		for _, flag := range []string{"alert_channels", "alert_channel_management", "alert_digests"} {
			c.Features[flag] = true
		}
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	for _, raw := range []string{`null`, `{"Enabled":true}`, `{"enabled":null}`, `{"enabled":true,"enabled":false}`, `{"interval":null}`} {
		body := fmt.Sprintf(`{"version":%d,"channel":{"id":"finance","name":"Finance","kind":"webhook","events":["quota_budget_threshold"],"digest":%s},"url":%q}`, s.version.Load(), raw, hook.URL)
		if got := adminProviderRequest(s, "PUT", "/api/v1/admin/alert-channels/finance", admin, csrf, body); got.Code != 400 {
			t.Fatal("ambiguous digest API", raw, got.Code)
		}
	}
	body := fmt.Sprintf(`{"version":%d,"channel":{"id":"finance","name":"Finance","kind":"webhook","events":["quota_budget_threshold"],"digest":{"enabled":true,"interval":"1m","max_alerts":100}},"url":%q}`, s.version.Load(), hook.URL)
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/alert-channels/finance", admin, csrf, body); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	s.runAlertDispatch(ctx) // Establish source and digest activation, no history.
	_, err = conn.Exec(ctx, `UPDATE gateway_alert_channel_cursors SET since=clock_timestamp()-interval '2 hours';
UPDATE gateway_alert_digest_cursors SET activated_at=clock_timestamp()-interval '2 minutes',window_start=clock_timestamp()-interval '1 minute',next_due=clock_timestamp()-interval '1 second';
INSERT INTO gateway_quota_alerts(id,policy_id,subject,subject_id,dimension,window_start,threshold,committed_units,budget_units,basis,request_id,trace_id,created_at) VALUES('digest-source','budget','team','finance','usd_month',date_trunc('month',clock_timestamp()),80,80,100,'settlement','source-request','aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',clock_timestamp()-interval '30 seconds');
INSERT INTO gateway_alert_deliveries(channel_id,alert_id,event,created_at) VALUES('finance','digest-source','quota_budget_threshold',clock_timestamp()-interval '30 seconds')`)
	if err != nil {
		t.Fatal(err)
	}
	s.runAlertDispatch(ctx)
	if receiver.count() != 2 {
		t.Fatal("individual and digest delivery", receiver.count())
	}
	var first, second map[string]json.RawMessage
	var firstRequest *http.Request
	receiver.mu.Lock()
	for i, body := range receiver.bodies {
		var payload map[string]json.RawMessage
		if json.Unmarshal(body, &payload) != nil {
			receiver.mu.Unlock()
			t.Fatal("invalid delivery")
		}
		if payload["digest"] != nil {
			if second != nil {
				receiver.mu.Unlock()
				t.Fatal("duplicate summary")
			}
			second = payload
			firstRequest = receiver.requests[i]
		} else {
			if first != nil {
				receiver.mu.Unlock()
				t.Fatal("duplicate individual")
			}
			first = payload
		}
	}
	receiver.mu.Unlock()
	if first["alert"] == nil || second["digest"] == nil || firstRequest == nil {
		t.Fatal("additive payload")
	}

	var originalDigest store.AlertDigest
	if json.Unmarshal(second["digest"], &originalDigest) != nil || originalDigest.AlertCount != 1 || originalDigest.Sources[0].ID != "digest-source" || originalDigest.Sources[0].RequestID != "source-request" {
		t.Fatal("safe source snapshot")
	}
	if strings.Contains(string(second["digest"]), "committed_usd") || strings.Contains(string(second["digest"]), "budget_usd") {
		t.Fatal("financial aggregation leaked")
	}
	if firstRequest.Header.Get("Idempotency-Key") != "finance:"+originalDigest.ID || firstRequest.Header.Get("X-Request-Id") != originalDigest.RequestID {
		t.Fatal("delivery identity")
	}
	trace, _, _, valid := telemetry.ParseTraceparent(firstRequest.Header.Get("traceparent"))
	if !valid || trace != strings.Split(originalDigest.Traceparent, "-")[1] {
		t.Fatal("trace propagation")
	}
	items, err := db.ListAlertDeliveries(ctx, "finance", "", 10, 0)
	if err != nil || len(items) != 2 {
		t.Fatal("history", items, err)
	}
	var attempts int
	var immediate string
	if err = conn.QueryRow(ctx, `SELECT status FROM gateway_alert_deliveries WHERE alert_id='digest-source'`).Scan(&immediate); err != nil || immediate != "delivered" {
		t.Fatal("immediate financial alert lost", immediate, err)
	}
	// Recreate the server over durable state, then explicitly requeue a failed
	// summary while its flag is off: no dispatch/attempt occurs until reenabled.
	c, err := cloneConfig(s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	c.Features["alert_digests"] = false
	restarted := New(c, s.log)
	restarted.SetStore(db, s.version.Load())
	if _, err = conn.Exec(ctx, `UPDATE gateway_alert_deliveries SET status='failed' WHERE event='alert_digest'`); err != nil {
		t.Fatal(err)
	}
	if got := adminProviderRequest(restarted, "POST", "/api/v1/admin/alert-deliveries/finance/"+originalDigest.ID+"/retry", admin, csrf, ""); got.Code != 200 {
		t.Fatal("retry while paused", got.Code, got.Body.String())
	}
	restarted.runAlertDispatch(ctx)
	if receiver.count() != 2 {
		t.Fatal("flag off sent digest")
	}
	if err = conn.QueryRow(ctx, `SELECT attempts FROM gateway_alert_deliveries WHERE alert_id=$1`, originalDigest.ID).Scan(&attempts); err != nil || attempts != 0 {
		t.Fatal("flagoff spent attempt", attempts, err)
	}
	editLiveConfig(restarted, func(cfg *liveConfig) { cfg.Features["alert_digests"] = true })
	editLiveConfig(restarted, func(cfg *liveConfig) { cfg.Alerting.Channels[0].Digest.Enabled = false })
	restarted.runAlertDispatch(ctx)
	if receiver.count() != 2 {
		t.Fatal("channel digest policy ignored")
	}
	editLiveConfig(restarted, func(cfg *liveConfig) { cfg.Alerting.Channels[0].Digest.Enabled = true })
	restarted.runAlertDispatch(ctx)
	if receiver.count() != 3 {
		t.Fatal("resume failed", receiver.count())
	}
	var retried map[string]json.RawMessage
	if json.Unmarshal(receiver.bodies[2], &retried) != nil || string(retried["digest"]) != string(second["digest"]) {
		t.Fatal("retry mutated snapshot")
	}
	resumed := receiver.requests[2]
	if resumed.Header.Get("Idempotency-Key") != firstRequest.Header.Get("Idempotency-Key") || resumed.Header.Get("X-Request-Id") != originalDigest.RequestID {
		t.Fatal("restart changed idempotency")
	}
	resumedTrace, _, _, valid := telemetry.ParseTraceparent(resumed.Header.Get("traceparent"))
	if !valid || resumedTrace != trace {
		t.Fatal("restart lost trace")
	}
	// A later interval/size change cannot rewrite a queued snapshot or its IDs.
	if d, err := db.AlertDigestByID(ctx, originalDigest.ID); err != nil || d.AlertCount != 1 || d.WindowEnd != originalDigest.WindowEnd {
		t.Fatal("immutable store", d, err)
	}
	if got := adminGet(restarted, "/api/v1/admin/alert-deliveries?channel_id=finance", admin); got.Code != 200 || !strings.Contains(got.Body.String(), `"digest":{"id"`) {
		t.Fatal("summary API", got.Code, got.Body.String())
	}
}

func TestAlertDigestSMTPCorrelationHeaders(t *testing.T) {
	smtp := newFakeSMTP(t)
	s := fixture(t, "http://localhost:12345/v1")
	_, port, _ := net.SplitHostPort(smtp.ln.Addr().String())
	t.Setenv("TEST_DIGEST_SMTP", "smtp://127.0.0.1:"+port+"?from=gateway@example.com&to=ops@example.com")
	ch := config.AlertChannel{ID: "mail", Name: "Mail", Kind: "email", URLEnv: "TEST_DIGEST_SMTP", Events: []string{"quota_budget_threshold"}}
	s.base.Alerting.AllowLoopbackHTTP = true
	span := telemetry.NewRoot("")
	span.RequestID = "alert-digest-synthetic"
	ctx := telemetry.ContextWithSpan(context.Background(), span)
	digest := store.AlertDigest{AlertDigestSummary: store.AlertDigestSummary{ID: "adig_synthetic", AlertCount: 1, GroupType: "source_event", GroupID: "event-synthetic"}, RequestID: span.RequestID, Traceparent: span.Traceparent()}
	if got := s.sendAlert(ctx, s.config.Load(), ch, alertPayload{Event: store.AlertDigestEvent, DeliveryID: "mail:adig_synthetic", Digest: &digest}); !got.Delivered {
		t.Fatal(got)
	}
	smtp.mu.Lock()
	message := smtp.messages[0]
	smtp.mu.Unlock()
	for _, expected := range []string{"X-Request-Id: " + span.RequestID, "traceparent: " + span.Traceparent(), "X-Gateway-Event: alert_digest", "X-Gateway-Delivery: mail:adig_synthetic", "Individual alerts remain available"} {
		if !strings.Contains(message, expected) {
			t.Fatal("SMTP correlation missing", expected)
		}
	}
}
