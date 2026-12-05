package gateway

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// writeDatabaseMetrics reports whether this replica reaches PostgreSQL right
// now. Readiness deliberately ignores the database: a
// shared outage would take every replica out of the Service and turn the
// gateway's own 503s into load-balancer errors. This gauge is the signal to
// alert on instead. Each scrape pings once, bounded by acquire_timeout.
func (s *Server) writeDatabaseMetrics(ctx context.Context, w io.Writer) {
	if s.store == nil {
		return
	}
	opts := s.config.Load().Storage.Database.Normalized()
	ctx, cancel := context.WithTimeout(ctx, opts.Duration(opts.AcquireTimeout))
	defer cancel()
	started := time.Now()
	up := 1
	if err := s.store.Ping(ctx); err != nil {
		up = 0
	}
	fmt.Fprintln(w, "# HELP gateway_database_up 1 when this replica reached PostgreSQL at this scrape, 0 when it did not (bounded by storage.database.acquire_timeout).")
	fmt.Fprintln(w, "# TYPE gateway_database_up gauge")
	fmt.Fprintf(w, "gateway_database_up %d\n", up)
	fmt.Fprintln(w, "# HELP gateway_database_ping_seconds Time this scrape's PostgreSQL ping took.")
	fmt.Fprintln(w, "# TYPE gateway_database_ping_seconds gauge")
	fmt.Fprintf(w, "gateway_database_ping_seconds %g\n", time.Since(started).Seconds())
}

// writeControlSnapshotMetrics (control_snapshot_metrics) shows which
// control version this replica applies and how fresh it is, so lag and
// divergence between replicas are visible: compare
// max(gateway_control_version) - min(gateway_control_version), and alert on
// a refresh age that keeps growing while the database is up.
func (s *Server) writeControlSnapshotMetrics(w io.Writer, c *config.Config) {
	if !c.Features["control_snapshot_metrics"] || s.controlRepository() == nil {
		return
	}
	fmt.Fprintln(w, "# HELP gateway_control_version Control configuration version this replica applies.")
	fmt.Fprintln(w, "# TYPE gateway_control_version gauge")
	fmt.Fprintf(w, "gateway_control_version %d\n", s.version.Load())
	if ok := s.controlRefreshOK.Load(); ok > 0 {
		fmt.Fprintln(w, "# HELP gateway_control_refresh_age_seconds Seconds since this replica last refreshed its control snapshot successfully.")
		fmt.Fprintln(w, "# TYPE gateway_control_refresh_age_seconds gauge")
		fmt.Fprintf(w, "gateway_control_refresh_age_seconds %g\n", time.Since(time.Unix(0, ok)).Seconds())
	}
	fmt.Fprintln(w, "# HELP gateway_control_refresh_failures_total Control snapshot refreshes that failed on this replica; it keeps serving the last valid snapshot.")
	fmt.Fprintln(w, "# TYPE gateway_control_refresh_failures_total counter")
	fmt.Fprintf(w, "gateway_control_refresh_failures_total %d\n", s.controlRefreshFailures.Load())
}

// writeSecretManagerMetrics counts the secrets the manager currently fails to
// refresh. A failing secret still serves its last good value, so requests do
// not show the outage; this gauge does.
func writeSecretManagerMetrics(w io.Writer) {
	st := config.SecretManagerState()
	if !st.Enabled {
		return
	}
	failing := 0
	for _, e := range st.Entries {
		if e.Error != "" {
			failing++
		}
	}
	fmt.Fprintln(w, "# HELP gateway_secret_manager_secrets Secrets the gateway reads from its secret manager.")
	fmt.Fprintln(w, "# TYPE gateway_secret_manager_secrets gauge")
	fmt.Fprintf(w, "gateway_secret_manager_secrets %d\n", len(st.Entries))
	fmt.Fprintln(w, "# HELP gateway_secret_manager_failing_secrets Secrets whose last refresh failed; each still serves its last good value, if it had one.")
	fmt.Fprintln(w, "# TYPE gateway_secret_manager_failing_secrets gauge")
	fmt.Fprintf(w, "gateway_secret_manager_failing_secrets %d\n", failing)
}
