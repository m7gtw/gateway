package gateway

import (
	"context"
	"errors"
	"fmt"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
)

// Provider checks of one stage made at once (guardrail_concurrent_checks).
// The checks that only block read the same text, the one the local
// guardrails left, so nothing orders them but the declaration: with the
// flag on, a run of them is sent together and the stage takes the time of
// its slowest check instead of their sum. A check that rewrites the text
// (a Presidio mask, a generic API that applies redactions) keeps its place
// and runs alone, because the checks after it read what it left.

// errGuardrailCheckPanicked: a check that panicked on its own goroutine. It
// is a check that did not run, and never passes, whatever on_error says.
var errGuardrailCheckPanicked = errors.New("guardrail check panicked")

// rewritesText reports whether a provider guardrail may change the text
// the checks after it read.
func rewritesText(g config.Guardrail) bool {
	return g.MasksWithProvider() || g.Provider.Type == "generic_api" && g.Provider.ApplyRedactions
}

// blockRun is how many guardrails from the first of rails are checked
// together: the leading run of checks that only block when together is
// set, otherwise one.
func blockRun(rails []config.Guardrail, together bool) int {
	n := 1
	for together && !rewritesText(rails[0]) && n < len(rails) && !rewritesText(rails[n]) {
		n++
	}
	return n
}

type guardVerdict struct {
	rail   int
	n      int
	labels []string
	err    error
}

// checkTogether runs the block check of every rail on the same texts, each
// on its own goroutine under its own timeout, and hands each verdict to
// settle as it arrives, on the caller's goroutine. settle reports whether
// the verdict ends the stage: the first that does wins, the checks still
// running are cancelled, and their verdicts are dropped. It returns, per
// rail, whether settle saw its verdict; a rail it did not see never
// finished and is recorded as incomplete by the caller. Every goroutine has
// returned when checkTogether does, so nothing touches the request after
// its handler moved on.
func (s *Server) checkTogether(ctx context.Context, rails []config.Guardrail, texts []string, call func(config.Guardrail) guardCall, settle func(rail, n int, labels []string, err error) bool) []bool {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	verdicts := make(chan guardVerdict, len(rails))
	for i, g := range rails {
		// The call is built here: it reads the request's own state.
		about := call(g)
		go func() {
			v := guardVerdict{rail: i}
			defer func() {
				if p := recover(); p != nil {
					s.log.ErrorContext(ctx, "guardrail_check_panicked", "guardrail", g.ID, "panic", fmt.Sprint(p))
					v = guardVerdict{rail: i, err: errGuardrailCheckPanicked}
				}
				verdicts <- v
			}()
			v.n, v.labels, v.err = s.checkSafetyVerdict(ctx, g, texts, about)
		}()
	}
	settled := make([]bool, len(rails))
	ended := false
	for range rails {
		v := <-verdicts
		if ended {
			continue
		}
		settled[v.rail] = true
		if settle(v.rail, v.n, v.labels, v.err) {
			ended = true
			cancel(evaltypes.ErrGuardrailCheckCutShort)
		}
	}
	return settled
}
