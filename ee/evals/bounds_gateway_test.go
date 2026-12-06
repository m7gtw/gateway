package evals

import (
	"context"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
)

// Whether a request is captured for evaluation (capturePolicy) is read on
// the request path, before the provider call: the read of the policies had
// a fixed 2 s and now follows storage.database.admission_timeout
// (AdmissionStepContext, its own 2 s or the configured bound, the larger).
// With the policies held 2.6 s, the fixture's generous admission_timeout
// (30 s) admits the read and the team's policy applies; the fixed 2 s lost
// it, and the request went uncaptured.
func TestEvalsStepsFollowTheDatabaseBoundsPostgres(t *testing.T) {
	s, db, _ := ownershipFixture(t, "http://127.0.0.1:1")
	m := moduleOf(s)
	if _, err := db.PutCapturePolicy(context.Background(), store.CapturePolicy{TeamID: "platform", Enabled: true, SampleRate: 1, Models: []string{}, RetentionDays: 7, UpdatedBy: "console:admin"}, "req_policy"); err != nil {
		t.Fatal(err)
	}
	released := gatewaytest.HoldTables(t, 2600*time.Millisecond, "gateway_eval_capture_policies")
	start := time.Now()
	policy, ok := m.capturePolicy(t.Context(), "platform")
	took := time.Since(start)
	<-released
	if !ok || policy.TeamID != "platform" || policy.RetentionDays != 7 {
		t.Fatal("the capture policies held 2.6 s under a 30 s admission_timeout", ok, policy, took)
	}
	if took < 2*time.Second {
		t.Fatal("the read did not wait for the held policies", took)
	}
}
