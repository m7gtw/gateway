package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"io"
	"net/http"
	"time"
)

func (s *Server) quotaVideoList(w http.ResponseWriter, r *http.Request) {
	k := s.quotaVideoCaller(w, r)
	if k == nil {
		return
	}
	limit, offset, ok := quotaVideoPage(r)
	if !ok {
		problem(w, 400, "invalid_page", "Video page requires limit 1–50 and offset 0–10000")
		return
	}
	models := []string{}
	for _, declared := range s.current(r).Models {
		// Jobs keep the name the client sent, a model alias included.
		if m, ok := s.current(r).ServedModel(declared); ok && !m.Disabled && m.Supports("video") && allowed(k, m.ID) {
			models = append(models, m.ID)
		}
	}
	ctx, cancel := s.admissionContext(r.Context())
	defer cancel()
	items, e := s.quotaRepository().QuotaVideoJobs(ctx, k.ID, k.Team, models, limit, offset)
	if e != nil {
		s.quotaVideoError(w, r, e)
		return
	}
	for i := range items {
		items[i] = s.videoJobView(r, items[i])
	}
	adminJSONResponse(w, map[string]any{"items": items, "limit": limit, "offset": offset})
}
func (s *Server) quotaVideoOwned(w http.ResponseWriter, r *http.Request, k *config.Key) (store.QuotaVideoJob, *config.Provider, bool) {
	id := r.PathValue("id")
	if !durableEventID.MatchString(id) {
		problem(w, 404, "video_not_found", "Video job not found")
		return store.QuotaVideoJob{}, nil, false
	}
	ctx, cancel := s.admissionContext(r.Context())
	j, e := s.quotaRepository().QuotaVideoJob(ctx, id, k.ID, k.Team)
	cancel()
	if e != nil {
		s.quotaVideoError(w, r, e)
		return j, nil, false
	}
	if !allowed(k, j.Model) {
		problem(w, 404, "video_not_found", "Video job not found")
		return j, nil, false
	}
	s.applyVideoJobOwner(r, j)
	_, p := s.quotaVideoTarget(w, r, k, j.Model)
	if p == nil {
		return j, nil, false
	}
	if p.ID != j.ProviderID || config.QuotaConnection(*p) != j.Connection {
		problem(w, 409, "video_connection_changed", "The job remains bound to its original connection; restore that connection to observe it")
		return j, nil, false
	}
	return j, p, true
}
func (s *Server) quotaVideoGet(w http.ResponseWriter, r *http.Request) {
	k := s.quotaVideoCaller(w, r)
	if k == nil {
		return
	}
	j, _, ok := s.quotaVideoOwned(w, r, k)
	if ok {
		adminJSONResponse(w, s.videoJobView(r, j))
	}
}
func (s *Server) quotaVideoRefresh(w http.ResponseWriter, r *http.Request) {
	s.quotaVideoObserve(w, r, false)
}
func (s *Server) quotaVideoCancel(w http.ResponseWriter, r *http.Request) {
	s.quotaVideoObserve(w, r, true)
}
func (s *Server) quotaVideoObserve(w http.ResponseWriter, r *http.Request, remove bool) {
	k := s.quotaVideoCaller(w, r)
	if k == nil {
		return
	}
	j, p, ok := s.quotaVideoOwned(w, r, k)
	if !ok {
		return
	}
	captured, credentialErr := primaryCredentialProvider(p)
	if credentialErr != nil {
		s.upstreamFailed(w, r, r.Context(), p.ID, credentialErr)
		return
	}
	p = captured
	raw, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
	if e != nil {
		problem(w, 400, "invalid_version", "A bounded JSON version is required")
		return
	}
	body, e := jwtJSONObject(raw)
	if e != nil || !quotaKeys(body, "version") {
		problem(w, 400, "invalid_version", "Only the captured job version is accepted")
		return
	}
	version, ok := quotaCount(body["version"])
	if !ok || version < 1 {
		problem(w, 400, "invalid_version", "A positive captured job version is required")
		return
	}
	if version != j.Version {
		s.quotaVideoError(w, r, store.ErrConflict)
		return
	}
	terminal := j.State == "succeeded" || j.State == "failed" || j.State == "cancelled" || j.State == "deleted"
	if j.State == "deleted" || (!remove && terminal && j.State != "succeeded") {
		adminJSONResponse(w, s.videoJobView(r, j))
		return
	}
	if err := s.providerNetworkCheck(r.Context(), p); err != nil {
		// gateway:problem-policy a known-unsent observation preserves the pinned job before claiming it
		writeUpstreamProblem(w, r.Context(), err)
		return
	}
	select {
	case s.heavyLimit <- struct{}{}:
		defer func() { <-s.heavyLimit }()
	default:
		// gateway:problem-policy bounded local operation admission intentionally refuses work
		problem(w, 503, "overloaded", "Too many concurrent video observations")
		return
	}
	ctx, cancel := s.admissionContext(r.Context())
	j, e = s.quotaRepository().ClaimQuotaVideo(ctx, j.ID, k.ID, k.Team, corekit.RandomHex(16), version)
	cancel()
	if e != nil {
		s.quotaVideoError(w, r, e)
		return
	}
	if !s.quotaVideoReauthorize(w, r, k, j) {
		s.quotaVideoObservationFailed(r.Context(), j)
		return
	}
	method := http.MethodGet
	if remove {
		method = http.MethodDelete
	}
	// timeout-policy:outbound the provider's task status call; the reservation update after it has its admission bound
	ctx, cancel = context.WithTimeout(r.Context(), 20*time.Second)
	attempt := telemetry.FromContext(ctx).Child()
	started := time.Now()
	response, e := s.quotaVideoForward(telemetry.ContextWithSpan(ctx, attempt), p, method, "/tasks/"+j.ProviderJobID, nil, false)
	if providerNotSent(e) {
		cancel()
		releaseCtx, releaseCancel := s.admissionContext(context.Background())
		_, releaseErr := s.quotaRepository().UpdateQuotaVideo(releaseCtx, j, j.State, j.ProviderJobID, j.TerminalProof)
		releaseCancel()
		if releaseErr != nil {
			s.fail(w, r, 503, "video_state_unavailable", "The unchanged job observation lease could not be released", releaseErr)
			return
		}
		// gateway:problem-policy no poll was dispatched and no provider observation is fabricated
		writeUpstreamProblem(w, r.Context(), e)
		return
	}
	statusCode := 502
	if response != nil {
		statusCode = response.StatusCode
	}
	s.tracer.Record(telemetry.Span{Context: attempt, Name: method + " provider.video_task", Kind: 3, Started: started, Ended: time.Now(), StatusCode: statusCode, RequestID: attempt.RequestID, Provider: j.ProviderID, Model: j.Model})
	spanAttempt(ctx, attempt, started, statusCode, e, j.ProviderID, j.Model, "", "", "video_task", method, false, false)
	if e != nil || response == nil {
		if e == nil {
			e = errors.New("provider returned no video observation response")
		}
		cancel()
		s.log.ErrorContext(r.Context(), "video_observation_failed", "job_id", j.ID, "provider", j.ProviderID, "error", upstreamCause(e))
		s.quotaVideoObservationFailed(r.Context(), j)
		// gateway:problem-logged video_observation_failed or video_observation_unproven records finite provider observation cause
		problem(w, 502, "video_observation_unknown", "The provider observation failed; no submission is replayed and reservation remains held")
		return
	}
	status := response.StatusCode
	observed, e := io.ReadAll(io.LimitReader(response.Body, (64<<10)+1))
	response.Body.Close()
	cancel()
	if e != nil || len(observed) > 64<<10 || (!remove && (status != 200)) || (remove && status != 204 && status != 404) {
		if e == nil {
			e = fmt.Errorf("video response outside validated profile (HTTP %d, %d bytes)", status, len(observed))
		}
		s.log.ErrorContext(r.Context(), "video_observation_unproven", "job_id", j.ID, "provider", j.ProviderID, "status", status, "bytes", len(observed), "error", e)
		s.quotaVideoObservationFailed(r.Context(), j)
		// gateway:problem-logged video_observation_failed or video_observation_unproven records finite provider observation cause
		problem(w, 502, "video_observation_unknown", "The provider observation was not proven; reservation remains held")
		return
	}
	state := "cancelled"
	if remove && terminal {
		state = "deleted"
	}
	if !remove {
		state, ok = quotaVideoStatus(observed, j.ProviderJobID)
		if !ok {
			s.log.ErrorContext(r.Context(), "video_observation_unproven", "job_id", j.ID, "provider", j.ProviderID, "status", status, "error", "provider status outside the validated job profile")
			s.quotaVideoObservationFailed(r.Context(), j)
			// gateway:problem-logged video_observation_unproven records unsupported provider status profile
			problem(w, 502, "invalid_video_status", "Provider status is outside the validated job profile; reservation remains held")
			return
		}
	}
	proof := ""
	if state == "succeeded" {
		evidence, _ := json.Marshal(struct {
			ID, ProviderID, Connection, Model, Status, Variant string
			Seconds                                            int
		}{j.ID, j.ProviderJobID, j.Connection, j.UpstreamModel, state, j.Variant, j.Seconds})
		digest := sha256.Sum256(evidence)
		proof = hex.EncodeToString(digest[:])
		if j.ReservationID != "" {
			zero, count := int64(0), int64(j.Seconds)*1000000
			ctx, cancel = s.admissionStepContext(context.Background(), "video_zero_measurement", 3*time.Second)
			e = s.quotaRepository().RecordQuotaMeasurement(ctx, j.ReservationID, &zero, &zero, "video_second", &count)
			if e == nil {
				e = s.quotaRepository().SettleQuotaUnits(ctx, j.ReservationID, "video_second", &count, true, false)
			}
			cancel()
			if e != nil {
				s.log.ErrorContext(r.Context(), "video_settlement_failed", "job_id", j.ID, "reservation_id", j.ReservationID, "error", e)
				s.quotaVideoObservationFailed(r.Context(), j)
				// gateway:problem-logged video_settlement_failed records settlement persistence cause
				problem(w, 503, "video_settlement_unavailable", "Success evidence could not be committed; the observation can be retried without recreating a generation")
				return
			}
		}
	} else if (state == "failed" || state == "cancelled") && j.ReservationID != "" {
		ctx, cancel = s.admissionContext(context.Background())
		e = s.quotaRepository().SettleQuotaUnits(ctx, j.ReservationID, "video_second", nil, false, false)
		cancel()
		if e != nil {
			s.quotaVideoObservationFailed(r.Context(), j)
			s.quotaVideoError(w, r, e)
			return
		}
	}
	ctx, cancel = s.admissionContext(context.Background())
	updated, e := s.quotaRepository().UpdateQuotaVideo(ctx, j, state, j.ProviderJobID, proof)
	cancel()
	if e != nil {
		s.quotaVideoError(w, r, e)
		return
	}
	span := telemetry.FromContext(r.Context())
	s.log.InfoContext(r.Context(), "video_job_observed", "request_id", span.RequestID, "correlation_id", span.RequestID, "trace_id", span.TraceID, "job_id", j.ID, "state", state, "provider", j.ProviderID)
	if state == "succeeded" {
		adminJSONResponse(w, struct {
			store.QuotaVideoJob
			Outputs []string `json:"outputs,omitempty"`
		}{s.videoJobView(r, updated), quotaVideoOutputs(observed)})
	} else {
		adminJSONResponse(w, s.videoJobView(r, updated))
	}
}
func (s *Server) quotaVideoObservationFailed(rctx context.Context, j store.QuotaVideoJob) {
	ctx, cancel := s.admissionContext(context.Background())
	defer cancel()
	if _, err := s.quotaRepository().UpdateQuotaVideo(ctx, j, "unknown", j.ProviderJobID, ""); err != nil {
		s.log.ErrorContext(rctx, "video_job_state_write_failed", "job_id", j.ID, "state", "unknown", "error", err)
	}
}

// applyVideoJobOwner attributes a request on a job created with an owner to
// that owner (video_job_owner); a job without one keeps the key's
// current owner. It runs again after reauthorization, which re-reads the
// key and its owner.
func (s *Server) applyVideoJobOwner(r *http.Request, j store.QuotaVideoJob) {
	if c := s.current(r); j.OwnerKind != "" && c.Features["video_job_owner"] && c.Features["identity_ownership"] {
		if u := usageFor(r); u != nil {
			u.ownerKind, u.ownerID = j.OwnerKind, j.OwnerID
		}
	}
}

// videoJobView shows the creation owner only while video_job_owner and
// identity_ownership are on, like every other owner surface.
func (s *Server) videoJobView(r *http.Request, j store.QuotaVideoJob) store.QuotaVideoJob {
	if c := s.current(r); !c.Features["video_job_owner"] || !c.Features["identity_ownership"] {
		j.OwnerKind, j.OwnerID = "", ""
	}
	return j
}
