package evaluationmetrics

import (
	"context"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
)

// Reading the evaluator or score config behind a newly written result
// (evaluationMetaOf) is a background step: it had a fixed 2 s and now
// follows storage.database.background_timeout (BackgroundStoreContext).
// With the score configs held 2.6 s, the fixture's generous
// background_timeout (30 s) admits the read and the result is counted with
// its declared range; the fixed 2 s left it without one.
func TestEvaluationMetricsStepsFollowTheDatabaseBoundsPostgres(t *testing.T) {
	s, db, _ := gatewaytest.OwnershipFixture(t, gateway.New, "http://127.0.0.1:1")
	m := &module{h: gatewaytest.Host(s).(eehooks.EvaluationMetricsHost)}
	low, high := 1.0, 5.0
	if _, err := db.CreateScoreConfig(context.Background(), store.EvalScoreConfig{ID: "sc_helpfulness", TeamID: "platform", Name: "helpfulness", DataType: "numeric", Min: &low, Max: &high}, "console:admin", "req_config"); err != nil {
		t.Fatal(err)
	}
	released := gatewaytest.HoldTables(t, 2600*time.Millisecond, "gateway_eval_score_configs")
	start := time.Now()
	meta := m.evaluationMetaOf(t.Context(), store.EvalScore{TeamID: "platform", Name: "helpfulness"})
	took := time.Since(start)
	<-released
	if meta.min == nil || *meta.min != low || meta.max == nil || *meta.max != high {
		t.Fatal("the score config held 2.6 s under a 30 s background_timeout", meta, took)
	}
	if took < 2*time.Second {
		t.Fatal("the read did not wait for the held score configs", took)
	}
}
