package gateway

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
	"time"
)

// Each process owns one cancellable worker. PostgreSQL serializes cadence and
// destructive batches across replicas; no path in inference starts retention.
func (s *Server) StartMetadataRetention(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer corekit.RecoverWorker(s.log, "StartMetadataRetention")
		defer close(done)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			if ctx.Err() != nil {
				return
			}
			if !s.Panicked() {
				s.runMetadataRetention(ctx)
				for _, job := range eehooks.BackgroundJobs {
					job(ctx, serverHost{s})
				}
				s.runEndUserDeletions(ctx)
				s.runCustomerCredentialSweep(ctx)
				s.runClientSourceRetention(ctx)
				s.runAgentStepRetention(ctx)
				s.runAgentRunRetention(ctx)
				s.runA2ABindingRetention(ctx)
				s.runRecordedOrganizationBackfill(ctx)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}
func (s *Server) runMetadataRetention(ctx context.Context) {
	c := s.config.Load()
	if !c.Features["metadata_retention"] || s.store == nil {
		return
	}
	bounded, cancel := s.backgroundStoreContext(store.WithAuditActor(ctx, "system:metadata-retention"), 5*time.Second)
	defer cancel()
	requestID := "retention-" + corekit.RandomHex(16)
	run, err := s.store.RunRetentionBatch(bounded, c.MetadataRetention, true, requestID)
	if err != nil {
		if ctx.Err() == nil {
			reason := "storage_unavailable"
			if errors.Is(err, store.ErrRetentionBase) {
				reason = "base_revision_conflict"
			}
			s.log.ErrorContext(ctx, "metadata_retention_failed", "request_id", requestID, "reason", reason, "error", err)
		}
		return
	}
	if run.Skipped == "" {
		s.log.InfoContext(ctx, "metadata_retention", "request_id", requestID, "policy_version", run.PolicyVersion, "cutoff", run.Cutoff, "deleted_usage", run.DeletedUsage, "deleted_receipts", run.DeletedReceipts)
	}
	s.runResultRetention(ctx, c)
}

// resultRetentionFlag: evaluation results and dataset runs
// follow the metadata retention window.
const resultRetentionFlag = "evaluation_result_retention"

// resultRetentionDays is the metadata retention window in force (0 keeps
// everything) and where it comes from.
func (s *Server) resultRetentionDays(ctx context.Context, c *config.Config) (int, string) {
	v, err := s.store.Retention(ctx, c.MetadataRetention)
	if err != nil {
		return 0, "unavailable"
	}
	return v.Effective.RetainDays, v.Source
}

// runResultRetention removes one batch of evaluation results and dataset
// runs past the metadata retention window, in the database and, for the
// results the analytics store holds, there too.
func (s *Server) runResultRetention(ctx context.Context, c *config.Config) {
	if !c.Features[resultRetentionFlag] || !c.Features["evals"] {
		return
	}
	bounded, cancel := s.backgroundStoreContext(store.WithAuditActor(ctx, "system:result-retention"), 10*time.Second)
	defer cancel()
	requestID := "result-retention-" + corekit.RandomHex(16)
	days, _ := s.resultRetentionDays(bounded, c)
	run, err := s.store.RunResultRetention(bounded, days, c.MetadataRetention.Policy().Normalized().BatchSize, requestID)
	if err != nil {
		if ctx.Err() == nil {
			s.log.ErrorContext(ctx, "result_retention_failed", "request_id", requestID, "reason", "storage_unavailable", "error", err)
		}
		return
	}
	if run.Skipped != "" {
		return
	}
	var analytics int64
	if s.base.Spans.AnalyticsStoreEngine() && s.analyticsStore != nil && run.Cutoff != nil {
		// Past the bound of what is kept, nothing is purged there: keeping
		// a result too long is safe, deleting a kept one is not.
		traces, targets, full, kerr := s.store.KeptResults(bounded)
		switch {
		case kerr != nil:
			err = kerr
		case full:
			s.log.WarnContext(ctx, "result_retention_skipped", "request_id", requestID, "reason", "kept_list_full", "engine", "analytics_store")
		default:
			analytics, err = s.analyticsStore.Results().PurgeBefore(bounded, *run.Cutoff, traces, targets)
		}
		if err != nil {
			s.log.ErrorContext(ctx, "result_retention_failed", "request_id", requestID, "reason", "analytics_store_unavailable", "error", err)
		}
	}
	if run.DeletedResults > 0 || run.DeletedRuns > 0 || analytics > 0 {
		s.log.InfoContext(ctx, "result_retention", "request_id", requestID, "cutoff", run.Cutoff, "deleted_results", run.DeletedResults, "deleted_runs", run.DeletedRuns, "deleted_analytics_results", analytics)
	}
}

// runRecordedOrganizationBackfill places the rows that record no
// organization, in the background and in short transactions, never
// at startup: until a row is placed its readers keep the rule they had
// before migration 270. First the page sweep of what existed at the
// migration; once it is done, the index sweep, every minute for good, of
// every row still to try, among them what an earlier release writes during
// a rolling upgrade (each is placed, or marked unplaceable, once). With
// organizations off no row records an organization, so there is nothing to
// place.
func (s *Server) runRecordedOrganizationBackfill(ctx context.Context) {
	if s.store == nil || !s.config.Load().Features["organizations"] {
		return
	}
	deadline := time.Now().Add(20 * time.Second)
	var tried int64
	var placed, unplaced int64
	defer func() {
		if tried+placed+unplaced > 0 {
			s.log.InfoContext(ctx, "recorded_organization_backfill", "page_sweep", tried, "placed", placed, "unplaced", unplaced)
		}
	}()
	fail := func(stage string, err error) {
		if ctx.Err() == nil {
			s.log.ErrorContext(ctx, "recorded_organization_backfill_failed", "stage", stage, "error", err)
		}
	}
	for !s.recordedOrganizationsPlaced.Load() && time.Now().Before(deadline) {
		bounded, cancel := s.backgroundStoreContext(ctx, 10*time.Second)
		n, worked, done, err := s.store.BackfillRecordedOrganizations(bounded)
		cancel()
		if err != nil {
			fail("pages", err)
			return
		}
		tried += n
		if done {
			s.recordedOrganizationsPlaced.Store(true)
		}
		if !worked {
			break
		}
	}
	if !s.recordedOrganizationsPlaced.Load() {
		return
	}
	if !s.recordedOrganizationIndexes.Load() {
		// A concurrent build reads each table twice without blocking
		// writes; it gets its own, longer bound.
		bounded, cancel := s.backgroundStoreContext(ctx, 10*time.Minute)
		ready, err := s.store.EnsureRecordedOrganizationIndexes(bounded)
		cancel()
		if err != nil {
			fail("index", err)
			return
		}
		s.recordedOrganizationIndexes.Store(ready)
		if !ready {
			return
		}
	}
	for time.Now().Before(deadline) {
		bounded, cancel := s.backgroundStoreContext(ctx, 5*time.Second)
		p, u, err := s.store.SweepRecordedOrganizations(bounded, 1000)
		cancel()
		if err != nil {
			fail("sweep", err)
			return
		}
		placed, unplaced = placed+p, unplaced+u
		if p+u == 0 {
			return
		}
	}
}
