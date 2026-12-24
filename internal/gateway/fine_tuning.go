package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Fine-tuning jobs. Training happens at the provider, so unlike
// batches the gateway cannot run the work itself. What it adds is the
// tenancy the provider account does not have: one OpenAI account holds the
// jobs of every team, and its list, retrieve, events and cancel answer for
// any job ID. The gateway keeps an ownership row per job and never calls
// the provider for an ID the caller's team does not own.
//
// Training files are gateway files of the caller's team (purpose
// fine-tune). At creation the gateway copies them to the provider pinned
// by the alias's first target, and deletes those copies once the job ends.

const (
	fineTuningBodyLimit    = 64 << 10
	fineTuningErrorLimit   = 1 << 20
	fineTuningRefreshLimit = 4
)

var (
	fineTuningID = lazyregexp.New(`^[A-Za-z0-9._:-]{1,128}$`)
	// Fields of POST /v1/fine_tuning/jobs the gateway forwards. integrations
	// is refused: a Weights & Biases integration is configured on the
	// provider organization, so a tenant could write into the account's
	// projects with its credential.
	fineTuningFields = map[string]bool{"model": true, "training_file": true, "validation_file": true, "hyperparameters": true, "suffix": true, "seed": true, "method": true, "metadata": true}
	// Statuses after which the provider does no more work for the job.
	fineTuningTerminal = map[string]bool{"succeeded": true, "failed": true, "cancelled": true}
)

func (s *Server) fineTuningRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/fine_tuning/jobs", s.createFineTuningJob)
	mux.HandleFunc("GET /v1/fine_tuning/jobs", s.listFineTuningJobs)
	mux.HandleFunc("GET /v1/fine_tuning/jobs/{id}", s.fineTuningPassThrough(http.MethodGet, ""))
	mux.HandleFunc("POST /v1/fine_tuning/jobs/{id}/cancel", s.fineTuningPassThrough(http.MethodPost, "/cancel"))
	mux.HandleFunc("POST /v1/fine_tuning/jobs/{id}/pause", s.fineTuningPassThrough(http.MethodPost, "/pause"))
	mux.HandleFunc("POST /v1/fine_tuning/jobs/{id}/resume", s.fineTuningPassThrough(http.MethodPost, "/resume"))
	mux.HandleFunc("GET /v1/fine_tuning/jobs/{id}/events", s.fineTuningPassThrough(http.MethodGet, "/events"))
	mux.HandleFunc("GET /v1/fine_tuning/jobs/{id}/checkpoints", s.fineTuningPassThrough(http.MethodGet, "/checkpoints"))

	mux.HandleFunc("GET /api/admin/fine-tuning/jobs", s.listFineTuningJobsAdmin)
	mux.HandleFunc("POST /api/admin/fine-tuning/jobs/{id}/cancel", s.cancelFineTuningJobAdmin)
}

// fineTuningKey authenticates a fine-tuning request; stored marks the job
// list, answered from the ownership table (callerForStored).
func (s *Server) fineTuningKey(w http.ResponseWriter, r *http.Request, stored bool) *config.Key {
	if !config.InferenceEnabled(s.current(r).Features, "fine_tuning") {
		problem(w, 404, "feature_disabled", "Fine-tuning is disabled")
		return nil
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Fine-tuning storage unavailable", errNoStorage)
		return nil
	}
	admit := s.callerFor
	if stored {
		admit = s.callerForStored
	}
	k := admit(w, r, "route:fine_tuning")
	if k == nil {
		return nil
	}
	if k.Team == "" {
		problem(w, 403, "team_required", "Fine-tuning jobs belong to a team; use a key of a team")
		return nil
	}
	return k
}

func (s *Server) fineTuningProblem(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 404, "fine_tuning_job_not_found", "Unknown fine-tuning job")
		return
	}
	s.failAs(w, r, "fine_tuning_storage_failed", 503, "storage_unavailable", "Fine-tuning storage unavailable", err)
}

// passProviderError relays a provider refusal as it came: the client sees
// the provider's status and error body, never a gateway paraphrase.
func passProviderError(w http.ResponseWriter, resp *http.Response) {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, fineTuningErrorLimit))
	contentType := resp.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "application/json"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	// gateway:problem-logged forwardMethod provider_response_failed owns upstream HTTP failure metadata
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

func readProviderJSON(resp *http.Response) (map[string]json.RawMessage, []byte, error) {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, nil, err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, nil, errors.New("provider returned a non-object body")
	}
	return doc, raw, nil
}

// uploadFineTuningFile copies one gateway file to the provider's Files API.
func (s *Server) uploadFineTuningFile(ctx context.Context, p *config.Provider, f store.File) (string, *http.Response, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("purpose", "fine-tune")
	part, _ := mw.CreateFormFile("file", f.Filename)
	_, _ = part.Write(f.Content)
	_ = mw.Close()
	resp, err := s.forwardMethod(ctx, http.MethodPost, p, "/files", mw.FormDataContentType(), body.Bytes())
	if err != nil {
		return "", nil, err
	}
	if resp.StatusCode >= 300 {
		return "", resp, nil
	}
	defer resp.Body.Close()
	doc, _, err := readProviderJSON(resp)
	if err != nil {
		return "", nil, err
	}
	var id string
	if json.Unmarshal(doc["id"], &id) != nil || !fineTuningID.MatchString(id) {
		return "", nil, errors.New("provider file upload returned no id")
	}
	return id, nil, nil
}

// deleteProviderFiles removes the provider copies of training files. It is
// best effort: a copy left behind is reported in the log, never to the
// caller, whose own gateway file is unaffected.
func (s *Server) deleteProviderFiles(ctx context.Context, p *config.Provider, ids []string) bool {
	ok := true
	for _, id := range ids {
		// timeout-policy:outbound best-effort delete of a provider copy, kept short so a dead provider does not hold the caller
		call, cancel := context.WithTimeout(ctx, 15*time.Second)
		resp, err := s.forwardMethod(call, http.MethodDelete, p, "/files/"+url.PathEscape(id), "", nil)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
			// 404: the copy is already gone, which is the goal.
			if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotFound {
				err = errors.New("status " + strconv.Itoa(resp.StatusCode))
			}
		}
		cancel()
		if err != nil {
			ok = false
			s.log.WarnContext(ctx, "fine_tuning_provider_file_delete_failed", "provider", p.ID, "file", id, "error", err)
		}
	}
	return ok
}

func (s *Server) createFineTuningJob(w http.ResponseWriter, r *http.Request) {
	k := s.fineTuningKey(w, r, false)
	if k == nil || !s.requireConfiguredModels(w, r) {
		return
	}
	c := s.current(r)
	r.Body = http.MaxBytesReader(w, r.Body, fineTuningBodyLimit)
	var body map[string]json.RawMessage
	d := json.NewDecoder(r.Body)
	if err := d.Decode(&body); err != nil || d.Decode(new(any)) != io.EOF || body == nil {
		problem(w, 400, "invalid_request", "Invalid JSON body")
		return
	}
	for field := range body {
		if field == "integrations" {
			problem(w, 400, "invalid_request", "integrations are not available through the gateway")
			return
		}
		if !fineTuningFields[field] {
			problem(w, 400, "invalid_request", "Unsupported field: "+field)
			return
		}
	}
	var alias, trainingID, validationID string
	if json.Unmarshal(body["model"], &alias) != nil || alias == "" || json.Unmarshal(body["training_file"], &trainingID) != nil || trainingID == "" {
		problem(w, 400, "invalid_request", "model and training_file are required strings")
		return
	}
	if raw, ok := body["validation_file"]; ok && string(raw) != "null" && (json.Unmarshal(raw, &validationID) != nil || validationID == "") {
		problem(w, 400, "invalid_request", "validation_file must be a file ID")
		return
	}
	metadata, ok := fineTuningMetadata(body["metadata"])
	if !ok {
		problem(w, 400, "invalid_request", "metadata must be an object of at most 16 string values")
		return
	}
	if !allowed(k, alias) {
		modelForbidden(w, r, k, alias)
		return
	}
	model, _ := c.ResolveModel(alias)
	if model == nil || model.Disabled || len(model.Targets) == 0 {
		problem(w, 404, "model_not_found", "Unknown model")
		return
	}
	if !model.Supports("fine_tuning") {
		problem(w, 422, "capability_unsupported", "Model does not support fine-tuning")
		return
	}
	if u := usageFor(r); u != nil {
		u.model = servedName(r, alias, model)
	}
	if filtered, ok := s.tagTargets(w, r, model, nil); !ok {
		return
	} else {
		model = filtered
	}
	// The first target, always: a job is stateful, so there is no weight,
	// fallback or strategy to apply, and the choice is recorded with the job.
	// Apply the existing native protocol boundary to the first eligible target.
	target := model.Targets[0]
	p := s.providerByID(c, target.Provider)
	if p == nil || (p.Protocol != "" && p.Protocol != "openai") {
		problem(w, 422, "capability_unsupported", "The first eligible target does not support native fine-tuning")
		return
	}
	if u := usageFor(r); u != nil {
		u.model, u.provider = servedName(r, alias, model), p.ID
	}
	// Files of another team, unknown or of another purpose answer the same,
	// so file IDs cannot be probed.
	files := []store.File{}
	for _, id := range []string{trainingID, validationID} {
		if id == "" {
			continue
		}
		f, err := s.store.GetFile(r.Context(), id, k.Team, true)
		if errors.Is(err, store.ErrIdentityNotFound) || (err == nil && f.Purpose != "fine-tune") {
			problem(w, 404, "file_not_found", "File "+id+" not found; upload it to /v1/files with purpose fine-tune")
			return
		}
		if err != nil {
			s.fineTuningProblem(w, r, err)
			return
		}
		files = append(files, f)
	}
	// Reserved before the training files are copied: a refused job sends
	// nothing to the provider. Copies refused or failed leave the job
	// unsent and the reservation released.
	charge, ok := s.reserveCall(w, r, func() quotaCall { return fineTuningQuotaCall(p, target.Model, body["method"]) })
	if !ok {
		return
	}
	defer s.settleCall(r, charge)
	ctx, cancel := context.WithTimeout(r.Context(), c.Network.TotalTimeout())
	defer cancel()
	// Cleanup outlives the client: a provider copy must not stay behind
	// because the caller hung up.
	cleanup := context.WithoutCancel(r.Context())
	copies := []string{}
	for _, f := range files {
		id, refused, err := s.uploadFineTuningFile(ctx, p, f)
		if err != nil || refused != nil {
			s.deleteProviderFiles(cleanup, p, copies)
			if refused != nil {
				defer refused.Body.Close()
				passProviderError(w, refused)
				return
			}
			s.upstreamFailed(w, r, ctx, p.ID, err)
			return
		}
		copies = append(copies, id)
	}
	body["model"], _ = json.Marshal(target.Model)
	body["training_file"], _ = json.Marshal(copies[0])
	if len(copies) > 1 {
		body["validation_file"], _ = json.Marshal(copies[1])
	}
	payload, _ := json.Marshal(body)
	charge.send()
	resp, err := s.forwardMethod(ctx, http.MethodPost, p, "/fine_tuning/jobs", "application/json", payload)
	if err != nil {
		s.deleteProviderFiles(cleanup, p, copies)
		s.upstreamFailed(w, r, ctx, p.ID, err)
		return
	}
	defer resp.Body.Close()
	charge.answer(resp.StatusCode, false)
	if resp.StatusCode >= 300 {
		s.deleteProviderFiles(cleanup, p, copies)
		passProviderError(w, resp)
		return
	}
	doc, raw, err := readProviderJSON(resp)
	var jobID string
	if err == nil && (json.Unmarshal(doc["id"], &jobID) != nil || !fineTuningID.MatchString(jobID)) {
		err = errors.New("provider returned no job id")
	}
	// A job with its ID is the provider's proof that it was created.
	charge.answer(resp.StatusCode, err == nil)
	if err != nil {
		s.deleteProviderFiles(cleanup, p, copies)
		s.failAs(w, r, "fine_tuning_create_unreadable", 502, "upstream_error", "Provider returned an unreadable fine-tuning job", err, slog.String("provider", p.ID))
		return
	}
	job := store.FineTuningJob{ID: jobID, TeamID: k.Team, KeyID: k.ID, ProviderID: p.ID, Model: alias, UpstreamModel: target.Model, TrainingFileID: trainingID, ValidationFileID: validationID, ProviderFileIDs: copies, Metadata: metadata, RequestID: telemetry.FromContext(r.Context()).RequestID}
	applyFineTuningSnapshot(&job, doc, raw)
	job, err = s.store.CreateFineTuningJob(cleanup, job)
	if err != nil {
		// A job no team can see would train and bill unattended: stop it.
		s.log.ErrorContext(r.Context(), "fine_tuning_ownership_failed", "provider", p.ID, "job", jobID, "error", err)
		if stop, err := s.forwardMethod(cleanup, http.MethodPost, p, "/fine_tuning/jobs/"+url.PathEscape(jobID)+"/cancel", "application/json", []byte("{}")); err == nil {
			stop.Body.Close()
		}
		s.deleteProviderFiles(cleanup, p, copies)
		s.fail(w, r, 503, "storage_unavailable", "Fine-tuning storage unavailable; the provider job was cancelled", err)
		return
	}
	writeFineTuningJob(w, job, raw)
}

// fineTuningQuotaCall is the rate a job reserves against: the provider
// connection, the job's upstream base model and its method (supervised
// when the request names none). A method the provider does not document
// cannot be priced.
func fineTuningQuotaCall(p *config.Provider, model string, method json.RawMessage) quotaCall {
	call := quotaCall{unit: config.QuotaUnitFineTuningJob, providerID: p.ID, model: model, variant: "supervised", connection: config.QuotaConnection(*p)}
	if responseFieldPresent(method) {
		var named struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(method, &named) != nil || named.Type != "supervised" && named.Type != "dpo" && named.Type != "reinforcement" {
			call.reason = "fine_tuning_method_not_priced"
			return call
		}
		call.variant = named.Type
	}
	return call
}

// checkFineTuneFile accepts JSONL whose lines are JSON objects. The shape
// of an example depends on the method (supervised, DPO, reinforcement) and
// is the provider's to judge; the gateway only refuses what no provider
// could read, before copying it anywhere.
func checkFineTuneFile(content []byte) error {
	examples := 0
	for i, line := range bytes.Split(content, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var example map[string]json.RawMessage
		if json.Unmarshal(line, &example) != nil {
			return errors.New("line " + strconv.Itoa(i+1) + " is not a JSON object")
		}
		examples++
	}
	if examples == 0 {
		return errors.New("file has no examples")
	}
	return nil
}

func fineTuningMetadata(raw json.RawMessage) (json.RawMessage, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, true
	}
	var m map[string]string
	if json.Unmarshal(raw, &m) != nil || len(m) > 16 {
		return nil, false
	}
	for k, v := range m {
		if k == "" || len(k) > 64 || len(v) > 512 {
			return nil, false
		}
	}
	return raw, true
}

// applyFineTuningSnapshot copies the fields the gateway indexes from a
// provider job object.
func applyFineTuningSnapshot(job *store.FineTuningJob, doc map[string]json.RawMessage, raw []byte) {
	var status, fineTuned string
	var trained *int64
	var failure struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(doc["status"], &status)
	_ = json.Unmarshal(doc["fine_tuned_model"], &fineTuned)
	_ = json.Unmarshal(doc["trained_tokens"], &trained)
	_ = json.Unmarshal(doc["error"], &failure)
	if status == "" {
		status = "unknown"
	}
	job.Status, job.FineTunedModel, job.TrainedTokens, job.Error, job.Snapshot = status, fineTuned, trained, failure.Message, raw
}

// fineTuningView is the provider object as the caller knows it: the alias
// instead of the upstream model, and the gateway file IDs instead of the
// provider copies.
func fineTuningView(job store.FineTuningJob, raw []byte) json.RawMessage {
	var doc map[string]json.RawMessage
	if json.Unmarshal(raw, &doc) != nil || doc == nil {
		doc = map[string]json.RawMessage{}
	}
	// The ownership row answers for what a snapshot lacks, so a job whose
	// provider object was never read still lists with its ID and state.
	for field, value := range map[string]string{"id": job.ID, "object": "fine_tuning.job", "status": job.Status} {
		if _, ok := doc[field]; !ok {
			doc[field], _ = json.Marshal(value)
		}
	}
	doc["model"], _ = json.Marshal(job.Model)
	doc["training_file"], _ = json.Marshal(job.TrainingFileID)
	if job.ValidationFileID != "" {
		doc["validation_file"], _ = json.Marshal(job.ValidationFileID)
	} else if _, ok := doc["validation_file"]; ok {
		doc["validation_file"] = json.RawMessage("null")
	}
	// Every value is a parsed or marshalled JSON value, so this cannot fail.
	out, _ := json.Marshal(doc)
	return out
}

func writeFineTuningJob(w http.ResponseWriter, job store.FineTuningJob, raw []byte) {
	corekit.WriteManagedJSON(w, 200, fineTuningView(job, raw))
}

// fineTuningJobFor resolves a job of the caller's team and the provider it
// was created on. Another team's job, an unknown ID and a forged one are
// the same 404, and none reaches the provider.
func (s *Server) fineTuningJobFor(w http.ResponseWriter, r *http.Request) (store.FineTuningJob, *config.Provider, bool) {
	k := s.fineTuningKey(w, r, false)
	if k == nil {
		return store.FineTuningJob{}, nil, false
	}
	job, err := s.store.GetFineTuningJob(r.Context(), r.PathValue("id"), k.Team)
	if err != nil {
		s.fineTuningProblem(w, r, err)
		return job, nil, false
	}
	p := s.providerByID(s.current(r), job.ProviderID)
	if p == nil {
		problem(w, 404, "fine_tuning_job_not_found", "The provider of this fine-tuning job is no longer configured")
		return job, nil, false
	}
	if u := usageFor(r); u != nil {
		resolved, _ := s.current(r).ResolveModel(job.Model)
		u.model, u.provider = servedName(r, job.Model, resolved), p.ID
	}
	return job, p, true
}

// pageQuery keeps only the OpenAI pagination parameters, validated, so no
// other query reaches the provider.
func pageQuery(q url.Values) (string, bool) {
	out := url.Values{}
	if after := q.Get("after"); after != "" {
		if !fineTuningID.MatchString(after) {
			return "", false
		}
		out.Set("after", after)
	}
	if limit := q.Get("limit"); limit != "" {
		n, err := strconv.Atoi(limit)
		if err != nil || n < 1 || n > 100 {
			return "", false
		}
		out.Set("limit", strconv.Itoa(n))
	}
	return out.Encode(), true
}

// fineTuningPassThrough serves retrieve, cancel, pause, resume, events and
// checkpoints of an owned job. Job objects are rewritten and recorded;
// events and checkpoints are provider lists returned as they came.
func (s *Server) fineTuningPassThrough(method, suffix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		job, p, ok := s.fineTuningJobFor(w, r)
		if !ok {
			return
		}
		path := "/fine_tuning/jobs/" + url.PathEscape(job.ID) + suffix
		var payload []byte
		if method == http.MethodPost {
			payload = []byte("{}")
		} else if suffix != "" {
			query, valid := pageQuery(r.URL.Query())
			if !valid {
				problem(w, 400, "invalid_request", "after must be an ID and limit 1-100")
				return
			}
			if query != "" {
				path += "?" + query
			}
		}
		ctx, cancel := context.WithTimeout(r.Context(), s.current(r).Network.TotalTimeout())
		defer cancel()
		resp, err := s.forwardMethod(ctx, method, p, path, "application/json", payload)
		if err != nil {
			s.upstreamFailed(w, r, ctx, p.ID, err)
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			passProviderError(w, resp)
			return
		}
		if suffix == "/events" || suffix == "/checkpoints" {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Gateway-Provider", p.ID)
			// gateway:problem-logged forwardMethod provider_response_failed owns upstream HTTP failure metadata
			w.WriteHeader(resp.StatusCode)
			s.relayStream(w, r, io.LimitReader(resp.Body, 8<<20), p.ID)
			return
		}
		doc, raw, err := readProviderJSON(resp)
		if err != nil {
			s.fail(w, r, 502, "upstream_error", "Provider returned an unreadable fine-tuning job", err)
			return
		}
		job = s.recordFineTuningJob(context.WithoutCancel(r.Context()), job, p, doc, raw)
		writeFineTuningJob(w, job, raw)
	}
}

// recordFineTuningJob stores what the provider said about a job and, once
// the job has ended, removes the provider copies of its training files.
func (s *Server) recordFineTuningJob(ctx context.Context, job store.FineTuningJob, p *config.Provider, doc map[string]json.RawMessage, raw []byte) store.FineTuningJob {
	var id string
	// An object about another job never overwrites this one.
	if json.Unmarshal(doc["id"], &id) != nil || id != job.ID {
		return job
	}
	applyFineTuningSnapshot(&job, doc, raw)
	if err := s.store.RecordFineTuningSnapshot(ctx, job); err != nil {
		s.log.WarnContext(ctx, "fine_tuning_snapshot_failed", "job", job.ID, "error", err)
	}
	if fineTuningTerminal[job.Status] && !job.ProviderFilesGone && s.deleteProviderFiles(ctx, p, job.ProviderFileIDs) {
		if err := s.store.MarkFineTuningFilesDeleted(ctx, job.ID); err == nil {
			job.ProviderFilesGone = true
		}
	}
	return job
}

// refreshFineTuningJob asks the provider for a job that may still change;
// on any failure the stored snapshot stands.
func (s *Server) refreshFineTuningJob(ctx context.Context, c *config.Config, job store.FineTuningJob) (store.FineTuningJob, []byte) {
	p := s.providerByID(c, job.ProviderID)
	// While charged usage records wait for the database, no provider is
	// called for a refresh: the stored state is shown (callerForStored).
	if p == nil || (fineTuningTerminal[job.Status] && job.ProviderFilesGone) || s.usageBacklogFull() {
		return job, job.Snapshot
	}
	call, cancel := context.WithTimeout(ctx, c.Network.TotalTimeout())
	defer cancel()
	resp, err := s.forwardMethod(call, http.MethodGet, p, "/fine_tuning/jobs/"+url.PathEscape(job.ID), "", nil)
	if err != nil {
		return job, job.Snapshot
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return job, job.Snapshot
	}
	doc, raw, err := readProviderJSON(resp)
	if err != nil {
		return job, job.Snapshot
	}
	job = s.recordFineTuningJob(context.WithoutCancel(ctx), job, p, doc, raw)
	return job, job.Snapshot
}

// listFineTuningJobs pages the caller team's jobs from the ownership table,
// never from the provider list, which holds every team's jobs. Jobs that
// may still change are refreshed from the provider, a few at a time.
func (s *Server) listFineTuningJobs(w http.ResponseWriter, r *http.Request) {
	k := s.fineTuningKey(w, r, true)
	if k == nil {
		return
	}
	q := r.URL.Query()
	if _, valid := pageQuery(q); !valid {
		problem(w, 400, "invalid_request", "after must be an ID and limit 1-100")
		return
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	metadata := map[string]string{}
	for name, values := range q {
		key, ok := strings.CutPrefix(name, "metadata[")
		if !ok {
			continue
		}
		key, ok = strings.CutSuffix(key, "]")
		if !ok || key == "" || len(values) != 1 || len(metadata) >= 16 {
			problem(w, 400, "invalid_request", "metadata filters are metadata[key]=value, at most 16")
			return
		}
		metadata[key] = values[0]
	}
	jobs, more, err := s.store.ListFineTuningJobs(r.Context(), store.FineTuningJobQuery{Teams: []string{k.Team}, After: q.Get("after"), Limit: limit, Metadata: metadata})
	if err != nil {
		s.fineTuningProblem(w, r, err)
		return
	}
	c := s.current(r)
	data := make([]json.RawMessage, len(jobs))
	var wg sync.WaitGroup
	slots := make(chan struct{}, fineTuningRefreshLimit)
	for i := range jobs {
		wg.Add(1)
		go func(i int) {
			defer corekit.RecoverWorker(s.log, "listFineTuningJobs")
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			job, raw := s.refreshFineTuningJob(r.Context(), c, jobs[i])
			data[i] = fineTuningView(job, raw)
		}(i)
	}
	wg.Wait()
	corekit.WriteManagedJSON(w, 200, map[string]any{"object": "list", "data": data, "has_more": more})
}

// --- console ---

func (s *Server) fineTuningAdminReady(w http.ResponseWriter, r *http.Request, write bool) (evaltypes.Scope, bool) {
	if !config.InferenceEnabled(s.current(r).Features, "fine_tuning") {
		problem(w, 404, "feature_disabled", "Fine-tuning is disabled")
		return evaltypes.Scope{}, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Fine-tuning storage unavailable", errNoStorage)
		return evaltypes.Scope{}, false
	}
	if !s.requireSession(w, r, write) {
		return evaltypes.Scope{}, false
	}
	session, _ := s.readSession(r)
	switch {
	case session.Role == "admin" || (!write && session.Role == "viewer"):
		return evaltypes.Scope{All: true}, true
	case write:
		return evaltypes.Scope{Teams: corekit.KeyAdminTeams(s.current(r), session)}, true
	default:
		return evaltypes.Scope{Teams: append([]string{}, session.TeamIDs...)}, true
	}
}

// listFineTuningJobsAdmin reads the ownership table only: the console shows
// the last state the provider reported, without calling it per row.
func (s *Server) listFineTuningJobsAdmin(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.fineTuningAdminReady(w, r, false)
	if !ok {
		return
	}
	q := r.URL.Query()
	if _, valid := pageQuery(q); !valid {
		problem(w, 400, "invalid_request", "after must be an ID and limit 1-100")
		return
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit == 0 {
		limit = 100
	}
	jobs, more, err := s.store.ListFineTuningJobs(r.Context(), store.FineTuningJobQuery{All: scope.All, Teams: scope.Teams, After: q.Get("after"), Limit: limit})
	if err != nil {
		s.fineTuningProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": jobs, "has_more": more})
}

func (s *Server) cancelFineTuningJobAdmin(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.fineTuningAdminReady(w, r, true)
	if !ok {
		return
	}
	job, err := s.store.GetFineTuningJob(r.Context(), r.PathValue("id"), "")
	if err == nil && !scope.All && !corekit.ContainsString(scope.Teams, job.TeamID) {
		err = store.ErrIdentityNotFound
	}
	if err != nil {
		s.fineTuningProblem(w, r, err)
		return
	}
	p := s.providerByID(s.current(r), job.ProviderID)
	if p == nil {
		problem(w, 404, "fine_tuning_job_not_found", "The provider of this fine-tuning job is no longer configured")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.current(r).Network.TotalTimeout())
	defer cancel()
	resp, err := s.forwardMethod(ctx, http.MethodPost, p, "/fine_tuning/jobs/"+url.PathEscape(job.ID)+"/cancel", "application/json", []byte("{}"))
	if err != nil {
		s.upstreamFailed(w, r, ctx, p.ID, err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		passProviderError(w, resp)
		return
	}
	doc, raw, err := readProviderJSON(resp)
	if err != nil {
		s.fail(w, r, 502, "upstream_error", "Provider returned an unreadable fine-tuning job", err)
		return
	}
	job = s.recordFineTuningJob(context.WithoutCancel(r.Context()), job, p, doc, raw)
	corekit.WriteManagedJSON(w, 200, job)
}
