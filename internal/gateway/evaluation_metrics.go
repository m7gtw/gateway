package gateway

import (
	"context"
	"io"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

// Evaluation metrics (flag evaluation_metrics, operator): the
// series of internal/telemetry/evaluation_metrics.go, counted and rendered
// by ee/evaluationmetrics. The core keeps the flag, which the
// analytics query and the dashboards read too, and the two places the
// series are fed and written from.

// observeResult counts a newly written result in the evaluation series.
func (s *Server) observeResult(ctx context.Context, r store.EvalScore) {
	if eehooks.ObserveEvaluationResult != nil {
		eehooks.ObserveEvaluationResult(ctx, serverHost{s}, r)
	}
}

// writeEvaluationMetrics renders the evaluation series.
func (s *Server) writeEvaluationMetrics(ctx context.Context, w io.Writer, c *config.Config) {
	if eehooks.WriteEvaluationMetrics != nil {
		eehooks.WriteEvaluationMetrics(ctx, serverHost{s}, w, c)
	}
}
