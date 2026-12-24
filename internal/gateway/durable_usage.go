package gateway

import (
	"context"
	"math/big"
	"net/http"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"github.com/m7gtw/gateway/internal/usagerepo"
)

var durableEventID = lazyregexp.New(`^[a-f0-9]{32}$`)

// durableReceipt belongs to one ingress request, but it is not confined to
// the handler goroutine: a translated operation can fan out (the parallel
// Titan embedding workers each start an attempt) and a translated stream is
// produced on a pipe goroutine. Observation fields are guarded by mu;
// requestContext and release are immutable after the receipt is published.
type durableReceipt struct {
	requestContext context.Context
	mu             sync.Mutex
	attempts       int
	// responseEnded means the provider itself proved the end of its answer:
	// EOF, or the validated terminal event of a stream. It does not depend
	// on whether the client was still connected to receive it.
	responseEnded bool
	uncertain     bool
	// charged means the provider's charge is proven whatever happens to
	// the rest of its answer: a speech clip priced by the characters of
	// its request, once the clip started.
	charged          bool
	release          func()
	recoveryEstimate *store.UsageValuation
}

// markCharged records a charge that no longer depends on the answer's end.
func (d *durableReceipt) markCharged() {
	d.mu.Lock()
	d.charged = true
	d.mu.Unlock()
}

func (d *durableReceipt) releaseLease() {
	if d.release != nil {
		d.release()
	}
}

func (d *durableReceipt) attemptStarted() {
	d.mu.Lock()
	d.attempts++
	d.mu.Unlock()
}

func (d *durableReceipt) markUncertain() {
	d.mu.Lock()
	d.uncertain = true
	d.mu.Unlock()
}

// markEnded records the end of the provider's answer; an end that the
// terminal detector could not validate leaves the outcome unknown.
func (d *durableReceipt) markEnded(complete bool) {
	d.mu.Lock()
	d.responseEnded = complete
	if !complete {
		d.uncertain = true
	}
	d.mu.Unlock()
}

// clientFailed records a failure on the client side (a write that did not
// reach it). Once the provider has proved the end of its answer the cost is
// settled on the provider side, so a client that leaves afterwards cannot
// turn a complete answer into an indeterminate one.
func (d *durableReceipt) clientFailed() {
	d.mu.Lock()
	if !d.responseEnded {
		d.uncertain = true
	}
	d.mu.Unlock()
}

func (d *durableReceipt) wasCharged() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.charged
}

func (d *durableReceipt) snapshot() (attempts int, ended, uncertain bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.attempts, d.responseEnded, d.uncertain
}

// indeterminate is the receipt's final outcome. A cancelled request context
// only makes it unknown while the provider has not proved its own end.
func (d *durableReceipt) indeterminate() bool {
	if d.wasCharged() {
		return false
	}
	attempts, ended, uncertain := d.snapshot()
	return uncertain || (d.requestContext.Err() != nil && !ended) || (attempts > 0 && !ended)
}

// complete reports a provider answer whose end was observed and validated.
func (d *durableReceipt) complete() bool {
	if d.wasCharged() {
		return true
	}
	_, ended, uncertain := d.snapshot()
	return ended && !uncertain
}

// beginDurableUsage runs after the request was admitted, the usage
// backlog included (callerFor: refuseForUsageBacklog).
func (s *Server) beginDurableUsage(w http.ResponseWriter, r *http.Request, model *config.Model, capability string, payload []byte) bool {
	if !s.captureUsageTags(w, r) || !s.captureAttribution(w, r) {
		return false
	}
	// The captured request is written before the provider is called,
	// so a request the process dies during can still be replayed.
	s.beginContentCapture(r)
	if !s.current(r).Features["durable_usage"] || providerBatchQuiet(r) {
		// A provider batch line being staged sends nothing and
		// records nothing: its receipt is written when it is replayed.
		return true
	}
	u := usageFor(r)
	if s.usageRepository() == nil || u == nil || u.keyID == "" || u.operation == "" || u.model == "" {
		s.fail(w, r, 503, "durable_usage_unavailable", "Durable receipt unavailable", errNoStorage)
		return false
	}
	if u.durable != nil {
		return true
	}
	recoveryEstimate := s.durableRecoveryEstimate(r, model, capability, payload)
	// A new send needs recovery evidence before accepting a receipt. Batch
	// replay can also observe an already executed line from an older batch.
	if recoveryEstimate == nil && !providerBatchReplay(r) {
		modelPriceRequired(w, u.model)
		return false
	}
	if u.internalEventID == "" {
		u.internalEventID = corekit.RandomHex(16)
	}
	span := telemetry.FromContext(r.Context())
	e := store.UsageEvent{RequestID: span.RequestID, TraceID: span.TraceID, Principal: u.principal, KeyID: u.keyID, Team: u.team, Organization: u.organization, ProjectID: u.projectID, KeyCreatedBy: u.keyCreatedBy, Operation: u.operation, Model: u.model, Tags: config.CloneUsageTags(u.tags), TagSources: config.CloneUsageTags(u.tagSources), OwnerKind: u.ownerKind, OwnerID: u.ownerID, EndUser: u.endUser, SessionID: u.sessionID, FeedbackKey: u.feedbackKey, RequestedModel: u.requestedModel}
	applyAttribution(&e, u)
	applyOriginLinks(&e, s.current(r), r, u)
	// The single charge links the receipt to the reservation the
	// request was just admitted under. An asynchronous video job and a
	// background response settle at their terminal proof, never with
	// this receipt.
	if s.current(r).Features["single_charge_settlement"] && u.quota != nil && u.quota.reservation != nil && u.quota.profile != "video" && !u.quota.background && s.singleChargeStore() != nil {
		u.chargeReservation = u.quota.reservation.ID
		e.QuotaReservationID = u.chargeReservation
	}
	// The receipt is a step of the request's admission, as a realtime
	// response's is: storage.database.admission_timeout bounds it.
	ctx, cancel := s.admissionContext(r.Context())
	err := s.usageRepository().BeginDurableUsage(ctx, u.internalEventID, e, recoveryEstimate)
	cancel()
	if err != nil {
		// The database did not answer in time: an overload refusal.
		u.shed = store.Unavailable(err)
		s.failAs(w, r, "durable_receipt_failed", 503, "durable_usage_unavailable", "Durable receipt unavailable; provider was not called", err)
		return false
	}
	u.durable = &durableReceipt{requestContext: r.Context(), release: s.durableLeases.hold(r.Context(), u.internalEventID), recoveryEstimate: recoveryEstimate}
	w.Header().Set("X-Gateway-Usage-Receipt", u.internalEventID)
	return true
}

// durableRecoveryEstimate freezes a price before the process can lose the
// request. The receipt does not prove the selected target or any output;
// use the largest estimate among the eligible targets for the observed input.
func (s *Server) durableRecoveryEstimate(r *http.Request, model *config.Model, capability string, payload []byte) *store.UsageValuation {
	u := usageFor(r)
	if u.subscription != "" {
		covered := evaluateUsage(store.UsageEvent{}, nil, subscriptionCoveredIndeterminate)
		return &covered
	}
	if model == nil {
		return nil
	}
	c := s.current(r)
	feeds := u.valuationFeeds
	if feeds == nil {
		feeds = s.cachedValuationFeeds(c)
		u.valuationFeeds = feeds
	}
	var largest *big.Rat
	var estimate *store.UsageValuation
	capability = imagePricingCapability(capability)
	mediaBound := valuationMediaBound(u, capability, payload)
	for _, target := range model.Targets {
		rate, _, _ := resolveValuationRate(c, model.ID, target.Provider, target.Model, capability, feeds)
		attempt := valuationAttempt{rate: rate, model: target.Model, inputPayload: payload, mediaBound: mediaBound, batch: u.providerBatch,
			requestedTier: valuationRequestedTier(capability, payload),
			evidence:      estimateEvidenceFromFeeds(c, target.Provider, target.Model, capability, feeds)}
		if u.quota != nil && u.quota.reservation != nil {
			if approved := u.quota.reservation.Rate; approved != nil && approved.ProviderID == target.Provider && approved.Model == target.Model {
				approvedRate := usagerepo.ApprovedRateSnapshot(*approved)
				if rate == nil || !rate.Manual && !approved.Estimated {
					attempt.rate = approvedRate
				}
			}
		}
		value := attempt.recoveryEstimate()
		if value == nil {
			continue
		}
		amount, ok := new(big.Rat).SetString(*value.AmountUSD)
		if ok && (largest == nil || amount.Cmp(largest) > 0) {
			largest, estimate = amount, value
		}
	}
	return estimate
}

func (v *valuationAttempt) recoveryEstimate() *store.UsageValuation {
	if v == nil {
		return nil
	}
	event := store.UsageEvent{Status: http.StatusBadGateway}
	value := v.evaluate(event, v.rate, usagerepo.DurableOutcomeIndeterminate)
	if value.State != usagerepo.ValuationEstimated || value.AmountUSD == nil {
		return nil
	}
	value.Basis = append(value.Basis, "Receipt admission estimate from observed input; provider execution and output were not observed")
	return &value
}

func (s *Server) durableAttemptStarted(ctx context.Context) {
	u, _ := ctx.Value(usageContextKey{}).(*usageState)
	if u == nil {
		return
	}
	u.sent.Store(true)
	if u.durable != nil {
		u.durable.attemptStarted()
	}
}

func markDurableIncomplete(r *http.Request) {
	if u := usageFor(r); u != nil && u.durable != nil {
		u.durable.markUncertain()
	}
}

// markDurableClientFailure is markDurableIncomplete for a failed write to
// the client: it does not override an answer the provider already ended.
func markDurableClientFailure(r *http.Request) {
	if u := usageFor(r); u != nil && u.durable != nil {
		u.durable.clientFailed()
	}
}

func (s *Server) recordDurableUsage(ctx context.Context, e store.UsageEvent, u *usageState, c *config.Config) (bool, error) {
	if u == nil || u.durable == nil {
		return false, nil
	}
	defer u.durable.releaseLease()
	if s.usageRepository() == nil {
		return true, errNoStorage
	}
	uncertain := u.durable.indeterminate()
	var v *store.UsageValuation
	rate, reason, tokens := u.valuationInputs()
	if c.Features["usage_valuation"] || u.durableValuationRequired(reason) {
		e.Tokens = tokens
		value := u.requestValuation(e, rate, reason)
		u.keepRevaluationProof(e, c, &value)
		v = &value
	}
	e.QuotaReservationID = u.chargeReservation
	if charge := u.pendingCharge; charge != nil {
		u.pendingCharge = nil
		if st := s.singleChargeStore(); st != nil {
			err := st.FinalizeDurableCharge(ctx, u.internalEventID, e, v, uncertain, *charge)
			if err == nil {
				return true, nil
			}
			// Nothing committed (or the commit is unknown). The observation
			// is still recorded: the event, its valuation and the receipt
			// in their own transaction, keyed on the receipt, whose final
			// fingerprint makes a repeat (or a commit that did happen) a
			// no-op and never a second event. The caller then settles the
			// reservation in its own transactions, as without the flag; a
			// settlement that did commit is not repeated, since only an
			// open reservation moves its counters. What stays open is the
			// recovery worker's.
			u.pendingCharge = charge
			s.log.WarnContext(ctx, "single_charge_fallback", "internal_event_id", u.internalEventID, "error", err)
			// The fallback gets the usage write's own bound, never less
			// than the admission bound the single charge just had: a
			// shorter one would almost surely fail too.
			fallback, cancel := s.usageWriteContext(context.WithoutCancel(ctx))
			cancel = s.watchStep(fallback, "single_charge_fallback", cancel)
			defer cancel()
			return true, st.FinalizeDurableUsage(fallback, u.internalEventID, e, v, uncertain)
		}
		u.pendingCharge = charge
	}
	return true, s.usageRepository().FinalizeDurableUsage(ctx, u.internalEventID, e, v, uncertain)
}

// Durable finalization keeps the admission estimate and proven zeroes even
// when detailed usage valuation is disabled.
func (u *usageState) durableValuationRequired(reason string) bool {
	return u.durable != nil && (reason == providerErrorNotBilled || reason == cacheHitZeroCost ||
		reason == subscriptionCoveredIndeterminate || usagerepo.IsIndeterminateValuation(reason))
}

// singleChargeStore is the store that commits a quota settlement with its
// receipt: one PostgreSQL store serving both the usage and the
// quota repositories. Any other combination keeps the separate writes.
func (s *Server) singleChargeStore() *store.Store {
	usage, ok := s.usageRepository().(*store.Store)
	if !ok || usage == nil {
		return nil
	}
	if quota, ok := s.quotaRepository().(*store.Store); !ok || quota != usage {
		return nil
	}
	return usage
}

// resumeDurableCharges is the recovery pass of the single charge:
// receipts whose linked reservation stayed open after their
// owner finished or was lost. It runs after the lease pass, also with the
// flag turned off: only receipts linked while it was on are resumed.
func (s *Server) resumeDurableCharges(ctx context.Context) {
	c := s.config.Load()
	st := s.singleChargeStore()
	if c == nil || st == nil {
		return
	}
	settings := c.ChargeAccounting.Effective()
	queryCtx, cancel := s.backgroundStoreContext(ctx, 20*time.Second)
	n, err := st.ResumeDurableCharges(queryCtx, settings.RecoveryBatch, time.Duration(settings.RecoveryGraceSeconds)*time.Second)
	cancel()
	if err != nil && ctx.Err() == nil {
		// gateway:problem-policy background worker; the next pass retries and no client response depends on it
		s.log.ErrorContext(ctx, "charge_recovery_failed", "error", err)
	}
	if n > 0 {
		s.log.InfoContext(ctx, "charge_recovery", "resumed", n)
	}
}

// The worker remains active when the flag is turned off: already committed
// pending receipts still need reconciliation. It performs no provider I/O.
func (s *Server) StartDurableUsageRecovery(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer corekit.RecoverWorker(s.log, "StartDurableUsageRecovery")
		defer close(done)
		runDurableUsageRecovery(ctx, func() {
			if s.usageRepository() != nil && !s.Panicked() {
				s.renewDurableLeases(ctx)
			}
		}, func() {
			if s.usageRepository() != nil && !s.Panicked() {
				queryCtx, cancel := s.backgroundStoreContext(ctx, 5*time.Second)
				n, err := s.usageRepository().ReconcileDurableUsage(queryCtx, 500)
				cancel()
				if err != nil && ctx.Err() == nil {
					s.log.ErrorContext(ctx, "durable_recovery_failed", "error", err)
				} else if n > 0 {
					s.log.InfoContext(ctx, "durable_recovery", "indeterminate", n)
				}
				s.resumeDurableCharges(ctx)
			}
		})
	}()
	return done
}

// Keep scheduling separate from database I/O so the production cadence and
// shutdown can be exercised with a controlled clock. The callbacks retain the
// real store operations and their bounded contexts above.
func runDurableUsageRecovery(ctx context.Context, renew, reconcile func()) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	renewal := time.NewTicker(store.DurableUsageLease / 3)
	defer renewal.Stop()
	// Renew before recovery, including a worker restart with live handlers.
	renewNow, reconcileNow := true, true
	for {
		if ctx.Err() != nil {
			return
		}
		if renewNow {
			renew()
		}
		if reconcileNow {
			reconcile()
		}
		renewNow, reconcileNow = false, false
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			reconcileNow = true
		case <-renewal.C:
			renewNow = true
		}
	}
}
