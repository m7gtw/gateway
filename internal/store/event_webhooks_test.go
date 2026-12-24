package store

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestEventWebhookProjectionAndDestinationFencingPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	endpoint, err := s.SaveEventWebhook(ctx, EventWebhookEndpoint{
		ID: "ops", Events: slices.Clone(config.EventWebhookEvents), Enabled: true, Source: "console",
		URLOrigin: "https://receiver.example", URLCipher: []byte{1}, SecretCipher: []byte{2},
	}, "create", "create-test-endpoint")
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.pool.Exec(ctx, `
INSERT INTO gateway_identity_audit(occurred_at,action,target_id,actor,request_id) VALUES
 (clock_timestamp(),'key.create','key-one','actor','created-correlated'),
 (clock_timestamp(),'key.revoke','key-two','actor','revoked-correlated'),
 (clock_timestamp(),'key.delete','ignored','actor','deleted');
INSERT INTO gateway_alert_events(event,subject,detail) VALUES
 ('webhook_key_expired','key-three','{"team":"team-one","expires_at":"2026-12-15T12:00:00Z","private":"omitted"}'),
 ('webhook_provider_circuit','backend/model','{"state":"firing","replica":"first","private":"omitted"}'),
 ('webhook_provider_circuit','backend/model','{"state":"resolved","replica":"first"}'),
 ('model_not_listed','alias','{"provider":"backend","model":"model","private":"omitted"}'),
 ('request_failed','ignored','{}');
INSERT INTO gateway_quota_alerts(policy_id,subject,subject_id,dimension,window_start,threshold,committed_units,budget_units,basis,request_id,trace_id)
 VALUES('policy','team','team-one','spend',clock_timestamp(),80,80,100,'settlement','budget-correlated','');
INSERT INTO gateway_alerts(rule_id,rule_name,scope,title,detail,severity)
 VALUES('traffic','Traffic','global','Alert','{"private":"omitted"}','warning')`)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := s.QueueEventWebhookSources(ctx, endpoint); err != nil {
			t.Fatal(err)
		}
	}
	deliveries, err := s.ListEventWebhookDeliveries(ctx, "ops", "", "pending", 20, 0)
	if err != nil || len(deliveries) != len(config.EventWebhookEvents) {
		t.Fatalf("deliveries = %d, err = %v", len(deliveries), err)
	}
	seen := make(map[string]bool)
	for _, delivery := range deliveries {
		if seen[delivery.Event] {
			t.Fatalf("duplicate projection for %s", delivery.Event)
		}
		seen[delivery.Event] = true
		event, err := s.EventWebhookSource(ctx, delivery.AlertID)
		if err != nil || event.CreatedAt.IsZero() || len(event.Data) == 0 {
			t.Fatalf("missing snapshot for %s: %v", delivery.Event, err)
		}
		if _, found := event.Data["private"]; found {
			t.Fatalf("source detail escaped its allowlist for %s", delivery.Event)
		}
	}
	// An old worker cannot finish a delivery after a new URL invalidates it.
	claimed, err := s.ClaimEventWebhookDeliveries(ctx, []string{"ops"}, 1, time.Minute)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim = %v, err = %v", claimed, err)
	}
	endpoint.URLOrigin, endpoint.URLCipher = "https://replacement.example", []byte{3}
	if _, err := s.SaveEventWebhook(ctx, endpoint, "update", "change-destination"); err != nil {
		t.Fatal(err)
	}
	original := claimed[0]
	if _, err := s.EventWebhookAttemptEndpoint(ctx, original); !errors.Is(err, ErrEventWebhookMissing) {
		t.Fatal("old claim acquired the new destination", err)
	}
	if err := s.FinishEventWebhookDelivery(ctx, original, true, false, 200, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.RetryEventWebhook(ctx, "ops", original.AlertID, "retry-old-destination"); !errors.Is(err, ErrAlertDeliveryNotFound) {
		t.Fatal("old delivery can be retried to a replacement URL", err)
	}
	deliveries, err = s.ListEventWebhookDeliveries(ctx, "ops", "", "failed", 20, 0)
	if err != nil || len(deliveries) != len(config.EventWebhookEvents) {
		t.Fatalf("cancelled deliveries = %d, err = %v", len(deliveries), err)
	}
	ordinary, err := s.ListAlertDeliveries(ctx, "", "", 20, 0)
	if err != nil || len(ordinary) != 0 {
		t.Fatalf("event webhook rows escaped to ordinary alerts: %d, %v", len(ordinary), err)
	}
}
