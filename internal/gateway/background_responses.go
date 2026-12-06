package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Budgeted Responses background mode (quota_background_responses).
// A background create answers before the model has produced anything, so
// its reservation cannot settle with the create answer. It stays open in a
// durable row bound to the provider's response (TrackBackgroundResponse),
// and is settled from the provider's own terminal response object by
// whichever replica sees it first: the client's GET or cancel, or the
// worker below. The store decides once (SettleBackgroundResponse), so a
// replica restart, a repeated GET or two replicas observing the same
// completion never charge twice.

// backgroundResponseStore is the PostgreSQL store's background tracking;
// another quota adapter does not have it, and the profile then keeps
// refusing background mode.
type backgroundResponseStore interface {
	TrackBackgroundResponse(ctx context.Context, b store.BackgroundResponse, poll, maxAge time.Duration) error
	BackgroundResponseFor(ctx context.Context, key, provider, upstream string) (store.BackgroundResponse, error)
	ClaimBackgroundResponses(ctx context.Context, limit int, poll, lease time.Duration) ([]store.BackgroundResponse, error)
	SettleBackgroundResponse(ctx context.Context, reservation string, o store.BackgroundOutcome) (string, error)
	ExpireBackgroundResponses(ctx context.Context, limit int) (int64, error)
	ReleaseBackgroundLease(ctx context.Context, reservation, lease string) error
	NoteBackgroundStatus(ctx context.Context, reservation, status string) error
	BackgroundResponseSummary(ctx context.Context, team string) (store.BackgroundResponseSummary, error)
}

// backgroundObservationLimit bounds the response object read to settle a
// background response. A larger object is relayed unchanged and left to the
// worker, which reads with the same bound, and then to expiry.
const backgroundObservationLimit = 8 << 20

// backgroundWorkerBatch is how many due responses one worker pass polls.
const backgroundWorkerBatch = 50

func (s *Server) backgroundResponses() backgroundResponseStore {
	if s.quotaRepository() == nil {
		return nil
	}
	st, _ := s.quotaRepository().(backgroundResponseStore)
	return st
}

// backgroundResponsesEnabled says whether budgets admit background mode.
func backgroundResponsesEnabled(c *config.Config) bool {
	return c.Features["quota_background_responses"] && c.Features["responses_lifecycle"] && c.Features["openai_responses"]
}

// backgroundInteractionsEnabled says whether budgets admit background
// interactions: the same tracking, for the Gemini Interactions API.
func backgroundInteractionsEnabled(c *config.Config) bool {
	return c.Features["quota_background_responses"] && c.Features["gemini_interactions"]
}

// backgroundPath is the provider route that reads a tracked object: a
// stored response on an OpenAI provider, a stored interaction on Gemini.
// The two never share a provider, so the protocol names the kind.
func backgroundPath(p *config.Provider, upstream string) string {
	if p.Protocol == "gemini" {
		return "/interactions/" + url.PathEscape(upstream)
	}
	return "/responses/" + url.PathEscape(upstream)
}

// backgroundKindEnabled says the tracking of this provider's kind is on.
func backgroundKindEnabled(c *config.Config, p *config.Provider) bool {
	if p.Protocol == "gemini" {
		return backgroundInteractionsEnabled(c)
	}
	return backgroundResponsesEnabled(c)
}

// responsesBackgroundRequested says whether a Responses body asks for
// background mode.
func responsesBackgroundRequested(payload []byte) bool {
	var body struct {
		Background *bool `json:"background"`
	}
	return json.Unmarshal(payload, &body) == nil && body.Background != nil && *body.Background
}

// trackBackgroundResponse binds the open reservation of a background create
// to the provider response it answered with. Only a create the provider
// accepted (queued or in progress) is tracked; anything else (an error, an
// answer already terminal) settles with the create answer as before. A
// binding that cannot be written leaves the reservation to that same
// settlement, which holds it as unknown: never released unproven.
func (s *Server) trackBackgroundResponse(r *http.Request, status int, raw []byte, providerID string) {
	u := usageFor(r)
	if u == nil || u.quota == nil || !u.quota.background || u.quota.responseValid || status < 200 || status >= 300 {
		return
	}
	st := s.backgroundResponses()
	if st == nil {
		return
	}
	var doc struct {
		ID     string `json:"id"`
		Object string `json:"object"`
		Status string `json:"status"`
	}
	if json.Unmarshal(raw, &doc) != nil || doc.Object != "response" && doc.Object != "interaction" || doc.Status != "queued" && doc.Status != "in_progress" || doc.ID == "" {
		return
	}
	upstream := doc.ID
	if ref, ok := s.unwrapResponseID(doc.ID); ok {
		if ref.Provider != providerID {
			return
		}
		upstream = ref.Upstream
	}
	if doc.Object == "interaction" {
		// The client's copy carries the signed ID; the provider's own is
		// what the worker reads later.
		ref, ok := s.unwrapInteractionID(doc.ID)
		if !ok || ref.Provider != providerID {
			return
		}
		upstream = ref.Upstream
	}
	c := s.current(r)
	var provider *config.Provider
	for i := range c.Providers {
		if c.Providers[i].ID == providerID {
			provider = &c.Providers[i]
		}
	}
	res := u.quota.reservation
	if provider == nil || res == nil || res.ProviderID != providerID {
		return
	}
	settings := c.ChargeAccounting.Effective()
	b := store.BackgroundResponse{ReservationID: res.ID, KeyID: res.KeyID, TeamID: res.TeamID, ProviderID: providerID, Connection: config.QuotaConnection(*provider), UpstreamID: upstream, Images: u.quota.images, RequestedTier: u.quota.requestedTier, RequestID: res.RequestID, TraceID: res.TraceID, LastStatus: doc.Status}
	ctx, cancel := s.admissionStepContext(context.WithoutCancel(r.Context()), "background_response_track", 2*time.Second)
	err := st.TrackBackgroundResponse(ctx, b, time.Duration(settings.BackgroundPollSeconds)*time.Second, time.Duration(settings.BackgroundMaxAgeSeconds)*time.Second)
	cancel()
	if err != nil {
		s.log.ErrorContext(r.Context(), "background_response_track_failed", "reservation_id", res.ID, "provider", providerID, "error", err)
		return
	}
	// The reservation now settles from the terminal response, not here.
	u.quota.async = true
	s.log.InfoContext(r.Context(), "background_response_tracked", "reservation_id", res.ID, "provider", providerID)
}

// backgroundOutcome classifies a response object the provider returned
// for a tracked background response. terminal is false while it is queued
// or in progress, or when the body is not a response object at all.
func backgroundOutcome(b store.BackgroundResponse, raw []byte) (store.BackgroundOutcome, bool) {
	body, err := quotaJSONObject(raw)
	if err == nil && body["object"] == "interaction" {
		return backgroundInteractionOutcome(b, body)
	}
	if err != nil || body["object"] != "response" {
		return store.BackgroundOutcome{}, false
	}
	status, _ := body["status"].(string)
	unknown := store.BackgroundOutcome{Kind: "unknown"}
	priced := func(t config.QuotaTokens) bool {
		if !quotaPriced(b.Rate, &t) {
			return false
		}
		// A tier asked for and not reported proves neither price.
		return b.Rate == nil || t.ServiceTier != "" || config.StandardServiceTier(b.RequestedTier)
	}
	model, _ := body["model"].(string)
	switch status {
	case "queued", "in_progress":
		return store.BackgroundOutcome{}, false
	case "completed", "incomplete":
		tokens, ok := quotaJSONResponse("responses", b.UpstreamModel, body, config.QuotaResponseModelRate(b.Rate, b.UpstreamModel, b.ResponseModels), b.Images)
		if !ok || !priced(tokens) {
			return unknown, true
		}
		return store.BackgroundOutcome{Kind: "settle", Tokens: &tokens, ResponseModel: model}, true
	case "cancelled", "failed":
		output, isList := body["output"].([]any)
		usage, hasUsage := body["usage"]
		if isList && len(output) == 0 && (!hasUsage || usage == nil) && b.LastStatus == "queued" {
			// Never seen running, ended before any output, and no usage
			// reported: nothing was produced, the reservation is released.
			// One seen in progress may have billed its prefill: held.
			return store.BackgroundOutcome{Kind: "release"}, true
		}
		if !hasUsage || usage == nil || !config.QuotaResponseModelAllowed(b.UpstreamModel, model, config.QuotaResponseModelRate(b.Rate, b.UpstreamModel, b.ResponseModels)) {
			return unknown, true
		}
		tokens, ok := quotaResponsesUsage(usage)
		tier, _, tierOK := reportedServiceTier(body)
		tokens.ServiceTier = tier
		if !ok || !tierOK || !priced(tokens) {
			return unknown, true
		}
		return store.BackgroundOutcome{Kind: "settle", Tokens: &tokens, ResponseModel: model}, true
	}
	return unknown, true
}

// settleBackground records an observation of a tracked response. It
// answers the state the row ended in ("pending" while not terminal).
// worker says who observed it: the background worker's writes follow
// storage.database.background_timeout; a client's lifecycle call settles
// before the answer is relayed, so its writes follow admission_timeout
// like any settlement on the request path, never below their own budget.
func (s *Server) settleBackground(ctx context.Context, st backgroundResponseStore, b store.BackgroundResponse, raw []byte, worker bool) (string, error) {
	step := func(name string, own time.Duration) (context.Context, context.CancelFunc) {
		if worker {
			return s.backgroundStoreContext(context.WithoutCancel(ctx), own)
		}
		return s.admissionStepContext(context.WithoutCancel(ctx), name, own)
	}
	outcome, terminal := backgroundOutcome(b, raw)
	if !terminal {
		var doc struct {
			Status string `json:"status"`
		}
		if json.Unmarshal(raw, &doc) == nil && doc.Status == "in_progress" && b.LastStatus != "in_progress" {
			noteCtx, cancel := step("background_response_note", 2*time.Second)
			err := st.NoteBackgroundStatus(noteCtx, b.ReservationID, doc.Status)
			cancel()
			return "pending", err
		}
		return "pending", nil
	}
	if outcome.Kind == "settle" && outcome.Tokens != nil && outcome.Tokens.Input+outcome.Tokens.Output > b.ReservedTokens {
		s.log.WarnContext(ctx, "quota_reservation_overrun", "reservation_id", b.ReservationID, "reserved_tokens", b.ReservedTokens, "measured_tokens", outcome.Tokens.Input+outcome.Tokens.Output, "source", "background_response")
	}
	settleCtx, cancel := step("background_response_settle", 3*time.Second)
	defer cancel()
	return st.SettleBackgroundResponse(settleCtx, b.ReservationID, outcome)
}

// backgroundPending is the tracked, still open response a lifecycle call
// addresses, or false. err is a lookup failure: the caller of a DELETE
// refuses rather than lose the proof.
func (s *Server) backgroundPending(r *http.Request, k *config.Key, provider *config.Provider, upstream string) (store.BackgroundResponse, backgroundResponseStore, bool, error) {
	if !backgroundKindEnabled(s.current(r), provider) {
		return store.BackgroundResponse{}, nil, false, nil
	}
	st := s.backgroundResponses()
	if st == nil {
		return store.BackgroundResponse{}, nil, false, nil
	}
	ctx, cancel := s.admissionStepContext(r.Context(), "background_response_lookup", 2*time.Second)
	b, err := st.BackgroundResponseFor(ctx, k.ID, provider.ID, upstream)
	cancel()
	if err != nil {
		if errors.Is(err, store.ErrBackgroundResponseNotFound) {
			return b, nil, false, nil
		}
		s.log.ErrorContext(r.Context(), "background_response_lookup_failed", "provider", provider.ID, "error", err)
		return b, nil, false, err
	}
	// A response tracked on another account of the provider is not this
	// connection's to observe.
	if b.State != "pending" || b.Connection != config.QuotaConnection(*provider) || b.TeamID != k.Team {
		return b, nil, false, nil
	}
	return b, st, true, nil
}

// observeBackgroundLifecycle settles a tracked background response from
// the object a client GET or cancel received, before it is relayed. The
// body is read with a bound; a larger or streamed answer is relayed
// unchanged and left to the worker.
func (s *Server) observeBackgroundLifecycle(r *http.Request, upstream *http.Response, b store.BackgroundResponse, st backgroundResponseStore) {
	if upstream.StatusCode != http.StatusOK || strings.HasPrefix(strings.ToLower(upstream.Header.Get("Content-Type")), "text/event-stream") {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(upstream.Body, backgroundObservationLimit+1))
	rest := upstream.Body
	upstream.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(raw), rest), rest}
	if err != nil || len(raw) > backgroundObservationLimit {
		return
	}
	state, err := s.settleBackground(r.Context(), st, b, raw, false)
	if err != nil {
		s.log.ErrorContext(r.Context(), "background_response_settle_failed", "reservation_id", b.ReservationID, "error", err)
		return
	}
	if state != "pending" {
		s.log.InfoContext(r.Context(), "background_response_settled", "reservation_id", b.ReservationID, "state", state, "source", "client")
	}
}

// StartBackgroundResponses runs the worker that settles tracked background
// responses nobody fetched: every interval it asks the provider about the
// due ones, and it holds as unknown the ones tracked past their maximum
// age. Expiry performs no provider I/O and runs with the flag off too, so a
// reservation is never left open forever; polling needs the flag.
func (s *Server) StartBackgroundResponses(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer corekit.RecoverWorker(s.log, "StartBackgroundResponses")
		defer close(done)
		for {
			interval := 30 * time.Second
			if c := s.config.Load(); c != nil {
				interval = time.Duration(c.ChargeAccounting.Effective().BackgroundPollSeconds) * time.Second
			}
			timer := time.NewTimer(interval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			if !s.Panicked() {
				s.backgroundResponsePass(ctx)
			}
		}
	}()
	return done
}

// backgroundResponsePass is one worker pass; tests call it directly.
func (s *Server) backgroundResponsePass(ctx context.Context) {
	c := s.config.Load()
	st := s.backgroundResponses()
	if c == nil || st == nil {
		return
	}
	expireCtx, cancel := s.backgroundStoreContext(ctx, 20*time.Second)
	n, err := st.ExpireBackgroundResponses(expireCtx, backgroundWorkerBatch)
	cancel()
	if err != nil && ctx.Err() == nil {
		// gateway:problem-policy background worker; the next pass retries and no client response depends on it
		s.log.ErrorContext(ctx, "background_response_expiry_failed", "error", err)
	}
	if n > 0 {
		s.log.InfoContext(ctx, "background_response_expired", "count", n)
	}
	if !backgroundResponsesEnabled(c) && !backgroundInteractionsEnabled(c) {
		return
	}
	settings := c.ChargeAccounting.Effective()
	poll := time.Duration(settings.BackgroundPollSeconds) * time.Second
	claimCtx, cancel := s.backgroundStoreContext(ctx, 5*time.Second)
	due, err := st.ClaimBackgroundResponses(claimCtx, backgroundWorkerBatch, poll, time.Minute)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			s.log.ErrorContext(ctx, "background_response_claim_failed", "error", err)
		}
		return
	}
	for _, b := range due {
		if ctx.Err() != nil {
			return
		}
		s.pollBackgroundResponse(ctx, c, st, b)
	}
}

// pollBackgroundResponse asks the provider holding a tracked response for
// it, on the connection it was created on, and settles a terminal one.
func (s *Server) pollBackgroundResponse(ctx context.Context, c *config.Config, st backgroundResponseStore, b store.BackgroundResponse) {
	release := func() {
		releaseCtx, cancel := s.backgroundStoreContext(context.WithoutCancel(ctx), 2*time.Second)
		_ = st.ReleaseBackgroundLease(releaseCtx, b.ReservationID, b.Lease)
		cancel()
	}
	var provider *config.Provider
	for i := range c.Providers {
		if c.Providers[i].ID == b.ProviderID {
			provider = &c.Providers[i]
		}
	}
	if provider == nil || config.QuotaConnection(*provider) != b.Connection || !backgroundKindEnabled(c, provider) {
		// The connection it was created on is gone or changed: no other
		// account is asked; expiry holds it if it never comes back.
		release()
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, c.Network.TotalTimeout())
	defer cancel()
	upstream, err := s.forwardMethod(callCtx, http.MethodGet, provider, backgroundPath(provider, b.UpstreamID), "application/json", nil)
	if err != nil {
		release()
		if ctx.Err() == nil {
			s.log.WarnContext(ctx, "background_response_poll_failed", "reservation_id", b.ReservationID, "provider", b.ProviderID, "error", upstreamCause(err))
		}
		return
	}
	defer upstream.Body.Close()
	if upstream.StatusCode != http.StatusOK {
		// Not found (deleted out of band, or past the provider's retention)
		// or a provider error: no measurement; expiry holds it.
		release()
		s.log.WarnContext(ctx, "background_response_poll_unproven", "reservation_id", b.ReservationID, "provider", b.ProviderID, "status", upstream.StatusCode)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(upstream.Body, backgroundObservationLimit+1))
	if err != nil || len(raw) > backgroundObservationLimit {
		release()
		return
	}
	state, err := s.settleBackground(ctx, st, b, raw, true)
	if err != nil {
		release()
		s.log.ErrorContext(ctx, "background_response_settle_failed", "reservation_id", b.ReservationID, "error", err)
		return
	}
	if state == "pending" {
		release()
		return
	}
	s.log.InfoContext(ctx, "background_response_settled", "reservation_id", b.ReservationID, "state", state, "source", "worker")
}

// backgroundInteractionOutcome classifies a stored interaction the
// provider returned for a tracked background interaction. It is
// terminal once it left in_progress. One that completed, or stopped at its
// output limit, settles on its usage. One that failed or was cancelled
// settles on the usage it reports, and is held as unknown without one: an
// interaction is tracked only after the provider accepted it and began to
// run, so its input may already be billed.
func backgroundInteractionOutcome(b store.BackgroundResponse, body map[string]any) (store.BackgroundOutcome, bool) {
	status, _ := body["status"].(string)
	if status == "in_progress" || status == "" {
		return store.BackgroundOutcome{}, false
	}
	unknown := store.BackgroundOutcome{Kind: "unknown"}
	model, _ := body["model"].(string)
	if !config.QuotaResponseModelAllowed(b.UpstreamModel, model, config.QuotaResponseModelRate(b.Rate, b.UpstreamModel, b.ResponseModels)) {
		return unknown, true
	}
	var tokens config.QuotaTokens
	var ok bool
	switch status {
	case "completed", "incomplete", "requires_action":
		tokens, ok = quotaInteractionMeasurement(body, b.Images)
	case "failed", "cancelled":
		tier, _, known := interactionTier(body["service_tier"])
		if tokens, ok = interactionUsageTokens(body["usage"], b.Images); ok {
			tokens.ServiceTier = tier
			ok = known && !tokens.Media.Any() && quotaInteractionSteps(body["steps"])
		}
	}
	// A tier asked for and not reported proves neither price.
	if !ok || !quotaPriced(b.Rate, &tokens) || b.Rate != nil && tokens.ServiceTier == "" && !config.StandardServiceTier(b.RequestedTier) {
		return unknown, true
	}
	return store.BackgroundOutcome{Kind: "settle", Tokens: &tokens, ResponseModel: model}, true
}
