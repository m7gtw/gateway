package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (s *Server) registerQuotaVideoRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/video-jobs", s.quotaVideoList)
	mux.HandleFunc("GET /v1/video-jobs/{id}", s.quotaVideoGet)
	mux.HandleFunc("POST /v1/video-jobs/{id}/refresh", s.quotaVideoRefresh)
	mux.HandleFunc("DELETE /v1/video-jobs/{id}", s.quotaVideoCancel)
}
func (s *Server) quotaVideoCaller(w http.ResponseWriter, r *http.Request) *config.Key {
	if !s.current(r).Features["quota_video"] || !s.inferenceEnabled(w, r, "video") {
		if !s.current(r).Features["quota_video"] {
			problem(w, 404, "feature_disabled", "Asynchronous video jobs are disabled")
		}
		return nil
	}
	if s.quotaRepository() == nil {
		s.fail(w, r, 503, "video_storage_unavailable", "Video job storage unavailable", errNoStorage)
		return nil
	}
	k := s.callerFor(w, r, "route:video")
	if k == nil || !s.quotaVideoActiveTeam(w, r, k) {
		return nil
	}
	return k
}

// Declarative credentials can bind to a managed team too. Its deletion must
// invalidate job access just as LookupManagedKey invalidates managed keys.
func (s *Server) quotaVideoActiveTeam(w http.ResponseWriter, r *http.Request, k *config.Key) bool {
	if k.Team == "" {
		return true
	}
	ctx, cancel := s.admissionContext(r.Context())
	defer cancel()
	active, err := s.quotaRepository().QuotaSubjectExists(ctx, "team", k.Team)
	if err != nil {
		s.fail(w, r, 503, "video_storage_unavailable", "Video team authorization unavailable", err)
		return false
	}
	if !active {
		problem(w, 403, "video_team_inactive", "Video jobs require an active team")
		return false
	}
	return true
}
func (s *Server) quotaVideoTarget(w http.ResponseWriter, r *http.Request, k *config.Key, alias string) (*config.Model, *config.Provider) {
	if !allowed(k, alias) {
		modelForbidden(w, r, k, alias)
		return nil, nil
	}
	for i := range s.current(r).Models {
		m := &s.current(r).Models[i]
		if m.ID != alias {
			continue
		}
		// A model alias serves its canonical model; the job keeps the
		// name the client sent, which is the one its key was checked for.
		if m.IsAlias() {
			if m, _ = s.current(r).ResolveModel(alias); m == nil {
				break
			}
		}
		if m.Disabled || !m.Supports("video") || len(m.Targets) != 1 || m.Retry != nil || m.Cache != nil {
			break
		}
		for j := range s.current(r).Providers {
			p := &s.current(r).Providers[j]
			if p.ID == m.Targets[0].Provider && p.Protocol == "runway" && p.APIVersion == "2024-11-06" && m.Targets[0].Model == "gen4.5" && m.Targets[0].Paths["video"] == "/text_to_video" {
				if u := usageFor(r); u != nil {
					u.operation, u.model, u.provider = "video", servedName(r, alias, m), p.ID
				}
				return m, p
			}
		}
		break
	}
	problem(w, 422, "video_profile_unsupported", "Video jobs require an enabled single-target Runway gen4.5 text-to-video alias with the documented path and API version")
	return nil, nil
}

// The shared operation handler already authenticated, authorized the alias and
// acquired the heavy request slot. Only a declared Runway target enters here.
func (s *Server) quotaVideoCreatePrepared(w http.ResponseWriter, r *http.Request, k *config.Key, payload []byte) {
	if !s.current(r).Features["quota_video"] {
		problem(w, 404, "feature_disabled", "Video jobs are disabled")
		return
	}
	if s.quotaRepository() == nil {
		s.fail(w, r, 503, "video_storage_unavailable", "Video job storage unavailable", errNoStorage)
		return
	}
	if !s.quotaVideoActiveTeam(w, r, k) {
		return
	}
	if len(payload) > 16<<10 {
		problem(w, 413, "request_too_large", "Video request exceeds 16 KiB")
		return
	}
	idem := r.Header.Get("Idempotency-Key")
	if !quotaVideoIdempotency.MatchString(idem) {
		problem(w, 400, "idempotency_key_required", "Idempotency-Key requires 16–128 URL-safe characters; reusing it never recreates a job")
		return
	}
	body, e := jwtJSONObject(payload)
	if e != nil {
		problem(w, 400, "invalid_request", "Unambiguous JSON object required")
		return
	}
	alias, ok := body["model"].(string)
	if !ok {
		problem(w, 400, "invalid_model", "model alias required")
		return
	}
	m, p := s.quotaVideoTarget(w, r, k, alias)
	if m == nil {
		return
	}
	captured, credentialErr := primaryCredentialProvider(p)
	if credentialErr != nil {
		s.upstreamFailed(w, r, r.Context(), p.ID, credentialErr)
		return
	}
	p = captured
	if err := s.providerNetworkCheck(r.Context(), p); err != nil {
		// gateway:problem-policy video transport policy refuses before intent or reservation
		writeUpstreamProblem(w, r.Context(), err)
		return
	}
	admission, reason := quotaVideoRequest(s.current(r), p, body, store.QuotaAdmission{UpstreamModel: m.Targets[0].Model})
	if reason != "" {
		problem(w, 422, "video_profile_unsupported", "The request is outside the bounded Runway gen4.5 mp4 text-to-video profile")
		return
	}
	span := telemetry.FromContext(r.Context())
	j := store.QuotaVideoJob{ID: corekit.RandomHex(16), KeyID: k.ID, TeamID: k.Team, Model: alias, ProviderID: p.ID, UpstreamModel: m.Targets[0].Model, Connection: config.QuotaConnection(*p), Seconds: int(admission.UnitCount / 1000000), Variant: admission.Variant, RequestID: span.RequestID, TraceID: span.TraceID}
	// The creating key's owner is kept with the job, so its polls are
	// attributed to it even if the key's owner changes before the job ends.
	if c := s.current(r); c.Features["video_job_owner"] && c.Features["identity_ownership"] {
		if u := usageFor(r); u != nil {
			j.OwnerKind, j.OwnerID = u.ownerKind, u.ownerID
		}
	}
	ih := sha256.Sum256([]byte(idem))
	canonical, _ := quotaVideoPayload(body, m.Targets[0].Model)
	rh := sha256.Sum256(append([]byte(j.Connection+"\x00"+alias+"\x00"), canonical...))
	ctx, cancel := s.admissionContext(r.Context())
	j, created, e := s.quotaRepository().CreateQuotaVideoIntent(ctx, j, hex.EncodeToString(ih[:]), hex.EncodeToString(rh[:]))
	cancel()
	if e != nil {
		s.quotaVideoError(w, r, e)
		return
	}
	w.Header().Set("X-Gateway-Video-Job", j.ID)
	w.Header().Set("Cache-Control", "no-store")
	if !created {
		adminJSONResponse(w, s.videoJobView(r, j))
		return
	}
	u := usageFor(r)
	if u == nil {
		s.fail(w, r, 503, "video_context_unavailable", "Video request context unavailable", errNoUsageContext)
		return
	}
	u.operation, u.model, u.provider = "video", servedName(r, alias, m), p.ID
	if !s.prepareQuota(w, r, m, "video", payload) {
		s.quotaVideoAbandon(r.Context(), j)
		return
	}
	if u.quota != nil {
		j.ReservationID = u.quota.reservation.ID
	}
	ctx, cancel = s.admissionContext(r.Context())
	j, e = s.quotaRepository().BindQuotaVideoReservation(ctx, j, j.ReservationID)
	cancel()
	if e != nil {
		s.quotaVideoError(w, r, e)
		return
	}
	if !s.beginDurableUsage(w, r, m, "video", payload) {
		s.quotaVideoAbandon(r.Context(), j)
		return
	}
	// timeout-policy:outbound the video provider's job creation (destination slot, circuit, provider call); the reservation and receipt before it use admission bounds
	ctx, cancel = context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if !s.admitTargetPrice(r, alias, m.Targets[0], "video") {
		s.quotaVideoAbandon(r.Context(), j)
		modelPriceRequired(w, alias)
		return
	}
	release, e := s.acquireDestination(ctx, s.current(r), m.Targets[0], p)
	if e != nil {
		s.quotaVideoAbandon(r.Context(), j)
		// gateway:problem-policy destination admission capacity intentionally refuses this attempt
		problem(w, 503, "destination_overloaded", "Video destination is unavailable")
		return
	}
	defer release()
	complete, circuitErr := s.beforeAttemptAdmission(ctx, s.current(r), m.Targets[0], p, "/text_to_video")
	if circuitErr != nil {
		s.recordSkippedAttempt(ctx, r, p.ID, alias, "video", circuitSkipReason(circuitErr), "")
		s.quotaVideoAbandon(r.Context(), j)
		// gateway:problem-policy circuit policy intentionally refuses an upstream attempt
		s.attemptAdmissionFailed(w, r, circuitErr)
		return
	}
	if !s.quotaVideoReauthorize(w, r, k, j) {
		// Nothing was sent: give back a half-open probe, or the circuit
		// stays stuck behind a probe nobody will ever complete.
		complete(0, errAttemptNotSent)
		s.quotaVideoAbandon(r.Context(), j)
		return
	}
	if u.quota != nil {
		u.quota.async = true
	}
	s.captureValuation(r.Context(), p.ID, m.Targets[0].Model, "video", canonical)
	attempt := span.Child()
	started := time.Now()
	response, e := s.quotaVideoForward(telemetry.ContextWithSpan(ctx, attempt), p, http.MethodPost, "/text_to_video", canonical, true)
	status := 502
	if response != nil {
		status = response.StatusCode
	}
	complete(status, e)
	errorStatus := status
	if response == nil {
		errorStatus = 0
	}
	genai := attemptGenAI(r, p, p.ID, m.Targets[0].Model, alias, "video", errorStatus, e)
	s.tracer.Record(telemetry.Span{Context: attempt, Name: "POST provider.video", Kind: 3, Started: started, Ended: time.Now(), StatusCode: status, RequestID: span.RequestID, GenAI: genai})
	spanAttempt(ctx, attempt, started, status, e, p.ID, m.Targets[0].Model, alias, "", "video", http.MethodPost, false, false)
	if e != nil || response == nil {
		if e == nil {
			e = errors.New("provider returned no video response")
		}
		s.log.ErrorContext(r.Context(), "video_submission_failed", "job_id", j.ID, "provider", p.ID, "error", upstreamCause(e))
		s.quotaVideoUnknown(r.Context(), j)
		// gateway:problem-logged video_submission_failed or video_submission_unproven records finite provider outcome cause
		problem(w, 502, "video_outcome_unknown", "Provider acceptance is unknown; the job and reservation are retained and will never be recreated automatically")
		return
	}
	defer response.Body.Close()
	s.observeDurableResponse(r, response, "video", false)
	raw, e := io.ReadAll(io.LimitReader(response.Body, (64<<10)+1))
	if e != nil || len(raw) > 64<<10 || status < 200 || status >= 300 {
		if e == nil {
			e = fmt.Errorf("video response outside validated profile (HTTP %d, %d bytes)", status, len(raw))
		}
		s.log.ErrorContext(r.Context(), "video_submission_unproven", "job_id", j.ID, "provider", p.ID, "status", status, "bytes", len(raw), "error", e)
		s.quotaVideoUnknown(r.Context(), j)
		// gateway:problem-logged video_submission_failed or video_submission_unproven records finite provider outcome cause
		problem(w, 502, "video_outcome_unknown", "Provider acceptance was not proven; reservation remains held")
		return
	}
	providerID, valid := quotaVideoProviderID(raw)
	if !valid {
		s.log.ErrorContext(r.Context(), "video_submission_unproven", "job_id", j.ID, "provider", p.ID, "status", status, "error", "provider response has no canonical task ID")
		s.quotaVideoUnknown(r.Context(), j)
		// gateway:problem-logged video_submission_unproven records invalid canonical task identity
		problem(w, 502, "invalid_video_receipt", "Provider response did not prove a canonical task ID; no submission will be replayed")
		return
	}
	ctx, cancel = s.admissionContext(context.Background())
	updated, e := s.quotaRepository().UpdateQuotaVideo(ctx, j, "queued", providerID, "")
	cancel()
	if e != nil {
		s.log.ErrorContext(r.Context(), "video_receipt_write_failed", "job_id", j.ID, "provider", p.ID, "error", e)
		s.quotaVideoUnknown(r.Context(), j)
		// gateway:problem-logged video_receipt_write_failed records durable receipt persistence cause
		problem(w, 503, "video_receipt_unavailable", "Provider may have accepted the job but its receipt could not be committed; no submission will be replayed")
		return
	}
	if j.ReservationID != "" {
		ctx, cancel = s.admissionStepContext(context.Background(), "video_provider_receipt", time.Second)
		if err := s.quotaRepository().RecordQuotaProviderReceipt(ctx, j.ReservationID, providerID); err != nil {
			s.log.ErrorContext(r.Context(), "video_provider_receipt_write_failed", "job_id", j.ID, "reservation_id", j.ReservationID, "error", err)
		}
		cancel()
	}
	// The accepted task renders exactly the requested seconds, which is
	// what Runway bills; the valuation prices them.
	seconds := strconv.Itoa(j.Seconds)
	u.mediaUnits = &seconds
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	adminJSONResponse(w, s.videoJobView(r, updated))
}

// quotaVideoAbandon and quotaVideoUnknown record a job that will not
// complete. They are best effort (the answer to the client is already
// decided), but a failed write leaves a job "pending" and a reservation
// held, so each failure is logged with its cause, on the request's context
// for correlation; the writes themselves outlive the client.
func (s *Server) quotaVideoAbandon(rctx context.Context, j store.QuotaVideoJob) {
	ctx, cancel := s.admissionContext(context.Background())
	defer cancel()
	if _, err := s.quotaRepository().UpdateQuotaVideo(ctx, j, "failed", j.ProviderJobID, ""); err != nil {
		s.log.ErrorContext(rctx, "video_job_state_write_failed", "job_id", j.ID, "state", "failed", "error", err)
	}
}
func (s *Server) quotaVideoUnknown(rctx context.Context, j store.QuotaVideoJob) {
	// Reading the full response does not prove whether a task was accepted.
	if u, _ := rctx.Value(usageContextKey{}).(*usageState); u != nil && u.durable != nil && u.sent.Load() {
		u.durable.markUncertain()
	}
	ctx, cancel := s.admissionContext(context.Background())
	defer cancel()
	if _, err := s.quotaRepository().UpdateQuotaVideo(ctx, j, "unknown", j.ProviderJobID, ""); err != nil {
		s.log.ErrorContext(rctx, "video_job_state_write_failed", "job_id", j.ID, "state", "unknown", "error", err)
	}
	if j.ReservationID != "" {
		if err := s.quotaRepository().SettleQuotaUnits(ctx, j.ReservationID, "video_second", nil, false, false); err != nil {
			s.log.ErrorContext(rctx, "video_reservation_settle_failed", "job_id", j.ID, "reservation_id", j.ReservationID, "error", err)
		}
	}
}
func (s *Server) quotaVideoForward(ctx context.Context, p *config.Provider, method, path string, payload []byte, attempt bool) (*http.Response, error) {
	captured, err := primaryCredentialProvider(p)
	if err != nil {
		return nil, err
	}
	p = captured

	req, e := http.NewRequestWithContext(ctx, method, strings.TrimRight(p.BaseURL, "/")+path, strings.NewReader(string(payload)))
	if e != nil {
		return nil, e
	}
	secret := p.APIKey
	if secret == "" {
		secret = config.Secret(p.APIKeyEnv)
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("X-Runway-Version", "2024-11-06")
	req.Header.Set("Content-Type", "application/json")
	span := telemetry.FromContext(ctx)
	if span.TraceID != "" {
		req.Header.Set("traceparent", span.Traceparent())
		req.Header.Set("X-Request-Id", span.RequestID)
	}
	networkClient, releaseNetwork, networkErr := s.providerNetworkClient(ctx, p)
	if networkErr != nil {
		return nil, networkErr
	}
	client := *networkClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if err := ctx.Err(); err != nil {
		releaseNetwork()
		return nil, err
	}
	if attempt {
		s.durableAttemptStarted(ctx)
	}
	response, err := client.Do(req)
	if err != nil {
		releaseNetwork()
	} else {
		holdProviderNetwork(response, releaseNetwork)
	}
	return response, err
}
func (s *Server) quotaVideoError(w http.ResponseWriter, r *http.Request, e error) {
	if networkUnavailable(e) {
		// gateway:problem-policy a provider-local transport unavailable before poll leaves the job proof intact
		writeUpstreamProblem(w, r.Context(), e)
		return
	}
	switch {
	case errors.Is(e, store.ErrQuotaVideoNotFound):
		problem(w, 404, "video_not_found", "Video job not found")
	case errors.Is(e, store.ErrQuotaVideoBusy):
		w.Header().Set("Retry-After", "5")
		problem(w, 429, "video_poll_limited", "Wait at least five seconds and avoid concurrent observations")
	case errors.Is(e, store.ErrConflict):
		problem(w, 409, "video_conflict", "Video version, ownership or idempotency context changed; reload the job")
	case errors.Is(e, store.ErrQuotaFinanceProof):
		problem(w, 409, "video_receipt_unknown", "No provider task ID was durably observed; a generation cannot be replayed")
	default:
		s.fail(w, r, 503, "video_storage_unavailable", "Video job state unavailable", e)
	}
}
func quotaVideoPage(r *http.Request) (int, int, bool) {
	limit, offset := 25, 0
	var e error
	for key := range r.URL.Query() {
		if key != "limit" && key != "offset" {
			return 0, 0, false
		}
	}
	if v := r.URL.Query().Get("limit"); v != "" {
		limit, e = strconv.Atoi(v)
		if e != nil {
			return 0, 0, false
		}
	}
	if v := r.URL.Query().Get("offset"); v != "" {
		offset, e = strconv.Atoi(v)
		if e != nil {
			return 0, 0, false
		}
	}
	return limit, offset, limit > 0 && limit <= 50 && offset >= 0 && offset <= 10000
}

// Recheck live key/team policy immediately before a delayed provider action.
// Snapshot changes and revocations cannot authorize a different owner or alias.
func (s *Server) quotaVideoReauthorize(w http.ResponseWriter, r *http.Request, k *config.Key, j store.QuotaVideoJob) bool {
	fresh := r.WithContext(context.WithValue(r.Context(), configContextKey{}, s.config.Load()))
	current := s.caller(w, fresh)
	if current == nil {
		return false
	}
	if !s.admitFeaturePlan(w, fresh, current, "route:video") {
		return false
	}
	if !s.quotaVideoActiveTeam(w, fresh, current) {
		return false
	}
	if current.ID != k.ID || current.Team != k.Team || (!hasScope(current, "route:video") && !hasScope(current, "route:*")) || !allowed(current, j.Model) {
		problem(w, 403, "video_access_changed", "Video key or policy changed before provider admission")
		return false
	}
	if !s.current(fresh).Features["quota_video"] || !s.current(fresh).Features["video_generation"] {
		problem(w, 404, "feature_disabled", "Video jobs are disabled")
		return false
	}
	m, provider := s.quotaVideoTarget(w, fresh, current, j.Model)
	if m == nil {
		return false
	}
	if provider.ID != j.ProviderID || config.QuotaConnection(*provider) != j.Connection || m.Targets[0].Model != j.UpstreamModel {
		problem(w, 409, "video_connection_changed", "Video connection changed before provider admission")
		return false
	}
	s.applyVideoJobOwner(r, j)
	return true
}
