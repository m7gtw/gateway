package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// crashQueueJob leaves one due job of a queue claimed by a worker that then
// died: its lease has run out and nobody renews it.
func crashQueueJob(t *testing.T, s *Server, queue string) {
	t.Helper()
	ctx := context.Background()
	jobs, err := s.store.ClaimQueueJobs(ctx, queue, "replica-that-crashed", time.Minute, 1)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("claim: %v %d", err, len(jobs))
	}
	if _, err := queueConn(t).Exec(ctx, `UPDATE gateway_queue_jobs SET lease_until=now()-interval '1 second' WHERE id=$1`, jobs[0].ID); err != nil {
		t.Fatal(err)
	}
}

func queueRow(t *testing.T, queue string) (state string, attempts int, count int) {
	t.Helper()
	ctx := context.Background()
	conn := queueConn(t)
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_queue_jobs WHERE queue=$1`, queue).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count > 0 {
		if err := conn.QueryRow(ctx, `SELECT status,attempts FROM gateway_queue_jobs WHERE queue=$1 ORDER BY enqueued_at DESC LIMIT 1`, queue).Scan(&state, &attempts); err != nil {
			t.Fatal(err)
		}
	}
	return
}

// fx_refresh: one fetch per slot for the deployment, a crashed worker's job
// is fetched once by another replica, and the flag off keeps the old loop.
func TestQueueFXRefreshOncePerSlotPostgres(t *testing.T) {
	s, _, _ := ownershipFixture(t, "http://127.0.0.1:9/v1")
	data, err := os.ReadFile("testdata/ecb-eurofxref-daily-2026-11-17.xml")
	if err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	ecb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write(data)
	}))
	defer ecb.Close()
	s.fx.sourceURL, s.catalogClient = ecb.URL, ecb.Client()
	editLiveConfig(s, func(c *config.Config) { c.Features["fx_display"] = true })
	ctx := context.Background()
	// Flag off: each refresh fetches, nothing is queued.
	s.refreshFXRates(ctx)
	if _, _, n := queueRow(t, fxRefreshQueue); hits.Load() != 1 || n != 0 {
		t.Fatalf("flag off: hits %d jobs %d", hits.Load(), n)
	}
	editLiveConfig(s, func(c *config.Config) {
		c.Features["durable_queues"] = true
		c.DurableQueues.FXRefresh = config.QueueProfile{MaxAttempts: 3, BackoffBaseSeconds: 1, BackoffMaxSeconds: 1, VisibilityTimeoutSeconds: 10, HeartbeatSeconds: 1, JobTimeoutSeconds: 5}
	})
	// Three replicas' timers in the same slot admit one job.
	for range 3 {
		s.refreshFXRates(ctx)
	}
	if state, _, n := queueRow(t, fxRefreshQueue); n != 1 || state != "ready" || hits.Load() != 1 {
		t.Fatalf("queued: state %s jobs %d hits %d", state, n, hits.Load())
	}
	// The worker that took it crashed; another replica recovers it once.
	crashQueueJob(t, s, fxRefreshQueue)
	runQueuesOnce(t, s)
	runQueuesOnce(t, s)
	state, attempts, _ := queueRow(t, fxRefreshQueue)
	if state != "done" || attempts != 2 || hits.Load() != 2 {
		t.Fatalf("recovered: state %s attempts %d hits %d", state, attempts, hits.Load())
	}
	stored, ok, err := s.store.LatestFXRates(ctx, ecbSource)
	if err != nil || !ok || stored.RateDate != "2026-11-17" {
		t.Fatalf("stored %+v %v %v", stored, ok, err)
	}
	// The same slot is not fetched again.
	s.refreshFXRates(ctx)
	runQueuesOnce(t, s)
	if hits.Load() != 2 {
		t.Fatalf("slot fetched twice: %d", hits.Load())
	}
}

// alert_delivery: a delivery the outbox gave up on is queued, retried and
// dead-lettered, reprocessed, and delivered once after a worker crash.
func TestQueueAlertDeliveryAfterOutboxPostgres(t *testing.T) {
	receiver := &alertReceiver{}
	hook := httptest.NewServer(receiver)
	defer hook.Close()
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:9/v1")
	csrf := strings.Split(admin, ".")[1]
	t.Setenv("TEST_ALERT_KEY", strings.Repeat("ab", 32))
	t.Setenv("TEST_QUEUE_ALERT_URL", hook.URL+"/hook")
	channel := config.AlertChannel{ID: "ops", Name: "Ops", Kind: "slack", URLEnv: "TEST_QUEUE_ALERT_URL", Events: []string{"quota_budget_threshold"}}
	editLiveConfig(s, func(c *config.Config) {
		c.Storage.ProviderEncryptionKeyEnv = "TEST_ALERT_KEY"
		c.Alerting = config.AlertingConfig{AllowLoopbackHTTP: true, Channels: []config.AlertChannel{channel}}
		c.Features["alert_channels"] = true
	})
	ctx := context.Background()
	conn := queueConn(t)
	threshold := 0
	newDelivery := func() store.AlertDelivery {
		t.Helper()
		var id string
		threshold++
		if err := conn.QueryRow(ctx, `INSERT INTO gateway_quota_alerts(policy_id,subject,subject_id,dimension,window_start,threshold,committed_units,budget_units,basis,request_id,trace_id) VALUES('team-budget','team','platform','budget_day',date_trunc('day',now()),$1,800000000000,1000000000000,'settlement','req-q','trace-q') RETURNING id`, threshold).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, `INSERT INTO gateway_alert_deliveries(channel_id,alert_id,event,attempts) VALUES('ops',$1,'quota_budget_threshold',$2)`, id, store.MaxAlertAttempts); err != nil {
			t.Fatal(err)
		}
		return store.AlertDelivery{ChannelID: "ops", AlertID: id, Event: "quota_budget_threshold", Attempts: store.MaxAlertAttempts}
	}
	outbox := func(id string) string {
		var status string
		if err := conn.QueryRow(ctx, `SELECT status FROM gateway_alert_deliveries WHERE channel_id='ops' AND alert_id=$1`, id).Scan(&status); err != nil {
			t.Fatal(err)
		}
		return status
	}
	// Flag off: the last failed attempt stays failed and nothing is queued.
	first := newDelivery()
	receiver.statuses = []int{503}
	s.deliverAlert(ctx, s.config.Load(), channel, first)
	if _, _, n := queueRow(t, alertDeliveryQueue); outbox(first.AlertID) != "failed" || n != 0 {
		t.Fatalf("flag off: %s jobs %d", outbox(first.AlertID), n)
	}
	editLiveConfig(s, func(c *config.Config) {
		c.Features["durable_queues"] = true
		c.DurableQueues.AlertDelivery = config.QueueProfile{MaxAttempts: 2, BackoffBaseSeconds: 1, BackoffMaxSeconds: 1, VisibilityTimeoutSeconds: 10, HeartbeatSeconds: 1, JobTimeoutSeconds: 5}
	})
	// A permanent refusal (404) is not queued: it would fail the same way.
	refused := newDelivery()
	receiver.statuses = []int{404}
	s.deliverAlert(ctx, s.config.Load(), channel, refused)
	if _, _, n := queueRow(t, alertDeliveryQueue); n != 0 {
		t.Fatalf("permanent failure queued: %d", n)
	}
	// A failure that may heal is queued once the outbox gives up.
	second := newDelivery()
	receiver.statuses = []int{503}
	s.deliverAlert(ctx, s.config.Load(), channel, second)
	if state, _, n := queueRow(t, alertDeliveryQueue); outbox(second.AlertID) != "failed" || n != 1 || state != "ready" {
		t.Fatalf("queued: outbox %s state %s jobs %d", outbox(second.AlertID), state, n)
	}
	// Still failing: two attempts, then a dead letter in Durable queues.
	receiver.statuses = []int{503, 503}
	runQueuesOnce(t, s)
	time.Sleep(1100 * time.Millisecond)
	runQueuesOnce(t, s)
	got := adminGet(s, "/api/v1/admin/queues/alert_delivery/dead-letters", admin)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"subject":"ops"`) || strings.Contains(got.Body.String(), hook.URL) {
		t.Fatalf("dead letters: %d %s", got.Code, got.Body.String())
	}
	state, _, _ := queueRow(t, alertDeliveryQueue)
	if state != "dead" {
		t.Fatalf("state %s", state)
	}
	// Reprocess: the worker that takes it crashes; another one delivers
	// it once and the outbox row records the delivery.
	var job string
	if err := conn.QueryRow(ctx, `SELECT id FROM gateway_queue_jobs WHERE queue=$1`, alertDeliveryQueue).Scan(&job); err != nil {
		t.Fatal(err)
	}
	if w := adminProviderRequest(s, "POST", "/api/v1/admin/queues/alert_delivery/dead-letters/"+job+"/reprocess", admin, csrf, ""); w.Code != 200 {
		t.Fatalf("reprocess: %d %s", w.Code, w.Body.String())
	}
	crashQueueJob(t, s, alertDeliveryQueue)
	before := receiver.count()
	receiver.statuses = nil
	runQueuesOnce(t, s)
	runQueuesOnce(t, s)
	if state, _, _ := queueRow(t, alertDeliveryQueue); state != "done" || receiver.count() != before+1 || outbox(second.AlertID) != "delivered" {
		t.Fatalf("after crash: state %s sends %d outbox %s", state, receiver.count()-before, outbox(second.AlertID))
	}
	// A delivery retried by hand while its job waits is not sent by the job.
	manual := newDelivery()
	receiver.statuses = []int{503}
	s.deliverAlert(ctx, s.config.Load(), channel, manual)
	if err := s.store.RetryAlertDelivery(ctx, "ops", manual.AlertID, "req-manual"); err != nil {
		t.Fatal(err)
	}
	before = receiver.count()
	runQueuesOnce(t, s)
	var manualState string
	if err := conn.QueryRow(ctx, `SELECT status FROM gateway_queue_jobs WHERE queue=$1 AND idempotency_key=$2`, alertDeliveryQueue, "alert:ops:"+manual.AlertID).Scan(&manualState); err != nil || manualState != "done" || receiver.count() != before || outbox(manual.AlertID) != "pending" {
		t.Fatalf("manual retry raced: job %s sends %d outbox %s %v", manualState, receiver.count()-before, outbox(manual.AlertID), err)
	}
	// A removed channel dead-letters its job at once.
	third := newDelivery()
	receiver.statuses = []int{503}
	s.deliverAlert(ctx, s.config.Load(), channel, third)
	editLiveConfig(s, func(c *config.Config) { c.Alerting.Channels[0].Disabled = true })
	runQueuesOnce(t, s)
	var class string
	if err := conn.QueryRow(ctx, `SELECT coalesce(last_error_class,'') FROM gateway_queue_jobs WHERE queue=$1 AND status='dead'`, alertDeliveryQueue).Scan(&class); err != nil || class != "destination_removed" {
		t.Fatalf("removed channel: %q %v", class, err)
	}
}
