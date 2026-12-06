package gateway

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// writeDatabaseMetrics reports whether this replica reaches PostgreSQL right
// now. Readiness never depends on the database: a shared outage would take
// every replica out of the Service at once and turn the gateway's own 503s
// into load-balancer errors. A replica that has not heard from the database
// for controlStaleAfter refuses its data plane itself (503 stale_config,
// control_sync.go) and stays ready. This gauge is the signal to alert on.
// Each scrape pings once, bounded by acquire_timeout, in the admission
// class, so a pool whose other shares are busy still reports the database.
func (s *Server) writeDatabaseMetrics(ctx context.Context, w io.Writer) {
	if s.store == nil {
		return
	}
	opts := s.config.Load().Storage.Database.Normalized()
	ctx, cancel := context.WithTimeout(ctx, opts.Duration(opts.AcquireTimeout))
	defer cancel()
	ctx = store.WithStepClass(ctx, store.StepAdmission)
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
	if s.controlRefreshOK.Load() > 0 {
		fmt.Fprintln(w, "# HELP gateway_control_refresh_age_seconds Seconds since this replica last refreshed its control snapshot successfully.")
		fmt.Fprintln(w, "# TYPE gateway_control_refresh_age_seconds gauge")
		fmt.Fprintf(w, "gateway_control_refresh_age_seconds %g\n", s.controlAge().Seconds())
	}
	fmt.Fprintln(w, "# HELP gateway_control_refresh_failures_total Control snapshot refreshes that failed on this replica; it keeps serving the last valid snapshot.")
	fmt.Fprintln(w, "# TYPE gateway_control_refresh_failures_total counter")
	fmt.Fprintf(w, "gateway_control_refresh_failures_total %d\n", s.controlRefreshFailures.Load())
	fmt.Fprintln(w, "# HELP gateway_control_sync_trips_total Control syncs that did not finish within their bound (a slow database, or a wait for the control lock); the replica keeps serving the last valid snapshot.")
	fmt.Fprintln(w, "# TYPE gateway_control_sync_trips_total counter")
	fmt.Fprintf(w, "gateway_control_sync_trips_total %d\n", s.controlSync.trips.Load())
	stale := 0
	if s.noteControlStaleness() {
		stale = 1
	}
	fmt.Fprintln(w, "# HELP gateway_control_stale 1 while this replica has not heard from the database for 30 s and answers its data plane with 503 stale_config, 0 otherwise.")
	fmt.Fprintln(w, "# TYPE gateway_control_stale gauge")
	fmt.Fprintf(w, "gateway_control_stale %d\n", stale)
	rejected := 0
	if s.controlSync.rejected.Load() {
		rejected = 1
	}
	fmt.Fprintln(w, "# HELP gateway_control_refresh_rejected 1 while the last control refresh the database answered was refused by this replica (it keeps serving the last valid configuration), 0 otherwise.")
	fmt.Fprintln(w, "# TYPE gateway_control_refresh_rejected gauge")
	fmt.Fprintf(w, "gateway_control_refresh_rejected %d\n", rejected)
	if age, ok := s.stopCheckAge(); ok {
		fmt.Fprintln(w, "# HELP gateway_emergency_stop_check_age_seconds Seconds since this replica last read the emergency stop; a stop engaged on another replica reaches it within this plus one sync interval.")
		fmt.Fprintln(w, "# TYPE gateway_emergency_stop_check_age_seconds gauge")
		fmt.Fprintf(w, "gateway_emergency_stop_check_age_seconds %g\n", age.Seconds())
	}
	if s.controlSync.stopApplied.Load() > 0 {
		fmt.Fprintln(w, "# HELP gateway_emergency_stop_propagation_seconds How long the last emergency stop this replica applied took to reach it, from the moment it was recorded.")
		fmt.Fprintln(w, "# TYPE gateway_emergency_stop_propagation_seconds gauge")
		fmt.Fprintf(w, "gateway_emergency_stop_propagation_seconds %g\n", time.Duration(s.controlSync.stopDelay.Load()).Seconds())
	}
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
