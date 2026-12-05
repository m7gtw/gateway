// Package latencymonitors is the Enterprise average-latency monitor
// (trace_latency_monitors), under the m7gtw Enterprise License:
// a monitor of the trace_latency type watches the average duration
// of the traces of its team that match its query, from the trace summaries
// of the span engine the explorer reads. The monitor scheduler, its states
// and its notices are the gateway's; this is the read and the value.
package latencymonitors

import (
	"context"
	"math"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
)

const flag = "trace_latency_monitors"

func init() {
	eehooks.TraceLatencySteps = steps
	eehooks.TraceLatencyValue = value
}

// steps reads the per-step traces and durations of the monitor over
// [from, to).
func steps(h eehooks.TraceLatencyHost, ctx context.Context, c *config.Config, m config.AppliedMonitor, from, to time.Time) (map[int64]eehooks.TraceLatencyStep, string, error) {
	if on, err := h.TeamsWithPlanFeature(ctx, c, flag, []string{m.TeamID}); err != nil || len(on) != 1 {
		// Off, or not in the team's plan; a failed lookup is off for this
		// read.
		return nil, "", eehooks.ErrTraceLatencyOff
	}
	buckets, readStore, err := h.MonitorTraceBuckets(ctx, c, m, from, to)
	if err != nil {
		return nil, readStore, err
	}
	out := map[int64]eehooks.TraceLatencyStep{}
	for _, b := range buckets {
		out[b.At.Unix()] = eehooks.TraceLatencyStep{Traces: b.OK + b.Errors, DurationUS: b.DurationUS}
	}
	return out, readStore, nil
}

// value is the average duration of a window's traces, in milliseconds; a
// window without a trace says nothing.
func value(durationUS, traces int64) *float64 {
	if traces == 0 {
		return nil
	}
	v := math.Round(float64(durationUS)/float64(traces)) / 1000
	return &v
}
