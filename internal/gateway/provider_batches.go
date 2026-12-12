package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Provider-native batches (provider_batches).
//
// A batch whose lines all name aliases with batch: provider of one provider
// is sent to that provider's own batch API instead of being run line by
// line. The gateway's pipeline still decides everything about each line, in
// two passes that stop at, and resume from, the provider call:
//
//   - staging runs each line through the pipeline as the line-by-line
//     engine would. Authentication, the mandatory system prompt, guardrails
//     (a block refuses the line, which is never sent; a mask changes what is
//     sent), request overrides, translation and the budget and token
//     admission all run. At the provider call the pipeline is stopped: the
//     request it would send is kept for the upload, and the reservation
//     made for the line stays open as its hold. The whole file's worst case
//     is held this way before anything is uploaded; a line the budget
//     refuses refuses the file.
//   - replay runs each line again once the provider batch ended, with the
//     provider's result for it standing in for the provider call. Output
//     guardrails, the translation back to the OpenAI or Anthropic shape, the
//     usage ledger and its valuation at the batch tier all run, and the
//     line's hold is settled on its own measured usage. The result file is
//     therefore the one the line-by-line engine would have written.
//
// There is no fallback inside a provider batch: the alias has one target,
// and a failed provider job falls back to the line-by-line engine only with
// provider_batches.on_failure gateway.

// errWorkWaiting reports leased work that is waiting on someone else (a
// provider batch between polls): the lease is released and the work is due
// again at its next poll. Neither a failure nor an interruption.
var errWorkWaiting = errors.New("work waiting on the provider")

type providerBatchNextKey struct{}
type providerBatchCallKey struct{}

// providerBatchCall is what one pipeline pass of a provider batch line
// does at the provider call. It belongs to one internalCall: nested calls
// (a moderation guardrail, embeddings) are ordinary calls.
type providerBatchCall struct {
	provider string
	stage    bool

	mu sync.Mutex
	// Staging: what the pipeline would have sent, and the reservation it
	// made for the line.
	captured    bool
	path        string
	wire        []byte
	reservation string

	// Replay: the provider's result for the line, and the hold to settle.
	wirePath string
	status   int
	body     []byte
	billed   bool
	hold     string
	// quiet marks a replay whose hold an earlier replay already settled
	// (it stopped before storing the line's result): it rebuilds the
	// result and records no second usage event or receipt.
	quiet bool

	// foreign is a provider call other than the line's own, which a pass
	// never sends; served is the line's own call, answered by the hook.
	foreign, served bool
}

func providerBatchCallOf(ctx context.Context) *providerBatchCall {
	call, _ := ctx.Value(providerBatchCallKey{}).(*providerBatchCall)
	return call
}

// asProviderBatchCall marks the next internalCall of ctx as a pass of a
// provider batch line.
func asProviderBatchCall(ctx context.Context, call *providerBatchCall) context.Context {
	return context.WithValue(ctx, providerBatchNextKey{}, call)
}

// innerProviderBatchCall moves the mark of the next call onto the inner
// context of one internalCall, and clears it for every other call.
func innerProviderBatchCall(ctx, inner context.Context) context.Context {
	call, _ := ctx.Value(providerBatchNextKey{}).(*providerBatchCall)
	return context.WithValue(context.WithValue(inner, providerBatchNextKey{}, (*providerBatchCall)(nil)), providerBatchCallKey{}, call)
}

// providerBatchStaging reports a staging pass.
func providerBatchStaging(r *http.Request) bool {
	call := providerBatchCallOf(r.Context())
	return call != nil && call.stage
}

// providerBatchQuiet reports a pass that records no usage event, receipt or
// span: staging (nothing was sent) and a replay of an already settled line.
func providerBatchQuiet(r *http.Request) bool {
	call := providerBatchCallOf(r.Context())
	return call != nil && (call.stage || call.quiet)
}

// providerBatchReplay reports a replay pass: the answer is the provider
// batch's, priced at the batch tier.
func providerBatchReplay(r *http.Request) bool {
	call := providerBatchCallOf(r.Context())
	return call != nil && !call.stage
}

// providerBatchPass is any pass of a provider batch line: no cache is read
// or written, since the line's answer must be the provider batch's.
func providerBatchPass(r *http.Request) bool { return providerBatchCallOf(r.Context()) != nil }

// stagedResponse ends a staging pass at the provider call. A client error
// is neither retried nor cached, opens no circuit and runs no output
// guardrail; whatever the pipeline answers after it is not used.
func stagedResponse() *http.Response {
	return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"type":"invalid_request_error","code":"provider_batch_staged","message":"staged for a provider batch"}}`))}
}

// providerBatchRouteChanged answers a provider call a pass does not
// expect: the alias no longer routes the line where it was staged.
func providerBatchRouteChanged() *http.Response {
	return &http.Response{StatusCode: http.StatusBadGateway, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"type":"api_error","code":"provider_batch_route_changed","message":"the alias no longer routes this batch line to its provider batch"}}`))}
}

// interceptProviderBatch answers every provider call of a provider batch
// pass: nothing a pass does ever reaches a provider. Nested calls (a
// moderation guardrail, a judge) are other internalCalls, without the mark.
// A call that is not the line's own (the alias now routes elsewhere) is
// answered as a route change and recorded as foreign.
func (s *Server) interceptProviderBatch(ctx context.Context, call *providerBatchCall, p *config.Provider, method, path string, payload []byte) (*http.Response, bool) {
	call.mu.Lock()
	defer call.mu.Unlock()
	if p == nil || p.ID != call.provider || method != http.MethodPost || !call.stage && path != call.wirePath {
		call.foreign = true
		if u, _ := ctx.Value(usageContextKey{}).(*usageState); !call.stage && u != nil && u.quota != nil {
			// The adopted hold is decided by the replay's caller, from
			// what the provider did, not settled as a refused request.
			u.quota.async = true
		}
		return providerBatchRouteChanged(), true
	}
	if call.stage {
		if !call.captured {
			call.captured, call.path, call.wire = true, path, append([]byte(nil), payload...)
			if u, _ := ctx.Value(usageContextKey{}).(*usageState); u != nil && u.quota != nil && u.quota.reservation != nil {
				// The reservation outlives this pass: it is the line's hold,
				// settled when the result is replayed.
				call.reservation = u.quota.reservation.ID
				u.quota.async = true
			}
		}
		return stagedResponse(), true
	}
	call.served = true
	if call.billed {
		// The provider ran the line: an attempt, as if it went out now.
		s.durableAttemptStarted(ctx)
	}
	return &http.Response{StatusCode: call.status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(call.body))}, true
}

// --- creation ---

// providerBatchTarget decides the mode of a new batch: provider when the
// flag is on and every model of the file is an alias with batch: provider
// of one provider. A file mixing such aliases with others is refused, so a
// client never gets a silent mix of prices.
func providerBatchTarget(c *config.Config, models []string) (*config.Provider, error) {
	if !c.Features["provider_batches"] {
		return nil, nil
	}
	var provider *config.Provider
	native := 0
	for _, alias := range models {
		m, ok := c.ResolveModel(alias)
		if !ok || m.Batch != config.BatchModeProvider || len(m.Targets) != 1 {
			continue
		}
		native++
		for i := range c.Providers {
			if c.Providers[i].ID != m.Targets[0].Provider {
				continue
			}
			if provider != nil && provider.ID != c.Providers[i].ID {
				return nil, errors.New("a provider batch goes to one provider: split the file by provider")
			}
			provider = &c.Providers[i]
		}
	}
	switch {
	case native == 0:
		return nil, nil
	case native != len(models) || provider == nil:
		return nil, errors.New("every model of a provider batch must be an alias with batch: provider; split the file")
	}
	return provider, nil
}

// --- the leased job ---

func (s *Server) executeProviderBatch(ctx context.Context, b store.Batch) error {
	c := s.config.Load()
	if !c.Features["provider_batches"] && b.Phase == "staging" && b.Status != "cancelling" {
		// Turned off before anything was uploaded: the file runs line by
		// line, as every batch does without the flag.
		if err := s.releaseBatchHolds(ctx, b); err != nil {
			return err
		}
		if err := s.store.SwitchBatchToGateway(ctx, b.ID); err != nil {
			return err
		}
		return s.executeBatch(ctx, b.ID)
	}
	provider := providerByID(c, b.ProviderID)
	switch b.Phase {
	case "staging":
		if b.Status == "cancelling" {
			return s.closeUnsubmitted(ctx, b, "cancelled", "")
		}
		if time.Now().After(b.ExpiresAt) {
			return s.closeUnsubmitted(ctx, b, "expired", "")
		}
		if provider == nil || config.QuotaConnection(*provider) != b.ProviderConnection {
			return s.closeUnsubmitted(ctx, b, "failed", "the provider of this batch is no longer configured")
		}
		if !s.keyStillActive(ctx, b.KeyID) {
			return s.closeUnsubmitted(ctx, b, "failed", "the key that created this batch is no longer active")
		}
		// A cancel asked meanwhile keeps its state.
		if err := s.store.MarkProviderBatchRunning(ctx, b.ID); err != nil {
			return err
		}
		refused, err := s.stageProviderBatch(ctx, b)
		if err != nil {
			return err
		}
		if refused != "" {
			return s.closeUnsubmitted(ctx, b, "failed", refused)
		}
		if ctx.Err() != nil {
			return nil
		}
		ok, err := s.store.SetBatchPhase(ctx, b.ID, "staging", "submitting")
		if err != nil {
			return err
		}
		if !ok {
			// Cancelled while staging: nothing was uploaded.
			if fresh, err := s.store.GetBatch(ctx, b.ID, ""); err == nil && fresh.Status == "cancelling" {
				return s.closeUnsubmitted(ctx, fresh, "cancelled", "")
			}
			return store.ErrBatchClosed
		}
		b.Phase = "submitting"
		fallthrough
	case "submitting":
		return s.submitProviderBatch(ctx, c, provider, b)
	case "submitted":
		return s.pollProviderBatch(ctx, c, provider, b)
	case "collecting":
		// Resumed while collecting: the provider's state says how it ended.
		closing := ""
		if adapter := batchAdapterFor(provider); adapter != nil && provider != nil && config.QuotaConnection(*provider) == b.ProviderConnection {
			st, err := adapter.poll(ctx, s, provider, b)
			if err != nil {
				return s.waitOrGiveUp(ctx, b, c.ProviderBatches.Effective(), provider, time.Now().Add(time.Duration(c.ProviderBatches.Effective().PollSeconds)*time.Second), "")
			}
			closing = st.closing
			if st.failed {
				closing = "failed"
			}
		}
		return s.collectProviderBatch(ctx, c, provider, b, closing)
	}
	return fmt.Errorf("provider batch in unknown phase %q", b.Phase)
}

func providerByID(c *config.Config, id string) *config.Provider {
	for i := range c.Providers {
		if c.Providers[i].ID == id {
			return &c.Providers[i]
		}
	}
	return nil
}

// stageProviderBatch stages every pending line. refused names why the file
// cannot go to the provider at all (a budget refusal): the caller releases
// what was held.
func (s *Server) stageProviderBatch(ctx context.Context, b store.Batch) (refused string, err error) {
	// A replica that crashed between a line's reservation and its staging
	// row left a hold nobody records: release it before staging again.
	if err := s.releaseOrphanHolds(ctx, b); err != nil {
		return "", err
	}
	pending, err := s.store.UnstagedBatchItems(ctx, b.ID)
	if err != nil {
		return "", err
	}
	caller := batchCaller(b)
	var mu sync.Mutex
	var stop atomic.Bool
	var firstErr error
	work := make(chan store.BatchItem)
	var wg sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func() {
			defer corekit.RecoverWorker(s.log, "stageProviderBatch")
			defer wg.Done()
			for it := range work {
				if stop.Load() {
					continue
				}
				why, err := s.stageLine(ctx, b, caller, it)
				if why != "" || err != nil {
					stop.Store(true)
					mu.Lock()
					if refused == "" && firstErr == nil {
						refused, firstErr = why, err
					}
					mu.Unlock()
				}
			}
		}()
	}
	for _, it := range pending {
		if stop.Load() || s.stopping() || ctx.Err() != nil || !s.waitWhilePanicked(ctx) {
			break
		}
		select {
		case work <- it:
		case <-ctx.Done():
		}
	}
	close(work)
	wg.Wait()
	if firstErr != nil {
		return "", firstErr
	}
	if refused == "" && (s.stopping() || ctx.Err() != nil) {
		return "", errWorkInterrupted
	}
	return refused, nil
}

func batchCaller(b store.Batch) *config.Key {
	return &config.Key{ID: b.KeyID, Principal: "batch:" + b.ID, Kind: "service_account", Team: b.TeamID, AllowedModels: b.Models, Scopes: []string{"route:" + batchCapability(b.Endpoint)}}
}

func batchLineRequestID(b store.Batch, line int) string {
	return "batch." + b.ID + "." + strconv.Itoa(line)
}

// stageLine runs one line through the pipeline up to the provider call.
func (s *Server) stageLine(ctx context.Context, b store.Batch, caller *config.Key, it store.BatchItem) (string, error) {
	requestID := batchLineRequestID(b, it.Line)
	call := &providerBatchCall{provider: b.ProviderID, stage: true}
	lineCtx := withInternalCustomer(ctx, b.TeamID, store.CustomerIdentity{Org: b.CustomerOrg, Team: b.CustomerTeam, Member: b.CustomerMember}, b.KeyID)
	rec := s.internalCall(asProviderBatchCall(asBatchLine(lineCtx, b.ID), call), "POST", b.Endpoint, it.Body, caller, requestID)
	if ctx.Err() != nil {
		s.releaseHold(call.reservation)
		return "", nil
	}
	if call.foreign {
		// The alias routes elsewhere than the batch's provider now: the
		// file cannot go to that provider batch as it was created.
		s.releaseHold(call.reservation)
		return "the alias of line " + strconv.Itoa(it.Line) + " no longer routes to the batch's provider; nothing was sent", nil
	}
	if call.captured {
		ok, err := s.store.StageBatchItem(context.WithoutCancel(ctx), b.ID, store.StagedBatchItem{Line: it.Line, ReservationID: call.reservation, WirePath: call.path, Wire: call.wire})
		if err != nil || !ok {
			s.releaseHold(call.reservation)
			return "", errors.Join(err, store.ErrBatchClosed)
		}
		return "", nil
	}
	// The pipeline answered before the provider call: the line is refused
	// (a guardrail, an invalid request), or the budget refuses the file.
	if rec.Header().Get("X-Gateway-Quota-Policy") != "" || rec.Code == http.StatusTooManyRequests || rec.Code == http.StatusPaymentRequired {
		return "the file's worst case does not fit the remaining budget or token limits; nothing was sent (line " + strconv.Itoa(it.Line) + ": " + evaltypes.ProblemCode(rec.Body.Bytes()) + ")", nil
	}
	if problemCodeOf(rec.Body.Bytes()) == cacheOnlyMissCode {
		// A cache-only key or request never reaches a provider, a provider
		// batch included: retrying the line later would refuse it again.
		return "line " + strconv.Itoa(it.Line) + " is cache-only and cannot be sent to a provider batch; nothing was sent", nil
	}
	if rec.Code >= 500 {
		// Storage or admission unavailable: the batch stays resumable and
		// staging goes on later from this line.
		s.log.WarnContext(ctx, "provider_batch_line_not_staged", "batch", b.ID, "line", it.Line, "status_code", rec.Code, "code", evaltypes.ProblemCode(rec.Body.Bytes()))
		return "", errWorkInterrupted
	}
	result := store.BatchItem{BatchID: b.ID, Line: it.Line, Code: rec.Code, Request: requestID, Status: "failed", Error: evaltypes.ProblemCode(rec.Body.Bytes())}
	if rec.Code < 400 {
		// Answered without a provider call (a cached or a refused-as-200
		// answer): kept as its own result.
		result.Status, result.Error = "completed", ""
	}
	if json.Valid(rec.Body.Bytes()) {
		result.Response = append(json.RawMessage{}, rec.Body.Bytes()...)
	}
	return "", s.persistResult(ctx, func(ctx context.Context) error { return s.store.FinishBatchItem(ctx, result) })
}

// failProviderBatch ends a provider batch the lease runner gives up on
// after an unexpected error. Holds of lines never uploaded are released;
// those of an upload that may have happened are kept for reconciliation.
func (s *Server) failProviderBatch(ctx context.Context, b store.Batch, reason string) error {
	staged, err := s.store.StagedBatchItems(ctx, b.ID)
	if err != nil {
		return err
	}
	unsent := b.Phase == "staging" || b.Phase == "submitting" && b.ProviderMeta == nil
	for _, it := range staged {
		if unsent {
			s.releaseHold(it.ReservationID)
		} else {
			s.holdUnknown(it.ReservationID)
		}
	}
	if err := s.releaseOrphanHolds(ctx, b); err != nil {
		return err
	}
	return s.store.SetBatchStatus(ctx, b.ID, "failed", reason)
}

// releaseHold releases a hold whose line was never sent.
func (s *Server) releaseHold(id string) {
	if id == "" || s.quotaRepository() == nil {
		return
	}
	ctx, cancel := s.backgroundStoreContext(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.quotaRepository().SettleQuotaTokens(ctx, id, nil, false, true); err != nil {
		s.log.Error("provider_batch_hold_release_failed", "reservation_id", id, "error", err)
	}
}

// holdUnknown keeps a hold whose line may have run, for reconciliation.
func (s *Server) holdUnknown(id string) {
	if id == "" || s.quotaRepository() == nil {
		return
	}
	ctx, cancel := s.backgroundStoreContext(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.quotaRepository().SettleQuotaTokens(ctx, id, nil, false, false); err != nil {
		s.log.Error("provider_batch_hold_unknown_failed", "reservation_id", id, "error", err)
	}
}

// releaseBatchHolds releases the holds of every staged line still pending.
func (s *Server) releaseBatchHolds(ctx context.Context, b store.Batch) error {
	staged, err := s.store.StagedBatchItems(ctx, b.ID)
	if err != nil {
		return err
	}
	for _, it := range staged {
		s.releaseHold(it.ReservationID)
	}
	return s.releaseOrphanHolds(ctx, b)
}

// releaseOrphanHolds releases open reservations of this batch's lines that
// no staged line records.
func (s *Server) releaseOrphanHolds(ctx context.Context, b store.Batch) error {
	ids, err := s.store.OrphanBatchHolds(ctx, b.ID)
	if err != nil {
		return err
	}
	for _, id := range ids {
		s.releaseHold(id)
	}
	return nil
}

// closeUnsubmitted ends a batch nothing of which went to the provider:
// every hold is released.
func (s *Server) closeUnsubmitted(ctx context.Context, b store.Batch, status, reason string) error {
	if err := s.releaseBatchHolds(ctx, b); err != nil {
		return err
	}
	return s.store.SetBatchStatus(context.WithoutCancel(ctx), b.ID, status, reason)
}

// submitProviderBatch uploads the staged lines and creates the provider
// batch. A batch found here already submitting, with no provider batch
// recorded, may or may not exist at the provider: it is never uploaded a
// second time, except where the provider deduplicates the create
// (Bedrock's client request token).
func (s *Server) submitProviderBatch(ctx context.Context, c *config.Config, p *config.Provider, b store.Batch) error {
	// The state right before the upload: a cancel asked while the lines
	// were staged stops it here.
	fresh, err := s.store.GetBatch(ctx, b.ID, "")
	if err != nil {
		return err
	}
	b = fresh
	staged, err := s.store.StagedBatchItems(ctx, b.ID)
	if err != nil {
		return err
	}
	resumed := b.ProviderMeta != nil
	adapter := batchAdapterFor(p)
	switch {
	case resumed && (adapter == nil || !adapter.idempotentSubmit()):
		// An earlier owner began the upload and stopped before recording
		// a provider batch: what it created is unknown.
		return s.submissionUnknown(ctx, b, staged)
	case b.Status == "cancelling" && !resumed:
		return s.closeUnsubmitted(ctx, b, "cancelled", "")
	case len(staged) == 0 && !resumed:
		// Every line was refused before upload.
		return s.finishProviderBatch(ctx, b, "")
	case p == nil || config.QuotaConnection(*p) != b.ProviderConnection || adapter == nil:
		if resumed {
			return s.submissionUnknown(ctx, b, staged)
		}
		return s.closeUnsubmitted(ctx, b, "failed", "the provider of this batch is no longer configured")
	}
	if !s.waitWhilePanicked(ctx) {
		return nil
	}
	if !resumed {
		if err := s.store.NoteProviderPoll(ctx, b.ID, "submitting", json.RawMessage(`{"started":true}`), time.Now()); err != nil {
			return err
		}
	}
	id, meta, err := adapter.submit(ctx, s, p, b, staged)
	var refused *batchSubmitRefused
	switch {
	case errors.As(err, &refused) && resumed:
		// A repeated create refused (a duplicate past the provider's
		// idempotency window) proves nothing about the first one.
		s.log.WarnContext(ctx, "provider_batch_resubmit_refused", "batch", b.ID, "provider", p.ID, "reason", refused.reason)
		return s.submissionUnknown(ctx, b, staged)
	case errors.As(err, &refused):
		s.log.WarnContext(ctx, "provider_batch_submit_refused", "batch", b.ID, "provider", p.ID, "reason", refused.reason)
		return s.providerJobFailed(ctx, c, b, "the provider refused the batch: "+refused.reason)
	case err != nil && adapter.idempotentSubmit() && time.Now().Before(b.ExpiresAt):
		// The create is deduplicated: the next sweep tries it again.
		s.log.WarnContext(ctx, "provider_batch_submit_retry", "batch", b.ID, "provider", p.ID, "error", upstreamCause(err))
		return errWorkInterrupted
	case err != nil:
		s.log.ErrorContext(ctx, "provider_batch_submit_uncertain", "batch", b.ID, "provider", p.ID, "error", upstreamCause(err))
		return s.submissionUnknown(ctx, b, staged)
	}
	next := time.Now().Add(time.Duration(c.ProviderBatches.Effective().PollSeconds) * time.Second)
	if err := s.persistResult(ctx, func(ctx context.Context) error {
		return s.store.RecordProviderSubmission(ctx, b.ID, id, meta, next)
	}); err != nil {
		s.log.ErrorContext(ctx, "provider_batch_submission_not_stored", "batch", b.ID, "provider", p.ID, "error", err)
		return err
	}
	s.log.InfoContext(ctx, "provider_batch_submitted", "batch", b.ID, "provider", p.ID, "lines", len(staged))
	return errWorkWaiting
}

// submissionUnknown ends a batch whose upload outcome is unknown: the
// lines may run at the provider, so their holds are kept as unknown for
// reconciliation and nothing is uploaded again.
func (s *Server) submissionUnknown(ctx context.Context, b store.Batch, staged []store.StagedBatchItem) error {
	for _, it := range staged {
		s.holdUnknown(it.ReservationID)
	}
	return s.store.SetBatchStatus(context.WithoutCancel(ctx), b.ID, "failed", "the provider batch upload stopped before its outcome was known; its holds are kept for reconciliation and nothing was uploaded again")
}

// providerJobFailed handles a provider job that failed as a whole before
// any line ran: its holds are released, and the file runs line by line
// only with provider_batches.on_failure gateway.
func (s *Server) providerJobFailed(ctx context.Context, c *config.Config, b store.Batch, reason string) error {
	if err := s.releaseBatchHolds(ctx, b); err != nil {
		return err
	}
	if c.ProviderBatches.Effective().OnFailure == "gateway" && b.Status != "cancelling" {
		s.log.InfoContext(ctx, "provider_batch_fallback_gateway", "batch", b.ID, "reason", reason)
		if err := s.store.SwitchBatchToGateway(ctx, b.ID); err != nil {
			return err
		}
		return s.executeBatch(ctx, b.ID)
	}
	status := "failed"
	if b.Status == "cancelling" {
		status = "cancelled"
	}
	return s.store.SetBatchStatus(context.WithoutCancel(ctx), b.ID, status, reason)
}

// pollProviderBatch asks the provider about a submitted batch once.
func (s *Server) pollProviderBatch(ctx context.Context, c *config.Config, p *config.Provider, b store.Batch) error {
	settings := c.ProviderBatches.Effective()
	next := time.Now().Add(time.Duration(settings.PollSeconds) * time.Second)
	if p == nil || config.QuotaConnection(*p) != b.ProviderConnection || batchAdapterFor(p) == nil {
		// The account it was sent on is gone or changed: no other account
		// is asked. It waits, and past max_wait_hours its holds are kept.
		return s.waitOrGiveUp(ctx, b, settings, nil, next, "the provider of this batch is no longer configured")
	}
	adapter := batchAdapterFor(p)
	if b.Status == "cancelling" && !b.CancelSent {
		if err := adapter.cancel(ctx, s, p, b); err != nil {
			// Asked once: the batch then runs to its end at the provider
			// and what ran is collected and settled, paced as usual.
			s.log.WarnContext(ctx, "provider_batch_cancel_failed", "batch", b.ID, "provider", p.ID, "error", upstreamCause(err))
		}
		if err := s.store.NoteProviderCancelSent(ctx, b.ID); err != nil {
			return err
		}
	}
	st, err := adapter.poll(ctx, s, p, b)
	if err != nil {
		s.log.WarnContext(ctx, "provider_batch_poll_failed", "batch", b.ID, "provider", p.ID, "error", upstreamCause(err))
		return s.waitOrGiveUp(ctx, b, settings, p, next, "")
	}
	if !st.ended {
		if err := s.store.NoteProviderPoll(ctx, b.ID, st.state, st.meta, next); err != nil {
			return err
		}
		return s.waitOrGiveUp(ctx, b, settings, p, time.Time{}, "")
	}
	if err := s.store.NoteProviderPoll(ctx, b.ID, st.state, st.meta, time.Now()); err != nil {
		return err
	}
	closing := st.closing
	if st.failed {
		if adapter.failedRanNothing() {
			// OpenAI fails a batch as a whole only when it refuses the
			// file: no line ran.
			return s.providerJobFailed(ctx, c, b, "the provider batch failed: "+st.detail)
		}
		// Elsewhere a failed job may have run some lines: what came back
		// is collected and the rest is held for reconciliation.
		closing = "failed"
		b.Error = "the provider batch failed: " + st.detail
	}
	if ok, err := s.store.SetBatchPhase(ctx, b.ID, "submitted", "collecting"); err != nil || !ok {
		return errors.Join(err, store.ErrBatchClosed)
	}
	if st.meta != nil {
		b.ProviderMeta = st.meta
	}
	return s.collectProviderBatch(ctx, c, p, b, closing)
}

// waitOrGiveUp schedules the next poll (a zero next keeps the one set), or
// past max_wait_hours asks the provider to stop and ends the batch, the
// holds of every line not collected kept as unknown.
func (s *Server) waitOrGiveUp(ctx context.Context, b store.Batch, settings config.ProviderBatchesConfig, p *config.Provider, next time.Time, reason string) error {
	if b.SubmittedAt != nil && time.Since(*b.SubmittedAt) > time.Duration(settings.MaxWaitHours)*time.Hour {
		if adapter := batchAdapterFor(p); adapter != nil {
			if err := adapter.cancel(ctx, s, p, b); err != nil {
				s.log.WarnContext(ctx, "provider_batch_cancel_failed", "batch", b.ID, "provider", p.ID, "error", upstreamCause(err))
			}
		}
		staged, err := s.store.StagedBatchItems(ctx, b.ID)
		if err != nil {
			return err
		}
		for _, it := range staged {
			s.holdUnknown(it.ReservationID)
		}
		if reason == "" {
			reason = "the provider batch did not end within provider_batches.max_wait_hours"
		}
		return s.store.SetBatchStatus(context.WithoutCancel(ctx), b.ID, "failed", reason+"; its holds are kept for reconciliation")
	}
	if !next.IsZero() {
		if err := s.store.ScheduleProviderPoll(ctx, b.ID, next); err != nil {
			return err
		}
	}
	return errWorkWaiting
}

// collectProviderBatch downloads the results and replays each staged line.
// closing is the status the batch ends in when the provider ended it early
// (cancelled, expired, failed); "" for one that ran to its end.
func (s *Server) collectProviderBatch(ctx context.Context, c *config.Config, p *config.Provider, b store.Batch, closing string) error {
	settings := c.ProviderBatches.Effective()
	if p == nil || config.QuotaConnection(*p) != b.ProviderConnection || batchAdapterFor(p) == nil {
		return s.waitOrGiveUp(ctx, b, settings, nil, time.Now().Add(time.Hour), "the provider of this batch is no longer configured")
	}
	staged, err := s.store.StagedBatchItems(ctx, b.ID)
	if err != nil {
		return err
	}
	if closing == "" && b.Status == "cancelling" {
		closing = "cancelled"
	}
	pending := make(map[int]store.StagedBatchItem, len(staged))
	for _, it := range staged {
		pending[it.Line] = it
	}
	caller := batchCaller(b)
	type job struct {
		item store.StagedBatchItem
		res  *providerLineResult
	}
	work := make(chan job)
	var wg sync.WaitGroup
	var unsaved atomic.Bool
	for worker := 0; worker < 2; worker++ {
		wg.Add(1)
		go func() {
			defer corekit.RecoverWorker(s.log, "collectProviderBatch")
			defer wg.Done()
			for j := range work {
				if s.stopping() {
					unsaved.Store(true)
					continue
				}
				// A panic in one replay leaves that line pending, never
				// lost, and the worker goes on with the next one.
				func() {
					defer func() {
						if recover() != nil {
							unsaved.Store(true)
							s.log.Error("provider_batch_replay_panicked", "batch", b.ID, "line", j.item.Line)
						}
					}()
					if s.replayLine(ctx, b, caller, j.item, j.res, closing) != nil {
						unsaved.Store(true)
					}
				}()
			}
		}()
	}
	send := func(j job) error {
		if !s.waitWhilePanicked(ctx) {
			return ctx.Err()
		}
		select {
		case work <- j:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	// Each result is replayed as it is read: the file is never held whole.
	// A line already finished (an earlier, interrupted collect) or not of
	// this batch is skipped; a line named twice is replayed once.
	streamErr := batchAdapterFor(p).results(ctx, s, p, b, staged, func(line int, res *providerLineResult) error {
		it, ok := pending[line]
		if !ok {
			return nil
		}
		delete(pending, line)
		return send(job{item: it, res: res})
	})
	if streamErr == nil {
		// The provider gave no word on these lines.
		for _, it := range staged {
			if _, missing := pending[it.Line]; missing {
				if err := send(job{item: it}); err != nil {
					break
				}
			}
		}
	}
	close(work)
	wg.Wait()
	if ctx.Err() != nil {
		return nil
	}
	if streamErr != nil {
		// What was read is replayed and stored; the rest is read again on
		// the next attempt.
		s.log.WarnContext(ctx, "provider_batch_results_failed", "batch", b.ID, "provider", p.ID, "error", upstreamCause(streamErr))
		return s.waitOrGiveUp(ctx, b, settings, p, time.Now().Add(time.Duration(settings.PollSeconds)*time.Second), "")
	}
	if unsaved.Load() {
		return errWorkInterrupted
	}
	return s.finishProviderBatch(ctx, b, closing)
}

// holdOpen says whether a line's hold is still open.
func (s *Server) holdOpen(ctx context.Context, id string) (bool, error) {
	opener, ok := s.quotaRepository().(interface {
		OpenQuotaReservation(ctx context.Context, id string) (*store.QuotaReservation, error)
	})
	if !ok || id == "" {
		return false, nil
	}
	_, err := opener.OpenQuotaReservation(ctx, id)
	if errors.Is(err, store.ErrIdentityNotFound) {
		return false, nil
	}
	return err == nil, err
}

// replayLine runs one line's provider result through the pipeline, or ends
// a line the provider never ran (cancelled, expired) and releases its hold.
func (s *Server) replayLine(ctx context.Context, b store.Batch, caller *config.Key, it store.StagedBatchItem, res *providerLineResult, closing string) error {
	requestID := batchLineRequestID(b, it.Line)
	if res == nil || res.kind != "result" {
		code := "batch_result_missing"
		switch {
		case res != nil && res.kind == "canceled", res == nil && closing == "cancelled":
			code = "batch_cancelled"
		case res != nil && res.kind == "expired", res == nil && closing == "expired":
			code = "batch_expired"
		}
		if code == "batch_result_missing" {
			// The provider ended the batch without a word on this line: it
			// may have run, so its hold is kept for reconciliation.
			s.holdUnknown(it.ReservationID)
		} else {
			s.releaseHold(it.ReservationID)
		}
		result := store.BatchItem{BatchID: b.ID, Line: it.Line, Request: requestID, Status: "failed", Error: code}
		return s.persistResult(ctx, func(ctx context.Context) error { return s.store.FinishBatchItem(ctx, result) })
	}
	call := &providerBatchCall{provider: b.ProviderID, wirePath: it.WirePath, status: res.status, body: res.body, billed: res.status < 400, hold: it.ReservationID}
	if it.ReservationID != "" {
		open, err := s.holdOpen(ctx, it.ReservationID)
		if err != nil {
			return err
		}
		if !open {
			// An earlier replay settled it and stopped before storing the
			// result: the result is rebuilt, nothing is recorded twice.
			call.quiet, call.hold = true, ""
		}
	}
	if err := s.executeBatchItem(asProviderBatchCall(ctx, call), b, caller, store.BatchItem{Line: it.Line, CustomID: it.CustomID, Body: it.Body}); err != nil {
		return err
	}
	if !call.served && call.hold != "" {
		// The pipeline stopped before the provider's answer (the alias was
		// removed or now routes elsewhere): a line the provider ran stays
		// held for reconciliation, one it refused is released.
		if call.billed {
			s.holdUnknown(call.hold)
		} else {
			s.releaseHold(call.hold)
		}
	}
	return nil
}

// finishProviderBatch closes a collected batch with its result files; one
// the provider ended early keeps the results of the lines that ran.
func (s *Server) finishProviderBatch(ctx context.Context, b store.Batch, closing string) error {
	if closing == "" {
		return s.finalizeBatch(b)
	}
	return s.finalizeBatchAs(b, closing)
}

// --- adapters ---

// providerLineResult is one line of a provider batch's results, keyed by
// the gateway's line: the provider's answer (kind "result", with the HTTP
// status the provider gives it, 200 for a success) or a line it never ran.
type providerLineResult struct {
	kind   string // result, canceled, expired
	status int
	body   []byte
}

type providerBatchStatus struct {
	state  string
	ended  bool
	failed bool
	// closing is cancelled or expired for a batch the provider ended
	// before every line ran.
	closing string
	detail  string
	meta    json.RawMessage
}

// batchSubmitRefused is a definite refusal of an upload: nothing exists at
// the provider.
type batchSubmitRefused struct{ reason string }

func (e *batchSubmitRefused) Error() string { return e.reason }

type providerBatchAdapter interface {
	// submit uploads the staged lines and creates the provider batch.
	submit(ctx context.Context, s *Server, p *config.Provider, b store.Batch, lines []store.StagedBatchItem) (string, json.RawMessage, error)
	poll(ctx context.Context, s *Server, p *config.Provider, b store.Batch) (providerBatchStatus, error)
	cancel(ctx context.Context, s *Server, p *config.Provider, b store.Batch) error
	// results reads every line's result; lines are the staged lines, in
	// file order, for a provider that may answer without the line's key.
	// emit gets each line's result as the files stream.
	results(ctx context.Context, s *Server, p *config.Provider, b store.Batch, lines []store.StagedBatchItem, emit lineEmitter) error
	// idempotentSubmit says a repeated create returns the first batch.
	idempotentSubmit() bool
	// failedRanNothing says a job the provider failed as a whole ran no
	// line, so its holds are released and on_failure applies.
	failedRanNothing() bool
}

func batchAdapterFor(p *config.Provider) providerBatchAdapter {
	if p == nil {
		return nil
	}
	switch p.BatchProtocol() {
	case "openai":
		return openAIBatches{}
	case "anthropic":
		return anthropicBatches{}
	case "gemini":
		return geminiBatches{}
	case "vertex":
		if p.Batch != nil {
			return vertexBatches{}
		}
	case "vertex_openai":
		if p.Batch != nil {
			return vertexPartnerBatches{}
		}
	case "bedrock":
		if p.Batch != nil {
			return bedrockBatches{}
		}
	}
	return nil
}

// providerLineKey is the gateway's own name for a line at the provider: the
// client's custom_id may hold characters a provider refuses.
func providerLineKey(line int) string { return "l" + strconv.Itoa(line) }

func lineOfKey(key string) (int, bool) {
	if !strings.HasPrefix(key, "l") {
		return 0, false
	}
	n, err := strconv.Atoi(key[1:])
	return n, err == nil && n > 0
}

// adoptProviderBatchHold makes the hold staged for a line the reservation
// its replay settles, exactly as if the request had just been admitted
// under it. A hold no longer open (settled by an earlier replay that
// stopped before storing its result, or reconciled) is not settled twice:
// the replay then runs without a reservation.
func (s *Server) adoptProviderBatchHold(r *http.Request, u *usageState, m *config.Model, capability string, payload []byte, wire *quotaWire, hold string) {
	if hold == "" {
		return
	}
	opener, ok := s.quotaRepository().(interface {
		OpenQuotaReservation(ctx context.Context, id string) (*store.QuotaReservation, error)
	})
	if !ok {
		return
	}
	ctx, cancel := s.admissionContext(r.Context())
	res, err := opener.OpenQuotaReservation(ctx, hold)
	cancel()
	if err != nil {
		if !errors.Is(err, store.ErrIdentityNotFound) {
			s.log.ErrorContext(r.Context(), "provider_batch_hold_lookup_failed", "reservation_id", hold, "error", err)
		}
		return
	}
	a, _ := quotaProfileWire(s.current(r), m, capability, payload, wire)
	u.quota = &quotaRequest{reservation: res, profile: capability, images: a.Images > 0, requestedTier: config.BatchServiceTier, imageTokens: a.ImageOutputs > 0}
}
