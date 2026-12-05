package config

import (
	"fmt"
	"time"
)

// Defaults and bounds of the evaluation block.
const (
	EvaluationDefaultTraceIdle         = 3 * time.Minute
	EvaluationMinIdle                  = 5 * time.Second
	EvaluationMaxIdle                  = 24 * time.Hour
	EvaluationDefaultSessionIdle       = 30 * time.Minute
	EvaluationDefaultSpanDelay         = 5 * time.Second
	EvaluationMaxSpanDelay             = 5 * time.Minute
	EvaluationDefaultWorkerConcurrency = 4
	EvaluationMaxWorkerConcurrency     = 64
	EvaluationDefaultTestMaxTargets    = 10
	EvaluationMaxTestMaxTargets        = 50
	EvaluationDefaultMaxVariableBytes  = 64 << 10
	EvaluationMinMaxVariableBytes      = 1 << 10
	EvaluationMaxMaxVariableBytes      = 1 << 20
	EvaluationDefaultJobRetentionDays  = 30
	EvaluationMaxJobRetentionDays      = 365
)

func evaluationDuration(raw string, fallback time.Duration) time.Duration {
	if raw == "" {
		return fallback
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return fallback
	}
	return d
}

// TraceIdleWindow is the effective wait of a trace evaluator.
func (c EvaluationConfig) TraceIdleWindow() time.Duration {
	return evaluationDuration(c.TraceIdle, EvaluationDefaultTraceIdle)
}

// SessionIdleWindow is the effective wait of a session evaluator.
func (c EvaluationConfig) SessionIdleWindow() time.Duration {
	return evaluationDuration(c.SessionIdle, EvaluationDefaultSessionIdle)
}

// SpanDelayWindow is the effective wait of a span evaluator.
func (c EvaluationConfig) SpanDelayWindow() time.Duration {
	return evaluationDuration(c.SpanDelay, EvaluationDefaultSpanDelay)
}

// Concurrency is the effective number of simultaneous judge runs.
func (c EvaluationConfig) Concurrency() int {
	if c.WorkerConcurrency == 0 {
		return EvaluationDefaultWorkerConcurrency
	}
	return c.WorkerConcurrency
}

// TestTargets is the effective bound of an automatic test.
func (c EvaluationConfig) TestTargets() int {
	if c.TestMaxTargets == 0 {
		return EvaluationDefaultTestMaxTargets
	}
	return c.TestMaxTargets
}

// VariableBytes is the effective bound of one variable's value.
func (c EvaluationConfig) VariableBytes() int {
	if c.MaxVariableBytes == 0 {
		return EvaluationDefaultMaxVariableBytes
	}
	return c.MaxVariableBytes
}

// JobRetention is how long finished jobs are kept.
func (c EvaluationConfig) JobRetention() time.Duration {
	days := c.JobRetentionDays
	if days == 0 {
		days = EvaluationDefaultJobRetentionDays
	}
	return time.Duration(days) * 24 * time.Hour
}

// Validate checks the evaluation block.
func (c EvaluationConfig) Validate() error {
	window := func(name, raw string, lo, hi time.Duration) error {
		if raw == "" {
			return nil
		}
		d, err := time.ParseDuration(raw)
		if err != nil || d < lo || d > hi {
			return fmt.Errorf("evaluation.%s must be a duration from %s to %s", name, lo, hi)
		}
		return nil
	}
	if err := window("trace_idle", c.TraceIdle, EvaluationMinIdle, EvaluationMaxIdle); err != nil {
		return err
	}
	if err := window("session_idle", c.SessionIdle, EvaluationMinIdle, EvaluationMaxIdle); err != nil {
		return err
	}
	if err := window("span_delay", c.SpanDelay, 0, EvaluationMaxSpanDelay); err != nil {
		return err
	}
	if n := c.WorkerConcurrency; n != 0 && (n < 1 || n > EvaluationMaxWorkerConcurrency) {
		return fmt.Errorf("evaluation.worker_concurrency must be 1 to %d", EvaluationMaxWorkerConcurrency)
	}
	if n := c.TestMaxTargets; n != 0 && (n < 1 || n > EvaluationMaxTestMaxTargets) {
		return fmt.Errorf("evaluation.test_max_targets must be 1 to %d", EvaluationMaxTestMaxTargets)
	}
	if n := c.MaxVariableBytes; n != 0 && (n < EvaluationMinMaxVariableBytes || n > EvaluationMaxMaxVariableBytes) {
		return fmt.Errorf("evaluation.max_variable_bytes must be %d to %d", EvaluationMinMaxVariableBytes, EvaluationMaxMaxVariableBytes)
	}
	if n := c.JobRetentionDays; n != 0 && (n < 1 || n > EvaluationMaxJobRetentionDays) {
		return fmt.Errorf("evaluation.job_retention_days must be 1 to %d", EvaluationMaxJobRetentionDays)
	}
	if n := c.MaxRunTargets; n != 0 && (n < 1 || n > EvaluationMaxMaxRunTargets) {
		return fmt.Errorf("evaluation.max_run_targets must be 1 to %d", EvaluationMaxMaxRunTargets)
	}
	if err := validateDeclaredEvaluators(c.Evaluators); err != nil {
		return err
	}
	return c.Code.Validate()
}
