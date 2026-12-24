package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Files and batches. The gateway runs every batch line through
// its own pipeline, as the key that created the batch: any provider works,
// and quotas, budgets, guardrails and the usage ledger apply per line.
// Provider-native batch APIs (with their discount) are a later phase.

const (
	fileMaxBytes      = 50 << 20
	batchMaxLines     = 10000
	fileRetention     = 30 * 24 * time.Hour
	batchWindow       = 24 * time.Hour
	batchKeyCheckStep = 25
)

var batchEndpoints = map[string]string{
	"/v1/chat/completions": "chat",
	"/v1/embeddings":       "embeddings",
	"/v1/responses":        "responses",
}

// batchCapability is the route a batch line runs on: one of batchEndpoints,
// or /v1/messages for a message batch, which only the Message
// Batches API creates.
func batchCapability(endpoint string) string {
	if endpoint == store.MessageBatchEndpoint {
		return "messages"
	}
	return batchEndpoints[endpoint]
}

func (s *Server) batchRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/files", s.uploadFile)
	mux.HandleFunc("GET /v1/files", s.listFiles)
	mux.HandleFunc("GET /v1/files/{id}", s.getFile)
	mux.HandleFunc("GET /v1/files/{id}/content", s.fileContent)
	mux.HandleFunc("DELETE /v1/files/{id}", s.deleteFile)
	mux.HandleFunc("POST /v1/batches", s.createBatch)
	mux.HandleFunc("GET /v1/batches", s.listBatchesKey)
	mux.HandleFunc("GET /v1/batches/{id}", s.getBatch)
	mux.HandleFunc("POST /v1/batches/{id}/cancel", s.cancelBatchKey)

	s.messageBatchRoutes(mux)

	mux.HandleFunc("GET /api/admin/batches", s.listBatchesAdmin)
	mux.HandleFunc("POST /api/admin/batches/{id}/cancel", s.cancelBatchAdmin)
}

func (s *Server) batchKey(w http.ResponseWriter, r *http.Request) *config.Key {
	if !s.current(r).Features["batches"] {
		problem(w, 404, "feature_disabled", "Files and batches are disabled")
		return nil
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Batch storage unavailable", errNoStorage)
		return nil
	}
	k := s.callerFor(w, r, "batches:write")
	if k == nil {
		return nil
	}
	if k.Team == "" {
		problem(w, 403, "team_required", "Files and batches belong to a team; use a key of a team")
		return nil
	}
	return k
}

func fileObject(f store.File) map[string]any {
	return map[string]any{"id": f.ID, "object": "file", "bytes": f.Bytes, "created_at": f.CreatedAt.Unix(), "expires_at": f.ExpiresAt.Unix(), "filename": f.Filename, "purpose": f.Purpose, "status": "processed"}
}

func (s *Server) uploadFile(w http.ResponseWriter, r *http.Request) {
	k := s.batchKey(w, r)
	if k == nil {
		return
	}
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "multipart/form-data" || params["boundary"] == "" {
		problem(w, 400, "invalid_request", "multipart/form-data with file and purpose required")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, fileMaxBytes+64<<10)
	reader := multipart.NewReader(r.Body, params["boundary"])
	if s.current(r).Features["streaming_file_uploads"] {
		s.uploadFileStreaming(w, r, k, reader)
		return
	}
	var purpose, filename string
	var content []byte
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			problem(w, 413, "request_too_large", "Files are limited to 50 MiB")
			return
		}
		switch part.FormName() {
		case "purpose":
			b, _ := io.ReadAll(io.LimitReader(part, 64))
			purpose = strings.TrimSpace(string(b))
		case "file":
			filename = part.FileName()
			content, err = io.ReadAll(io.LimitReader(part, fileMaxBytes+1))
			if err != nil || len(content) > fileMaxBytes {
				problem(w, 413, "request_too_large", "Files are limited to 50 MiB")
				return
			}
		}
	}
	// fine-tune files exist only for fine-tuning jobs.
	fineTune := purpose == "fine-tune" && config.InferenceEnabled(s.current(r).Features, "fine_tuning")
	if purpose != "batch" && purpose != "evals" && purpose != "user_data" && purpose != "assistants" && !fineTune {
		problem(w, 400, "invalid_request", "purpose must be batch, evals, user_data, assistants or, with fine_tuning, fine-tune")
		return
	}
	// PDFs and images for vector store OCR are the only binary uploads;
	// batch and eval files stay UTF-8 JSONL.
	binaryOK := (purpose == "assistants" || purpose == "user_data") && ocrMediaType(filename) != ""
	if len(content) == 0 || (!binaryOK && !utf8.Valid(content)) || filename == "" || len(filename) > 255 {
		problem(w, 400, "invalid_request", "a non-empty file with a name is required; only PDF and images may be binary")
		return
	}
	if purpose == "batch" {
		if _, _, err := s.parseBatchFile(s.current(r), k, content, ""); err != nil {
			problem(w, 400, "invalid_batch_file", err.Error())
			return
		}
	}
	if fineTune {
		if err := checkFineTuneFile(content); err != nil {
			problem(w, 400, "invalid_fine_tune_file", err.Error())
			return
		}
	}
	f, err := s.store.CreateFile(r.Context(), store.File{ID: "file-" + corekit.RandomHex(12), TeamID: k.Team, KeyID: k.ID, Filename: filename, Purpose: purpose, Content: content, ExpiresAt: time.Now().Add(fileRetention)})
	if err != nil {
		s.evalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, fileObject(f))
}

type batchLine struct {
	CustomID string          `json:"custom_id"`
	Method   string          `json:"method"`
	URL      string          `json:"url"`
	Body     json.RawMessage `json:"body"`
}

// parseBatchFile validates every line up front, so a batch never starts with
// a line it cannot run: same endpoint, unique custom_id, a model this key may
// use that supports the endpoint. endpoint "" accepts the file's own.
func (s *Server) parseBatchFile(c *config.Config, k *config.Key, content []byte, endpoint string) ([]store.BatchItem, []string, error) {
	scanner := bufio.NewScanner(bytes.NewReader(content))
	scanner.Buffer(make([]byte, 0, 64<<10), batchMaxLineBytes)
	p := newBatchFileParser(c, k, endpoint, true)
	for scanner.Scan() {
		if err := p.line(scanner.Bytes()); err != nil {
			return nil, nil, err
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, nil, errBatchLineTooLong
	}
	return p.finish()
}

// batchMaxLineBytes is the longest batch line.
const batchMaxLineBytes = 4 << 20

var errBatchLineTooLong = errors.New("file has a line longer than 4 MiB")

// batchFileParser checks a batch file line by line. Without keep it
// retains no request body, only what the next lines are checked against,
// so a streamed upload validates a file without holding it.
type batchFileParser struct {
	c      *config.Config
	k      *config.Key
	first  string
	keep   bool
	n      int
	lines  int
	items  []store.BatchItem
	seen   map[string]bool
	models []string
	// messages admits /v1/messages lines: only the Message Batches API
	// sets it, so a /v1/batches file never runs Messages.
	messages bool
}

func newBatchFileParser(c *config.Config, k *config.Key, endpoint string, keep bool) *batchFileParser {
	return &batchFileParser{c: c, k: k, first: endpoint, keep: keep, items: []store.BatchItem{}, seen: map[string]bool{}, models: []string{}}
}

func (p *batchFileParser) line(raw []byte) error {
	p.lines++
	line := p.lines
	text := bytes.TrimSpace(raw)
	if len(text) == 0 {
		return nil
	}
	if p.n >= batchMaxLines {
		return fmt.Errorf("at most %d requests per batch", batchMaxLines)
	}
	var l batchLine
	d := json.NewDecoder(bytes.NewReader(text))
	d.DisallowUnknownFields()
	if err := d.Decode(&l); err != nil {
		return fmt.Errorf("line %d is not a batch request object", line)
	}
	if l.CustomID == "" || len(l.CustomID) > 64 || p.seen[l.CustomID] {
		return fmt.Errorf("line %d: custom_id must be unique and 1-64 characters", line)
	}
	p.seen[l.CustomID] = true
	if l.Method != "POST" {
		return fmt.Errorf("line %d: method must be POST", line)
	}
	capability, ok := batchEndpoints[l.URL]
	if p.messages {
		capability, ok = "messages", l.URL == store.MessageBatchEndpoint
	}
	if p.first == "" {
		p.first = l.URL
	}
	if !ok || l.URL != p.first {
		return fmt.Errorf("line %d: url must be one supported endpoint for the whole file", line)
	}
	var body struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	if json.Unmarshal(l.Body, &body) != nil || body.Model == "" {
		return fmt.Errorf("line %d: body must be an object with a model", line)
	}
	if body.Stream {
		return fmt.Errorf("line %d: streaming is not available in batches", line)
	}
	// A batch runs later outside the key's request, where only
	// gateway-wide names resolve: an organization alias is refused
	// here rather than served as something else then.
	if p.c.IsOrganizationAliasName(body.Model) {
		return fmt.Errorf("line %d: model %q is an organization alias; batches need the model it names", line, body.Model)
	}
	if !allowed(p.k, body.Model) || !modelSupports(p.c, body.Model, capability) {
		return fmt.Errorf("line %d: model %q is not allowed for this key or this endpoint", line, body.Model)
	}
	// A tool that names its own model is checked when the line runs,
	// like the top-level model; a line that would be refused then is
	// refused now, before the file is stored.
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(l.Body, &fields)
	_, refs, reason := requestToolModels(fields)
	if reason != "" {
		return fmt.Errorf("line %d: %s", line, reason)
	}
	for _, ref := range refs {
		wanted := toolModelCapability(capability, ref.kind)
		if wanted == "" {
			return fmt.Errorf("line %d: the %s names a model the gateway cannot authorize and price on this endpoint", line, ref.label())
		}
		if p.c.IsOrganizationAliasName(ref.name()) || !allowed(p.k, ref.name()) || !modelSupports(p.c, ref.name(), wanted) {
			return fmt.Errorf("line %d: the model named by the %s is not allowed for this key or this tool", line, ref.label())
		}
	}
	if !corekit.ContainsString(p.models, body.Model) {
		p.models = append(p.models, body.Model)
	}
	p.n++
	if p.keep {
		p.items = append(p.items, store.BatchItem{Line: line, CustomID: l.CustomID, Body: l.Body})
	}
	return nil
}

func (p *batchFileParser) finish() ([]store.BatchItem, []string, error) {
	if p.n == 0 {
		return nil, nil, errors.New("file has no requests")
	}
	return p.items, p.models, nil
}

func modelSupports(c *config.Config, alias, capability string) bool {
	m, ok := c.ResolveModel(alias)
	return ok && !m.Disabled && m.Supports(capability)
}

func (s *Server) listFiles(w http.ResponseWriter, r *http.Request) {
	k := s.batchKey(w, r)
	if k == nil {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	files, err := s.store.ListFiles(r.Context(), k.Team, r.URL.Query().Get("purpose"), limit)
	if err != nil {
		s.evalProblem(w, r, err)
		return
	}
	data := make([]map[string]any, 0, len(files))
	for _, f := range files {
		data = append(data, fileObject(f))
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"object": "list", "data": data, "has_more": false})
}

func (s *Server) getFile(w http.ResponseWriter, r *http.Request) {
	k := s.batchKey(w, r)
	if k == nil {
		return
	}
	f, err := s.store.GetFile(r.Context(), r.PathValue("id"), k.Team, false)
	if err != nil {
		s.evalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, fileObject(f))
}

func (s *Server) fileContent(w http.ResponseWriter, r *http.Request) {
	k := s.batchKey(w, r)
	if k == nil {
		return
	}
	f, err := s.store.GetFile(r.Context(), r.PathValue("id"), k.Team, true)
	if err != nil {
		s.evalProblem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/jsonl")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(f.Content)
}

func (s *Server) deleteFile(w http.ResponseWriter, r *http.Request) {
	k := s.batchKey(w, r)
	if k == nil {
		return
	}
	if err := s.store.DeleteFile(r.Context(), r.PathValue("id"), k.Team); err != nil {
		s.evalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"id": r.PathValue("id"), "object": "file", "deleted": true})
}

func batchObject(b store.Batch) map[string]any {
	out := map[string]any{"id": b.ID, "object": "batch", "endpoint": b.Endpoint, "input_file_id": b.InputFileID, "completion_window": "24h", "status": b.Status, "created_at": b.CreatedAt.Unix(), "expires_at": b.ExpiresAt.Unix(),
		"request_counts": map[string]int{"total": b.Total, "completed": b.Completed, "failed": b.Failed}, "metadata": b.Metadata}
	if b.OutputFileID != "" {
		out["output_file_id"] = b.OutputFileID
	}
	if b.ErrorFileID != "" {
		out["error_file_id"] = b.ErrorFileID
	}
	if b.StartedAt != nil {
		out["in_progress_at"] = b.StartedAt.Unix()
	}
	if b.FinishedAt != nil {
		out[map[bool]string{true: "completed_at", false: "failed_at"}[b.Status == "completed"]] = b.FinishedAt.Unix()
	}
	if b.Error != "" {
		out["errors"] = map[string]any{"object": "list", "data": []map[string]string{{"code": "batch_failed", "message": b.Error}}}
	}
	return out
}

func (s *Server) createBatch(w http.ResponseWriter, r *http.Request) {
	k := s.batchKey(w, r)
	if k == nil || !s.admitBatchAttribution(w, r, k) {
		return
	}
	customer, ok := s.admitBatchCustomer(w, r, k)
	if !ok || !s.requireConfiguredModels(w, r) {
		return
	}
	var in struct {
		InputFileID      string          `json:"input_file_id"`
		Endpoint         string          `json:"endpoint"`
		CompletionWindow string          `json:"completion_window"`
		Metadata         json.RawMessage `json:"metadata"`
	}
	if !decodeVector(w, r, 16<<10, &in) {
		return
	}
	if _, ok := batchEndpoints[in.Endpoint]; !ok || in.CompletionWindow != "24h" || len(in.Metadata) > 2048 {
		problem(w, 400, "invalid_request", "endpoint must be /v1/chat/completions, /v1/embeddings or /v1/responses and completion_window 24h")
		return
	}
	f, err := s.store.GetFile(r.Context(), in.InputFileID, k.Team, true)
	if err != nil || f.Purpose != "batch" {
		problem(w, 404, "not_found", "Input file not found")
		return
	}
	items, models, err := s.parseBatchFile(s.current(r), k, f.Content, in.Endpoint)
	if err != nil {
		problem(w, 400, "invalid_batch_file", err.Error())
		return
	}
	batch := store.Batch{ID: "batch_" + corekit.RandomHex(12), TeamID: k.Team, KeyID: k.ID, InputFileID: f.ID, Endpoint: in.Endpoint, Models: models, Metadata: in.Metadata, ExpiresAt: time.Now().Add(batchWindow), CustomerOrg: customer.Org, CustomerTeam: customer.Team, CustomerMember: customer.Member}
	if !s.chooseBatchMode(w, s.current(r), &batch) {
		return
	}
	b, err := s.store.CreateBatch(r.Context(), batch, items)
	if err != nil {
		s.evalProblem(w, r, err)
		return
	}
	s.startBatch(b.ID)
	corekit.WriteManagedJSON(w, 200, batchObject(b))
}

func (s *Server) listBatchesKey(w http.ResponseWriter, r *http.Request) {
	k := s.batchKey(w, r)
	if k == nil {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	// Message batches are listed by their own API only.
	items, err := s.store.ListTeamBatches(r.Context(), k.Team, false, "", "", limit)
	if err != nil {
		s.evalProblem(w, r, err)
		return
	}
	if len(items) > limit {
		items = items[:limit]
	}
	data := make([]map[string]any, 0, len(items))
	for _, b := range items {
		data = append(data, batchObject(b))
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"object": "list", "data": data, "has_more": false})
}

func (s *Server) getBatch(w http.ResponseWriter, r *http.Request) {
	k := s.batchKey(w, r)
	if k == nil {
		return
	}
	b, err := s.store.GetBatch(r.Context(), r.PathValue("id"), k.Team)
	if err == nil && b.Endpoint == store.MessageBatchEndpoint {
		err = store.ErrIdentityNotFound
	}
	if err != nil {
		s.evalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, batchObject(b))
}

func (s *Server) cancelBatch(w http.ResponseWriter, r *http.Request, id, team string) {
	b, err := s.store.GetBatch(r.Context(), id, team)
	if err != nil {
		s.evalProblem(w, r, err)
		return
	}
	if handled, err := s.cancelProviderBatch(r, b); handled {
		if err != nil {
			s.evalProblem(w, r, err)
			return
		}
		b, _ = s.store.GetBatch(r.Context(), b.ID, team)
		corekit.WriteManagedJSON(w, 200, batchObject(b))
		return
	}
	// The state goes first: a worker on another replica sees it when it
	// renews its lease and stops, and no sweep can claim the batch again.
	if err := s.store.SetBatchStatus(r.Context(), b.ID, "cancelled", ""); err != nil {
		s.evalProblem(w, r, err)
		return
	}
	s.cancelLocalWork(b.ID)
	b, _ = s.store.GetBatch(r.Context(), b.ID, team)
	corekit.WriteManagedJSON(w, 200, batchObject(b))
}

// cancelProviderBatch asks the worker of a provider batch to cancel
// it at the provider, collect what already ran and release the rest; the
// batch reads cancelling until it has. ok is false for a batch of the
// line-by-line engine, which is cancelled at once.
func (s *Server) cancelProviderBatch(r *http.Request, b store.Batch) (bool, error) {
	if b.Mode != "provider" {
		return false, nil
	}
	if messageBatchEnded(b.Status) || b.Status == "cancelling" {
		return true, nil
	}
	if _, err := s.store.CancelProviderBatch(r.Context(), b.ID, b.TeamID); err != nil {
		return true, err
	}
	s.startBatch(b.ID)
	return true, nil
}

// chooseBatchMode sets the mode of a new batch: provider when every
// model of the file opted in, refused when only some did.
func (s *Server) chooseBatchMode(w http.ResponseWriter, c *config.Config, b *store.Batch) bool {
	p, err := providerBatchTarget(c, b.Models)
	if err != nil {
		problem(w, 400, "invalid_batch_file", err.Error())
		return false
	}
	if p != nil {
		b.Mode, b.ProviderID, b.ProviderConnection = config.BatchModeProvider, p.ID, config.QuotaConnection(*p)
	}
	return true
}

func (s *Server) cancelBatchKey(w http.ResponseWriter, r *http.Request) {
	k := s.batchKey(w, r)
	if k == nil {
		return
	}
	if b, err := s.store.GetBatch(r.Context(), r.PathValue("id"), k.Team); err == nil && b.Endpoint == store.MessageBatchEndpoint {
		s.evalProblem(w, r, store.ErrIdentityNotFound)
		return
	}
	s.cancelBatch(w, r, r.PathValue("id"), k.Team)
}

func (s *Server) batchAdminReady(w http.ResponseWriter, r *http.Request, write bool) (evaltypes.Scope, bool) {
	if !s.current(r).Features["batches"] {
		problem(w, 404, "feature_disabled", "Files and batches are disabled")
		return evaltypes.Scope{}, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Batch storage unavailable", errNoStorage)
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

func (s *Server) listBatchesAdmin(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.batchAdminReady(w, r, false)
	if !ok {
		return
	}
	items, err := s.store.ListBatches(r.Context(), scope.All, scope.Teams, 200)
	if err != nil {
		s.evalProblem(w, r, err)
		return
	}
	// The provider_batches boot block, effective, read-only.
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": items, "provider_batches": s.current(r).ProviderBatches.Effective()})
}

func (s *Server) cancelBatchAdmin(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.batchAdminReady(w, r, true)
	if !ok {
		return
	}
	b, err := s.store.GetBatch(r.Context(), r.PathValue("id"), "")
	if err == nil && !scope.All && !corekit.ContainsString(scope.Teams, b.TeamID) {
		err = store.ErrIdentityNotFound
	}
	if err != nil {
		s.evalProblem(w, r, err)
		return
	}
	s.cancelBatch(w, r, b.ID, b.TeamID)
}

// --- runner ---

// startBatch runs a new batch here under its lease (background_work.go).
func (s *Server) startBatch(id string) { s.startWork(s.batchWork(), id, false) }

// ResumeBatches claims open batches whose lease is free or expired (their
// replica stopped, crashed or was full) and runs them. The eval worker calls
// it periodically, so no batch waits for a restart and none is left behind
// a fixed limit.
func (s *Server) ResumeBatches(ctx context.Context) {
	if s.store == nil || !s.config.Load().Features["batches"] {
		return
	}
	s.resumeWork(ctx, s.batchWork(), s.store.ClaimBatches)
}

// keyStillActive stops a batch whose key was revoked, deleted or whose owner
// was disabled after it started.
func (s *Server) keyStillActive(ctx context.Context, keyID string) bool {
	for _, k := range s.config.Load().Keys {
		if k.ID == keyID {
			return true
		}
	}
	ok, err := s.store.ManagedKeyActive(ctx, keyID)
	return err == nil && ok
}

func (s *Server) executeBatch(ctx context.Context, id string) error {
	b, err := s.store.GetBatch(ctx, id, "")
	if err != nil {
		return err
	}
	if b.Mode == "provider" && !messageBatchEnded(b.Status) {
		return s.executeProviderBatch(ctx, b)
	}
	switch b.Status {
	case "cancelling":
		return s.store.SetBatchStatus(ctx, id, "cancelled", "")
	case "completed", "failed", "cancelled", "expired":
		return nil
	}
	if time.Now().After(b.ExpiresAt) {
		return s.store.SetBatchStatus(context.WithoutCancel(ctx), id, "expired", "")
	}
	if !s.keyStillActive(ctx, b.KeyID) {
		return errors.New("the key that created this batch is no longer active")
	}
	if err := s.store.SetBatchStatus(ctx, id, "in_progress", ""); err != nil {
		return err
	}
	pending, err := s.store.PendingBatchItems(ctx, id)
	if err != nil {
		return err
	}
	caller := &config.Key{ID: b.KeyID, Principal: "batch:" + b.ID, Kind: "service_account", Team: b.TeamID, AllowedModels: b.Models, Scopes: []string{"route:" + batchCapability(b.Endpoint)}}
	work := make(chan store.BatchItem)
	var wg sync.WaitGroup
	var stopped sync.Once
	var unsaved atomic.Bool
	stop := make(chan struct{})
	var interrupted atomic.Bool
	for worker := 0; worker < 2; worker++ {
		wg.Add(1)
		go func() {
			defer corekit.RecoverWorker(s.log, "executeBatch")
			defer wg.Done()
			for it := range work {
				// An item handed over while the drain began is not sent.
				if s.stopping() {
					interrupted.Store(true)
					continue
				}
				if s.executeBatchItem(ctx, b, caller, it) != nil {
					unsaved.Store(true)
				}
			}
		}()
	}
	for i, it := range pending {
		// Draining: items already sent finish; the rest stays pending for
		// the replica that resumes the batch.
		if s.stopping() {
			interrupted.Store(true)
			break
		}
		// A panic pauses the batch; it resumes where it stopped on release.
		if !s.waitWhilePanicked(ctx) {
			break
		}
		// Usage records wait for the database: the lines left stay
		// pending, and the batch resumes on its next pass.
		if s.usageBacklogFull() {
			interrupted.Store(true)
			break
		}
		if i > 0 && i%batchKeyCheckStep == 0 && !s.keyStillActive(ctx, b.KeyID) {
			stopped.Do(func() { close(stop) })
			break
		}
		select {
		case work <- it:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
	}
	close(work)
	wg.Wait()
	select {
	case <-stop:
		return errors.New("the key that created this batch was revoked while it ran")
	default:
	}
	if ctx.Err() != nil {
		return nil
	}
	if interrupted.Load() || unsaved.Load() {
		// Never finalize with an item whose paid result is not stored: it
		// would be reported as failed.
		return errWorkInterrupted
	}
	return s.finalizeBatch(b)
}

// executeBatchItem runs one line. It returns an error only when the result
// could not be stored: the item then stays pending, resumable.
func (s *Server) executeBatchItem(ctx context.Context, b store.Batch, caller *config.Key, it store.BatchItem) error {
	body := it.Body
	requestID := "batch." + b.ID + "." + strconv.Itoa(it.Line)
	// Each line is charged to the batch's customer while the
	// creating key stays trusted.
	ctx = withInternalCustomer(ctx, b.TeamID, store.CustomerIdentity{Org: b.CustomerOrg, Team: b.CustomerTeam, Member: b.CustomerMember}, b.KeyID)
	// A batch line is the submitter's own request.
	var backlog atomic.Bool
	rec := s.internalCall(context.WithValue(asBatchLine(ctx, b.ID), backlogRefusalKey{}, &backlog), "POST", b.Endpoint, body, caller, requestID)
	if ctx.Err() != nil {
		return nil
	}
	if backlog.Load() {
		// Refused before its provider for the usage backlog: the line
		// is not a failure. It stays pending, and the batch resumes.
		s.log.WarnContext(ctx, "batch_item_deferred", "batch", b.ID, "line", it.Line, "request_id", requestID, "reason", "usage_backlog")
		return errUsageBacklog
	}
	result := store.BatchItem{BatchID: b.ID, Line: it.Line, Code: rec.Code, Request: requestID, Status: "completed"}
	if json.Valid(rec.Body.Bytes()) {
		result.Response = append(json.RawMessage{}, rec.Body.Bytes()...)
	}
	if rec.Code >= 400 {
		result.Status, result.Error = "failed", evaltypes.ProblemCode(rec.Body.Bytes())
	}
	if err := s.persistResult(ctx, func(ctx context.Context) error { return s.store.FinishBatchItem(ctx, result) }); err != nil {
		s.log.ErrorContext(ctx, "batch_item_result_not_stored", "batch", b.ID, "line", it.Line, "request_id", requestID, "status_code", rec.Code, "error", err)
		return err
	}
	return nil
}

// finalizeBatch writes the OpenAI-shaped output and error files.
func (s *Server) finalizeBatch(b store.Batch) error { return s.finalizeBatchAs(b, "completed") }

// finalizeBatchAs is finalizeBatch ending in status: completed, or the
// cancelled, expired or failed end of a provider batch.
func (s *Server) finalizeBatchAs(b store.Batch, status string) error {
	ctx, cancel := s.backgroundStoreContext(context.Background(), time.Minute)
	defer cancel()
	// CompleteBatch accepts an in_progress batch too, so a failed status
	// write only loses the intermediate state.
	if status == "completed" {
		if err := s.store.SetBatchStatus(ctx, b.ID, "finalizing", ""); err != nil {
			s.log.Warn("batch_finalizing_status_failed", "batch", b.ID, "error", err)
		}
	}
	if b.Endpoint == store.MessageBatchEndpoint {
		// Message batch results are read from the requests themselves
		// (GET /v1/messages/batches/{id}/results); no output files.
		return s.store.CloseBatchWithFiles(ctx, b, nil, nil, status)
	}
	results, err := s.store.BatchResults(ctx, b.ID)
	if err != nil {
		return err
	}
	var out, errs bytes.Buffer
	for _, it := range results {
		entry := map[string]any{"id": "batch_req_" + corekit.RandomHex(12), "custom_id": it.CustomID}
		if it.Status == "completed" {
			entry["response"] = map[string]any{"status_code": it.Code, "request_id": it.Request, "body": json.RawMessage(it.Response)}
			entry["error"] = nil
			line, _ := json.Marshal(entry)
			out.Write(append(line, '\n'))
			continue
		}
		entry["response"] = nil
		if it.Code > 0 && len(it.Response) > 0 {
			entry["response"] = map[string]any{"status_code": it.Code, "request_id": it.Request, "body": json.RawMessage(it.Response)}
		}
		entry["error"] = map[string]string{"code": it.Error, "message": "request failed with status " + strconv.Itoa(it.Code)}
		line, _ := json.Marshal(entry)
		errs.Write(append(line, '\n'))
	}
	file := func(buf *bytes.Buffer, kind string) *store.File {
		if buf.Len() == 0 {
			return nil
		}
		return &store.File{ID: "file-" + corekit.RandomHex(12), TeamID: b.TeamID, KeyID: b.KeyID, Filename: b.ID + "_" + kind + ".jsonl", Purpose: "batch_output", Content: buf.Bytes(), ExpiresAt: time.Now().Add(fileRetention)}
	}
	return s.store.CloseBatchWithFiles(ctx, b, file(&out, "output"), file(&errs, "error"), status)
}
