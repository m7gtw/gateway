package gateway

import (
	"fmt"
	"io"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// SetLogQueue attaches the queue main built for logging.write_mode: async;
// nil (sync) leaves the view's active false and adds no metric.
// Set once by main before serving.
func (s *Server) SetLogQueue(q *telemetry.LogQueue) { s.logQueue = q }

// logWritesView is infrastructure.log_writes: the startup setting and
// whether this process writes through the queue.
func (s *Server) logWritesView(c *config.Config) map[string]any {
	return map[string]any{"mode": c.Logging.LogWriteMode(), "source": c.Logging.LogWriteSource(), "default": config.LogWriteAsync, "restart_required": true, "active": s.logQueue != nil, "queue_capacity": telemetry.LogQueueCapacity}
}

func (s *Server) writeLogQueueMetrics(out io.Writer) {
	q := s.logQueue
	if q == nil {
		return
	}
	fmt.Fprintln(out, "# HELP gateway_log_queue_waits_total Log records whose caller waited because the asynchronous log queue was full (logging.write_mode async); none is dropped.")
	fmt.Fprintln(out, "# TYPE gateway_log_queue_waits_total counter")
	fmt.Fprintf(out, "gateway_log_queue_waits_total %d\n", q.Waits())
	fmt.Fprintln(out, "# HELP gateway_log_queue_failed_total Queued log records whose handler failed while the worker wrote them (logging.write_mode async).")
	fmt.Fprintln(out, "# TYPE gateway_log_queue_failed_total counter")
	fmt.Fprintf(out, "gateway_log_queue_failed_total %d\n", q.Failed())
}
