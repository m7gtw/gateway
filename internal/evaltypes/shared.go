package evaltypes

import (
	"context"
	"errors"
)

// CopyReadError marks a failed read of the analytics store copy.
type CopyReadError struct{ Err error }

func (e *CopyReadError) Error() string { return "analytics store copy read: " + e.Err.Error() }
func (e *CopyReadError) Unwrap() error { return e.Err }

// The errors the core and the evaluation module both name: the core maps
// them to an answer, the module returns and tests them.
var (
	ErrNoStorage             = errors.New("no database configured")
	ErrNoAnalyticsStore      = errors.New("analytics store unavailable")
	ErrWorkInterrupted       = errors.New("work interrupted; it stays resumable")
	ErrGuardrailTextTooLarge = errors.New("text exceeds what the guardrail checks")
)

// judgeCallKey marks the context of a judge's model calls; judgeRunKey
// carries the judge run a context belongs to.
type (
	judgeCallKey struct{}
	judgeRunKey  struct{}
)

// WithJudgeCall marks ctx as a judge's model call.
func WithJudgeCall(ctx context.Context) context.Context {
	return context.WithValue(ctx, judgeCallKey{}, true)
}

// JudgeCall reports whether ctx is a judge's model call.
func JudgeCall(ctx context.Context) bool {
	v, _ := ctx.Value(judgeCallKey{}).(bool)
	return v
}

// WithJudgeRun puts a judge run (the module's own value, never nil) on ctx.
func WithJudgeRun(ctx context.Context, run any) context.Context {
	return context.WithValue(ctx, judgeRunKey{}, run)
}

// JudgeRun is the judge run of ctx, nil outside one.
func JudgeRun(ctx context.Context) any { return ctx.Value(judgeRunKey{}) }
