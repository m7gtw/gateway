package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/clickhousestore"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// The optional analytics store (ClickHouse is its only engine). The
// copy from PostgreSQL runs in the background on every replica that has the
// analytics_store block and a
// purpose flag on; one pass at a time across replicas (the state row lock).

// analyticsCopyWanted: some purpose reads the copy.
func analyticsCopyWanted(c *config.Config) bool {
	return c.Features["analytics_store_usage"] && c.Features["usage_analytics"] || c.Features["analytics_store_request_logs"] && c.Features["request_logs"] && c.Features["usage_analytics"]
}

// openAnalyticsStore builds the ClickHouse pool from the boot block; an
// error leaves the store off and is reported by the status view.
func (s *Server) openAnalyticsStore(c *config.Config) {
	if !c.AnalyticsStore.Configured() {
		return
	}
	ch, err := clickhousestore.Open(c.AnalyticsStore)
	if err != nil {
		// Only a class: the cause may name a certificate path.
		s.analyticsStoreErr = "open_failed"
		s.log.Error("analytics_store_open_failed", "error_class", "open_failed")
		return
	}
	s.analyticsStore = ch
}

// copySinkError marks failures of the read store, so a pass error is classed
// as ClickHouse or PostgreSQL.
type copySinkError struct{ err error }

func (e copySinkError) Error() string { return e.err.Error() }
func (e copySinkError) Unwrap() error { return e.err }

type classifiedSink struct{ ch *clickhousestore.Store }

func wrapSink(err error) error {
	if err == nil {
		return nil
	}
	return copySinkError{err}
}
func (c classifiedSink) Reset(ctx context.Context) error { return wrapSink(c.ch.Reset(ctx)) }
func (c classifiedSink) Present(ctx context.Context, ids []int64) (map[int64]bool, error) {
	m, err := c.ch.Present(ctx, ids)
	return m, wrapSink(err)
}
func (c classifiedSink) Insert(ctx context.Context, rows []store.AnalyticsRow) error {
	return wrapSink(c.ch.Insert(ctx, rows))
}
func (c classifiedSink) Delete(ctx context.Context, ids []int64) error {
	return wrapSink(c.ch.Delete(ctx, ids))
}

func copyErrorClass(err error) string {
	var sink copySinkError
	if errors.As(err, &sink) {
		return "clickhouse_" + clickhousestore.ErrorClass(sink.err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "postgres_timeout"
	}
	return "postgres_error"
}

// copyUnwantedAfter and copyAbandonedAfter debounce turning the copy off:
// a replica whose flags lag a refresh, or that lacks the block, must not
// empty the read store while other replicas still copy.
var (
	copyUnwantedAfter  = time.Minute
	copyAbandonedAfter = 10 * time.Minute
)

// StartAnalyticsCopy runs the copy until ctx ends. Without the analytics_store
// block it only turns the change log off, so it cannot grow unread.
func (s *Server) StartAnalyticsCopy(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	if s.store == nil {
		close(done)
		return done
	}
	go func() {
		defer close(done)
		defer corekit.RecoverWorker(s.log, "StartAnalyticsCopy")
		if s.analyticsStore == nil {
			if s.base.AnalyticsStore.Configured() {
				// Configured but not opened here: leave the copy to the
				// replicas that have it; the status reports open_failed.
				return
			}
			// No block here: turn the change log off once no replica has
			// copied for a while, so it cannot grow unread.
			for {
				c, cancel := s.backgroundStoreContext(ctx, 30*time.Second)
				if changed, err := s.store.DisableAnalyticsCopy(c, copyAbandonedAfter); err != nil && ctx.Err() == nil {
					s.log.Warn("analytics_copy_disable_failed", "error_class", copyErrorClass(err))
				} else if changed {
					s.log.Info("analytics_copy_disabled", "reason", "not_configured")
				}
				cancel()
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Minute):
				}
			}
		}
		e := s.base.AnalyticsStore.Effective()
		opts := store.AnalyticsCopyOptions{BatchSize: e.BatchSize, GapGrace: e.GapGrace}
		schema, chargeColumns := false, false
		organizationCopied, organizationQueued := false, int64(0)
		failing := ""
		wait := time.Duration(0)
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			wait = e.Interval
			c := s.config.Load()
			if !analyticsCopyWanted(c) {
				dctx, cancel := context.WithTimeout(ctx, e.QueryTimeout)
				if changed, err := s.store.DisableAnalyticsCopy(dctx, copyUnwantedAfter); err == nil && changed {
					s.log.Info("analytics_copy_disabled", "reason", "no_purpose")
				}
				cancel()
				schema = false
				continue
			}
			opts.Charges = c.Features["budget_charge_reports"]
			if s.Panicked() || s.stopping() {
				continue
			}
			pctx, cancel := context.WithTimeout(ctx, 4*e.QueryTimeout)
			var err error
			if !schema {
				if err = s.analyticsStore.EnsureSchema(pctx); err != nil {
					err = copySinkError{err}
				}
				schema = err == nil
				chargeColumns = false
			}
			// The money columns are added only while the flag
			// asks the copy for them.
			if err == nil && opts.Charges && !chargeColumns {
				if err = s.analyticsStore.EnsureChargeColumns(pctx); err != nil {
					err = copySinkError{err}
				}
				chargeColumns = err == nil
			}
			// Rows an earlier release copied without their organization are
			// queued for the pass below, one batch of identifiers at a
			// time, until the one-time backfill of migration 214 ends.
			backfilling := false
			if err == nil && !organizationCopied {
				var queued int64
				queued, organizationCopied, err = s.store.BackfillCopyOrganization(pctx, int64(max(opts.BatchSize, 1)))
				// A call that queued nothing either met another replica at
				// work or crossed a stretch with nothing to queue: the next
				// one waits the interval.
				backfilling = err == nil && !organizationCopied && queued > 0
				organizationQueued += queued
				if err == nil && organizationCopied && organizationQueued > 0 {
					// Once, when this replica queues the last batch.
					s.log.Info("analytics_copy_organization_backfill", "queued_rows", organizationQueued, "finished", true)
				}
			}
			var pass store.AnalyticsCopyPass
			if err == nil {
				pass, err = s.store.CopyAnalyticsPass(pctx, classifiedSink{s.analyticsStore}, opts)
			}
			cancel()
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				class := copyErrorClass(err)
				if strings.HasPrefix(class, "clickhouse_") {
					// Reads on this replica stop trying ClickHouse for the
					// cooldown instead of each waiting on it.
					s.noteReadStoreFailure()
				}
				rctx, done := s.backgroundStoreContext(ctx, 5*time.Second)
				_ = s.store.RecordAnalyticsCopyError(rctx, class)
				done()
				// One warning per failure class, not one per pass.
				if class != failing {
					s.log.Warn("analytics_copy_failed", "class", class)
					failing = class
				}
				continue
			}
			if failing != "" {
				s.log.Info("analytics_copy_recovered", "previous_class", failing)
				failing = ""
			}
			if pass.Enabled {
				s.log.Info("analytics_copy_enabled", "action", "full_copy")
			}
			// Only a pass that progressed and stopped at a bound is followed
			// at once; waiting or blocked passes keep the interval.
			if pass.More || pass.Enabled || pass.Truncated || backfilling {
				wait = 0
			}
		}
	}()
	return done
}

func (s *Server) analyticsStoreRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/analytics-store", s.analyticsStoreStatus)
}

// analyticsStoreState names where reads go now.
func analyticsStoreState(configured, wanted bool, status store.AnalyticsCopyStatus, maxLag time.Duration, reachable bool) string {
	switch {
	case !configured:
		return "not_configured"
	case !wanted || !status.Enabled:
		return "off"
	case status.ResetPending || status.CaughtUpThrough == nil || status.OrganizationBackfillPending:
		return "copying"
	case !reachable:
		return "unreachable"
	case status.LagSeconds != nil && *status.LagSeconds > maxLag.Seconds():
		return "behind"
	}
	return "current"
}

// analyticsStoreStatus is the copy state and lag. A team-scoped session
// sees only the state, purposes and lag: counts and settings describe the
// whole deployment.
func (s *Server) analyticsStoreStatus(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	c := s.current(r)
	if !c.Features["usage_analytics"] {
		problem(w, 404, "feature_disabled", "Usage analytics is disabled")
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Analytics storage unavailable", errNoStorage)
		return
	}
	session, _ := s.readSession(r)
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	status, err := s.store.AnalyticsCopyStatus(ctx)
	if err != nil {
		s.failAs(w, r, "analytics_store_status_failed", 503, "storage_unavailable", "Analytics store status unavailable", err)
		return
	}
	e := s.base.AnalyticsStore.Effective()
	reachable, class := false, s.analyticsStoreErr
	if s.analyticsStore != nil {
		// timeout-policy:outbound the analytics store's ping, apart from the database read above
		pctx, pcancel := context.WithTimeout(r.Context(), 3*time.Second)
		err := s.analyticsStore.Ping(pctx)
		pcancel()
		if err == nil {
			reachable = true
		} else {
			class = clickhousestore.ErrorClass(err)
		}
	}
	view := map[string]any{
		"configured":      s.analyticsStore != nil,
		"purposes":        map[string]bool{"analytics": c.Features["analytics_store_usage"], "request_logs": c.Features["analytics_store_request_logs"]},
		"state":           analyticsStoreState(s.analyticsStore != nil, analyticsCopyWanted(c), status, e.MaxLag, reachable),
		"max_lag_seconds": e.MaxLag.Seconds(),
		"lag_seconds":     status.LagSeconds,
	}
	// The engine is a value of the analytics_store block, absent
	// while the block names none.
	if e.Engine != "" {
		view["engine"] = string(e.Engine)
	}
	if !corekit.ScopedConsoleRole(session.Role) {
		view["reachable"] = reachable
		if class != "" {
			view["error_class"] = class
		}
		view["copy"] = status
		view["settings"] = s.base.AnalyticsStore.Settings()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(view)
}

// readSource decides, per request, whether a purpose reads the ClickHouse
// copy: its flag on, the store open, the copy complete and within max_lag.
// nil means the purpose flag is off (the response keeps its old shape).
func (s *Server) readSource(ctx context.Context, c *config.Config, flag string) *store.ReadSource {
	if !c.Features[flag] {
		return nil
	}
	if s.analyticsStore == nil || s.store == nil {
		return &store.ReadSource{Source: "postgresql", FallbackReason: "not_configured"}
	}
	if s.readStoreCooling() {
		return &store.ReadSource{Source: "postgresql", FallbackReason: "unavailable"}
	}
	// timeout-policy:fixed a probe that only picks the engine, under the caller's step bound; when it trips the read stays on PostgreSQL
	fctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	e := s.base.AnalyticsStore.Effective()
	// Any redaction or delete not applied yet keeps reads on PostgreSQL.
	usable, lag, changesWaiting, err := s.store.AnalyticsCopyFreshness(fctx, 0)
	if err != nil {
		return &store.ReadSource{Source: "postgresql", FallbackReason: "unavailable"}
	}
	if !usable {
		return &store.ReadSource{Source: "postgresql", FallbackReason: "copying"}
	}
	seconds := lag.Seconds()
	if *lag > e.MaxLag || changesWaiting {
		return &store.ReadSource{Source: "postgresql", FallbackReason: "behind", LagSeconds: &seconds}
	}
	return &store.ReadSource{Source: "clickhouse", LagSeconds: &seconds}
}

// clickhouseAnalytics resolves the Team filter against the team catalogue
// in PostgreSQL once (the teams of an organization, or a team's current
// organization), before any ClickHouse statement.
func (s *Server) clickhouseAnalytics(ctx context.Context, f store.Filter) (clickhousestore.Analytics, error) {
	scope, err := s.store.ResolveTeamFilter(ctx, f.Team)
	return clickhousestore.Analytics{Store: s.analyticsStore, Scope: func(context.Context, string) (store.TeamScope, error) { return scope, nil }}, err
}

// readStoreCooldown: after a ClickHouse read fails, reads go straight to
// PostgreSQL for this long instead of waiting on a hung server each time.
const readStoreCooldown = 30 * time.Second

func (s *Server) noteReadStoreFailure() {
	s.readStoreFailedAt.Store(time.Now().UnixNano())
}

func (s *Server) readStoreCooling() bool {
	at := s.readStoreFailedAt.Load()
	return at != 0 && time.Since(time.Unix(0, at)) < readStoreCooldown
}

// listUsage answers a request log page from ClickHouse while the
// analytics_store_request_logs purpose can, otherwise (or on any failure, or for
// the client address filter) from the configured usage reader.
func (s *Server) listUsage(r *http.Request, filter store.LogFilter, budget time.Duration) (store.LogPage, error) {
	// One deadline for both stores: a fallback gets what is left.
	deadline := time.Now().Add(budget)
	source := s.readSource(r.Context(), s.current(r), "analytics_store_request_logs")
	if source != nil && source.Source == "clickhouse" && filter.ClientPrefix != "" {
		source = &store.ReadSource{Source: "postgresql", FallbackReason: "unsupported_filter", LagSeconds: source.LagSeconds}
	}
	if source != nil && source.Source == "clickhouse" {
		// ClickHouse gets half the budget, so a hung server still leaves
		// PostgreSQL time to answer.
		ctx, cancel := context.WithDeadline(r.Context(), time.Now().Add(budget/2))
		var err error
		// The team catalogue is in PostgreSQL: a failure to read it is
		// not a ClickHouse failure, and PostgreSQL answers below.
		scope, orgErr := s.store.ResolveTeamFilter(ctx, filter.Team)
		var page store.LogPage
		if orgErr == nil {
			page, err = s.analyticsStore.ListUsage(ctx, filter, scope)
		}
		cancel()
		if orgErr == nil && err == nil {
			page.ReadStore = source
			return page, nil
		}
		if r.Context().Err() != nil {
			return page, r.Context().Err()
		}
		if err != nil && !errors.Is(err, store.ErrConflict) && !errors.Is(err, store.ErrLogOrdering) && !corekit.IsTraceQueryError(err) {
			s.noteReadStoreFailure()
			s.log.WarnContext(r.Context(), "analytics_store_read_failed", "purpose", "request_logs", "error_class", clickhousestore.ErrorClass(err))
		}
		source = &store.ReadSource{Source: "postgresql", FallbackReason: "unavailable", LagSeconds: source.LagSeconds}
	}
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()
	page, err := s.usageReader.ListUsage(ctx, filter)
	page.ReadStore = source
	return page, err
}
