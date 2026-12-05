package main

import (
	"time"

	"github.com/m7gtw/gateway/internal/telemetry"
)

// Bounded cleanup windows the process can spend after drain_delay plus
// shutdown_timeout have elapsed. Each one is a separate wait in sequence, so
// the worst case is their sum. The Helm chart's cleanup allowance
// (gateway.lifecycleCleanupAllowance) must cover that sum;
// TestCleanupWindowsFitChartAllowance enforces it, and every timeout in the
// shutdown path must use one of these names so a new wait cannot be missed.
const (
	cacheWritesWindow     = 6 * time.Second  // chat cache writes started by the last responses
	logDestinationsWindow = 10 * time.Second // last batch of the log destinations
	requestEventsWindow   = 5 * time.Second  // queued per-request audit events
	logQueueWindow        = 2 * time.Second  // queued log records (logging.write_mode async)
	metricsFlushWindow    = telemetry.MetricsShutdownLimit
	tracesFlushWindow     = 5 * time.Second
	logsFlushWindow       = 5 * time.Second
	spanStoreWindow       = 3 * time.Second // spans still queued for the span store
)
